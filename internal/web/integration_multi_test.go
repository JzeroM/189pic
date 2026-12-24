package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/store"
)

func TestIntegrationAccountCRUDAndSecretsHidden(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	_, body := doJSON(t, handler, "POST", "/api/integration/token", ``, ck)
	token := body["integrationToken"].(string)
	auth := func(method, path, payload string) *httptestResponse {
		req, _ := http.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return &httptestResponse{Code: rec.Code, Body: rec.Body.String()}
	}
	// Create quark account.
	r := auth("POST", "/api/integration/v1/accounts", `{"provider":"quark","name":"夸克主号","remark":"影视","cookie":"__puus=secret"}`)
	if r.Code != http.StatusOK || !strings.Contains(r.Body, `"id"`) {
		t.Fatalf("create quark = %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body, "secret") || strings.Contains(r.Body, "__puus") {
		t.Fatalf("cookie leaked: %s", r.Body)
	}
	var created map[string]any
	_ = json.Unmarshal([]byte(r.Body), &created)
	qid := int64(created["id"].(float64))

	// Create tianyi account.
	r = auth("POST", "/api/integration/v1/accounts", `{"provider":"tianyi","name":"天翼主号","username":"13800001234","password":"pw"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("create tianyi = %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body, `"password"`) || strings.Contains(r.Body, "13800001234") {
		t.Fatalf("tianyi secrets/full username leaked: %s", r.Body)
	}
	_ = json.Unmarshal([]byte(r.Body), &created)
	tid := int64(created["id"].(float64))

	// Empty credentials rejected.
	for _, bad := range []string{
		`{"provider":"quark","name":"x"}`,
		`{"provider":"tianyi","name":"x"}`,
		`{"provider":"bad","name":"x","cookie":"a=b"}`,
	} {
		if r := auth("POST", "/api/integration/v1/accounts", bad); r.Code != http.StatusBadRequest {
			t.Fatalf("bad account %s = %d", bad, r.Code)
		}
	}

	// List hides secrets and filters by provider.
	r = auth("GET", "/api/integration/v1/accounts?provider=quark", "")
	if r.Code != http.StatusOK || !strings.Contains(r.Body, "夸克主号") || strings.Contains(r.Body, "天翼主号") || strings.Contains(r.Body, "secret") {
		t.Fatalf("list quark = %d %s", r.Code, r.Body)
	}

	// Update with empty cookie keeps the old cookie.
	r = auth("PUT", "/api/integration/v1/accounts/"+itoa(qid), `{"name":"夸克改名","remark":"新备注"}`)
	if r.Code != http.StatusOK || !strings.Contains(r.Body, "夸克改名") {
		t.Fatalf("update quark = %d %s", r.Code, r.Body)
	}
	if a, err := st.CloudAccount(qid); err != nil || a.Cookie != "__puus=secret" {
		t.Fatalf("cookie not kept: %+v err=%v", a, err)
	}

	// Bind both accounts to a job then deletion is blocked with usage count.
	bound := &store.Job{Name: "绑定账号", Kind: "quark", SourcePath: "/a", TargetPath: "/b", TriggerMode: "interval", IntervalMinutes: 5,
		QuarkAccountID: qid, TianyiAccountID: tid}
	jobID, err := st.SaveJob(bound)
	if err != nil {
		t.Fatalf("save bound job: %v", err)
	}
	r = auth("DELETE", "/api/integration/v1/accounts/"+itoa(qid), "")
	if r.Code != http.StatusBadRequest || !strings.Contains(r.Body, "引用") {
		t.Fatalf("delete used account = %d %s", r.Code, r.Body)
	}
	// Delete tianyi while referenced is also blocked; then delete job and account succeeds.
	if r := auth("DELETE", "/api/integration/v1/accounts/"+itoa(tid), ""); r.Code != http.StatusBadRequest {
		t.Fatalf("delete used tianyi = %d %s", r.Code, r.Body)
	}
	if err := st.DeleteJob(jobID); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	if r := auth("DELETE", "/api/integration/v1/accounts/"+itoa(tid), ""); r.Code != http.StatusOK {
		t.Fatalf("delete tianyi = %d %s", r.Code, r.Body)
	}
}

func TestIntegrationJobsCRUDRunStopAndBTPlaceholder(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	_, body := doJSON(t, handler, "POST", "/api/integration/token", ``, ck)
	token := body["integrationToken"].(string)
	auth := func(method, path, payload string) *httptestResponse {
		req, _ := http.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return &httptestResponse{Code: rec.Code, Body: rec.Body.String()}
	}
	// BT placeholder rejected explicitly.
	r := auth("POST", "/api/integration/v1/jobs", `{"kind":"bt","name":"磁力","sourcePath":"/a","targetPath":"/b","enabled":false}`)
	if r.Code != http.StatusBadRequest || !strings.Contains(r.Body, "BT 任务接口已预留") {
		t.Fatalf("bt create = %d %s", r.Code, r.Body)
	}
	if jobs, _ := st.Jobs(); len(jobs) != 0 {
		t.Fatalf("bt must not create a job: %+v", jobs)
	}

	// Create quark job through integration.
	r = auth("POST", "/api/integration/v1/jobs", `{
		"kind":"quark","name":"工作台创建","sourcePath":"/夸克/电影","targetPath":"/天翼/电影",
		"exts":"mp4,mkv","fileParallel":3,"threads":6,"triggerMode":"interval","intervalMinutes":15,
		"deleteSource":true,"cleanupDirs":true,"skipExistingCas":true,"externalGate":true,"enabled":false
	}`)
	if r.Code != http.StatusOK {
		t.Fatalf("create job = %d %s", r.Code, r.Body)
	}
	var resp map[string]any
	_ = json.Unmarshal([]byte(r.Body), &resp)
	id := int64(resp["id"].(float64))
	if j, _ := st.Job(id); j == nil || j.Kind != "quark" || j.FileParallel != 3 || j.Threads != 6 || !j.ExternalGate {
		t.Fatalf("stored job = %+v", j)
	}
	// Detail and list.
	if r := auth("GET", "/api/integration/v1/jobs/"+itoa(id), ""); r.Code != http.StatusOK || !strings.Contains(r.Body, "工作台创建") {
		t.Fatalf("get job = %d %s", r.Code, r.Body)
	}
	// Update.
	r = auth("PUT", "/api/integration/v1/jobs/"+itoa(id), `{
		"kind":"quark","name":"工作台改名","sourcePath":"/夸克/电影","targetPath":"/天翼/电影",
		"exts":"mp4","fileParallel":5,"threads":4,"triggerMode":"cron","cron":"0 */6 * * *","enabled":false
	}`)
	if r.Code != http.StatusOK {
		t.Fatalf("update job = %d %s", r.Code, r.Body)
	}
	if j, _ := st.Job(id); j == nil || j.Name != "工作台改名" || j.TriggerMode != "cron" || j.Cron != "0 */6 * * *" || j.FileParallel != 5 {
		t.Fatalf("updated job = %+v", j)
	}
	// Run mode validation and start (fails execution because no cookie but run is created).
	if r := auth("POST", "/api/integration/v1/jobs/"+itoa(id)+"/run", `{"mode":"bad"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("bad run mode = %d %s", r.Code, r.Body)
	}
	if r := auth("POST", "/api/integration/v1/jobs/"+itoa(id)+"/run", `{"mode":"run"}`); r.Code != http.StatusOK || !strings.Contains(r.Body, "runId") {
		t.Fatalf("run job = %d %s", r.Code, r.Body)
	}
	// Runs endpoint returns an array (eventually).
	r = auth("GET", "/api/integration/v1/jobs/"+itoa(id)+"/runs", "")
	if r.Code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(r.Body), "[") {
		t.Fatalf("job runs = %d %s", r.Code, r.Body)
	}
	// Browse without configured accounts is an explicit error, not a panic.
	if r := auth("GET", "/api/integration/v1/browse?cloud=quark&accountId=9999", ""); r.Code != http.StatusBadRequest || !strings.Contains(r.Body, "账号不存在") {
		t.Fatalf("browse missing account = %d %s", r.Code, r.Body)
	}
	// Delete.
	if r := auth("DELETE", "/api/integration/v1/jobs/"+itoa(id), ""); r.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
}

type httptestResponse struct {
	Code int
	Body string
}

func TestLegacySettingsSyncDefaultAccounts(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	rec, body := doJSON(t, handler, "PUT", "/api/settings", `{"quarkCookie":"__puus=legacy2","tianyiUsername":"13800001234","tianyiPassword":"pw"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d %v", rec.Code, body)
	}
	qs, _ := st.CloudAccounts("quark")
	if len(qs) != 1 || qs[0].Cookie != "__puus=legacy2" {
		t.Fatalf("quark default account not synced: %+v", qs)
	}
	ts, _ := st.CloudAccounts("tianyi")
	if len(ts) != 1 || ts[0].Username != "13800001234" || ts[0].Password != "pw" {
		t.Fatalf("tianyi default account not synced: %+v", ts)
	}
	// Changing legacy cookie again updates the same default row, not duplicates.
	doJSON(t, handler, "PUT", "/api/settings", `{"quarkCookie":"__puus=rotated"}`, ck)
	qs, _ = st.CloudAccounts("quark")
	if len(qs) != 1 || qs[0].Cookie != "__puus=rotated" {
		t.Fatalf("quark default not updated: %+v", qs)
	}
}
