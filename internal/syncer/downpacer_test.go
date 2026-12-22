package syncer

import (
	"sync"
	"testing"

	"golang.org/x/time/rate"
)

// newTestPacer isolates a pacer from the process-wide global so tests cannot
// interfere with each other (the pipeline tests share globalDownPacer).
func newTestPacer() *downPacer {
	return &downPacer{ups: map[int64]float64{}, lim: rate.NewLimiter(rate.Limit(downPaceFloorBps), downPaceBurst)}
}

// TestDownPacerFloor: with no uploads flowing (the fill/ramp phase) the shared
// download bucket sits at the floor — high enough to build the prefetch (the
// v0.3.10-era downloads ran at ~4.3 MiB/s while uploads still maxed out),
// low enough to never crowd uploads on small pipes.
func TestDownPacerFloor(t *testing.T) {
	p := newTestPacer()
	lim, h := p.attach()
	if lim != p.lim {
		t.Fatal("attach must return the shared bucket")
	}
	h.report(0)
	h.report(0)
	if got := float64(p.lim.Limit()); got != downPaceFloorBps {
		t.Fatalf("limit with zero uploads = %.2f MiB/s, want the floor %.2f", got/(1<<20), downPaceFloorBps/(1<<20))
	}
}

// TestDownPacerTracksUpload: the bucket limit is 1.3x the aggregate upload
// speed + 1 MiB/s — downloads stay ahead but never hog the pipe.
func TestDownPacerTracksUpload(t *testing.T) {
	p := newTestPacer()
	_, h1 := p.attach()
	_, h2 := p.attach()
	h1.report(3 << 20)
	h2.report(1 << 20)
	want := downPaceMultiplier*(4<<20) + downPaceExtraBps
	if got := float64(p.lim.Limit()); got != want {
		t.Fatalf("limit = %.2f MiB/s, want 1.3x4+1 = %.2f MiB/s", got/(1<<20), want/(1<<20))
	}
	// A faster upload raises the ceiling proportionally.
	h1.report(7 << 20)
	want = downPaceMultiplier*(8<<20) + downPaceExtraBps
	if got := float64(p.lim.Limit()); got != want {
		t.Fatalf("limit = %.2f MiB/s, want %.2f", got/(1<<20), want/(1<<20))
	}
}

// TestDownPacerUnregister: a finished transfer stops counting toward the
// aggregate — otherwise one file's upload would keep the whole bucket wide
// open after it completes.
func TestDownPacerUnregister(t *testing.T) {
	p := newTestPacer()
	_, h1 := p.attach()
	_, h2 := p.attach()
	h1.report(7 << 20)
	h2.report(1 << 20)
	h2.release()
	want := downPaceMultiplier*(7<<20) + downPaceExtraBps
	if got := float64(p.lim.Limit()); got != want {
		t.Fatalf("limit after release = %.2f MiB/s, want %.2f (only the surviving transfer counts)", got/(1<<20), want/(1<<20))
	}
	// A report from a released handle is a no-op, not a resurrection.
	h2.report(99 << 20)
	if got := float64(p.lim.Limit()); got != want {
		t.Fatalf("released handle must not affect the budget: %.2f MiB/s", got/(1<<20))
	}
	h1.release()
	if got := float64(p.lim.Limit()); got != downPaceFloorBps {
		t.Fatalf("empty pacer must sit at the floor: %.2f MiB/s", got/(1<<20))
	}
	// Double release must not panic or corrupt state.
	h1.release()
}

// TestDownPacerNegativeReport: garbage speed samples clamp to zero instead of
// poisoning the aggregate.
func TestDownPacerNegativeReport(t *testing.T) {
	p := newTestPacer()
	_, h := p.attach()
	h.report(-5 << 20)
	if got := float64(p.lim.Limit()); got != downPaceFloorBps {
		t.Fatalf("negative upload must clamp to the floor: %.2f MiB/s", got/(1<<20))
	}
}

