package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
)

func adminJSON(t *testing.T, h http.Handler, method, path string, cookie *http.Cookie, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode json %q: %v", rec.Body.String(), err)
	}
	return out
}

type adminFixture struct {
	st      *Store
	fake    *fakeCloud
	svc     *Service
	handler http.Handler
	cookie  *http.Cookie
	strmDir string
	accID   int64
	rootID  int64
}

func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()
	t.Setenv("ADMIN_PASSWORD", "test-pass")
	st, _, strmDir := newTestStore(t)
	fake := newFakeCloud()
	fake.dirIDs["/媒体"] = "ROOT"
	accID, rootID := addScanRoot(t, st)
	svc, err := newService(st, 9999, 6666, func(accountID int64) (Cloud, error) { return fake, nil })
	if err != nil {
		t.Fatal(err)
	}
	h := svc.AdminHandler()
	rec := adminJSON(t, h, http.MethodPost, "/api/login", nil, map[string]string{"password": "test-pass"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatalf("session cookie missing or not HttpOnly: %+v", rec.Result().Cookies())
	}
	return &adminFixture{st: st, fake: fake, svc: svc, handler: h, cookie: cookie, strmDir: strmDir, accID: accID, rootID: rootID}
}

func saveActiveResource(t *testing.T, st *Store, accID, rootID int64, token, casName, target, strmPath string) Resource {
	t.Helper()
	r := Resource{
		AccountID: accID, CASID: "CAS-" + token, RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/" + casName, CASName: casName, TargetName: target,
		Size: 20 << 20, MD5: "AABB", SliceMD5: "CCDD", SliceSize: 5 << 20,
		EffectiveSlice: 5 << 20, SliceSource: "payload", ModTime: 1700000000,
		STRMPath: strmPath, Token: token, Status: "active",
	}
	if err := st.SaveResource(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAdminAuthAndStaticUI(t *testing.T) {
	f := newAdminFixture(t)
	rec := adminJSON(t, f.handler, http.MethodGet, "/healthz", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "189pic-emby") {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/status", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/login", nil, map[string]string{"password": "wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d", rec.Code)
	}
	// Tampered cookie must be rejected.
	bad := &http.Cookie{Name: sessionCookie, Value: f.cookie.Value + "x"}
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/me", bad, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered cookie = %d", rec.Code)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/me", f.cookie, nil)
	me := decodeJSON(t, rec)
	if rec.Code != http.StatusOK || me["adminPort"].(float64) != 9999 || me["clientPort"].(float64) != 6666 {
		t.Fatalf("/api/me = %d %v", rec.Code, me)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/status", f.cookie, nil)
	st := decodeJSON(t, rec)
	if rec.Code != http.StatusOK || st["scan"] == nil || st["counts"] == nil || st["settings"] == nil {
		t.Fatalf("/api/status = %d %v", rec.Code, st)
	}
	// Static UI assets are embedded and publicly served (login page).
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rw := httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	indexHTML := rw.Body.String()
	if rw.Code != http.StatusOK || !strings.Contains(rw.Header().Get("Content-Type"), "text/html") || !strings.Contains(indexHTML, "189pic emby 模块") {
		t.Fatalf("index = %d %q", rw.Code, rw.Header().Get("Content-Type"))
	}
	for _, want := range []string{"运行诊断", "当前配置摘要", "statusDiagnosticsGrid", "statusConfigGrid", "dirPickerModal", "rootRemotePickBtn", "tempDirPickBtn", "高级选项，一般留空", "tab-resources", "resourcesTable", "resSearch", "resPath", "resStatus", "resCategory", "resSort", "resPager", "tab-organize", "organizeTable", "organizeModal", "tmSearch", "setTmdbKey", "setOrganizedDir", "setEmbyStrictStream", "tab-playlogs", "playLogsTable", "playLogAuto"} {
		if !strings.Contains(indexHTML, want) {
			t.Fatalf("index missing %q", want)
		}
	}
	if strings.Contains(indexHTML, "statusJson") {
		t.Fatal("index still contains debug statusJson block")
	}
	for path, ctype := range map[string]string{"/app.js": "javascript", "/style.css": "text/css"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rw := httptest.NewRecorder()
		f.handler.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK || !strings.Contains(rw.Header().Get("Content-Type"), ctype) || rw.Body.Len() == 0 {
			t.Fatalf("%s = %d %q", path, rw.Code, rw.Header().Get("Content-Type"))
		}
		if path == "/app.js" {
			body := rw.Body.String()
			if strings.Contains(body, "statusJson") || strings.Contains(body, "JSON.stringify({ scan") {
				t.Fatal("app.js still renders raw status JSON")
			}
			for _, want := range []string{"/api/tianyi/browse", "/api/tianyi/mkdir", "dirPickerModal", "statusDiagnosticsGrid", "statusConfigGrid", "/api/resources", "data-res-del-strm", "resPager", "resSearch", "/api/organize/records", "/api/tmdb/search", "manual-match", "selectAll", "data-org-reorganize", "/api/blocked/", "data-block-del", "删除 CAS", "loadPlayLogs", "/api/playback/logs", "playLogsTable", "setEmbyStrictStream"} {
				if !strings.Contains(body, want) {
					t.Fatalf("app.js missing %q", want)
				}
			}
			for _, forbidden := range []string{"data-res-del-cas", "/delete-cas", "data-org-del-strm", "/organize/records/token/delete-strm"} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("app.js still exposes forbidden delete action %q", forbidden)
				}
			}
		}
	}
	req = httptest.NewRequest(http.MethodGet, "/missing-file", nil)
	rw = httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusNotFound {
		t.Fatalf("missing static = %d", rw.Code)
	}
	// Logout clears the cookie.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/logout", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
}

