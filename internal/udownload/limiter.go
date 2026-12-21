package udownload

import (
	"context"
	"errors"
	"sync"
)

// ErrTooManyRequests mirrors upstream net.ErrExceedMaxConcurrency: the global
// connection budget is exhausted (caller should back off / queue).
var ErrTooManyRequests = errors.New("并发连接数已达上限")

// ConcurrencyLimiter caps how many chunk fetches run at once across the whole
// process (upstream net.ConcurrencyLimit + MaxConnections). It prevents
// hammering a CDN into throttling — the root of "timeout awaiting response
// headers". A nil limiter is unlimited.
type ConcurrencyLimiter struct {
	mu  sync.Mutex
	sem chan struct{}
	n   int
}

// NewConcurrencyLimiter creates a limiter with n slots (n<=0 → unlimited).
func NewConcurrencyLimiter(n int) *ConcurrencyLimiter {
	if n <= 0 {
		return nil
	}
	return &ConcurrencyLimiter{sem: make(chan struct{}, n), n: n}
}

// Acquire blocks until a slot is free or ctx is done.
func (l *ConcurrencyLimiter) Acquire(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case l.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release frees a slot.
func (l *ConcurrencyLimiter) Release() {
	if l == nil {
		return
	}
	select {
	case <-l.sem:
	default:
	}
}

// TryAcquire returns ErrTooManyRequests when no slot is free (non-blocking).
func (l *ConcurrencyLimiter) TryAcquire() error {
	if l == nil {
		return nil
	}
	select {
	case l.sem <- struct{}{}:
		return nil
	default:
		return ErrTooManyRequests
	}
}
