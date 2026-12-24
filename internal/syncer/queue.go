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
	// Avoid oversubscribing the node connection budget within this job: if
	// parallel × readN exceeds maxConn, converge readN automatically so every
	// active file keeps a fair share of connections.
	if budget := currentMaxConn(); budget > 0 && parallel*readN > budget {
		clamped := budget / parallel
		if clamped < 1 {
			clamped = 1
		}
		if clamped < readN {
			if e.logs != nil {
				e.logs.Warn(ar.RunID, "并行 %d × 读并发 %d 超过连接上限 %d，读并发自动收敛为 %d",
					parallel, readN, budget, clamped)
			}
			readN = clamped
		}
	}
	ar.setJobReadN(readN)
	defer ar.setJobReadN(0)
	attemptSem := make(chan struct{}, parallel)
	ar.setAttemptSem(attemptSem)
	defer ar.setAttemptSem(nil)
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
	retryCh := make(chan string, buf)
	ar.setRetryCh(retryCh)
	defer ar.setRetryCh(nil)
	running := 0  // parallel slots held by files currently allowed to run
	inflight := 0 // goroutines still alive (includes files waiting to retry)
	held := map[string]bool{}
	// paused holds the files stopped in place, keyed by rel, so a resume
	// request can be matched back to its sourceFile.
	paused := map[string]sourceFile{}

	startFile := func(f sourceFile) {
		rel := path.Join(f.relDir, f.entry.Name)
		fctx, cancel := context.WithCancelCause(ctx)
		ar.setFileCancel(rel, cancel)
		ar.beginFile(rel, f.entry.Name, f.entry.Size)
		running++
		inflight++
		held[rel] = true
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

	for {
		for ctx.Err() == nil && running < parallel && len(queue) > 0 {
			f := queue[0]
			queue = queue[1:]
			startFile(f)
		}
		if inflight == 0 && len(paused) == 0 {
			break
		}
		select {
		case out := <-doneCh:
			res := out.res
			inflight--
			if held[res.rel] {
				delete(held, res.rel)
				running--
			}
			ar.clearFileCancel(res.rel)
			if out.paused && ctx.Err() == nil {
				// The slot is already released; keep only the paused row.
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
			snap := ar.Snapshot()
			if e.st != nil {
				_ = e.st.UpdateRun(ar.RunID, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes)
			}
		case rel := <-retryCh:
			// Retry backoff releases the parallel slot for queued files; the
			// retrying goroutine stays alive and re-enters through the
			// attempt semaphore when its delay expires.
			if held[rel] {
				delete(held, rel)
				running--
			}
		case rel := <-resumeCh:
			f, ok := paused[rel]
			if !ok || ctx.Err() != nil {
				continue
			}
			delete(paused, rel)
			startFile(f)
		case <-ctx.Done():
			// Task stopped with files still paused: give them back as canceled
			// so the queue can drain (nothing will resume them any more).
			for rel := range paused {
				delete(paused, rel)
				ar.pausedFilesForget(rel)
				ar.finishFile(rel, "canceled")
			}
			// Wait for every in-flight goroutine (including retrying ones) to
			// return so no goroutine is left writing into doneCh.
			for inflight > 0 {
				select {
				case out := <-doneCh:
					inflight--
					if held[out.res.rel] {
						delete(held, out.res.rel)
						running--
					}
					ar.clearFileCancel(out.res.rel)
					ar.finishFile(out.res.rel, "canceled")
				case <-retryCh:
				}
			}
			running = 0
		}
	}
	if ctx.Err() != nil {
		ar.cancelQueued("任务已停止")
	}
	// Files still paused when the task ends are reported as canceled.
	for rel := range paused {
		ar.finishFile(rel, "canceled")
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

// stopStatus maps a canceled context to the queue outcome: a per-file stop
// requeues the file, while a task stop cancels it as "other".
func stopStatus(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), errFileStop) {
		return "stopped"
	}
	return "canceled"
}
