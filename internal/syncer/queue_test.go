package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/uhttp"
)

func testQueueFiles(dir string, names ...string) []sourceFile {
	out := make([]sourceFile, 0, len(names))
	for i, name := range names {
		out = append(out, sourceFile{
			entry:  quark.Entry{FID: fmt.Sprintf("F%d", i+1), Name: name, Size: 1024},
			relDir: dir,
		})
	}
	return out
}

func TestActiveRunQueueLifecycle(t *testing.T) {
	files := testQueueFiles("d", "a.mkv", "b.mkv")
	ar := &ActiveRun{JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	snap := ar.Snapshot()
	if len(snap.Files) != 2 || snap.Files[0].Status != "queued" || snap.Files[1].Status != "queued" {
		t.Fatalf("initial queue = %+v", snap.Files)
	}
	if snap.Running != 0 {
		t.Fatalf("running initially = %d", snap.Running)
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ar.beginFile("d/a.mkv", "a.mkv", 1024)
	ar.updateFile("d/a.mkv", 512, 0, 100, 0)
	ar.setFileCancel("d/a.mkv", cancel)
	snap = ar.Snapshot()
	if snap.Files[0].Status != "running" || snap.Running != 1 {
		t.Fatalf("after begin: %+v", snap)
	}
	// A queued file cannot be stopped through requestFileStop.
	if ar.requestFileStop("d/b.mkv") {
		t.Fatal("queued file must not be stoppable")
	}
	if !ar.requestFileStop("d/a.mkv") {
		t.Fatal("running file should be stoppable")
	}
	if !errors.Is(context.Cause(ctx), errFileStop) {
		t.Fatalf("cause = %v, want errFileStop", context.Cause(ctx))
	}
	if stopStatus(ctx) != "stopped" {
		t.Fatalf("stopStatus = %q", stopStatus(ctx))
	}
	ar.clearFileCancel("d/a.mkv")
	ar.requeueFile("d/a.mkv")
	snap = ar.Snapshot()
	// Requeued at the tail: b is now first, a is last and reset.
	if snap.Files[0].Name != "b.mkv" || snap.Files[1].Name != "a.mkv" {
		t.Fatalf("order after requeue = %+v", snap.Files)
	}
	a := snap.Files[1]
	if a.Status != "queued" || a.Progress != 0 || a.Down != 0 || a.DownSpeed != 0 || a.Detail == "" {
		t.Fatalf("requeued file = %+v", a)
	}
	ar.cancelQueued("任务已停止")
	snap = ar.Snapshot()
	for _, f := range snap.Files {
		if f.Status != "canceled" || f.Detail != "任务已停止" {
			t.Fatalf("cancelQueued left %+v", f)
		}
	}
}

func TestRunFileQueueLimitsConcurrency(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	files := testQueueFiles("", "a.mkv", "b.mkv", "c.mkv", "d.mkv")
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	st := &runState{job: &store.Job{ID: 1, FileParallel: 2}, ar: ar}

	var cur, maxCur int32
	process := func(ctx context.Context, _ *runState, f sourceFile) string {
		n := atomic.AddInt32(&cur, 1)
		for {
			old := atomic.LoadInt32(&maxCur)
			if n <= old || atomic.CompareAndSwapInt32(&maxCur, old, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		atomic.AddInt32(&cur, -1)
		return "success"
	}
	e.runFileQueueWith(context.Background(), st, files, process)
	if maxCur > 2 {
		t.Fatalf("parallel limit exceeded: max=%d", maxCur)
	}
	if maxCur < 2 {
		t.Fatalf("expected parallel execution up to 2, max=%d", maxCur)
	}
	snap := ar.Snapshot()
	if snap.OK != 4 || snap.Failed != 0 || snap.Skipped != 0 {
		t.Fatalf("snapshot counters = %+v", snap)
	}
	for _, f := range snap.Files {
		if f.Status != "success" {
			t.Fatalf("file not success: %+v", f)
		}
	}
}

func TestRunFileQueueSingleFileStopRequeuesTail(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	files := testQueueFiles("", "a.mkv", "b.mkv", "c.mkv")
	logs, _ := logx.New("")
	e := &Engine{logs: logs, active: map[int64]*ActiveRun{}}
	ar := &ActiveRun{JobID: 1, JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	st := &runState{job: &store.Job{ID: 1, FileParallel: 2}, ar: ar}
	e.active[1] = ar

	started := make(chan string, 8)
	release := make(chan struct{})
	var aAttempts int32
	process := func(ctx context.Context, _ *runState, f sourceFile) string {
		name := f.entry.Name
		started <- name
		if name == "a.mkv" && atomic.AddInt32(&aAttempts, 1) == 1 {
			<-ctx.Done()
			return stopStatus(ctx)
		}
		if name == "a.mkv" {
			return "success"
		}
		<-release
		return "success"
	}
	done := make(chan struct{})
	go func() {
		e.runFileQueueWith(context.Background(), st, files, process)
		close(done)
	}()
	next := func() string {
		t.Helper()
		select {
		case name := <-started:
			return name
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for file start")
			return ""
		}
	}
	first, second := next(), next()
	if !((first == "a.mkv" && second == "b.mkv") || (first == "b.mkv" && second == "a.mkv")) {
		t.Fatalf("initial starts = %q/%q", first, second)
	}
	// Stop a while b occupies the other slot; c must take a's slot before a
	// restarts, proving the stopped file went to the tail of the queue.
	if err := e.StopFile(1, "a.mkv"); err != nil {
		t.Fatalf("StopFile: %v", err)
	}
	if third := next(); third != "c.mkv" {
		t.Fatalf("third start = %q, want c.mkv before requeued a", third)
	}
	select {
	case name := <-started:
		t.Fatalf("requeued file %q started before slots freed", name)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if fourth := next(); fourth != "a.mkv" {
		t.Fatalf("fourth start = %q, want requeued a.mkv", fourth)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("queue did not finish")
	}
	if atomic.LoadInt32(&aAttempts) != 2 {
		t.Fatalf("a attempts = %d, want 2", aAttempts)
	}
	snap := ar.Snapshot()
	if snap.OK != 3 || snap.Failed != 0 || snap.Skipped != 0 {
		t.Fatalf("counters = %+v", snap)
	}
	for _, f := range snap.Files {
		if f.Status != "success" {
			t.Fatalf("file %s = %+v", f.Name, f)
		}
	}
	// Display order follows the queue tail move: b, c, a.
	if snap.Files[2].Name != "a.mkv" {
		t.Fatalf("tail order = %+v", snap.Files)
	}
}

func TestRunFileQueueTaskStopCancelsQueued(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	files := testQueueFiles("", "a.mkv", "b.mkv", "c.mkv")
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobID: 1, JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	st := &runState{job: &store.Job{ID: 1, FileParallel: 1}, ar: ar}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan string, 4)
	process := func(ctx context.Context, _ *runState, f sourceFile) string {
		started <- f.entry.Name
		<-ctx.Done()
		return stopStatus(ctx)
	}
	done := make(chan struct{})
	go func() {
		e.runFileQueueWith(ctx, st, files, process)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first file did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("queue did not stop")
	}
	snap := ar.Snapshot()
	if snap.OK != 0 || snap.Failed != 0 || snap.Skipped != 0 {
		t.Fatalf("canceled files must not be counted: %+v", snap)
	}
	for _, f := range snap.Files {
		if f.Status != "canceled" {
			t.Fatalf("file %s status = %s, want canceled", f.Name, f.Status)
		}
	}
}

func TestStopFileErrors(t *testing.T) {
	e := &Engine{active: map[int64]*ActiveRun{}}
	if err := e.StopFile(9, "a.mkv"); err == nil {
		t.Fatal("unknown job should error")
	}
	ar := &ActiveRun{files: map[string]*FileProgress{"a.mkv": {Name: "a.mkv", Path: "a.mkv", Status: "running"}}}
	e.active[9] = ar
	if err := e.StopFile(9, "a.mkv"); err == nil {
		t.Fatal("running file without cancel func should error")
	}
}

func TestSourceMissingDetection(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&uhttp.StatusError{Code: 404, Body: "gone"}, true},
		{&uhttp.StatusError{Code: 410, Body: "gone"}, true},
		{&uhttp.StatusError{Code: 403, Body: "forbidden"}, false},
		{errors.New("获取下载地址失败: 夸克接口错误: 文件不存在"), true},
		{errors.New("夸克 http 410: gone"), true},
		{errors.New("获取下载地址失败: 夸克下载失败: HTTP 404 not found"), true},
		{errors.New("初始化上传失败: 解析响应失败: invalid character 'p' after top-level value (body: 404 page not found\n)"), false},
		{errors.New("某文件不存在"), false},
	}
	for _, c := range cases {
		if got := isSourceMissingError(c.err); got != c.want {
			t.Errorf("isSourceMissingError(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// TestStreamFileWithRetryNoParentFolderPreflight pins the speed fix: an
// attempt must not list the parent folder before transferring (that listing
// per file of the same directory stalled every transfer behind a directory
// fetch). A deleted source is still detected through the download-link API on
// the very first attempt.
func TestStreamFileWithRetryNoParentFolderPreflight(t *testing.T) {
	var linkCalls, listCalls int32
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&listCalls, 1)
		// Parent folder still exists but the file FID is gone.
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[{"fid":"OTHER","file_name":"x.mkv","size":1,"file":true}],"total":1}}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/file/download") {
			atomic.AddInt32(&linkCalls, 1)
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	e := &Engine{}
	f := sourceFile{
		entry:    quark.Entry{FID: "FID", Name: "x.mkv", Size: 1024},
		parentID: "P1",
	}
	_, err := e.streamFileWithRetry(context.Background(), &ActiveRun{}, q, (*cloud189.Client)(nil), f, "-11", 1024, 1, nil, nil)
	if !errors.Is(err, errSourceMissing) {
		t.Fatalf("err = %v, want errSourceMissing", err)
	}
	if n := atomic.LoadInt32(&listCalls); n != 0 {
		t.Fatalf("parent folder listed %d times, want 0 (no per-attempt preflight)", n)
	}
	if n := atomic.LoadInt32(&linkCalls); n != 1 {
		t.Fatalf("download link fetched %d times, want 1 (source missing via link API)", n)
	}
}

func TestStreamFileWithRetryNoRetryWhenSourceDeleted(t *testing.T) {
	old := backoffDelays
	backoffDelays = []time.Duration{time.Hour, time.Hour}
	defer func() { backoffDelays = old }()

	var linkCalls int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/file/download") {
			atomic.AddInt32(&linkCalls, 1)
			fmt.Fprint(w, `{"status":400,"code":31001,"message":"文件不存在"}`)
			return
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	e := &Engine{}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "x.mkv", Size: 1024}}
	start := time.Now()
	_, err := e.streamFileWithRetry(context.Background(), &ActiveRun{}, q, (*cloud189.Client)(nil), f, "-11", 1024, 1, nil, nil)
	if !errors.Is(err, errSourceMissing) {
		t.Fatalf("err = %v, want errSourceMissing", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("source-missing should not back off, took %s", elapsed)
	}
	if n := atomic.LoadInt32(&linkCalls); n != 1 {
		t.Fatalf("download link fetched %d times, want 1 (no retry)", n)
	}
}

// Keep sync import used by test helpers in this file when compiler flags vary.
var _ = sync.Mutex{}
