package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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

func TestStreamWindowEnv(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "8")
	if streamWindow(0, 3) != 8 {
		t.Fatalf("window = %d", streamWindow(0, 3))
	}
	t.Setenv("Q2T_STREAM_WINDOW", "999")
	if streamWindow(0, 3) != 64 {
		t.Fatalf("clamp = %d", streamWindow(0, 3))
	}
	t.Setenv("Q2T_STREAM_WINDOW", "")
	if streamWindow(0, 5) != 5 {
		t.Fatalf("default falls back to workers = %d", streamWindow(0, 5))
	}
	if streamWindow(3, 5) != 3 {
		t.Fatal("preferred ignored")
	}
	t.Setenv("Q2T_STREAM_WINDOW", "5")
	if streamWindow(3, 9) != 5 {
		t.Fatal("env must beat preferred")
	}
}

func TestMemBudget(t *testing.T) {
	t.Setenv("Q2T_MEM_BUDGET_MB", "128")
	if memBudget(0) != 128<<20 {
		t.Fatalf("env budget = %d", memBudget(0))
	}
	t.Setenv("Q2T_MEM_BUDGET_MB", "")
	if memBudget(128) != 128<<20 {
		t.Fatalf("preferred budget = %d", memBudget(128))
	}
	if memBudget(0) != 64<<20 {
		t.Fatalf("default budget = %d, want 64 MiB (per file; the old 256 default x parallel files OOM-killed small containers)", memBudget(0))
	}
}

func TestSpillDirDefault(t *testing.T) {
	t.Setenv("Q2T_TEMP_DIR", "")
	if got := spillDir("/data"); got != "/data/spill" {
		t.Fatalf("spillDir(/data) = %q, want /data/spill（数据卷是真实磁盘，/tmp 可能是 tmpfs）", got)
	}
	if got := spillDir(""); got != os.TempDir() {
		t.Fatalf("spillDir(empty) = %q, want os.TempDir() fallback（测试环境）", got)
	}
	t.Setenv("Q2T_TEMP_DIR", "/mnt/fast")
	if got := spillDir("/data"); got != "/mnt/fast" {
		t.Fatalf("env override lost: %q", got)
	}
}

func TestCleanupSpill(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "not-spill.bin")
	orphan := filepath.Join(dir, "q2t-spill-123.bin")
	for p, c := range map[string]string{keep: "keep", orphan: "orphan"} {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cleanupSpill(dir)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("孤儿 spill 文件（硬杀残留）必须被清理")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("无关文件不能误删")
	}
	cleanupSpill("") // 空目录参数必须安全无事
}

func TestShortErrUnwrapsURL(t *testing.T) {
	// A net error must surface the real cause (timeout), not the giant URL.
	inner := &url.Error{Op: "Get", URL: "https://dl-pc-zb.example.com/very/long/signed?token=abc", Err: errors.New("net/http: timeout awaiting response headers")}
	got := shortErr(fmt.Errorf("下载分片 3 失败: %w", inner))
	if strings.Contains(got, "token=abc") {
		t.Fatalf("should not leak the signed URL: %q", got)
	}
	if !strings.Contains(got, "timeout awaiting response headers") {
		t.Fatalf("cause missing: %q", got)
	}
	if !strings.Contains(got, "dl-pc-zb.example.com") {
		t.Fatalf("host missing: %q", got)
	}
}

func TestFileParallelConfig(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	if fileParallel(0) != 4 {
		t.Fatalf("default = %d, want 4", fileParallel(0))
	}
	if fileParallel(3) != 3 {
		t.Fatal("preferred ignored")
	}
	if jobFileParallel(8, 2) != 8 {
		t.Fatal("per-job value must beat fallback")
	}
	if jobFileParallel(0, 2) != 2 {
		t.Fatal("legacy fallback ignored")
	}
	if jobFileParallel(16, 2) != 16 {
		t.Fatal("per-job value must not be capped")
	}
	t.Setenv("Q2T_FILE_PARALLEL", "4")
	if jobFileParallel(1, 0) != 4 {
		t.Fatal("env must beat per-job value")
	}
	t.Setenv("Q2T_FILE_PARALLEL", "99")
	if fileParallel(0) != 99 {
		t.Fatal("env must not be capped")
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