func TestAdminAccountsRootsCRUD(t *testing.T) {
	f := newAdminFixture(t)
	// Account create + list; token must never be serialized.
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/accounts", f.cookie, map[string]string{"name": "主号", "remark": "演示"})
	if rec.Code != http.StatusOK {
		t.Fatalf("create account = %d %q", rec.Code, rec.Body.String())
	}
	created := decodeJSON(t, rec)
	acc1 := int64(created["id"].(float64))
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/accounts", f.cookie, map[string]string{"name": "副号"})
	acc2 := int64(decodeJSON(t, rec)["id"].(float64))
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/accounts", f.cookie, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "sessionKey") || strings.Contains(rec.Body.String(), "token_json") {
		t.Fatalf("list accounts leaked token? = %d %q", rec.Code, rec.Body.String())
	}
	var accounts []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &accounts); err != nil || len(accounts) != 3 {
		t.Fatalf("accounts = %v err=%v", accounts, err)
	}
	if accounts[0]["id"].(float64) != float64(f.accID) || accounts[0]["loggedIn"].(bool) != true {
		t.Fatalf("default account view = %v", accounts[0])
	}
	// Set default, update, poll expired QR (no session).
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/accounts/"+itoa64(acc2)+"/default", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("default = %d", rec.Code)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/accounts", f.cookie, nil)
	accounts = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &accounts); err != nil || len(accounts) != 3 || accounts[0]["id"].(float64) != float64(acc2) {
		t.Fatalf("default reorder = %v err=%v", accounts, err)
	}
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/accounts/"+itoa64(acc1), f.cookie, map[string]string{"name": "主号改名", "remark": "r2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update account = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/accounts/"+itoa64(acc1)+"/qr/poll", f.cookie, nil)
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["status"] != "expired" {
		t.Fatalf("qr poll = %d %q", rec.Code, rec.Body.String())
	}
	// Roots validation and CRUD.
	badRoots := []map[string]any{
		{"accountId": 0, "remotePath": "/a", "enabled": true},
		{"accountId": acc1, "remotePath": "/", "enabled": true},
		{"accountId": 999999, "remotePath": "/a", "enabled": true},
	}
	for _, in := range badRoots {
		if rec := adminJSON(t, f.handler, http.MethodPost, "/api/roots", f.cookie, in); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad root %v -> %d %q", in, rec.Code, rec.Body.String())
		}
	}
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/roots", f.cookie, map[string]any{
		"accountId": f.accID, "remotePath": "/媒体/新剧", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create root = %d %q", rec.Code, rec.Body.String())
	}
	rootID := int64(decodeJSON(t, rec)["id"].(float64))
	// Account referenced by root cannot be deleted.
	if rec := adminJSON(t, f.handler, http.MethodDelete, "/api/accounts/"+itoa64(f.accID), f.cookie, nil); rec.Code == http.StatusOK {
		t.Fatalf("referenced account delete should fail: %d", rec.Code)
	}
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/roots/"+itoa64(rootID), f.cookie, map[string]any{
		"accountId": f.accID, "name": "改名", "remotePath": "/媒体/新剧", "localSubdir": "新剧", "exclude": "剧集/临时", "enabled": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update root = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/roots", f.cookie, nil)
	var roots []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &roots); err != nil || len(roots) != 2 {
		t.Fatalf("roots = %v err=%v", roots, err)
	}
	found := false
	for _, r := range roots {
		if int64(r["id"].(float64)) == rootID && r["enabled"].(bool) == false && r["localSubdir"] == "新剧" {
			found = true
		}
	}
	if !found {
		t.Fatalf("updated root not found: %v", roots)
	}
	if rec := adminJSON(t, f.handler, http.MethodDelete, "/api/roots/"+itoa64(rootID), f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete root = %d %q", rec.Code, rec.Body.String())
	}
	// Account 2 has no roots now; deleting it succeeds.
	if rec := adminJSON(t, f.handler, http.MethodDelete, "/api/accounts/"+itoa64(acc2), f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete account = %d %q", rec.Code, rec.Body.String())
	}
}

