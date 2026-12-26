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

func TestFindCASSameNamePerDirectory(t *testing.T) {
	st := &runState{casNames: map[string]map[string]bool{
		"":    {"a.mp4.cas": true, "notcas.mp4": true},
		"sub": {"x.mkv.cas": true},
	}}
	if got, ok := st.findCAS("", "a.mkv.cas"); !ok || got != "a.mp4.cas" {
		t.Fatalf("same-name find = %q ok=%v", got, ok)
	}
	if got, ok := st.findCAS("", "a.cas"); !ok || got != "a.mp4.cas" {
		t.Fatalf("plain stem find = %q ok=%v", got, ok)
	}
	if _, ok := st.findCAS("", "x.mkv.cas"); ok {
		t.Fatal("different directory must not match")
	}
	if _, ok := st.findCAS("sub", "a.mkv.cas"); ok {
		t.Fatal("different directory must not match (sub)")
	}
	if _, ok := st.findCAS("", "notcas.cas"); ok {
		t.Fatal("non-CAS file must not count as CAS")
	}
}

func TestPrefilterCompletedFilesGateTask(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, _ := logx.New("")
	jobID, err := st.SaveJob(&store.Job{
		Name: "门控", SourcePath: "/根", TargetPath: "/目标", Exts: "mkv,mp4",
		ExternalGate: true, DeleteSource: true, SkipExistingCAS: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	job, _ := st.Job(jobID)
	e := &Engine{st: st, logs: logs}
	now := time.Unix(100, 0)
	// b already has a done record for this exact source.
	bSrc := "/根/b.mkv"
	if err := st.MarkDone(jobID, bSrc, "/目标/b.mkv.cas", 200, now.UnixMilli(), "b.mkv.cas"); err != nil {
		t.Fatal(err)
	}
	files := []sourceFile{
		{entry: quark.Entry{FID: "A", Name: "a.mkv", Size: 100, Modified: now}, src: "/根/a.mkv"},
		{entry: quark.Entry{FID: "B", Name: "b.mkv", Size: 200, Modified: now}, src: "/根/b.mkv"},
		{entry: quark.Entry{FID: "C", Name: "c.mkv", Size: 300, Modified: now}, src: "/根/c.mkv"},
	}
	rs := &runState{
		engine: e, job: job, ar: &ActiveRun{JobID: jobID},
		dirIDs: map[string]string{"": "TROOT"},
		// target already has a.mp4.cas (same-name CAS for source a.mkv)
		casNames: map[string]map[string]bool{"": {"a.mp4.cas": true, "b.mkv.cas": true}},
		ledger:   ledgerFromScan(files, "mkv,mp4", st),
	}
	pending, skipped := e.prefilterCompletedFiles(context.Background(), rs, files)
	if skipped != 2 || len(pending) != 1 || pending[0].entry.Name != "c.mkv" {
		t.Fatalf("prefilter pending=%+v skipped=%d", pending, skipped)
	}
	if ok, _ := st.IsDone(jobID, "/根/a.mkv", 100, now.UnixMilli()); !ok {
		t.Fatal("same-name CAS match must mark source a.mkv done")
	}
	entries := rs.ledger.snapshot()
	hasCAS := map[string]bool{}
	for _, en := range entries {
		hasCAS[en.name] = en.hasCAS
	}
	if !hasCAS["a.mkv"] || !hasCAS["b.mkv"] || hasCAS["c.mkv"] {
		t.Fatalf("ledger hasCAS = %v", hasCAS)
	}
}
