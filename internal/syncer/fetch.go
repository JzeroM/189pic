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
