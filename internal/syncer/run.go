package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/wash"
)

type sourceFile struct {
	entry    quark.Entry
	parentID string
	relDir   string
	src      string
}

// filterIgnoredFiles removes source files whose path+size+mtime fingerprint
// matches a user-abandoned record. A changed source file is kept again.
func filterIgnoredFiles(files []sourceFile, ignored map[string]store.IgnoredFile) ([]sourceFile, []string) {
	kept := make([]sourceFile, 0, len(files))
	var skipped []string
	for _, f := range files {
		if ig, ok := ignored[f.src]; ok && ig.Size == f.entry.Size && ig.SrcUpdated == f.entry.Modified.UnixMilli() {
			skipped = append(skipped, f.src)
			continue
		}
		kept = append(kept, f)
	}
	return kept, skipped
}

type runState struct {
	engine *Engine
	job    *store.Job
	ar     *ActiveRun
	q      *quark.Client
	c      *cloud189.Client

	targetRootID string

	mu          sync.Mutex
	dirIDs      map[string]string
	casNames    map[string]map[string]bool
	casStems    map[string]map[string]string
	casEpisodes map[string]map[string]string

	// srcRootID is the FID of the job's source root (never deleted).
	srcRootID string
	// ledger records every scanned video and whether its CAS was generated;
	// the cleanup gate and bottom-up folder removal consult it.
	ledger *dirLedger
}

func (e *Engine) execute(ctx context.Context, ar *ActiveRun, job *store.Job) {
	status := "success"
	errMsg := ""
	var fatal error
	defer func() {
		if fatal != nil {
			errMsg = fatal.Error()
			status = "failed"
		}
		if ctx.Err() != nil {
			status = "canceled"
		}
		snap := ar.Snapshot()
		if status == "success" && snap.Failed > 0 {
			if snap.OK+snap.Skipped > 0 {
				status = "partial"
			} else {
				status = "failed"
			}
		}
		// Remove the active entry before writing the terminal run status so
		// pollers that see a finished run cannot race a 409 "still running"
		// on immediate delete/restart.
		e.mu.Lock()
		delete(e.active, job.ID)
		e.mu.Unlock()
		_ = e.st.FinishRun(ar.RunID, status, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes, errMsg)
		e.saveTransferSnapshot(ar, job, status, errMsg)
		ar.mu.Lock()
		ar.done = true
		ar.progress = 100
		ar.mu.Unlock()
		switch status {
		case "success":
			e.logs.Info(ar.RunID, "任务「%s」完成：成功 %d，跳过 %d，失败 %d，流量 %s",
				job.Name, snap.OK, snap.Skipped, snap.Failed, humanBytes(snap.Bytes))
		case "canceled":
			e.logs.Warn(ar.RunID, "任务「%s」已停止", job.Name)
		default:
			e.logs.Error(ar.RunID, "任务「%s」结束（%s）：成功 %d，跳过 %d，失败 %d %s",
				job.Name, status, snap.OK, snap.Skipped, snap.Failed, errMsg)
		}
	}()

	q, qerr := e.QuarkForJob(job)
	c, cerr := e.TianyiForJob(job)
	if qerr != nil {
		fatal = qerr
		return
	}
	if cerr != nil {
		fatal = cerr
		return
	}
	if q == nil || c == nil {
		fatal = errors.New("云盘客户端未初始化")
		return
	}
	if strings.TrimSpace(q.Cookie()) == "" || !strings.Contains(q.Cookie(), "=") {
		fatal = errors.New("未配置夸克 Cookie")
		return
	}
	if err := e.ensureTianyiForJob(ctx, c, job); err != nil {
		fatal = err
		return
	}

	// Source and target directories must already exist (an empty directory is
	// fine); only sub-directories mirrored below the source are auto-created.
	targetRootID, err := c.ResolveDir(ctx, job.TargetPath)
	if err != nil {
		fatal = fmt.Errorf("天翼目标目录不可用（需先创建）: %w", err)
		return
	}
	st := &runState{
		engine:       e,
		job:          job,
		ar:           ar,
		q:            q,
		c:            c,
		targetRootID: targetRootID,
		dirIDs:       map[string]string{"": targetRootID},
		casNames:     map[string]map[string]bool{},
		casEpisodes:  map[string]map[string]string{},
	}

	rootFID, err := q.ResolvePath(ctx, job.SourcePath)
	if err != nil {
		fatal = fmt.Errorf("夸克源目录不存在: %w", err)
		return
	}
	st.srcRootID = rootFID
	if strings.TrimSpace(job.IncludeRules) != "" {
		e.logs.Info(ar.RunID, "包含规则：%s（文件名包含任一关键词才传输；不匹配的视频保留在夸克源）", job.IncludeRules)
	}
	files, err := e.scan(ctx, q, rootFID, job)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		fatal = fmt.Errorf("扫描夸克目录失败: %w", err)
		return
	}
	// Skip files the user explicitly abandoned in a previous run (same
	// path+size+mtime fingerprint); a changed source file is eligible again.
	if ignored, ierr := e.st.IgnoredFiles(job.ID); ierr == nil && len(ignored) > 0 {
		var skipped []string
		files, skipped = filterIgnoredFiles(files, ignored)
		for _, src := range skipped {
			e.logs.Info(ar.RunID, "跳过已放弃文件：%s", src)
		}
	}
	videoExts := job.Exts
	if strings.TrimSpace(videoExts) == "" {
		videoExts = defaultVideoExts
	}
	st.ledger = ledgerFromScan(files, videoExts, e.st)
	pendingFiles, preSkipped := e.prefilterCompletedFiles(ctx, st, files)
	if preSkipped > 0 {
		e.logs.Info(ar.RunID, "跳过 %d 个已存在完成记录/同名 CAS 的文件（不进入运行队列）", preSkipped)
	}
	files = pendingFiles
	ar.setTotal(len(files))
	ar.initFiles(files, e.jobFileParallelFor(job))
	// 续传：把每个文件的检查点进度预置到行上（进度条不从 0 起跳），并告诉
	// 用户这一轮有多少文件是「接着上次传」的。已完成（在 done 清单里）的
	// 文件已被 scan 排除，不会出现在这里。
	if ar.resumeOnly {
		cpFiles := 0
		for _, f := range files {
			if cp, _ := loadCheckpoint(e.dataDir, checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())); cp != nil && cp.Accepted > 0 {
				cpFiles++
				rel := path.Join(f.relDir, f.entry.Name)
				ar.seedResumeProgress(rel, cp.Accepted, cp.SliceSize, checkpointFinalSize(cp))
			}
		}
		e.logs.Info(ar.RunID, "续传：%d 个文件有断点（已传分片不重传），其余 %d 个从头传输",
			cpFiles, len(files)-cpFiles)
	}
	_ = e.st.UpdateRun(ar.RunID, len(files), 0, 0, 0, 0)
	e.logs.Info(ar.RunID, "共 %d 个待处理文件", len(files))
	if len(files) == 0 {
		// No new videos: still try to settle already-processed folders.
		if ctx.Err() == nil && job.DeleteSource && job.CleanupDirs && !job.ExternalGate {
			e.cleanupSourceDirs(ctx, st, rootFID, st.ledger)
		}
		return
	}

	// Files stream in parallel with the job's own parallel limit; a stalled
	// or retrying file never blocks the rest of the queue, and a manually
	// stopped file returns to the waiting queue tail.
	e.runFileQueue(ctx, st, files)

	// Bottom-up source folder cleanup (simple deterministic mode). External
	// gated jobs instead delete only CAS-completed files once a linked share
	// task reports complete.
	if ctx.Err() == nil && !job.ExternalGate && job.DeleteSource && job.CleanupDirs {
		e.cleanupSourceDirs(ctx, st, rootFID, st.ledger)
	}
}