func itoa64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestAdminTianyiDirectoryPicker(t *testing.T) {
	f := newAdminFixture(t)
	f.fake.setEntries(cloud189.RootID,
		dirEntry("D1", "媒体"),
		cloud189.Entry{ID: "F1", Name: "a.mkv", IsDir: false, Size: 10},
	)
	f.fake.setEntries("D1", dirEntry("D2", "剧集"))
	f.fake.setEntries("D2")
	f.fake.dirIDs["/媒体"] = "D1"
	f.fake.dirIDs["/媒体/剧集"] = "D2"

	// Unauthenticated browse is rejected.
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID), nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("browse without login = %d", rec.Code)
	}
	// Root listing returns directories only (files are filtered).
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID), f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("browse root = %d %q", rec.Code, rec.Body.String())
	}
	var dirs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &dirs); err != nil || len(dirs) != 1 || dirs[0]["name"] != "媒体" || dirs[0]["id"] != "D1" || dirs[0]["isDir"] != true {
		t.Fatalf("root dirs = %v err=%v", dirs, err)
	}
	// Default account applies when accountId is omitted.
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("browse default account = %d %q", rec.Code, rec.Body.String())
	}
	// Browse child by fid.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID)+"&fid=D1", f.cookie, nil)
	dirs = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &dirs); err != nil || len(dirs) != 1 || dirs[0]["name"] != "剧集" {
		t.Fatalf("child dirs = %v err=%v", dirs, err)
	}
	// Open by path and list empty directory.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID)+"&path="+url.QueryEscape("/媒体/剧集"), f.cookie, nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("browse by path = %d %q", rec.Code, rec.Body.String())
	}
	// Missing path and invalid account ids are rejected.
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID)+"&path="+url.QueryEscape("/不存在"), f.cookie, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "目录不存在") {
		t.Fatalf("missing path = %d %q", rec.Code, rec.Body.String())
	}
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId=abc", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid accountId = %d", rec.Code)
	}
	unlogged, err := f.st.SaveAccount(&Account{Name: "未登录账号"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(unlogged), f.cookie, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "尚未扫码登录") {
		t.Fatalf("unlogged browse = %d %q", rec.Code, rec.Body.String())
	}

	// Create directory for temp restore path and immediately browse it.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/tianyi/mkdir", f.cookie, map[string]any{
		"accountId": f.accID, "path": "/媒体", "name": "新目录",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("mkdir = %d %q", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["path"] != "/媒体/新目录" || out["id"] == "" {
		t.Fatalf("mkdir result = %v", out)
	}
	if len(f.fake.ensureCalls) == 0 || f.fake.ensureCalls[len(f.fake.ensureCalls)-1] != "/媒体/新目录" {
		t.Fatalf("ensure dir calls = %v", f.fake.ensureCalls)
	}
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tianyi/browse?accountId="+itoa64(f.accID)+"&path="+url.QueryEscape("/媒体/新目录"), f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("browse created dir = %d %q", rec.Code, rec.Body.String())
	}
	// Create at root and validate names.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/tianyi/mkdir", f.cookie, map[string]any{
		"accountId": f.accID, "path": "/", "name": "189pic_emby_temp",
	})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["path"] != "/189pic_emby_temp" {
		t.Fatalf("mkdir at root = %d %q", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"", " ", ".", "..", "a/b", `a\b`} {
		rec := adminJSON(t, f.handler, http.MethodPost, "/api/tianyi/mkdir", f.cookie, map[string]any{
			"accountId": f.accID, "path": "/媒体", "name": bad,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad mkdir name %q = %d %q", bad, rec.Code, rec.Body.String())
		}
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/tianyi/mkdir", nil, map[string]any{"accountId": f.accID, "name": "x"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("mkdir without login = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/tianyi/mkdir", f.cookie, map[string]any{"accountId": unlogged, "name": "x"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("mkdir unlogged = %d", rec.Code)
	}
}

func TestAdminSettingsValidationAndRebuild(t *testing.T) {
	f := newAdminFixture(t)
	res := saveActiveResource(t, f.st, f.accID, f.rootID, "tok1", "a.mkv.cas", "a.mkv", "媒体/a.strm")
	if err := writeSTRM(f.strmDir, res.STRMPath, "http://old.example:9999", res.Token); err != nil {
		t.Fatal(err)
	}
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/settings", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get settings = %d", rec.Code)
	}
	settings := decodeJSON(t, rec)
	if settings["playBaseUrl"] != "http://192.168.1.10:9999" || settings["adminPort"].(float64) != 9999 || settings["clientPort"].(float64) != 6666 || settings["embyStrictStream"] != true {
		t.Fatalf("settings = %v", settings)
	}
	// Invalid base URL must be rejected without changing config.
	for _, bad := range []string{"192.168.1.10:9999", "ftp://x", "http://"} {
		rec = adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{"playBaseUrl": bad})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad base %q -> %d %q", bad, rec.Code, rec.Body.String())
		}
	}
	if got := f.st.Config().PlayBaseURL; got != "http://192.168.1.10:9999" {
		t.Fatalf("config changed after invalid save: %q", got)
	}
	// Valid settings update rebuilds existing STRM automatically and stores API key.
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{
		"playBaseUrl": "https://emby.example.com/prefix/", "backendUrl": "http://127.0.0.1:8096",
		"embyApiKey": "secret-key", "tempDir": "/custom_temp", "scanIntervalMinutes": 30,
		"requestIntervalMs": 100, "maxDirsPerScan": 100, "maxRequestsPerScan": 200, "maxScanSeconds": 120,
		"tianyiExtraHosts": "extra.example.com", "strictDirectHost": true,
		"embyPathMap": "/emby=媒体", "embyAutoRefresh": true, "embyStrictStream": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings = %d %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-key") {
		t.Fatalf("settings response leaked API key: %q", rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["rewritten"].(float64) < 1 {
		t.Fatalf("rewritten = %v", out["rewritten"])
	}
	data, err := os.ReadFile(filepath.Join(f.strmDir, filepath.FromSlash(res.STRMPath)))
	if err != nil || string(data) != "https://emby.example.com/prefix/play/tok1\n" {
		t.Fatalf("rebuilt STRM = %q err=%v", data, err)
	}
	cfg := f.st.Config()
	if cfg.PlayBaseURL != "https://emby.example.com/prefix" || cfg.EmbyAPIKey != "secret-key" || cfg.TempDir != "/custom_temp" ||
		cfg.ScanIntervalMin != 30 || cfg.RequestIntervalMS != 100 || cfg.MaxDirsPerScan != 100 || cfg.MaxRequestsScan != 200 ||
		cfg.MaxScanSeconds != 120 || !cfg.StrictDirectHost || cfg.EmbyPathMap != "/emby=媒体" || !cfg.EmbyAutoRefresh || cfg.EmbyStrictStream {
		t.Fatalf("saved config = %+v", cfg)
	}
	// Clear API key.
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{"clearEmbyApiKey": true})
	if rec.Code != http.StatusOK || f.st.Config().EmbyAPIKey != "" {
		t.Fatalf("clear key = %d cfg=%+v", rec.Code, f.st.Config().EmbyAPIKey)
	}
	// Invalid numeric values and self-loop backend are rejected.
	badSettings := []map[string]any{
		{"scanIntervalMinutes": 0}, {"requestIntervalMs": -1}, {"maxDirsPerScan": 0},
		{"maxRequestsPerScan": 0}, {"maxScanSeconds": 5}, {"tempDir": "/"},
		{"backendUrl": "http://127.0.0.1:6666"}, {"backendUrl": "127.0.0.1:8096"},
	}
	for _, in := range badSettings {
		if rec := adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, in); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad settings %v -> %d %q", in, rec.Code, rec.Body.String())
		}
	}
	// Saving same base URL reports 0 rewrites (no unnecessary rebuild).
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{"playBaseUrl": cfg.PlayBaseURL})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["rewritten"].(float64) != 0 {
		t.Fatalf("same base rewrite = %d %q", rec.Code, rec.Body.String())
	}
	// Removed generic redirect feature must no longer be exposed.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/settings", f.cookie, nil)
	if strings.Contains(rec.Body.String(), "redirectAllowAny") || strings.Contains(rec.Body.String(), "redirectHosts") {
		t.Fatalf("settings still expose redirect config: %q", rec.Body.String())
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/redirect/encode", f.cookie, map[string]string{"url": "https://allowed.example.com/v.mkv"}); rec.Code != http.StatusNotFound {
		t.Fatalf("redirect encode endpoint should be removed, got %d %q", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/redirect/aHR0cHM6Ly9leGFtcGxlLmNvbS9h", nil)
	rw := httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusNotFound {
		t.Fatalf("redirect endpoint should be removed, got %d %q", rw.Code, rw.Body.String())
	}
	// /play/{token} works on 9999 without admin login.
	req = httptest.NewRequest(http.MethodGet, "/play/"+res.Token, nil)
	rw = httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusFound || !strings.HasPrefix(rw.Header().Get("Location"), "https://ctyun.cn/") {
		t.Fatalf("9999 play = %d %q %q", rw.Code, rw.Header().Get("Location"), rw.Body.String())
	}
}

func TestAdminOrganizerSettingsValidation(t *testing.T) {
	f := newAdminFixture(t)
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/settings", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get settings = %d", rec.Code)
	}
	settings := decodeJSON(t, rec)
	if settings["directUrlCacheSeconds"] == nil || settings["organizedDir"] == nil || settings["organizeMovieTemplate"] == nil || settings["tmdbLanguage"] != "zh-CN" {
		t.Fatalf("settings missing organizer/tmdb fields: %v", settings)
	}
	bad := []map[string]any{
		{"directUrlCacheSeconds": -1},
		{"directUrlCacheSeconds": 43201},
		{"organizedDir": " "},
		{"organizeMovieTemplate": "{tmdb_category}/{badvar}.strm"},
		{"organizeTvTemplate": "{tmdb_category}/{title}/{title}.strm"}, // missing Season/SxxEyy
		{"organizeRulesJson": "not json"},
		{"tmdbProxy": "://bad"},
		{"tmdbApiBase": "not-a-url"},
		{"tmdbImageBase": "://bad"},
		{"proxy": map[string]any{"url": "ftp://127.0.0.1:21"}},
	}
	for _, body := range bad {
		if rec := adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad organizer settings %v -> %d %q", body, rec.Code, rec.Body.String())
		}
	}
	oldVersion := f.st.Config().OrganizeRulesVersion
	newOrgDir := filepath.Join(t.TempDir(), "new-organized")
	rec = adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{
		"directUrlCacheSeconds": 30, "tmdbApiKey": "secret-tmdb", "tmdbProxy": "http://127.0.0.1:7890", "tmdbLanguage": "en-US",
		"organizedDir": newOrgDir, "organizeEnabled": true,
		"organizeMovieTemplate": `{tmdb_category}/{title} ({year}) - tmdb-{tmdbid}.strm`,
		"organizeTvTemplate":    `{tmdb_category}/{title}/Season {season:02}/{title} - {season_episode}.strm`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save organizer settings = %d %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-tmdb") {
		t.Fatalf("settings leaked TMDB key: %q", rec.Body.String())
	}
	cfg := f.st.Config()
	if cfg.DirectURLCacheSec != 30 || cfg.TMDBAPIKey != "secret-tmdb" || cfg.TMDBLanguage != "en-US" || cfg.OrganizedDir != newOrgDir || cfg.OrganizeRulesVersion <= oldVersion {
		t.Fatalf("saved organizer config = %+v", cfg)
	}
	// Legacy tmdbProxy input maps onto the structured proxy config.
	if cfg.Proxy.URL != "http://127.0.0.1:7890" || !cfg.Proxy.UseForTMDB || cfg.TMDBProxy != "" {
		t.Fatalf("legacy tmdbProxy migration = %+v", cfg.Proxy)
	}
	// Clearing TMDB key.
	if rec := adminJSON(t, f.handler, http.MethodPut, "/api/settings", f.cookie, map[string]any{"clearTmdbApiKey": true}); rec.Code != http.StatusOK || f.st.Config().TMDBAPIKey != "" {
		t.Fatalf("clear tmdb key = %d", rec.Code)
	}
}

