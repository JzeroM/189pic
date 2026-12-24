package syncer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

// resetConnState clears the process-wide limiter + demand registry so each
// test starts from the same baseline (they all touch package globals).
func resetConnState(t *testing.T) {
	t.Helper()
	clean := func() {
		connMu.Lock()
		connLim, connN, cfgMaxN = nil, 0, 0
		connMu.Unlock()
		connDemandMu.Lock()
		connDemand = map[int64]int{}
		connDemandMu.Unlock()
	}
	clean()
	t.Cleanup(clean)
}

// TestDefaultMaxConnIs64: with no env var and no web setting the budget is the
// documented default (it used to be 16, which the per-job parallel file count
// outgrew as soon as it became configurable).
func TestDefaultMaxConnIs64(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "")
	if got := effectiveMaxConn(0); got != defaultMaxConn {
		t.Fatalf("effectiveMaxConn(0) = %d, want %d", got, defaultMaxConn)
	}
	if got := effectiveMaxConn(0); got != 64 {
		t.Fatalf("effectiveMaxConn(0) = %d, want the documented 64", got)
	}
	if got := currentMaxConn(); got != defaultMaxConn {
		t.Fatalf("currentMaxConn() = %d, want %d", got, defaultMaxConn)
	}
}

// TestMaxConnEnvPrecedence pins the project-wide precedence
// 环境变量 > 网页设置 > 默认值: maxConn used to be the one setting where the
// web value silently beat the environment variable.
func TestMaxConnEnvPrecedence(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "64")
	if got := effectiveMaxConn(32); got != 64 {
		t.Fatalf("effectiveMaxConn(config=32) with env=64 = %d, want env to win (64)", got)
	}
	if got := currentMaxConn(); got != 64 {
		t.Fatalf("currentMaxConn() = %d, want 64", got)
	}
	t.Setenv("Q2T_MAX_CONN", "")
	if got := effectiveMaxConn(32); got != 32 {
		t.Fatalf("effectiveMaxConn(config=32) without env = %d, want 32", got)
	}
}

// TestMaxConnEnvClamped: the env var shares the web form's 0..128 ceiling —
// it used to accept any positive value.
func TestMaxConnEnvClamped(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "9999")
	if got := effectiveMaxConn(0); got != store.MaxConnLimit {
		t.Fatalf("effectiveMaxConn(env=9999) = %d, want %d", got, store.MaxConnLimit)
	}
	t.Setenv("Q2T_MAX_CONN", "0") // 0 / non-numeric falls through to config
	if got := effectiveMaxConn(500); got != store.MaxConnLimit {
		t.Fatalf("effectiveMaxConn(config=500) = %d, want %d", got, store.MaxConnLimit)
	}
	if got := effectiveMaxConn(24); got != 24 {
		t.Fatalf("effectiveMaxConn(config=24) = %d, want 24", got)
	}
}

// TestMaxConnNoRebuildFlapping: both setGlobalMaxConn and globalConnLimiter
// must resolve through effectiveMaxConn, otherwise alternating them (what the
// per-file pipeline does) rebuilds the pool on every file and in-flight
// requests Release into a pool they never Acquired from.
func TestMaxConnNoRebuildFlapping(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "64")
	setGlobalMaxConn(32)
	first := globalConnLimiter()
	if first == nil {
		t.Fatal("limiter must exist")
	}
	for i := 0; i < 10; i++ {
		setGlobalMaxConn(32)
		if got := globalConnLimiter(); got != first {
			t.Fatalf("limiter rebuilt on iteration %d (%p != %p)", i, got, first)
		}
	}
	// A real config change still rebuilds (existing behaviour) — and only when
	// the env var is not pinning the value.
	t.Setenv("Q2T_MAX_CONN", "")
	setGlobalMaxConn(48)
	if got := globalConnLimiter(); got == first {
		t.Fatal("a changed limit must rebuild the limiter")
	}
}

// TestConnCapacityWarnsWhenOversubscribed: registering more demand than the
// budget logs a warning instead of silently queueing requests.
func TestConnCapacityWarnsWhenOversubscribed(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "4")
	logs, err := logx.New("")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{logs: logs}

	e.acquireConnCapacity(1, 5, 3) // 15 > 4
	entries, _ := logs.Entries(0, 1, 100)
	warned := false
	for _, en := range entries {
		if en.Level == "WARN" && strings.Contains(en.Message, "超过上限") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("oversubscribed demand must warn; entries = %+v", entries)
	}

	// Dropping the demand removes the oversubscription for the next job.
	e.releaseConnCapacity(1)
	e.acquireConnCapacity(2, 1, 1)
	entries, _ = logs.Entries(0, 2, 100)
	for _, en := range entries {
		if en.Level == "WARN" && strings.Contains(en.Message, "超过上限") {
			t.Fatalf("a single 1-slot job must not warn: %+v", en)
		}
	}
	e.releaseConnCapacity(2)

	connDemandMu.Lock()
	left := len(connDemand)
	connDemandMu.Unlock()
	if left != 0 {
		t.Fatalf("demand registry not cleaned up: %d entries", left)
	}
}

// TestEffectiveMaxConnMatchesStoreCeiling: the web form and the env var share
// one ceiling constant (single source of truth).
func TestEffectiveMaxConnMatchesStoreCeiling(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "")
	if store.MaxConnLimit != 128 {
		t.Fatalf("MaxConnLimit = %d, want 128", store.MaxConnLimit)
	}
	if got := clampMaxConn(store.MaxConnLimit + 100); got != store.MaxConnLimit {
		t.Fatalf("clampMaxConn(%d) = %d, want %d", store.MaxConnLimit+100, got, store.MaxConnLimit)
	}
}

func TestQueueClampsReadConcurrencyToBudget(t *testing.T) {
	resetConnState(t)
	t.Setenv("Q2T_MAX_CONN", "4")
	t.Setenv("Q2T_READ_CONCURRENCY", "3")
	t.Setenv("Q2T_FILE_PARALLEL", "")
	logs, err := logx.New("")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{logs: logs}
	files := testQueueFiles("", "a.mkv")
	ar := &ActiveRun{JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 2)
	st := &runState{job: &store.Job{ID: 1, FileParallel: 2}, ar: ar}
	var gotReadN int
	e.runFileQueueWith(context.Background(), st, files, func(ctx context.Context, st *runState, f sourceFile) string {
		gotReadN = st.ar.getJobReadN()
		return "success"
	})
	if gotReadN != 2 {
		t.Fatalf("readN = %d, want 2 (maxConn 4 / parallel 2)", gotReadN)
	}
}
