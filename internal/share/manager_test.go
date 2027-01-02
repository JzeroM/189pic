package share

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/dedupe"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/rename"
	"github.com/JzeroM/189pic/internal/store"
)

type fakeEntry struct {
	FID   string `json:"fid"`
	Name  string `json:"file_name"`
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir"`
	Token string `json:"share_fid_token"`
}

type fakeQuark struct {
	mu          sync.Mutex
	shareRoot   []fakeEntry
	shareByFID  map[string]fakeEntry
	children    map[string][]fakeEntry
	own         map[string][]fakeEntry
	paths       map[string]string
	nextID      int
	nextNew     int
	pendingFIDs []string
	saveCalls   int
}

func newFakeQuark(t *testing.T) (*fakeQuark, *httptest.Server) {
	f := &fakeQuark{
		shareByFID: map[string]fakeEntry{},
		children:   map[string][]fakeEntry{},
		own:        map[string][]fakeEntry{"0": {}},
		paths:      map[string]string{"/": "0"},
	}
	f.addShareDir("0", "SF", "剧集")
	f.addShareFile("SF", "S1", "E01.mp4", 100)
	f.addShareFile("SF", "S2", "E02.mkv", 200)
	f.addShareFile("SF", "S3", "readme.txt", 10)
	f.addShareDir("SF", "SS", "Seasonal")
	f.addShareFile("SS", "S4", "E03.mp4", 300)
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/share/sharepage/token", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"stoken":"ST"}}`)
	})
	mux.HandleFunc("/1/clouddrive/share/sharepage/detail", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []fakeEntry
		fid := r.URL.Query().Get("pdir_fid")
		if fid == "" || fid == "0" {
			// share detail root: return shareRoot if set, otherwise the single
			// folder entry pointing at children["0"]... tests use explicit map.
			if len(f.shareRoot) > 0 {
				list = f.shareRoot
			} else {
				for _, e := range f.children["0"] {
					list = append(list, e)
				}
			}
		} else {
			list = f.children[fid]
		}
		if list == nil {
			list = []fakeEntry{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200, "code": 0,
			"data":     map[string]any{"list": list},
			"metadata": map[string]any{"_total": len(list)},
		})
	})
	mux.HandleFunc("/1/clouddrive/share/sharepage/save", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			FIDList   []string `json:"fid_list"`
			ToPdirFID string   `json:"to_pdir_fid"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.saveCalls++
		f.pendingFIDs = nil
		for i, fid := range body.FIDList {
			e, ok := f.shareByFID[fid]
			if !ok {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"status":400,"code":1,"message":"bad fid"}`)
				return
			}
			f.nextNew++
			newFID := fmt.Sprintf("NEW%d", f.nextNew)
			// Saved name initially original; rename endpoint changes it.
			f.own[body.ToPdirFID] = append(f.own[body.ToPdirFID], fakeEntry{
				FID: newFID, Name: e.Name, Size: e.Size,
			})
			f.pendingFIDs = append(f.pendingFIDs, newFID)
			_ = i
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"task_id":"T1"}}`)
	})
	mux.HandleFunc("/1/clouddrive/task", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		fids := append([]string(nil), f.pendingFIDs...)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200, "code": 0,
			"data": map[string]any{"status": 2, "save_as": map[string]any{"save_as_top_fids": fids}},
		})
	})
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fid := r.URL.Query().Get("pdir_fid")
		if fid == "" {
			fid = "0"
		}
		var items []map[string]any
		for _, e := range f.own[fid] {
			items = append(items, map[string]any{
				"fid": e.FID, "file_name": e.Name, "size": e.Size, "file": !e.Dir,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200, "code": 0,
			"data": map[string]any{"list": items, "total": len(items)},
		})
	})
	mux.HandleFunc("/1/clouddrive/file", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			PdirFID  string `json:"pdir_fid"`
			FileName string `json:"file_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.nextID++
		fid := fmt.Sprintf("D%d", f.nextID)
		f.own[fid] = []fakeEntry{}
		f.own[body.PdirFID] = append(f.own[body.PdirFID], fakeEntry{FID: fid, Name: body.FileName, Dir: true})
		fmt.Fprintf(w, `{"status":200,"code":0,"data":{"fid":%q}}`, fid)
	})
	mux.HandleFunc("/1/clouddrive/file/rename", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			FID      string `json:"fid"`
			FileName string `json:"file_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		found := false
		for dir, list := range f.own {
			for i := range list {
				if list[i].FID == body.FID {
					list[i].Name = body.FileName
					f.own[dir] = list
					found = true
				}
			}
		}
		if !found {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"status":400,"code":1,"message":"fid not found"}`)
			return
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeQuark) addShareDir(parent, fid, name string) {
	e := fakeEntry{FID: fid, Name: name, Dir: true}
	f.children[parent] = append(f.children[parent], e)
	f.children[fid] = []fakeEntry{}
	f.shareByFID[fid] = e
}

func (f *fakeQuark) addShareFile(parent, fid, name string, size int64) {
	e := fakeEntry{FID: fid, Name: name, Size: size, Token: "tok-" + fid}
	f.children[parent] = append(f.children[parent], e)
	f.shareByFID[fid] = e
}

func (f *fakeQuark) listDirByPath(q *quark.Client, p string) []quark.Entry {
	fid := f.paths[p]
	if fid == "" {
		// resolve via own tree (created dirs are recorded by EnsureDir only in
		// the fake; tests walk the tree with path matching)
		fid = f.findPath(p)
	}
	es, _ := q.List(context.Background(), fid)
	return es
}

func (f *fakeQuark) findPath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	cur := "0"
	for _, part := range parts {
		if part == "" {
			continue
		}
		f.mu.Lock()
		next := ""
		for _, e := range f.own[cur] {
			if e.Dir && e.Name == part {
				next = e.FID
				break
			}
		}
		f.mu.Unlock()
		if next == "" {
			return ""
		}
		cur = next
	}
	return cur
}

