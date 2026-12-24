package shareweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDedupePriorityAPI(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "GET", "/api/dedupe-priority", "", ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}
	cfg, ok := body["config"].(map[string]any)
	if !ok {
		t.Fatalf("no config: %v", body)
	}
	q := cfg["quality"].(map[string]any)
	if len(q["order"].([]any)) != 6 || cfg["byteOrder"] != "desc" {
		t.Fatalf("default config = %v", cfg)
	}
	// Customize: fps first, swap resolution tags, asc bytes, custom extension order.
	q["order"] = []any{"fps", "resolution", "hdr", "bitdepth", "source", "audio"}
	groups := q["groups"].(map[string]any)
	groups["resolution"] = []any{"1080p/FHD", "4K/2160p/UHD"}
	cfg["byteOrder"] = "asc"
	cfg["extensions"] = []any{"mkv", "mp4"}
	raw, _ := json.Marshal(cfg)
	rec, body = doJSONTest(t, handler, "PUT", "/api/dedupe-priority", string(raw), ck)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "GET", "/api/dedupe-priority", "", ck)
	got := body["config"].(map[string]any)
	if got["byteOrder"] != "asc" || got["quality"].(map[string]any)["order"].([]any)[0] != "fps" {
		t.Fatalf("persisted = %v", got)
	}
	if got["extensions"].([]any)[0] != "mkv" {
		t.Fatalf("extensions = %v", got["extensions"])
	}
	// Invalid byte order / alias conflict rejected.
	bad := `{"quality":{"order":["resolution","hdr","bitdepth","source","fps","audio"],"groups":{"resolution":["4K/2160p","2160p/8K"]}},"byteOrder":"sideways","extensions":["mp4"]}`
	rec, _ = doJSONTest(t, handler, "PUT", "/api/dedupe-priority", bad, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid put = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/dedupe-priority/reset", `{}`, ck)
	if rec.Code != http.StatusOK || body["config"].(map[string]any)["byteOrder"] != "desc" {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	// Unauthenticated rejected.
	req, _ := http.NewRequest("GET", "/api/dedupe-priority", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth = %d", rr.Code)
	}
}

func TestAccountsUnifiedAggregation(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, _ := doJSONTest(t, handler, "POST", "/api/accounts?scope=local", `{"name":"本地主号","cookie":"__puus=localsecret"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create local = %d %s", rec.Code, rec.Body.String())
	}
	f1 := &fakeNode{name: "vps1", goodTok: "tok1", accounts: []map[string]any{
		{"id": 11, "provider": "quark", "name": "节点夸克", "status": "ok"},
		{"id": 12, "provider": "tianyi", "name": "节点天翼", "loggedIn": true},
	}}
	s1 := f1.server(t)
	n1 := addNodeAPI(t, handler, ck, "香港 VPS", s1.URL, "tok1")

	req, _ := http.NewRequest("GET", "/api/accounts", nil)
	req.AddCookie(ck)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("unified = %d %s", rr.Code, rr.Body.String())
	}
	raw := rr.Body.String()
	if strings.Contains(raw, "localsecret") || strings.Contains(raw, "__puus") {
		t.Fatalf("secrets leaked: %s", raw)
	}
	var list []accountView
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byName := map[string]accountView{}
	for _, a := range list {
		byName[a.Name] = a
	}
	if _, ok := byName["本地主号"]; !ok {
		t.Fatalf("missing local account: %+v", list)
	}
	if _, ok := byName["节点夸克"]; !ok {
		t.Fatalf("missing node account: %+v", list)
	}
	if byName["本地主号"].Scope != "local" || byName["本地主号"].Provider != "local_quark" {
		t.Fatalf("local view = %+v", byName["本地主号"])
	}
	if byName["节点夸克"].Scope != "node" || byName["节点夸克"].NodeID != n1 || byName["节点夸克"].NodeName != "香港 VPS" {
		t.Fatalf("node quark view = %+v", byName["节点夸克"])
	}
	if byName["节点天翼"].NodeName != "香港 VPS" {
		t.Fatalf("node tianyi view = %+v", byName["节点天翼"])
	}
	// Offline node must not fail the aggregate; local account still returned.
	f1.mu.Lock()
	f1.offline = true
	f1.mu.Unlock()
	req, _ = http.NewRequest("GET", "/api/accounts", nil)
	req.AddCookie(ck)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	list = nil
	_ = json.Unmarshal(rr.Body.Bytes(), &list)
	foundLocal, foundNode := false, false
	for _, a := range list {
		if a.Name == "本地主号" {
			foundLocal = true
		}
		if a.Scope == "node" {
			foundNode = true
		}
	}
	if rr.Code != http.StatusOK || !foundLocal || foundNode {
		t.Fatalf("offline aggregate = %d %+v", rr.Code, list)
	}
}

func TestTemplatePreviewTitleUsesTaskName(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/rename/template/preview",
		`{"template":"{title}.{ext}","sampleName":"Other.Name.S01E01.mkv","taskName":"任务标题"}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "任务标题.mkv" {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	// Empty task name falls back to parsed title.
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview",
		`{"template":"{title}.{ext}","sampleName":"Other.Name.S01E01.mkv","taskName":""}`, ck)
	if rec.Code != http.StatusOK || !strings.HasPrefix(fmt.Sprint(body["output"]), "Other") {
		t.Fatalf("preview fallback = %d %s", rec.Code, rec.Body.String())
	}
}

func TestWorkbenchWashSettingsSyncsToNodes(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	f1 := &fakeNode{name: "vps1", goodTok: "tok1"}
	s1 := f1.server(t)
	addNodeAPI(t, handler, ck, "香港 VPS", s1.URL, "tok1")
	rec, body := doJSONTest(t, handler, "PUT", "/api/settings", `{"washBytes":8192}`, ck)
	if rec.Code != http.StatusOK || body["washBytes"].(float64) != 8192 {
		t.Fatalf("save wash = %d %s", rec.Code, rec.Body.String())
	}
	if errs, ok := body["washSyncErrors"].([]any); ok && len(errs) != 0 {
		t.Fatalf("sync errors = %v", errs)
	}
	f1.mu.Lock()
	defer f1.mu.Unlock()
	joined := strings.Join(f1.calls, "\n")
	if !strings.Contains(joined, "PUT /api/integration/v1/settings/wash") {
		t.Fatalf("node calls = %s", joined)
	}
	if !strings.Contains(strings.Join(f1.bodies, "\n"), `"washBytes":8192`) {
		t.Fatalf("node bodies = %v", f1.bodies)
	}
	rec, body = doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if rec.Code != http.StatusOK || body["washBytes"].(float64) != 8192 {
		t.Fatalf("get wash = %d %s", rec.Code, rec.Body.String())
	}
}

func TestNodeTransferSettingsProxy(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	f1 := &fakeNode{name: "vps1", goodTok: "tok1", transferSettings: map[string]any{
		"readConcurrency": 5, "streamWindow": 12, "memBudgetMB": 512, "minFreeMemMB": 128,
		"maxConn": 24, "failCooldownMinutes": 15, "downLimitKbps": 2048, "upLimitKbps": 1024,
	}}
	s1 := f1.server(t)
	n1 := addNodeAPI(t, handler, ck, "香港 VPS", s1.URL, "tok1")
	rec, body := doJSONTest(t, handler, "GET", fmt.Sprintf("/api/nodes/%d/transfer-settings", n1), "", ck)
	if rec.Code != http.StatusOK || body["readConcurrency"].(float64) != 5 || body["streamWindow"].(float64) != 12 {
		t.Fatalf("get node transfer settings = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/nodes/%d/transfer-settings", n1),
		`{"readConcurrency":4,"streamWindow":6,"memBudgetMB":256,"minFreeMemMB":64,"maxConn":16,"failCooldownMinutes":10,"downLimitKbps":0,"upLimitKbps":0}`, ck)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("put node transfer settings = %d %s", rec.Code, rec.Body.String())
	}
	f1.mu.Lock()
	joined := strings.Join(f1.bodies, "\n")
	calls := strings.Join(f1.calls, "\n")
	f1.mu.Unlock()
	if !strings.Contains(calls, "PUT /api/integration/v1/settings/transfer") || !strings.Contains(joined, `"streamWindow":6`) {
		t.Fatalf("node did not receive settings: calls=%s bodies=%s", calls, joined)
	}
	// Offline node returns 502 with a clear error and doesn't affect other APIs.
	f1.mu.Lock()
	f1.offline = true
	f1.mu.Unlock()
	rec, _ = doJSONTest(t, handler, "GET", fmt.Sprintf("/api/nodes/%d/transfer-settings", n1), "", ck)
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "传输节点") {
		t.Fatalf("offline get = %d %s", rec.Code, rec.Body.String())
	}
}
