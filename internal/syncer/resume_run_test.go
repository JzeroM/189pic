package syncer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

// testJob builds a minimal job for scheduler tests.
func testJob(name, src string) *store.Job {
	return &store.Job{Name: name, SourcePath: src, TargetPath: "/189/x", Enabled: true}
}

// 总任务「停止 → 续传」的调度语义（用可注入的 process 验证，不碰网络）：
//
//	第 1 轮：a、b 被手动停止 → 文件变 paused，检查点保留
//	  任务停止 → 仍在跑的转 canceled，等待中的 canceled
//	第 2 轮（续传）：paused 的文件重新投入；只有检查点覆盖的文件才续传
func TestResumeRunRequeuesPausedFiles(t *testing.T) {
	e, st, dataDir := newCheckpointTestEngine(t)
	id, err := st.SaveJob(testJob("续传任务", "/夸克/A"))
	if err != nil {
		t.Fatal(err)
	}
	// a.mkv 有检查点（4 片已接受），b.mkv 没有
	writeTestCheckpoint(t, dataDir, "/夸克/A/d/a.mkv", 1024, 0)

	if !e.HasCheckpoints(id) {
		t.Fatal("precondition: job must have a checkpoint")
	}
	// 续传入口清除暂停并按续传触发新 run
	runID, err := e.StartResume(id)
	if err != nil {
		t.Fatalf("StartResume: %v", err)
	}
	if runID == 0 {
		t.Fatal("resume must create a new run record")
	}
	job, _ := st.Job(id)
	if job.Paused {
		t.Fatal("resume must clear the pause")
	}
	// 新 run 的 trigger 记为 resume
	runs, _ := st.Runs(id, 1)
	if len(runs) == 0 || runs[0].Trigger != "resume" {
		t.Fatalf("trigger = %+v, want resume", runs)
	}
	e.Stop(id) // 立刻停掉（无云盘客户端，execute 会快速结束）
}

// 续传时的行预置：有检查点的文件显示「等待续传」，进度不为 0。
func TestResumeSeedsProgressFromCheckpoint(t *testing.T) {
	ar := &ActiveRun{files: map[string]*FileProgress{}, resumeOnly: true}
	ar.initFiles(testQueueFiles("", "a.mkv"), 4)
	const slice = int64(20 << 20)
	const final = int64(100) * slice
	ar.seedResumeProgress("a.mkv", 30, slice, final)
	snap := ar.Snapshot()
	if snap.Files[0].Progress == 0 {
		t.Fatal("resumed row must not start at 0%")
	}
	if !strings.Contains(snap.Files[0].Detail, "等待续传") {
		t.Fatalf("detail = %q, want 等待续传", snap.Files[0].Detail)
	}
}

// 任务停止时仍处于 paused 的文件，在队列结束时被收尾为 canceled，
// 不会残留在「进行中」标签页里。
func TestPausedFilesCanceledWhenTaskEnds(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	files := testQueueFiles("", "a.mkv")
	logs, _ := logx.New("")
	e := &Engine{logs: logs, active: map[int64]*ActiveRun{}}
	ar := &ActiveRun{JobID: 1, JobName: "q", Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	st := &runState{job: testJob("q", "/a"), ar: ar}
	e.active[1] = ar

	// a 自己停下来（单文件停止），随后任务级 ctx 被取消
	ctx, cancel := context.WithCancel(context.Background())
	process := func(fctx context.Context, _ *runState, f sourceFile) string {
		waited := make(chan struct{})
		go func() {
			<-fctx.Done()
			close(waited)
		}()
		<-waited
		return stopStatus(fctx)
	}
	done := make(chan struct{})
	go func() {
		e.runFileQueueWith(ctx, st, files, process)
		close(done)
	}()
	// 等 a 起来后先单文件停止（paused），再取消整个任务
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("file never started")
		default:
		}
		if ar.Snapshot().Files[0].Status == "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := e.StopFile(1, "a.mkv"); err != nil {
		t.Fatalf("StopFile: %v", err)
	}
	// 等它变成 paused
	for i := 0; i < 300; i++ {
		if ar.Snapshot().Files[0].Status == "paused" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("queue did not finish")
	}
	snap := ar.Snapshot()
	if snap.Files[0].Status != "canceled" {
		t.Fatalf("paused file after task end = %s, want canceled", snap.Files[0].Status)
	}
}