func newShareTestEnv(t *testing.T) (*Manager, *store.Store, *fakeQuark, *quark.Client) {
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
	fq, srv := newFakeQuark(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	m := New(st, logs, func() *quark.Client { return q })
	t.Cleanup(m.Close)
	return m, st, fq, q
}

func TestShareCheckSavesNewFilesWithExtensionFilterAndRename(t *testing.T) {
	m, st, fq, q := newShareTestEnv(t)
	// The shared root is a single folder, flattened into SavePath.
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}

	id, err := st.SaveShareTask(&store.ShareTask{
		Name:            "某剧",
		ShareURL:        "https://pan.quark.cn/s/abc?pwd=1234",
		SavePath:        "/入库/某剧",
		Extensions:      "mp4",
		IntervalMinutes: 30,
		Enabled:         false,
		RenameTemplate:  "{task} - {seq:02}",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 2 || res.Renamed != 2 || res.Failed != 0 || res.Skipped != 0 || res.NewFiles != 2 {
		t.Fatalf("result = %+v", res)
	}
	root := fq.findPath("/入库/某剧")
	seasonal := fq.findPath("/入库/某剧/Seasonal")
	if root == "" || seasonal == "" {
		t.Fatalf("target dirs missing root=%q seasonal=%q", root, seasonal)
	}
	if got := entryNames(fq, root); strings.Join(got, ",") != "某剧 - 01.mp4,Seasonal" {
		t.Fatalf("root names = %v", got)
	}
	if got := entryNames(fq, seasonal); strings.Join(got, ",") != "某剧 - 02.mp4" {
		t.Fatalf("seasonal names = %v", got)
	}
	if n, _ := st.ShareSavedCount(id); n != 2 {
		t.Fatalf("saved records = %d", n)
	}
	task, _ := st.ShareTask(id)
	if task.LastStatus != "success" || !strings.Contains(task.LastMessage, "新增转存 2") {
		t.Fatalf("task status = %+v", task)
	}
	// Second check: everything already saved, no new save request.
	saveCalls := fq.saveCalls
	res, err = m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 0 || res.Skipped != 2 || fq.saveCalls != saveCalls {
		t.Fatalf("second check = %+v saveCalls=%d", res, fq.saveCalls)
	}
	_ = q
}

func TestShareCheckSkipsExistingTargetName(t *testing.T) {
	m, st, fq, q := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	// Pre-create target dir /入库/某剧 with a conflicting name.
	dirFID, err := q.EnsureDir(context.Background(), "/入库/某剧")
	if err != nil {
		t.Fatal(err)
	}
	fq.mu.Lock()
	fq.own[dirFID] = append(fq.own[dirFID], fakeEntry{FID: "OLD", Name: "E01.mp4"})
	fq.mu.Unlock()
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "某剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/入库/某剧",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// E01.mp4 conflict skipped; Season 2/E03.mp4 still saved.
	if res.Saved != 1 || res.Skipped != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestMatchExtensions(t *testing.T) {
	cases := []struct {
		name, exts string
		want       bool
	}{
		{"a.MKV", "mkv,mp4", true},
		{"a.mp4", " mkv ; .MP4 ", true},
		{"a.txt", "mp4,mkv", false},
		{"a.txt", "*", true},
		{"a.txt", "", true},
		{"noext", "mkv", false},
	}
	for _, c := range cases {
		if got := matchExtensions(c.name, c.exts); got != c.want {
			t.Errorf("matchExtensions(%q,%q)=%v want %v", c.name, c.exts, got, c.want)
		}
	}
}

func TestShareCheckRecordsFailure(t *testing.T) {
	m, st, _, _ := newShareTestEnv(t)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "坏链接", ShareURL: "https://example.com/nope", SavePath: "/x",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	if _, err := m.CheckNow(context.Background(), id); err == nil {
		t.Fatal("invalid share URL must fail")
	}
	task, _ := st.ShareTask(id)
	if task.LastStatus != "link_invalid" || !task.LinkInvalid || task.LinkInvalidReason == "" || task.LastCheckAt == 0 {
		t.Fatalf("task = %+v", task)
	}
}

func entryNames(fq *fakeQuark, fid string) []string {
	fq.mu.Lock()
	defer fq.mu.Unlock()
	var out []string
	for _, e := range fq.own[fid] {
		out = append(out, e.Name)
	}
	return out
}

func TestShareStartAsyncRunsAndClearsRunning(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "异步", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/异步",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	if err := m.StartAsync(id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for m.IsRunning(id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.IsRunning(id) {
		t.Fatal("async check did not finish")
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		task, _ := st.ShareTask(id)
		if task.LastStatus != "" {
			if task.LastStatus != "success" {
				t.Fatalf("task = %+v", task)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("task result not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := m.StartAsync(99999); err == nil {
		t.Fatal("missing task must error")
	}
}

func TestShareSelectionOnlyTransfersSelectedDirectory(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "选中", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/选",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{{FID: "SS", Path: "/剧集/Seasonal", Name: "Seasonal", IsDir: true}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 1 {
		t.Fatalf("result = %+v", res)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "E03.mp4" || saved[0].Episode != 3 {
		t.Fatalf("saved = %+v", saved)
	}
	root := fq.findPath("/选")
	if root == "" {
		t.Fatal("save root missing")
	}
	if names := strings.Join(entryNames(fq, root), ","); names != "E03.mp4" {
		t.Fatalf("selected nested directory should save directly under save root, got %q", names)
	}
	if fq.findPath("/选/剧集") != "" || fq.findPath("/选/剧集/Seasonal") != "" {
		t.Fatal("selected directory and parent paths must not be created")
	}
}

func TestComputeProgress(t *testing.T) {
	saved := []store.ShareSaved{{Episode: 1}, {Episode: 2}, {Episode: 4}}
	// duplicate episode counts once
	dup := append(append([]store.ShareSaved(nil), saved...), store.ShareSaved{Episode: 2})
	p := ComputeProgress(&store.ShareTask{TmdbMediaType: "tv", TmdbTotalEpisodes: 8, TmdbSeason: 1}, dup)
	if p.Have != 3 || p.Total != 8 || p.Complete || p.Percent < 37 || p.Percent > 38 || p.Label != "已追更 3 / 8 集" {
		t.Fatalf("progress = %+v", p)
	}
	full := make([]store.ShareSaved, 0, 8)
	for i := 1; i <= 8; i++ {
		full = append(full, store.ShareSaved{Episode: i})
	}
	p = ComputeProgress(&store.ShareTask{TmdbMediaType: "tv", TmdbTotalEpisodes: 8}, full)
	if !p.Complete || p.Percent != 100 {
		t.Fatalf("full = %+v", p)
	}
	p = ComputeProgress(&store.ShareTask{TmdbMediaType: "tv", TmdbTotalEpisodes: 8}, saved)
	if p.Complete {
		t.Fatal("3/8 must not be complete")
	}
	p = ComputeProgress(&store.ShareTask{TmdbMediaType: "tv", TmdbTotalEpisodes: 8, ManualComplete: true}, saved)
	if !p.Complete || p.Percent != 100 {
		t.Fatalf("manual complete = %+v", p)
	}
	p = ComputeProgress(&store.ShareTask{TmdbMediaType: "movie"}, []store.ShareSaved{{Episode: 0}})
	if !p.Complete || p.Label != "已转存" {
		t.Fatalf("movie = %+v", p)
	}
	p = ComputeProgress(&store.ShareTask{}, []store.ShareSaved{{}, {}})
	if p.Label != "已转存 2 个文件" || p.Mode != "files" {
		t.Fatalf("files = %+v", p)
	}
}

func TestShareReportsProgressToTransferModule(t *testing.T) {
	m, st, _, _ := newShareTestEnv(t)
	var mu sync.Mutex
	var lastPath, lastAuth string
	var lastBody store.ExternalProgress
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	if err := st.UpdateConfig(func(c *store.Config) { c.TransferURL = srv.URL; c.TransferToken = "tok" }); err != nil {
		t.Fatal(err)
	}
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "追更", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/追",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: true, TransferJobID: 7,
		TmdbID: 100, TmdbMediaType: "tv", TmdbTitle: "某剧", TmdbSeason: 1, TmdbTotalEpisodes: 8,
	})
	if _, err := m.CheckNow(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := m.reportProgress(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if lastPath != "/api/integration/v1/progress/share-"+fmt.Sprint(id) || lastAuth != "Bearer tok" || lastBody.Status != "following" || lastBody.JobID != 7 || lastBody.TotalEpisodes != 8 || lastBody.SavedEpisodes == 0 {
		mu.Unlock()
		t.Fatalf("report path=%q auth=%q body=%+v", lastPath, lastAuth, lastBody)
	}
	mu.Unlock()
	if err := m.SetManualComplete(context.Background(), id, true); err != nil {
		t.Fatal(err)
	}
	if err := m.reportProgress(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if lastBody.Status != "complete" || lastBody.Percent != 100 {
		t.Fatalf("complete report = %+v", lastBody)
	}
}

func TestNumberedDirectoriesFlattenAndNestedDeepestWins(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.addShareDir("0", "A", "A")
	fq.addShareFile("A", "F1", "E01.mp4", 100)
	fq.addShareFile("A", "F2", "E02.mp4", 100)
	fq.addShareDir("A", "SP", "特别篇")
	fq.addShareFile("SP", "F3", "SP01.mp4", 100)
	n1, n0 := 1, 0
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "编号剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{
			{FID: "A", Path: "/A", Name: "A", IsDir: true, Number: &n1},
			{FID: "SP", Path: "/A/特别篇", Name: "特别篇", IsDir: true, Number: &n0},
		},
		TmdbID: 1, TmdbMediaType: "tv", TmdbSeasons: []store.TmdbSeason{{SeasonNumber: 0, EpisodeCount: 8}, {SeasonNumber: 1, EpisodeCount: 10}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 3 || res.Failed != 0 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	byName := map[string]store.ShareSaved{}
	for _, r := range saved {
		byName[r.FileName] = r
	}
	if byName["E01.mp4"].DstPath != "/dst/Season 1/E01.mp4" || byName["E02.mp4"].DstPath != "/dst/Season 1/E02.mp4" || byName["SP01.mp4"].DstPath != "/dst/Season 0/SP01.mp4" {
		t.Fatalf("flat Season target paths wrong: %+v", saved)
	}
	if fq.findPath("/dst/A") != "" {
		t.Fatal("original /A hierarchy must be ignored for numbered dirs")
	}
	if byName["E01.mp4"].Season != 1 || byName["E02.mp4"].Season != 1 || byName["SP01.mp4"].Season != 0 {
		t.Fatalf("saved seasons = %+v", saved)
	}
	task, _ := st.ShareTask(id)
	prog := ComputeProgress(task, saved)
	if prog.Total != 18 || prog.Complete {
		t.Fatalf("progress = %+v", prog)
	}
	if len(prog.Seasons) != 2 {
		t.Fatalf("season progress = %+v", prog.Seasons)
	}
}

func TestCrossBranchNumberingAndAutoSnapshot(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	// Two branches, only one file each, flattened to Season 0/1.
	fq.addShareDir("0", "X", "分支X")
	fq.addShareDir("0", "Y", "分支Y")
	fq.addShareFile("X", "X1", "01.mp4", 100)
	fq.addShareFile("Y", "Y1", "01.mp4", 100)
	fq.shareByFID["X1"] = fakeEntry{FID: "X1", Name: "01.mp4", Size: 100, Token: "t"}
	fq.shareByFID["Y1"] = fakeEntry{FID: "Y1", Name: "01.mp4", Size: 100, Token: "t"}
	n1, n0 := 1, 0
	// Use one-episode seasons so saving both completes the task.
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "跨分支", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/flat",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{
			{FID: "X", Path: "/分支X", Name: "分支X", IsDir: true, Number: &n1},
			{FID: "Y", Path: "/分支Y", Name: "分支Y", IsDir: true, Number: &n0},
		},
		TmdbID: 2, TmdbMediaType: "tv", TmdbSeasons: []store.TmdbSeason{{SeasonNumber: 0, EpisodeCount: 1}, {SeasonNumber: 1, EpisodeCount: 1}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if fq.findPath("/flat/Season 1") == "" || fq.findPath("/flat/Season 0") == "" || fq.findPath("/flat/分支X") != "" || fq.findPath("/flat/分支Y") != "" {
		t.Fatal("cross-branch numbered dirs must flatten to Season 0/1 only")
	}
	snaps, _ := st.FollowSnapshots()
	if len(snaps) != 1 || snaps[0].CompletionType != "auto" {
		t.Fatalf("snapshots = %+v", snaps)
	}
	if !strings.Contains(snaps[0].SnapshotJSON, `"complete":true`) || !strings.Contains(snaps[0].SnapshotJSON, "/flat") {
		t.Fatalf("snapshot json = %s", snaps[0].SnapshotJSON)
	}
	// A second check must not duplicate the snapshot.
	if _, err := m.CheckNow(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	snaps, _ = st.FollowSnapshots()
	if len(snaps) != 1 {
		t.Fatalf("duplicate snapshot: %d", len(snaps))
	}
	// Deleting the task keeps the archive snapshot.
	if err := st.DeleteShareTask(id); err != nil {
		t.Fatal(err)
	}
	snaps, _ = st.FollowSnapshots()
	if len(snaps) != 1 {
		t.Fatal("snapshot must survive task deletion")
	}
}

func TestIgnoreExtensionUsesRenamedStemAndLargerFile(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	// Two different original names rename to the same target stem after template.
	fq.children["SF"] = nil
	fq.addShareFile("SF", "A1", "E01.mp4", 100)
	fq.addShareFile("SF", "A2", "第1集.mkv", 300)
	fq.shareByFID["A1"] = fakeEntry{FID: "A1", Name: "E01.mp4", Size: 100, Token: "t"}
	fq.shareByFID["A2"] = fakeEntry{FID: "A2", Name: "第1集.mkv", Size: 300, Token: "t"}
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ign",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: true, RenameTemplate: `{title}.S{season:02}E{episode:02}.{ext}`,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 || res.Skipped < 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "第1集.mkv" || saved[0].SavedName != "剧集.S01E01.mkv" {
		t.Fatalf("saved = %+v", saved)
	}
	// Next check: the smaller duplicate has no saved record, but renamed-stem
	// dedupe must still skip it.
	res, err = m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 0 {
		t.Fatalf("second check res=%+v err=%v", res, err)
	}
}

func TestIgnoreExtensionOffUsesExtensionPriorityAndKeepsOne(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "A1", "E01.mkv", 200)
	fq.addShareFile("SF", "A2", "E01.mp4", 200)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ign2",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: false,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 || res.Skipped < 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "E01.mp4" {
		t.Fatalf("saved = %+v", saved)
	}
	// Without ignoring extension, larger size still beats extension priority.
	fq.children["SF"] = nil
	fq.addShareFile("SF", "B1", "E02.mkv", 500)
	fq.addShareFile("SF", "B2", "E02.mp4", 100)
	id2, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集2", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ign3",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: false,
	})
	res, err = m.CheckNow(context.Background(), id2)
	if err != nil || res.Saved != 1 {
		t.Fatalf("res2=%+v err=%v", res, err)
	}
	saved, _ = st.ShareSavedList(id2)
	if len(saved) != 1 || saved[0].FileName != "E02.mkv" {
		t.Fatalf("saved2 = %+v", saved)
	}
}

func TestIgnoreExtensionPrefersQualityOverSize(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "Q1", "E01.1080p.mp4", 500)
	fq.addShareFile("SF", "Q2", "E01.2160p.mp4", 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ignq",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: true, RenameTemplate: `{title}.S{season:02}E{episode:02}.{ext}`,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 || res.Skipped < 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "E01.2160p.mp4" || saved[0].SavedName != "剧集.S01E01.mp4" {
		t.Fatalf("saved = %+v", saved)
	}
}

func TestIgnoreExtensionExtensionPriorityOnEqualSize(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "P1", "E02.mkv", 200)
	fq.addShareFile("SF", "P2", "E02.mp4", 200)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ignp",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: false,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 || res.Skipped < 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "E02.mp4" || saved[0].SavedName != "E02.mp4" {
		t.Fatalf("saved = %+v", saved)
	}
	// IgnoreExtension=true skips the extension category; equal size/quality ties randomly.
	fq.children["SF"] = nil
	fq.addShareFile("SF", "Q1", "E03.mkv", 200)
	fq.addShareFile("SF", "Q2", "E03.mp4", 200)
	id2, _ := st.SaveShareTask(&store.ShareTask{
		Name: "剧集3", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/ignp2",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: true,
		IgnoreExtension: true,
	})
	old := candidateRandIntn
	candidateRandIntn = func(n int) int { return 0 }
	defer func() { candidateRandIntn = old }()
	res, err = m.CheckNow(context.Background(), id2)
	if err != nil || res.Saved != 1 || res.Skipped < 1 {
		t.Fatalf("res2=%+v err=%v", res, err)
	}
	saved, _ = st.ShareSavedList(id2)
	if len(saved) != 1 || (saved[0].FileName != "E03.mkv" && saved[0].FileName != "E03.mp4") {
		t.Fatalf("saved2 = %+v", saved)
	}
}

