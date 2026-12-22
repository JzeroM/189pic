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

	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/udownload"
	"golang.org/x/time/rate"
)

// connLimiter caps total concurrent chunk fetches across the process (upstream
// net.ConcurrencyLimit + MaxConnections). The effective limit is resolved by
// effectiveMaxConn; the limiter is only rebuilt when that value changes.
const (
	// defaultMaxConn is the fallback budget. Real concurrency is bounded by
	// 并行文件数 × 读并发 anyway, so this is only a ceiling that should never
	// bind under normal settings (4×3 = 12, 8×3 = 24 ≪ 64).
	defaultMaxConn = 64
)

var (
	connMu  sync.Mutex
	connLim *udownload.ConcurrencyLimiter
	connN   int
	cfgMaxN int // web setting, 0 → fall back to env/default
)

// clampMaxConn keeps env and web settings on the same 0..store.MaxConnLimit
// range (the env var used to accept any value while the web form capped 128).
func clampMaxConn(n int) int {
	if n > store.MaxConnLimit {
		return store.MaxConnLimit
	}
	return n
}

// effectiveMaxConn resolves the global connection budget with the project-wide
// precedence 环境变量 > 网页设置 > 默认值 (README, same as readConcurrency).
// maxConn used to be the one setting where the web value won silently.
func effectiveMaxConn(cfg int) int {
	if v := os.Getenv("Q2T_MAX_CONN"); v != "" {
		var got int
		if _, err := fmt.Sscan(v, &got); err == nil && got > 0 {
			return clampMaxConn(got)
		}
	}
	if cfg > 0 {
		return clampMaxConn(cfg)
	}
	return defaultMaxConn
}

// applyMaxConn returns the process-wide limiter, rebuilding it only when the
// effective value actually changed. Both setGlobalMaxConn and
// globalConnLimiter funnel through here so they can never compute different
// limits and rebuild the pool on every file (an in-flight request would then
// Release into a pool it never Acquired from).
func applyMaxConn(n int) *udownload.ConcurrencyLimiter {
	connMu.Lock()
	defer connMu.Unlock()
	if connLim == nil || connN != n {
		connLim = udownload.NewConcurrencyLimiter(n)
		connN = n
	}
	return connLim
}

// globalConnLimiter returns the process-wide connection limiter.
func globalConnLimiter() *udownload.ConcurrencyLimiter {
	connMu.Lock()
	cfg := cfgMaxN
	connMu.Unlock()
	return applyMaxConn(effectiveMaxConn(cfg))
}

// setGlobalMaxConn stores the web setting and applies the resulting limit.
func setGlobalMaxConn(cfg int) {
	connMu.Lock()
	cfgMaxN = cfg
	connMu.Unlock()
	applyMaxConn(effectiveMaxConn(cfg))
}

// currentMaxConn reports the effective budget (for capacity logging).
func currentMaxConn() int {
	connMu.Lock()
	cfg := cfgMaxN
	connMu.Unlock()
	return effectiveMaxConn(cfg)
}

// connDemand tracks each running job's connection need so an oversubscribed
// budget is reported instead of silently queueing.
var (
	connDemandMu sync.Mutex
	connDemand   = map[int64]int{}
)

// acquireConnCapacity registers a run's connection demand (parallel × readN,
// the real number of in-flight requests it can create) and logs the budget.
// When the total across running jobs exceeds the limit it warns that extra
// requests will queue — it never raises the limit behind the user's back.
func (e *Engine) acquireConnCapacity(runID int64, parallel, readN int) {
	if parallel < 1 {
		parallel = 1
	}
	if readN < 1 {
		readN = 1
	}
	need := parallel * readN
	connDemandMu.Lock()
	connDemand[runID] = need
	total := 0
	for _, v := range connDemand {
		total += v
	}
	connDemandMu.Unlock()
	budget := currentMaxConn()
	if e.logs == nil {
		return
	}
	e.logs.Info(runID, "连接座位：并行 %d × 读并发 %d = %d（兜底上限 %d）", parallel, readN, need, budget)
	if total > budget {
		e.logs.Warn(runID, "连接需求合计 %d 已超过上限 %d，超出的请求会排队等待（可调大「最大并发连接」或调低并行/读并发）", total, budget)
	}
}

// releaseConnCapacity drops a run's registered demand.
func (e *Engine) releaseConnCapacity(runID int64) {
	connDemandMu.Lock()
	delete(connDemand, runID)
	connDemandMu.Unlock()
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