// prefilterCompletedFiles removes files already covered by a done record or
// (when SkipExistingCAS is on) an existing same-name target CAS before they
// enter the live queue, so already-transferred gated sources never flash as
// running/queued again. Completed files still mark their ledger entry as CAS
// and non-gated deleteSource jobs still remove the source.
func (e *Engine) prefilterCompletedFiles(ctx context.Context, st *runState, files []sourceFile) ([]sourceFile, int) {
	job := st.job
	pending := make([]sourceFile, 0, len(files))
	loadedCAS := map[string]bool{}
	// Episode-level matching is reserved for externally gated follow tasks.
	// Ordinary tasks keep same-name CAS matching so different versions coexist.
	matchEpisode := job.ExternalGate && job.SkipExistingCAS
	pendingEpisodes := map[string]string{}
	skipped := 0
	for _, f := range files {
		rel := path.Join(f.relDir, f.entry.Name)
		done, _ := e.st.IsDone(job.ID, f.src, f.entry.Size, f.entry.Modified.UnixMilli())
		if !done && job.SkipExistingCAS {
			if !loadedCAS[f.relDir] {
				if dirID, err := st.targetDir(ctx, f.relDir); err == nil {
					if lerr := st.loadCASNames(ctx, dirID, f.relDir); lerr == nil {
						loadedCAS[f.relDir] = true
					}
				}
			}
			if loadedCAS[f.relDir] {
				if actual, _, ok := st.findCASForFile(f.relDir, f.entry.Name, matchEpisode); ok {
					done = true
					targetPath := "/" + strings.TrimPrefix(path.Join(job.TargetPath, f.relDir, actual), "/")
					_ = e.st.MarkDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli(), actual)
				}
			}
		}
		if done {
			skipped++
			if st.ledger != nil {
				st.ledger.markCAS(rel)
			}
			if job.DeleteSource && !job.ExternalGate && st.q != nil {
				if err := st.q.Delete(ctx, f.entry.FID); err != nil {
					e.logs.Warn(st.ar.RunID, "跳过已完成源文件，但删除夸克源文件失败 %s: %v", f.entry.Name, shortErr(err))
				} else {
					e.logs.Info(st.ar.RunID, "已删除夸克源文件：%s", f.entry.Name)
				}
			}
			continue
		}
		if matchEpisode {
			if key, ok := episodeCASKey(f.relDir, f.entry.Name); ok {
				composite := f.relDir + "\x00" + key
				if prev, exists := pendingEpisodes[composite]; exists {
					e.logs.Info(st.ar.RunID, "跳过同目录同剧集重复版本：%s（已有待处理文件 %s）", f.entry.Name, prev)
					skipped++
					continue
				}
				pendingEpisodes[composite] = f.entry.Name
			}
		}
		pending = append(pending, f)
	}
	return pending, skipped
}

