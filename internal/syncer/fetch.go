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
	"github.com/JzeroM/189pic/internal/udownload"
)

// dlPartSize is the per-request download range, mirroring upstream
// net.Downloader's PartSize (quark link uses 10 MiB).
var dlPartSize int64 = 10 << 20 // 10 MiB

// connLimiter caps total concurrent chunk fetches across the process (upstream
// net.ConcurrencyLimit + MaxConnections). Built once from config/env.
var (
	connLimiterOnce sync.Once
	connLimiter     *udownload.ConcurrencyLimiter
)

// globalConnLimiter returns the process-wide connection limiter.
func globalConnLimiter() *udownload.ConcurrencyLimiter {
	connLimiterOnce.Do(func() {
		n := 16
		if v := os.Getenv("Q2T_MAX_CONN"); v != "" {
			var got int
			if _, err := fmt.Sscan(v, &got); err == nil && got > 0 {
				n = got
			}
		}
		connLimiter = udownload.NewConcurrencyLimiter(n)
	})
	return connLimiter
}

// fetchSliceInto fills blk with the byte range [start, start+blk.Size()) using
// the upstream-style Downloader: parallel chunk fetches, per-chunk retry with
// classification + jitter, a global connection cap, and Range validation /
// 200-fallback (via uhttp) so a misbehaving CDN can never corrupt the slice.
func fetchSliceInto(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start int64, blk block, concurrency int, downBytes *atomic.Int64) error {
	size := blk.Size()
	if size == 0 {
		return nil
	}
	gctx, guard := newStallGuard(ctx, stallTimeout(), nil)
	defer guard.close()

	d := udownload.New(udownload.Config{
		Concurrency: concurrency,
		PartSize:    dlPartSize,
		Limiter:     globalConnLimiter(),
		Fetch: func(ctx context.Context, s, l int64) (io.ReadCloser, error) {
			return q.FetchRange(ctx, info, s, l)
		},
		Touch: guard.touch,
		OnBytes: func(n int64) {
			if downBytes != nil {
				downBytes.Add(n)
			}
		},
	})
	err := d.FetchRange(gctx, start, blk, size)
	if serr := guard.stalledErr(); serr != nil {
		return serr
	}
	return err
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
