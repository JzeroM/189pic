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
// > default 256 MiB.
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
	return 256 << 20
}

// spillDir is where overflow slice buffers go when the memory budget is
// exceeded. Env Q2T_TEMP_DIR overrides; defaults to the OS temp dir.
func spillDir() string {
	if v := os.Getenv("Q2T_TEMP_DIR"); v != "" {
		return v
	}
	return os.TempDir()
}

// fileParallel resolves how many files stream concurrently (env > web
// setting > default), bounded to 1..4.
func fileParallel(preferred int) int {
	if v := os.Getenv("Q2T_FILE_PARALLEL"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampFileParallel(n)
		}
	}
	if preferred > 0 {
		return clampFileParallel(preferred)
	}
	return 2
}

func clampFileParallel(n int) int {
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}