func TestGlobalDedupePriorityConfigChangesResult(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "G1", "E04.2160p.mp4", 100)
	fq.addShareFile("SF", "G2", "E04.1080p.mp4", 500)
	task := &store.ShareTask{
		Name: "剧集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/cfg1",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: true, IgnoreExtension: true,
		RenameTemplate: `{title}.S{season:02}E{episode:02}.{ext}`,
	}
	id, _ := st.SaveShareTask(task)
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].FileName != "E04.2160p.mp4" {
		t.Fatalf("default priority saved=%+v", saved)
	}
	// Reorder resolution tags so 1080p wins, use a fresh task/save path and rerun.
	cfg := dedupe.Default()
	cfg.Quality.Groups[dedupe.KeyResolution] = []string{"1080p/FHD", "4K/2160p/UHD"}
	if err := st.UpdateConfig(func(c *store.Config) { c.DedupePriority = &cfg }); err != nil {
		t.Fatal(err)
	}
	task2 := *task
	task2.ID = 0
	task2.SavePath = "/cfg2"
	id2, _ := st.SaveShareTask(&task2)
	res, err = m.CheckNow(context.Background(), id2)
	if err != nil || res.Saved != 1 {
		t.Fatalf("res2=%+v err=%v", res, err)
	}
	saved, _ = st.ShareSavedList(id2)
	if len(saved) != 1 || saved[0].FileName != "E04.1080p.mp4" {
		t.Fatalf("custom priority saved=%+v", saved)
	}
}

