package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
	"golang.org/x/crypto/bcrypt"
)

// newTestServer wires the full stack (store + engine + web) like main.go does.
func newTestServer(t *testing.T) (*Server, *store.Store, *logx.Hub) {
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
	hash, err := bcrypt.GenerateFromPassword([]byte("admin"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateConfig(func(c *store.Config) {
		c.AdminPasswordHash = string(hash)
		c.TempDir = tmp
	}); err != nil {
		t.Fatal(err)
	}
	engine := syncer.New(st, logs)
	t.Cleanup(func() {
		engine.ReloadScheduler() // rebuild empty: stops watchers
	})
	return New(st, logs, engine), st, logs
}

func doJSON(t *testing.T, handler http.Handler, method, path, body string, cookie *http.Cookie) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func loginCookie(t *testing.T, handler http.Handler) *http.Cookie {
	t.Helper()
	rec, _ := doJSON(t, handler, "POST", "/api/login", `{"password":"admin"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no session cookie")
	}
	return cookies[0]
}

// TestCreateJobsBothModes is the regression test for the nil-map panic that
// killed job creation when an interval-mode job was saved.
func TestCreateJobsBothModes(t *testing.T) {
	srv, st, logs := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"监控任务","sourcePath":"/测试","targetPath":"/test",
		"triggerMode":"interval","intervalMinutes":0,"enabled":true,
		"deleteSource":true,"skipExistingCas":true,"threads":3
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create watch job = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := body["id"]; !ok {
		t.Fatalf("watch job id missing: %v", body)
	}

	rec, body = doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"定时任务","sourcePath":"/测试2","targetPath":"/test2",
		"triggerMode":"cron","cron":"0 */6 * * *","enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create cron job = %d body=%s", rec.Code, rec.Body.String())
	}

	rec, body = doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"间隔任务","sourcePath":"/测试3","targetPath":"/test3",
		"triggerMode":"interval","intervalMinutes":30,"enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create interval job = %d body=%s", rec.Code, rec.Body.String())
	}

	jobs, err := st.Jobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	byName := map[string]store.Job{}
	for _, j := range jobs {
		byName[j.Name] = j
	}
	if w := byName["监控任务"]; w.TriggerMode != "interval" || w.IntervalMinutes != 0 {
		t.Fatalf("watch job = %+v", w)
	}
	if c := byName["定时任务"]; c.TriggerMode != "cron" || c.Cron != "0 */6 * * *" {
		t.Fatalf("cron job = %+v", c)
	}
	if i := byName["间隔任务"]; i.TriggerMode != "interval" || i.IntervalMinutes != 30 {
		t.Fatalf("interval job = %+v", i)
	}

	// The scheduler must have acknowledged the interval jobs in the logs.
	entries, _ := logs.Entries(0, 0, 500)
	joined := ""
	for _, e := range entries {
		joined += e.Message + "\n"
	}
	if !strings.Contains(joined, "不间断监控模式") {
		t.Fatalf("missing watch log, got:\n%s", joined)
	}
	if !strings.Contains(joined, "每 30 分钟") {
		t.Fatalf("missing interval log, got:\n%s", joined)
	}

	// The watch loop should start a run almost immediately (interval 0).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runs, _ := st.Runs(0, 10); len(runs) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("watch mode did not trigger any run")
}

// TestUpdateJobModeSwitch: editing a job must reschedule it without panics.
func TestUpdateJobModeSwitch(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"切换","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"cron","cron":"0 * * * *","enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))

	rec, _ = doJSON(t, handler, "PUT", "/api/jobs/"+itoa(id), `{
		"name":"切换","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":0,"enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d %s", rec.Code, rec.Body.String())
	}
	job, err := st.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	if job.TriggerMode != "interval" || job.IntervalMinutes != 0 {
		t.Fatalf("switch failed: %+v", job)
	}
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestUpdateRunningJobRejected: jobs must not be edited or deleted while a
// run is in flight (运行中不可编辑).
func TestUpdateRunningJobRejected(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"编辑保护","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))

	release := srv.engine.SimulateRunning(id)
	defer release()

	rec, _ = doJSON(t, handler, "PUT", "/api/jobs/"+itoa(id), `{
		"name":"改名","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":true
	}`, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("edit while running = %d, want 409", rec.Code)
	}
	rec, _ = doJSON(t, handler, "DELETE", "/api/jobs/"+itoa(id), ``, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete while running = %d, want 409", rec.Code)
	}

	release()
	rec, _ = doJSON(t, handler, "PUT", "/api/jobs/"+itoa(id), `{
		"name":"改名","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("edit after stop = %d %s", rec.Code, rec.Body.String())
	}
	job, _ := st.Job(id)
	if job.Name != "改名" {
		t.Fatalf("edit not applied: %+v", job)
	}
}

// TestRunJobModeValidation: run accepts run/resume modes only.
func TestRunJobModeValidation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"mode","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))

	rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/run", `{"mode":"weird"}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode = %d, want 400", rec.Code)
	}

	// resume mode runs and reports its mode back.
	rec, body = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/run", `{"mode":"resume"}`, ck)
	if rec.Code != http.StatusOK || body["mode"] != "resume" {
		t.Fatalf("resume run = %d %v", rec.Code, body)
	}
}

// TestDeleteJobRemovesPartials: deleting a job clears its resumable data.
func TestDeleteJobRemovesPartials(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"del","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))

	// Plant a resumable download for this job.
	tmpDir := srv.engine.TempDir()
	prefix := "dl-j" + itoa(id) + "-"
	part := filepath.Join(tmpDir, prefix+"f-1-1.part")
	if err := os.WriteFile(part, make([]byte, 10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part+".parts.json",
		[]byte(`{"size":10,"done":[[0,4]],"source":{"jobId":`+itoa(id)+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if sum := srv.engine.PartialSummary(id); sum.Files != 1 || sum.Bytes != 5 {
		t.Fatalf("partial summary = %+v", sum)
	}

	rec, _ = doJSON(t, handler, "DELETE", "/api/jobs/"+itoa(id), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
	if sum := srv.engine.PartialSummary(id); sum.Files != 0 {
		t.Fatalf("partials survive delete: %+v", sum)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatal("partial file not removed")
	}
}

// TestListEndpointsReturnArrays: empty collections must serialise as "[]",
// never "null" (null crashes the frontend with "目录不存在"-style false alarms).
func TestListEndpointsReturnArrays(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	req := httptest.NewRequest("GET", "/api/runs", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("runs = %q, want []", rec.Body.String())
	}

	// A finished run without items must also answer [].
	rec2, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"arr","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec2.Code != http.StatusOK {
		t.Fatalf("create = %d", rec2.Code)
	}
	id := int64(body["id"].(float64))
	rec3, body := doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/run", `{"mode":"resume"}`, ck)
	if rec3.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec3.Code, rec3.Body.String())
	}
	runID := int64(body["runId"].(float64))

	req2 := httptest.NewRequest("GET", "/api/runs/"+itoa(runID)+"/items", nil)
	req2.AddCookie(ck)
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req2)
	if strings.TrimSpace(rec4.Body.String()) != "[]" {
		t.Fatalf("items = %q, want []", rec4.Body.String())
	}
}

// TestSettingsDownloadConfig: the download tuning values round-trip through
// the web settings API and are clamped.
func TestSettingsDownloadConfig(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, _ := doJSON(t, handler, "PUT", "/api/settings", `{
		"downloadConcurrency": 999,
		"downloadPartMB": 64
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d %s", rec.Code, rec.Body.String())
	}
	cfg := st.Config()
	if cfg.DownloadConcurrency != 16 {
		t.Fatalf("concurrency not clamped: %d", cfg.DownloadConcurrency)
	}
	if cfg.DownloadPartMB != 64 {
		t.Fatalf("part = %d", cfg.DownloadPartMB)
	}

	req := httptest.NewRequest("GET", "/api/settings", nil)
	req.AddCookie(ck)
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	var got map[string]any
	_ = json.Unmarshal(out.Body.Bytes(), &got)
	if got["downloadConcurrency"] != float64(16) || got["downloadPartMB"] != float64(64) {
		t.Fatalf("settings readback = %v", got)
	}

	// Zero restores the defaults without error.
	doJSON(t, handler, "PUT", "/api/settings", `{"downloadConcurrency":0,"downloadPartMB":0}`, ck)
	cfg = st.Config()
	if cfg.DownloadConcurrency != 0 || cfg.DownloadPartMB != 0 {
		t.Fatalf("reset failed: %+v", cfg)
	}
}
