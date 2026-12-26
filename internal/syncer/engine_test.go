package syncer

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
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

func TestActiveRunPerFileProgress(t *testing.T) {
	ar := &ActiveRun{JobName: "demo", Started: time.Now()}
	ar.beginFile("a.mkv", "a.mkv", 1000)
	ar.beginFile("b.mkv", "b.mkv", 3000)
	ar.updateFile("a.mkv", 500, 0, 100, 0)
	ar.updateFile("b.mkv", 1500, 0, 300, 0)
	ar.setFileDetail("a.mkv", "下载中", "stream")

	snap := ar.Snapshot()
	if len(snap.Files) != 2 || snap.Running != 2 {
		t.Fatalf("files/running = %d/%d: %+v", len(snap.Files), snap.Running, snap.Files)
	}
	if snap.Files[0].Name != "a.mkv" || snap.Files[0].Progress != 24 || snap.Files[0].Detail != "下载中" {
		t.Fatalf("file a: %+v", snap.Files[0])
	}
	// weighted aggregate: (500+1500)*94/(2*4000) + 1 = 24
	if snap.Progress != 24 {
		t.Fatalf("aggregate progress = %d, want 24", snap.Progress)
	}
	if snap.DownSpeed != 400 {
		t.Fatalf("aggregate down speed = %v, want 400", snap.DownSpeed)
	}
	// remaining 2000 bytes at 400 B/s -> 5s + 1
	if snap.ETA != 6 {
		t.Fatalf("aggregate eta = %d, want 6", snap.ETA)
	}
	if !strings.Contains(snap.Current, "并行 2 个文件") {
		t.Fatalf("current = %q", snap.Current)
	}

	ar.finishFile("a.mkv", "success")
	snap = ar.Snapshot()
	if snap.Running != 1 || len(snap.Files) != 2 {
		t.Fatalf("after finish running/files = %d/%d", snap.Running, len(snap.Files))
	}
	if snap.Files[0].Progress != 100 || snap.Files[0].Status != "success" {
		t.Fatalf("finished file: %+v", snap.Files[0])
	}
	// a counts as fully moved (2*1000), b moved 1500 -> 3500/(2*4000)*94 + 1 = 42
	if snap.Progress != 42 {
		t.Fatalf("aggregate progress after finish = %d, want 42", snap.Progress)
	}
	if snap.DownSpeed != 300 {
		t.Fatalf("down speed after finish = %v, want 300", snap.DownSpeed)
	}
	if snap.Current != "b.mkv" {
		t.Fatalf("current after finish = %q, want b.mkv", snap.Current)
	}

	ar.finishFile("b.mkv", "success")
	snap = ar.Snapshot()
	if snap.Running != 0 {
		t.Fatalf("running after all finish = %d", snap.Running)
	}
	if snap.Progress != 95 {
		t.Fatalf("aggregate progress after all finish = %d, want 95", snap.Progress)
	}
	if snap.DownSpeed != 0 || snap.UpSpeed != 0 {
		t.Fatalf("speeds after all finish = %v/%v", snap.DownSpeed, snap.UpSpeed)
	}

	// skipped files count as done; failed files keep their partial progress.
	ar.beginFile("c.mkv", "c.mkv", 100)
	ar.beginFile("d.mkv", "d.mkv", 100)
	ar.updateFile("d.mkv", 50, 0, 0, 0)
	ar.finishFile("c.mkv", "skipped")
	ar.finishFile("d.mkv", "failed")
	snap = ar.Snapshot()
	if snap.Running != 0 {
		t.Fatalf("running with failed/skipped = %d", snap.Running)
	}
	// moved: a 2000 + b 6000 + c 200 + d 50 = 8250; totalSize 4200 -> 1 + 8250*94/8400 = 93
	if snap.Progress != 93 {
		t.Fatalf("aggregate progress with skipped/failed = %d, want 93", snap.Progress)
	}
	if snap.Files[3].Status != "failed" || snap.Files[3].Progress != 24 {
		t.Fatalf("failed file: %+v", snap.Files[3])
	}
}

func TestActiveRunUploadProgress(t *testing.T) {
	ar := &ActiveRun{JobName: "up", Started: time.Now()}
	ar.beginFile("x.mkv", "x.mkv", 1000)
	ar.updateFile("x.mkv", 1000, 1000, 0, 200)
	ar.setFileProgress("x.mkv", 95)
	snap := ar.Snapshot()
	if len(snap.Files) != 1 {
		t.Fatalf("files = %+v", snap.Files)
	}
	f := snap.Files[0]
	if f.Down != 1000 || f.Up != 1000 || f.DownSpeed != 0 || f.UpSpeed != 200 {
		t.Fatalf("file progress = %+v", f)
	}
	if f.ETA != 0 {
		t.Fatalf("file eta = %d, want 0", f.ETA)
	}
	if snap.UpSpeed != 200 || snap.Progress != 95 {
		t.Fatalf("aggregate = %d / %v", snap.Progress, snap.UpSpeed)
	}
}

func TestActiveRunSnapshotJSON(t *testing.T) {
	ar := &ActiveRun{JobName: "demo", Started: time.Now()}
	ar.beginFile("x.mkv", "x.mkv", 100)
	ar.beginFile("y.mkv", "y.mkv", 200)
	ar.updateFile("x.mkv", 50, 0, 10, 0)
	ar.updateFile("y.mkv", 100, 0, 20, 0)
	b, err := json.Marshal(ar.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	files, ok := m["files"].([]any)
	if !ok || len(files) != 2 {
		t.Fatalf("files json = %v", m["files"])
	}
	f := files[0].(map[string]any)
	for _, k := range []string{"name", "path", "size", "progress", "phase", "eta", "down", "up", "downSpeed", "upSpeed", "rapid", "status", "detail"} {
		if _, ok := f[k]; !ok {
			t.Fatalf("file json missing %q: %v", k, f)
		}
	}
	if m["running"].(float64) != 2 {
		t.Fatalf("running json = %v", m["running"])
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

// TestMonitorLoopOnlyRunsWithWork: continuous monitor scans but creates no
// runs while there is no work, and runs only when hasWork reports true.
func TestMonitorLoopOnlyRunsWithWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	runs, scans := 0, 0
	work := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMonitorLoop(ctx, 10*time.Millisecond, func() bool { return false }, func() bool {
			mu.Lock()
			defer mu.Unlock()
			scans++
			return work
		}, func() {
			mu.Lock()
			runs++
			mu.Unlock()
		})
	}()
	time.Sleep(70 * time.Millisecond)
	mu.Lock()
	if runs != 0 || scans == 0 {
		mu.Unlock()
		cancel()
		t.Fatalf("idle monitor runs=%d scans=%d, want runs=0 scans>0", runs, scans)
	}
	work = true
	mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if runs < 2 {
		t.Fatalf("monitor runs = %d, want >= 2", runs)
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
		runMonitorLoop(ctx, 10*time.Millisecond, func() bool { return true }, func() bool { return false }, func() {})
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

func TestJobCronTakesPriorityOverGlobal(t *testing.T) {
	if got := jobCronExpr(store.Job{Cron: "0 3 * * *"}, "0 */6 * * *"); got != "0 3 * * *" {
		t.Fatalf("job cron should win, got %q", got)
	}
	if got := jobCronExpr(store.Job{}, "0 */6 * * *"); got != "0 */6 * * *" {
		t.Fatalf("empty job cron should fall back global, got %q", got)
	}
	if got := jobCronExpr(store.Job{Cron: " "}, ""); got != "" {
		t.Fatalf("no cron should be empty, got %q", got)
	}
}