func (e *Engine) ensureTianyi(ctx context.Context, c *cloud189.Client) error {
	return e.ensureTianyiForJob(ctx, c, nil)
}

func (e *Engine) ensureTianyiForJob(ctx context.Context, c *cloud189.Client, job *store.Job) error {
	if c.LoggedIn() {
		return nil
	}
	username, password := "", ""
	if job != nil && job.TianyiAccountID > 0 {
		if a, err := e.st.CloudAccount(job.TianyiAccountID); err == nil {
			username, password = a.Username, a.Password
		}
	} else {
		cfg := e.st.Config()
		username, password = cfg.TianyiUsername, cfg.TianyiPassword
	}
	if username == "" || password == "" {
		return errors.New("未配置天翼账号，请在账号管理中登录")
	}
	loginCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := c.Login(loginCtx, ""); err != nil {
		var capErr *cloud189.CaptchaRequired
		if errors.As(err, &capErr) {
			return errors.New("天翼登录需要验证码，请在账号管理中手动登录一次")
		}
		return fmt.Errorf("天翼登录失败: %w", err)
	}
	return nil
}

func (e *Engine) scan(ctx context.Context, q *quark.Client, rootFID string, job *store.Job) ([]sourceFile, error) {
	var out []sourceFile
	var walk func(fid, rel string) error
	walk = func(fid, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			return err
		}
		for _, en := range entries {
			if en.IsDir {
				if err := walk(en.FID, path.Join(rel, en.Name)); err != nil {
					return err
				}
				continue
			}
			if en.Size <= 0 || isIgnorable(en.Name) || !allowedExt(en.Name, job.Exts) ||
				!MatchInclude(en.Name, job.IncludeRules) {
				continue
			}
			out = append(out, sourceFile{
				entry:    en,
				parentID: fid,
				relDir:   rel,
				src:      "/" + strings.TrimPrefix(path.Join(job.SourcePath, rel, en.Name), "/"),
			})
		}
		return nil
	}
	if err := walk(rootFID, ""); err != nil {
		return nil, err
	}
	return out, nil
}