func TestRenameTitlePriority(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "T1", "Filename.Title.S01E01.mkv", 100)
	base := store.ShareTask{
		Name: "任务标题", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/tit1",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: true,
		RenameTemplate: `{title}.S{season:02}E{episode:02}.{ext}`,
	}
	// Task name beats parsed filename title.
	id, _ := st.SaveShareTask(&base)
	if res, err := m.CheckNow(context.Background(), id); err != nil || res.Saved != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 || saved[0].SavedName != "任务标题.S01E01.mkv" {
		t.Fatalf("task-name saved=%+v", saved)
	}
	// TMDB title overrides task name.
	fq.children["SF"] = nil
	fq.addShareFile("SF", "T2", "Filename.Title.S01E01.mkv", 100)
	tmdbTask := base
	tmdbTask.SavePath = "/tit2"
	tmdbTask.TmdbID = 123
	tmdbTask.TmdbTitle = "TMDB标题"
	tmdbTask.TmdbOriginalTitle = "TMDB Original"
	id2, _ := st.SaveShareTask(&tmdbTask)
	if res, err := m.CheckNow(context.Background(), id2); err != nil || res.Saved != 1 {
		t.Fatalf("res2=%+v err=%v", res, err)
	}
	saved, _ = st.ShareSavedList(id2)
	if len(saved) != 1 || saved[0].SavedName != "TMDB标题.S01E01.mkv" {
		t.Fatalf("tmdb saved=%+v", saved)
	}
	// Empty task name falls back to parsed filename title.
	fq.children["SF"] = nil
	fq.addShareFile("SF", "T3", "Filename.Title.S01E01.mkv", 100)
	fallback := base
	fallback.Name = ""
	fallback.SavePath = "/tit3"
	id3, _ := st.SaveShareTask(&fallback)
	if res, err := m.CheckNow(context.Background(), id3); err != nil || res.Saved != 1 {
		t.Fatalf("res3=%+v err=%v", res, err)
	}
	saved, _ = st.ShareSavedList(id3)
	if len(saved) != 1 || saved[0].SavedName != "Filename.Title.S01E01.mkv" {
		t.Fatalf("fallback saved=%+v", saved)
	}
	// TMDB original title is exposed via original_title token.
	info := media.Info{Title: "Parsed", OriginalTitle: "ParsedOrig"}
	got := renameInfoForTask(&store.ShareTask{TmdbID: 1, TmdbTitle: "TMDB", TmdbOriginalTitle: "TMDB Orig"}, info)
	if got.Title != "TMDB" || got.OriginalTitle != "TMDB Orig" {
		t.Fatalf("tmdb info=%+v", got)
	}
	got = renameInfoForTask(&store.ShareTask{Name: "任务"}, info)
	if got.Title != "任务" || got.OriginalTitle != "ParsedOrig" {
		t.Fatalf("task info=%+v", got)
	}
	got = renameInfoForTask(&store.ShareTask{}, info)
	if got.Title != "Parsed" || got.OriginalTitle != "ParsedOrig" {
		t.Fatalf("fallback info=%+v", got)
	}
}

