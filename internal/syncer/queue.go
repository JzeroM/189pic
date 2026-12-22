package syncer

import (
	"context"
	"errors"
	"fmt"
	"path"
)

// errFileStop is the cancel cause used by the per-file stop button: the
// current attempt is discarded and the file returns to the waiting queue.
var errFileStop = errors.New("file stop requested")

// errSourceMissing means the Quark source file disappeared while the job was
// transferring (e.g. deleted manually from the Quark app). It is not a
// transfer failure: no retry, no cooldown, just skipped as "other".
var errSourceMissing = errors.New("源文件已从夸克删除")

type queueResult struct {
	f      sourceFile
	rel    string
	status string
}

// initFiles registers every scanned file as waiting so the task queue shows
// the full workload before workers acquire concurrency slots.
func (a *ActiveRun) initFiles(files []sourceFile) {
	a.mu.Lock()
	a.files = make(map[string]*FileProgress, len(files))
	a.order = make([]string, 0, len(files))
	for _, f := range files {
		rel := path.Join(f.relDir, f.entry.Name)
		if _, ok := a.files[rel]; ok {
			continue
		}
		a.order = append(a.order, rel)
		a.files[rel] = &FileProgress{
			Name: f.entry.Name, Path: rel, Size: f.entry.Size,
			Status: "queued", Phase: "queued", ETA: -1,
			Detail: "排队等待空闲名额",
		}
	}
	if len(a.order) > 0 {
		a.current = "等待空闲名额"
		a.phase = "queued"
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// StopFile cancels one running file of a job and moves it back to the waiting
// queue. Other files of the job keep running.
func (e *Engine) StopFile(jobID int64, rel string) error {
	e.mu.Lock()
	ar := e.active[jobID]
	e.mu.Unlock()
	if ar == nil {
		return fmt.Errorf("任务未在运行")
	}
	if !ar.requestFileStop(rel) {
		return fmt.Errorf("文件当前不在进行中")
	}
	return nil
}

// runFileQueue schedules the scanned files with the job's own parallel limit.
// A manually stopped file is requeued at the tail without consuming a result
// or triggering a failure/cooldown.
func (e *Engine) runFileQueue(ctx context.Context, st *runState, files []sourceFile) {
	e.runFileQueueWith(ctx, st, files, e.processFile)
}

// runFileQueueWith is the scheduler core with an injectable file processor so
// queue/concurrency/stop behaviour can be unit-tested deterministically.
func (e *Engine) runFileQueueWith(ctx context.Context, st *runState, files []sourceFile, process func(context.Context, *runState, sourceFile) string) {
	job := st.job
	ar := st.ar
	fallback := 0
	if e.st != nil {
		fallback = e.st.Config().FileParallel
	}
	parallel := jobFileParallel(job.FileParallel, fallback)
	if e.logs != nil {
		e.logs.Info(ar.RunID, "本任务并行文件数：%d", parallel)
	}

	queue := append([]sourceFile(nil), files...)
	buf := parallel
	if buf > len(files) {
		buf = len(files)
	}
	if buf < 1 {
		buf = 1
	}
	doneCh := make(chan queueResult, buf)
	running := 0

	for {
		for ctx.Err() == nil && running < parallel && len(queue) > 0 {
			f := queue[0]
			queue = queue[1:]
			rel := path.Join(f.relDir, f.entry.Name)
			fctx, cancel := context.WithCancelCause(ctx)
			ar.setFileCancel(rel, cancel)
			ar.beginFile(rel, f.entry.Name, f.entry.Size)
			running++
			go func(f sourceFile, rel string, fctx context.Context, cancel context.CancelCauseFunc) {
				defer cancel(nil)
				status := process(fctx, st, f)
				doneCh <- queueResult{f: f, rel: rel, status: status}
			}(f, rel, fctx, cancel)
		}
		if running == 0 {
			break
		}
		res := <-doneCh
		running--
		ar.clearFileCancel(res.rel)

		if res.status == "stopped" && ctx.Err() == nil {
			ar.requeueFile(res.rel)
			queue = append(queue, res.f)
			if e.logs != nil {
				e.logs.Info(ar.RunID, "已手动停止并重新排队：%s", res.f.entry.Name)
			}
			continue
		}

		status := res.status
		if ctx.Err() != nil && (status == "failed" || status == "stopped" || status == "canceled") {
			status = "canceled"
		}
		ar.finishFile(res.rel, status)
		if status != "canceled" {
			ar.addResult(status, res.f.entry.Size)
		}
		snap := ar.Snapshot()
		if e.st != nil {
			_ = e.st.UpdateRun(ar.RunID, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes)
		}
	}
	if ctx.Err() != nil {
		ar.cancelQueued("任务已停止")
	}
}

// stopStatus maps a canceled context to the queue outcome: a per-file stop
// requeues the file, while a task stop cancels it as "other".
func stopStatus(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), errFileStop) {
		return "stopped"
	}
	return "canceled"
}