func TestAdminResourcesBlockedAndEmbyTestEndpoints(t *testing.T) {
	f := newAdminFixture(t)
	// Emby connectivity test against a fake backend.
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info" {
			_, _ = w.Write([]byte(`{"ServerName":"FakeEmby"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()
	if err := f.st.SaveConfig(func(c *Config) { c.BackendURL = embySrv.URL }); err != nil {
		t.Fatal(err)
	}
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/emby/test", f.cookie, nil)
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["ok"] != true {
		t.Fatalf("emby test = %d %q", rec.Code, rec.Body.String())
	}

	r1 := saveActiveResource(t, f.st, f.accID, f.rootID, "tokA", "a.mkv.cas", "a.mkv", "媒体/a.strm")
	if err := writeSTRM(f.strmDir, r1.STRMPath, "http://192.168.1.10:9999", r1.Token); err != nil {
		t.Fatal(err)
	}
	strm1 := filepath.Join(f.strmDir, filepath.FromSlash(r1.STRMPath))

	// Delete STRM removes the generated file, its folder and resource row.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/"+r1.Token+"/delete-strm", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete strm = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strm1); !os.IsNotExist(err) {
		t.Fatalf("strm still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(strm1)); !os.IsNotExist(err) {
		t.Fatalf("empty strm folder still exists: %v", err)
	}
	gotR1, _ := f.st.ResourceByToken(r1.Token)
	if gotR1 != nil {
		t.Fatalf("resource row still exists after delete strm = %+v", gotR1)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/resources", f.cookie, nil)
	pageOut := decodeJSON(t, rec)
	if rec.Code != http.StatusOK || pageOut["total"].(float64) != 0 || len(pageOut["items"].([]any)) != 0 || strings.Contains(rec.Body.String(), r1.Token) {
		t.Fatalf("resources list = %d %q", rec.Code, rec.Body.String())
	}

	// Deterministic playback failure archives a resource; recheck succeeds once fixed.
	rB := saveActiveResource(t, f.st, f.accID, f.rootID, "tokB", "b.mkv.cas", "b.mkv", "媒体/b.strm")
	f.fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, &cloud189.CASDataMissingError{Detail: "fileDataExists=0"}
	}
	req := httptest.NewRequest(http.MethodGet, "/play/"+rB.Token, nil)
	rw := httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusGone {
		t.Fatalf("archived play = %d %q", rw.Code, rw.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/blocked", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), rB.Token) {
		t.Fatalf("blocked list = %d %q", rec.Code, rec.Body.String())
	}
	f.fake.restoreFn = nil
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/blocked/"+rB.Token+"/recheck", f.cookie, nil)
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["ok"] != true {
		t.Fatalf("blocked recheck = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/blocked", f.cookie, nil)
	if strings.Contains(rec.Body.String(), rB.Token) {
		t.Fatalf("blocked token still listed after recheck: %q", rec.Body.String())
	}

	// Harmony page delete removes cloud CAS, original STRM, organized hardlink and DB rows.
	rC := saveActiveResource(t, f.st, f.accID, f.rootID, "tokC", "c.mkv.cas", "c.mkv", "媒体/c.strm")
	if err := writeSTRM(f.strmDir, rC.STRMPath, "http://192.168.1.10:9999", rC.Token); err != nil {
		t.Fatal(err)
	}
	strmC := filepath.Join(f.strmDir, filepath.FromSlash(rC.STRMPath))
	cfgC := f.st.Config()
	orgC := filepath.Join(cfgC.OrganizedDir, "整理测试", "c.mkv.strm")
	if err := os.MkdirAll(filepath.Dir(orgC), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(strmC, orgC); err != nil {
		t.Fatal(err)
	}
	orgFi, err := os.Stat(orgC)
	if err != nil {
		t.Fatal(err)
	}
	orgDev, orgIno := fileIdentity(orgFi)
	orgRec := OrganizeRecord{
		Token: rC.Token, AccountID: f.accID, RootID: f.rootID, CASID: rC.CASID, CASPath: rC.CASPath,
		SourceRel: "c.mkv", SourceName: "c.mkv.cas", MediaType: "movie", Title: "c", Year: 2020,
		Status: "organized", TargetRel: "整理测试/c.mkv.strm", TargetDir: "整理测试", TargetName: "c.mkv.strm",
		TargetDev: orgDev, TargetIno: orgIno, ManualOverride: true, MatchSource: "manual",
	}
	if err := f.st.SaveOrganizeRecord(orgRec); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SaveResourceOverride(orgRec); err != nil {
		t.Fatal(err)
	}
	f.fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, &cloud189.CASDataMissingError{Detail: "fileDataExists=0"}
	}
	req = httptest.NewRequest(http.MethodGet, "/play/"+rC.Token, nil)
	rw = httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusGone {
		t.Fatalf("rC archive = %d", rw.Code)
	}
	f.svc.playback.mu.Lock()
	f.svc.playback.cache[rC.Token] = urlCacheEntry{url: "cached-c", expires: time.Now().Add(time.Minute)}
	f.svc.playback.mu.Unlock()
	beforeDelete := len(f.fake.deleteCalls)
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/"+rC.Token+"/delete", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("blocked full delete = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strmC); !os.IsNotExist(err) {
		t.Fatalf("original STRM not deleted: %v", err)
	}
	if _, err := os.Stat(orgC); !os.IsNotExist(err) {
		t.Fatalf("organized hardlink not deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(orgC)); !os.IsNotExist(err) {
		t.Fatalf("empty organize directory not deleted: %v", err)
	}
	if gotC, _ := f.st.ResourceByToken(rC.Token); gotC != nil {
		t.Fatalf("resource row still exists: %+v", gotC)
	}
	if blockedC, _ := f.st.BlockedByToken(rC.Token); blockedC != nil {
		t.Fatalf("blocked row still exists: %+v", blockedC)
	}
	if orgRecAfter, _ := f.st.OrganizeRecordByToken(rC.Token); orgRecAfter != nil {
		t.Fatalf("organize record still exists: %+v", orgRecAfter)
	}
	if ov, _ := f.st.ResourceOverride(rC.Token); ov != nil {
		t.Fatalf("resource override still exists: %+v", ov)
	}
	if ov, _ := f.st.ResourceIdentityOverride(rC.AccountID, rC.CASID); ov != nil {
		t.Fatalf("resource CAS identity override still exists: %+v", ov)
	}
	var queuedC int
	_ = f.st.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token=?`, rC.Token).Scan(&queuedC)
	if queuedC != 0 {
		t.Fatalf("organize queue still has %d rows for deleted resource", queuedC)
	}
	f.svc.playback.mu.Lock()
	_, cachedC := f.svc.playback.cache[rC.Token]
	f.svc.playback.mu.Unlock()
	if cachedC {
		t.Fatal("direct URL cache still has deleted resource")
	}
	foundC := false
	for _, dc := range f.fake.deleteCalls[beforeDelete:] {
		if dc.ID == rC.CASID && dc.Name == "c.mkv.cas" {
			foundC = true
		}
	}
	if !foundC {
		t.Fatalf("full delete did not delete cloud CAS: %+v", f.fake.deleteCalls[beforeDelete:])
	}
	// Deleted token no longer plays.
	req = httptest.NewRequest(http.MethodGet, "/play/"+rC.Token, nil)
	rw = httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusNotFound {
		t.Fatalf("deleted token play = %d %q", rw.Code, rw.Body.String())
	}
	// Resource page exposes only delete STRM; delete CAS route must not exist.
	f.fake.restoreFn = nil
	if err := writeSTRM(f.strmDir, rB.STRMPath, "http://192.168.1.10:9999", rB.Token); err != nil {
		t.Fatal(err)
	}
	strmB := filepath.Join(f.strmDir, filepath.FromSlash(rB.STRMPath))
	beforeRoute := len(f.fake.deleteCalls)
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/"+rB.Token+"/delete-cas", f.cookie, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("resource delete cas route should be removed = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strmB); err != nil {
		t.Fatalf("STRM should remain when delete CAS route is rejected: %v", err)
	}
	for _, dc := range f.fake.deleteCalls[beforeRoute:] {
		if dc.ID == "CAS-tokB" {
			t.Fatalf("removed route must not delete cloud CAS: %+v", f.fake.deleteCalls[beforeRoute:])
		}
	}
	// Unknown token endpoints report errors.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/nope/delete-strm", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown delete strm = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/nope/recheck", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown recheck = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/nope/delete", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown blocked delete = %d", rec.Code)
	}
}

