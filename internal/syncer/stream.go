package syncer

import (
	"fmt"
	"os"

	"github.com/JzeroM/189pic/internal/cas"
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

// spillDir is where overflow slice buffers go when the memory budget is
// exceeded. Env Q2T_TEMP_DIR overrides; defaults to the OS temp dir.
func spillDir() string {
	if v := os.Getenv("Q2T_TEMP_DIR"); v != "" {
		return v
	}
	return os.TempDir()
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
