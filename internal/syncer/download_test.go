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
		nil,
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

	hashes, err := hashFile(tmp, cas.DefaultSliceSize, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	wantMD5, wantSlice, _ := h.Sum()
	if hashes.MD5 != wantMD5 || hashes.SliceMD5 != wantSlice || len(hashes.SliceB64s) != len(h.SliceB64s()) {
		t.Fatalf("hash mismatch: %s/%s vs %s/%s", hashes.MD5, hashes.SliceMD5, wantMD5, wantSlice)
	}
}

func TestDownloadRangedError(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "out.bin")
	err := downloadRanged(context.Background(), tmp, 1024, 512, 2,
		func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
			return nil, fmt.Errorf("boom")
		}, nil, nil, nil)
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
		testOpenRange(srv), nil, nil, nil)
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
	hashes, err := hashFile(tmp, 1024*1024, func(read, total int64) {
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
	if hashes.MD5 != wantMD5 || hashes.SliceMD5 != wantSlice || len(hashes.SliceB64s) != len(h.SliceB64s()) {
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

// ---- resume (断点续传) ----

func TestResumeStateBasics(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "dl-x.part")
	if err := os.WriteFile(tmp, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}

	rs := loadResume(tmp, 100)
	if rs != nil {
		t.Fatal("no manifest yet, want nil")
	}

	fresh := newResume(tmp, 100, partialSource{JobID: 1, Name: "x.bin", Size: 100})
	if fresh.covers(0, 49) {
		t.Fatal("fresh state covers nothing")
	}
	if err := fresh.mark(0, 49); err != nil {
		t.Fatal(err)
	}
	if !fresh.covers(0, 49) || fresh.covers(0, 50) {
		t.Fatal("covers wrong")
	}
	if fresh.completedBytes() != 50 {
		t.Fatalf("completedBytes = %d", fresh.completedBytes())
	}

	loaded := loadResume(tmp, 100)
	if loaded == nil || !loaded.covers(0, 49) {
		t.Fatalf("reload failed: %+v", loaded)
	}

	// Wrong size must not resume.
	if loadResume(tmp, 200) != nil {
		t.Fatal("size mismatch must not resume")
	}

	discardPartial(tmp)
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("temp file not removed")
	}
	if _, err := os.Stat(resumeManifest(tmp)); !os.IsNotExist(err) {
		t.Fatal("manifest not removed")
	}
}

// TestDownloadRangedResume: a failed run leaves resumable ranges and the next
// run only fetches the missing ones.
func TestDownloadRangedResume(t *testing.T) {
	payload := make([]byte, 6*1024*1024)
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}
	srv := rangeTestServer(t, payload)

	tmp := filepath.Join(t.TempDir(), "dl-r.part")
	const partSize = int64(1024 * 1024)

	// Round 1: succeed for two parts, then fail.
	var mu sync.Mutex
	var round1Ranges []string
	calls := 0
	failing := func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 2 {
			return nil, fmt.Errorf("network down")
		}
		mu.Lock()
		round1Ranges = append(round1Ranges, fmt.Sprintf("%d-%d", start, end))
		mu.Unlock()
		return testOpenRange(srv)(ctx, start, end)
	}
	rs := newResume(tmp, int64(len(payload)), partialSource{JobID: 1, Name: "r.bin", Size: int64(len(payload))})
	err := downloadRanged(context.Background(), tmp, int64(len(payload)), partSize, 1,
		failing, nil, nil, rs)
	if err == nil {
		t.Fatal("round 1 should fail")
	}
	if rs.completedBytes() != 2*partSize {
		t.Fatalf("completed after failure = %d", rs.completedBytes())
	}

	// Round 2: resume and only request the missing ranges.
	resumed := loadResume(tmp, int64(len(payload)))
	if resumed == nil {
		t.Fatal("resume state lost")
	}
	var round2Ranges []string
	ok := func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
		mu.Lock()
		round2Ranges = append(round2Ranges, fmt.Sprintf("%d-%d", start, end))
		mu.Unlock()
		return testOpenRange(srv)(ctx, start, end)
	}
	if err := downloadRanged(context.Background(), tmp, int64(len(payload)), partSize, 1,
		ok, nil, nil, resumed); err != nil {
		t.Fatalf("round 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(round2Ranges) != 4 {
		t.Fatalf("round 2 fetched %v, want only the 4 missing parts", round2Ranges)
	}
	for _, r := range round2Ranges {
		if r == "0-1048575" || r == "1048576-2097151" {
			t.Fatalf("re-fetched completed range %s", r)
		}
	}

	got, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("resumed file content differs")
	}
	// Content correctness implies the hashes of a resumed download are the
	// same as a single-pass download.
	hashes, err := hashFile(tmp, cas.DefaultSliceSize, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	wantMD5, wantSlice, _ := h.Sum()
	if hashes.MD5 != wantMD5 || hashes.SliceMD5 != wantSlice {
		t.Fatal("resumed download hashes differ")
	}
}

