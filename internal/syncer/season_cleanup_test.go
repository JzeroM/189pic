package syncer

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func newGateSeasonFixture(t *testing.T) (*Engine, *store.Store, *fakeQuarkTree, int64) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tree := newFakeQuarkTree()
	tree.addDir("0", "C", "cas")
	tree.addDir("C", "SHOW", "怪奇物语")
	tree.addDir("SHOW", "S1", "season 1")
	tree.addDir("SHOW", "S2", "season 2")
	tree.addFile("S1", "F1", "E01.mkv", 100)
	tree.addFile("S1", "F2", "E02.mkv", 200)
	tree.addFile("S1", "R1", "notes.txt", 10)
	tree.addFile("S2", "F3", "E01.mkv", 300)
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{st: st, logs: logs, quarkCli: q}
	jobID, err := st.SaveJob(&store.Job{
		Name: "追更", SourcePath: "/cas", TargetPath: "/t", Exts: "mkv", Enabled: false,
		DeleteSource: true, CleanupDirs: true, ExternalGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, st, tree, jobID
}

func markSeasonDone(t *testing.T, st *store.Store, jobID int64, suffix string, size int64) {
	t.Helper()
	if err := st.MarkDone(jobID, "/cas/怪奇物语/season 1/"+suffix, "/t/"+suffix+".cas", size, 0, suffix+".cas"); err != nil {
		t.Fatal(err)
	}
}

func TestGateProgressAndSeasonCleanupStrictCount(t *testing.T) {
	e, st, tree, jobID := newGateSeasonFixture(t)
	markSeasonDone(t, st, jobID, "E01.mkv", 100)
	// Incomplete CAS: progress is not ready and cleanup deletes nothing.
	gp, err := e.GateProgress(context.Background(), jobID, "/cas/怪奇物语/season 1")
	if err != nil {
		t.Fatal(err)
	}
	if gp.Videos != 2 || gp.CASDone != 1 || gp.CASMissing != 1 || gp.Ready {
		t.Fatalf("progress = %+v", gp)
	}
	res, err := e.CleanupSeasonSource(context.Background(), jobID, "/cas/怪奇物语/season 1", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Blocked || res.DeletedFiles != 0 || res.DeletedDirs != 0 || !strings.Contains(res.Error, "已完成 CAS 1 / 总集数 2") {
		t.Fatalf("blocked cleanup = %+v", res)
	}
	if _, ok := tree.dirs["S1"]; !ok {
		t.Fatal("blocked cleanup must not delete season directory")
	}
	// Extra source video vs expected episode count also blocks.
	markSeasonDone(t, st, jobID, "E02.mkv", 200)
	res, _ = e.CleanupSeasonSource(context.Background(), jobID, "/cas/怪奇物语/season 1", 3, false)
	if !res.Blocked || res.DeletedFiles != 0 {
		t.Fatalf("count mismatch cleanup = %+v", res)
	}
	// All CAS done and count matches: delete season 1 and the season folder,
	// but keep the show folder because season 2 still exists and keep root /cas.
	res, err = e.CleanupSeasonSource(context.Background(), jobID, "/cas/怪奇物语/season 1", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Blocked || res.DeletedFiles != 2 || res.DeletedDirs != 1 {
		t.Fatalf("cleanup = %+v", res)
	}
	tree.mu.Lock()
	_, s1Exists := tree.dirs["S1"]
	_, showExists := tree.dirs["SHOW"]
	_, s2Exists := tree.dirs["S2"]
	_, casExists := tree.dirs["C"]
	tree.mu.Unlock()
	if s1Exists || !showExists || !s2Exists || !casExists {
		t.Fatalf("after season cleanup S1=%v SHOW=%v S2=%v cas=%v", s1Exists, showExists, s2Exists, casExists)
	}
	// Progress after cleanup falls back to done records so the card still shows full CAS.
	gp, err = e.GateProgress(context.Background(), jobID, "/cas/怪奇物语/season 1")
	if err != nil {
		t.Fatal(err)
	}
	if gp.Exists || gp.CASDone != 2 {
		t.Fatalf("post-cleanup progress = %+v", gp)
	}
	// Finish season 2 too: its folder and the now-empty show folder are
	// removed, while the job root /cas remains.
	if err := st.MarkDone(jobID, "/cas/怪奇物语/season 2/E01.mkv", "/t/E01.cas", 300, 0, "E01.cas"); err != nil {
		t.Fatal(err)
	}
	res, err = e.CleanupSeasonSource(context.Background(), jobID, "/cas/怪奇物语/season 2", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.DeletedFiles != 1 || res.DeletedDirs != 2 {
		t.Fatalf("season2 cleanup = %+v", res)
	}
	tree.mu.Lock()
	_, showExists = tree.dirs["SHOW"]
	_, casExists = tree.dirs["C"]
	tree.mu.Unlock()
	if showExists || !casExists {
		t.Fatalf("after all seasons show exists=%v cas exists=%v", showExists, casExists)
	}
}

func TestGateForceCleanupKeepsUnfinishedAndDeletesEmptyParents(t *testing.T) {
	e, st, tree, jobID := newGateSeasonFixture(t)
	markSeasonDone(t, st, jobID, "E01.mkv", 100)
	// Force skips episode-count validation but only deletes CAS-completed files.
	res, err := e.CleanupSeasonSource(context.Background(), jobID, "/cas/怪奇物语/season 1", 8, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.DeletedFiles != 1 || res.DeletedDirs != 0 {
		t.Fatalf("force cleanup = %+v", res)
	}
	tree.mu.Lock()
	_, s1Exists := tree.dirs["S1"]
	tree.mu.Unlock()
	if !s1Exists {
		t.Fatal("season dir with unfinished video must remain")
	}
}

func TestGateCleanupRejectsPathOutsideJob(t *testing.T) {
	e, _, _, jobID := newGateSeasonFixture(t)
	if _, err := e.CleanupSeasonSource(context.Background(), jobID, "/other/season 1", 1, false); err == nil {
		t.Fatal("cleanup target outside job root must be rejected")
	}
	if _, err := e.GateProgress(context.Background(), jobID, "/other"); err == nil {
		t.Fatal("progress target outside job root must be rejected")
	}
}

func TestGateSkipExistingCASDoesNotDeleteSource(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tree := newFakeQuarkTree()
	tree.addDir("0", "D", "D")
	tree.addFile("D", "F1", "a.mkv", 100)
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{st: st, logs: logs, quarkCli: q, dataDir: dir}
	for _, tc := range []struct {
		name     string
		gate     bool
		withDone bool
	}{
		{"gate-existing-cas-with-done", true, true},
		{"gate-skip-existing-cas-without-done", true, false},
		{"ordinary-deletes-source", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// reset tree file in case an earlier subtest deleted it
			tree.mu.Lock()
			tree.dirs["D"] = []quark.Entry{{FID: "F1", Name: "a.mkv", Size: 100}}
			tree.deleted = nil
			tree.mu.Unlock()
			jobID, err := st.SaveJob(&store.Job{
				Name: tc.name, SourcePath: "/D", TargetPath: "/t", Exts: "mkv", Enabled: false,
				DeleteSource: true, SkipExistingCAS: true, ExternalGate: tc.gate,
			})
			if err != nil {
				t.Fatal(err)
			}
			mod := time.Now()
			f := sourceFile{entry: quark.Entry{FID: "F1", Name: "a.mkv", Size: 100, Modified: mod}, relDir: "", src: "/D/a.mkv"}
			if tc.withDone {
				if err := st.MarkDone(jobID, f.src, "/t/a.mkv.cas", 100, mod.UnixMilli(), "a.mkv.cas"); err != nil {
					t.Fatal(err)
				}
			}
			job, _ := st.Job(jobID)
			ar := &ActiveRun{RunID: 1, Started: time.Now(), files: map[string]*FileProgress{}}
			ar.beginFile("a.mkv", "a.mkv", 100)
			rs := &runState{
				engine: e, job: job, ar: ar, q: q,
				targetRootID: "TROOT", srcRootID: "ROOT",
				dirIDs:   map[string]string{"": "TROOT"},
				casNames: map[string]map[string]bool{"": {"a.mkv.cas": true}},
			}
			out := e.processFile(context.Background(), rs, f)
			if out != "skipped" {
				t.Fatalf("outcome = %q", out)
			}
			tree.mu.Lock()
			exists := false
			for _, en := range tree.dirs["D"] {
				if en.FID == "F1" {
					exists = true
				}
			}
			tree.mu.Unlock()
			if tc.gate && !exists {
				t.Fatal("gate task deleted Quark source in skip-existing-CAS branch")
			}
			if !tc.gate && exists {
				t.Fatal("ordinary task should delete Quark source in skip-existing-CAS branch")
			}
			if tc.gate {
				done, _ := st.FindDone(jobID, f.src, "/t/a.mkv.cas", 100, mod.UnixMilli())
				if done == nil {
					t.Fatal("gate task should record done without deleting source")
				}
			}
		})
	}
}
