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
	"golang.org/x/time/rate"
)

// connLimiter caps total concurrent chunk fetches across the process (upstream
// net.ConcurrencyLimit + MaxConnections). Rebuilt when the configured limit
// changes.
var (
	connMu  sync.Mutex
	connLim *udownload.ConcurrencyLimiter
	connN   int
	cfgMaxN int // 0 → use env/default
)

// globalConnLimiter returns the process-wide connection limiter.
func globalConnLimiter() *udownload.ConcurrencyLimiter {
	n := cfgMaxN
	if n <= 0 {
		n = 16
		if v := os.Getenv("Q2T_MAX_CONN"); v != "" {
			var got int
			if _, err := fmt.Sscan(v, &got); err == nil && got > 0 {
				n = got
			}
		}
	}
	connMu.Lock()
	defer connMu.Unlock()
	if connLim == nil || connN != n {
		connLim = udownload.NewConcurrencyLimiter(n)
		connN = n
	}
	return connLim
}

// setGlobalMaxConn rebuilds the process-wide limiter to n slots (config override).
func setGlobalMaxConn(n int) {
	connMu.Lock()
	defer connMu.Unlock()
	if n != connN {
		connLim = udownload.NewConcurrencyLimiter(n)
		connN = n
		cfgMaxN = n
	}
}

// fetchSliceInto fills blk with the byte range [start, start+blk.Size()) using
// the upstream-style Downloader: parallel chunk fetches, per-chunk retry with
// classification + jitter, a global connection cap, and Range validation /
// 200-fallback (via uhttp) so a misbehaving CDN can never corrupt the slice.
func fetchSliceInto(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start int64, blk block, concurrency int, downBytes *atomic.Int64, dlLim *rate.Limiter) error {
	size := blk.Size()
	if size == 0 {
		return nil
	}
	gctx, guard := newStallGuard(ctx, stallTimeout(), nil)
	defer guard.close()

	// Split the slice into `concurrency` chunks (not a fixed PartSize) so the
	// read-concurrency setting is fully effective: a 20 MiB slice with readN=3
	// becomes 3 parallel range GETs, matching upstream's effective parallelism
	// and smoothing per-connection CDN throttling. (A fixed 10 MiB PartSize
	// would yield only 2 chunks for a 20 MiB slice — half the intended
	// parallelism and much burstier.)
	partSize := (size + int64(concurrency) - 1) / int64(concurrency)
	if partSize < 1 {
		partSize = 1
	}
	d := udownload.New(udownload.Config{
		Concurrency: concurrency,
		PartSize:    partSize,
		Limiter:     globalConnLimiter(),
		Fetch: func(ctx context.Context, s, l int64) (io.ReadCloser, error) {
			rc, err := q.FetchRange(ctx, info, s, l)
			if err != nil {
				return nil, err
			}
			return &throttledReader{ctx: ctx, r: rc, lim: dlLim}, nil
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

// seekCounter is a Seekable byte counter with optional upload rate limiting:
// it wraps a block reader so the uploader can seek(0) on retry (keeping the
// io.Seeker contract) while we count bytes and throttle throughput.
type seekCounter struct {
	ctx     context.Context
	r       io.ReadSeeker
	counter *atomic.Int64
	lim     *rate.Limiter
}

func (c *seekCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		if c.counter != nil {
			c.counter.Add(int64(n))
		}
		if c.lim != nil {
			_ = c.lim.WaitN(c.ctx, n)
		}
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
