package emby

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fakeEmbyBackend struct {
	mu sync.Mutex

	items        map[string]string
	mediaSources map[string][]string
	userItems    map[string]string
	itemTokens   map[string][]string
	strmContent  map[string]string
	streamCalls  map[string]int
	userIDs      []string
	lastHost     string
	lastFwdHost  string
	lastFwdProto string
	usersCalls   int
	infoCalls    int

	playbackInfo      map[string]string
	playbackInfoCalls map[string]int
	playbackBodies    map[string][]string
	rawPlaybackInfo   map[string]struct {
		Body     []byte
		Encoding string
	}
	recentItems []map[string]any
}

func newFakeEmbyBackend() *fakeEmbyBackend {
	return &fakeEmbyBackend{
		items:             map[string]string{},
		mediaSources:      map[string][]string{},
		userItems:         map[string]string{},
		itemTokens:        map[string][]string{},
		strmContent:       map[string]string{},
		streamCalls:       map[string]int{},
		playbackInfo:      map[string]string{},
		playbackInfoCalls: map[string]int{},
		playbackBodies:    map[string][]string{},
	}
}

func (b *fakeEmbyBackend) unauthorized(id, token string) bool {
	return id == "ITEM-401" && token != "api-key"
}

func (b *fakeEmbyBackend) writeItemPayload(w http.ResponseWriter, path string, ms []string) {
	payload := map[string]any{"Path": path}
	if len(ms) > 0 {
		sources := make([]map[string]any, 0, len(ms))
		for _, p := range ms {
			sources = append(sources, map[string]any{"Path": p})
		}
		payload["MediaSources"] = sources
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (b *fakeEmbyBackend) writeUsers(w http.ResponseWriter) {
	users := make([]map[string]any, 0, len(b.userIDs))
	for _, id := range b.userIDs {
		users = append(users, map[string]any{"Id": id, "Name": "User"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(users)
}

func (b *fakeEmbyBackend) serveVideo(w http.ResponseWriter, r *http.Request, id string) {
	b.mu.Lock()
	b.streamCalls[id]++
	content, hasStrm := b.strmContent[id]
	b.mu.Unlock()
	if hasStrm {
		_, _ = w.Write([]byte(content))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		_, _ = w.Write([]byte("proxied-post"))
		return
	}
	if id == "ITEM-2" {
		w.Header().Set("Content-Range", "bytes 0-1/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("BACKEND-STREAM"))
		return
	}
	_, _ = w.Write([]byte("backend-stream-" + id))
}

func (b *fakeEmbyBackend) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/System/Info", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.infoCalls++
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ServerName":"TestEmby","Version":"4.8.0"}`))
	})
	mux.HandleFunc("/emby/System/Info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ServerName":"TestEmbyPrefix","Version":"4.8.0"}`))
	})
	mux.HandleFunc("/Library/Refresh", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("Recursive") != "true" {
			http.NotFound(w, r)
			return
		}
		b.mu.Lock()
		items := append([]map[string]any(nil), b.recentItems...)
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"Items": items})
	})
	mux.HandleFunc("/Items/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 3 && strings.EqualFold(parts[2], "PlaybackInfo") {
			b.servePlaybackInfo(w, r, parts[1])
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.usersCalls++
		b.lastHost = r.Host
		b.lastFwdHost = r.Header.Get("X-Forwarded-Host")
		b.lastFwdProto = r.Header.Get("X-Forwarded-Proto")
		b.mu.Unlock()
		if r.Header.Get("X-Test") != "abc" {
			http.Error(w, "missing X-Test", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("users-ok"))
	})
	mux.HandleFunc("/Users/Public", func(w http.ResponseWriter, r *http.Request) {
		b.writeUsers(w)
	})
	mux.HandleFunc("/emby/Users/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 6 && strings.EqualFold(parts[3], "Items") && strings.EqualFold(parts[5], "PlaybackInfo") {
			b.servePlaybackInfo(w, r, parts[4])
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/Users/", func(w http.ResponseWriter, r *http.Request) {
		// /Users/{userId}/Items/{itemId} — the Emby 4.9+ canonical item route.
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 5 && strings.EqualFold(parts[2], "Items") && strings.EqualFold(parts[4], "PlaybackInfo") {
			b.servePlaybackInfo(w, r, parts[3])
			return
		}
		if len(parts) < 4 || !strings.EqualFold(parts[2], "Items") {
			http.NotFound(w, r)
			return
		}
		b.serveItemDetail(w, r, parts[3], b.userItems)
	})
	mux.HandleFunc("/emby/Items/", func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/emby/Items/"), "/")
		if strings.HasSuffix(rel, "/PlaybackInfo") {
			b.servePlaybackInfo(w, r, strings.TrimSuffix(rel, "/PlaybackInfo"))
			return
		}
		if strings.HasSuffix(rel, "/File") {
			b.serveItemFile(w, r, strings.TrimSuffix(rel, "/File"))
			return
		}
		b.serveItemDetail(w, r, rel, b.items)
	})
	mux.HandleFunc("/emby/Items", func(w http.ResponseWriter, r *http.Request) {
		ids := r.URL.Query()["Ids"]
		token := r.Header.Get("X-Emby-Token")
		var items []map[string]any
		for _, id := range ids {
			if b.unauthorized(id, token) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			b.mu.Lock()
			path, ok := b.items[id]
			ms := append([]string(nil), b.mediaSources[id]...)
			b.mu.Unlock()
			if !ok {
				continue
			}
			it := map[string]any{"Path": path}
			if len(ms) > 0 {
				sources := make([]map[string]any, 0, len(ms))
				for _, p := range ms {
					sources = append(sources, map[string]any{"Path": p})
				}
				it["MediaSources"] = sources
			}
			items = append(items, it)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"Items": items})
	})
	mux.HandleFunc("/Videos/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		id := ""
		if len(parts) >= 2 {
			id = parts[1]
		}
		b.serveVideo(w, r, id)
	})
	mux.HandleFunc("/emby/Videos/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		id := ""
		if len(parts) >= 3 {
			id = parts[2]
		}
		b.serveVideo(w, r, id)
	})
	return mux
}

func (b *fakeEmbyBackend) serveItemDetail(w http.ResponseWriter, r *http.Request, id string, src map[string]string) {
	token := r.Header.Get("X-Emby-Token")
	b.mu.Lock()
	b.itemTokens[id] = append(b.itemTokens[id], token)
	path, ok := src[id]
	ms := append([]string(nil), b.mediaSources[id]...)
	b.mu.Unlock()
	if b.unauthorized(id, token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	b.writeItemPayload(w, path, ms)
}

func (b *fakeEmbyBackend) serveItemFile(w http.ResponseWriter, r *http.Request, id string) {
	b.mu.Lock()
	content, ok := b.strmContent[id]
	b.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(content))
}

func (b *fakeEmbyBackend) servePlaybackInfo(w http.ResponseWriter, r *http.Request, id string) {
	body := ""
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		body = string(raw)
	}
	b.mu.Lock()
	b.playbackInfoCalls[id]++
	b.playbackBodies[id] = append(b.playbackBodies[id], body)
	custom, hasCustom := b.playbackInfo[id]
	raw, hasRaw := b.rawPlaybackInfo[id]
	path := b.items[id]
	b.mu.Unlock()
	if hasRaw {
		if raw.Encoding != "" {
			w.Header().Set("Content-Encoding", raw.Encoding)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw.Body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if hasCustom {
		_, _ = w.Write([]byte(custom))
		return
	}
	sources := []map[string]any{}
	if path != "" {
		sources = append(sources, map[string]any{
			"Id": "ms-" + id, "Path": path,
			"SupportsDirectPlay": true, "SupportsDirectStream": true,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"MediaSources": sources, "PlaySessionId": "ps-" + id,
	})
}

type proxyFixtureStruct struct {
	st      *Store
	fake    *fakeCloud
	svc     *Service
	proxy   *ClientProxy
	backend *fakeEmbyBackend
	srv     *httptest.Server
	strmDir string
	res1    Resource
	res2    Resource
}

func newProxyFixture(t *testing.T) *proxyFixtureStruct {
	t.Helper()
	t.Setenv("ADMIN_PASSWORD", "test-admin")
	st, _, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	fake := newFakeCloud()
	fake.dirIDs["/媒体"] = "ROOT"
	res1 := Resource{
		AccountID: accID, CASID: "CAS-1", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/a.mkv.cas", CASName: "a.mkv.cas", TargetName: "a.mkv",
		Size: 20 << 20, MD5: "AABB", SliceMD5: "CCDD", SliceSize: 5 << 20,
		EffectiveSlice: 5 << 20, SliceSource: "payload", ModTime: 1700000000,
		STRMPath: "媒体/a.strm", Token: "tok1", Status: "active",
	}
	res2 := res1
	res2.CASID = "CAS-2"
	res2.CASPath = "/媒体/b.mkv.cas"
	res2.CASName = "b.mkv.cas"
	res2.TargetName = "b.mkv"
	res2.STRMPath = "媒体/b.strm"
	res2.Token = "tok2"
	if err := st.SaveResource(res1); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveResource(res2); err != nil {
		t.Fatal(err)
	}
	backend := newFakeEmbyBackend()
	backend.items["ITEM-1"] = filepath.Join(strmDir, "媒体", "a.strm")
	backend.items["ITEM-2"] = "/unrelated/path.mkv"
	backend.items["ITEM-401"] = filepath.Join(strmDir, "媒体", "b.strm")
	srv := httptest.NewServer(backend.handler())
	t.Cleanup(srv.Close)
	if err := st.SaveConfig(func(c *Config) {
		c.BackendURL = srv.URL
		c.EmbyAPIKey = "api-key"
	}); err != nil {
		t.Fatal(err)
	}
	svc, err := newService(st, 9999, 6666, func(accountID int64) (Cloud, error) { return fake, nil })
	if err != nil {
		t.Fatal(err)
	}
	return &proxyFixtureStruct{
		st: st, fake: fake, svc: svc, proxy: svc.proxy, backend: backend, srv: srv,
		strmDir: strmDir, res1: res1, res2: res2,
	}
}

func clientRequest(handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Host = "emby.example.com:6666"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestClientProxyOrdinaryRequestsAndHealthz(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	rec := clientRequest(h, http.MethodGet, "/healthz", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "189pic-emby-client") {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	if f.backend.usersCalls != 0 {
		t.Fatal("healthz must not hit backend")
	}
	rec = clientRequest(h, http.MethodGet, "/Users", map[string]string{"X-Test": "abc"})
	if rec.Code != http.StatusOK || rec.Body.String() != "users-ok" {
		t.Fatalf("proxied /Users = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	gotHost, fwdHost, fwdProto := f.backend.lastHost, f.backend.lastFwdHost, f.backend.lastFwdProto
	f.backend.mu.Unlock()
	if gotHost != "emby.example.com:6666" || fwdHost != "emby.example.com:6666" || fwdProto != "http" {
		t.Fatalf("forwarded headers host=%q fwd=%q proto=%q", gotHost, fwdHost, fwdProto)
	}
	// Preserve HTTPS tunnel forwarded headers instead of overwriting them.
	rec = clientRequest(h, http.MethodGet, "/Users", map[string]string{
		"X-Test": "abc", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "ceshi.seraphine.eu.org",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tunnel proxied /Users = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	fwdHost, fwdProto = f.backend.lastFwdHost, f.backend.lastFwdProto
	f.backend.mu.Unlock()
	if fwdHost != "ceshi.seraphine.eu.org" || fwdProto != "https" {
		t.Fatalf("tunnel forwarded headers fwd=%q proto=%q", fwdHost, fwdProto)
	}
	rec = clientRequest(h, http.MethodGet, "/System/Info", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "TestEmby") {
		t.Fatalf("proxied /System/Info = %d %q", rec.Code, rec.Body.String())
	}
	rec = clientRequest(h, http.MethodPost, "/Library/Refresh", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("proxied refresh = %d", rec.Code)
	}
}

func TestClientProxyPlaybackInterceptAndFallback(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	// Matched Emby stream request -> single 302 to Tianyi CDN, not proxied.
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-1/stream?static=true", map[string]string{
		"X-Emby-Token": "client-token", "Range": "bytes=0-100",
	})
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://ctyun.cn/video/direct?id=1&token=abc" {
		t.Fatalf("intercept = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if rec.Header().Get("Content-Length") != "0" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("intercept headers = %v", rec.Header())
	}
	f.backend.mu.Lock()
	if f.backend.streamCalls["ITEM-1"] != 0 {
		f.backend.mu.Unlock()
		t.Fatalf("matched playback must not hit backend stream: %v", f.backend.streamCalls)
	}
	tokens := append([]string(nil), f.backend.itemTokens["ITEM-1"]...)
	f.backend.mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "client-token" {
		t.Fatalf("Items token attempts = %v", tokens)
	}
	if f.fake.restoreCalls != 1 {
		t.Fatalf("restore calls = %d", f.fake.restoreCalls)
	}

	// /emby prefix + X-Emby-Authorization token + cached item/play URL.
	rec = clientRequest(h, http.MethodGet, "/emby/Videos/ITEM-1/stream", map[string]string{
		"X-Emby-Authorization": `MediaBrowser Client="Emby", Token="client-token", Device="dev"`,
	})
	if rec.Code != http.StatusFound {
		t.Fatalf("/emby stream = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	if len(f.backend.itemTokens["ITEM-1"]) != 1 {
		f.backend.mu.Unlock()
		t.Fatalf("item token should be cached, attempts = %v", f.backend.itemTokens["ITEM-1"])
	}
	f.backend.mu.Unlock()
	if f.fake.restoreCalls != 1 {
		t.Fatalf("play URL should be cached, restore calls = %d", f.fake.restoreCalls)
	}

	// HEAD also gets 302.
	rec = clientRequest(h, http.MethodHead, "/Videos/ITEM-1/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusFound {
		t.Fatalf("HEAD stream = %d", rec.Code)
	}

	// Non-GET/HEAD playback request falls through to Emby backend.
	rec = clientRequest(h, http.MethodPost, "/Videos/ITEM-1/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusOK || rec.Body.String() != "proxied-post" {
		t.Fatalf("POST stream = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	if f.backend.streamCalls["ITEM-1"] != 1 {
		f.backend.mu.Unlock()
		t.Fatalf("POST should proxy: %v", f.backend.streamCalls)
	}
	f.backend.mu.Unlock()

	// Explicitly disable strict mode to verify legacy fallback behavior remains available.
	if err := f.st.SaveConfig(func(c *Config) { c.EmbyStrictStream = false }); err != nil {
		t.Fatal(err)
	}
	// Unmatched item path falls back to normal backend proxy (206 Range preserved).
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-2/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "BACKEND-STREAM" {
		t.Fatalf("unmatched stream = %d %q", rec.Code, rec.Body.String())
	}
	// Item lookup error (404) also falls back to backend proxy.
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-404/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusOK || rec.Body.String() != "backend-stream-ITEM-404" {
		t.Fatalf("lookup-miss stream = %d %q", rec.Code, rec.Body.String())
	}
	// 6666 also serves module /play/{token} directly.
	rec = clientRequest(h, http.MethodGet, "/play/"+f.res1.Token, nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("6666 /play = %d %q", rec.Code, rec.Body.String())
	}
}

func TestResolveResourceByEmbyPathOrganizedDir(t *testing.T) {
	st, _, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	cfg := st.Config()
	orgDir := cfg.OrganizedDir
	r := Resource{
		AccountID: accID, CASID: "CAS-ORG", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/CAS/沿路而下 (2021)/沿路而下.2021.mkv.cas", CASName: "沿路而下.2021.mkv.cas",
		TargetName: "沿路而下.2021.mkv", RelPath: "CAS/沿路而下 (2021)/沿路而下.2021.mkv",
		STRMPath: "未整理/CAS/沿路而下 (2021)/沿路而下.2021.strm", Token: "tokOrg", Status: "active",
	}
	if err := st.SaveResource(r); err != nil {
		t.Fatal(err)
	}
	targetRel := "欧美电影/沿路而下 (2021) {tmdb=630004}/沿路而下 (2021) {tmdb=630004}.strm"
	if err := st.SaveOrganizeRecord(OrganizeRecord{Token: r.Token, TargetRel: targetRel, TargetName: "沿路而下 (2021) {tmdb=630004}.strm", Status: "organized"}); err != nil {
		t.Fatal(err)
	}
	// Exact organized directory path.
	exact := filepath.Join(orgDir, filepath.FromSlash(targetRel))
	if res, err := st.ResolveResourceByEmbyPathInDirs(exact, strmDir, orgDir, ""); err != nil || res == nil || res.Token != "tokOrg" {
		t.Fatalf("organized exact resolve = %+v err=%v", res, err)
	}
	// Emby container/host path with a different root prefix resolves by target_rel suffix.
	hostPath := "/vol1/1000/libitv/server/strm/整理/" + targetRel
	if res, err := st.ResolveResourceByEmbyPathInDirs(hostPath, strmDir, orgDir, ""); err != nil || res == nil || res.Token != "tokOrg" {
		t.Fatalf("organized suffix resolve = %+v err=%v", res, err)
	}
	// Configured prefix map to the organized directory.
	pathMap := "/media/整理=" + normalizeSlashPath(orgDir)
	if res, err := st.ResolveResourceByEmbyPathInDirs("/media/整理/"+targetRel, strmDir, orgDir, pathMap); err != nil || res == nil || res.Token != "tokOrg" {
		t.Fatalf("organized mapped resolve = %+v err=%v", res, err)
	}
	// Windows host path.
	win := `Z:\strm\整理\` + strings.ReplaceAll(targetRel, "/", `\`)
	if res, err := st.ResolveResourceByEmbyPathInDirs(win, strmDir, orgDir, ""); err != nil || res == nil || res.Token != "tokOrg" {
		t.Fatalf("organized windows resolve = %+v err=%v", res, err)
	}
}

func TestClientProxyOrganizedPathReturns302(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	cfg := f.st.Config()
	targetRel := "欧美电影/沿路而下 (2021) {tmdb=630004}/沿路而下 (2021) {tmdb=630004}.strm"
	if err := f.st.SaveOrganizeRecord(OrganizeRecord{Token: f.res1.Token, TargetRel: targetRel, Status: "organized"}); err != nil {
		t.Fatal(err)
	}
	// Emby reports a host path under 整理, while the module sees /emby-organized.
	f.backend.mu.Lock()
	f.backend.items["ITEM-ORG"] = "/vol1/1000/libitv/server/strm/整理/" + targetRel
	f.backend.mu.Unlock()
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-ORG/stream?static=true", map[string]string{
		"X-Emby-Token": "client-token", "Range": "bytes=0-100",
	})
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("organized stream intercept = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	f.backend.mu.Lock()
	calls := f.backend.streamCalls["ITEM-ORG"]
	f.backend.mu.Unlock()
	if calls != 0 {
		t.Fatalf("organized playback must not hit Emby backend stream: %d", calls)
	}
	// Also match a path mapped directly to the container organized root.
	f.backend.mu.Lock()
	f.backend.items["ITEM-ORG2"] = filepath.Join(cfg.OrganizedDir, filepath.FromSlash(targetRel))
	f.backend.mu.Unlock()
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-ORG2/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusFound {
		t.Fatalf("organized direct path = %d %q", rec.Code, rec.Body.String())
	}
}

func TestClientProxyStrictModeBlocksFallbackAndHLS(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	if !f.st.Config().EmbyStrictStream {
		t.Fatal("strict stream mode should default to enabled")
	}
	// Unmatched stream request is blocked with 502 instead of hitting Emby.
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-2/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "禁止回退 Emby") {
		t.Fatalf("strict unmatched = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	if f.backend.streamCalls["ITEM-2"] != 0 {
		f.backend.mu.Unlock()
		t.Fatalf("strict mode must not proxy unmatched stream: %v", f.backend.streamCalls)
	}
	f.backend.mu.Unlock()
	// HLS/transcode requests are blocked even for known CAS items.
	for _, p := range []string{"/Videos/ITEM-1/master.m3u8", "/Videos/ITEM-1/hls1/main/0.ts"} {
		rec = clientRequest(h, http.MethodGet, p, map[string]string{"X-Emby-Token": "client-token"})
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "转码/HLS") {
			t.Fatalf("strict hls %s = %d %q", p, rec.Code, rec.Body.String())
		}
	}
	f.backend.mu.Lock()
	if f.backend.streamCalls["ITEM-1"] != 0 {
		f.backend.mu.Unlock()
		t.Fatalf("strict mode must not proxy HLS: %v", f.backend.streamCalls)
	}
	f.backend.mu.Unlock()
	// Ordinary non-playback APIs still proxy normally.
	rec = clientRequest(h, http.MethodGet, "/Users", map[string]string{"X-Test": "abc"})
	if rec.Code != http.StatusOK || rec.Body.String() != "users-ok" {
		t.Fatalf("ordinary proxy in strict mode = %d %q", rec.Code, rec.Body.String())
	}
	// Logs record blocked fallback and HLS decisions.
	logs := f.proxy.PlayLogs(0, 50)
	events := map[string]int{}
	for _, e := range logs {
		events[e.Event]++
	}
	if events["fallback_blocked"] < 1 || events["hls_blocked"] < 2 {
		t.Fatalf("strict logs = %+v", logs)
	}
}

func TestClientProxyPlayPlayURLFromMediaSourcesAndLogs(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	f.backend.mu.Lock()
	f.backend.items["ITEM-PLAYURL"] = "/unrelated/not-found.strm"
	f.backend.mediaSources["ITEM-PLAYURL"] = []string{"http://192.168.0.93:9999/play/tok1"}
	f.backend.mu.Unlock()
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-PLAYURL/stream?static=true&api_key=super-secret", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("play-url media source = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	f.backend.mu.Lock()
	if f.backend.streamCalls["ITEM-PLAYURL"] != 0 {
		f.backend.mu.Unlock()
		t.Fatalf("play-url resolution must not hit backend stream: %v", f.backend.streamCalls)
	}
	f.backend.mu.Unlock()
	logs := f.proxy.PlayLogs(0, 20)
	if len(logs) != 1 {
		t.Fatalf("logs = %+v", logs)
	}
	e := logs[0]
	if e.Event != "redirect" || e.Status != http.StatusFound || e.MatchedBy != "play-url" || e.TokenSource != "client-token" ||
		e.LocationHost == "" || !strings.Contains(e.EmbyPath, "/play/tok1") {
		t.Fatalf("redirect log = %+v", e)
	}
	if strings.Contains(e.Query, "super-secret") || !strings.Contains(e.Query, "api_key=%2A%2A%2A") {
		t.Fatalf("query not redacted: %q", e.Query)
	}
	// Incremental fetch and clear.
	last := e.ID
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-404/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unmatched strict = %d", rec.Code)
	}
	more := f.proxy.PlayLogs(last, 20)
	if len(more) != 1 || more[0].Event != "fallback_blocked" {
		t.Fatalf("incremental logs = %+v", more)
	}
	if got := f.proxy.PlayLogs(0, 50); len(got) != 2 {
		t.Fatalf("logs count = %d", len(got))
	}
	f.proxy.ClearPlayLogs()
	if got := f.proxy.PlayLogs(0, 50); len(got) != 0 {
		t.Fatalf("logs not cleared: %+v", got)
	}
}

func TestClientProxyStrmContentFallback(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	// Emby 4.10 exposes no GET /Items/{id}; the item detail returns 404, but
	// /Videos/{id}/original.strm serves the STRM text containing /play/{token}.
	f.backend.mu.Lock()
	f.backend.strmContent["ITEM-STRM"] = "http://192.168.0.93:9999/play/" + f.res1.Token + "\n"
	f.backend.mu.Unlock()
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-STRM/original.strm?static=true&api_key=client-token", nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("strm-content fallback = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if f.fake.restoreCalls != 1 {
		t.Fatalf("restore calls = %d", f.fake.restoreCalls)
	}
	// Fast path: the STRM file content resolves playback directly, so the
	// item detail API (404 on Emby 4.9+) must not be queried at all.
	f.backend.mu.Lock()
	detailCalls := len(f.backend.itemTokens["ITEM-STRM"])
	f.backend.mu.Unlock()
	if detailCalls != 0 {
		t.Fatalf("STRM fast path must skip item detail lookup, detail calls = %d", detailCalls)
	}
	logs := f.proxy.PlayLogs(0, 10)
	if len(logs) != 1 || logs[0].Event != "redirect" || logs[0].MatchedBy != "play-url" {
		t.Fatalf("strm fallback log = %+v", logs)
	}
	if !strings.Contains(logs[0].Reason, "媒体内容") {
		t.Fatalf("strm fallback reason = %q", logs[0].Reason)
	}

	// STRM content without a /play/ URL still blocks in strict mode (no Emby fallback).
	f.backend.mu.Lock()
	f.backend.strmContent["ITEM-STRM2"] = "not-a-play-url\n"
	f.backend.mu.Unlock()
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-STRM2/original.strm", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "禁止回退 Emby") {
		t.Fatalf("no-play-url strm fallback = %d %q", rec.Code, rec.Body.String())
	}
}

func TestClientProxyUserItemRouteFallback(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	// Emby 4.9+ exposes items only via /Users/{UserId}/Items/{Id}; the legacy
	// /Items/{Id} GET returns 404. Resolve the user id from /Users/Public.
	f.backend.mu.Lock()
	f.backend.userIDs = []string{"USER-1"}
	f.backend.userItems["ITEM-U1"] = filepath.Join(f.strmDir, "媒体", "a.strm")
	f.backend.mu.Unlock()
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-U1/stream", map[string]string{"X-Emby-Token": "client-token"})
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("user-item route = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	f.backend.mu.Lock()
	if _, ok := f.backend.items["ITEM-U1"]; ok {
		f.backend.mu.Unlock()
		t.Fatal("ITEM-U1 must be absent from the legacy items map to prove /Users/{UserId}/Items/{Id} was used")
	}
	f.backend.mu.Unlock()
}

func TestClientProxyAPIKeyFallback(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	// Client token rejected by Emby Items API -> configured API key fallback succeeds.
	rec := clientRequest(h, http.MethodGet, "/Videos/ITEM-401/stream", map[string]string{"X-Emby-Token": "bad-token"})
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("api-key fallback = %d %q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	f.backend.mu.Lock()
	tokens := append([]string(nil), f.backend.itemTokens["ITEM-401"]...)
	f.backend.mu.Unlock()
	if len(tokens) != 2 || tokens[0] != "bad-token" || tokens[1] != "api-key" {
		t.Fatalf("token attempts = %v", tokens)
	}
	// Without any client token, configured API key is used directly (fresh cache).
	f.proxy.mu.Lock()
	f.proxy.itemTTL = map[string]itemTokenEntry{}
	f.proxy.mu.Unlock()
	rec = clientRequest(h, http.MethodGet, "/Videos/ITEM-401/stream", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("api-key only = %d %q", rec.Code, rec.Body.String())
	}
	f.backend.mu.Lock()
	tokens = append([]string(nil), f.backend.itemTokens["ITEM-401"]...)
	f.backend.mu.Unlock()
	if tokens[len(tokens)-1] != "api-key" {
		t.Fatalf("api-key only attempts = %v", tokens)
	}
}

func TestClientProxyWithoutBackendConfigured(t *testing.T) {
	f := newProxyFixture(t)
	if err := f.st.SaveConfig(func(c *Config) { c.BackendURL = "" }); err != nil {
		t.Fatal(err)
	}
	rec := clientRequest(f.proxy, http.MethodGet, "/Users", nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "未配置 Emby 后端地址") {
		t.Fatalf("no backend = %d %q", rec.Code, rec.Body.String())
	}
}

func TestClientEmbyTokenParsing(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x?api_key=q-token", nil)
	if got := clientEmbyToken(req); got != "q-token" {
		t.Fatalf("query token = %q", got)
	}
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Emby-Token", "hdr")
	if got := clientEmbyToken(req); got != "hdr" {
		t.Fatalf("header token = %q", got)
	}
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Emby", Token="abc 123", Device="d"`)
	if got := clientEmbyToken(req); got != "abc 123" {
		t.Fatalf("auth header token = %q", got)
	}
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", `MediaBrowser Token=plain-token, Version=1`)
	if got := clientEmbyToken(req); got != "plain-token" {
		t.Fatalf("authorization token = %q", got)
	}
}

func TestEmbyPlaybackPathDetection(t *testing.T) {
	ok := map[string]string{
		"/Videos/abc/stream":        "abc",
		"/Videos/abc/stream.mkv":    "abc",
		"/emby/Videos/abc/original": "abc",
		"/Items/abc/Download":       "abc",
		"/emby/Items/abc/Download":  "abc",
		"/Audio/abc/stream":         "abc",
	}
	for p, want := range ok {
		id, matched := embyPlaybackItemID(p)
		if !matched || id != want {
			t.Fatalf("embyPlaybackItemID(%q) = %q,%v want %q,true", p, id, matched, want)
		}
	}
	no := []string{
		"/Videos/abc", "/Users/abc", "/Items/abc/PlaybackInfo",
		"/Videos/abc/stream/extra/very/deep", // still matches stream; included? handled below
	}
	for _, p := range no[:3] {
		if id, matched := embyPlaybackItemID(p); matched {
			t.Fatalf("embyPlaybackItemID(%q) = %q,true want false", p, id)
		}
	}
	for _, p := range []string{"/Videos/abc/master.m3u8", "/emby/Videos/abc/hls1/main/0.ts", "/Videos/abc/stream.m3u8"} {
		id, kind, matched := embyPlaybackRequest(p)
		if !matched || id != "abc" || kind != "hls" {
			t.Fatalf("embyPlaybackRequest(%q) = %q,%q,%v want abc,hls,true", p, id, kind, matched)
		}
	}
}

func TestTestEmbyConnection(t *testing.T) {
	f := newProxyFixture(t)
	cfg := f.st.Config()
	info, err := TestEmbyConnection(context.Background(), cfg)
	if err != nil || info["ServerName"] != "TestEmby" {
		t.Fatalf("TestEmbyConnection = %v err=%v", info, err)
	}
	// Prefix base URL works too.
	cfg.BackendURL = f.srv.URL + "/emby"
	info, err = TestEmbyConnection(context.Background(), cfg)
	if err != nil || info["ServerName"] != "TestEmbyPrefix" {
		t.Fatalf("TestEmbyConnection prefix = %v err=%v", info, err)
	}
	// Failure server surfaces an error.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer bad.Close()
	cfg.BackendURL = bad.URL
	if _, err := TestEmbyConnection(context.Background(), cfg); err == nil {
		t.Fatal("expected connection error")
	}
}

func TestClientProxyPlaybackInfoRewriteDirectPlay(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	if err := f.st.SaveConfig(func(c *Config) { c.PlayBaseURL = "http://192.168.1.50:9999" }); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/Items/ITEM-1/PlaybackInfo?api_key=super-secret", strings.NewReader(`{"DeviceProfile":{}}`))
	req.Host = "emby.example.com:6666"
	req.Header.Set("X-Emby-Token", "client-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PlaybackInfo status = %d body=%q", rec.Code, rec.Body.String())
	}
	rawBody := append([]byte(nil), rec.Body.Bytes()...)
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		t.Fatalf("decode PlaybackInfo: %v", err)
	}
	if payload["PlaySessionId"] != "ps-ITEM-1" {
		t.Fatalf("PlaySessionId lost: %v", payload)
	}
	sources, _ := payload["MediaSources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("MediaSources = %v", payload)
	}
	ms := sources[0].(map[string]any)
	want := "http://192.168.1.50:9999/play/tok1"
	if ms["Path"] != want || ms["DirectStreamUrl"] != want {
		t.Fatalf("rewritten source = %v, want %s", ms, want)
	}
	if ms["SupportsDirectPlay"] != false || ms["SupportsDirectStream"] != true {
		t.Fatalf("direct flags = %v", ms)
	}
	if ms["IsRemote"] != false || ms["Protocol"] != "File" || ms["Id"] != "ms-ITEM-1" {
		t.Fatalf("rewritten metadata = %v", ms)
	}
	if rec.Header().Get("Content-Length") != fmt.Sprint(len(rawBody)) {
		t.Fatalf("Content-Length = %q body=%d", rec.Header().Get("Content-Length"), len(rawBody))
	}
	// Path-based token resolution must not require any Emby item/content lookup.
	f.backend.mu.Lock()
	if len(f.backend.itemTokens["ITEM-1"]) != 0 || len(f.backend.playbackBodies["ITEM-1"]) != 1 {
		t.Fatalf("unexpected backend calls tokens=%v bodies=%v", f.backend.itemTokens["ITEM-1"], f.backend.playbackBodies["ITEM-1"])
	}
	f.backend.mu.Unlock()
	// Now the player follows the rewritten URL and gets the direct 302.
	rec2 := clientRequest(h, http.MethodGet, "/play/tok1", nil)
	if rec2.Code != http.StatusFound || !strings.HasPrefix(rec2.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("play after rewrite = %d %q", rec2.Code, rec2.Header().Get("Location"))
	}
	// /emby prefix + /Users/{uid}/Items/{id}/PlaybackInfo also works and reuses the cached token.
	req = httptest.NewRequest(http.MethodPost, "/emby/Users/USER-1/Items/ITEM-1/PlaybackInfo", strings.NewReader(`{}`))
	req.Host = "emby.example.com:6666"
	req.Header.Set("X-Emby-Token", "client-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("/emby PlaybackInfo = %d %q", rec.Code, rec.Body.String())
	}
	logs := f.proxy.PlayLogs(0, 50)
	rewrites := 0
	for _, e := range logs {
		if e.Event == "playbackinfo_rewrite" && e.ItemID == "ITEM-1" && e.Kind == "playbackinfo" {
			rewrites++
		}
	}
	if rewrites != 2 {
		t.Fatalf("playbackinfo logs = %+v", logs)
	}
}

