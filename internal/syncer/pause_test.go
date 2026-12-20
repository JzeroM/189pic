package syncer

import (
	"context"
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

// TestStartRunResumeDoesNotUnpause: 续传 must not touch the pause state.
func TestStartRunResumeDoesNotUnpause(t *testing.T) {
	e, st, _ := newPauseEngine(t)
	id, _ := st.SaveJob(&store.Job{
		Name: "p", SourcePath: "/a", TargetPath: "/b",
		Enabled: true, TriggerMode: "interval", Paused: true, Threads: 3,
	})
	if _, err := e.StartRun(id, "resume"); err != nil {
		t.Fatal(err)
	}
	job, _ := st.Job(id)
	if !job.Paused {
		t.Fatal("resume must keep the pause")
	}
}

// TestPartialLifecycle: per-job attribution, summary and delete cleanup.
func TestPartialLifecycle(t *testing.T) {
	e, _, tmpDir := newPauseEngine(t)

	mk := func(jobID int64, fid string, size int64, doneEnd int64) string {
		src := partialSource{JobID: jobID, FID: fid, Name: fid + ".bin", Size: size}
		tmpPath := filepath.Join(tmpDir, partialPrefix(jobID)+fid+"-1-1.part")
		if err := writeTestFile(tmpPath, size); err != nil {
			t.Fatal(err)
		}
		rs := newResume(tmpPath, size, src)
		if doneEnd >= 0 {
			if err := rs.mark(0, doneEnd); err != nil {
				t.Fatal(err)
			}
		}
		return tmpPath
	}
	p1 := mk(1, "aaa", 1000, 499) // 500 bytes done
	mk(1, "bbb", 2000, -1)        // nothing done
	mk(2, "ccc", 3000, 999)       // another job

	if sum := e.PartialSummary(1); sum.Files != 2 || sum.Bytes != 500 {
		t.Fatalf("summary job1 = %+v", sum)
	}
	if sum := e.PartialSummary(2); sum.Files != 1 || sum.Bytes != 1000 {
		t.Fatalf("summary job2 = %+v", sum)
	}

	partials := e.listPartials(1)
	if len(partials) != 2 {
		t.Fatalf("partials job1 = %d", len(partials))
	}
	for _, p := range partials {
		if p.Source.JobID != 1 {
			t.Fatalf("wrong attribution: %+v", p.Source)
		}
	}

	e.DeletePartials(1)
	if sum := e.PartialSummary(1); sum.Files != 0 {
		t.Fatalf("job1 partials not cleaned: %+v", sum)
	}
	if sum := e.PartialSummary(2); sum.Files != 1 {
		t.Fatalf("job2 partials must survive: %+v", sum)
	}
	if loadResume(p1, 1000) != nil {
		t.Fatal("expected manifest removed")
	}
}

// TestPartialsAsFilesDropsInvalidSource: a partial whose source cannot be
// verified is discarded, never resumed into a CAS.
func TestPartialsAsFilesDropsInvalidSource(t *testing.T) {
	e, _, tmpDir := newPauseEngine(t)
	tmpPath := filepath.Join(tmpDir, partialPrefix(7)+"bad-1-1.part")
	if err := writeTestFile(tmpPath, 10); err != nil {
		t.Fatal(err)
	}
	newResume(tmpPath, 10, partialSource{JobID: 7, Name: "bad.bin", Size: 10}) // empty FID

	files, err := e.partialsAsFiles(context.Background(), nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("invalid partial must be dropped, got %+v", files)
	}
	if sum := e.PartialSummary(7); sum.Files != 0 {
		t.Fatalf("dropped partial must be discarded: %+v", sum)
	}
}

func writeTestFile(path string, size int64) error {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	return os.WriteFile(path, data, 0o644)
}
