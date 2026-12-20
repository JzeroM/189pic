package syncer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

// TestStallGuardAbortsStalledHTTPBody reproduces the stuck-run bug: a download
// whose connection goes silent must be aborted instead of hanging forever.
func TestStallGuardAbortsStalledHTTPBody(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("some initial bytes"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Simulate a wedged CDN connection: no more data, no close.
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dlCtx, guard := newStallGuard(ctx, 300*time.Millisecond, nil)
	defer guard.close()

	req, _ := http.NewRequestWithContext(dlCtx, http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	start := time.Now()
	_, err = io.Copy(io.Discard, resp.Body)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("stalled copy should fail, got nil")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("stall abort took %s, want a fast failure", elapsed)
	}
	if serr := guard.stalledErr(); serr == nil || !strings.Contains(serr.Error(), "停滞") {
		t.Fatalf("stalledErr = %v, want a stall reason", serr)
	}
}

// TestStallGuardPassesActiveTransfer: a healthy stream must not be aborted.
func TestStallGuardPassesActiveTransfer(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 256*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dlCtx, guard := newStallGuard(ctx, 500*time.Millisecond, nil)
	defer guard.close()

	req, _ := http.NewRequestWithContext(dlCtx, http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("copy = %d err=%v", n, err)
	}
	if serr := guard.stalledErr(); serr != nil {
		t.Fatalf("healthy transfer reported stall: %v", serr)
	}
}

// TestStallGuardRespectsParentCancel: stopping a job must abort the guard ctx.
func TestStallGuardRespectsParentCancel(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	dlCtx, guard := newStallGuard(parent, time.Hour, nil)
	defer guard.close()
	cancel()
	select {
	case <-dlCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("guard context not cancelled with parent")
	}
	if serr := guard.stalledErr(); serr != nil {
		t.Fatalf("cancel should not be reported as stall: %v", serr)
	}
}

func TestSpeedReaderReportsProgress(t *testing.T) {
	var mu sync.Mutex
	type report struct {
		read, total int64
		speed       float64
	}
	var reports []report
	src := bytes.NewReader(bytes.Repeat([]byte("a"), 4096))
	guard := &stallGuard{}
	guard.touch()
	r := newSpeedReader(src, 4096, guard, func(read, total int64, speed float64) {
		mu.Lock()
		reports = append(reports, report{read, total, speed})
		mu.Unlock()
	})
	r.tick = 0 // report on every read
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reports) == 0 {
		t.Fatal("no progress reported")
	}
	last := reports[len(reports)-1]
	if last.read != 4096 || last.total != 4096 {
		t.Fatalf("last report = %+v", last)
	}
	for i := 1; i < len(reports); i++ {
		if reports[i].read < reports[i-1].read {
			t.Fatalf("bytes went backwards: %+v", reports)
		}
	}
}

func TestStallTimeoutEnv(t *testing.T) {
	t.Setenv("Q2T_STALL_TIMEOUT", "90")
	if got := stallTimeout(); got != 90*time.Second {
		t.Fatalf("stallTimeout = %s", got)
	}
	t.Setenv("Q2T_STALL_TIMEOUT", "0")
	if got := stallTimeout(); got != 60*time.Second {
		t.Fatalf("stallTimeout fallback = %s", got)
	}
	t.Setenv("Q2T_STALL_TIMEOUT", "")
	if got := stallTimeout(); got != 60*time.Second {
		t.Fatalf("stallTimeout default = %s", got)
	}
}

func TestHumanSpeed(t *testing.T) {
	if got := humanSpeed(1024 * 1024); got != "1.00 MiB/s" {
		t.Fatalf("humanSpeed = %q", got)
	}
}

// ---- parallel ranged download ----

// rangeTestServer serves payload with HTTP range support.
func rangeTestServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		start, end := int64(0), int64(len(payload))-1
		if rng != "" {
			var s, e int64
			if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &s, &e); err == nil {
				start, end = s, e
			}
			w.Header().Set("Content-Range",
				fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload[start : end+1])
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testOpenRange(srv *httptest.Server) func(context.Context, int64, int64) (io.ReadCloser, error) {
	return func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return resp.Body, nil
	}
}