func (st *runState) targetDir(ctx context.Context, rel string) (string, error) {
	st.mu.Lock()
	if id, ok := st.dirIDs[rel]; ok {
		st.mu.Unlock()
		return id, nil
	}
	st.mu.Unlock()
	parent := path.Dir(rel)
	if parent == "." {
		parent = ""
	}
	parentID, err := st.targetDir(ctx, parent)
	if err != nil {
		return "", err
	}
	name := path.Base(rel)
	found, err := st.c.Find(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	if found != nil && found.IsDir {
		st.mu.Lock()
		st.dirIDs[rel] = found.ID
		st.mu.Unlock()
		return found.ID, nil
	}
	if found != nil {
		return "", fmt.Errorf("目标目录 %s 已存在同名文件", rel)
	}
	id, err := st.c.Mkdir(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	st.dirIDs[rel] = id
	st.mu.Unlock()
	return id, nil
}

// resolveExistingDir resolves an existing target subdirectory without
// creating it. It is used by the monitor's read-only has-work scan.
func (st *runState) resolveExistingDir(ctx context.Context, rel string) (string, error) {
	st.mu.Lock()
	if id, ok := st.dirIDs[rel]; ok {
		st.mu.Unlock()
		return id, nil
	}
	st.mu.Unlock()
	parent := path.Dir(rel)
	if parent == "." {
		parent = ""
	}
	parentID, err := st.resolveExistingDir(ctx, parent)
	if err != nil {
		return "", err
	}
	found, err := st.c.Find(ctx, parentID, path.Base(rel))
	if err != nil {
		return "", err
	}
	if found == nil || !found.IsDir {
		return "", fmt.Errorf("目标目录不存在: %s", rel)
	}
	st.mu.Lock()
	if st.dirIDs == nil {
		st.dirIDs = map[string]string{}
	}
	st.dirIDs[rel] = found.ID
	st.mu.Unlock()
	return found.ID, nil
}

// findCAS returns the actual existing CAS file name in relDir matching
// casName. Same-name CAS (same stem ignoring video extension, e.g.
// a.mp4.cas and a.mkv.cas) match each other.
func (st *runState) findCAS(relDir, casName string) (string, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	set := st.casNames[relDir]
	if len(set) == 0 {
		return "", false
	}
	if set[casName] && cas.IsName(casName) {
		return casName, true
	}
	stem := cas.Stem(casName)
	if stems := st.casStems[relDir]; stems != nil {
		if actual := stems[stem]; actual != "" {
			return actual, true
		}
	}
	for name := range set {
		if cas.IsName(name) && cas.SameName(name, casName) {
			return name, true
		}
	}
	return "", false
}

// findEpisodeCAS looks up an existing TV episode CAS in the same target
// directory, ignoring quality/codec/release-group naming variants.
func (st *runState) findEpisodeCAS(relDir, sourceName string) (string, bool) {
	key, ok := episodeCASKey(relDir, sourceName)
	if !ok {
		return "", false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if m := st.casEpisodes[relDir]; m != nil {
		if actual := m[key]; actual != "" {
			return actual, true
		}
	}
	return "", false
}

// findCASForFile first tries the original same-name CAS match, then (only when
// allowed) the series-episode identity match.
func (st *runState) findCASForFile(relDir, sourceName string, matchEpisode bool) (actual string, sameName bool, ok bool) {
	casName := cas.FileName(sourceName)
	if actual, ok := st.findCAS(relDir, casName); ok {
		return actual, true, true
	}
	if matchEpisode {
		if actual, ok := st.findEpisodeCAS(relDir, sourceName); ok {
			return actual, false, true
		}
	}
	return "", false, false
}

func (st *runState) casExists(relDir, casName string) bool {
	_, ok := st.findCAS(relDir, casName)
	return ok
}

func (st *runState) markCAS(relDir, casName string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.casNames == nil {
		st.casNames = map[string]map[string]bool{}
	}
	if st.casNames[relDir] == nil {
		st.casNames[relDir] = map[string]bool{}
	}
	st.casNames[relDir][casName] = true
	if st.casStems == nil {
		st.casStems = map[string]map[string]string{}
	}
	if st.casStems[relDir] == nil {
		st.casStems[relDir] = map[string]string{}
	}
	st.casStems[relDir][cas.Stem(casName)] = casName
	if key, ok := episodeCASKey(relDir, sourceNameFromCASName(casName)); ok {
		if st.casEpisodes == nil {
			st.casEpisodes = map[string]map[string]string{}
		}
		if st.casEpisodes[relDir] == nil {
			st.casEpisodes[relDir] = map[string]string{}
		}
		if st.casEpisodes[relDir][key] == "" {
			st.casEpisodes[relDir][key] = casName
		}
	}
}

// loadCASNames primes the per-directory CAS name set (thread-safe).
func (st *runState) loadCASNames(ctx context.Context, dirID, relDir string) error {
	st.mu.Lock()
	_, ok := st.casNames[relDir]
	st.mu.Unlock()
	if ok {
		return nil
	}
	entries, err := st.c.List(ctx, dirID)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	stems := map[string]string{}
	episodes := map[string]string{}
	for _, en := range entries {
		if !en.IsDir && cas.IsName(en.Name) {
			set[en.Name] = true
			stems[cas.Stem(en.Name)] = en.Name
			if key, ok := episodeCASKey(relDir, sourceNameFromCASName(en.Name)); ok {
				if cur := episodes[key]; cur == "" || en.Name < cur {
					episodes[key] = en.Name
				}
			}
		}
	}
	st.mu.Lock()
	if _, ok := st.casNames[relDir]; !ok {
		st.casNames[relDir] = set
	}
	if st.casStems == nil {
		st.casStems = map[string]map[string]string{}
	}
	if _, ok := st.casStems[relDir]; !ok {
		st.casStems[relDir] = stems
	}
	if st.casEpisodes == nil {
		st.casEpisodes = map[string]map[string]string{}
	}
	if _, ok := st.casEpisodes[relDir]; !ok {
		st.casEpisodes[relDir] = episodes
	}
	st.mu.Unlock()
	return nil
}

// processFile streams one video to 189 (download and upload overlap), then
// writes its .cas and cleans up the real files on both sides.
func (e *Engine) processFile(ctx context.Context, st *runState, f sourceFile) string {
	job := st.job
	ar := st.ar
	casName := cas.FileName(f.entry.Name)
	rel := path.Join(f.relDir, f.entry.Name)
	// Pure computation (no directory id needed), so it can be resolved before
	// any Tianyi call: failEarly below needs it for the run record.
	targetPath := "/" + strings.TrimPrefix(path.Join(job.TargetPath, f.relDir, casName), "/")
	itemID := int64(0)

	// stopOutcome handles a stop that lands before/while the transfer runs:
	// a per-file stop pauses the file in place (resume one click away), a task
	// stop cancels; neither counts as a failure.
	stopOutcome := func(reason string) string {
		sts := stopStatus(ctx)
		accepted := int64(0)
		if cp, _ := loadCheckpoint(e.dataDir, checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())); cp != nil && cp.Accepted > 0 {
			accepted = cp.Accepted
		}
		msg := "已停止"
		itemStatus := "canceled"
		if sts == "stopped" {
			if reason != "" {
				msg += "：" + reason
			}
			if accepted > 0 {
				msg += fmt.Sprintf("（已接受 %d 片，点击续传继续）", accepted)
			} else {
				msg += "（点击续传继续）"
			}
		} else {
			itemStatus = "resumable"
			if accepted > 0 {
				msg = fmt.Sprintf("任务已停止（已接受 %d 片，可续传）", accepted)
			} else {
				msg = "任务已停止（可续传）"
			}
		}
		ar.setFileDetail(rel, msg, "")
		if itemID == 0 && e.st != nil {
			itemID, _ = e.st.AddRunItem(ar.RunID, f.entry.Name, f.src, targetPath, f.entry.Size)
		}
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, itemStatus, ar.fileProgress(rel), msg, true)
		}
		return sts
	}

	// failEarly records a failure raised BEFORE the run item exists (target
	// directory preparation, directory listing). Those paths used to return
	// "failed" with only a log line: no reason on the file row and no entry at
	// all in the run record.
	failEarly := func(msg string) string {
		if itemID == 0 && e.st != nil {
			itemID, _ = e.st.AddRunItem(ar.RunID, f.entry.Name, f.src, targetPath, f.entry.Size)
		}
		ar.setFileDetail(rel, msg, "prepare")
		e.logs.Error(ar.RunID, "%s: %s", f.entry.Name, msg)
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, "failed", ar.Snapshot().Progress, msg, true)
		}
		return "failed"
	}

	ar.setFileDetail(rel, "准备目标目录…", "prepare")
	dirID, err := st.targetDir(ctx, f.relDir)
	if err != nil {
		if ctx.Err() != nil {
			return stopOutcome("")
		}
		return failEarly("准备目标目录失败: " + err.Error())
	}
	ar.setFileDetail(rel, "读取目标目录文件列表…", "prepare")
	if lerr := st.loadCASNames(ctx, dirID, f.relDir); lerr != nil {
		if ctx.Err() != nil {
			return stopOutcome("")
		}
		return failEarly("读取天翼目录失败: " + lerr.Error())
	}

	ar.setFileDetail(rel, "检查同步记录…", "prepare")
	done, err := e.st.FindDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli())
	if err != nil {
		e.logs.Warn(ar.RunID, "读取同步记录失败: %v", err)
	}
	if done == nil {
		if ok, _ := e.st.IsDone(job.ID, f.src, f.entry.Size, f.entry.Modified.UnixMilli()); ok {
			done = &store.Done{SrcPath: f.src, TargetPath: targetPath, Size: f.entry.Size, SrcUpdated: f.entry.Modified.UnixMilli(), CASName: casName}
		}
	}
	matchedCAS, sameNameCAS, hasCAS := st.findCASForFile(f.relDir, f.entry.Name, job.ExternalGate)

	if hasCAS && (done != nil || job.SkipExistingCAS) {
		skipTarget := targetPath
		skipName := casName
		if matchedCAS != "" {
			skipName = matchedCAS
			skipTarget = "/" + strings.TrimPrefix(path.Join(job.TargetPath, f.relDir, matchedCAS), "/")
		}
		skipDetail := "目标已有同剧集 CAS"
		if sameNameCAS {
			skipDetail = "目标已有同名 CAS"
		}
		if done == nil {
			_ = e.st.MarkDone(job.ID, f.src, skipTarget, f.entry.Size, f.entry.Modified.UnixMilli(), skipName)
		}
		if st.ledger != nil {
			st.ledger.markCAS(rel)
		}
		if itemID == 0 && e.st != nil {
			itemID, _ = e.st.AddRunItem(ar.RunID, f.entry.Name, f.src, skipTarget, f.entry.Size)
			if itemID > 0 {
				_ = e.st.UpdateRunItem(itemID, "skipped", 100, skipDetail, true)
			}
		}
		e.logs.Info(ar.RunID, "跳过（%s %s）：%s", skipDetail, skipName, f.src)
		if job.DeleteSource && !job.ExternalGate {
			if derr := st.q.Delete(ctx, f.entry.FID); derr != nil {
				e.logs.Warn(ar.RunID, "跳过处理，但删除夸克源文件失败 %s: %v", f.entry.Name, derr)
			} else {
				e.logs.Info(ar.RunID, "已删除夸克源文件：%s", f.entry.Name)
			}
		}
		return "skipped"
	}

	itemID, err = e.st.AddRunItem(ar.RunID, f.entry.Name, f.src, targetPath, f.entry.Size)
	if err != nil {
		e.logs.Warn(ar.RunID, "写入运行记录失败: %v", err)
	}
	fail := func(msg string) string {
		ar.setFileDetail(rel, msg, "")
		e.logs.Error(ar.RunID, "%s: %s", f.entry.Name, msg)
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, "failed", ar.Snapshot().Progress, msg, true)
		}
		return "failed"
	}

	e.logs.Info(ar.RunID, "开始处理：%s（%s）", f.src, humanBytes(f.entry.Size))
	sliceSize := cas.SliceSize(f.entry.Size)
	if v := os.Getenv("Q2T_SLICE_SIZE"); v != "" {
		var custom int64
		if _, err := fmt.Sscan(v, &custom); err == nil && custom > 0 {
			sliceSize = custom
			e.logs.Warn(ar.RunID, "使用环境变量覆盖分片大小: %s", humanBytes(sliceSize))
		}
	}
	ar.setFileDetail(rel, "", "stream")

	var lastLog time.Time
	onProgress := func(down, up int64, downSpeed, upSpeed float64) {
		ar.updateFile(rel, down, up, downSpeed, upSpeed)
		ar.setFileDetail(rel, fmt.Sprintf("⬇ %s / %s · %s　⬆ %s · %s",
			humanBytes(down), humanBytes(f.entry.Size), humanSpeed(downSpeed),
			humanBytes(up), humanSpeed(upSpeed)), "stream")
		if time.Since(lastLog) >= uploadLogInterval() {
			lastLog = time.Now()
			e.logs.Info(ar.RunID, "传输进度：⬇ %s / %s · %s　⬆ %s · %s",
				humanBytes(down), humanBytes(f.entry.Size), humanSpeed(downSpeed),
				humanBytes(up), humanSpeed(upSpeed))
		}
	}

	cooldown := time.Duration(0)
	if e.st != nil {
		cooldown = time.Duration(e.st.Config().FailCooldownMinutes) * time.Minute
	}
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	if e.inCooldown(job.ID, f.entry.FID) {
		left := e.cooldownLeft(job.ID, f.entry.FID, cooldown)
		e.logs.Warn(ar.RunID, "跳过（失败冷却中，剩余 %s）：%s", left.Round(time.Second), f.entry.Name)
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, "skipped", 0, "失败冷却中", true)
		}
		return "skipped"
	}

	// Fingerprint washing: append a deterministic Beijing-time tail to the
	// stream so the entity, digests and .cas all describe the washed file.
	// The plan is built once per file (reused across retries); disabled by
	// default in the global settings.
	var washPlan *wash.Plan
	if e.st != nil {
		p, werr := washPlanFor(e.st.Config(), st.job, f.entry.Name, f.entry.Size, f.entry.Modified.UnixMilli(), time.Now())
		if werr != nil {
			return fail("生成洗码计划失败: " + werr.Error())
		}
		if p != nil {
			washPlan = p
			e.logs.Info(ar.RunID, "传输洗码：%s（+%d B · 最终 %s · 时间 %s）",
				f.entry.Name, len(p.Tail), humanBytes(p.FinalSize), p.Stamp)
		}
	}

	sourceGone := func() string {
		msg := "源文件已从夸克删除，已跳过"
		if st.ledger != nil {
			st.ledger.markVanished(rel)
		}
		ar.setFileDetail(rel, msg, "")
		e.logs.Warn(ar.RunID, "%s: %s", f.entry.Name, msg)
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, "skipped", 0, msg, true)
		}
		return "skipped"
	}
	cleanupUploaded := func(res *streamResult) {
		if res == nil || res.UploadedID == "" {
			return
		}
		if derr := st.c.DeleteFile(context.Background(), res.UploadedID, f.entry.Name); derr != nil {
			e.logs.Warn(ar.RunID, "清理天翼实体文件失败: %v", derr)
		}
	}

	res, err := e.streamFileWithRetry(ctx, ar, st.q, st.c, f, dirID, sliceSize, job.Threads, washPlan, onProgress)
	if err != nil {
		if errors.Is(err, errSourceMissing) {
			return sourceGone()
		}
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return stopOutcome("")
		}
		e.markCooldown(job.ID, f.entry.FID, cooldown)
		ar.setFileDetail(rel, "失败："+shortErr(err), "")
		return fail("传输失败（已冷却 " + cooldown.String() + " 后再自动重试）: " + shortErr(err))
	}
	// Cancellation after the pipeline committed the upload but before the CAS
	// was written: drop the uploaded entity and requeue/cancel cleanly.
	if ctx.Err() != nil {
		cleanupUploaded(res)
		return stopOutcome("")
	}
	// The file may have been removed from Quark while its bytes were already
	// uploaded but before the CAS was written: drop the uploaded entity and
	// skip it without CAS/done record/source deletion.
	if sourceMissing(ctx, st.q, f) {
		cleanupUploaded(res)
		return sourceGone()
	}
	if res.UploadedID == "" {
		return fail("提交上传成功但未返回文件 ID")
	}
	if res.Rapid {
		ar.setRapid(true)
	}
	ar.setFileSpeeds(rel, 0, 0)
	ar.setFileDetail(rel, "生成 CAS 中", "cas")
	ar.setFileProgress(rel, 95)

	casSlice := sliceSize
	if res.SliceSize > 0 {
		casSlice = res.SliceSize // the size the endpoint actually accepted
	}
	info := buildCASInfo(f.entry.Name, f.entry.Size, res, casSlice, washPlan)
	casEntry, err := e.uploadCAS(ctx, st.c, dirID, f.entry.Name, info)
	if err != nil {
		// The real file was uploaded but is unusable without its CAS; remove
		// it so a failed run does not waste cloud space. The Quark source is kept.
		if cleanupErr := st.c.DeleteFile(context.Background(), res.UploadedID, f.entry.Name); cleanupErr != nil {
			e.logs.Warn(ar.RunID, "生成 CAS 失败后清理天翼实体文件也失败: %v", cleanupErr)
		}
		if ctx.Err() != nil {
			return stopOutcome("")
		}
		return fail("生成 CAS 失败: " + shortErr(err))
	}
	// A stop that landed while the CAS was being uploaded must not leave a
	// .cas behind: remove the CAS and the uploaded entity, then requeue.
	if ctx.Err() != nil {
		if casEntry != nil && casEntry.ID != "" {
			if derr := st.c.DeleteFile(context.Background(), casEntry.ID, casName); derr != nil {
				e.logs.Warn(ar.RunID, "停止后清理 CAS 文件失败: %v", derr)
			}
		}
		cleanupUploaded(res)
		return stopOutcome("")
	}
	// Past this point the CAS exists; the file is no longer stoppable as a
	// half-finished attempt and finishes its cleanup quickly.
	ar.clearFileCancel(rel)
	st.markCAS(f.relDir, casName)
	ar.setFileProgress(rel, 97)
	e.logs.Info(ar.RunID, "已生成 CAS：%s", casName)

	cleanupCtx := ctx
	if cleanupCtx.Err() != nil {
		cleanupCtx = context.Background()
	}
	if err := st.c.DeleteFile(cleanupCtx, res.UploadedID, f.entry.Name); err != nil {
		return fail("删除天翼源文件失败: " + shortErr(err))
	}
	e.logs.Info(ar.RunID, "已删除天翼源文件，仅保留 %s", casName)

	if err := e.st.MarkDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli(), casName); err != nil {
		e.logs.Warn(ar.RunID, "写入同步记录失败: %v", err)
	}

	if job.DeleteSource && !job.ExternalGate {
		if err := st.q.Delete(ctx, f.entry.FID); err != nil {
			e.logs.Warn(ar.RunID, "传输完成，但删除夸克源文件失败 %s: %v", f.entry.Name, err)
		} else {
			e.logs.Info(ar.RunID, "已删除夸克源文件：%s", f.entry.Name)
		}
	}
	if st.ledger != nil {
		st.ledger.markCAS(path.Join(f.relDir, f.entry.Name))
	}
	ar.setFileProgress(rel, 100)
	e.clearCooldown(job.ID, f.entry.FID)
	if itemID > 0 {
		_ = e.st.FinishRunItem(itemID, "success", "", res.Rapid, res.DownSpeed, res.UpSpeed)
	}
	return "success"
}

