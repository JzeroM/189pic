package syncer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestStallGuardAbortsStalledHTTPBody reproduces the stuck-run bug: a
// transfer whose connection goes silent must be aborted instead of hanging.
func TestStallGuardAbortsStalledHTTPBody(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("some initial bytes"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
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
		t.Fatalf("stall abort took %s", elapsed)
	}
	if serr := guard.stalledErr(); serr == nil || !strings.Contains(serr.Error(), "停滞") {
		t.Fatalf("stalledErr = %v", serr)
	}
}

func TestStallGuardPassesActiveTransfer(t *testing.T) {
	payload := strings.Repeat("x", 256*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload))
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

func TestStallTimeoutEnv(t *testing.T) {
	t.Setenv("Q2T_STALL_TIMEOUT", "90")
	if got := stallTimeout(); got != 90*time.Second {
		t.Fatalf("stallTimeout = %s", got)
	}
	t.Setenv("Q2T_STALL_TIMEOUT", "")
	if got := stallTimeout(); got != 60*time.Second {
		t.Fatalf("stallTimeout default = %s", got)
	}
}

func TestDlConfigPriority(t *testing.T) {
	t.Setenv("Q2T_DL_CONCURRENCY", "")
	if dlConcurrency(0) != 4 {
		t.Fatalf("default = %d", dlConcurrency(0))
	}
	if dlConcurrency(8) != 8 {
		t.Fatalf("preferred = %d", dlConcurrency(8))
	}
	t.Setenv("Q2T_DL_CONCURRENCY", "6")
	if dlConcurrency(8) != 6 {
		t.Fatalf("env override = %d", dlConcurrency(8))
	}
	t.Setenv("Q2T_DL_CONCURRENCY", "999")
	if dlConcurrency(0) != 16 {
		t.Fatalf("clamp = %d", dlConcurrency(0))
	}
}

func TestStreamWindowEnv(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "8")
	if streamWindow(0) != 8 {
		t.Fatalf("window = %d", streamWindow(0))
	}
	t.Setenv("Q2T_STREAM_WINDOW", "999")
	if streamWindow(0) != 64 {
		t.Fatalf("clamp = %d", streamWindow(0))
	}
	t.Setenv("Q2T_STREAM_WINDOW", "")
	if streamWindow(0) != 16 {
		t.Fatalf("default = %d", streamWindow(0))
	}
	if streamWindow(3) != 3 {
		t.Fatal("preferred ignored")
	}
	t.Setenv("Q2T_STREAM_WINDOW", "5")
	if streamWindow(3) != 5 {
		t.Fatal("env must beat preferred")
	}
}

func TestFileParallelConfig(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	if fileParallel(0) != 2 {
		t.Fatalf("default = %d", fileParallel(0))
	}
	if fileParallel(3) != 3 {
		t.Fatal("preferred ignored")
	}
	t.Setenv("Q2T_FILE_PARALLEL", "4")
	if fileParallel(1) != 4 {
		t.Fatal("env must beat preferred")
	}
	t.Setenv("Q2T_FILE_PARALLEL", "99")
	if fileParallel(0) != 4 {
		t.Fatal("clamp to 4")
	}
}

func TestHumanSpeed(t *testing.T) {
	if got := humanSpeed(1024 * 1024); got != "1.00 MiB/s" {
		t.Fatalf("humanSpeed = %q", got)
	}
}

func TestStreamETA(t *testing.T) {
	if streamETA(100, 100, 100, 1, 1) != 0 {
		t.Fatal("complete transfer should have 0 eta")
	}
	if streamETA(100, 50, 0, 10, 0) != 6 { // (100-50)/10 = 5s + 1
		t.Fatalf("eta = %d", streamETA(100, 50, 0, 10, 0))
	}
	if streamETA(100, 0, 0, 0, 0) != -1 {
		t.Fatal("unknown speeds should be -1")
	}
}