func TestDownloadRangedParallel(t *testing.T) {
	payload := make([]byte, 8*1024*1024)
	for i := range payload {
		payload[i] = byte(i*7 + 3)
	}
	srv := rangeTestServer(t, payload)

	tmp := filepath.Join(t.TempDir(), "out.bin")
	var mu sync.Mutex
	lastRead := int64(0)
	err := downloadRanged(context.Background(), tmp, int64(len(payload)), 1024*1024, 4,
		testOpenRange(srv),
		func(read, total int64, speed float64) {
			mu.Lock()
			if read < lastRead {
				t.Errorf("progress went backwards: %d -> %d", lastRead, read)
			}
			lastRead = read
			mu.Unlock()
		},
		nil)
	if err != nil {
		t.Fatalf("downloadRanged: %v", err)
	}
	got, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded bytes differ: len=%d want=%d", len(got), len(payload))
	}

	md5Hex, sliceMD5, b64s, err := hashFile(tmp, cas.DefaultSliceSize, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	wantMD5, wantSlice, _ := h.Sum()
	if md5Hex != wantMD5 || sliceMD5 != wantSlice || len(b64s) != len(h.SliceB64s()) {
		t.Fatalf("hash mismatch: %s/%s vs %s/%s", md5Hex, sliceMD5, wantMD5, wantSlice)
	}
}

func TestDownloadRangedError(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "out.bin")
	err := downloadRanged(context.Background(), tmp, 1024, 512, 2,
		func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
			return nil, fmt.Errorf("boom")
		}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadRangedStall(t *testing.T) {
	t.Setenv("Q2T_STALL_TIMEOUT", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("x"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	tmp := filepath.Join(t.TempDir(), "out.bin")
	start := time.Now()
	err := downloadRanged(context.Background(), tmp, 4096, 2048, 1,
		testOpenRange(srv), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "停滞") {
		t.Fatalf("err = %v, want stall", err)
	}
	if time.Since(start) > 6*time.Second {
		t.Fatalf("stall abort too slow: %s", time.Since(start))
	}
}

func TestHashFileMatchesHasher(t *testing.T) {
	data := make([]byte, 3*1024*1024+17)
	for i := range data {
		data[i] = byte(i)
	}
	tmp := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	var last int64
	md5Hex, sliceMD5, b64s, err := hashFile(tmp, 1024*1024, func(read, total int64) {
		last = read
	})
	if err != nil {
		t.Fatal(err)
	}
	if last != int64(len(data)) {
		t.Fatalf("hash progress = %d want %d", last, len(data))
	}
	h := cas.NewHasher(1024 * 1024)
	if _, err := h.Write(data); err != nil {
		t.Fatal(err)
	}
	wantMD5, wantSlice, _ := h.Sum()
	if md5Hex != wantMD5 || sliceMD5 != wantSlice || len(b64s) != len(h.SliceB64s()) {
		t.Fatalf("hash mismatch")
	}
}

func TestDlConfigPriority(t *testing.T) {
	// Defaults without env or web setting.
	t.Setenv("Q2T_DL_CONCURRENCY", "")
	t.Setenv("Q2T_DL_PART_MB", "")
	if dlConcurrency(0) != 4 || dlPartSize(0) != 10*1024*1024 {
		t.Fatalf("defaults = %d %d", dlConcurrency(0), dlPartSize(0))
	}

	// Web setting (preferred) applies when env is absent.
	if dlConcurrency(8) != 8 || dlPartSize(2) != 2*1024*1024 {
		t.Fatalf("preferred = %d %d", dlConcurrency(8), dlPartSize(2))
	}

	// Environment variable overrides the web setting.
	t.Setenv("Q2T_DL_CONCURRENCY", "6")
	t.Setenv("Q2T_DL_PART_MB", "4")
	if dlConcurrency(8) != 6 || dlPartSize(2) != 4*1024*1024 {
		t.Fatalf("env override = %d %d", dlConcurrency(8), dlPartSize(2))
	}

	// Clamping.
	t.Setenv("Q2T_DL_CONCURRENCY", "999")
	if dlConcurrency(0) != 16 {
		t.Fatalf("env clamp = %d", dlConcurrency(0))
	}
	t.Setenv("Q2T_DL_CONCURRENCY", "")
	if dlConcurrency(999) != 16 || dlConcurrency(-3) != 4 {
		t.Fatalf("preferred clamp = %d / %d", dlConcurrency(999), dlConcurrency(-3))
	}
}
