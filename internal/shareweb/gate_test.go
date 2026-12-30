package shareweb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

type fakeGateNode struct {
	mu           sync.Mutex
	jobs         []map[string]any
	casByPath    map[string]int
	videosByPath map[string]int
	cleanupBody  map[string]any
	cleanupCalls int
	block        bool
}

func newFakeGateNode(t *testing.T, jobs []map[string]any) (*fakeGateNode, *httptest.Server) {
	t.Helper()
	f := &fakeGateNode{jobs: jobs, casByPath: map[string]int{}, videosByPath: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/integration/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, `{"error":"bad token"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		raw, _ := json.Marshal(f.jobs)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("/api/integration/v1/jobs/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/gate-progress"):
			sp := r.URL.Query().Get("sourcePath")
			exp := 0
			_, _ = fmt.Sscan(r.URL.Query().Get("expectedEpisodes"), &exp)
			f.mu.Lock()
			done := f.casByPath[sp]
			videos := exp
			if v := f.videosByPath[sp]; v > 0 {
				videos = v
			}
			f.mu.Unlock()
			missing := videos - done
			if missing < 0 {
				missing = 0
			}
			out := map[string]any{"exists": true, "videos": videos, "casDone": done, "casMissing": missing, "ready": videos > 0 && done >= videos}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasSuffix(r.URL.Path, "/cleanup-source"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.cleanupBody = body
			f.cleanupCalls++
			blocked := f.block
			f.mu.Unlock()
			if blocked {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "blocked": true, "error": "门控校验未通过：已完成 CAS 1 / 总集数 2"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "deletedFiles": 2, "deletedDirs": 1})
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func seedGateShare(t *testing.T, st *store.Store, savePath string, maxDays int, seasons []store.TmdbSeason, saved []store.ShareSaved) int64 {
	t.Helper()
	id, err := st.SaveShareTask(&store.ShareTask{
		Name: "追更任务", ShareURL: "https://pan.quark.cn/s/abc", SavePath: savePath,
		Extensions: "mkv,mp4", IntervalMinutes: 30, Enabled: false, MaxUpdateDays: maxDays,
		TmdbID: 66732, TmdbMediaType: "tv", TmdbTitle: "怪奇物语", TmdbSeasons: seasons,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range saved {
		r.TaskID = id
		if r.SavedAt == 0 {
			r.SavedAt = time.Now().Unix() - 60
		}
		if err := st.AddShareSaved(r); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func fetchGateStatus(t *testing.T, h http.Handler, ck *http.Cookie, id int64) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/shares/gate-status", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gate-status = %d %s", rec.Code, rec.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode gate-status: %v %s", err, rec.Body.String())
	}
	for _, item := range list {
		if int64(item["id"].(float64)) == id {
			return item
		}
	}
	t.Fatalf("gate-status missing task %d: %s", id, rec.Body.String())
	return nil
}

func TestGateAutoMatchCASProgressAndPerSeasonCleanup(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 10, "name": "门控任务", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
		{"id": 11, "name": "普通任务", "kind": "quark", "sourcePath": "/cas", "externalGate": false, "deleteSource": true},
		{"id": 12, "name": "其他目录", "kind": "quark", "sourcePath": "/other", "externalGate": true, "deleteSource": true},
	})
	ctrl.casByPath["/cas/怪奇物语/season 1"] = 1
	n := &store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}
	if _, err := st.SaveTransferNode(n); err != nil {
		t.Fatal(err)
	}
	shareID := seedGateShare(t, st, "/cas/怪奇物语/season 1", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}},
		[]store.ShareSaved{
			{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/怪奇物语/season 1/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1},
			{SrcFID: "F2", SrcPath: "/E02.mkv", DstPath: "/cas/怪奇物语/season 1/E02.mkv", FileName: "E02.mkv", SavedName: "E02.mkv", Size: 10, Season: 1, Episode: 2},
		})
	// Fetch shares (local data) and gate status separately.
	req := httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 {
		t.Fatalf("shares = %s", rec.Body.String())
	}
	task := list[0]
	if task["lastUpdateAt"].(float64) <= 0 {
		t.Fatalf("lastUpdateAt missing: %v", task["lastUpdateAt"])
	}
	status := fetchGateStatus(t, handler, ck, shareID)
	if status["gateMatched"] != true || status["casHave"].(float64) != 1 || status["casTotal"].(float64) != 2 || status["casComplete"] != false {
		t.Fatalf("gate status = %v", status)
	}
	if !strings.Contains(fmt.Sprint(status["matchedJobs"]), "门控任务") || strings.Contains(fmt.Sprint(status["matchedJobs"]), "普通任务") {
		t.Fatalf("matched jobs = %v", status["matchedJobs"])
	}
	// Complete season and reconcile -> cleanup task created and executed.
	ctrl.casByPath["/cas/怪奇物语/season 1"] = 2
	_, _ = st.AddFollowSnapshot(shareID, "追更任务", "auto", fmt.Sprintf(`{"taskId":%d,"taskName":"追更任务","cleanupStatus":"reported"}`, shareID))
	srv.reconcileShareCleanups(shareID, false)
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 {
		t.Fatalf("cleanup tasks = %+v", tasks)
	}
	tk := tasks[0]
	if tk.JobID != 10 || tk.Season != 1 || tk.SourcePath != "/cas/怪奇物语/season 1" || tk.ExpectedEpisodes != 2 || tk.Force || tk.Status != "success" || tk.DeletedFiles != 2 || tk.DeletedDirs != 1 {
		t.Fatalf("cleanup task = %+v", tk)
	}
	ctrl.mu.Lock()
	body := ctrl.cleanupBody
	ctrl.mu.Unlock()
	if body["force"] != false || body["expectedEpisodes"].(float64) != 2 || body["sourcePath"] != "/cas/怪奇物语/season 1" {
		t.Fatalf("cleanup request = %+v", body)
	}
	// After success the gate-matched follow task is auto-archived and hidden
	// from the active list, while its snapshot and cleanup logs are preserved.
	req = httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Fatalf("archived task should leave active share list: %v", list)
	}
	archivedTask, _ := st.ShareTask(shareID)
	if archivedTask == nil || archivedTask.ArchivedAt == 0 {
		t.Fatalf("task not archived: %+v", archivedTask)
	}
	req = httptest.NewRequest("GET", "/api/snapshots", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshots = %d %s", rec.Code, rec.Body.String())
	}
	var snaps []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snaps); err != nil || len(snaps) != 1 {
		t.Fatalf("archive snapshots = %v err=%v", snaps, err)
	}
	snapData, _ := snaps[0]["data"].(map[string]any)
	if int64(snaps[0]["taskId"].(float64)) != shareID || snapData["cleanupStatus"] != "success" ||
		snapData["cleanupDeletedFiles"].(float64) != 2 || snapData["cleanupDeletedDirs"].(float64) != 1 {
		t.Fatalf("archive snapshot data = %v", snaps[0])
	}
	tasks, _ = st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 || tasks[0].Status != "success" {
		t.Fatalf("cleanup logs must be retained after archive: %+v", tasks)
	}
	// Archived tasks are no longer reconciled even if new saved records exist.
	if err := st.AddShareSaved(store.ShareSaved{
		TaskID: shareID, SrcFID: "F3", SrcPath: "/E03.mkv", DstPath: "/cas/怪奇物语/season 1/E03.mkv",
		FileName: "E03.mkv", SavedName: "E03.mkv", Size: 10, Season: 1, Episode: 3, SavedAt: time.Now().Unix() + 100,
	}); err != nil {
		t.Fatal(err)
	}
	srv.reconcileShareCleanups(shareID, false)
	ctrl.mu.Lock()
	calls := ctrl.cleanupCalls
	ctrl.mu.Unlock()
	if calls != 1 {
		t.Fatalf("archived task should not trigger more cleanup: calls=%d", calls)
	}
}

func TestGateCASCompleteCleanupIgnoresSavedProgressAndArchives(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 10, "name": "门控任务", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
	})
	ctrl.casByPath["/cas/show/Season 01"] = 2
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Only episode 1 is saved locally (progress 1/2), but gate CAS progress is 100%.
	shareID := seedGateShare(t, st, "/cas/show/Season 01", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}},
		[]store.ShareSaved{{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/Season 01/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1}})
	srv.reconcileShareCleanups(shareID, false)
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 {
		t.Fatalf("cleanup tasks = %+v", tasks)
	}
	tk := tasks[0]
	if tk.Status != "success" || tk.ExpectedEpisodes != 2 || tk.Force || tk.DeletedFiles != 2 || tk.DeletedDirs != 1 {
		t.Fatalf("cleanup task = %+v", tk)
	}
	ctrl.mu.Lock()
	body := ctrl.cleanupBody
	ctrl.mu.Unlock()
	if body["force"] != false || body["expectedEpisodes"].(float64) != 2 {
		t.Fatalf("cleanup body = %+v", body)
	}
	archived, _ := st.ShareTask(shareID)
	if archived == nil || archived.ArchivedAt == 0 {
		t.Fatalf("task should be auto-archived after cleanup success: %+v", archived)
	}
	req := httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var active []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &active)
	if len(active) != 0 {
		t.Fatalf("archived task still in active list: %v", active)
	}
	req = httptest.NewRequest("GET", "/api/snapshots", nil)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var snaps []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snaps); err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots = %v err=%v", snaps, err)
	}
	data, _ := snaps[0]["data"].(map[string]any)
	prog, _ := data["progress"].(map[string]any)
	if data["cleanupStatus"] != "success" || data["cleanupDeletedFiles"].(float64) != 2 || data["cleanupDeletedDirs"].(float64) != 1 || prog["complete"] != false {
		t.Fatalf("archive snapshot = %v", snaps[0])
	}
}

func TestGateMovieAndFilesAutoCleanupArchive(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mediaType string
		savePath  string
		srcPath   string
		dstPath   string
		videos    int
		casDone   int
		expected  int
	}{
		{name: "movie", mediaType: "movie", savePath: "/movies/Test (2024)", srcPath: "/Test.mkv", dstPath: "/movies/Test (2024)/Test.mkv", videos: 1, casDone: 1, expected: 1},
		{name: "files", mediaType: "", savePath: "/files/show", srcPath: "/E01.mkv", dstPath: "/files/show/E01.mkv", videos: 2, casDone: 2, expected: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, st, _, _ := newTestShareServer(t)
			ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
				{"id": 21, "name": "门控任务", "kind": "quark", "sourcePath": "/" + strings.Split(strings.TrimPrefix(tc.savePath, "/"), "/")[0], "externalGate": true, "deleteSource": true},
			})
			ctrl.casByPath[tc.savePath] = tc.casDone
			ctrl.videosByPath[tc.savePath] = tc.videos
			if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
				t.Fatal(err)
			}
			shareID, err := st.SaveShareTask(&store.ShareTask{
				Name: "追更任务", ShareURL: "https://pan.quark.cn/s/abc", SavePath: tc.savePath,
				Extensions: "mkv", IntervalMinutes: 30, Enabled: false, MaxUpdateDays: 7,
				TmdbID: 100, TmdbMediaType: tc.mediaType, TmdbTitle: "测试",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.AddShareSaved(store.ShareSaved{
				TaskID: shareID, SrcFID: "F1", SrcPath: tc.srcPath, DstPath: tc.dstPath,
				FileName: "Test.mkv", SavedName: "Test.mkv", Size: 10,
			}); err != nil {
				t.Fatal(err)
			}
			srv.reconcileShareCleanups(shareID, false)
			tasks, _ := st.SourceCleanupTasksForShare(shareID)
			if len(tasks) != 1 || tasks[0].Status != "success" || tasks[0].ExpectedEpisodes != tc.expected || tasks[0].Season != 0 {
				t.Fatalf("cleanup tasks = %+v", tasks)
			}
			task, _ := st.ShareTask(shareID)
			if task == nil || task.ArchivedAt == 0 {
				t.Fatalf("task not archived: %+v", task)
			}
		})
	}
}

func TestGateBlockedCleanupDoesNotArchive(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 31, "name": "门控任务", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
	})
	ctrl.block = true
	ctrl.casByPath["/cas/show"] = 1
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	shareID := seedGateShare(t, st, "/cas/show", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 1}},
		[]store.ShareSaved{{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1}})
	srv.reconcileShareCleanups(shareID, false)
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 || tasks[0].Status != "blocked" {
		t.Fatalf("cleanup tasks = %+v", tasks)
	}
	task, _ := st.ShareTask(shareID)
	if task == nil || task.ArchivedAt != 0 {
		t.Fatalf("blocked cleanup must not archive task: %+v", task)
	}
	req := httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0]["cleanupStatus"] != "blocked" || list[0]["cleanupError"] == "" {
		t.Fatalf("active card after blocked cleanup = %v", list)
	}
}

func TestGateRunningCleanupRecoveryRetriesAndArchives(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 41, "name": "门控任务", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
	})
	ctrl.casByPath["/cas/show"] = 1
	nodeID, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	shareID := seedGateShare(t, st, "/cas/show", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 1}},
		[]store.ShareSaved{{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1}})
	taskID, err := st.EnsureSourceCleanupTask(&store.SourceCleanupTask{
		ShareTaskID: shareID, NodeID: nodeID, JobID: 41, JobName: "门控任务", Season: 1,
		SourcePath: "/cas/show", ExpectedEpisodes: 1,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSourceCleanupTaskRunning(taskID); err != nil {
		t.Fatal(err)
	}
	// Simulate workbench restart: startup recovery turns running back to pending.
	recovered, err := st.RecoverStaleSourceCleanupTasks(0, "上次清理中断，已自动恢复重试")
	if err != nil || recovered != 1 {
		t.Fatalf("recovered = %d err=%v", recovered, err)
	}
	cur, _ := st.SourceCleanupTask(taskID)
	if cur == nil || cur.Status != "pending" || !strings.Contains(cur.Error, "恢复重试") {
		t.Fatalf("recovered task = %+v", cur)
	}
	srv.reconcileShareCleanups(shareID, false)
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 || tasks[0].Status != "success" || tasks[0].DeletedFiles != 2 {
		t.Fatalf("retried cleanup task = %+v", tasks)
	}
	task, _ := st.ShareTask(shareID)
	if task == nil || task.ArchivedAt == 0 {
		t.Fatalf("task should archive after recovered cleanup success: %+v", task)
	}
	req := httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Fatalf("archived recovered task still active: %v", list)
	}
}

func TestNewServerRecoversInterruptedRunningCleanup(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	shareID, err := st.SaveShareTask(&store.ShareTask{Name: "追更", ShareURL: "https://pan.quark.cn/s/x", SavePath: "/cas/show", IntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := st.EnsureSourceCleanupTask(&store.SourceCleanupTask{
		ShareTaskID: shareID, NodeID: 1, JobID: 2, JobName: "j", Season: 1, SourcePath: "/cas/show", ExpectedEpisodes: 2,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSourceCleanupTaskRunning(taskID); err != nil {
		t.Fatal(err)
	}
	logs, err := logx.New(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logs.Close)
	srv := New(st, logs)
	if srv == nil {
		t.Fatal("server not created")
	}
	task, _ := st.SourceCleanupTask(taskID)
	if task == nil || task.Status != "pending" || !strings.Contains(task.Error, "恢复重试") {
		t.Fatalf("startup did not recover running cleanup: %+v", task)
	}
}

func TestGateOrdinaryFollowTaskNotAutoArchived(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 51, "name": "普通任务", "kind": "quark", "sourcePath": "/cas", "externalGate": false, "deleteSource": true},
	})
	ctrl.casByPath["/cas/show"] = 1
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	shareID := seedGateShare(t, st, "/cas/show", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 1}},
		[]store.ShareSaved{{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1}})
	srv.reconcileShareCleanups(shareID, false)
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 0 {
		t.Fatalf("non-gate task should not create cleanup tasks: %+v", tasks)
	}
	task, _ := st.ShareTask(shareID)
	if task == nil || task.ArchivedAt != 0 {
		t.Fatalf("ordinary follow task must stay active: %+v", task)
	}
	req := httptest.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || int64(list[0]["id"].(float64)) != shareID {
		t.Fatalf("ordinary follow card should remain: %v", list)
	}
}

func TestGateManualForceCleanupSkipsEpisodeValidation(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 20, "name": "门控任务", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
	})
	n := &store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}
	if _, err := st.SaveTransferNode(n); err != nil {
		t.Fatal(err)
	}
	_ = srv
	shareID := seedGateShare(t, st, "/cas/怪奇物语", 7,
		[]store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 8}},
		[]store.ShareSaved{{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/怪奇物语/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1}})
	rec, _ := doJSONTest(t, handler, "POST", fmt.Sprintf("/api/shares/%d/complete", shareID), `{"complete":true}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		tasks, _ := st.SourceCleanupTasksForShare(shareID)
		for _, tk := range tasks {
			if tk.Force && tk.Status == "success" {
				if tk.Season != 0 || tk.SourcePath != "/cas/怪奇物语" || tk.ExpectedEpisodes != 0 {
					t.Fatalf("manual task = %+v", tk)
				}
				ctrl.mu.Lock()
				body := ctrl.cleanupBody
				ctrl.mu.Unlock()
				if body["force"] != true {
					t.Fatalf("manual request = %+v", body)
				}
				// Share task must not be auto-deleted after cleanup.
				if _, err := st.ShareTask(shareID); err != nil {
					t.Fatal("share task config must remain after cleanup")
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("manual cleanup not executed: %+v", tasks)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGateDeleteAndReopenCancelPendingCleanupButKeepLogs(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	_ = srv
	shareID := seedGateShare(t, st, "/cas/show", 7, nil, nil)
	task := &store.SourceCleanupTask{ShareTaskID: shareID, NodeID: 1, JobID: 1, JobName: "j", Season: 1, SourcePath: "/cas/show", ExpectedEpisodes: 8}
	if _, err := st.EnsureSourceCleanupTask(task, false); err != nil {
		t.Fatal(err)
	}
	rec, _ := doJSONTest(t, handler, "POST", fmt.Sprintf("/api/shares/%d/complete", shareID), `{"complete":false}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen = %d %s", rec.Code, rec.Body.String())
	}
	tasks, _ := st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 1 || tasks[0].Status != "cancelled" {
		t.Fatalf("reopen tasks = %+v", tasks)
	}
	// Add a saved record, create a fresh pending task then delete the share task.
	if err := st.AddShareSaved(store.ShareSaved{TaskID: shareID, SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10}); err != nil {
		t.Fatal(err)
	}
	task2 := &store.SourceCleanupTask{ShareTaskID: shareID, NodeID: 1, JobID: 1, JobName: "j", Season: 2, SourcePath: "/cas/show/s2", ExpectedEpisodes: 8}
	if _, err := st.EnsureSourceCleanupTask(task2, false); err != nil {
		t.Fatal(err)
	}
	waitShareIdle(t, handler, ck, shareID)
	rec, _ = doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/shares/%d", shareID), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := st.ShareTask(shareID); err == nil {
		t.Fatal("share config should be deleted")
	}
	tasks, _ = st.SourceCleanupTasksForShare(shareID)
	if len(tasks) != 2 {
		t.Fatalf("cleanup logs must be retained: %+v", tasks)
	}
	for _, tk := range tasks {
		if tk.Status != "cancelled" {
			t.Fatalf("pending task should be cancelled on delete: %+v", tk)
		}
	}
	if n, _ := st.ShareSavedCount(shareID); n != 1 {
		t.Fatalf("saved records retained = %d", n)
	}
}

func TestGateOfflineCleanupRetriesWhenNodeRecovers(t *testing.T) {
	srv, st, _, _ := newTestShareServer(t)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	n := &store.TransferNode{Name: "离线节点", URL: deadURL, Token: "tok", Enabled: true}
	nodeID, _ := st.SaveTransferNode(n)
	shareID := seedGateShare(t, st, "/cas/show", 7, nil, nil)
	task := &store.SourceCleanupTask{ShareTaskID: shareID, NodeID: nodeID, JobID: 5, JobName: "j", Season: 1, SourcePath: "/cas/show/s1", ExpectedEpisodes: 2}
	taskID, _ := st.EnsureSourceCleanupTask(task, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.processCleanupTasks(ctx, shareID)
	got, _ := st.SourceCleanupTask(taskID)
	if got == nil || got.Status != "pending" || got.Attempts != 1 || !strings.Contains(got.Error, "节点离线") {
		t.Fatalf("offline task = %+v", got)
	}
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{})
	_ = ctrl
	stored, _ := st.TransferNode(nodeID)
	stored.URL = ctrlSrv.URL
	if _, err := st.SaveTransferNode(stored); err != nil {
		t.Fatal(err)
	}
	srv.processCleanupTasks(ctx, shareID)
	got, _ = st.SourceCleanupTask(taskID)
	if got == nil || got.Status != "success" || got.DeletedFiles != 2 || got.DeletedDirs != 1 || got.Attempts != 2 {
		t.Fatalf("recovered task = %+v", got)
	}
}

func TestShareUpdateLinkResetsInvalidAndPersistsMaxDays(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	old := time.Now().Add(-10 * 24 * time.Hour).Unix()
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "换链接", ShareURL: "https://pan.quark.cn/s/old", SavePath: "/cas/show",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: false, MaxUpdateDays: 7, LastNewAt: old,
		LinkInvalid: true, LinkInvalidReason: "分享链接已过期或失效", LinkInvalidAt: old,
	})
	rec, body := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/shares/%d", id), `{
		"name":"换链接","shareUrl":"https://pan.quark.cn/s/new","savePath":"/cas/show","extensions":"mp4",
		"intervalMinutes":30,"enabled":false,"maxUpdateDays":5
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d %v", rec.Code, body)
	}
	task, _ := st.ShareTask(id)
	if task.LinkInvalid || task.LinkInvalidReason != "" || task.LinkInvalidAt != 0 {
		t.Fatalf("invalid state not cleared: %+v", task)
	}
	if task.MaxUpdateDays != 5 || task.LastNewAt <= old || task.ShareURL != "https://pan.quark.cn/s/new" {
		t.Fatalf("updated task = %+v", task)
	}
}

func TestGateStatusFallsBackToSavePathWithoutSavedRecords(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 30, "name": "门控", "kind": "quark", "sourcePath": "/cas", "externalGate": true, "deleteSource": true},
	})
	ctrl.casByPath["/cas/show"] = 2
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	id := seedGateShare(t, st, "/cas/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	status := fetchGateStatus(t, handler, ck, id)
	if status["gateMatched"] != true || status["casHave"].(float64) != 2 || status["casTotal"].(float64) != 2 || status["casComplete"] != true {
		t.Fatalf("fallback gate status = %v", status)
	}
}

func TestGateStatusTransferringOnlyForMatchedGateJobs(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	ctrl, ctrlSrv := newFakeGateNode(t, []map[string]any{
		{"id": 41, "name": "门控运行中", "kind": "quark", "sourcePath": "/gate", "externalGate": true, "deleteSource": true,
			"running": true, "live": map[string]any{"files": []map[string]any{{"status": "success", "path": "show/E00.mkv"}, {"status": "running", "path": "show/E01.mkv"}}}},
		{"id": 42, "name": "普通运行中", "kind": "quark", "sourcePath": "/ordinary", "externalGate": false, "deleteSource": true,
			"running": true, "live": map[string]any{"files": []map[string]any{{"status": "running", "path": "show/E01.mkv"}}}},
	})
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: ctrlSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	gateID := seedGateShare(t, st, "/gate/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	otherGateID := seedGateShare(t, st, "/gate/other", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	ordinaryID := seedGateShare(t, st, "/ordinary/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	if got := fetchGateStatus(t, handler, ck, gateID); got["transferring"] != true || got["gateMatched"] != true {
		t.Fatalf("gate task transferring = %v", got)
	}
	if got := fetchGateStatus(t, handler, ck, otherGateID); got["transferring"] != false || got["gateMatched"] != true {
		t.Fatalf("other show under same gate job must not show transferring: %v", got)
	}
	if got := fetchGateStatus(t, handler, ck, ordinaryID); got["transferring"] != false || got["gateMatched"] != false {
		t.Fatalf("ordinary task must not show transferring: %v", got)
	}

	// A matched gate job with only queued/success files is not transferring.
	ctrl.mu.Lock()
	ctrl.jobs[0]["live"] = map[string]any{"files": []map[string]any{{"status": "queued", "path": "show/E01.mkv"}, {"status": "success", "path": "show/E00.mkv"}}}
	ctrl.mu.Unlock()
	// Invalidate the short job/progress cache to pick up the changed live state.
	srv.invalidateGateCache()
	if got := fetchGateStatus(t, handler, ck, gateID); got["transferring"] != false {
		t.Fatalf("queued gate task transferring = %v", got)
	}
}

func TestSharesLocalFastAndGateStatusCached(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	var jobsCalls, progressCalls int
	var mu sync.Mutex
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/gate-progress") {
			progressCalls++
		} else if r.URL.Path == "/api/integration/v1/jobs" {
			jobsCalls++
		}
		mu.Unlock()
		switch {
		case r.URL.Path == "/api/integration/v1/jobs":
			fmt.Fprint(w, `[{"id":50,"name":"门控","kind":"quark","sourcePath":"/cas","externalGate":true,"deleteSource":true,"running":true,"live":{"files":[{"status":"running"}]}}]`)
		case strings.HasSuffix(r.URL.Path, "/gate-progress"):
			fmt.Fprint(w, `{"exists":true,"videos":2,"casDone":1,"casMissing":1,"ready":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(nodeSrv.Close)
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: nodeSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	id := seedGateShare(t, st, "/cas/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, []store.ShareSaved{
		{SrcFID: "F1", SrcPath: "/E01.mkv", DstPath: "/cas/show/E01.mkv", FileName: "E01.mkv", SavedName: "E01.mkv", Size: 10, Season: 1, Episode: 1},
	})
	start := time.Now()
	rec, _ := doJSONTest(t, handler, "GET", "/api/shares", ``, ck)
	if rec.Code != http.StatusOK || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("local shares should be fast, took %v code=%d", time.Since(start), rec.Code)
	}
	mu.Lock()
	if jobsCalls != 0 || progressCalls != 0 {
		mu.Unlock()
		t.Fatalf("local shares must not call nodes: jobs=%d progress=%d", jobsCalls, progressCalls)
	}
	mu.Unlock()
	// First status request populates cache; second serves from cache.
	_ = fetchGateStatus(t, handler, ck, id)
	_ = fetchGateStatus(t, handler, ck, id)
	mu.Lock()
	jc, pc := jobsCalls, progressCalls
	mu.Unlock()
	if jc != 1 || pc != 1 {
		t.Fatalf("expected cached remote calls jobs=1 progress=1, got jobs=%d progress=%d", jc, pc)
	}
	// Reset action invalidates cached progress and status refreshes.
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/shares/%d/reset", id), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset = %d", rec.Code)
	}
	_ = fetchGateStatus(t, handler, ck, id)
	mu.Lock()
	pc2 := progressCalls
	mu.Unlock()
	if pc2 != pc+1 {
		t.Fatalf("reset should invalidate gate progress cache: progress calls %d -> %d", pc, pc2)
	}
	_ = srv
}

func TestSharesLocalDoesNotBlockOnSlowNode(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	gate := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(gate); slow.Close() })
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "慢节点", URL: slow.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedGateShare(t, st, "/cas/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	start := time.Now()
	rec, _ := doJSONTest(t, handler, "GET", "/api/shares", ``, ck)
	if rec.Code != http.StatusOK || time.Since(start) > 400*time.Millisecond {
		t.Fatalf("local shares blocked on slow node: code=%d took=%v", rec.Code, time.Since(start))
	}
}

func TestGateStatusBoundedWhenNodeHangs(t *testing.T) {
	oldNodeTimeout := gateNodeTimeout
	gateNodeTimeout = 80 * time.Millisecond
	defer func() { gateNodeTimeout = oldNodeTimeout }()
	_, st, handler, ck := newTestShareServer(t)
	gate := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(gate); slow.Close() })
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "挂起节点", URL: slow.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedGateShare(t, st, "/cas/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)
	start := time.Now()
	rec, _ := doJSONTest(t, handler, "GET", "/api/shares/gate-status", ``, ck)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK || elapsed > 3*time.Second {
		t.Fatalf("gate-status should be bounded by short timeout: code=%d elapsed=%v body=%s", rec.Code, elapsed, rec.Body.String())
	}
}

func TestGateStatusToleratesSlowProgressAndKeepsStaleOnTimeout(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	var mu sync.Mutex
	mode := "ok"
	progressCalls := 0
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/integration/v1/jobs":
			fmt.Fprint(w, `[{"id":60,"name":"门控","kind":"quark","sourcePath":"/cas","externalGate":true,"deleteSource":true}]`)
		case strings.HasSuffix(r.URL.Path, "/gate-progress"):
			mu.Lock()
			progressCalls++
			m := mode
			mu.Unlock()
			if m == "slow" {
				time.Sleep(1700 * time.Millisecond)
			}
			if m == "hang" {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
			fmt.Fprint(w, `{"exists":true,"videos":2,"casDone":1,"casMissing":1,"ready":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(nodeSrv.Close)
	if _, err := st.SaveTransferNode(&store.TransferNode{Name: "节点A", URL: nodeSrv.URL, Token: "tok", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	id := seedGateShare(t, st, "/cas/show", 7, []store.TmdbSeason{{SeasonNumber: 1, EpisodeCount: 2}}, nil)

	// 1.7s progress exceeds the old 1.5s timeout but must still populate CAS.
	mu.Lock()
	mode = "slow"
	mu.Unlock()
	if got := fetchGateStatus(t, handler, ck, id); got["casHave"].(float64) != 1 {
		t.Fatalf("slow progress must not be zeroed: %v", got)
	}

	// Force cache expiry and hang the node: the previous successful value
	// must be served as stale rather than flashing 0.
	oldTimeout, oldTTL := gateProgressTimeout, gateProgressTTL
	gateProgressTimeout = 80 * time.Millisecond
	gateProgressTTL = 20 * time.Millisecond
	defer func() { gateProgressTimeout, gateProgressTTL = oldTimeout, oldTTL }()
	srv.invalidateGateProgressCache()
	mu.Lock()
	mode = "ok"
	mu.Unlock()
	if got := fetchGateStatus(t, handler, ck, id); got["casHave"].(float64) != 1 {
		t.Fatalf("prime cache: %v", got)
	}
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	mode = "hang"
	mu.Unlock()
	if got := fetchGateStatus(t, handler, ck, id); got["casHave"].(float64) != 1 {
		t.Fatalf("timeout should keep stale CAS progress: %v", got)
	}

	// With no stale entry, a timeout must not be cached: the immediate next
	// request after recovery should return the real value.
	srv.invalidateGateProgressCache()
	mu.Lock()
	mode = "hang"
	mu.Unlock()
	if got := fetchGateStatus(t, handler, ck, id); got["casHave"].(float64) != 0 {
		t.Fatalf("timeout without cache should be unknown/zero: %v", got)
	}
	mu.Lock()
	mode = "ok"
	mu.Unlock()
	if got := fetchGateStatus(t, handler, ck, id); got["casHave"].(float64) != 1 {
		t.Fatalf("timeout must not be negative-cached: %v", got)
	}
	mu.Lock()
	calls := progressCalls
	mu.Unlock()
	if calls < 4 {
		t.Fatalf("progress calls = %d, want attempts", calls)
	}
}
