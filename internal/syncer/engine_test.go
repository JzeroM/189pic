package syncer

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAllowedExt(t *testing.T) {
	cases := []struct {
		name string
		exts string
		want bool
	}{
		{"movie.mkv", "", true},
		{"movie.MKV", "mp4,mkv", true},
		{"movie.mp4", ".MP4;mkv", true},
		{"movie.txt", "mp4,mkv", false},
		{"noext", "", false},
		{"anything.bin", "*", true},
		{"动画 01.ts", "ts", true},
	}
	for _, c := range cases {
		if got := allowedExt(c.name, c.exts); got != c.want {
			t.Errorf("allowedExt(%q,%q) = %v, want %v", c.name, c.exts, got, c.want)
		}
	}
}

func TestIgnorable(t *testing.T) {
	for _, name := range []string{"a.cas", "A.CAS", ".hidden.mp4", "a.mp4.part", "x.tmp", "y.downloading"} {
		if !isIgnorable(name) {
			t.Errorf("%q should be ignored", name)
		}
	}
	for _, name := range []string{"a.mp4", "电影.mkv", "b.ts"} {
		if isIgnorable(name) {
			t.Errorf("%q should not be ignored", name)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:                       "0 B",
		1023:                    "1023 B",
		1024:                    "1.00 KiB",
		10478655095:             "9.76 GiB",
		1999 * 50 * 1024 * 1024: "97.61 GiB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateCron(t *testing.T) {
	valid := []string{"", "0 * * * *", "0 */6 * * *", "*/15 * * * *", "@daily", "30 2 * * *"}
	for _, expr := range valid {
		if err := ValidateCron(expr); err != nil {
			t.Errorf("ValidateCron(%q) = %v", expr, err)
		}
	}
	for _, expr := range []string{"not cron", "0 0 0 0 0 0 0"} {
		if err := ValidateCron(expr); err == nil {
			t.Errorf("ValidateCron(%q) unexpectedly valid", expr)
		}
	}
}

func TestActiveRunSnapshot(t *testing.T) {
	ar := &ActiveRun{JobName: "demo", Started: time.Now()}
	ar.setTotal(3)
	ar.setCurrent("a.mp4")
	ar.setProgress(42)
	ar.addResult("success", 100)
	ar.addResult("skipped", 50)
	ar.addResult("failed", 10)
	snap := ar.Snapshot()
	if snap.Total != 3 || snap.OK != 1 || snap.Skipped != 1 || snap.Failed != 1 {
		t.Fatalf("snapshot counters: %+v", snap)
	}
	if snap.Bytes != 100 || snap.Progress != 42 || snap.Current != "a.mp4" {
		t.Fatalf("snapshot fields: %+v", snap)
	}
	ar.setProgress(300)
	if ar.Snapshot().Progress != 100 {
		t.Fatalf("progress not clamped")
	}

	ar.setSpeed(8*1024*1024, 3*1024*1024)
	ar.setRapid(true)
	snap = ar.Snapshot()
	if snap.DownSpeed != 8*1024*1024 || snap.UpSpeed != 3*1024*1024 || !snap.Rapid {
		t.Fatalf("speed/rapid = %v/%v/%v", snap.DownSpeed, snap.UpSpeed, snap.Rapid)
	}
	ar.setSpeed(0, 0)
	ar.setRapid(false)
	snap = ar.Snapshot()
	if snap.DownSpeed != 0 || snap.UpSpeed != 0 || snap.Rapid {
		t.Fatalf("reset = %v/%v/%v", snap.DownSpeed, snap.UpSpeed, snap.Rapid)
	}
}

func TestUploadLogIntervalEnv(t *testing.T) {
	t.Setenv("Q2T_UPLOAD_LOG_INTERVAL", "3")
	if got := uploadLogInterval(); got != 3*time.Second {
		t.Fatalf("interval = %s", got)
	}
	t.Setenv("Q2T_UPLOAD_LOG_INTERVAL", "")
	if got := uploadLogInterval(); got != 15*time.Second {
		t.Fatalf("default = %s", got)
	}
}

func TestTriggerText(t *testing.T) {
	if triggerText("manual") != "手动" || !strings.Contains(triggerText("cron"), "定时") {
		t.Fatal("trigger text mismatch")
	}
	if triggerText("interval") != "间隔" || triggerText("watch") != "监控" {
		t.Fatal("interval/watch trigger text mismatch")
	}
}

// TestWatchLoopContinuous: interval 0 keeps rerunning until cancelled.
func TestWatchLoopContinuous(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	runs := 0
	done := make(chan struct{})
	go func() {
		runWatchLoop(ctx, 0, 10*time.Millisecond, func() bool { return false }, func() {
			mu.Lock()
			runs++
			n := runs
			mu.Unlock()
			if n >= 3 {
				cancel()
				select {
				case <-done:
				default:
					close(done)
				}
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("continuous loop did not rerun")
	}
	mu.Lock()
	defer mu.Unlock()
	if runs < 3 {
		t.Fatalf("runs = %d, want >= 3", runs)
	}
}

// TestWatchLoopInterval: fires on ticks and skips while busy.
func TestWatchLoopInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	runs := 0
	busy := true
	go runWatchLoop(ctx, 15*time.Millisecond, time.Millisecond,
		func() bool {
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
		func() {
			mu.Lock()
			runs++
			mu.Unlock()
		})

	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	busyRuns := runs
	busy = false
	mu.Unlock()
	if busyRuns != 0 {
		t.Fatalf("loop started runs while busy: %d", busyRuns)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs == 0 {
		t.Fatal("loop never ran when idle")
	}
}

// TestWatchLoopStopsOnCancel: the loop must exit promptly.
func TestWatchLoopStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runWatchLoop(ctx, 0, 10*time.Millisecond, func() bool { return true }, func() {})
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watch loop did not stop on cancel")
	}
}
