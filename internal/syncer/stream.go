package syncer

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/quark"
)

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
}

// streamWindow bounds how many slices are held in memory at once
// (memory ≈ window × slice size). Default 8 keeps a 20 MiB-slice transfer
// around 160 MiB of heap; the old 16 default was too much for small VPS.
func streamWindow(preferred int) int {
	if v := os.Getenv("Q2T_STREAM_WINDOW"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampWindow(n)
		}
	}
	if preferred > 0 {
		return clampWindow(preferred)
	}
	return 8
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

// fetchSliceOnce downloads one slice with stall detection.
func (e *Engine) fetchSliceOnce(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start, end, length int64, downBytes *atomic.Int64) ([]byte, error) {
	fCtx, guard := newStallGuard(ctx, stallTimeout(), nil)
	defer guard.close()
	rc, err := q.OpenRange(fCtx, info, start, end)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	counter := &countingReader{r: rc, guard: guard, counter: downBytes}
	raw, err := io.ReadAll(counter)
	if serr := guard.stalledErr(); serr != nil {
		return nil, serr
	}
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != length {
		return nil, fmt.Errorf("分段长度不符: %d != %d", len(raw), length)
	}
	return raw, nil
}

// countingReader feeds the stall guard and a shared byte counter.
type countingReader struct {
	r       io.Reader
	guard   *stallGuard
	counter *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		if c.guard != nil {
			c.guard.touch()
		}
		if c.counter != nil {
			c.counter.Add(int64(n))
		}
	}
	return n, err
}

// memLogEnabled reports whether periodic heap logging is on (Q2T_MEM_LOG=1).
// Useful for diagnosing container OOM restarts.
func memLogEnabled() bool {
	v := os.Getenv("Q2T_MEM_LOG")
	return v == "1" || v == "true" || v == "yes"
}

// startMemLog periodically logs heap usage while a transfer runs so memory
// growth can be correlated with restarts. It is off unless Q2T_MEM_LOG is set.
func (e *Engine) startMemLog(ctx context.Context, runID int64) func() {
	if !memLogEnabled() || e.logs == nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				e.logs.Info(runID, "内存：堆 %.1f MiB · 系统 %.1f MiB · GC %d 次",
					float64(ms.HeapAlloc)/(1024*1024), float64(ms.Sys)/(1024*1024), ms.NumGC)
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}
