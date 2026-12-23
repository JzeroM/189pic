package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

// fakeQuarkTree is a minimal in-memory 夸克 tree: /root/{A/{Season01/{S01E01..E08}}}
// supporting List and Delete, enough to exercise the cleanup gate.
type fakeQuarkTree struct {
	mu      sync.Mutex
	dirs    map[string][]quark.Entry // fid → entries (dirs and files)
	deleted []string                 // fids (or rel paths) deleted, in order
	nameOf  map[string]string
}

func newFakeQuarkTree() *fakeQuarkTree {
	return &fakeQuarkTree{dirs: map[string][]quark.Entry{}, nameOf: map[string]string{}}
}

func (f *fakeQuarkTree) addDir(parent, fid, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs[parent] = append(f.dirs[parent], quark.Entry{FID: fid, Name: name, IsDir: true})
	f.dirs[fid] = []quark.Entry{}
	f.nameOf[fid] = name
}

func (f *fakeQuarkTree) addImplicitDir(parent, fid, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs[parent] = append(f.dirs[parent], quark.Entry{FID: fid, Name: name, IsDir: true})
	f.nameOf[fid] = name
	if _, ok := f.dirs[fid]; !ok {
		f.dirs[fid] = []quark.Entry{}
	}
}

func (f *fakeQuarkTree) addFile(parent, fid, name string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs[parent] = append(f.dirs[parent], quark.Entry{FID: fid, Name: name, Size: size})
	f.nameOf[fid] = name
}

func (f *fakeQuarkTree) remove(fid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for p, es := range f.dirs {
		out := es[:0]
		for _, e := range es {
			if e.FID != fid {
				out = append(out, e)
			}
		}
		f.dirs[p] = out
	}
	delete(f.dirs, fid)
}

// server serves the fake tree as a quark client (List via /file/sort, Delete).
func (f *fakeQuarkTree) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		fid := r.URL.Query().Get("pdir_fid")
		if fid == "" {
			fid = "ROOT"
		}
		f.mu.Lock()
		entries := append([]quark.Entry(nil), f.dirs[fid]...)
		f.mu.Unlock()
		type sortFile struct {
			FID      string `json:"fid"`
			FileName string `json:"file_name"`
			Size     int64  `json:"size"`
			File     bool   `json:"file"`
		}
		items := make([]sortFile, 0, len(entries))
		for _, e := range entries {
			items = append(items, sortFile{FID: e.FID, FileName: e.Name, Size: e.Size, File: !e.IsDir})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"list": items, "total": len(items)}})
	})
	mux.HandleFunc("/1/clouddrive/file/delete", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(raw))
		var body struct {
			FileList  []string `json:"filelist"`
			FileListQ []string `json:"fid_list"`
		}
		_ = json.Unmarshal(raw, &body)
		body.FileList = append(body.FileList, vals["filelist"]...)
		body.FileList = append(body.FileList, vals["fid_list"]...)
		body.FileList = append(body.FileList, vals["fids"]...)
		for _, fid := range body.FileList {
			f.mu.Lock()
			f.deleted = append(f.deleted, f.nameOf[fid])
			f.mu.Unlock()
			f.remove(fid)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	mux.HandleFunc("/1/clouddrive/file/recycle/delete", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func mustLogs(t *testing.T) *logx.Hub {
	t.Helper()
	h, err := logx.New("")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCleanupDeletesWhenAllVideosHaveCAS(t *testing.T) {
	_, st, tree := newCleanupFixture(t)
	names := make([]string, 0, 8)
	for i := 1; i <= 8; i++ {
		names = append(names, fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	l := ledgerFor(names...)
	for _, n := range names {
		l.markCAS(n)
	}
	e := &Engine{logs: mustLogs(t)}
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	joined := strings.Join(tree.deleted, ",")
	if !strings.Contains(joined, "Season01") || !strings.Contains(joined, "A") {
		t.Fatalf("folders should be deleted bottom-up, got %v", tree.deleted)
	}
	if _, ok := tree.dirs["ROOT"]; !ok {
		t.Fatal("source root must never be deleted")
	}
}

func TestCleanupKeepsFolderWithPendingVideo(t *testing.T) {
	_, st, tree := newCleanupFixture(t)
	l := ledgerFor("A/Season01/怪奇物语.S01E01.mkv")
	l.markCAS("A/Season01/怪奇物语.S01E01.mkv")
	e := &Engine{logs: mustLogs(t)}
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if len(tree.deleted) != 0 {
		t.Fatalf("folder holding unprocessed episodes must stay: %v", tree.deleted)
	}
}

// ledgerFor builds a ledger where the listed filenames are treated as videos.
func ledgerFor(names ...string) *dirLedger {
	l := newDirLedger("mkv,mp4")
	for _, rel := range names {
		l.add(rel, rel[strings.LastIndex(rel, "/")+1:], 1<<30, "x")
	}
	return l
}

func newCleanupFixture(t *testing.T) (*Engine, *runState, *fakeQuarkTree) {
	t.Helper()
	tree := newFakeQuarkTree()
	tree.addDir("ROOT", "A", "A")
	tree.addImplicitDir("A", "S01", "Season01")
	for i := 1; i <= 8; i++ {
		tree.addFile("S01", fmt.Sprintf("E%02d", i), fmt.Sprintf("怪奇物语.S01E%02d.mkv", i), 1<<30)
	}
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	st := &runState{
		engine: e,
		job:    &store.Job{ID: 1, Exts: "mkv,mp4", DeleteSource: true, CleanupDirs: true},
		ar:     &ActiveRun{JobID: 1},
		q:      q,
	}
	return e, st, tree
}
