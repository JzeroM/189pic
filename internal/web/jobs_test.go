package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	if err := st.UpdateConfig(func(c *store.Config) {
		c.AdminPasswordHash = string(hash)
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

// TestJobFileParallelField: the per-job parallel-file count defaults to 4,
// accepts any positive integer (no upper cap) and persists through edits.
func TestJobFileParallelField(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"并行","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))
	if j, _ := st.Job(id); j.FileParallel != 4 {
		t.Fatalf("default fileParallel = %d, want 4", j.FileParallel)
	}

	rec, _ = doJSON(t, handler, "PUT", "/api/jobs/"+itoa(id), `{
		"name":"并行","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false,"fileParallel":9
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d %s", rec.Code, rec.Body.String())
	}
	if j, _ := st.Job(id); j.FileParallel != 9 {
		t.Fatalf("custom fileParallel = %d, want 9", j.FileParallel)
	}

	// Invalid (0 / negative / blank) falls back to the default 4.
	rec, _ = doJSON(t, handler, "PUT", "/api/jobs/"+itoa(id), `{
		"name":"并行","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false,"fileParallel":0
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update 0 = %d", rec.Code)
	}
	if j, _ := st.Job(id); j.FileParallel != 4 {
		t.Fatalf("zero fileParallel = %d, want 4", j.FileParallel)
	}
}

// TestStopFileAPI: the per-file stop endpoint validates its input and only
// acts on a file that is actually running.
func TestStopFileAPI(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"停止","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))

	// Missing path is rejected.
	rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/stop", `{}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing path = %d, want 400", rec.Code)
	}

	// Unknown job is rejected.
	rec, _ = doJSON(t, handler, "POST", "/api/jobs/999999/files/stop", `{"path":"x.mkv"}`, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("unknown job = %d, want 409", rec.Code)
	}

	// A job that exists but is not running (or has no such running file) is
	// rejected without side effects.
	rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/stop", `{"path":"x.mkv"}`, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("not running = %d, want 409", rec.Code)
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

	// fresh 模式可用（无检查点时 cleared = 0）。启动会真正跑一轮（这里没有
	// 云盘客户端，execute 会很快以失败结束），等它退出再测下一种模式。
	rec, body = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/run", `{"mode":"fresh"}`, ck)
	if rec.Code != http.StatusOK || body["mode"] != "fresh" {
		t.Fatalf("fresh = %d %v", rec.Code, body)
	}
	if n, _ := body["cleared"].(float64); n != 0 {
		t.Fatalf("fresh cleared = %v, want 0", body["cleared"])
	}
	waitJobIdle(t, handler, ck, id)

	// run 模式可用。
	rec, body = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/run", `{"mode":"run"}`, ck)
	if rec.Code != http.StatusOK || body["mode"] != "run" {
		t.Fatalf("run = %d %v", rec.Code, body)
	}
	waitJobIdle(t, handler, ck, id)
}

// waitJobIdle blocks until the job is no longer running (a started run in a
// test environment finishes almost immediately: no cloud clients configured).
func waitJobIdle(t *testing.T, handler http.Handler, ck *http.Cookie, id int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", "/api/jobs", nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var jobs []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &jobs)
		running := false
		for _, j := range jobs {
			if int64(j["id"].(float64)) == id {
				running, _ = j["running"].(bool)
			}
		}
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %d still running after 5s", id)
}

// TestResumeFileAPI: the per-file resume endpoint mirrors the stop endpoint's
// validation (missing path → 400, unknown job → 409, not paused → 409).
func TestResumeFileAPI(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"续传","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))

	rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/resume", `{}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing path = %d, want 400", rec.Code)
	}
	rec, _ = doJSON(t, handler, "POST", "/api/jobs/999999/files/resume", `{"path":"x.mkv"}`, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("unknown job = %d, want 409", rec.Code)
	}
	rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/resume", `{"path":"x.mkv"}`, ck)
	if rec.Code != http.StatusConflict {
		t.Fatalf("not running = %d, want 409", rec.Code)
	}
}