// washPlanFor builds the per-file wash plan when the job enables washing.
// It returns (nil, nil) when washing is disabled for the job. Tail length
// comes from the node's wash settings; out-of-range values fall back to the
// default length.
func washPlanFor(cfg store.Config, job *store.Job, name string, size, mtime int64, now time.Time) (*wash.Plan, error) {
	if job == nil || !job.WashEnabled {
		return nil, nil
	}
	tail := cfg.WashBytes
	if tail < wash.MinTailBytes || tail > wash.MaxTailBytes {
		tail = wash.DefaultTailBytes
	}
	return wash.NewPlan(size, name, mtime, tail, now)
}

// streamETA estimates the longer of the remaining download / upload times.
func streamETA(size, down, up int64, downSpeed, upSpeed float64) int64 {
	remDown := size - down
	remUp := size - up
	if remDown < 0 {
		remDown = 0
	}
	if remUp < 0 {
		remUp = 0
	}
	if remDown == 0 && remUp == 0 {
		return 0
	}
	var etaD, etaU int64 = -1, -1
	if downSpeed >= 1 {
		etaD = int64(float64(remDown)/downSpeed) + 1
	}
	if upSpeed >= 1 {
		etaU = int64(float64(remUp)/upSpeed) + 1
	}
	switch {
	case etaD < 0 && etaU < 0:
		return -1
	case etaD < 0:
		return etaU
	case etaU < 0:
		return etaD
	case etaD > etaU:
		return etaD
	default:
		return etaU
	}
}