func TestCronNormalize(t *testing.T) {
	cases := []struct {
		in, want string
		err      bool
	}{
		{"0 3 * * *", "0 3 * * *", false},
		{"0 0 3 * * ?", "0 0 3 * * *", false},
		{"*/30 * * * *", "*/30 * * * *", false},
		{"@daily", "@daily", false},
		{"0 0 3 * * * *", "0 0 3 * * *", false},
		{"0 0 3 * * * 2025", "", true},
		{"bad cron", "", true},
		{"", "", true},
	}
	for _, c := range cases {
		got, err := NormalizeCron(c.in)
		if c.err {
			if err == nil {
				t.Errorf("NormalizeCron(%q) expected error, got %q", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("NormalizeCron(%q) = %q err=%v, want %q", c.in, got, err, c.want)
		}
	}
}

func TestReopenRecreatesDeletedTargetAndRetransfers(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "重转", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/reopen",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 2 {
		t.Fatalf("initial res=%+v err=%v", res, err)
	}
	// Manually delete /reopen from own drive.
	fid := fq.findPath("/reopen")
	if fid == "" {
		t.Fatal("target dir not created")
	}
	fq.mu.Lock()
	var root []fakeEntry
	for _, e := range fq.own["0"] {
		if e.FID != fid {
			root = append(root, e)
		}
	}
	fq.own["0"] = root
	fq.mu.Unlock()
	// Reopen detects deleted directory, recreates it and clears records.
	rr, err := m.ReopenTask(context.Background(), id)
	if err != nil || !rr.Recreated || rr.ClearedRecords != 2 {
		t.Fatalf("reopen = %+v err=%v", rr, err)
	}
	if fq.findPath("/reopen") == "" {
		t.Fatal("reopen must recreate target dir")
	}
	// Immediate check re-saves both files.
	res, err = m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 2 {
		t.Fatalf("recheck res=%+v err=%v", res, err)
	}
	if fq.findPath("/reopen") == "" {
		t.Fatal("target dir missing after recheck")
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 2 {
		t.Fatalf("saved records = %d", len(saved))
	}
}

func TestReopenRestoresOnlyMissingTargetFiles(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "部分重转", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/part",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	if res, err := m.CheckNow(context.Background(), id); err != nil || res.Saved != 2 {
		t.Fatalf("initial res=%+v err=%v", res, err)
	}
	// Delete one target file.
	dirFID := fq.findPath("/part")
	saved, _ := st.ShareSavedList(id)
	var victim string
	if len(saved) > 0 {
		victim = saved[0].SavedName
	}
	fq.mu.Lock()
	var kept []fakeEntry
	for _, e := range fq.own[dirFID] {
		if e.Name != victim {
			kept = append(kept, e)
		}
	}
	fq.own[dirFID] = kept
	fq.mu.Unlock()
	rr, err := m.ReopenTask(context.Background(), id)
	if err != nil || rr.Recreated || rr.ClearedRecords != 1 {
		t.Fatalf("reopen = %+v err=%v", rr, err)
	}
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 {
		t.Fatalf("recheck should restore only 1 missing file: %+v err=%v", res, err)
	}
	if n, _ := st.ShareSavedCount(id); n != 2 {
		t.Fatalf("saved count = %d, want 2", n)
	}
	// With all files present, reopen clears nothing and check saves nothing.
	rr, err = m.ReopenTask(context.Background(), id)
	if err != nil || rr.ClearedRecords != 0 {
		t.Fatalf("reopen with all files = %+v err=%v", rr, err)
	}
	res, err = m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 0 {
		t.Fatalf("check with all files present = %+v err=%v", res, err)
	}
}

func TestNormalCheckRecreatesDeletedSaveRoot(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "兜底", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/guard",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	if res, err := m.CheckNow(context.Background(), id); err != nil || res.Saved != 2 {
		t.Fatalf("initial res=%+v err=%v", res, err)
	}
	fid := fq.findPath("/guard")
	fq.mu.Lock()
	var root []fakeEntry
	for _, e := range fq.own["0"] {
		if e.FID != fid {
			root = append(root, e)
		}
	}
	fq.own["0"] = root
	fq.mu.Unlock()
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 2 {
		t.Fatalf("guard check res=%+v err=%v", res, err)
	}
	if fq.findPath("/guard") == "" {
		t.Fatal("save root not recreated")
	}
}