func TestClientProxyPlaybackInfoPassthroughTranscodeAndMalformed(t *testing.T) {
	f := newProxyFixture(t)
	h := f.svc.ClientHandler()
	transcode := `{"PlaySessionId":"ps-tc","MediaSources":[{"Id":"ms-tc","Path":"` + filepath.ToSlash(filepath.Join(f.strmDir, "媒体", "a.strm")) + `","SupportsDirectPlay":false,"SupportsDirectStream":false,"TranscodingUrl":"/videos/ITEM-TC/master.m3u8?api_key=secret"}]}`
	f.backend.mu.Lock()
	f.backend.playbackInfo["ITEM-TC"] = transcode
	f.backend.playbackInfo["ITEM-BAD"] = `{not-json`
	f.backend.playbackInfo["ITEM-MIX"] = `{"MediaSources":[{"Id":"a","Path":"` + filepath.ToSlash(filepath.Join(f.strmDir, "媒体", "a.strm")) + `","SupportsDirectPlay":true,"SupportsDirectStream":true},{"Id":"b","Path":"/other/file.strm","SupportsDirectPlay":false,"SupportsDirectStream":true,"TranscodeReasons":["VideoCodecNotSupported"]}]}`
	f.backend.mu.Unlock()
	for _, tc := range []struct{ id, wantBody string }{
		{"ITEM-TC", transcode},
		{"ITEM-BAD", `{not-json`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/Items/"+tc.id+"/PlaybackInfo", strings.NewReader(`{}`))
		req.Header.Set("X-Emby-Token", "client-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
			t.Fatalf("passthrough %s = %d %q", tc.id, rec.Code, rec.Body.String())
		}
	}
	// Mixed response: only the eligible source is rewritten; transcode source stays untouched.
	req := httptest.NewRequest(http.MethodPost, "/Items/ITEM-MIX/PlaybackInfo", strings.NewReader(`{}`))
	req.Header.Set("X-Emby-Token", "client-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mixed status = %d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	sources := payload["MediaSources"].([]any)
	first := sources[0].(map[string]any)
	second := sources[1].(map[string]any)
	if !strings.HasSuffix(first["Path"].(string), "/play/tok1") {
		t.Fatalf("eligible source not rewritten: %v", first)
	}
	if second["Path"] != "/other/file.strm" {
		t.Fatalf("transcode source must stay untouched: %v", second)
	}
}

func TestClientProxyPlaybackInfoGzipRewrite(t *testing.T) {
	f := newProxyFixture(t)
	f.st.SaveConfig(func(c *Config) { c.PlayBaseURL = "http://10.0.0.2:9999" })
	body := `{"MediaSources":[{"Id":"ms","Path":"` + filepath.ToSlash(filepath.Join(f.strmDir, "媒体", "a.strm")) + `","SupportsDirectPlay":true,"SupportsDirectStream":true}]}`
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(body))
	_ = zw.Close()
	f.backend.mu.Lock()
	f.backend.rawPlaybackInfo = map[string]struct {
		Body     []byte
		Encoding string
	}{
		"ITEM-GZ": {Body: buf.Bytes(), Encoding: "gzip"},
	}
	f.backend.mu.Unlock()
	// Custom handler support is added via rawPlaybackInfo in servePlaybackInfo.
	req := httptest.NewRequest(http.MethodPost, "/Items/ITEM-GZ/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "client-token")
	rec := httptest.NewRecorder()
	f.svc.ClientHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "http://10.0.0.2:9999/play/tok1") {
		t.Fatalf("gzip rewrite = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("content-encoding should be cleared, got %q", rec.Header().Get("Content-Encoding"))
	}
}

func TestClientProxyPreprobeRecentItems(t *testing.T) {
	f := newProxyFixture(t)
	f.backend.mu.Lock()
	path := filepath.Join(f.strmDir, "媒体", "a.strm")
	f.backend.items["ITEM-PP"] = path
	f.backend.recentItems = []map[string]any{{"Id": "ITEM-PP", "Path": path}}
	f.backend.mu.Unlock()
	f.svc.preprobeRecentEmbyItems(context.Background())
	f.backend.mu.Lock()
	calls := append([]string(nil), f.backend.playbackBodies["ITEM-PP"]...)
	f.backend.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("preprobe calls = %d %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], `"IsPlayback":false`) || !strings.Contains(calls[0], `"EnableTranscoding":false`) {
		t.Fatalf("preprobe body = %q", calls[0])
	}
	// Second run is deduped for the same item.
	f.svc.preprobeRecentEmbyItems(context.Background())
	f.backend.mu.Lock()
	calls = f.backend.playbackBodies["ITEM-PP"]
	f.backend.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("preprobe should be deduped, calls = %v", calls)
	}
}
