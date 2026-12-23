package web

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// 删除任务必须连带清理该任务的断点检查点，且不能误删其他任务（其他源目录）
// 的检查点。检查点保留在磁盘上过期前，同源目录的新任务可能误用旧进度，
// 所以删除时就要清掉。
func TestDeleteJobClearsCheckpoints(t *testing.T) {
	srv, st, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	createJob := func(name, src string) int64 {
		t.Helper()
		rec, body := doJSON(t, handler, "POST", "/api/jobs", fmt.Sprintf(`{
			"name":%q,"sourcePath":%q,"targetPath":"/189/x",
			"triggerMode":"interval","intervalMinutes":5,"enabled":false
		}`, name, src), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("create %s = %d", name, rec.Code)
		}
		return int64(body["id"].(float64))
	}
	idA := createJob("删A", "/夸克/A")
	idB := createJob("删B", "/夸克/B")

	// 为两个任务各写一个检查点。
	cpDir := filepath.Join(st.Dir(), "checkpoints")
	if err := os.MkdirAll(cpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCP := func(src string) string {
		t.Helper()
		sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", src, 1024, 1)))
		p := filepath.Join(cpDir, hex.EncodeToString(sum[:])+".json")
		raw, _ := json.Marshal(map[string]any{
			"src": src, "size": 1024, "mtime": 1,
			"uploadFileId": "UF1", "sliceSize": 512, "accepted": 1,
		})
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cpA := writeCP("/夸克/A/E01.mkv")
	cpB := writeCP("/夸克/B/E01.mkv")

	rec, _ := doJSON(t, handler, "DELETE", "/api/jobs/"+itoa(idA), "", ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}

	if _, err := os.Stat(cpA); !os.IsNotExist(err) {
		t.Fatalf("deleted job's checkpoint still exists: %v", err)
	}
	if _, err := os.Stat(cpB); err != nil {
		t.Fatalf("other job's checkpoint was removed: %v", err)
	}
	// idB 仍然存在。
	if _, err := st.Job(idB); err != nil {
		t.Fatalf("other job missing: %v", err)
	}
}
