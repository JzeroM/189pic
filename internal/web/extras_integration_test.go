package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/store"
)

func integrationReq(t *testing.T, handler http.Handler, method, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestIntegrationForgetLogsAndSnapshots(t *testing.T) {
	srv, st, logs := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	_ = st.UpdateConfig(func(c *store.Config) { c.IntegrationToken = "tok" })

	// Create a job via local API.
	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"集成任务","sourcePath":"/src","targetPath":"/dst",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create job = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))

	// Reset records (forget) clears done entries and rejects while running.
	if err := st.MarkDone(id, "/src/a.mkv", "/dst/a.mkv.cas", 10, 1, "a.mkv.cas"); err != nil {
		t.Fatal(err)
	}
	release := srv.engine.SimulateRunning(id)
	if rec, _ := integrationReq(t, handler, "POST", "/api/integration/v1/jobs/"+itoa(id)+"/forget"); rec.Code != http.StatusConflict {
		t.Fatalf("forget running = %d", rec.Code)
	}
	release()
	rec, out := integrationReq(t, handler, "POST", "/api/integration/v1/jobs/"+itoa(id)+"/forget")
	if rec.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("forget = %d %v", rec.Code, out)
	}
	if done, _ := st.FindDone(id, "/src/a.mkv", "/dst/a.mkv.cas", 10, 1); done != nil {
		t.Fatal("forget must clear done records")
	}
	if rec, _ := integrationReq(t, handler, "POST", "/api/integration/v1/jobs/999999/forget"); rec.Code != http.StatusNotFound {
		t.Fatalf("forget missing = %d", rec.Code)
	}

	// Incremental logs.
	logs.Info(77, "first log line")
	rec, out = integrationReq(t, handler, "GET", "/api/integration/v1/logs?runId=77&since=0")
	if rec.Code != http.StatusOK || !strings.Contains(string(rec.Body.Bytes()), "first log line") {
		t.Fatalf("logs = %d %s", rec.Code, rec.Body.String())
	}
	last := int64(out["last"].(float64))
	logs.Warn(77, "second log line")
	rec, _ = integrationReq(t, handler, "GET", "/api/integration/v1/logs?runId=77&since="+itoa(last))
	if !strings.Contains(rec.Body.String(), "second log line") || strings.Contains(rec.Body.String(), "first log line") {
		t.Fatalf("incremental logs = %s", rec.Body.String())
	}

	// Snapshots list/detail/delete and survival after task deletion.
	job, _ := st.Job(id)
	snapID, err := st.SaveTransferSnapshot(&store.TransferSnapshot{
		JobID: id, JobName: job.Name, Trigger: "manual", Status: "success",
		StartedAt: 100, FinishedAt: 160, Total: 1, OK: 1, Bytes: 42,
		SnapshotJSON: `{"task":{"name":"集成任务"},"run":{"status":"success"},"files":[]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ = integrationReq(t, handler, "GET", "/api/integration/v1/snapshots")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "集成任务") {
		t.Fatalf("snapshots list = %d %s", rec.Code, rec.Body.String())
	}
	rec, out = integrationReq(t, handler, "GET", "/api/integration/v1/snapshots/"+itoa(snapID))
	if rec.Code != http.StatusOK || out["data"] == nil || out["jobName"] != "集成任务" {
		t.Fatalf("snapshot detail = %d %v", rec.Code, out)
	}
	// Delete the task; snapshot remains and is still readable.
	rec, _ = doJSON(t, handler, "DELETE", "/api/jobs/"+itoa(id), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete job = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = integrationReq(t, handler, "GET", "/api/integration/v1/snapshots")
	if !strings.Contains(rec.Body.String(), "集成任务") {
		t.Fatalf("snapshot lost after delete: %s", rec.Body.String())
	}
	rec, out = integrationReq(t, handler, "DELETE", "/api/integration/v1/snapshots/"+itoa(snapID))
	if rec.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("snapshot delete = %d %v", rec.Code, out)
	}
	if rec, _ := integrationReq(t, handler, "GET", "/api/integration/v1/snapshots/"+itoa(snapID)); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted snapshot detail = %d", rec.Code)
	}
	if rec, _ := integrationReq(t, handler, "DELETE", "/api/integration/v1/snapshots/"+itoa(snapID)); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing snapshot = %d", rec.Code)
	}
	// Batch delete snapshots.
	var batchIDs []int64
	for i := 0; i < 2; i++ {
		id, err := st.SaveTransferSnapshot(&store.TransferSnapshot{
			JobID: id, JobName: "批量任务", Trigger: "manual", Status: "success",
			StartedAt: 100, FinishedAt: 160, Total: 1, OK: 1, SnapshotJSON: `{}`,
		})
		if err != nil {
			t.Fatal(err)
		}
		batchIDs = append(batchIDs, id)
	}
	post := func(body string) (*httptest.ResponseRecorder, map[string]any) {
		req := httptest.NewRequest("POST", "/api/integration/v1/snapshots/batch-delete", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	rec, out = post(fmt.Sprintf(`{"ids":[%d,%d,%d,999999]}`, batchIDs[0], batchIDs[1], batchIDs[0]))
	if rec.Code != http.StatusOK || out["ok"] != true || out["deleted"].(float64) != 2 {
		t.Fatalf("batch delete = %d %v", rec.Code, out)
	}
	if rec, _ := integrationReq(t, handler, "GET", "/api/integration/v1/snapshots/"+itoa(batchIDs[0])); rec.Code != http.StatusNotFound {
		t.Fatalf("batch deleted snapshot still exists = %d", rec.Code)
	}
	if rec, _ := post(`{"ids":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty batch delete = %d %s", rec.Code, rec.Body.String())
	}
}

func TestJobResumableFlagFromResumableRunItems(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"可续传标记","sourcePath":"/src/r","targetPath":"/dst/r",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))
	runID, _ := st.CreateRun(id, "manual")
	itemID, _ := st.AddRunItem(runID, "a.mkv", "/src/r/a.mkv", "/dst/r/a.mkv.cas", 100)
	_ = st.UpdateRunItem(itemID, "resumable", 40, "任务已停止（可续传）", true)
	_ = st.FinishRun(runID, "canceled", 2, 0, 0, 0, 0, "")
	// No checkpoints exist, but resumable run items must still mark the job resumable.
	req := httptest.NewRequest("GET", "/api/jobs", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var jobs []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &jobs)
	found := false
	for _, j := range jobs {
		if int64(j["id"].(float64)) == id {
			found = true
			if j["resumable"] != true {
				t.Fatalf("local job resumable = %v, want true", j["resumable"])
			}
		}
	}
	if !found {
		t.Fatal("job missing")
	}
}