func TestShareTaskUsesBoundAccountAndNode(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.addShareFile("SF", "F1", "E01.mp4", 10)
	// Bound account that the resolver cannot resolve must error instead of
	// silently falling back to the default local account.
	m.SetAccountResolver(func(id int64) *quark.Client { return nil })
	fq.addShareDir("0", "SF", "剧集")
	badID, _ := st.SaveShareTask(&store.ShareTask{
		Name: "账号隔离", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false, QuarkAccountID: 99,
	})
	if _, err := m.CheckNow(context.Background(), badID); err == nil || !strings.Contains(err.Error(), "所选夸克账号") {
		t.Fatalf("missing bound account error = %v", err)
	}

	// Progress reporting routes to the bound transfer node URL/token.
	var mu sync.Mutex
	var gotAuth, gotPath string
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(nodeSrv.Close)
	nodeID, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: nodeSrv.URL, Token: "node-token", Enabled: true, IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	// Make config point elsewhere to prove node settings win.
	_ = st.UpdateConfig(func(c *store.Config) { c.TransferURL = "http://127.0.0.1:1"; c.TransferToken = "bad" })
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "节点上报", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: true, TransferJobID: 12, TransferNodeID: nodeID,
	})
	if err := m.reportProgress(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer node-token" || gotPath != "/api/integration/v1/progress/share-"+fmt.Sprint(id) {
		t.Fatalf("node report auth=%q path=%q", gotAuth, gotPath)
	}
}

func TestShareLinkInvalidEmptySelectedDirectory(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.addShareDir("SF", "EMPTY", "empty")
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "空目录", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mp4,mkv", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{{FID: "EMPTY", Path: "/剧集/empty", Name: "empty", IsDir: true}},
	})
	if _, err := m.CheckNow(context.Background(), id); err == nil {
		t.Fatal("empty selected directory must fail")
	} else if !strings.Contains(err.Error(), "所选链接目录为空") {
		t.Fatalf("err = %v", err)
	}
	task, _ := st.ShareTask(id)
	if !task.LinkInvalid || !strings.Contains(task.LinkInvalidReason, "所选链接目录为空") || task.LastStatus != "link_invalid" {
		t.Fatalf("task = %+v", task)
	}
}

func TestShareLinkStaleUsesCustomMaxUpdateDays(t *testing.T) {
	m, st, _, _ := newShareTestEnv(t)
	old := time.Now().Add(-4 * 24 * time.Hour)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "长期未更新", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false, MaxUpdateDays: 3, LastNewAt: old.Unix(),
		SelectedItems: []store.SelectedItem{{FID: "S1", Path: "/剧集/E01.mp4", Name: "E01.mp4"}},
	})
	if err := st.AddShareSaved(store.ShareSaved{
		TaskID: id, SrcFID: "S1", SrcPath: "/剧集/E01.mp4", DstPath: "/E01.mp4",
		FileName: "E01.mp4", SavedName: "E01.mp4", Size: 100, Season: 1, Episode: 1, SavedAt: old.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 0 {
		t.Fatalf("res = %+v", res)
	}
	task, _ := st.ShareTask(id)
	if !task.LinkInvalid || !strings.Contains(task.LinkInvalidReason, "超过 3 天未更新新集") || task.LastStatus != "link_invalid" {
		t.Fatalf("task = %+v", task)
	}
}

func TestShareNewEpisodeUpdatesLastNewAtAndClearsInvalid(t *testing.T) {
	m, st, _, _ := newShareTestEnv(t)
	old := time.Now().Add(-10 * 24 * time.Hour).Unix()
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "恢复更新", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false, MaxUpdateDays: 3, LastNewAt: old,
		LinkInvalid: true, LinkInvalidReason: "超过 3 天未更新新集", LinkInvalidAt: old,
		SelectedItems: []store.SelectedItem{{FID: "S1", Path: "/剧集/E01.mp4", Name: "E01.mp4"}},
	})
	before := time.Now().Unix()
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 1 {
		t.Fatalf("res = %+v", res)
	}
	task, _ := st.ShareTask(id)
	if task.LastNewAt < before || task.LinkInvalid || task.LinkInvalidReason != "" {
		t.Fatalf("task after new save = %+v", task)
	}
}

