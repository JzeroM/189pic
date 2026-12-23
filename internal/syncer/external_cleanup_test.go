package syncer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func TestExternalGateCleanupOnlyDeletesCompletedFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tree := newFakeQuarkTree()
	tree.addDir("0", "D", "D")
	tree.addFile("D", "F1", "E01.mkv", 100)
	tree.addFile("D", "F2", "E02.mkv", 200)
	tree.addFile("D", "F3", "notes.txt", 1)
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{st: st, logs: logs, quarkCli: q}
	jobID, err := st.SaveJob(&store.Job{
		Name: "剧", SourcePath: "/", TargetPath: "/t", Exts: "mkv", Enabled: false,
		DeleteSource: true, CleanupDirs: true, ExternalGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only E01 completed CAS; E02 is still pending.
	if err := st.MarkDone(jobID, "/D/E01.mkv", "/t/D/E01.mkv.cas", 100, 0, "E01.mkv.cas"); err != nil {
		t.Fatal(err)
	}
	files, dirs, err := e.CleanupExternalSource(context.Background(), jobID, "/")
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 || dirs != 0 {
		t.Fatalf("cleanup = files %d dirs %d", files, dirs)
	}
	tree.mu.Lock()
	names := len(tree.dirs["D"])
	tree.mu.Unlock()
	if names != 2 { // E02.mkv + notes.txt remain, D must stay
		t.Fatalf("D entries = %d, want 2", names)
	}
	// E02 finishes too: it and the now-empty folder D are removed (residue goes with it).
	if err := st.MarkDone(jobID, "/D/E02.mkv", "/t/D/E02.mkv.cas", 200, 0, "E02.mkv.cas"); err != nil {
		t.Fatal(err)
	}
	files, dirs, err = e.CleanupExternalSource(context.Background(), jobID, "/")
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 || dirs != 1 {
		t.Fatalf("second cleanup = files %d dirs %d", files, dirs)
	}
	tree.mu.Lock()
	_, dExists := tree.dirs["D"]
	_, rootExists := tree.dirs["0"]
	tree.mu.Unlock()
	if dExists || !rootExists {
		t.Fatalf("D exists=%v root exists=%v", dExists, rootExists)
	}
}

func TestExternalGateSourcePathValidation(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(filepath.Join(dir, "data.db"))
	t.Cleanup(func() { st.Close() })
	logs, _ := logx.New("")
	e := &Engine{st: st, logs: logs, quarkCli: quark.New(quark.Options{Cookie: "a=b"})}
	jobID, _ := st.SaveJob(&store.Job{
		Name: "剧", SourcePath: "/show", TargetPath: "/t", Exts: "mkv", Enabled: false,
		DeleteSource: true, ExternalGate: true,
	})
	if _, _, err := e.CleanupExternalSource(context.Background(), jobID, "/other"); err == nil {
		t.Fatal("source path outside job root must be rejected")
	}
}
