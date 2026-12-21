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

	"github.com/JzeroM/189pic/internal/quark"
)

// dlPartSize is the per-request download range, mirroring upstream
// net.Downloader's PartSize. A slice is fetched as several of these chunks
// with up to `readConcurrency` in flight, each chunk written straight into the
// slice block (no reorder buffer, no whole-slice heap copy). A var so tests can
// shrink it to exercise multi-chunk behaviour cheaply.
var dlPartSize int64 = 10 << 20 // 10 MiB

// dlChunkBackoff mirrors upstream net.Downloader's chunk retry: a single wedged
// range GET is retried in place (with a fresh connection each try) instead of
// aborting the whole file, so a transient CDN hiccup no longer kills a
// multi-GiB transfer.
var dlChunkBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// fetchSliceInto fills blk with the byte range [start, start+blk.Size()) using
// up to `concurrency` parallel chunked range GETs, each written to its offset
// in the block and retried independently. This is the streaming-equivalent of
// OpenList's net.NewDownloader{Concurrency: readN, PartSize: 10MiB}.
func fetchSliceInto(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start int64, blk block, concurrency int, downBytes *atomic.Int64) error {
	size := blk.Size()
	if size == 0 {
		return nil
	}
	if concurrency < 1 {
		concurrency = 1
	}
	type chunk struct{ off, n int64 }
	var chunks []chunk
	for off := int64(0); off < size; off += dlPartSize {
		n := int64(dlPartSize)
		if off+n > size {
			n = size - off
		}
		chunks = append(chunks, chunk{off, n})
	}

	sem := make(chan struct{}, concurrency)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		rerr error
	)
	for _, c := range chunks {
		c := c
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			buf := make([]byte, c.n) // transient per-chunk scratch
			if err := fetchRangeRetry(ctx, q, info, start+c.off, buf, downBytes); err != nil {
				mu.Lock()
				if rerr == nil {
					rerr = fmt.Errorf("字节段 %d-%d: %w", start+c.off, start+c.off+c.n-1, err)
				}
				mu.Unlock()
				return
			}
			if _, err := blk.WriteAt(buf, c.off); err != nil {
				mu.Lock()
				if rerr == nil {
					rerr = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return rerr
}

// fetchRangeRetry downloads one contiguous byte range into buf, retrying a
// failed / stalled chunk a few times before giving up.
func fetchRangeRetry(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start int64, buf []byte, downBytes *atomic.Int64) error {
	var lastErr error
	for attempt := 0; attempt <= len(dlChunkBackoff); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(dlChunkBackoff[attempt-1]):
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := fetchRangeInto(ctx, q, info, start, buf, downBytes)
		if err == nil {
			return nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}

// fetchRangeInto performs one range GET reading exactly len(buf) bytes into buf
// with a stall watchdog (the download-side twin of the upload watchdog).
func fetchRangeInto(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start int64, buf []byte, downBytes *atomic.Int64) error {
	if len(buf) == 0 {
		return nil
	}
	end := start + int64(len(buf)) - 1
	fCtx, guard := newStallGuard(ctx, stallTimeout(), nil)
	defer guard.close()
	rc, err := q.OpenRange(fCtx, info, start, end)
	if err != nil {
		return err
	}
	defer rc.Close()
	counter := &countingReader{r: rc, guard: guard, counter: downBytes}
	if _, err := io.ReadFull(counter, buf); err != nil {
		if serr := guard.stalledErr(); serr != nil {
			return serr
		}
		return err
	}
	if serr := guard.stalledErr(); serr != nil {
		return serr
	}
	return nil
}

// fetchSliceOnce downloads one slice into a fresh buffer (kept for tests and
// simple callers that do not need buffer reuse).
func (e *Engine) fetchSliceOnce(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start, end, length int64, downBytes *atomic.Int64) ([]byte, error) {
	buf := make([]byte, length)
	if err := fetchRangeInto(ctx, q, info, start, buf, downBytes); err != nil {
		return nil, err
	}
	return buf, nil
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

// seekCounter is a Seekable byte counter: it wraps a block reader so the
// uploader can seek(0) on retry while we still count uploaded bytes for the
// live speed display.
type seekCounter struct {
	r       io.ReadSeeker
	counter *atomic.Int64
}

func (c *seekCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && c.counter != nil {
		c.counter.Add(int64(n))
	}
	return n, err
}

func (c *seekCounter) Seek(off int64, whence int) (int64, error) {
	return c.r.Seek(off, whence)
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
