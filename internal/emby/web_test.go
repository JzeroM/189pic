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
	for _, want := range []string{"运行诊断", "当前配置摘要", "statusDiagnosticsGrid", "statusConfigGrid", "dirPickerModal", "rootRemotePickBtn", "tempDirPickBtn", "高级选项，一般留空"} {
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
			for _, want := range []string{"/api/tianyi/browse", "/api/tianyi/mkdir", "dirPickerModal", "statusDiagnosticsGrid", "statusConfigGrid"} {
				if !strings.Contains(body, want) {
					t.Fatalf("app.js missing %q", want)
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
	if settings["playBaseUrl"] != "http://192.168.1.10:9999" || settings["adminPort"].(float64) != 9999 || settings["clientPort"].(float64) != 6666 {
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
		"embyPathMap": "/emby=媒体", "embyAutoRefresh": true,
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
		cfg.MaxScanSeconds != 120 || !cfg.StrictDirectHost || cfg.EmbyPathMap != "/emby=媒体" || !cfg.EmbyAutoRefresh {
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

	// Manual STRM delete endpoint: removes file, marks resource manual-deleted.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/"+r1.Token+"/delete-strm", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete strm = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strm1); !os.IsNotExist(err) {
		t.Fatalf("strm still exists: %v", err)
	}
	rec = adminJSON(t, f.handler, http.MethodGet, "/api/resources", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"strmManualDeleted":true`) {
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

	// Blocked item supports manual STRM delete and manual CAS delete routes.
	rC := saveActiveResource(t, f.st, f.accID, f.rootID, "tokC", "c.mkv.cas", "c.mkv", "媒体/c.strm")
	if err := writeSTRM(f.strmDir, rC.STRMPath, "http://192.168.1.10:9999", rC.Token); err != nil {
		t.Fatal(err)
	}
	strmC := filepath.Join(f.strmDir, filepath.FromSlash(rC.STRMPath))
	f.fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, &cloud189.CASDataMissingError{Detail: "fileDataExists=0"}
	}
	req = httptest.NewRequest(http.MethodGet, "/play/"+rC.Token, nil)
	rw = httptest.NewRecorder()
	f.handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusGone {
		t.Fatalf("rC archive = %d", rw.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/"+rC.Token+"/delete-strm", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("blocked delete strm = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strmC); !os.IsNotExist(err) {
		t.Fatal("blocked STRM not deleted")
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/"+rC.Token+"/delete-cas", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("blocked delete cas = %d %q", rec.Code, rec.Body.String())
	}
	gotC, _ := f.st.ResourceByToken(rC.Token)
	blockedC, _ := f.st.BlockedByToken(rC.Token)
	if gotC.Status != "cas_deleted" || blockedC == nil || blockedC.Status != "cas_deleted" {
		t.Fatalf("blocked CAS delete state resource=%+v blocked=%+v", gotC, blockedC)
	}
	// Manual CAS delete through resource route keeps STRM.
	f.fake.restoreFn = nil
	if err := writeSTRM(f.strmDir, rB.STRMPath, "http://192.168.1.10:9999", rB.Token); err != nil {
		t.Fatal(err)
	}
	strmB := filepath.Join(f.strmDir, filepath.FromSlash(rB.STRMPath))
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/"+rB.Token+"/delete-cas", f.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("resource delete cas = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(strmB); err != nil {
		t.Fatalf("STRM should remain after CAS delete: %v", err)
	}
	foundDelete := false
	for _, dc := range f.fake.deleteCalls {
		if dc.ID == "CAS-tokB" && dc.Name == "b.mkv.cas" {
			foundDelete = true
		}
	}
	if !foundDelete {
		t.Fatalf("expected DeleteFile CAS-tokB, got %+v", f.fake.deleteCalls)
	}
	// Unknown token endpoints report errors.
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/resources/nope/delete-cas", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown delete cass = %d", rec.Code)
	}
	if rec := adminJSON(t, f.handler, http.MethodPost, "/api/blocked/nope/recheck", f.cookie, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown recheck = %d", rec.Code)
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
