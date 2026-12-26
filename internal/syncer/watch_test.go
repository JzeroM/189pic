package syncer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func TestWatchHasWorkIgnoresDoneCoolingAndDetectsChanges(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, _ := logx.New("")
	tree := newFakeQuarkTree()
	tree.addDir("0", "ROOT", "根")
	tree.addFile("ROOT", "F1", "movie.mkv", 100)
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	e := &Engine{st: st, logs: logs, active: map[int64]*ActiveRun{}, cooldownUntil: map[string]time.Time{}, watchErrSeen: map[int64]watchScanError{}, quarkCli: q}
	jobID, err := st.SaveJob(&store.Job{Name: "监控", SourcePath: "/根", TargetPath: "/目标", Exts: "mkv,mp4", Enabled: true, TriggerMode: "interval", IntervalMinutes: 0})
	if err != nil {
		t.Fatal(err)
	}
	job, _ := st.Job(jobID)
	has, err := e.checkWatchWork(job)
	if err != nil || !has {
		t.Fatalf("initial work = %v err=%v", has, err)
	}
	files, err := e.scan(context.Background(), q, "ROOT", job)
	if err != nil || len(files) != 1 {
		t.Fatalf("scan = %+v err=%v", files, err)
	}
	f := files[0]
	targetPath := "/目标/movie.mkv.cas"
	if err := st.MarkDone(jobID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli(), "movie.mkv.cas"); err != nil {
		t.Fatal(err)
	}
	has, err = e.checkWatchWork(job)
	if err != nil || has {
		t.Fatalf("done file should not trigger: has=%v err=%v", has, err)
	}
	// Clear done + cooling file: still no run.
	if err := st.ClearDone(jobID); err != nil {
		t.Fatal(err)
	}
	e.markCooldown(jobID, f.entry.FID, time.Hour)
	has, err = e.checkWatchWork(job)
	if err != nil || has {
		t.Fatalf("cooling file should not trigger: has=%v err=%v", has, err)
	}
	// New/changed file after cooldown expiry triggers again.
	e.clearCooldown(jobID, f.entry.FID)
	tree.remove("F1")
	tree.addFile("ROOT", "F2", "movie.mkv", 200)
	has, err = e.checkWatchWork(job)
	if err != nil || !has {
		t.Fatalf("changed file should trigger: has=%v err=%v", has, err)
	}
}