// TestDownPacerConcurrent: reporters under lock must never overshoot the
// formula or race the bucket (attach/report/release from many goroutines).
func TestDownPacerConcurrent(t *testing.T) {
	p := newTestPacer()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, h := p.attach()
			for j := 0; j < 50; j++ {
				h.report(float64(j) * (1 << 20))
			}
			h.release()
		}()
	}
	wg.Wait()
	if got := float64(p.lim.Limit()); got != downPaceFloorBps {
		t.Fatalf("after all transfers detach, limit = %.2f MiB/s, want the floor", got/(1<<20))
	}
	p.mu.Lock()
	n := len(p.ups)
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("registry leaked %d entries", n)
	}
}

// TestDownloadLimiterConfiguredWins: a user-configured cap (web 下行限速 /
// Q2T_DOWN_LIMIT_KBPS) keeps the old fixed-limiter semantics and never touches
// the shared pacer.
func TestDownloadLimiterConfiguredWins(t *testing.T) {
	t.Setenv("Q2T_DOWN_LIMIT_KBPS", "")
	lim, pace := downloadLimiterFor(4096)
	if lim == nil || pace != nil {
		t.Fatal("configured cap must return a fixed limiter and no pacer handle")
	}
	if got := float64(lim.Limit()); got != 4096*1024 {
		t.Fatalf("fixed limiter = %.2f MiB/s, want 4 MiB/s", got/(1<<20))
	}
	// The env var also wins over the web setting (project-wide precedence).
	t.Setenv("Q2T_DOWN_LIMIT_KBPS", "8192")
	lim, pace = downloadLimiterFor(4096)
	if pace != nil {
		t.Fatal("env-configured cap must not attach the pacer")
	}
	if got := float64(lim.Limit()); got != 8192*1024 {
		t.Fatalf("env limiter = %.2f MiB/s, want 8 MiB/s", got/(1<<20))
	}
}

// TestDownloadLimiterPaceDefault: with nothing configured, transfers share the
// global adaptive bucket (this is the v0.3.12 behaviour that stops the
// prefetch flood from starving uploads / OOM-killing containers).
func TestDownloadLimiterPaceDefault(t *testing.T) {
	t.Setenv("Q2T_DOWN_LIMIT_KBPS", "")
	t.Setenv("Q2T_DOWN_PACE", "")
	lim, pace := downloadLimiterFor(0)
	if lim == nil || pace == nil {
		t.Fatal("default must attach the shared pacer")
	}
	if lim != globalDownPacer.lim {
		t.Fatal("the returned limiter must be the process-wide shared bucket")
	}
	pace.release()
}

// TestDownloadLimiterKillSwitch: Q2T_DOWN_PACE=0 restores the v0.3.11
// unlimited behaviour for deployments that want the old flood.
func TestDownloadLimiterKillSwitch(t *testing.T) {
	t.Setenv("Q2T_DOWN_LIMIT_KBPS", "")
	t.Setenv("Q2T_DOWN_PACE", "0")
	lim, pace := downloadLimiterFor(0)
	if lim != nil || pace != nil {
		t.Fatal("kill switch must disable pacing entirely (nil limiter = unlimited)")
	}
}

// TestDownloadLimiterRapidNotShared: the caller exempts rapid transfers from
// the pacer; verify the decision helper still honours a configured cap for
// them (rapid + configured cap = fixed limiter).
func TestDownloadLimiterRapidNotShared(t *testing.T) {
	t.Setenv("Q2T_DOWN_LIMIT_KBPS", "")
	t.Setenv("Q2T_DOWN_PACE", "")
	// The rapid exemption lives in streamTransferOrdered; here we only pin that
	// a configured cap still applies (rapid transfers must respect it too).
	lim, pace := downloadLimiterFor(1024)
	if lim == nil || pace != nil {
		t.Fatal("configured cap must win for rapid transfers as well")
	}
}

// TestMemBudgetBlockStoreFallback: newBlockStore's zero-budget fallback must
// agree with memBudget's default (single source of truth).
func TestMemBudgetBlockStoreFallback(t *testing.T) {
	t.Setenv("Q2T_MEM_BUDGET_MB", "")
	if got := newBlockStore(0, "").memBudget; got != defaultMemBudget {
		t.Fatalf("blockStore fallback = %d, want defaultMemBudget %d", got, defaultMemBudget)
	}
}
