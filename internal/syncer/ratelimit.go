package syncer

import (
	"context"
	"fmt"
	"io"
	"os"

	"golang.org/x/time/rate"
)

// throttledReader caps read throughput (bytes/sec) using a token bucket
// (upstream stream.RateLimitReader). A nil limiter means unlimited.
type throttledReader struct {
	ctx context.Context
	r   io.Reader
	lim *rate.Limiter
}

func (t *throttledReader) Read(p []byte) (int, error) {
	if t.lim != nil && len(p) > t.lim.Burst() {
		p = p[:t.lim.Burst()] // keep each WaitN within the burst so it actually throttles
	}
	n, err := t.r.Read(p)
	if n > 0 && t.lim != nil {
		_ = t.lim.WaitN(t.ctx, n)
	}
	return n, err
}

// Close closes the underlying reader when it is closable.
func (t *throttledReader) Close() error {
	if c, ok := t.r.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// newRateLimiter builds a byte/sec limiter from an env var (KiB/s) with a
// config fallback (also KiB/s). Returns nil (unlimited) when both are unset.
func newRateLimiter(preferredKB int, env string) *rate.Limiter {
	kb := preferredKB
	if v := os.Getenv(env); v != "" {
		var got int
		if _, err := fmt.Sscan(v, &got); err == nil && got > 0 {
			kb = got
		}
	}
	if kb <= 0 {
		return nil
	}
	bps := float64(kb) * 1024 // KiB/s → bytes/s
	burst := int(bps)
	if burst < 2048 {
		burst = 2048
	}
	if burst > 65536 {
		burst = 65536
	}
	return rate.NewLimiter(rate.Limit(bps), burst)
}
