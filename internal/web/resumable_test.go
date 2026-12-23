package web

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// 任务列表的 resumable 字段：只有「上一轮被停止」且「仍有本任务的检查点」
// 时才为 true —— 前端据此把主按钮从「立即运行」换成「续传」。
func TestJobListResumableFlag(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/jobs", `{
		"name":"续传标记","sourcePath":"/夸克/A","targetPath":"/189/x",
		"triggerMode":"interval","intervalMinutes":5,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))

	resumable := func() bool {
		t.Helper()
		req, _ := http.NewRequest("GET", "/api/jobs", nil)
		req.AddCookie(ck)
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, req)
		var jobs []map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &jobs); err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			if int64(j["id"].(float64)) == id {
				v, _ := j["resumable"].(bool)
				return v
			}
		}
		t.Fatalf("job %d missing from list", id)
		return false
	}

	// 没有运行记录时不可续传
	if resumable() {
		t.Fatal("no run yet: resumable must be false")
	}

	// 写入一条被手动停止的运行记录
	runID, err := st.CreateRun(id, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(runID, "canceled", 2, 0, 0, 0, 0, ""); err != nil {
		t.Fatal(err)
	}

	// 没有检查点：仍不可续传
	if resumable() {
		t.Fatal("canceled run without checkpoints: resumable must be false")
	}

	// 写一个属于该任务源目录的检查点
	dataDir := st.Dir()
	cpDir := filepath.Join(dataDir, "checkpoints")
	if err := os.MkdirAll(cpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := "/夸克/A/E01.mkv"
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", src, 1024, 1)))
	name := hex.EncodeToString(sum[:]) + ".json"
	cp := map[string]any{
		"src": src, "size": 1024, "mtime": 1,
		"uploadFileId": "UF1", "sliceSize": 512, "accepted": 1,
	}
	raw, _ := json.Marshal(cp)
	if err := os.WriteFile(filepath.Join(cpDir, name), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// 被停止 + 有检查点 → 可续传
	if !resumable() {
		t.Fatal("canceled run with checkpoints must be resumable")
	}

	// 成功完成的一轮不再显示续传
	run2, err := st.CreateRun(id, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(run2, "success", 2, 2, 0, 0, 0, ""); err != nil {
		t.Fatal(err)
	}
	if resumable() {
		t.Fatal("successful last run: resumable must be false")
	}
}
