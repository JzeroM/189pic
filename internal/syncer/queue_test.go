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
	ar.pauseFile("d/a.mkv", files[0], 3)
	snap = ar.Snapshot()
	// Paused in place: same position in the list, progress kept.
	if snap.Files[0].Name != "a.mkv" || snap.Files[1].Name != "b.mkv" {
		t.Fatalf("order after pause = %+v", snap.Files)
	}
	a := snap.Files[0]
	if a.Status != "paused" || a.Progress == 0 {
		t.Fatalf("paused file = %+v (progress must be kept)", a)
	}
	if !strings.Contains(a.Detail, "3 片") {
		t.Fatalf("paused detail = %q", a.Detail)
	}
	// A paused file is no longer stoppable but is resumable once a resume
	// channel is installed by the scheduler.
	if ar.requestFileStop("d/a.mkv") {
		t.Fatal("paused file must not be stoppable again")
	}
	ch := make(chan string, 1)
	ar.setResumeChan(ch)
	if !ar.requestFileResume("d/a.mkv") {
		t.Fatal("paused file should be resumable")
	}
	select {
	case rel := <-ch:
		if rel != "d/a.mkv" {
			t.Fatalf("resume request = %q", rel)
		}
	case <-time.After(time.Second):
		t.Fatal("resume request not delivered")
	}
	if ar.requestFileResume("d/a.mkv") {
		t.Fatal("a second resume before the scheduler picks it up must fail")
	}
	ar.setResumeChan(nil)
	// 任务停止：等待中的文件被取消；paused 的行由调度器收尾（见下面
	// runFileQueueWith 的测试），这里断言 cancelQueued 只影响 queued。
	ar.cancelQueued("任务已停止")
	snap = ar.Snapshot()
	for _, f := range snap.Files {
		if f.Name == "b.mkv" && (f.Status != "canceled" || f.Detail != "任务已停止") {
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

// 单文件停止的新语义：原地暂停（行保留、进度保留、释放并发名额），
// 点「续传」后从断点重新投入调度。
func TestRunFileQueueSingleFileStopPausesInPlace(t *testing.T) {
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
	// 停止 a：它原地暂停并释放名额，等待中的 c 立刻补位（证明不是排队重来）。
	if err := e.StopFile(1, "a.mkv"); err != nil {
		t.Fatalf("StopFile: %v", err)
	}
	if third := next(); third != "c.mkv" {
		t.Fatalf("third start = %q, want c.mkv taking the freed slot", third)
	}
	// a 仍留在「进行中」标签页里，状态 paused
	snap := ar.Snapshot()
	var aRow *FileProgress
	for i := range snap.Files {
		if snap.Files[i].Name == "a.mkv" {
			aRow = &snap.Files[i]
		}
	}
	if aRow == nil || aRow.Status != "paused" {
		t.Fatalf("a.mkv row = %+v, want paused", aRow)
	}
	if !strings.Contains(aRow.Detail, "续传") {
		t.Fatalf("paused detail = %q", aRow.Detail)
	}
	// 排队中的文件不能续传
	if err := e.ResumeFile(1, "nope.mkv"); err == nil {
		t.Fatal("unknown file must not resume")
	}
	// 点续传：a 重新投入调度
	if err := e.ResumeFile(1, "a.mkv"); err != nil {
		t.Fatalf("ResumeFile: %v", err)
	}
	if fourth := next(); fourth != "a.mkv" {
		t.Fatalf("fourth start = %q, want resumed a.mkv", fourth)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("queue did not finish")
	}
	if atomic.LoadInt32(&aAttempts) != 2 {
		t.Fatalf("a attempts = %d, want 2 (initial + resume)", aAttempts)
	}
	snap = ar.Snapshot()
	if snap.OK != 3 || snap.Failed != 0 || snap.Skipped != 0 {
		t.Fatalf("counters = %+v", snap)
	}
	for _, f := range snap.Files {
		if f.Status != "success" {
			t.Fatalf("file %s = %+v", f.Name, f)
		}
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

func TestRunFileQueueRetryBackoffReleasesSlot(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	files := testQueueFiles("", "a.mkv", "b.mkv")
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 1)
	st := &runState{job: &store.Job{ID: 1, FileParallel: 1}, ar: ar}
	events := make(chan string, 8)
	process := func(ctx context.Context, st *runState, f sourceFile) string {
		name := f.entry.Name
		events <- "start:" + name
		if name == "a.mkv" {
			rel := "a.mkv"
			st.ar.setFileRetrying(rel, 1, time.Hour, "下载停滞")
			st.ar.notifyRetryWait(ctx, rel)
			select {
			case <-time.After(150 * time.Millisecond):
			case <-ctx.Done():
				return "canceled"
			}
			events <- "end:" + name
			return "success"
		}
		events <- "end:" + name
		return "success"
	}
	e.runFileQueueWith(context.Background(), st, files, process)
	close(events)
	var order []string
	for ev := range events {
		order = append(order, ev)
	}
	idx := func(want string) int {
		for i, s := range order {
			if s == want {
				return i
			}
		}
		return -1
	}
	if idx("start:b.mkv") < 0 || idx("start:a.mkv") < 0 || idx("end:a.mkv") < 0 {
		t.Fatalf("order = %v", order)
	}
	if idx("start:b.mkv") > idx("end:a.mkv") {
		t.Fatalf("queued file did not use the slot released by retry backoff: %v", order)
	}
}

func TestActiveRunRetryStateNotStalled(t *testing.T) {
	ar := &ActiveRun{files: map[string]*FileProgress{}}
	ar.beginFile("a.mkv", "a.mkv", 1024)
	ar.setFileRetrying("a.mkv", 2, 15*time.Second, "下载停滞")
	snap := ar.Snapshot()
	f := snap.Files[0]
	if f.Status != "retrying" || !strings.Contains(f.Detail, "等待重试") || strings.Contains(f.Detail, "停滞·重试") {
		t.Fatalf("retrying file = %+v", f)
	}
	// Even if the stamp ages, retrying must never be flagged stalled.
	ar.files["a.mkv"].UpdatedAt = time.Now().Add(-time.Hour).UnixMilli()
	snap = ar.Snapshot()
	if snap.Files[0].Stalled {
		t.Fatal("retrying file must not show stalled badge")
	}
	ar.setFileRunning("a.mkv")
	if ar.Snapshot().Files[0].Status != "running" {
		t.Fatalf("status after resume = %+v", ar.Snapshot().Files[0])
	}
}
