package syncer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

func newPauseEngine(t *testing.T) (*Engine, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logs, err := logx.New(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logs.Close)
	if err := st.UpdateConfig(func(c *store.Config) { c.TempDir = filepath.Join(dir, "tmp") }); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	return New(st, logs), st, filepath.Join(dir, "tmp")
}

func runCount(t *testing.T, st *store.Store, jobID int64) int {
	t.Helper()
	runs, err := st.Runs(jobID, 100)
	if err != nil {
		t.Fatal(err)
	}
	return len(runs)
}

// TestSchedulerSkipsPausedJobs is the regression test for "停止后还自动触发":
// once a job is paused, the watch/interval/cron triggers must not fire.
func TestSchedulerSkipsPausedJobs(t *testing.T) {
	e, st, _ := newPauseEngine(t)
	id, err := st.SaveJob(&store.Job{
		Name: "watch", SourcePath: "/a", TargetPath: "/b",
		Enabled: true, TriggerMode: "interval", Threads: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.ReloadScheduler() // arm the watcher for the new job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runCount(t, st, id) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if runCount(t, st, id) == 0 {
		t.Fatal("watch job never fired")
	}

	// Pause: the watcher is torn down and no further runs may appear.
	job, _ := st.Job(id)
	job.Paused = true
	if _, err := st.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	e.ReloadScheduler()
	before := runCount(t, st, id)
	time.Sleep(700 * time.Millisecond)
	if after := runCount(t, st, id); after != before {
		t.Fatalf("paused job still triggers: %d -> %d runs", before, after)
	}

	// "立即运行" clears the pause and restores the schedule.
	if _, err := e.StartRun(id, "run"); err != nil {
		t.Fatal(err)
	}
	job, _ = st.Job(id)
	if job.Paused {
		t.Fatal("StartRun(run) must clear the pause")
	}
}