func TestAdminResourcesPaginationSearchFilterSort(t *testing.T) {
	f := newAdminFixture(t)
	now := time.Now().Unix()
	rA := saveActiveResource(t, f.st, f.accID, f.rootID, "alpha", "Alpha.2024.mkv.cas", "Alpha.2024.mkv", "媒体/Alpha.2024.strm")
	rB := Resource{
		AccountID: f.accID, CASID: "CAS-beta", RootID: f.rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/Beta.S01E01.mkv.cas", CASName: "Beta.S01E01.mkv.cas",
		TargetName: "Beta.S01E01.mkv", RelPath: "Beta.S01E01.mkv", SliceSource: "pending",
		ModTime: 1700000000, STRMPath: "媒体/Beta.S01E01.strm", Token: "beta", Status: "active",
	}
	rC := saveActiveResource(t, f.st, f.accID, f.rootID, "gamma", "Gamma.mkv.cas", "Gamma.mkv", "媒体/Gamma.strm")
	if err := f.st.UpdateResourceStatus(rC.AccountID, rC.CASID, "cas_missing"); err != nil {
		t.Fatal(err)
	}
	rD := saveActiveResource(t, f.st, f.accID, f.rootID, "delta", "Delta.mkv.cas", "Delta.mkv", "媒体/Delta.strm")
	if err := f.st.UpdateResourceStatus(rD.AccountID, rD.CASID, "strm_missing"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SaveResource(rB); err != nil {
		t.Fatal(err)
	}
	_ = rA
	records := []OrganizeRecord{
		{Token: "alpha", AccountID: f.accID, RootID: f.rootID, CASID: "CAS-alpha", CASPath: rA.CASPath,
			SourceRel: "Alpha.2024.mkv", SourceName: "Alpha.2024.mkv.cas", MediaType: "movie", Title: "Dune",
			TMDBTitle: "Dune", TMDBID: 10, Year: 2021, Category: "欧美电影", MatchSource: "auto", Status: "organized",
			TargetRel: "欧美电影/Dune (2021) {tmdb=10}/Dune (2021) {tmdb=10}.strm", OrganizedAt: now - 30, UpdatedAt: now - 30},
		{Token: "beta", AccountID: f.accID, RootID: f.rootID, CASID: "CAS-beta", CASPath: rB.CASPath,
			SourceRel: "Beta.S01E01.mkv", SourceName: "Beta.S01E01.mkv.cas", MediaType: "tv", Title: "某剧",
			TMDBTitle: "某剧", TMDBID: 20, Year: 2024, Season: 1, Episode: 1, Category: "国产剧", MatchSource: "auto", Status: "needs_confirm",
			TargetRel: "国产剧/某剧 (2024) {tmdb=20}/Season 01/某剧 (2024) - S01E01 {tmdb=20}.strm", UpdatedAt: now - 20},
		{Token: "delta", AccountID: f.accID, RootID: f.rootID, CASID: "CAS-delta", CASPath: rD.CASPath,
			SourceRel: "Delta.mkv", SourceName: "Delta.mkv.cas", MediaType: "tv", Title: "另一部",
			TMDBTitle: "另一部", TMDBID: 30, Year: 2023, Season: 1, Episode: 1, Category: "动漫", MatchSource: "auto", Status: "unavailable",
			TargetRel: "动漫/另一部 (2023) {tmdb=30}/Season 01/另一部 (2023) - S01E01 {tmdb=30}.strm", UpdatedAt: now - 10},
	}
	for _, rec := range records {
		if err := f.st.SaveOrganizeRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	tokensOf := func(out map[string]any) []string {
		arr, _ := out["items"].([]any)
		res := make([]string, 0, len(arr))
		for _, it := range arr {
			res = append(res, it.(map[string]any)["token"].(string))
		}
		return res
	}
	get := func(q string) map[string]any {
		rec := adminJSON(t, f.handler, http.MethodGet, "/api/resources?"+q, f.cookie, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("resources?%s = %d %q", q, rec.Code, rec.Body.String())
		}
		return decodeJSON(t, rec)
	}

	page1 := get("page=1&pageSize=2&sort=source_path&order=asc")
	if page1["total"].(float64) != 4 || page1["page"].(float64) != 1 || page1["pageSize"].(float64) != 2 {
		t.Fatalf("page1 meta = %v", page1)
	}
	if got := tokensOf(page1); len(got) != 2 || got[0] != "alpha" || got[1] != "beta" {
		t.Fatalf("page1 tokens = %v", got)
	}
	page2 := get("page=2&pageSize=2&sort=source_path&order=asc")
	if got := tokensOf(page2); len(got) != 2 || got[0] != "delta" || got[1] != "gamma" {
		t.Fatalf("page2 tokens = %v", got)
	}
	desc := get("sort=source_path&order=desc")
	if got := tokensOf(desc); len(got) != 4 || got[0] != "gamma" {
		t.Fatalf("desc tokens = %v", got)
	}
	// Keyword fuzzy search across source/title/category/target fields, with multi-term AND.
	qDune := get("q=Dune")
	if qDune["total"].(float64) != 1 || !strings.Contains(fmtJSON(qDune), `"category":"欧美电影"`) || !strings.Contains(fmtJSON(qDune), `"year":2021`) || !strings.Contains(fmtJSON(qDune), "tmdb=10}.strm") {
		t.Fatalf("q Dune = %v", qDune)
	}
	qMulti := get("q=" + url.QueryEscape("Season 01 某剧"))
	if qMulti["total"].(float64) != 1 || tokensOf(qMulti)[0] != "beta" {
		t.Fatalf("multi keyword = %v", qMulti)
	}
	// Path search supports backslashes and scoped source/target paths.
	pathSrc := get("path=" + url.QueryEscape(`媒体\Alpha`) + "&scope=source")
	if pathSrc["total"].(float64) != 1 || tokensOf(pathSrc)[0] != "alpha" {
		t.Fatalf("source path search = %v", pathSrc)
	}
	pathTarget := get("path=" + url.QueryEscape("国产剧/某剧") + "&scope=target")
	if pathTarget["total"].(float64) != 1 || tokensOf(pathTarget)[0] != "beta" {
		t.Fatalf("target path search = %v", pathTarget)
	}
	// Status, metadata-pending and category filters.
	if st := get("status=strm_missing"); st["total"].(float64) != 1 || tokensOf(st)[0] != "delta" {
		t.Fatalf("status filter = %v", st)
	}
	if pm := get("status=pending_meta"); pm["total"].(float64) != 1 || tokensOf(pm)[0] != "beta" {
		t.Fatalf("pending_meta filter = %v", pm)
	}
	if cat := get("category=" + url.QueryEscape("动漫")); cat["total"].(float64) != 1 || tokensOf(cat)[0] != "delta" {
		t.Fatalf("category filter = %v", cat)
	}
	if esc := get("q=%25"); esc["total"].(float64) != 0 {
		t.Fatalf("wildcard should be escaped: %v", esc)
	}
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAdminPlaybackLogsAPI(t *testing.T) {
	f := newAdminFixture(t)
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/playback/logs", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logs without login = %d", rec.Code)
	}
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/playback/logs", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty logs = %d %q", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["strict"] != true || len(out["items"].([]any)) != 0 {
		t.Fatalf("initial logs payload = %v", out)
	}
	f.svc.proxy.addPlayLog(PlayLogEntry{Method: "GET", Host: "emby.test", Path: "/Videos/1/stream", ItemID: "1", Event: "fallback_blocked", Status: 502, Reason: "未匹配到 CAS 资源"})
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/playback/logs?after=0", f.cookie, nil)
	out = decodeJSON(t, rec)
	items := out["items"].([]any)
	if len(items) != 1 || out["last"].(float64) <= 0 {
		t.Fatalf("logs after add = %v", out)
	}
	entry := items[0].(map[string]any)
	if entry["event"] != "fallback_blocked" || entry["reason"] != "未匹配到 CAS 资源" {
		t.Fatalf("log entry = %v", entry)
	}
	last := int64(out["last"].(float64))
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/playback/logs?after="+itoa64(last), f.cookie, nil)
	if out = decodeJSON(t, rec); len(out["items"].([]any)) != 0 {
		t.Fatalf("incremental logs should be empty: %v", out)
	}
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/playback/logs/clear", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear logs = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/playback/logs", f.cookie, nil)
	if out = decodeJSON(t, rec); len(out["items"].([]any)) != 0 {
		t.Fatalf("logs after clear = %v", out)
	}
}