func TestSharePathTemplateUsesTMDBAndTechnicalTags(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	name := "Dune.2021.2160p.WEB-DL.x265.10bit.HDR10+.DTS-HD.MA.7.1-GROUP.mkv"
	fq.addShareFile("SF", "A1", name, 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "沙丘任务", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/归档",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		TmdbID: 438631, TmdbMediaType: "movie", TmdbTitle: "沙丘", TmdbYear: 2021,
		RenameTemplate: `{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if}{if:edition} · {edition}{/if}{if:resolution} · {resolution}{/if}{if:video_codec} · {video_codec:upper}{/if}{if:audio_codec} · {audio_codec}{/if}{if:customization} · {customization}{/if}{if:release_group} · {release_group}{/if}{if:original_name~[CAS]} [CAS]{/if}{file_ext}`,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 {
		t.Fatalf("saved = %+v", saved)
	}
	wantName := "沙丘 (2021) · 2160p · X265 · DTS-HD MA · GROUP.mkv"
	wantPath := "/归档/沙丘 (2021) {tmdb=438631}/" + wantName
	if saved[0].SavedName != wantName || saved[0].DstPath != wantPath {
		t.Fatalf("saved = %+v, want name=%q path=%q", saved[0], wantName, wantPath)
	}
}

func TestRenameTMDBYearPriority(t *testing.T) {
	rule := rename.Rule{Template: `{title}{if:year}.{year}{/if}.S{season:02}E{episode:02}.{ext}`}
	info := media.Info{Title: "Dune", Year: 2020, Season: 1, Episode: 1}
	cases := []struct {
		name string
		task *store.ShareTask
		want string
	}{
		{"TMDB year wins over parsed year", &store.ShareTask{Name: "沙丘", TmdbID: 438631, TmdbYear: 2021}, "沙丘.2021.S01E01.mkv"},
		{"parsed year fallback when no TMDB year", &store.ShareTask{Name: "沙丘"}, "沙丘.2020.S01E01.mkv"},
		{"ignore year suppresses TMDB and parsed year", &store.ShareTask{Name: "沙丘", TmdbYear: 2021, IgnoreYear: true}, "沙丘.S01E01.mkv"},
	}
	for _, c := range cases {
		ctx := rename.Context{Task: c.task.Name, Seq: 1, Info: renameInfoForTask(c.task, info), TMDBID: c.task.TmdbID, TMDBYear: renameTMDBYearForTask(c.task)}
		out, _, err := rule.ApplyWithContext("orig.mkv", ctx)
		if err != nil || out != c.want {
			t.Fatalf("%s: out=%q err=%v want=%q", c.name, out, err, c.want)
		}
	}
}

func TestShareRenameTMDBYearOverridesFilenameYear(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.children["SF"] = nil
	fq.addShareFile("SF", "A1", "Dune.2020.1080p.mkv", 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "沙丘任务", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/归档",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		TmdbID: 438631, TmdbMediaType: "movie", TmdbTitle: "沙丘", TmdbYear: 2021,
		RenameTemplate: `{title}{if:year} ({year}){/if}/{title}{if:year} ({year}){/if}{file_ext}`,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 1 {
		t.Fatalf("saved = %+v", saved)
	}
	if saved[0].SavedName != "沙丘 (2021).mkv" || saved[0].DstPath != "/归档/沙丘 (2021)/沙丘 (2021).mkv" {
		t.Fatalf("TMDB year not prioritized: %+v", saved[0])
	}
}

func TestIgnoreYearRenameRules(t *testing.T) {
	rule := rename.Rule{Template: `{title}{if:year}.{year}{/if}.S{season:02}E{episode:02}.{ext}`}
	info := media.Info{Title: "Dune", Year: 2021, Season: 1, Episode: 1}
	cases := []struct {
		name string
		task *store.ShareTask
		want string
	}{
		{"unchecked keeps year", &store.ShareTask{Name: "沙丘", TmdbYear: 2021}, "沙丘.2021.S01E01.mkv"},
		{"checked ignores parsed and tmdb year", &store.ShareTask{Name: "沙丘", IgnoreYear: true, TmdbYear: 2021}, "沙丘.S01E01.mkv"},
		{"checked ignores folder-derived year", &store.ShareTask{Name: "沙丘", IgnoreYear: true}, "沙丘.S01E01.mkv"},
		{"checked task name year remains title only", &store.ShareTask{Name: "沙丘 2021", IgnoreYear: true, TmdbYear: 2021}, "沙丘 2021.S01E01.mkv"},
	}
	for _, c := range cases {
		ctx := rename.Context{Task: c.task.Name, Seq: 1, Info: renameInfoForTask(c.task, info), TMDBID: c.task.TmdbID, TMDBYear: renameTMDBYearForTask(c.task)}
		out, _, err := rule.ApplyWithContext("orig.mkv", ctx)
		if err != nil || out != c.want {
			t.Fatalf("%s: out=%q err=%v want=%q", c.name, out, err, c.want)
		}
	}
}

func TestSelectedDirectoryWithFilesAndStaleFIDPathMatch(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	// Single root folder 剧集 contains 电影/{01.mkv,2.mkv,3.mkv}.
	fq.addShareDir("SF", "MOV", "电影")
	fq.addShareFile("MOV", "M1", "01.mkv", 10)
	fq.addShareFile("MOV", "M2", "2.mkv", 20)
	fq.addShareFile("MOV", "M3", "3.mkv", 30)
	fq.addShareDir("MOV", "SKIP", "未勾选子目录")
	fq.addShareFile("SKIP", "SK1", "skip.mkv", 40)
	// Stale FID + path without root prefix: should still match by normalized path.
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "电影合集", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{{FID: "STALE-FID", Path: "/电影", Name: "电影", IsDir: true}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatalf("check err: %v", err)
	}
	if res.Saved != 3 || res.Failed != 0 {
		t.Fatalf("res = %+v", res)
	}
	task, _ := st.ShareTask(id)
	if task.LinkInvalid || task.LastStatus != "success" {
		t.Fatalf("task = %+v", task)
	}
	root := fq.findPath("/dst")
	if names := strings.Join(entryNames(fq, root), ","); names != "01.mkv,2.mkv,3.mkv" {
		t.Fatalf("root names = %q", names)
	}
	if fq.findPath("/dst/电影") != "" || fq.findPath("/dst/剧集") != "" || fq.findPath("/dst/电影/未勾选子目录") != "" {
		t.Fatal("selected dir / parents / unchecked subdir must not be saved")
	}
}

func TestNestedCheckedChildKeepsRelativePathOnly(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.addShareDir("SF", "MOV", "电影")
	fq.addShareFile("MOV", "M1", "01.mkv", 10)
	fq.addShareDir("MOV", "SUB", "花絮")
	fq.addShareFile("SUB", "S1", "sp.mkv", 20)
	fq.addShareDir("SUB", "DEEP", "未勾选")
	fq.addShareFile("DEEP", "D1", "deep.mkv", 30)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "嵌套勾选", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{
			{FID: "MOV", Path: "/剧集/电影", Name: "电影", IsDir: true},
			{FID: "SUB", Path: "/剧集/电影/花絮", Name: "花絮", IsDir: true},
		},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	root := fq.findPath("/dst")
	if names := strings.Join(entryNames(fq, root), ","); names != "01.mkv,花絮" {
		t.Fatalf("root names = %q", names)
	}
	sub := fq.findPath("/dst/花絮")
	if names := strings.Join(entryNames(fq, sub), ","); names != "sp.mkv" {
		t.Fatalf("sub names = %q", names)
	}
	if fq.findPath("/dst/电影") != "" || fq.findPath("/dst/花絮/未勾选") != "" {
		t.Fatal("unchecked structure must not be saved")
	}
}

func TestSelectedDirectoryMissingAndExtensionMismatch(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.addShareDir("SF", "ONLY", "onlymkv")
	fq.addShareFile("ONLY", "O1", "01.mkv", 10)
	// Missing selection must not be reported as an empty link.
	id1, _ := st.SaveShareTask(&store.ShareTask{
		Name: "不存在目录", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst1",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{{FID: "GONE", Path: "/不存在", Name: "不存在", IsDir: true}},
	})
	_, err := m.CheckNow(context.Background(), id1)
	if err == nil || !strings.Contains(err.Error(), "所选目录不存在或分享内容已变化") || strings.Contains(err.Error(), "所选链接目录为空") {
		t.Fatalf("missing selection err = %v", err)
	}
	t1, _ := st.ShareTask(id1)
	if t1.LinkInvalid || t1.LastStatus != "failed" {
		t.Fatalf("missing selection task = %+v", t1)
	}
	// Existing selected directory with only mkv files but task filters mp4:
	// not a link-invalid state; just no new files.
	id2, _ := st.SaveShareTask(&store.ShareTask{
		Name: "扩展名不匹配", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst2",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		SelectedItems: []store.SelectedItem{{FID: "ONLY", Path: "/剧集/onlymkv", Name: "onlymkv", IsDir: true}},
	})
	if _, err := m.CheckNow(context.Background(), id2); err != nil {
		t.Fatalf("extension mismatch check err: %v", err)
	}
	t2, _ := st.ShareTask(id2)
	if t2.LinkInvalid || t2.LastStatus != "success" {
		t.Fatalf("extension mismatch task = %+v", t2)
	}
}

func TestTransientCheckFailureKeepsLastSuccessStatus(t *testing.T) {
	m, st, _, _ := newShareTestEnv(t)
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":503,"message":"系统繁忙，请稍后重试"}`))
	}))
	t.Cleanup(failSrv.Close)
	failQ := quark.New(quark.Options{Cookie: "a=b"})
	failQ.SetTestBase(failSrv.URL)
	m.quark = func() *quark.Client { return failQ }
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "临时失败", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/dst",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
	})
	now := time.Now().Unix()
	_ = st.SetShareTaskResult(id, "success", "新增转存 1，重命名 0，跳过 0，失败 0", now)
	if _, err := m.CheckNow(context.Background(), id); err == nil {
		t.Fatal("transient failure should return error")
	}
	task, _ := st.ShareTask(id)
	if task.LastStatus != "success" || task.LinkInvalid {
		t.Fatalf("transient failure must keep success status: %+v", task)
	}
	if !strings.Contains(task.LastMessage, "本次检查暂时失败") || !strings.Contains(task.LastMessage, "已保留上次成功状态") {
		t.Fatalf("transient message = %q", task.LastMessage)
	}
}

