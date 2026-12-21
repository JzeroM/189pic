package syncer

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestNewRateLimiter: 0/unset → unlimited (nil); positive → a limiter.
func TestNewRateLimiter(t *testing.T) {
	t.Setenv("Q2T_TEST_LIMIT", "")
	if l := newRateLimiter(0, "Q2T_TEST_LIMIT"); l != nil {
		t.Fatal("0 should be unlimited")
	}
	if l := newRateLimiter(128, "Q2T_TEST_LIMIT"); l == nil {
		t.Fatal("positive config should create a limiter")
	}
	t.Setenv("Q2T_TEST_LIMIT", "64")
	if l := newRateLimiter(0, "Q2T_TEST_LIMIT"); l == nil {
		t.Fatal("env should create a limiter")
	}
}

// TestThrottledReaderSlowsReads: a small limit must throttle a sustained read
// (proves the token bucket actually applies). Reads >> burst so the burst
// allowance can't mask it.
func TestThrottledReaderSlowsReads(t *testing.T) {
	lim := newRateLimiter(32, "Q2T_TEST_LIMIT_NONE") // 32 KiB/s
	if lim == nil {
		t.Fatal("expected limiter")
	}
	const total = 96 * 1024 // 96 KiB ≈ 2s at 32 KiB/s after the burst
	src := strings.NewReader(strings.Repeat("x", total))
	tr := &throttledReader{ctx: context.Background(), r: src, lim: lim}
	start := time.Now()
	buf := make([]byte, 32*1024)
	read := 0
	for read < total {
		n, err := tr.Read(buf)
		read += n
		if err != nil {
			break
		}
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("96 KiB at 32 KiB/s took only %s, throttle not applied", elapsed)
	}
	_ = tr.Close()
}

// TestThrottledReaderUnlimited: nil limiter reads without delay.
func TestThrottledReaderUnlimited(t *testing.T) {
	src := strings.NewReader(strings.Repeat("y", 1<<20))
	tr := &throttledReader{ctx: context.Background(), r: src, lim: nil}
	start := time.Now()
	buf := make([]byte, 1<<20)
	for total := 0; total < len(buf); {
		n, err := tr.Read(buf)
		total += n
		if err != nil {
			break
		}
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("unlimited reader should not throttle")
	}
}