func TestAdminOrganizerTMDBManualMatchAndRecords(t *testing.T) {
	f := newAdminFixture(t)
	ft := newFakeTMDB()
	srv := httptest.NewServer(ft.handler())
	defer srv.Close()
	f.svc.SetTMDBBases(srv.URL, srv.URL)
	if err := f.st.SaveConfig(func(c *Config) { c.TMDBAPIKey = "k"; c.OrganizeEnabled = true }); err != nil {
		t.Fatal(err)
	}
	ft.addMovieResult("Dune", 10, "Dune", "2021-10-22", 20)
	ft.addMovie(10, "Dune", "2021-10-22", "en", []string{"US"}, []int{878})
	ft.addTVResult("同名剧", 100, "同名剧", "2020-01-01", 10)
	ft.addTVResult("同名剧", 101, "同名剧", "2021-01-01", 9)
	ft.addTV(100, "同名剧", "2020-01-01", "zh", []string{"CN"}, []int{18})
	ft.addTV(101, "同名剧", "2021-01-01", "zh", []string{"CN"}, []int{18})

	rMovie := addOrganizeResource(t, f.st, f.accID, f.rootID, "tokM", "Dune.2021.mkv.cas", "Dune.2021.mkv", "媒体/Dune.2021.strm")
	rTV := addOrganizeResource(t, f.st, f.accID, f.rootID, "tokT", "01.mkv.cas", "同名剧/Season 01/01.mkv", "媒体/同名剧/Season 01/01.strm")

	// Records list supports pagination.
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/organize/records?page=1&pageSize=1", f.cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("records = %d %q", rec.Code, rec.Body.String())
	}
	listOut := decodeJSON(t, rec)
	if listOut["total"].(float64) < 2 || len(listOut["items"].([]any)) != 1 {
		t.Fatalf("paginated list = %v", listOut)
	}
	if listOut["organize"] == nil || listOut["tmdb"] == nil {
		t.Fatalf("records response missing status: %v", listOut)
	}
	// Single reorganize + process links movie.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/"+rMovie.Token+"/reorganize", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("single reorganize = %d %q", rec.Code, rec.Body.String())
	}
	f.svc.Organizer().ProcessOnce(context.Background())
	recMovie, _ := f.st.OrganizeRecordByToken(rMovie.Token)
	if recMovie == nil || recMovie.Status != "organized" || recMovie.MatchSource != "local" {
		t.Fatalf("movie local organize record = %+v", recMovie)
	}
	forceAllTMDBEnrich(t, f.st, f.svc)
	recMovie, _ = f.st.OrganizeRecordByToken(rMovie.Token)
	if recMovie == nil || recMovie.Status != "organized" || recMovie.TargetRel != "欧美电影/Dune (2021) {tmdb=10}/Dune (2021) {tmdb=10}.strm" {
		t.Fatalf("movie organize record = %+v", recMovie)
	}
	// Search, path search and sorting on records endpoint.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/organize/records?q=Dune&path="+url.QueryEscape("欧美电影/Dune")+"&scope=all&sort=target_path&order=asc", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), rMovie.Token) || !strings.Contains(rec.Body.String(), `"category":"欧美电影"`) {
		t.Fatalf("search records = %d %q", rec.Code, rec.Body.String())
	}
	// Wildcard characters are escaped, not treated as broad matches.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/organize/records?q=%25", f.cookie, nil)
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["total"].(float64) != 0 {
		t.Fatalf("escaped wildcard search = %d %q", rec.Code, rec.Body.String())
	}
	// Same-name no year is organized locally first; TMDB ambiguity stays background-only.
	f.svc.Organizer().ProcessOnce(context.Background())
	forceAllTMDBEnrich(t, f.st, f.svc)
	recTV, _ := f.st.OrganizeRecordByToken(rTV.Token)
	if recTV == nil || recTV.Status != "organized" || recTV.MatchSource != "local" || recTV.TMDBID != 0 {
		t.Fatalf("tv ambiguous local record = %+v", recTV)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/organize/records?status=organized&q="+url.QueryEscape("同名剧"), f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), rTV.Token) || decodeJSON(t, rec)["total"].(float64) < 1 {
		t.Fatalf("organized filter = %d %q", rec.Code, rec.Body.String())
	}
	// TMDB search + seasons endpoints.
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/tmdb/search?q=Dune&type=movie&year=2021", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":10`) || !strings.Contains(rec.Body.String(), `"posterUrl"`) && strings.Contains(rec.Body.String(), "posterUrl") {
		t.Fatalf("tmdb search = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/tmdb/tv/101/seasons", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"seasonNumber":2`) || !strings.Contains(rec.Body.String(), `"episodeCount":12`) {
		t.Fatalf("tmdb seasons = %d %q", rec.Code, rec.Body.String())
	}
	// Preview manual selection.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/preview", f.cookie, map[string]any{
		"token": rTV.Token, "tmdbId": 101, "mediaType": "tv", "season": 2, "episode": 5,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "同名剧 (2021) {tmdb=101}/Season 02/同名剧 (2021) - S02E05 {tmdb=101}.strm") {
		t.Fatalf("preview = %d %q", rec.Code, rec.Body.String())
	}
	// Confirm manual match, process and verify organized hardlink + target path.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/"+rTV.Token+"/manual-match", f.cookie, map[string]any{
		"tmdbId": 101, "mediaType": "tv", "season": 2, "episode": 5,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "S02E05 {tmdb=101}.strm") {
		t.Fatalf("manual match = %d %q", rec.Code, rec.Body.String())
	}
	f.svc.Organizer().ProcessOnce(context.Background())
	recTV, _ = f.st.OrganizeRecordByToken(rTV.Token)
	if recTV == nil || recTV.Status != "organized" || !recTV.ManualOverride || recTV.MatchSource != "manual" || recTV.Season != 2 || recTV.Episode != 5 {
		t.Fatalf("manual organized record = %+v", recTV)
	}
	cfg := f.st.Config()
	if _, err := os.Stat(filepath.Join(cfg.OrganizedDir, filepath.FromSlash(recTV.TargetRel))); err != nil {
		t.Fatalf("manual organized link missing: %v", err)
	}
	// Batch reorganize selected tokens and select-all filtered.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/reorganize", f.cookie, map[string]any{"tokens": []string{rMovie.Token, rTV.Token}})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["queued"].(float64) != 2 {
		t.Fatalf("batch tokens = %d %q", rec.Code, rec.Body.String())
	}
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/reorganize", f.cookie, map[string]any{"selectAll": true, "category": "欧美电影"})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["queued"].(float64) < 1 {
		t.Fatalf("batch selectAll = %d %q", rec.Code, rec.Body.String())
	}
	// Missing TMDB key yields clear error on search.
	_ = f.st.SaveConfig(func(c *Config) { c.TMDBAPIKey = "" })
	if rec := adminJSON(t, f.handler, http.MethodGet, "/api/tmdb/search?q=x", f.cookie, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "TMDB") {
		t.Fatalf("tmdb no key = %d %q", rec.Code, rec.Body.String())
	}
}

