package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIntegrationAPIAndExternalGate(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	// Generate an integration token.
	rec, body := doJSON(t, handler, "POST", "/api/integration/token", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("token = %d %v", rec.Code, body)
	}
	token := body["integrationToken"].(string)
	if len(token) < 20 {
		t.Fatalf("token too short: %q", token)
	}

	// Settings must no longer expose old TMDB/Douban metadata fields.
	rec, body = doJSON(t, handler, "GET", "/api/settings", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings = %d", rec.Code)
	}
	for _, k := range []string{"metaGating", "doubanCookie", "tmdbApiKey", "metaProxy"} {
		if _, ok := body[k]; ok {
			t.Fatalf("transfer settings must not expose %q", k)
		}
	}
	if body["integrationToken"] != token {
		t.Fatalf("settings token mismatch")
	}

	// Create a job with external gate.
	rec, body = doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"剧集追更","sourcePath":"/夸克/剧","targetPath":"/189/剧",
		"triggerMode":"interval","intervalMinutes":30,"enabled":false,
		"deleteSource":true,"cleanupDirs":true,"externalGate":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create job = %d %v", rec.Code, body)
	}
	jobID := int64(body["id"].(float64))

	// Integration auth failures.
	req, _ := http.NewRequest("GET", "/api/integration/v1/health", nil)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", r.Code)
	}
	req, _ = http.NewRequest("GET", "/api/integration/v1/health", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d, want 401", r.Code)
	}

	authReq := func(method, path, bodyStr string) *httptest.ResponseRecorder {
		req, _ := http.NewRequest(method, path, strings.NewReader(bodyStr))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, req)
		return r
	}
	if r := authReq("GET", "/api/integration/v1/health", ""); r.Code != http.StatusOK {
		t.Fatalf("health = %d %s", r.Code, r.Body.String())
	}
	r = authReq("GET", "/api/integration/v1/jobs", "")
	if r.Code != http.StatusOK {
		t.Fatalf("jobs = %d", r.Code)
	}
	var jobs []map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, j := range jobs {
		if int64(j["id"].(float64)) == jobID {
			found = true
			if j["externalGate"] != true {
				t.Fatalf("job externalGate = %v", j["externalGate"])
			}
		}
	}
	if !found {
		t.Fatal("job missing from integration list")
	}

	// Invalid progress payloads.
	for _, bad := range []string{
		`{"jobId":99999,"sourcePath":"/夸克/剧","status":"following"}`,
		`{"jobId":` + itoa(jobID) + `,"sourcePath":"/other","status":"following"}`,
		`{"jobId":` + itoa(jobID) + `,"sourcePath":"/夸克/剧","status":"weird"}`,
	} {
		if r := authReq("PUT", "/api/integration/v1/progress/ext-1", bad); r.Code != http.StatusBadRequest {
			t.Fatalf("bad progress %s = %d", bad, r.Code)
		}
	}

	// Following holds the gate.
	r = authReq("PUT", "/api/integration/v1/progress/share-1", `{
		"jobId":`+itoa(jobID)+`,"sourcePath":"/夸克/剧","name":"某剧追更",
		"tmdbId":1,"mediaType":"tv","season":1,"totalEpisodes":8,"savedEpisodes":3,
		"status":"following","percent":37.5}`)
	if r.Code != http.StatusOK {
		t.Fatalf("following = %d %s", r.Code, r.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &resp)
	if resp["gate"] != "hold" {
		t.Fatalf("gate = %v, want hold", resp["gate"])
	}
	r = authReq("GET", "/api/integration/v1/progress", "")
	var plist []map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &plist)
	if len(plist) != 1 || plist[0]["status"] != "following" || plist[0]["savedEpisodes"].(float64) != 3 {
		t.Fatalf("progress list = %v", plist)
	}

	// Complete releases the gate.
	r = authReq("PUT", "/api/integration/v1/progress/share-1", `{
		"jobId":`+itoa(jobID)+`,"sourcePath":"/夸克/剧","name":"某剧追更",
		"tmdbId":1,"mediaType":"tv","season":1,"totalEpisodes":8,"savedEpisodes":8,
		"status":"complete","percent":100}`)
	if r.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", r.Code, r.Body.String())
	}
	resp = nil
	_ = json.Unmarshal(r.Body.Bytes(), &resp)
	if resp["gate"] != "release" {
		t.Fatalf("gate = %v, want release", resp["gate"])
	}

	// Job list exposes the linked progress for the transfer UI.
	req, _ = http.NewRequest("GET", "/api/jobs", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK {
		t.Fatalf("jobs = %d", r.Code)
	}
	if !strings.Contains(r.Body.String(), "externalProgress") || !strings.Contains(r.Body.String(), "某剧追更") {
		t.Fatalf("job view missing external progress: %s", r.Body.String())
	}

	// Delete report.
	if r := authReq("DELETE", "/api/integration/v1/progress/share-1", ""); r.Code != http.StatusOK {
		t.Fatalf("delete progress = %d", r.Code)
	}
	if r := authReq("DELETE", "/api/integration/v1/progress/share-1", ""); r.Code != http.StatusNotFound {
		t.Fatalf("delete missing = %d", r.Code)
	}

	// New gate progress / cleanup endpoints reject paths outside the job root.
	r = authReq("GET", "/api/integration/v1/jobs/"+itoa(jobID)+"/gate-progress?sourcePath=/other", "")
	if r.Code != http.StatusBadRequest {
		t.Fatalf("gate-progress outside root = %d %s", r.Code, r.Body.String())
	}
	r = authReq("POST", "/api/integration/v1/jobs/"+itoa(jobID)+"/cleanup-source", `{"sourcePath":"/other","expectedEpisodes":1}`)
	if !strings.Contains(r.Body.String(), "不在任务源目录") {
		t.Fatalf("cleanup-source outside root = %d %s", r.Code, r.Body.String())
	}
	_ = st
}