// uploadLogInterval is how often the transfer phase writes a progress line
// to the run log (a variable so tests can shrink it).
func uploadLogInterval() time.Duration {
	if v := os.Getenv("Q2T_UPLOAD_LOG_INTERVAL"); v != "" {
		var sec int
		if _, err := fmt.Sscan(v, &sec); err == nil && sec >= 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 15 * time.Second
}

// buildCASInfo assembles the .cas payload from the transfer result. When wash
// is enabled the size, digests and wash tag all describe the washed entity.
func buildCASInfo(name string, sourceSize int64, res *streamResult, casSlice int64, washPlan *wash.Plan) *cas.Info {
	finalSize := res.FinalSize
	if finalSize <= 0 {
		finalSize = sourceSize
	}
	info := &cas.Info{
		Name:      name,
		Size:      finalSize,
		MD5:       strings.ToUpper(res.Hashes.MD5),
		SliceMD5:  strings.ToUpper(res.Hashes.SliceMD5),
		SliceMD5s: res.Hashes.SliceMD5s,
		SliceSize: casSlice,
	}
	if washPlan != nil {
		info.Wash = wash.Tag
	}
	return info
}

func (e *Engine) uploadCAS(ctx context.Context, c *cloud189.Client, parentID, sourceName string, info *cas.Info) (*cloud189.Entry, error) {
	data, err := cas.Encode(info)
	if err != nil {
		return nil, err
	}
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(data); err != nil {
		return nil, err
	}
	md5Hex, sliceMD5, _ := h.Sum()
	return c.Upload(ctx, cloud189.UploadOptions{
		ParentID:  parentID,
		Name:      cas.FileName(sourceName),
		Size:      int64(len(data)),
		SliceSize: cas.DefaultSliceSize,
		MD5:       md5Hex,
		SliceMD5:  sliceMD5,
		SliceB64s: h.SliceB64s(),
		Source:    bytes.NewReader(data),
		Threads:   1,
		Overwrite: true,
	})
}

// defaultVideoExts is used when a job leaves the extension list empty.
const defaultVideoExts = "mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso,m3u8"

func allowedExt(name, exts string) bool {
	exts = strings.TrimSpace(exts)
	if exts == "" {
		exts = defaultVideoExts
	}
	if exts == "*" {
		return true
	}
	lower := strings.ToLower(name)
	dot := strings.LastIndex(lower, ".")
	if dot < 0 {
		return false
	}
	ext := lower[dot+1:]
	for _, item := range strings.FieldsFunc(exts, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t'
	}) {
		if strings.TrimPrefix(strings.ToLower(item), ".") == ext {
			return true
		}
	}
	return false
}

func isIgnorable(name string) bool {
	lower := strings.ToLower(name)
	if cas.IsName(lower) {
		return true
	}
	if strings.HasPrefix(lower, ".") {
		return true
	}
	for _, suffix := range []string{".part", ".tmp", ".downloading", ".!qb", ".aria2"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}