func TestAdminScanControlsAndScheduler(t *testing.T) {
	f := newAdminFixture(t)
	f.fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000090))
	f.fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	// Manual scan now (force due) via service helper; handler endpoints reflect counts.
	if err := f.svc.ScanNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := adminJSON(t, f.handler, http.MethodGet, "/api/status", f.cookie, nil)
	payload := decodeJSON(t, rec)
	counts := payload["counts"].(map[string]any)
	if counts["resources"].(float64) != 1 || payload["scan"].(map[string]any)["lastScanAt"].(float64) == 0 {
		t.Fatalf("status after scan = %v", payload)
	}
	// Pause / resume endpoints.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/scan/pause", f.cookie, nil); rec.Code != http.StatusOK || !f.svc.Scanner().Status().Paused {
		t.Fatalf("pause = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/scan/resume", f.cookie, nil); rec.Code != http.StatusOK || f.svc.Scanner().Status().Paused {
		t.Fatalf("resume = %d", rec.Code)
	}
	// Scheduler picks up manual trigger and runs a bounded scan.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.svc.StartScheduler(ctx)
	// Add a new CAS to verify the triggered scan picks it up.
	f.fake.setEntries("ROOT",
		casMetaEntry("CAS-1", "one.mkv.cas", 1700000090),
		casMetaEntry("CAS-2", "two.mkv.cas", 1700000091),
	)
	f.fake.files["CAS-2"] = encodeCAS(t, &cas.Info{Name: "two.mkv", Size: 10, MD5: "a2", SliceMD5: "b2"})
	if !f.svc.TriggerScanAsync() {
		t.Fatal("TriggerScanAsync should accept")
	}
	deadline := time.Now().Add(3 * time.Second)
	var r2 *Resource
	for time.Now().Before(deadline) {
		r2, _ = f.st.ResourceByCAS(f.accID, "CAS-2")
		if r2 != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r2 == nil {
		t.Fatal("scheduler did not run triggered scan")
	}
}