func TestShareReorgSplitSeasonsDefaultTemplateAndGaps(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	// Mixed seasons wrongly named as one continuous range; 03 and 14 are gaps.
	for _, n := range []string{"01", "02", "04", "13", "15"} {
		fq.addShareFile("SF", "F"+n, n+"_4K_HDR.mp4", 100)
	}
	id, err := st.SaveShareTask(&store.ShareTask{
		Name: "某剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/入库/某剧",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		Reorg: store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
			{FromStart: 1, FromEnd: 12, ToSeason: 1, ToStart: 1},
			{FromStart: 13, FromEnd: 25, ToSeason: 2, ToStart: 1},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 5 || res.Failed != 0 {
		t.Fatalf("result = %+v", res)
	}
	root := fq.findPath("/入库/某剧")
	s1 := fq.findPath("/入库/某剧/Season 01")
	s2 := fq.findPath("/入库/某剧/Season 02")
	if root == "" || s1 == "" || s2 == "" {
		t.Fatalf("dirs root=%q s1=%q s2=%q", root, s1, s2)
	}
	names1 := entryNames(fq, s1)
	names2 := entryNames(fq, s2)
	// 04 -> S01E04 and old 15 -> S02E03: gaps are preserved, not compacted.
	if strings.Join(names1, ",") != "某剧.S01E01.mp4,某剧.S01E02.mp4,某剧.S01E04.mp4" {
		t.Fatalf("season 01 names = %v", names1)
	}
	if strings.Join(names2, ",") != "某剧.S02E01.mp4,某剧.S02E03.mp4" {
		t.Fatalf("season 02 names = %v", names2)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 5 {
		t.Fatalf("saved rows = %d", len(saved))
	}
	want := map[string][2]int{
		"01": {1, 1}, "02": {1, 2}, "04": {1, 4}, "13": {2, 1}, "15": {2, 3},
	}
	for _, sr := range saved {
		n := strings.Split(sr.FileName, "_")[0]
		w := want[n]
		if sr.Season != w[0] || sr.Episode != w[1] {
			t.Fatalf("saved %s season/episode = %d/%d want %d/%d", sr.FileName, sr.Season, sr.Episode, w[0], w[1])
		}
	}
	// Incremental check must not save duplicates.
	saveCalls := fq.saveCalls
	res, err = m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 0 || fq.saveCalls != saveCalls {
		t.Fatalf("second check = %+v saveCalls=%d", res, saveCalls)
	}
}

func TestShareReorgSeason00AndCustomPathTemplate(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	fq.addShareFile("SF", "F01", "01.mp4", 100)
	fq.addShareFile("SF", "F02", "02.mp4", 100)
	// Custom template with its own directory path: reorg must not double-nest Season.
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "某剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/入库/某剧",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		RenameTemplate: "{title}/Season {season:02}/{title}.S{season:02}E{episode:02}.{ext}",
		Reorg: store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
			{FromStart: 1, FromEnd: 2, ToSeason: 0, ToStart: 1},
		}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 2 || res.Failed != 0 {
		t.Fatalf("result = %+v", res)
	}
	s0 := fq.findPath("/入库/某剧/某剧/Season 00")
	if s0 == "" {
		savedRows, _ := st.ShareSavedList(id)
		root := fq.findPath("/入库/某剧")
		t.Fatalf("Season 00 path missing root=%q rootNames=%v saved=%+v", root, entryNames(fq, root), savedRows)
	}
	if got := strings.Join(entryNames(fq, s0), ","); got != "某剧.S00E01.mp4,某剧.S00E02.mp4" {
		t.Fatalf("season 00 names = %q", got)
	}
	if fq.findPath("/入库/某剧/Season 00") != "" {
		t.Fatal("reorg auto Season dir must not be applied when template has its own path")
	}
}

func TestShareReorgUnmatchedFileStaysOriginal(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["0"] = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	fq.addShareFile("SF", "F01", "01.mp4", 100)
	fq.addShareFile("SF", "F99", "99.mp4", 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "某剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/入库/某剧",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false,
		Reorg: store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
			{FromStart: 1, FromEnd: 2, ToSeason: 1, ToStart: 1},
		}},
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Saved != 2 {
		t.Fatalf("result = %+v", res)
	}
	root := fq.findPath("/入库/某剧")
	s1 := fq.findPath("/入库/某剧/Season 01")
	if s1 == "" || strings.Join(entryNames(fq, s1), ",") != "某剧.S01E01.mp4" {
		t.Fatalf("season 01 = %v", entryNames(fq, s1))
	}
	rootNames := entryNames(fq, root)
	foundUnmatched := false
	for _, n := range rootNames {
		if n == "某剧.S01E99.mp4" {
			foundUnmatched = true
		}
	}
	if !foundUnmatched {
		t.Fatalf("unmatched file should stay in root with parsed info, got %v", rootNames)
	}
}
