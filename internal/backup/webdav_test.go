package backup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

type fakeWebDAV struct {
	mu         sync.Mutex
	prefix     string
	user, pass string
	forbidMove bool
	dirs       map[string]bool
	files      map[string][]byte
}

func newFakeWebDAV() *fakeWebDAV {
	return &fakeWebDAV{prefix: "/dav", user: "u", pass: "p", dirs: map[string]bool{"": true}, files: map[string][]byte{}}
}

func (f *fakeWebDAV) rel(r *http.Request) string {
	p := r.URL.Path
	if !strings.HasPrefix(p, f.prefix) {
		return ""
	}
	p = strings.TrimPrefix(p, f.prefix)
	p = strings.Trim(p, "/")
	if dec, err := url.PathUnescape(p); err == nil {
		p = dec
	}
	return p
}

func (f *fakeWebDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, p, ok := r.BasicAuth()
	if !ok || u != f.user || p != f.pass {
		w.Header().Set("WWW-Authenticate", `Basic realm="dav"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rel := f.rel(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case "MKCOL":
		if f.dirs[rel] || f.files[rel] != nil {
			http.Error(w, "exists", http.StatusMethodNotAllowed)
			return
		}
		parent := path.Dir(rel)
		if parent == "." {
			parent = ""
		}
		if !f.dirs[parent] {
			http.Error(w, "missing parent", http.StatusConflict)
			return
		}
		f.dirs[rel] = true
		w.WriteHeader(http.StatusCreated)
	case "PUT":
		raw, _ := io.ReadAll(r.Body)
		f.files[rel] = raw
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		if f.forbidMove {
			http.Error(w, "not supported", http.StatusMethodNotAllowed)
			return
		}
		dst := r.Header.Get("Destination")
		du, err := url.Parse(dst)
		if err != nil {
			http.Error(w, "bad destination", http.StatusBadRequest)
			return
		}
		dr := strings.TrimPrefix(du.Path, f.prefix)
		dr = strings.Trim(dr, "/")
		if dec, err := url.PathUnescape(dr); err == nil {
			dr = dec
		}
		raw, ok := f.files[rel]
		if !ok {
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		delete(f.files, rel)
		f.files[dr] = raw
		w.WriteHeader(http.StatusCreated)
	case "DELETE":
		delete(f.files, rel)
		delete(f.dirs, rel)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if !f.dirs[rel] {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var children []string
		prefix := rel
		if prefix != "" {
			prefix += "/"
		}
		for d := range f.dirs {
			if d == rel || d == "" || !strings.HasPrefix(d, prefix) {
				continue
			}
			if strings.Contains(strings.TrimPrefix(d, prefix), "/") {
				continue
			}
			children = append(children, d)
		}
		for fp := range f.files {
			if !strings.HasPrefix(fp, prefix) {
				continue
			}
			if strings.Contains(strings.TrimPrefix(fp, prefix), "/") {
				continue
			}
			children = append(children, fp)
		}
		sort.Strings(children)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:">`)
		writeResp := func(p string, isDir bool) {
			href := f.prefix + "/"
			if p != "" {
				href = f.prefix + "/" + (&url.URL{Path: p}).EscapedPath()
			}
			if isDir && !strings.HasSuffix(href, "/") {
				href += "/"
			}
			b.WriteString(`<d:response><d:href>` + xmlEscape(href) + `</d:href><d:propstat><d:prop><d:resourcetype>`)
			if isDir {
				b.WriteString(`<d:collection/>`)
			}
			b.WriteString(`</d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
		}
		writeResp(rel, true)
		for _, c := range children {
			if f.dirs[c] {
				writeResp(c, true)
			} else {
				writeResp(c, false)
			}
		}
		b.WriteString(`</d:multistatus>`)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(b.String()))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func TestWebDAVListPutMoveFallbackAndPrune(t *testing.T) {
	fake := newFakeWebDAV()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ctx := t.Context()
	c, err := NewWebDAVClient(srv.URL+"/dav", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDir(ctx, "/backups/2026"); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if got, err := c.Mkdir(ctx, "/backups", "new"); err != nil || got != "/backups/new" {
		t.Fatalf("mkdir = %q err=%v", got, err)
	}
	entries, err := c.List(ctx, "/backups")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir {
			dirs = append(dirs, e.Name)
		}
	}
	if strings.Join(dirs, ",") != "2026,new" {
		t.Fatalf("dirs = %v entries=%+v", dirs, entries)
	}
	src := filepath.Join(t.TempDir(), "sample.zip")
	if err := os.WriteFile(src, []byte("zip-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, "/backups/new", "one.zip", src); err != nil {
		t.Fatalf("put move: %v", err)
	}
	if string(fake.files["backups/new/one.zip"]) != "zip-bytes" {
		t.Fatalf("uploaded files = %#v", fake.files)
	}
	// Fallback when MOVE is unsupported.
	fake.mu.Lock()
	fake.forbidMove = true
	fake.mu.Unlock()
	if err := c.Put(ctx, "/backups/new", "two.zip", src); err != nil {
		t.Fatalf("put fallback: %v", err)
	}
	if string(fake.files["backups/new/two.zip"]) != "zip-bytes" {
		t.Fatalf("fallback upload missing: %#v", fake.files)
	}
	// Prune only matching prefix and keep newest retention.
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("189pic-bench-backup-v1-2026122%d-000000.zip", i)
		fake.files["backups/new/"+name] = []byte("x")
	}
	fake.files["backups/new/other.zip"] = []byte("x")
	deleted, err := c.Prune(ctx, "/backups/new", "189pic-bench-backup-", 2)
	if err != nil || len(deleted) != 2 {
		t.Fatalf("prune deleted=%v err=%v", deleted, err)
	}
	if _, ok := fake.files["backups/new/other.zip"]; !ok {
		t.Fatal("unrelated file must not be deleted")
	}
	if _, ok := fake.files["backups/new/189pic-bench-backup-v1-20261221-000000.zip"]; ok {
		t.Fatal("oldest matching backup should be pruned")
	}
	if _, ok := fake.files["backups/new/189pic-bench-backup-v1-20261224-000000.zip"]; !ok {
		t.Fatal("newest matching backup must be kept")
	}
}

func TestServiceWebDAVConfigAndSync(t *testing.T) {
	st, _ := openTestStore(t, ModuleBench)
	svc := NewService(st, nil, ModuleBench)
	svc.SetVersion("v0.6.6")

	call := func(method, methodPath, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, methodPath, strings.NewReader(body))
		rec := httptest.NewRecorder()
		switch methodPath {
		case "/api/backup/webdav":
			if method == "GET" {
				svc.HandleWebDAVGet(rec, req)
			} else {
				svc.HandleWebDAVPut(rec, req)
			}
		case "/api/backup/webdav/test":
			svc.HandleWebDAVTest(rec, req)
		case "/api/backup/webdav/list":
			svc.HandleWebDAVList(rec, req)
		case "/api/backup/webdav/mkdir":
			svc.HandleWebDAVMkdir(rec, req)
		case "/api/backup/webdav/sync":
			svc.HandleWebDAVSync(rec, req)
		}
		return rec
	}
	// Invalid config rejected.
	if rec := call("PUT", "/api/backup/webdav", `{"enabled":true,"url":"ftp://bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad url = %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", "/api/backup/webdav", `{"enabled":true,"url":"https://dav.example.com","triggerMode":"cron","cron":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad cron = %d %s", rec.Code, rec.Body.String())
	}
	fake := newFakeWebDAV()
	dav := httptest.NewServer(fake)
	defer dav.Close()
	body := fmt.Sprintf(`{"enabled":true,"url":%q,"username":"u","password":"p","directory":"/sync/backup","triggerMode":"interval","intervalMinutes":60,"retention":2}`, dav.URL+"/dav")
	rec := call("PUT", "/api/backup/webdav", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	// Password is never returned; hasPassword is.
	rec = call("GET", "/api/backup/webdav", "")
	if strings.Contains(rec.Body.String(), `"password"`) || strings.Contains(rec.Body.String(), `"p"`) && !strings.Contains(rec.Body.String(), `"hasPassword":true`) {
		t.Fatalf("GET leaked password: %s", rec.Body.String())
	}
	var info map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info["hasPassword"] != true || info["directory"] != "/sync/backup" || info["nextSyncAt"].(float64) <= 0 {
		t.Fatalf("info = %v", info)
	}
	// Saving with empty password keeps the existing one.
	bodyKeep := fmt.Sprintf(`{"enabled":true,"url":%q,"username":"u","password":"","directory":"/sync/backup","triggerMode":"interval","intervalMinutes":30,"retention":2}`, dav.URL+"/dav")
	if rec := call("PUT", "/api/backup/webdav", bodyKeep); rec.Code != http.StatusOK {
		t.Fatalf("keep save = %d %s", rec.Code, rec.Body.String())
	}
	if st.Config().BackupWebDAV.Password != "p" {
		t.Fatal("empty password should keep saved password")
	}
	// Test connection creates directory and lists it.
	rec = call("POST", "/api/backup/webdav/test", fmt.Sprintf(`{"url":%q,"username":"u","password":"p","directory":"/sync/backup"}`, dav.URL+"/dav"))
	if rec.Code != http.StatusOK {
		t.Fatalf("test = %d %s", rec.Code, rec.Body.String())
	}
	rec = call("POST", "/api/backup/webdav/mkdir", fmt.Sprintf(`{"url":%q,"username":"u","password":"p","directory":"/sync/backup","name":"sub"}`, dav.URL+"/dav"))
	if rec.Code != http.StatusOK {
		t.Fatalf("mkdir api = %d %s", rec.Code, rec.Body.String())
	}
	rec = call("POST", "/api/backup/webdav/list", fmt.Sprintf(`{"url":%q,"username":"u","password":"p","directory":"/sync/backup"}`, dav.URL+"/dav"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sub"`) || !strings.Contains(rec.Body.String(), `"/sync"`) {
		t.Fatalf("list api = %d %s", rec.Code, rec.Body.String())
	}
	// Manual sync uploads a valid archive and records status.
	rec = call("POST", "/api/backup/webdav/sync", ``)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync = %d %s", rec.Code, rec.Body.String())
	}
	cfg := st.Config().BackupWebDAV
	if cfg.LastStatus != "success" || cfg.LastSyncAt == 0 || !strings.HasPrefix(cfg.LastFile, "189pic-bench-backup-v0.6.6-") {
		t.Fatalf("sync state = %+v", cfg)
	}
	var uploaded []string
	fake.mu.Lock()
	for p := range fake.files {
		if strings.HasPrefix(p, "sync/backup/189pic-bench-backup-") {
			uploaded = append(uploaded, p)
		}
	}
	fake.mu.Unlock()
	if len(uploaded) != 1 {
		t.Fatalf("uploaded = %v", uploaded)
	}
	// Uploaded archive validates as a bench backup with a temp extract.
	tmp := filepath.Join(t.TempDir(), "up.zip")
	raw := fake.files[uploaded[0]]
	_ = os.WriteFile(tmp, raw, 0o600)
	if m, err := ValidateArchive(tmp, ModuleBench, filepath.Join(t.TempDir(), "check.db")); err != nil || m.Module != ModuleBench {
		t.Fatalf("uploaded backup invalid: %+v err=%v", m, err)
	}
	// Clear password.
	bodyClear := fmt.Sprintf(`{"enabled":false,"url":%q,"username":"u","clearPassword":true,"directory":"/sync/backup","triggerMode":"interval","intervalMinutes":30,"retention":2}`, dav.URL+"/dav")
	if rec := call("PUT", "/api/backup/webdav", bodyClear); rec.Code != http.StatusOK {
		t.Fatalf("clear = %d %s", rec.Code, rec.Body.String())
	}
	if st.Config().BackupWebDAV.Password != "" {
		t.Fatal("clearPassword did not clear")
	}
	// Unreachable server records failure.
	bodyFail := fmt.Sprintf(`{"enabled":true,"url":%q,"username":"u","password":"p","directory":"/x","triggerMode":"interval","intervalMinutes":30}`, "http://127.0.0.1:1")
	_ = call("PUT", "/api/backup/webdav", bodyFail)
	if rec := call("POST", "/api/backup/webdav/sync", ``); rec.Code == http.StatusOK {
		t.Fatalf("sync should fail: %s", rec.Body.String())
	}
	if st.Config().BackupWebDAV.LastStatus != "failed" || st.Config().BackupWebDAV.LastError == "" {
		t.Fatalf("failure state = %+v", st.Config().BackupWebDAV)
	}
}

func TestNormalizeRemoteDirAndNextSync(t *testing.T) {
	cases := map[string]string{"": "/", " ": "/", "backups": "/backups", "/a/b/": "/a/b", `\a\b`: "/a/b", "/a/../b": "/b"}
	for in, want := range cases {
		if got := NormalizeRemoteDir(in); got != want {
			t.Errorf("NormalizeRemoteDir(%q) = %q want %q", in, got, want)
		}
	}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.Local)
	cfg := store.BackupWebDAVConfig{Enabled: true, URL: "https://dav.example.com", TriggerMode: "interval", IntervalMinutes: 30}
	if got, err := nextSyncTime(cfg, now); err != nil || !got.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("interval next = %v err=%v", got, err)
	}
	cfg.TriggerMode = "cron"
	cfg.Cron = "0 0 3 * * *"
	if got, err := nextSyncTime(cfg, now); err != nil || got.Hour() != 3 || got.Minute() != 0 {
		t.Fatalf("cron next = %v err=%v", got, err)
	}
	cfg.Enabled = false
	if got, _ := nextSyncTime(cfg, now); !got.IsZero() {
		t.Fatalf("disabled next = %v", got)
	}
	if _, err := NormalizeCron("61 * * * *"); err == nil {
		t.Fatal("invalid minute accepted")
	}
}

func TestWebDAVSchedulerTriggersSync(t *testing.T) {
	st, _ := openTestStore(t, ModuleTransfer)
	fake := newFakeWebDAV()
	dav := httptest.NewServer(fake)
	defer dav.Close()
	if err := st.UpdateConfig(func(c *store.Config) {
		c.BackupWebDAV = store.BackupWebDAVConfig{
			Enabled: true, URL: dav.URL + "/dav", Username: "u", Password: "p",
			Directory: "/scheduled", TriggerMode: "cron", Cron: "* * * * * *",
		}
	}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, nil, ModuleTransfer)
	svc.SetVersion("v-test")
	svc.StartScheduler()
	defer svc.StopScheduler()
	deadline := time.Now().Add(5 * time.Second)
	for {
		fake.mu.Lock()
		found := false
		for p := range fake.files {
			if strings.HasPrefix(p, "scheduled/189pic-transfer-backup-v-test-") {
				found = true
			}
		}
		fake.mu.Unlock()
		if found && st.Config().BackupWebDAV.LastStatus == "success" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduled sync did not run: status=%+v", st.Config().BackupWebDAV)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
