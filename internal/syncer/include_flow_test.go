package syncer

import (
	"context"
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func newIncludeSyncFixture(t *testing.T) (*Engine, *runState, *quark.Client, *fakeQuarkTree) {
	t.Helper()
	tree := newFakeQuarkTree()
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	st := &runState{
		engine: e,
		job: &store.Job{
			ID: 1, SourcePath: "/根", Exts: "mkv,mp4",
			DeleteSource: true, CleanupDirs: true, IncludeRules: "libitv",
		},
		ar: &ActiveRun{JobID: 1},
		q:  q,
	}
	return e, st, q, tree
}

// TestScanIncludeRules: only video names containing an OR-ed, case-sensitive
// keyword are scanned. Excluded-only folders (and folders whose names happen
// to match) are ignored; matching is on the file name only.
func TestScanIncludeRules(t *testing.T) {
	e, st, q, tree := newIncludeSyncFixture(t)
	tree.addDir("ROOT", "A", "A")
	tree.addFile("A", "F1", "movie.libitv.mkv", 100)
	tree.addFile("A", "F2", "movie.other.mkv", 100)
	tree.addFile("A", "F3", "movie.Libitv.mkv", 100) // case-sensitive miss
	tree.addDir("ROOT", "B", "B")
	tree.addFile("B", "F4", "other.only.mp4", 100)
	// Folder names do not participate in matching.
	tree.addDir("ROOT", "libitv", "libitv")
	tree.addFile("libitv", "F5", "another.other.mkv", 100)

	files, err := e.scan(context.Background(), q, "ROOT", st.job)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("scanned %d files, want 1: %+v", len(files), files)
	}
	f := files[0]
	if f.entry.Name != "movie.libitv.mkv" || f.relDir != "A" || f.src != "/根/A/movie.libitv.mkv" || f.parentID != "A" {
		t.Fatalf("unexpected scanned file: %+v", f)
	}

	// Multiple rules are OR-ed.
	st.job.IncludeRules = "4K;libitv"
	tree.addFile("A", "F6", "movie.4K.mkv", 100)
	tree.addFile("A", "F7", "movie.4k.mkv", 100) // case-sensitive miss for 4K
	files, err = e.scan(context.Background(), q, "ROOT", st.job)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range files {
		got[f.entry.Name] = true
	}
	if len(got) != 2 || !got["movie.libitv.mkv"] || !got["movie.4K.mkv"] {
		t.Fatalf("OR scan = %v, want movie.libitv.mkv + movie.4K.mkv", got)
	}
}

// TestCleanupRetainsExcludedVideoAndFolder: in a mixed folder the matching
// video still gets cleaned up, but the excluded video is never deleted and
// keeps the folder (and its parent chain) on the Quark source.
func TestCleanupRetainsExcludedVideoAndFolder(t *testing.T) {
	e, st, _, tree := newIncludeSyncFixture(t)
	tree.addDir("ROOT", "A", "A")
	tree.addFile("A", "F1", "movie.libitv.mkv", 100)
	tree.addFile("A", "F2", "movie.other.mkv", 100)

	l := ledgerFor("A/movie.libitv.mkv")
	l.markCAS("A/movie.libitv.mkv")
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	deleted := append([]string(nil), tree.deleted...)
	left := append([]quark.Entry(nil), tree.dirs["A"]...)
	tree.mu.Unlock()
	joined := strings.Join(deleted, ",")
	if strings.Contains(joined, "movie.other.mkv") {
		t.Fatalf("excluded video was deleted: %v", deleted)
	}
	if strings.Contains(joined, "A") {
		t.Fatalf("folder containing excluded video was deleted: %v", deleted)
	}
	if !strings.Contains(joined, "movie.libitv.mkv") {
		t.Fatalf("matched video should still be cleaned up, deleted=%v", deleted)
	}
	if len(left) != 1 || left[0].Name != "movie.other.mkv" {
		t.Fatalf("folder A should only keep excluded video, got %+v", left)
	}
}

// TestCleanupRetainsFolderWithOnlyExcludedVideos: a folder whose videos are
// all excluded is untouched in source (and was never created on the target).
func TestCleanupRetainsFolderWithOnlyExcludedVideos(t *testing.T) {
	e, st, _, tree := newIncludeSyncFixture(t)
	tree.addDir("ROOT", "B", "B")
	tree.addFile("B", "F1", "other.only.mkv", 100)

	l := ledgerFor()
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	deleted := append([]string(nil), tree.deleted...)
	left := append([]quark.Entry(nil), tree.dirs["B"]...)
	tree.mu.Unlock()
	if len(deleted) != 0 {
		t.Fatalf("nothing should be deleted, got %v", deleted)
	}
	if len(left) != 1 || left[0].Name != "other.only.mkv" {
		t.Fatalf("excluded-only folder changed: %+v", left)
	}
}

// TestCleanupIncludeRulesOffDeletesAsBefore ensures empty rules keep the
// legacy behavior unchanged.
func TestCleanupIncludeRulesOffDeletesAsBefore(t *testing.T) {
	e, st, _, tree := newIncludeSyncFixture(t)
	st.job.IncludeRules = ""
	tree.addDir("ROOT", "A", "A")
	tree.addFile("A", "F1", "movie.other.mkv", 100)

	l := ledgerFor("A/movie.other.mkv")
	l.markCAS("A/movie.other.mkv")
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	deleted := strings.Join(tree.deleted, ",")
	tree.mu.Unlock()
	if !strings.Contains(deleted, "movie.other.mkv") || !strings.Contains(deleted, "A") {
		t.Fatalf("legacy cleanup should delete video and folder, deleted=%q", deleted)
	}
}

// TestCleanupRetainsFailedMatchingVideo: a matching video whose transfer
// failed (no CAS) must be kept, even though it is present in the ledger.
func TestCleanupRetainsFailedMatchingVideo(t *testing.T) {
	e, st, _, tree := newIncludeSyncFixture(t)
	tree.addDir("ROOT", "A", "A")
	tree.addFile("A", "F1", "movie.libitv.mkv", 100)

	l := ledgerFor("A/movie.libitv.mkv") // scanned but no markCAS: transfer failed
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	deleted := append([]string(nil), tree.deleted...)
	left := append([]quark.Entry(nil), tree.dirs["A"]...)
	tree.mu.Unlock()
	if len(deleted) != 0 {
		t.Fatalf("failed matching video/folder must be kept, deleted=%v", deleted)
	}
	if len(left) != 1 || left[0].Name != "movie.libitv.mkv" {
		t.Fatalf("folder A changed: %+v", left)
	}
}