func TestManualOrganizeSeasonEpisodeBlankFallbackAndOverride(t *testing.T) {
	f := newAdminFixture(t)
	ft := newFakeTMDB()
	srv := httptest.NewServer(ft.handler())
	defer srv.Close()
	f.svc.SetTMDBBases(srv.URL, srv.URL)
	_ = f.st.SaveConfig(func(c *Config) { c.TMDBAPIKey = "k"; c.OrganizeEnabled = true })
	// TMDB is down: manual organize must still work with local title + filename season/episode.
	atomic.StoreInt32(&ft.status, 500)
	_ = addOrganizeResource(t, f.st, f.accID, f.rootID, "tokManualA", "04_4K_HDR.mp4.cas",
		"第一序列 (2023)/Season 02/04_4K_HDR.mp4", "媒体/第一序列 (2023)/Season 02/04_4K_HDR.strm")
	// Blank season/episode -> filename S02E04.
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokManualA/manual-match", f.cookie, map[string]any{
		"tmdbId": 0, "mediaType": "tv", "title": "第一序列",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("local manual match = %d %q", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["preview"] != "其他剧集/第一序列 (2023)/Season 02/第一序列 (2023) - S02E04.strm" {
		t.Fatalf("local manual preview = %v", out)
	}
	// Explicit season only overrides season; episode still falls back to filename E04.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokManualA/manual-match", f.cookie, map[string]any{
		"tmdbId": 0, "mediaType": "tv", "title": "第一序列", "season": 3,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Season 03/第一序列 (2023) - S03E04.strm") {
		t.Fatalf("season override = %d %q", rec.Code, rec.Body.String())
	}
	// Explicit episode overrides filename episode as well.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokManualA/manual-match", f.cookie, map[string]any{
		"tmdbId": 0, "mediaType": "tv", "title": "第一序列", "episode": 9,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Season 02/第一序列 (2023) - S02E09.strm") {
		t.Fatalf("episode override = %d %q", rec.Code, rec.Body.String())
	}
	// Preview endpoint also leaves season/episode blank and resolves from filename.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/preview", f.cookie, map[string]any{
		"token": "tokManualA", "tmdbId": 0, "mediaType": "tv", "title": "第一序列",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "S02E04") {
		t.Fatalf("local preview blank fallback = %d %q", rec.Code, rec.Body.String())
	}
	// TMDB selected but details unreachable: uses the selected title snapshot,
	// filename season/episode and still organizes with tmdb id.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokManualA/manual-match", f.cookie, map[string]any{
		"tmdbId": 66732, "mediaType": "tv", "title": "怪奇物语", "year": 2016,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "{tmdb=66732}/Season 02/怪奇物语 (2016) - S02E04 {tmdb=66732}.strm") {
		t.Fatalf("tmdb snapshot fallback = %d %q", rec.Code, rec.Body.String())
	}
}

func TestBatchManualOrganizeEndpoints(t *testing.T) {
	f := newAdminFixture(t)
	ft := newFakeTMDB()
	srv := httptest.NewServer(ft.handler())
	defer srv.Close()
	f.svc.SetTMDBBases(srv.URL, srv.URL)
	_ = f.st.SaveConfig(func(c *Config) { c.TMDBAPIKey = "k"; c.OrganizeEnabled = true })
	ft.addTV(101, "某剧", "2024-01-01", "zh", []string{"CN"}, []int{18})
	tokens := []string{}
	for _, ep := range []string{"01", "02", "03"} {
		tok := "tokBatch" + ep
		name := ep + "_4K_HDR.mp4"
		addOrganizeResource(t, f.st, f.accID, f.rootID, tok, name+".cas",
			"某剧 (2024)/Season 01/"+name, "媒体/某剧 (2024)/Season 01/"+filepath.Base(name)+".strm")
		tokens = append(tokens, tok)
	}
	// Preview: TMDB selection shared, season/episode blank -> each file's own S01E01/02/03.
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-manual-match", f.cookie, map[string]any{
		"tokens": tokens, "preview": true, "tmdbId": 101, "mediaType": "tv", "title": "某剧", "year": 2024,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch preview = %d %q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"S01E01", "S01E02", "S01E03", "某剧 (2024) {tmdb=101}"} {
		if !strings.Contains(body, want) {
			t.Fatalf("batch preview missing %q: %s", want, body)
		}
	}
	// Unified season override applies to every item; blank episode still per-file.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-manual-match", f.cookie, map[string]any{
		"tokens": tokens, "preview": true, "tmdbId": 0, "mediaType": "tv", "title": "某剧", "season": 2,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Season 02/某剧 (2024) - S02E01.strm") || !strings.Contains(rec.Body.String(), "Season 02/某剧 (2024) - S02E03.strm") {
		t.Fatalf("batch season override = %d %q", rec.Code, rec.Body.String())
	}
	// Apply for real with local title (no TMDB) and blank season/episode.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-manual-match", f.cookie, map[string]any{
		"tokens": tokens, "tmdbId": 0, "mediaType": "tv", "title": "某剧",
	})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["queued"].(float64) != 3 {
		t.Fatalf("batch apply = %d %q", rec.Code, rec.Body.String())
	}
	f.svc.Organizer().ProcessOnce(context.Background())
	for i, tok := range tokens {
		r, _ := f.st.OrganizeRecordByToken(tok)
		if r == nil || r.Status != "organized" || !r.ManualOverride || r.Episode != i+1 || r.Season != 1 {
			t.Fatalf("batch record %s = %+v", tok, r)
		}
		cfg := f.st.Config()
		if _, err := os.Stat(filepath.Join(cfg.OrganizedDir, filepath.FromSlash(r.TargetRel))); err != nil {
			t.Fatalf("batch hardlink missing %s: %v", tok, err)
		}
	}
	// selectAll with q filter returns matching records.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-manual-match", f.cookie, map[string]any{
		"selectAll": true, "q": "某剧", "preview": true, "tmdbId": 0, "mediaType": "tv", "title": "某剧",
	})
	if rec.Code != http.StatusOK || decodeJSON(t, rec)["total"].(float64) != 3 {
		t.Fatalf("batch selectAll = %d %q", rec.Code, rec.Body.String())
	}
}
