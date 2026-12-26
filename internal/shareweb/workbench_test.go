package shareweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeNode struct {
	mu               sync.Mutex
	name             string
	goodTok          string
	jobs             []map[string]any
	accounts         []map[string]any
	calls            []string
	bodies           []string
	offline          bool
	transferSettings map[string]any
}

func (f *fakeNode) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.offline {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.goodTok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"集成 Token 无效"}`)
			return
		}
		body := readBody(r)
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.bodies = append(f.bodies, string(body))
		path := r.URL.Path
		switch {
		case path == "/api/integration/v1/health":
			fmt.Fprint(w, `{"ok":true}`)
		case path == "/api/integration/v1/jobs" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(f.jobs)
		case path == "/api/integration/v1/jobs" && r.Method == http.MethodPost:
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			m["id"] = 101
			f.jobs = append(f.jobs, m)
			fmt.Fprint(w, `{"id":101}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && strings.HasSuffix(path, "/runs"):
			fmt.Fprint(w, `[{"id":5,"status":"success","ok":1,"items":[{"name":"a.mp4","status":"success","progress":100}]}]`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && strings.HasSuffix(path, "/run"):
			fmt.Fprint(w, `{"runId":5,"mode":"run"}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && strings.HasSuffix(path, "/stop"):
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && (strings.HasSuffix(path, "/files/retry") || strings.HasSuffix(path, "/files/abandon")):
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && strings.HasSuffix(path, "/forget"):
			fmt.Fprint(w, `{"ok":true}`)
		case path == "/api/integration/v1/logs":
			fmt.Fprint(w, `{"entries":[{"seq":1,"time":1700000000,"level":"INFO","runId":5,"message":"测试日志"}],"last":1}`)
		case path == "/api/integration/v1/snapshots" && r.Method == http.MethodGet:
			fmt.Fprint(w, `[{"id":9,"jobId":1,"jobName":"快照任务","trigger":"manual","status":"success","startedAt":100,"finishedAt":160,"total":1,"ok":1,"skipped":0,"failed":0,"bytes":10,"createdAt":"2026-12-25T10:00:00Z"}]`)
		case strings.HasPrefix(path, "/api/integration/v1/snapshots/") && r.Method == http.MethodGet:
			fmt.Fprint(w, `{"id":9,"jobId":1,"jobName":"快照任务","trigger":"manual","status":"success","startedAt":100,"finishedAt":160,"total":1,"ok":1,"skipped":0,"failed":0,"bytes":10,"data":{"task":{"name":"快照任务","sourcePath":"/a","targetPath":"/b"},"run":{"status":"success"},"files":[{"name":"a.mp4","status":"success","size":10,"progress":100}]}}`)
		case path == "/api/integration/v1/snapshots/batch-delete" && r.Method == http.MethodPost:
			var req struct {
				IDs []int64 `json:"ids"`
			}
			_ = json.Unmarshal(body, &req)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "deleted": len(req.IDs)})
		case strings.HasPrefix(path, "/api/integration/v1/snapshots/") && r.Method == http.MethodDelete:
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && r.Method == http.MethodPut:
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasPrefix(path, "/api/integration/v1/jobs/") && r.Method == http.MethodDelete:
			fmt.Fprint(w, `{"ok":true}`)
		case path == "/api/integration/v1/accounts" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(f.accounts)
		case path == "/api/integration/v1/accounts" && r.Method == http.MethodPost:
			fmt.Fprint(w, `{"id":22,"account":{"id":22,"provider":"quark","name":"新账号"}}`)
		case strings.HasPrefix(path, "/api/integration/v1/accounts/") && strings.HasSuffix(path, "/test"):
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasPrefix(path, "/api/integration/v1/accounts/") && strings.HasSuffix(path, "/tianyi/login"):
			if strings.Contains(string(body), "needcap") || (!strings.Contains(string(body), `"captcha"`) && false) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"请输入验证码","captcha":"data:image/png;base64,AA=="}`)
				return
			}
			if strings.Contains(string(body), "captcha") && !strings.Contains(string(body), `"captcha":""`) {
				fmt.Fprint(w, `{"ok":true,"account":"天翼"}`)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"请输入验证码","captcha":"data:image/png;base64,AA=="}`)
		case path == "/api/integration/v1/browse":
			fmt.Fprintf(w, `[{"name":"remote-%s","id":"D1","isDir":true}]`, r.URL.Query().Get("cloud"))
		case path == "/api/integration/v1/settings/wash" && r.Method == http.MethodPut:
			fmt.Fprint(w, `{"ok":true}`)
		case path == "/api/integration/v1/settings/transfer" && r.Method == http.MethodGet:
			if f.transferSettings == nil {
				f.transferSettings = map[string]any{"readConcurrency": 3, "streamWindow": 10}
			}
			_ = json.NewEncoder(w).Encode(f.transferSettings)
		case path == "/api/integration/v1/settings/transfer" && r.Method == http.MethodPut:
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			f.transferSettings = m
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "settings": m})
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func addNodeAPI(t *testing.T, h http.Handler, ck *http.Cookie, name, url, token string) int64 {
	t.Helper()
	rec, body := doJSONTest(t, h, "POST", "/api/nodes", fmt.Sprintf(`{"name":%q,"url":%q,"token":%q}`, name, url, token), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("add node %s = %d %v", name, rec.Code, body)
	}
	return int64(body["id"].(float64))
}

func TestWorkbenchNodesAccountsAndMultiNodeJobs(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	f1 := &fakeNode{name: "vps1", goodTok: "tok1", jobs: []map[string]any{{"id": 1, "name": "节点1任务", "sourcePath": "/a1", "targetPath": "/b1"}},
		accounts: []map[string]any{{"id": 11, "provider": "quark", "name": "夸克一号", "status": "ok"}, {"id": 12, "provider": "tianyi", "name": "天翼一号", "loggedIn": true, "username": "138****1234"}}}
	f2 := &fakeNode{name: "vps2", goodTok: "tok2", jobs: []map[string]any{{"id": 1, "name": "节点2任务", "sourcePath": "/a2", "targetPath": "/b2"}}}
	s1, s2 := f1.server(t), f2.server(t)
	n1 := addNodeAPI(t, handler, ck, "香港 VPS", s1.URL, "tok1")
	n2 := addNodeAPI(t, handler, ck, "新加坡 VPS", s2.URL, "tok2")

	// First node becomes default; second is not.
	req, _ := http.NewRequest("GET", "/api/nodes", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var nodes []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &nodes)
	if len(nodes) != 2 || nodes[0]["isDefault"] != true || nodes[1]["name"] != "新加坡 VPS" {
		t.Fatalf("nodes = %v", nodes)
	}
	if strings.Contains(rec.Body.String(), "tok1") || strings.Contains(rec.Body.String(), "tok2") {
		t.Fatalf("node tokens leaked: %s", rec.Body.String())
	}
	// Test node connection online and wrong token unauthorized.
	rec, body := doJSONTest(t, handler, "POST", fmt.Sprintf("/api/nodes/%d/test", n1), ``, ck)
	if rec.Code != http.StatusOK || body["status"] != "online" {
		t.Fatalf("test node1 = %d %v", rec.Code, body)
	}
	bad := addNodeAPI(t, handler, ck, "坏节点", s1.URL, "wrong")
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/nodes/%d/test", bad), ``, ck)
	if rec.Code == http.StatusOK || rec.Code == http.StatusUnauthorized {
		t.Fatalf("test bad node = %d %s", rec.Code, rec.Body.String())
	}

	// Aggregate jobs across both nodes, each tagged with node id/name.
	req, _ = http.NewRequest("GET", "/api/transfer/jobs", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var jobs []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &jobs)
	if rec.Code != http.StatusOK || len(jobs) != 2 {
		t.Fatalf("aggregate jobs = %d %v", rec.Code, jobs)
	}
	names := map[string]bool{}
	for _, j := range jobs {
		names[fmt.Sprint(j["nodeName"])+"/"+fmt.Sprint(j["name"])] = true
	}
	if !names["香港 VPS/节点1任务"] || !names["新加坡 VPS/节点2任务"] {
		t.Fatalf("aggregate tags = %v", jobs)
	}

	// Create/update/run/stop/delete route to the chosen node.
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs?nodeId=%d", n2), `{"name":"新任务","nodeId":`+fmt.Sprint(n2)+`}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy create = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/transfer/jobs/101?nodeId=%d", n2), `{"name":"改"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy update = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs/101/run?nodeId=%d", n2), `{"mode":"run"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy run = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs/101/stop?nodeId=%d", n2), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy stop = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs/101/files/retry?nodeId=%d", n2), `{"path":"a.mkv"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy retry = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs/101/files/abandon?nodeId=%d", n2), `{"path":"a.mkv"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy abandon = %d %s", rec.Code, rec.Body.String())
	}
	req, _ = http.NewRequest("GET", fmt.Sprintf("/api/transfer/jobs/1/runs?nodeId=%d", n1), nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "a.mp4") {
		t.Fatalf("proxy runs = %d %s", rec.Code, rec.Body.String())
	}
	// Node 2 received the writes; node 1 did not.
	f2.mu.Lock()
	c2 := strings.Join(f2.calls, "\n")
	f2.mu.Unlock()
	f1.mu.Lock()
	c1 := strings.Join(f1.calls, "\n")
	f1.mu.Unlock()
	if !strings.Contains(c2, "POST /api/integration/v1/jobs?nodeId") && !strings.Contains(c2, "POST /api/integration/v1/jobs") {
		t.Fatalf("node2 calls = %s", c2)
	}
	if strings.Contains(c1, "/api/integration/v1/jobs/101/run") || strings.Contains(c1, "/api/integration/v1/jobs/101/stop") {
		t.Fatalf("node1 got misrouted writes: %s", c1)
	}
	rec, _ = doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/transfer/jobs/101?nodeId=%d", n2), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy delete = %d %s", rec.Code, rec.Body.String())
	}
	// Offline node removal: mark f1 offline then aggregate still returns node2 job.
	f1.mu.Lock()
	f1.offline = true
	f1.mu.Unlock()
	req, _ = http.NewRequest("GET", "/api/transfer/jobs", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	jobs = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &jobs)
	if rec.Code != http.StatusOK || len(jobs) != 2 {
		t.Fatalf("offline aggregate = %d %v", rec.Code, jobs)
	}
	for _, j := range jobs {
		if j["nodeName"] != "新加坡 VPS" {
			t.Fatalf("offline aggregate leaked other node: %v", jobs)
		}
	}
	f1.mu.Lock()
	f1.offline = false
	f1.mu.Unlock()

	// Accounts: node scope proxies to selected node and adds scope.
	req, _ = http.NewRequest("GET", fmt.Sprintf("/api/accounts?scope=node&nodeId=%d", n1), nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var accts []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &accts)
	if rec.Code != http.StatusOK || len(accts) != 2 || accts[0]["scope"] != "node" || accts[1]["provider"] != "tianyi" {
		t.Fatalf("node accounts = %d %s", rec.Code, rec.Body.String())
	}
	// Node account writes are rejected; accounts are managed in the transfer module.
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/accounts?scope=node&nodeId=%d", n1), `{"provider":"quark","name":"新账号","cookie":"a=b"}`, ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "传输模块") {
		t.Fatalf("node account create should be rejected = %d %s", rec.Code, rec.Body.String())
	}

	// Local account CRUD, independent of nodes.
	rec, body = doJSONTest(t, handler, "POST", "/api/accounts?scope=local", `{"name":"本地夸克","cookie":"__puus=local"}`, ck)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "__puus") {
		t.Fatalf("create local account = %d %s", rec.Code, rec.Body.String())
	}
	laID := int64(body["id"].(float64))
	rec, body = doJSONTest(t, handler, "GET", "/api/accounts?scope=local", ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "本地夸克") || strings.Contains(rec.Body.String(), "__puus") {
		t.Fatalf("list local accounts = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/accounts/%d?scope=local", laID), `{"name":"本地改名","cookie":""}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update local account = %d %s", rec.Code, rec.Body.String())
	}
	if a, _ := st.CloudAccount(laID); a == nil || a.Name != "本地改名" || a.Cookie != "__puus=local" {
		t.Fatalf("local account store = %+v", a)
	}

	// Share task uses local account and binds a node job; both deletion protections work.
	rec, body = doJSONTest(t, handler, "POST", "/api/shares", fmt.Sprintf(`{
		"name":"本地分享","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,"enabled":false,
		"quarkAccountId":%d,"transferJobId":1,"transferNodeId":%d
	}`, laID, n1), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create share = %d %s", rec.Code, rec.Body.String())
	}
	shareID := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, shareID)
	// Share list reports local account and node names.
	req, _ = http.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "本地改名") || !strings.Contains(rec.Body.String(), "香港 VPS") {
		t.Fatalf("share list names = %s", rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/accounts/%d?scope=local", laID), ``, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete used local account = %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/nodes/%d", n1), ``, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete used node = %d %s", rec.Code, rec.Body.String())
	}
	// Delete share, then account and node delete.
	if rec, _ := doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/shares/%d", shareID), ``, ck); rec.Code != http.StatusOK {
		t.Fatalf("delete share = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/accounts/%d?scope=local", laID), ``, ck); rec.Code != http.StatusOK {
		t.Fatalf("delete local account = %d %s", rec.Code, rec.Body.String())
	}
	// Remote browse forwards to selected node with account id and path.
	rec, _ = doJSONTest(t, handler, "GET", fmt.Sprintf("/api/transfer/browse?nodeId=%d&cloud=quark&accountId=11&path=%%2F%%E8%%A7%%86%%E9%%A2%%91", n1), ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "remote-quark") {
		t.Fatalf("remote browse = %d %s", rec.Code, rec.Body.String())
	}
	f1.mu.Lock()
	c1 = strings.Join(f1.calls, "\n")
	f1.mu.Unlock()
	if !strings.Contains(c1, "accountId=11") || !strings.Contains(c1, "path=") {
		t.Fatalf("remote browse calls = %s", c1)
	}
	_ = n2
}

func TestWorkbenchLegacyTransferSettingsRemoved(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	rec, _ := doJSONTest(t, handler, "PUT", "/api/settings", `{"transferUrl":"http://127.0.0.1:9","transferToken":"legacy-token"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d %s", rec.Code, rec.Body.String())
	}
	if n, err := st.DefaultTransferNode(); err == nil || n != nil {
		t.Fatalf("legacy settings must not create a node: %+v err=%v", n, err)
	}
	rec, body := doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if rec.Code != http.StatusOK || body["transferUrl"] != nil || body["transferToken"] != nil {
		t.Fatalf("legacy settings still exposed: %v", body)
	}
}
func TestLocalQuarkAccountTestUsesAccountClient(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[]}}`)
		case "/1/clouddrive/capacity":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"total_capacity":100,"use_capacity":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	srv.Quark().SetTestBase(fake.URL)
	rec, body := doJSONTest(t, handler, "POST", "/api/accounts?scope=local", `{"name":"小号","cookie":"__puus=x"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create local = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))
	rec, body = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/accounts/%d/test?scope=local", id), ``, ck)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("test local = %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/accounts/%d?scope=local", id), `{"name":"小号2","remark":"备注"}`, ck); rec.Code != http.StatusOK {
		t.Fatalf("update local = %d %s", rec.Code, rec.Body.String())
	}
}