func TestFailedFileActionAPIValidation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"失败队列","sourcePath":"/a","targetPath":"/b",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))
	for _, action := range []string{"retry", "abandon"} {
		rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/"+action, `{}`, ck)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s missing path = %d, want 400", action, rec.Code)
		}
		rec, _ = doJSON(t, handler, "POST", "/api/jobs/"+itoa(id)+"/files/"+action, `{"path":"x.mkv"}`, ck)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s not running = %d, want 409", action, rec.Code)
		}
	}
}

// TestSettingsExposeEveryKnob: every configurable value must be returned by
// GET /api/settings, otherwise the settings page silently resets it to 0 on
// the next save (the readConcurrency bug).
func TestSettingsExposeEveryKnob(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	req := httptest.NewRequest("GET", "/api/settings", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"integrationToken", "defaultExts", "casFormat"} {
		if _, ok := got[key]; !ok {
			t.Errorf("GET /api/settings is missing %q", key)
		}
	}
	for _, moved := range []string{"streamWindow", "memBudgetMB", "minFreeMemMB", "maxConn", "downLimitKbps", "upLimitKbps", "failCooldownMinutes", "readConcurrency", "fileParallel"} {
		if _, ok := got[moved]; ok {
			t.Errorf("transfer performance setting %q must move to node integration API", moved)
		}
	}
}

// TestSpeedTestNeedsAccounts: without configured clouds the probe fails
// fast with a clear message (and never hangs).
func TestSpeedTestNeedsAccounts(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	rec, _ := doJSON(t, handler, "POST", "/api/speedtest", `{}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("speedtest without accounts = %d, want 400", rec.Code)
	}
}

// TestNodeTransferSettingsIntegration: node-level transfer/performance tuning
// moved from /api/settings to the integration settings endpoint, with clamping.
func TestNodeTransferSettingsIntegration(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	_, tb := doJSON(t, handler, "POST", "/api/integration/token", ``, ck)
	token := tb["integrationToken"].(string)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := call("PUT", "/api/integration/v1/settings/transfer", `{
		"readConcurrency": 99, "streamWindow": 200, "failCooldownMinutes": 5000,
		"memBudgetMB": 999999, "minFreeMemMB": 128, "maxConn": 9999,
		"downLimitKbps": -5, "upLimitKbps": 1024
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put transfer settings = %d %s", rec.Code, rec.Body.String())
	}
	cfg := st.Config()
	if cfg.ReadConcurrency != 16 || cfg.StreamWindow != 64 || cfg.FailCooldownMinutes != 1440 ||
		cfg.MemBudgetMB != 16384 || cfg.MinFreeMemMB != 128 || cfg.MaxConn != 128 ||
		cfg.DownLimitKbps != 0 || cfg.UpLimitKbps != 1024 {
		t.Fatalf("not clamped: %+v", cfg)
	}
	rec = call("GET", "/api/integration/v1/settings/transfer", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"readConcurrency":16`) || !strings.Contains(rec.Body.String(), `"upLimitKbps":1024`) {
		t.Fatalf("get transfer settings = %d %s", rec.Code, rec.Body.String())
	}
	rec = call("PUT", "/api/integration/v1/settings/transfer", `{"readConcurrency":4,"streamWindow":6,"failCooldownMinutes":15,"memBudgetMB":512,"minFreeMemMB":64,"maxConn":24,"downLimitKbps":2048,"upLimitKbps":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put2 = %d %s", rec.Code, rec.Body.String())
	}
	cfg = st.Config()
	if cfg.ReadConcurrency != 4 || cfg.StreamWindow != 6 || cfg.FailCooldownMinutes != 15 ||
		cfg.MemBudgetMB != 512 || cfg.MinFreeMemMB != 64 || cfg.MaxConn != 24 ||
		cfg.DownLimitKbps != 2048 || cfg.UpLimitKbps != 0 {
		t.Fatalf("not persisted: %+v", cfg)
	}
	// Zero resets without error.
	if rec = call("PUT", "/api/integration/v1/settings/transfer", `{"readConcurrency":0,"streamWindow":0,"memBudgetMB":0,"minFreeMemMB":0,"maxConn":0,"failCooldownMinutes":0,"downLimitKbps":0,"upLimitKbps":0}`); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	cfg = st.Config()
	if cfg.ReadConcurrency != 0 || cfg.StreamWindow != 0 || cfg.MemBudgetMB != 0 || cfg.MaxConn != 0 {
		t.Fatalf("reset failed: %+v", cfg)
	}
}
