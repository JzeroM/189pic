package syncer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

// newVisibilityEnv builds an engine + store + active run for one job so
// processFile can be driven without the scanner or the scheduler.
func newVisibilityEnv(t *testing.T) (*Engine, *store.Store, *store.Job, *ActiveRun, int64) {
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

	jobID, err := st.SaveJob(&store.Job{
		Name: "v", SourcePath: "/s", TargetPath: "/t",
		Enabled: true, TriggerMode: "interval",
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.Job(jobID)
	if err != nil {
		t.Fatal(err)
	}
	runID, err := st.CreateRun(jobID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{st: st, logs: logs, active: map[int64]*ActiveRun{}}
	ar := &ActiveRun{
		RunID: runID, JobID: jobID, JobName: job.Name,
		Started: time.Now(), files: map[string]*FileProgress{},
	}
	return e, st, job, ar, runID
}

// newLoggedOutRunState builds a runState whose Tianyi client has no session:
// every directory API call fails immediately with a business error (no HTTP,
// no transient retry), which is exactly the "preparation failed" path.
func newLoggedOutRunState(e *Engine, job *store.Job, ar *ActiveRun) *runState {
	return &runState{
		engine:       e,
		job:          job,
		ar:           ar,
		c:            cloud189.New(cloud189.Options{}),
		targetRootID: "ROOT",
		dirIDs:       map[string]string{"": "ROOT"},
		casNames:     map[string]map[string]bool{},
	}
}

func findFile(t *testing.T, ar *ActiveRun, rel string) FileProgress {
	t.Helper()
	for _, f := range ar.Snapshot().Files {
		if f.Path == rel {
			return f
		}
	}
	t.Fatalf("file %s missing from snapshot", rel)
	return FileProgress{}
}

// TestPrepFailureWritesDetailAndItem pins the failure-visibility fix: a file
// that dies while preparing the target directory must carry its reason on the
// file row AND appear in the run record. Both used to return "failed" with
// only a log line (no detail, no run item).
func TestPrepFailureWritesDetailAndItem(t *testing.T) {
	for _, tc := range []struct {
		name  string
		seed  bool // seed dirIDs so targetDir succeeds and loadCASNames fails
		want  string
		stage string
	}{
		{name: "target-dir", want: "准备目标目录失败", stage: "prepare"},
		{name: "list-dir", seed: true, want: "读取天翼目录失败", stage: "prepare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, st, job, ar, runID := newVisibilityEnv(t)
			stt := newLoggedOutRunState(e, job, ar)
			if tc.seed {
				stt.dirIDs["d"] = "D1"
			}
			rel := "d/a.mkv"
			ar.beginFile(rel, "a.mkv", 1024)
			f := sourceFile{
				entry:  quark.Entry{FID: "F1", Name: "a.mkv", Size: 1024, Modified: time.Now()},
				relDir: "d",
				src:    "/s/d/a.mkv",
			}
			got := e.processFile(context.Background(), stt, f)
			if got != "failed" {
				t.Fatalf("status = %q, want failed", got)
			}
			fp := findFile(t, ar, rel)
			if !strings.Contains(fp.Detail, tc.want) {
				t.Fatalf("file detail = %q, want it to contain %q", fp.Detail, tc.want)
			}
			if fp.Phase != tc.stage {
				t.Fatalf("file phase = %q, want %q", fp.Phase, tc.stage)
			}
			items, err := st.RunItems(runID)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 {
				t.Fatalf("run items = %d, want 1 (the failed file must be recorded)", len(items))
			}
			if items[0].Name != "a.mkv" || items[0].Status != "failed" {
				t.Fatalf("run item = %+v, want a.mkv/failed", items[0])
			}
			if !strings.Contains(items[0].Error, tc.want) {
				t.Fatalf("run item error = %q, want %q", items[0].Error, tc.want)
			}
		})
	}
}

// TestFinishFileFillsEmptyFailureDetail: a failed file never shows a blank
// reason, even if a path forgot to write one.
func TestFinishFileFillsEmptyFailureDetail(t *testing.T) {
	ar := &ActiveRun{files: map[string]*FileProgress{}}
	ar.beginFile("d/a.mkv", "a.mkv", 1024)
	ar.finishFile("d/a.mkv", "failed")
	if got := findFile(t, ar, "d/a.mkv").Detail; got == "" {
		t.Fatal("failed file must never have an empty detail")
	}
	// A written reason is never overwritten.
	ar.beginFile("d/b.mkv", "b.mkv", 1024)
	ar.setFileDetail("d/b.mkv", "准备目标目录失败: boom", "")
	ar.finishFile("d/b.mkv", "failed")
	if got := findFile(t, ar, "d/b.mkv").Detail; got != "准备目标目录失败: boom" {
		t.Fatalf("detail = %q, must keep the real reason", got)
	}
}

// TestFileStalledHint: a running file with no recent update is flagged stalled
// in the snapshot; any write clears it and terminal states are never flagged.
func TestFileStalledHint(t *testing.T) {
	ar := &ActiveRun{files: map[string]*FileProgress{}}
	ar.beginFile("d/a.mkv", "a.mkv", 1024)
	if findFile(t, ar, "d/a.mkv").Stalled {
		t.Fatal("freshly started file must not be stalled")
	}

	backdate := func() {
		ar.mu.Lock()
		ar.files["d/a.mkv"].UpdatedAt = time.Now().Add(-2 * stallHintTimeout).UnixMilli()
		ar.mu.Unlock()
	}

	backdate()
	if !findFile(t, ar, "d/a.mkv").Stalled {
		t.Fatalf("running file without updates for %s must be flagged stalled", stallHintTimeout)
	}
	ar.updateFile("d/a.mkv", 512, 0, 100, 0)
	if findFile(t, ar, "d/a.mkv").Stalled {
		t.Fatal("a progress update must clear the stall flag")
	}
	ar.setFileDetail("d/a.mkv", "第 1 次失败（boom），2s 后重试", "retry")
	if findFile(t, ar, "d/a.mkv").Stalled {
		t.Fatal("a detail write must clear the stall flag")
	}

	backdate()
	ar.finishFile("d/a.mkv", "failed")
	if findFile(t, ar, "d/a.mkv").Stalled {
		t.Fatal("terminal states must never be flagged stalled")
	}
}

// TestInitFilesParallelHint: the waiting row explains WHY it has no speed —
// it is queued behind the job's parallel limit.
func TestInitFilesParallelHint(t *testing.T) {
	files := testQueueFiles("d", "a.mkv", "b.mkv")

	ar := &ActiveRun{files: map[string]*FileProgress{}}
	ar.initFiles(files, 5)
	for _, f := range ar.Snapshot().Files {
		if !strings.Contains(f.Detail, "并行 5") {
			t.Fatalf("queued detail = %q, want the parallel limit mentioned", f.Detail)
		}
	}

	ar2 := &ActiveRun{files: map[string]*FileProgress{}}
	ar2.initFiles(files, 0) // degenerate input is clamped, not rendered as "并行 0"
	for _, f := range ar2.Snapshot().Files {
		if !strings.Contains(f.Detail, "并行 1") {
			t.Fatalf("queued detail = %q, want 并行 1", f.Detail)
		}
	}
}

// TestFilePhaseDetails: the row must show what the file is actually doing —
// fetching the download link, then the backoff countdown on retry — instead of
// a bare "streaming" label with zero speed.
func TestFilePhaseDetails(t *testing.T) {
	old := backoffDelays
	backoffDelays = []time.Duration{time.Hour} // park the retry so we can observe it
	defer func() { backoffDelays = old }()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/file/download") {
			// Wide enough for the polling loop to catch the "link" phase.
			time.Sleep(300 * time.Millisecond)
			http.Error(w, `{"status":400,"code":1,"message":"boom"}`, http.StatusBadRequest)
			return
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	logs, err := logx.New("")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{logs: logs}
	ar := &ActiveRun{RunID: 1, Started: time.Now(), files: map[string]*FileProgress{}}
	rel := "d/a.mkv"
	ar.beginFile(rel, "a.mkv", 1024)
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "a.mkv", Size: 1024}, relDir: "d"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = e.streamFileWithRetry(ctx, ar, q, (*cloud189.Client)(nil), f, "-11", 1024, 1, nil, nil)
	}()

	var linkSeen, retrySeen bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(linkSeen && retrySeen) {
		for _, fp := range ar.Snapshot().Files {
			if fp.Phase == "link" && strings.Contains(fp.Detail, "获取下载直链") {
				linkSeen = true
			}
			if fp.Phase == "retry" && strings.Contains(fp.Detail, "后重试") {
				retrySeen = true
			}
		}
		if linkSeen && retrySeen {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if !linkSeen {
		t.Fatal(`never saw phase "link" with detail 获取下载直链…`)
	}
	if !retrySeen {
		t.Fatal(`never saw phase "retry" with a backoff countdown`)
	}
}

// TestPreparePhaseDetailVisible: the preparation stage announces itself before
// the Tianyi call, so a slow directory listing is never mistaken for a dead
// transfer with no explanation.
func TestPreparePhaseDetailVisible(t *testing.T) {
	e, _, job, ar, _ := newVisibilityEnv(t)
	stt := newLoggedOutRunState(e, job, ar)
	rel := "d/a.mkv"
	ar.beginFile(rel, "a.mkv", 1024)

	// targetDir resolves from the cache, so the very next Tianyi call is the
	// directory listing — the handler snapshots the row detail at that moment.
	stt.dirIDs = map[string]string{"": "ROOT", "d": "D1"}
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- ar.Snapshot().Files[0].Detail:
		default:
		}
		http.Error(w, `{"res_code":1,"res_message":"boom"}`, http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "k", SessionSecret: "s"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	stt.c = c

	go func() {
		_ = e.processFile(context.Background(), stt, sourceFile{
			entry:  quark.Entry{FID: "F1", Name: "a.mkv", Size: 1024, Modified: time.Now()},
			relDir: "d",
			src:    "/s/d/a.mkv",
		})
	}()
	select {
	case detail := <-seen:
		if !strings.Contains(detail, "读取目标目录文件列表") {
			t.Fatalf("detail while listing the target dir = %q", detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("never observed the prepare-stage detail")
	}
}
