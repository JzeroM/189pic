package udownload

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JzeroM/189pic/internal/uhttp"
)

// fetchFrom builds a FetchFunc over a payload with optional failure injection.
func fetchFrom(payload []byte, failFirst *int64, status int) FetchFunc {
	var calls int64
	return func(_ context.Context, start, length int64) (io.ReadCloser, error) {
		n := atomic.AddInt64(&calls, 1)
		if status != 0 {
			return nil, &uhttp.StatusError{Code: status, Body: "err"}
		}
		if failFirst != nil && n <= *failFirst {
			return nil, &uhttp.StatusError{Code: 503, Body: "busy"}
		}
		return io.NopCloser(bytes.NewReader(payload[start : start+length])), nil
	}
}

// TestFetchRangeChunked: multiple chunks fetched out of order still assemble
// into the exact source bytes at their offsets.
func TestFetchRangeChunked(t *testing.T) {
	payload := make([]byte, 10*1024)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	d := New(Config{Concurrency: 4, PartSize: 1024, Fetch: fetchFrom(payload, nil, 0)})
	dst := NewMemBlock(int64(len(payload)))
	if err := d.FetchRange(context.Background(), 0, dst, int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	dst.ReadAt(got, 0)
	if !bytes.Equal(got, payload) {
		t.Fatal("chunked fetch assembled wrong bytes")
	}
}

// TestFetchRangeRetriesTransient: transient 503s are retried per chunk until
// success; the result is still complete and correct.
func TestFetchRangeRetriesTransient(t *testing.T) {
	payload := []byte("the quick brown fox jumps over the lazy dog")
	failFirst := int64(3) // first 3 fetch attempts fail
	d := New(Config{Concurrency: 1, PartSize: 8, Fetch: fetchFrom(payload, &failFirst, 0)})
	dst := NewMemBlock(int64(len(payload)))
	if err := d.FetchRange(context.Background(), 0, dst, int64(len(payload))); err != nil {
		t.Fatalf("should retry through transient errors: %v", err)
	}
	got := make([]byte, len(payload))
	dst.ReadAt(got, 0)
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q", got)
	}
}

// TestFetchRangePermanentError: a 404 is permanent — it fails, not retried
// forever.
func TestFetchRangePermanentError(t *testing.T) {
	d := New(Config{Concurrency: 1, PartSize: 8, Fetch: fetchFrom(nil, nil, 404)})
	dst := NewMemBlock(64)
	err := d.FetchRange(context.Background(), 0, dst, 64)
	if err == nil {
		t.Fatal("404 must fail")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
}

// TestIsPermanentClassification: transient codes retry, client errors don't.
func TestIsPermanentClassification(t *testing.T) {
	for _, code := range []int{429, 500, 502, 503, 504, 408} {
		if isPermanent(&uhttp.StatusError{Code: code}) {
			t.Fatalf("%d should be transient", code)
		}
	}
	for _, code := range []int{400, 401, 403, 404, 410, 416} {
		if !isPermanent(&uhttp.StatusError{Code: code}) {
			t.Fatalf("%d should be permanent", code)
		}
	}
	if isPermanent(io.ErrUnexpectedEOF) {
		t.Fatal("network errors must be retryable")
	}
}

// TestLimiterCapsConcurrency: the global limiter bounds simultaneous fetches.
func TestLimiterCapsConcurrency(t *testing.T) {
	var inFlight, peak int64
	release := make(chan struct{})
	fetch := func(_ context.Context, start, length int64) (io.ReadCloser, error) {
		cur := atomic.AddInt64(&inFlight, 1)
		for {
			p := atomic.LoadInt64(&peak)
			if cur <= p || atomic.CompareAndSwapInt64(&peak, p, cur) {
				break
			}
		}
		<-release
		atomic.AddInt64(&inFlight, -1)
		return io.NopCloser(bytes.NewReader(make([]byte, length))), nil
	}
	lim := NewConcurrencyLimiter(2)
	d := New(Config{Concurrency: 8, PartSize: 1, Limiter: lim, Fetch: fetch})
	dst := NewMemBlock(8)
	done := make(chan error, 1)
	go func() { done <- d.FetchRange(context.Background(), 0, dst, 8) }()
	// give workers time to pile up on the limiter
	for i := 0; i < 50 && atomic.LoadInt64(&peak) < 2; i++ {
		// spin briefly
	}
	close(release)
	<-done
	if p := atomic.LoadInt64(&peak); p > 2 {
		t.Fatalf("peak concurrent fetches = %d, want <= 2", p)
	}
}
