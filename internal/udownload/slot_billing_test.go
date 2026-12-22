package udownload

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestStreamNoEntrySlot pins the double-billing fix: Download() must NOT hold
// a stream-lifetime slot on top of the per-request ones. Billing is one slot
// per in-flight HTTP request, so a 3-chunk stream with 3 workers holds exactly
// 3 slots — not 4 (which is what made 并行 × (1+readN) blow the budget).
func TestStreamNoEntrySlot(t *testing.T) {
	lim := NewConcurrencyLimiter(8)
	payload := make([]byte, 30)
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	d := New(Config{
		Concurrency: 3,
		PartSize:    10,
		Limiter:     lim,
		Fetch: func(ctx context.Context, start, length int64) (io.ReadCloser, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return io.NopCloser(bytes.NewReader(payload[start : start+length])), nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := d.Download(ctx, 0, 30)
	if err != nil {
		t.Fatalf("Download must not need a stream-lifetime slot: %v", err)
	}
	defer rc.Close()
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d/3 chunk fetches started", i)
		}
	}
	if got := len(lim.sem); got != 3 {
		t.Fatalf("slots held = %d, want 3 (one per in-flight request, no stream slot)", got)
	}
	close(release)
}

// TestChunkWaitsInsteadOfFailing: when the budget is full a chunk queues for a
// slot instead of burning maxChunkRetries in microseconds and failing the file
// — that non-blocking retry loop is what turned a local capacity shortage into
// "并发连接数已达上限" after 3 + 5 + 5 attempts.
func TestChunkWaitsInsteadOfFailing(t *testing.T) {
	lim := NewConcurrencyLimiter(1)
	if err := lim.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	var calls int32
	d := New(Config{
		Concurrency: 1,
		PartSize:    10,
		Limiter:     lim,
		Fetch: func(_ context.Context, start, length int64) (io.ReadCloser, error) {
			atomic.AddInt32(&calls, 1)
			return io.NopCloser(bytes.NewReader(make([]byte, length))), nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := newStreamState(1)
	buf, err := d.cfg.Buffers.Get(10)
	if err != nil {
		t.Fatal(err)
	}
	defer d.cfg.Buffers.Put(buf)

	errCh := make(chan error, 1)
	go func() { errCh <- d.fetchChunkBuffer(ctx, 0, buf, 0, 10, 10, st) }()

	select {
	case err := <-errCh:
		t.Fatalf("chunk failed while the budget was full: %v (it must wait)", err)
	case <-time.After(200 * time.Millisecond):
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("upstream fetch ran %d times while still waiting for a slot", n)
	}

	lim.Release()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("chunk after a slot was freed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chunk never proceeded after a slot was freed")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("fetch calls = %d, want 1 (a local shortage must not burn retries)", n)
	}

	// A local shortage is NOT upstream overload: no global back-off, no shrink.
	d.backoffMu.Lock()
	backoff := d.backoff
	d.backoffMu.Unlock()
	if backoff != 0 {
		t.Fatalf("backoff = %d after a local slot shortage, want 0 (would slow every file)", backoff)
	}
	st.mu.Lock()
	conc := st.concurrency
	st.mu.Unlock()
	if conc != 1 {
		t.Fatalf("stream concurrency = %d after a local slot shortage, want 1 (no shrink)", conc)
	}
}

// TestAcquireCancellable: a waiter blocked on a full budget returns as soon as
// its context is canceled (single-file stop / task stop / stall guard), and it
// leaves no slot behind.
func TestAcquireCancellable(t *testing.T) {
	lim := NewConcurrencyLimiter(1)
	base := context.Background()
	if err := lim.Acquire(base); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithCancel(base)
	errCh := make(chan error, 1)
	go func() { errCh <- lim.Acquire(wctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled acquire never returned")
	}

	lim.Release()
	ctx, cancel2 := context.WithTimeout(base, 500*time.Millisecond)
	defer cancel2()
	if err := lim.Acquire(ctx); err != nil {
		t.Fatalf("slot leaked by the canceled waiter: %v", err)
	}
}

// TestLimiterNeverOvershoots: concurrent acquire/release must never check out
// more slots than the limit (the Release-to-waiter handoff must not double up).
func TestLimiterNeverOvershoots(t *testing.T) {
	const max = 3
	lim := NewConcurrencyLimiter(max)
	var active, peak int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if err := lim.Acquire(context.Background()); err != nil {
					return
				}
				cur := atomic.AddInt32(&active, 1)
				for {
					p := atomic.LoadInt32(&peak)
					if cur <= p || atomic.CompareAndSwapInt32(&peak, p, cur) {
						break
					}
				}
				atomic.AddInt32(&active, -1)
				lim.Release()
			}
		}()
	}
	wg.Wait()
	if p := atomic.LoadInt32(&peak); p > max {
		t.Fatalf("peak concurrent holders = %d, want <= %d", p, max)
	}
}
