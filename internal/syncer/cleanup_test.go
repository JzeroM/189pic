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
	"github.com/JzeroM/189pic/internal/meta"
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

type fakeMeta struct {
	total map[string]int // "title|season|year" → episodes
	kind  map[string]meta.Kind
	err   map[string]error
	calls []string
}

func metaKey(title string, season, year int) string {
	return fmt.Sprintf("%s|%d|%d", strings.ToLower(title), season, year)
}

func (f *fakeMeta) Identify(_ context.Context, title string, season, year int) (meta.Info, error) {
	key := metaKey(title, season, year)
	f.calls = append(f.calls, key)
	if err, ok := f.err[key]; ok {
		return meta.Info{}, err
	}
	k := f.kind[key]
	if k == "" {
		k = meta.KindTV
	}
	return meta.Info{Kind: k, Title: title, Season: season, TotalEpisodes: f.total[key], Provider: "fake"}, nil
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
	tree.addDir("ROOT", "A", "A")               // A is listed by its parent
	tree.addImplicitDir("A", "S01", "Season01") // Season01 is listed under A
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

func TestCleanupWaitsForSeasonFinale(t *testing.T) {
	e, st, tree := newCleanupFixture(t)
	// Only E01..E07 have a CAS; the season finale (E08) does not.
	names := make([]string, 0, 6)
	for i := 1; i <= 6; i++ {
		names = append(names, fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	l := ledgerFor(names...)
	for i := 1; i <= 6; i++ {
		l.markCAS(fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	e.metaID = &fakeMeta{total: map[string]int{metaKey("怪奇物语", 1, 0): 8}}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	defer tree.mu.Unlock()
	if len(tree.deleted) != 0 {
		t.Fatalf("nothing may be deleted before the finale has a CAS, got %v", tree.deleted)
	}
}

func TestCleanupDeletesWhenSeasonComplete(t *testing.T) {
	e, st, tree := newCleanupFixture(t)
	names := make([]string, 0, 8)
	for i := 1; i <= 8; i++ {
		names = append(names, fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	l := ledgerFor(names...)
	for _, n := range names {
		l.markCAS(n)
	}
	e.metaID = &fakeMeta{total: map[string]int{metaKey("怪奇物语", 1, 0): 8}}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	tree.mu.Lock()
	defer tree.mu.Unlock()
	// Videos first, then Season01, then A (bottom-up); the root is untouched.
	joined := strings.Join(tree.deleted, ",")
	if !strings.Contains(joined, "Season01") || !strings.Contains(joined, "A") {
		t.Fatalf("season folder and its parent should be deleted, got %v", tree.deleted)
	}
	if _, ok := tree.dirs["ROOT"]; !ok {
		t.Fatal("source root must never be deleted")
	}
	if len(tree.dirs["ROOT"]) != 0 {
		t.Fatalf("root should be empty afterwards, entries=%v", tree.dirs["ROOT"])
	}
	// Order: all videos before the folders.
	idxS01 := indexOf(tree.deleted, "Season01")
	if idxS01 < 8 {
		t.Fatalf("folders deleted before videos: %v", tree.deleted)
	}
}

func TestCleanupKeepsFolderWithPendingVideo(t *testing.T) {
	e, st, tree := newCleanupFixture(t)
	l := ledgerFor("A/Season01/怪奇物语.S01E01.mkv")
	l.markCAS("A/Season01/怪奇物语.S01E01.mkv")
	e.metaID = &fakeMeta{total: map[string]int{metaKey("怪奇物语", 1, 0): 8}}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if len(tree.deleted) != 0 {
		t.Fatalf("folder holding unprocessed episodes must stay: %v", tree.deleted)
	}
}

func TestCleanupMovieDeletesImmediately(t *testing.T) {
	tree := newFakeQuarkTree()
	tree.addImplicitDir("ROOT", "A", "深海异兽 (2020)")
	tree.addFile("A", "M1", "深海异兽.2020.libitv.mkv", 1<<30)
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	st := &runState{engine: e, job: &store.Job{ID: 1, Exts: "mkv", DeleteSource: true, CleanupDirs: true},
		ar: &ActiveRun{}, q: q}
	l := ledgerFor("深海异兽 (2020)/深海异兽.2020.libitv.mkv")
	l.markCAS("深海异兽 (2020)/深海异兽.2020.libitv.mkv")
	e.metaID = &fakeMeta{
		total: map[string]int{metaKey("深海异兽", 0, 2020): 0},
		kind:  map[string]meta.Kind{metaKey("深海异兽", 0, 2020): meta.KindMovie},
	}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if len(tree.dirs["ROOT"]) != 0 {
		t.Fatalf("movie folder should be deleted, root=%v", tree.dirs["ROOT"])
	}
}

func TestCleanupUnknownMetadataKeepsEverything(t *testing.T) {
	e, st, tree := newCleanupFixture(t)
	l := ledgerFor("A/Season01/怪奇物语.S01E08.mkv")
	l.markCAS("A/Season01/怪奇物语.S01E08.mkv")
	e.metaID = &fakeMeta{err: map[string]error{metaKey("怪奇物语", 1, 0): fmt.Errorf("识别失败")}}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if len(tree.deleted) != 0 {
		t.Fatalf("metadata failure must keep sources: %v", tree.deleted)
	}
}

func TestCleanupVanishedFinaleDoesNotBlock(t *testing.T) {
	e, st, tree := newCleanupFixture(t)
	// Episodes 1..7 have a CAS; E08 was deleted from Quark externally, so it
	// vanished from the on-disk folder and the ledger marks it vanished.
	tree.remove("E08")
	names := make([]string, 0, 8)
	for i := 1; i <= 8; i++ {
		names = append(names, fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	l := ledgerFor(names...)
	for i := 1; i <= 7; i++ {
		l.markCAS(fmt.Sprintf("A/Season01/怪奇物语.S01E%02d.mkv", i))
	}
	l.markVanished("A/Season01/怪奇物语.S01E08.mkv")
	e.metaID = &fakeMeta{total: map[string]int{metaKey("怪奇物语", 1, 0): 8}}

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	joined := strings.Join(tree.deleted, ",")
	if !strings.Contains(joined, "Season01") || !strings.Contains(joined, "A") {
		t.Fatalf("vanished finale must not block cleanup, deleted=%v", tree.deleted)
	}
}

func TestGroupSeasons(t *testing.T) {
	entries := []ledgerEntry{
		{rel: "A/S01/怪奇物语.S01E01.mkv", name: "怪奇物语.S01E01.mkv", hasCAS: true},
		{rel: "A/S01/怪奇物语.S01E02.mkv", name: "怪奇物语.S01E02.mkv", hasCAS: true},
		{rel: "A/S01/怪奇物语.S01E08.mkv", name: "怪奇物语.S01E08.mkv", hasCAS: false},
	}
	seasons := groupSeasons(entries, "")
	if len(seasons) != 1 {
		t.Fatalf("seasons = %d", len(seasons))
	}
	for _, s := range seasons {
		if s.maxEp != 8 || len(s.eps) != 2 || s.season != 1 {
			t.Fatalf("season = %+v", s)
		}
	}
}

func TestCheckSeasonWithoutMetaConfigured(t *testing.T) {
	e := &Engine{logs: mustLogs(t)}
	s := &season{title: "x", season: 1, eps: map[int]bool{1: true}, maxEp: 1}
	st := e.checkSeason(context.Background(), s, true)
	if !st.complete {
		t.Fatalf("no meta configured → complete (legacy behaviour): %+v", st)
	}
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

func mustLogs(t *testing.T) *logx.Hub {
	t.Helper()
	h, err := logx.New("")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// 同名不同年份的剧放在不同年份文件夹里：2016 版共 8 集，E08 已有 CAS，
// 应清理；2020 版共 10 集，E08 只是中间集，必须保留等待 E10。
func TestCleanupUsesFolderYearForSameTitle(t *testing.T) {
	tree := newFakeQuarkTree()
	tree.addDir("ROOT", "Y16", "某剧 (2016)")
	tree.addDir("Y16", "S16", "Season 01")
	tree.addDir("ROOT", "Y20", "某剧 (2020)")
	tree.addDir("Y20", "S20", "Season 01")
	var names []string
	for _, spec := range []struct{ dir, fid, year string }{{"S16", "F16", "2016"}, {"S20", "F20", "2020"}} {
		for i := 1; i <= 8; i++ {
			name := fmt.Sprintf("某剧.S01E%02d.mkv", i)
			tree.addFile(spec.dir, fmt.Sprintf("%s-%d", spec.fid, i), name, 1<<30)
			names = append(names, fmt.Sprintf("某剧 (%s)/Season 01/%s", spec.year, name))
		}
	}
	srv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	st := &runState{engine: e,
		job: &store.Job{ID: 1, SourcePath: "/夸克/剧集", Exts: "mkv", DeleteSource: true, CleanupDirs: true},
		ar:  &ActiveRun{JobID: 1}, q: q}
	l := ledgerFor(names...)
	for _, n := range names {
		l.markCAS(n)
	}
	fm := &fakeMeta{total: map[string]int{
		metaKey("某剧", 1, 2016): 8,
		metaKey("某剧", 1, 2020): 10,
	}}
	e.metaID = fm

	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)

	if len(fm.calls) < 2 {
		t.Fatalf("expected metadata lookups for both years, calls=%v", fm.calls)
	}
	seen16, seen20 := false, false
	for _, c := range fm.calls {
		switch c {
		case metaKey("某剧", 1, 2016):
			seen16 = true
		case metaKey("某剧", 1, 2020):
			seen20 = true
		}
	}
	if !seen16 || !seen20 {
		t.Fatalf("metadata must be queried with folder years, calls=%v", fm.calls)
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if _, ok := tree.dirs["S16"]; ok {
		t.Fatalf("2016 complete season should be deleted, dirs=%v", tree.dirs["ROOT"])
	}
	if _, ok := tree.dirs["S20"]; !ok {
		t.Fatal("2020 season waiting for E10 must be kept")
	}
	if len(tree.dirs["S20"]) != 8 {
		t.Fatalf("2020 videos must all stay, got %d", len(tree.dirs["S20"]))
	}
}

func TestCheckSeasonUnknownTotalKeeps(t *testing.T) {
	e := &Engine{logs: mustLogs(t), metaID: &fakeMeta{total: map[string]int{
		metaKey("某剧", 1, 2020): 0,
	}}}
	s := &season{title: "某剧", season: 1, year: 2020, eps: map[int]bool{8: true}, maxEp: 8}
	st := e.checkSeason(context.Background(), s, true)
	if st.complete {
		t.Fatalf("unknown total must not be treated as complete: %+v", st)
	}
	if !strings.Contains(st.reason, "总集数未知") {
		t.Fatalf("reason = %q", st.reason)
	}
}