// TestDownloadRangedResumeAllDone: a fully downloaded file is not re-fetched.
func TestDownloadRangedResumeAllDone(t *testing.T) {
	payload := bytes.Repeat([]byte("ab"), 512*1024)
	srv := rangeTestServer(t, payload)
	tmp := filepath.Join(t.TempDir(), "dl-full.part")

	rs := newResume(tmp, int64(len(payload)), partialSource{JobID: 1, Name: "f.bin", Size: int64(len(payload))})
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rs.mark(0, int64(len(payload))-1); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	requests := 0
	counting := func(ctx context.Context, start, end int64) (io.ReadCloser, error) {
		mu.Lock()
		requests++
		mu.Unlock()
		return testOpenRange(srv)(ctx, start, end)
	}
	if err := downloadRanged(context.Background(), tmp, int64(len(payload)), 256*1024, 2,
		counting, nil, nil, rs); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 0 {
		t.Fatalf("re-downloaded %d ranges of a complete file", requests)
	}
}

// TestProgressAggReportsTotalSpeed: the speed is the combined total of all
// workers, and resumed (seeded) bytes never inflate it.
func TestProgressAggSeedNotCountedInSpeed(t *testing.T) {
	type rep struct {
		read  int64
		total int64
		speed float64
	}
	var reps []rep
	agg := newProgressAgg(1000, 400, func(read, total int64, speed float64) {
		reps = append(reps, rep{read, total, speed})
	})
	agg.report() // first report: no new bytes, no bogus speed
	if len(reps) != 1 {
		t.Fatalf("reports = %d", len(reps))
	}
	if reps[0].speed != 0 {
		t.Fatalf("first report speed = %v, want 0", reps[0].speed)
	}
	if reps[0].read != 400 {
		t.Fatalf("seed not visible in progress: %d", reps[0].read)
	}

	time.Sleep(120 * time.Millisecond)
	agg.add(60) // simulated combined bytes from several workers
	agg.report()
	last := reps[len(reps)-1]
	// 60 bytes in ~0.12s ≈ 500 B/s; the 400 seeded bytes must not be counted.
	if last.speed > 1500 {
		t.Fatalf("speed %v counts the resume seed", last.speed)
	}
	if last.read != 460 {
		t.Fatalf("read = %d", last.read)
	}
}

// TestSpeedReaderNoSpeedSpike: the very first window must not divide by ~0.
func TestSpeedReaderNoSpeedSpike(t *testing.T) {
	var speeds []float64
	src := bytes.NewReader(make([]byte, 4096))
	r := newSpeedReader(src, 4096, nil, func(read, total int64, speed float64) {
		speeds = append(speeds, speed)
	})
	r.tick = 0 // force a report on the first read
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	for i, s := range speeds {
		if s > 10*1024*1024 { // 10 MiB/s is physically absurd for 4 KiB
			t.Fatalf("report %d has spike speed %v", i, s)
		}
	}
}
