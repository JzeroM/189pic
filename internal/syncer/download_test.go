package syncer

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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
