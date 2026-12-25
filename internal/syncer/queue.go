package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

// errFileStop is the cancel cause used by the per-file stop button: the
// current attempt stops in place (the file stays in the running tab as
// "paused") and can be resumed from its checkpoint with one click.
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
// the full workload before workers acquire concurrency slots. parallel is the
// job's file-parallel limit, shown in the waiting hint so "why is this one
// sitting at zero speed" is answerable from the row itself.
func (a *ActiveRun) initFiles(files []sourceFile, parallel int) {
	if parallel < 1 {
		parallel = 1
	}
	hint := fmt.Sprintf("排队等待空闲名额（并行 %d）", parallel)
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
			Detail: hint, UpdatedAt: time.Now().UnixMilli(),
		}
	}
	if len(a.order) > 0 {
		a.current = "等待空闲名额"
		a.phase = "queued"
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// StopFile stops one running file of a job in place. The file keeps its slot
// and stays visible in the running tab as "paused"; ResumeFile continues it
// from the checkpoint (already-accepted 189 parts are not re-sent). Other
// files of the job keep running.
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

// ResumeFile continues a paused file from its checkpoint. It returns an error
// when the file is not paused (or already resuming) so the API can answer 409.
func (e *Engine) ResumeFile(jobID int64, rel string) error {
	e.mu.Lock()
	ar := e.active[jobID]
	e.mu.Unlock()
	if ar == nil {
		return fmt.Errorf("任务未在运行")
	}
	if !ar.requestFileResume(rel) {
		return fmt.Errorf("文件当前不可续传")
	}
	return nil
}

// RetryFile moves a failed file to the front of the waiting queue.
func (e *Engine) RetryFile(jobID int64, rel string) error {
	e.mu.Lock()
	ar := e.active[jobID]
	e.mu.Unlock()
	if ar == nil {
		return fmt.Errorf("任务未在运行")
	}
	if !ar.requestFileRetry(rel) {
		return fmt.Errorf("文件当前不在失败队列")
	}
	return nil
}

// AbandonFile moves a failed file to the other tab without further processing.
func (e *Engine) AbandonFile(jobID int64, rel string) error {
	e.mu.Lock()
	ar := e.active[jobID]
	e.mu.Unlock()
	if ar == nil {
		return fmt.Errorf("任务未在运行")
	}
	if !ar.requestFileAbandon(rel) {
		return fmt.Errorf("文件当前不在失败队列")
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
// jobFileParallelFor resolves a job's effective file-parallel limit (the job
// setting, falling back to the global setting). One place so the queue
// scheduler, the waiting hint and the connection-budget log agree.
func (e *Engine) jobFileParallelFor(job *store.Job) int {
	fallback := 0
	if e.st != nil {
		fallback = e.st.Config().FileParallel
	}
	return jobFileParallel(job.FileParallel, fallback)
}

// jobQueueResult is the outcome of one file attempt as seen by the scheduler.
type jobQueueResult struct {
	res    queueResult
	paused bool
}

func (e *Engine) runFileQueueWith(ctx context.Context, st *runState, files []sourceFile, process func(context.Context, *runState, sourceFile) string) {
	job := st.job
	ar := st.ar
	parallel := e.jobFileParallelFor(job)
	readN := readConcurrency(0)
	if e.st != nil {
		readN = readConcurrency(e.st.Config().ReadConcurrency)
	}
	if e.logs != nil {
		e.logs.Info(ar.RunID, "本任务并行文件数：%d", parallel)
	}
	// Connection budget: real in-flight requests are bounded by
	// parallel × readN, so register the demand for an oversubscription
	// warning and release it when the queue drains.
	e.acquireConnCapacity(ar.RunID, parallel, readN)
	defer e.releaseConnCapacity(ar.RunID)

	queue := append([]sourceFile(nil), files...)
	buf := parallel
	if buf > len(files) {
		buf = len(files)
	}
	if buf < 1 {
		buf = 1
	}
	doneCh := make(chan jobQueueResult, buf)
	// resumeCh carries one-click resume requests for paused files. It is
	// buffered so the API handler never blocks on the scheduler.
	resumeCh := make(chan string, buf)
	ar.setResumeChan(resumeCh)
	defer ar.setResumeChan(nil)
	actionBuf := len(files) + parallel + 1
	if actionBuf < 2 {
		actionBuf = 2
	}
	retryCh := make(chan string, actionBuf)
	abandonCh := make(chan string, actionBuf)
	ar.setFileActionChannels(retryCh, abandonCh)
	defer ar.setFileActionChannels(nil, nil)
	running := 0
	// paused holds the files stopped in place, keyed by rel, so a resume
	// request can be matched back to its sourceFile.
	paused := map[string]sourceFile{}
	// failed holds files waiting for manual retry/abandon after the built-in
	// retry ladder was exhausted. retryQueue is the priority front used by
	// manual retries (FIFO among retried files, ahead of original waiting).
	failed := map[string]sourceFile{}
	var retryQueue []sourceFile

	startFile := func(f sourceFile) {
		rel := path.Join(f.relDir, f.entry.Name)
		fctx, cancel := context.WithCancelCause(ctx)
		ar.setFileCancel(rel, cancel)
		ar.beginFile(rel, f.entry.Name, f.entry.Size)
		running++
		go func(f sourceFile, rel string, fctx context.Context, cancel context.CancelCauseFunc) {
			defer cancel(nil)
			status := process(fctx, st, f)
			// A per-file stop while the task itself keeps running leaves the
			// file paused IN PLACE: it keeps its slot and its row, and a
			// resume request re-runs it from the checkpoint.
			pausedStop := status == "stopped" && ctx.Err() == nil
			doneCh <- jobQueueResult{
				res:    queueResult{f: f, rel: rel, status: status},
				paused: pausedStop,
			}
		}(f, rel, fctx, cancel)
	}

	updateRun := func() {
		snap := ar.Snapshot()
		if e.st != nil {
			_ = e.st.UpdateRun(ar.RunID, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes)
		}
	}
	for {
		for ctx.Err() == nil && running < parallel && (len(retryQueue) > 0 || len(queue) > 0) {
			var f sourceFile
			if len(retryQueue) > 0 {
				f = retryQueue[0]
				retryQueue = retryQueue[1:]
			} else {
				f = queue[0]
				queue = queue[1:]
			}
			startFile(f)
		}
		if ctx.Err() != nil {
			break
		}
		if running == 0 && len(paused) == 0 && len(failed) == 0 {
			break
		}
		select {
		case out := <-doneCh:
			res := out.res
			running--
			ar.clearFileCancel(res.rel)
			if out.paused && ctx.Err() == nil {
				// Keep the slot (running count already decremented, so give it
				// back by re-adding the file to `paused` only — the file does
				// not consume a concurrency slot while paused, which lets other
				// waiting files proceed; the row stays in the running tab).
				paused[res.rel] = res.f
				ar.pauseFile(res.rel, res.f, e.checkpointAccepted(res.f))
				if e.logs != nil {
					e.logs.Info(ar.RunID, "已停止（已接受分片保留，可点击续传）：%s", res.f.entry.Name)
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
			if status == "failed" {
				failed[res.rel] = res.f
			}
			updateRun()
		case rel := <-retryCh:
			f, ok := failed[rel]
			if !ok || ctx.Err() != nil {
				continue
			}
			delete(failed, rel)
			e.clearCooldown(job.ID, f.entry.FID)
			ar.removeFailedResult(false)
			ar.markQueuedForRetry(rel)
			retryQueue = append(retryQueue, f)
			updateRun()
		case rel := <-abandonCh:
			f, ok := failed[rel]
			if !ok || ctx.Err() != nil {
				continue
			}
			delete(failed, rel)
			ar.removeFailedResult(true)
			reason := ar.abandonFile(rel)
			if e.st != nil {
				_ = e.st.AddIgnoredFile(store.IgnoredFile{
					JobID: job.ID, SrcPath: f.src, SrcFID: f.entry.FID,
					Size: f.entry.Size, SrcUpdated: f.entry.Modified.UnixMilli(), Reason: reason,
				})
			}
			updateRun()
		case rel := <-resumeCh:
			f, ok := paused[rel]
			if !ok || ctx.Err() != nil {
				continue
			}
			delete(paused, rel)
			startFile(f)
		case <-ctx.Done():
			// Files that were paused (stopped in place) or actively running when
			// the task stops go to the resumable queue instead of "other".
			for rel, f := range paused {
				delete(paused, rel)
				ar.pausedFilesForget(rel)
				accepted := e.checkpointAccepted(f)
				ar.finishResumable(rel, accepted)
				if e.st != nil {
					_ = e.st.UpdateRunItemBySource(ar.RunID, f.src, "resumable", ar.fileProgress(rel), resumableDetail(accepted))
				}
			}
			// Wait for the in-flight attempts to return their results so no
			// goroutine is left writing into doneCh.
			for running > 0 {
				out := <-doneCh
				running--
				ar.clearFileCancel(out.res.rel)
				if out.res.status == "success" {
					ar.finishFile(out.res.rel, "success")
					ar.addResult("success", out.res.f.entry.Size)
				} else if out.res.status == "skipped" {
					ar.finishFile(out.res.rel, "skipped")
					ar.addResult("skipped", out.res.f.entry.Size)
				} else {
					accepted := e.checkpointAccepted(out.res.f)
					ar.finishResumable(out.res.rel, accepted)
					if e.st != nil {
						_ = e.st.UpdateRunItemBySource(ar.RunID, out.res.f.src, "resumable", ar.fileProgress(out.res.rel), resumableDetail(accepted))
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		ar.cancelQueued("任务已停止")
	}
	// Files still paused when the task ends are resumable too.
	for rel, f := range paused {
		accepted := e.checkpointAccepted(f)
		ar.finishResumable(rel, accepted)
		if e.st != nil {
			_ = e.st.UpdateRunItemBySource(ar.RunID, f.src, "resumable", ar.fileProgress(rel), resumableDetail(accepted))
		}
	}
	ar.clearPaused()
}

// pausedFilesForget drops one paused-file record (the task ended).
func (a *ActiveRun) pausedFilesForget(rel string) {
	a.mu.Lock()
	delete(a.pausedFiles, rel)
	a.mu.Unlock()
}

// HasCheckpoints reports whether a job still has resumable checkpoints.
// Cheap enough for the job list: it only resolves the job and scans the
// (small) checkpoint directory.
func (e *Engine) HasCheckpoints(jobID int64) bool {
	job, err := e.st.Job(jobID)
	if err != nil || e.dataDir == "" {
		return false
	}
	root := strings.TrimSuffix(job.SourcePath, "/") + "/"
	entries, err := os.ReadDir(filepath.Join(e.dataDir, checkpointDirName))
	if err != nil {
		return false
	}
	for _, en := range entries {
		if en.IsDir() || filepath.Ext(en.Name()) != ".json" {
			continue
		}
		cp, lerr := loadCheckpointFile(filepath.Join(e.dataDir, checkpointDirName, en.Name()))
		if lerr == nil && cp != nil && strings.HasPrefix(cp.SrcPath, root) {
			return true
		}
	}
	return false
}

// ClearCheckpoints drops every checkpoint belonging to a job ("从头开始").
// It walks the checkpoint directory and only removes entries whose source path
// lives under the job's Quark source root, so other jobs keep their resumable
// progress. Returns how many checkpoints were removed.
func (e *Engine) ClearCheckpoints(jobID int64) (int, error) {
	job, err := e.st.Job(jobID)
	if err != nil {
		return 0, fmt.Errorf("任务不存在")
	}
	if e.dataDir == "" {
		return 0, nil
	}
	root := strings.TrimSuffix(job.SourcePath, "/") + "/"
	d := filepath.Join(e.dataDir, checkpointDirName)
	entries, err := os.ReadDir(d)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, en := range entries {
		if en.IsDir() || filepath.Ext(en.Name()) != ".json" {
			continue
		}
		p := filepath.Join(d, en.Name())
		cp, lerr := loadCheckpointFile(p)
		if lerr != nil || cp == nil {
			continue
		}
		if !strings.HasPrefix(cp.SrcPath, root) {
			continue
		}
		if err := os.Remove(p); err == nil {
			removed++
		}
	}
	if removed > 0 {
		e.logs.Info(0, "任务「%s」从头开始：已清除 %d 个断点检查点", job.Name, removed)
	}
	return removed, nil
}

// checkpointFinalSize is the uploaded (washed) size recorded by a checkpoint.
func checkpointFinalSize(cp *transferCheckpoint) int64 {
	if cp == nil {
		return 0
	}
	if cp.WashPlan != nil && cp.WashPlan.FinalSize > 0 {
		return cp.WashPlan.FinalSize
	}
	return cp.Size
}

// checkpointAccepted reports how many parts a file's checkpoint has accepted
// (0 when the file has no checkpoint). Used only for the paused row's text.
func (e *Engine) checkpointAccepted(f sourceFile) int64 {
	if e.dataDir == "" {
		return 0
	}
	cp, err := loadCheckpoint(e.dataDir, checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli()))
	if err != nil || cp == nil {
		return 0
	}
	return cp.Accepted
}

func resumableDetail(accepted int64) string {
	if accepted > 0 {
		return fmt.Sprintf("任务已停止（已接受 %d 片，可续传）", accepted)
	}
	return "任务已停止（可续传）"
}

// stopStatus maps a canceled context to the queue outcome: a per-file stop
// requeues the file, while a task stop cancels it as "other".
func stopStatus(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), errFileStop) {
		return "stopped"
	}
	return "canceled"
}
