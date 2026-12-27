package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

type fakeGate189 struct {
	mu      sync.Mutex
	folders map[string]map[string]string // parent id -> name -> id
	files   map[string][]string          // folder id -> names
}

func newFakeGate189(t *testing.T) (*fakeGate189, *cloud189.Client) {
	t.Helper()
	f := &fakeGate189{folders: map[string]map[string]string{}, files: map[string][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parent := r.URL.Query().Get("folderId")
		f.mu.Lock()
		folders := f.folders[parent]
		files := append([]string(nil), f.files[parent]...)
		f.mu.Unlock()
		type folderJSON struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		type fileJSON struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Size int64  `json:"size"`
		}
		var out struct {
			FileListAO struct {
				Count      int          `json:"count"`
				FolderList []folderJSON `json:"folderList"`
				FileList   []fileJSON   `json:"fileList"`
			} `json:"fileListAO"`
		}
		for name, id := range folders {
			out.FileListAO.FolderList = append(out.FileListAO.FolderList, folderJSON{ID: id, Name: name})
		}
		for i, name := range files {
			out.FileListAO.FileList = append(out.FileListAO.FileList, fileJSON{ID: fmt.Sprintf("F%d", i), Name: name, Size: 1})
		}
		out.FileListAO.Count = len(out.FileListAO.FolderList) + len(out.FileListAO.FileList)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	return f, c
}

func (f *fakeGate189) addDir(parent, name, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.folders[parent] == nil {
		f.folders[parent] = map[string]string{}
	}
	f.folders[parent][name] = id
}

func (f *fakeGate189) addFile(parent, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[parent] = append(f.files[parent], name)
}

func newGateCASTestEnv(t *testing.T) (*Engine, *store.Store, *fakeQuarkTree, *fakeGate189, *cloud189.Client, int64) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tree := newFakeQuarkTree()
	tree.addDir("0", "C", "cas")
	tree.addDir("C", "SHOW", "show")
	tree.addDir("SHOW", "S1", "season 1")
	tree.addFile("S1", "F1", "怪奇物语.S01E01.HDR10.mkv", 100)
	tree.addFile("S1", "F2", "怪奇物语.S01E02.HDR10.mkv", 200)
	qsrv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(qsrv.URL)
	fake189, c := newFakeGate189(t)
	fake189.addDir("-11", "t", "T")
	fake189.addDir("T", "show", "SHOW")
	fake189.addDir("SHOW", "season 1", "S1")
	logs, _ := logx.New("")
	e := &Engine{st: st, logs: logs, quarkCli: q, c189: c}
	jobID, err := st.SaveJob(&store.Job{
		Name: "门控追更", SourcePath: "/cas", TargetPath: "/t", Exts: "mkv,mp4",
		Enabled: false, ExternalGate: true, DeleteSource: true, CleanupDirs: true, SkipExistingCAS: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, st, tree, fake189, c, jobID
}

func TestGateProgressCountsTargetCASWithoutDoneRecordsAndDeduplicatesVariants(t *testing.T) {
	e, _, _, fake189, _, jobID := newGateCASTestEnv(t)
	// Target has two quality variants of E01 and no done records at all.
	fake189.addFile("S1", "怪奇物语.S01E01.HDR10.mkv.cas")
	fake189.addFile("S1", "怪奇物语.S01E01.1080P.mp4.cas")

	gp, err := e.GateProgress(context.Background(), jobID, "/cas/show/season 1")
	if err != nil {
		t.Fatal(err)
	}
	if gp.Videos != 2 || gp.CASDone != 1 || gp.CASMissing != 1 || gp.Ready {
		t.Fatalf("progress = %+v, want 2 source videos / 1 unique target CAS", gp)
	}
}

func TestGateProgressAndCleanupUseTargetEpisodeCASThenFallbackAfterClean(t *testing.T) {
	e, st, tree, fake189, _, jobID := newGateCASTestEnv(t)
	fake189.addFile("S1", "怪奇物语.S01E01.1080P.mp4.cas")
	// Only E01 target CAS exists: strict cleanup must block.
	gp, err := e.GateProgress(context.Background(), jobID, "/cas/show/season 1")
	if err != nil || gp.CASDone != 1 || gp.CASMissing != 1 {
		t.Fatalf("partial progress = %+v err=%v", gp, err)
	}
	res, err := e.CleanupSeasonSource(context.Background(), jobID, "/cas/show/season 1", 2, false)
	if err != nil || !res.Blocked || res.DeletedFiles != 0 || res.CASDone != 1 {
		t.Fatalf("partial cleanup = %+v err=%v", res, err)
	}

	// Add E02 target CAS; no done records exist yet. Progress and cleanup must
	// both treat the target CAS files as coverage.
	fake189.addFile("S1", "怪奇物语.S01E02.1080P.mp4.cas")
	gp, err = e.GateProgress(context.Background(), jobID, "/cas/show/season 1")
	if err != nil || gp.Videos != 2 || gp.CASDone != 2 || gp.CASMissing != 0 || !gp.Ready {
		t.Fatalf("full progress = %+v err=%v", gp, err)
	}
	res, err = e.CleanupSeasonSource(context.Background(), jobID, "/cas/show/season 1", 2, false)
	if err != nil || res.Blocked || !res.OK || res.DeletedFiles != 2 {
		t.Fatalf("cleanup = %+v err=%v", res, err)
	}
	// Cleanup should have backfilled done records for source paths matched via
	// the target CAS inventory.
	for _, item := range []struct {
		src  string
		size int64
	}{
		{"/cas/show/season 1/怪奇物语.S01E01.HDR10.mkv", 100},
		{"/cas/show/season 1/怪奇物语.S01E02.HDR10.mkv", 200},
	} {
		ok, _ := st.IsDone(jobID, item.src, item.size, 0)
		if !ok {
			t.Fatalf("done record missing for %s", item.src)
		}
	}
	tree.mu.Lock()
	remaining := len(tree.dirs["S1"])
	tree.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("source season still has %d entries", remaining)
	}

	// Source directory is gone: fallback must union target CAS and done records
	// without double-counting the same episode.
	gp, err = e.GateProgress(context.Background(), jobID, "/cas/show/season 1")
	if err != nil {
		t.Fatal(err)
	}
	if gp.Exists || gp.Videos != 2 || gp.CASDone != 2 || gp.Ready {
		t.Fatalf("post-cleanup progress = %+v", gp)
	}
}

func TestGateProgressMoviesUseFileNameInventory(t *testing.T) {
	e, _, tree, fake189, _, jobID := newGateCASTestEnv(t)
	tree.mu.Lock()
	tree.dirs["C"] = append(tree.dirs["C"], quark.Entry{FID: "MOV", Name: "movie", IsDir: true})
	tree.dirs["MOV"] = []quark.Entry{{FID: "M1", Name: "电影.2021.1080p.mkv", Size: 10}}
	tree.nameOf["MOV"] = "movie"
	tree.mu.Unlock()
	fake189.addDir("T", "movie", "MOV")
	fake189.addFile("MOV", "电影.2021.1080p.mkv.cas")
	fake189.addFile("MOV", "电影.2021.1080p.mp4.cas") // same-name stem, counted once
	fake189.addFile("MOV", "电影.2021.2160p.mkv.cas") // different version, counted separately

	gp, err := e.GateProgress(context.Background(), jobID, "/cas/movie")
	if err != nil {
		t.Fatal(err)
	}
	if gp.Videos != 1 || gp.CASDone != 2 || gp.CASMissing != 0 {
		t.Fatalf("movie progress = %+v, want two unique movie versions", gp)
	}
}
