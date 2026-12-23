package syncer

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/umem"
)

// downPartSize is the fixed download chunk size (upstream net.Downloader
// PartSize; the quark link uses 10 MiB). The whole-file Downloader pipelines
// `readN` of these chunks continuously.
const downPartSize = 10 << 20 // 10 MiB

// streamResult is the outcome of one streaming transfer.
type streamResult struct {
	Hashes     *cas.Hashes
	UploadedID string
	Rapid      bool
	DownSpeed  int64 // average bytes/sec
	UpSpeed    int64 // average bytes/sec (0 when rapid)
	// SliceSize is the slice size actually accepted by the endpoint; the CAS
	// must record this value (it may differ from the formula's guess).
	SliceSize int64
	// FinalSize is the uploaded entity size: source size plus the wash tail
	// when washing was enabled (equals the source size otherwise). The CAS
	// records this size.
	FinalSize int64
}

// streamWindow resolves the pipeline prefetch depth: how many slices may be
// downloaded-but-not-yet-uploaded at once. This is upstream's errgroup limit
// (one buffer per in-flight task). When unset it defaults to the upload worker
// count — the exact upstream memory shape. Env > web setting > workers.
func streamWindow(preferred, fallback int) int {
	if v := os.Getenv("Q2T_STREAM_WINDOW"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampWindow(n)
		}
	}
	if preferred > 0 {
		return clampWindow(preferred)
	}
	return clampWindow(fallback)
}

func clampWindow(n int) int {
	if n < 1 {
		return 1
	}
	if n > 64 {
		return 64
	}
	return n
}

// memBudget resolves the buffer-store memory budget in bytes. Slices beyond
// this are spilled to a temp file instead of the heap (hybrid_cache strategy),
// so a deep pipeline can never OOM the container. Env (MiB) > web setting (MiB)
// > defaultMemBudget. The default is PER FILE: the old 256 MiB default meant
// 5 parallel files buffered up to 1.28 GB of RAM, which OOM-killed the whole
// process on small containers (the "程序重启，运行中断" hard deaths) — 64 MiB
// keeps five files under ~400 MB and lets the disk spill absorb the rest.
func memBudget(preferredMB int) int64 {
	if v := os.Getenv("Q2T_MEM_BUDGET_MB"); v != "" {
		var n int64
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return n << 20
		}
	}
	if preferredMB > 0 {
		return int64(preferredMB) << 20
	}
	return defaultMemBudget
}

// defaultMemBudget is the per-file buffer-store RAM budget used when neither
// the env var nor the web setting is present (see memBudget).
const defaultMemBudget = 64 << 20

// spillDir resolves where overflow slice buffers go. Env Q2T_TEMP_DIR
// overrides; defaults to <dataDir>/spill — the data directory lives on a real
// mounted volume, while the container's /tmp may be tmpfs (RAM-backed:
// spilling there still eats memory) or worse. Falls back to the OS temp dir
// when no data dir is known (tests).
func spillDir(dataDir string) string {
	if v := os.Getenv("Q2T_TEMP_DIR"); v != "" {
		return v
	}
	if dataDir != "" {
		return filepath.Join(dataDir, "spill")
	}
	return os.TempDir()
}

// cleanupSpill removes orphaned spill files left behind by a hard-killed
// process (OOM / power loss skips store.Close). Startup only — never while
// transfers may be running.
func cleanupSpill(dir string) {
	if dir == "" {
		return
	}
	matches, err := filepath.Glob(filepath.Join(dir, "q2t-spill-*.bin"))
	if err != nil {
		return
	}
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// logMemHint warns once at startup when the host is memory-tight WITHOUT
// swap: anonymous memory spikes during high-flow transfers then trigger a
// GLOBAL OOM kill (the process dies with no panic, runs get marked
// 「程序重启，运行中断」 — observed on a 936 MB host, anon-rss ~400 MB).
func logMemHint(logs *logx.Hub) {
	if logs == nil {
		return
	}
	avail := umem.Available()
	if avail >= 512<<20 {
		return
	}
	if swapTotalBytes() > 0 {
		return
	}
	logs.Warn(0, "宿主可用内存 %d MB 且未启用 swap：传输高峰可能触发系统级 OOM（进程被杀、运行中断）。建议添加 1G swap（fallocate -l 1G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile），或调低并行文件数", avail>>20)
}

func swapTotalBytes() uint64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "SwapTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseUint(fields[1], 10, 64)
				if err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

// fileParallel resolves the fallback parallel-file count (env > fallback >
// default 4). New jobs store their own FileParallel; jobFileParallel handles
// that per-job value first.
func fileParallel(preferred int) int {
	return jobFileParallel(0, preferred)
}

// jobFileParallel resolves how many files one job streams concurrently:
// explicit env override > per-job setting > legacy global fallback > 4.
// There is no upper bound; only values below 1 are normalised.
func jobFileParallel(jobValue, fallback int) int {
	if v := os.Getenv("Q2T_FILE_PARALLEL"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return n
		}
	}
	if jobValue > 0 {
		return jobValue
	}
	if fallback > 0 {
		return fallback
	}
	return 4
}
