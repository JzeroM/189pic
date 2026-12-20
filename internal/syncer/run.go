package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

type sourceFile struct {
	entry    quark.Entry
	parentID string
	relDir   string
	src      string
}

type runState struct {
	engine *Engine
	job    *store.Job
	ar     *ActiveRun
	q      *quark.Client
	c      *cloud189.Client

	targetRootID string
	dirIDs       map[string]string
	casNames     map[string]map[string]bool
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
		_ = e.st.FinishRun(ar.RunID, status, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes, errMsg)
		ar.mu.Lock()
		ar.done = true
		ar.progress = 100
		ar.mu.Unlock()
		e.mu.Lock()
		delete(e.active, job.ID)
		e.mu.Unlock()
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

	e.mu.Lock()
	q := e.quarkCli
	c := e.c189
	e.mu.Unlock()
	if q == nil || c == nil {
		fatal = errors.New("云盘客户端未初始化")
		return
	}
	if strings.TrimSpace(q.Cookie()) == "" || !strings.Contains(q.Cookie(), "=") {
		fatal = errors.New("未配置夸克 Cookie")
		return
	}
	if err := e.ensureTianyi(ctx, c); err != nil {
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
	}

	var files []sourceFile
	if ar.resumeOnly {
		files, err = e.partialsAsFiles(ctx, q, job.ID)
		if err != nil {
			fatal = fmt.Errorf("读取续传数据失败: %w", err)
			return
		}
		e.logs.Info(ar.RunID, "续传模式：%d 个未完成文件", len(files))
	} else {
		rootFID, rerr := q.ResolvePath(ctx, job.SourcePath)
		if rerr != nil {
			fatal = fmt.Errorf("夸克源目录不存在: %w", rerr)
			return
		}
		files, err = e.scan(ctx, q, rootFID, job)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fatal = fmt.Errorf("扫描夸克目录失败: %w", err)
			return
		}
	}
	e.cleanStaleTemps(72 * time.Hour)
	ar.setTotal(len(files))
	_ = e.st.UpdateRun(ar.RunID, len(files), 0, 0, 0, 0)
	e.logs.Info(ar.RunID, "共 %d 个待处理文件", len(files))
	if len(files) == 0 {
		return
	}

	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		ar.setCurrent(path.Join(f.relDir, f.entry.Name))
		status := e.processFile(ctx, st, f)
		ar.addResult(status, f.entry.Size)
		snap := ar.Snapshot()
		_ = e.st.UpdateRun(ar.RunID, snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes)
	}
}

func (e *Engine) ensureTianyi(ctx context.Context, c *cloud189.Client) error {
	if c.LoggedIn() {
		return nil
	}
	cfg := e.st.Config()
	if cfg.TianyiUsername == "" || cfg.TianyiPassword == "" {
		return errors.New("未配置天翼账号，请先在设置中登录")
	}
	loginCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := c.Login(loginCtx, ""); err != nil {
		var capErr *cloud189.CaptchaRequired
		if errors.As(err, &capErr) {
			return errors.New("天翼登录需要验证码，请到设置中手动登录一次")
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
			if en.Size <= 0 || isIgnorable(en.Name) || !allowedExt(en.Name, job.Exts) {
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
	if id, ok := st.dirIDs[rel]; ok {
		return id, nil
	}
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
		st.dirIDs[rel] = found.ID
		return found.ID, nil
	}
	if found != nil {
		return "", fmt.Errorf("目标目录 %s 已存在同名文件", rel)
	}
	id, err := st.c.Mkdir(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	st.dirIDs[rel] = id
	return id, nil
}

func (st *runState) casExists(relDir, casName string) bool {
	set, ok := st.casNames[relDir]
	if !ok {
		return false
	}
	return set[casName]
}

func (st *runState) markCAS(relDir, casName string) {
	if st.casNames[relDir] == nil {
		st.casNames[relDir] = map[string]bool{}
	}
	st.casNames[relDir][casName] = true
}

func (e *Engine) processFile(ctx context.Context, st *runState, f sourceFile) string {
	job := st.job
	ar := st.ar
	casName := cas.FileName(f.entry.Name)

	dirID, err := st.targetDir(ctx, f.relDir)
	if err != nil {
		e.logs.Error(ar.RunID, "准备目录失败 %s: %v", f.relDir, err)
		return "failed"
	}
	if st.casNames[f.relDir] == nil {
		entries, lerr := st.c.List(ctx, dirID)
		if lerr != nil {
			e.logs.Error(ar.RunID, "读取天翼目录失败 %s: %v", f.relDir, lerr)
			return "failed"
		}
		set := map[string]bool{}
		for _, en := range entries {
			if !en.IsDir {
				set[en.Name] = true
			}
		}
		st.casNames[f.relDir] = set
	}
	targetPath := path.Join(job.TargetPath, f.relDir, casName)
	targetPath = "/" + strings.TrimPrefix(targetPath, "/")

	done, err := e.st.FindDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli())
	if err != nil {
		e.logs.Warn(ar.RunID, "读取同步记录失败: %v", err)
	}
	hasCAS := st.casExists(f.relDir, casName)

	if hasCAS && (done != nil || job.SkipExistingCAS) {
		if done == nil {
			_ = e.st.MarkDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli(), casName)
		}
		e.logs.Info(ar.RunID, "跳过（目标已有 CAS）：%s", f.src)
		if job.DeleteSource {
			if derr := st.q.Delete(ctx, f.entry.FID); derr != nil {
				e.logs.Warn(ar.RunID, "跳过处理，但删除夸克源文件失败 %s: %v", f.entry.Name, derr)
			} else {
				e.logs.Info(ar.RunID, "已删除夸克源文件：%s", f.entry.Name)
			}
		}
		return "skipped"
	}

	itemID, err := e.st.AddRunItem(ar.RunID, f.entry.Name, f.src, targetPath, f.entry.Size)
	if err != nil {
		e.logs.Error(ar.RunID, "写入运行记录失败: %v", err)
	}
	fail := func(msg string) string {
		e.logs.Error(ar.RunID, "%s: %s", f.entry.Name, msg)
		if itemID > 0 {
			_ = e.st.UpdateRunItem(itemID, "failed", ar.Snapshot().Progress, msg, true)
		}
		return "failed"
	}

	e.logs.Info(ar.RunID, "开始处理：%s（%s）", f.src, humanBytes(f.entry.Size))
	ar.setPhase("download")
	sliceSize := cas.SliceSize(f.entry.Size)
	if v := os.Getenv("Q2T_SLICE_SIZE"); v != "" {
		var custom int64
		if _, err := fmt.Sscan(v, &custom); err == nil && custom > 0 {
			sliceSize = custom
			e.logs.Warn(ar.RunID, "使用环境变量覆盖分片大小: %s", humanBytes(sliceSize))
		}
	}
	ar.setProgress(1)

	// Progress: 1%..60% is download, 62%..95% upload, rest is CAS + cleanup.
	itemIDPtr := &itemID
	lastDb := time.Now()
	lastLog := time.Now()
	onProgress := func(read, total int64, speed float64) {
		if total > 0 {
			ar.setProgress(1 + int(read*54/total))
		}
		ar.setETA(etaSeconds(total-read, speed))
		ar.setCurrentDetail(fmt.Sprintf("%s（已下载 %s / %s · %s）", f.entry.Name,
			humanBytes(read), humanBytes(total), humanSpeed(speed)))
		if *itemIDPtr > 0 && time.Since(lastDb) > 3*time.Second {
			lastDb = time.Now()
			pct := 0
			if total > 0 {
				pct = int(read * 100 / total)
			}
			_ = e.st.UpdateRunItem(*itemIDPtr, "running", pct, "", false)
		}
		if time.Since(lastLog) > 15*time.Second {
			lastLog = time.Now()
			e.logs.Info(ar.RunID, "下载进度：%s / %s · %s", humanBytes(read), humanBytes(total), humanSpeed(speed))
		}
	}
	tmpPath, hashes, err := e.downloadToTemp(ctx, ar, st.q, f, sliceSize, onProgress)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			if itemID > 0 {
				_ = e.st.UpdateRunItem(itemID, "canceled", ar.Snapshot().Progress, "已停止", true)
			}
			return "failed"
		}
		return fail("下载失败: " + shortErr(err))
	}
	defer discardPartial(tmpPath) // removes the temp file and its manifest
	ar.setProgress(62)

	var upMu sync.Mutex
	upLast := int64(0)
	upStart := time.Now()
	upAt := upStart

	ar.setPhase("upload")
	ar.setETA(-1)
	src, err := os.Open(tmpPath)
	if err != nil {
		return fail("打开临时文件失败: " + shortErr(err))
	}
	var upLog time.Time
	uploaded, rapid, err := st.c.UploadEx(ctx, cloud189.UploadOptions{
		ParentID:  dirID,
		Name:      f.entry.Name,
		Size:      f.entry.Size,
		SliceSize: sliceSize,
		MD5:       hashes.MD5,
		SliceMD5:  hashes.SliceMD5,
		SliceB64s: hashes.SliceB64s,
		Source:    src,
		Threads:   job.Threads,
		Overwrite: true,
		Progress: func(done int64) {
			if f.entry.Size > 0 {
				ar.setProgress(62 + int(done*33/f.entry.Size))
			}
			// Combined upload speed across all part connections.
			upMu.Lock()
			now := time.Now()
			elapsed := now.Sub(upAt).Seconds()
			delta := done - upLast
			speed := 0.0
			if elapsed >= 0.05 {
				speed = float64(delta) / elapsed
				upLast, upAt = done, now
			} else if since := now.Sub(upStart).Seconds(); since >= 0.05 {
				speed = float64(done) / since
			}
			upMu.Unlock()
			ar.setSpeed(speed)
			ar.setETA(etaSeconds(f.entry.Size-done, speed))
			ar.setCurrentDetail(fmt.Sprintf("%s（上传 %s / %s · %s）", f.entry.Name,
				humanBytes(done), humanBytes(f.entry.Size), humanSpeed(speed)))
			if time.Since(upLog) >= uploadLogInterval() {
				upLog = now
				e.logs.Info(ar.RunID, "上传进度：%s / %s · %s", humanBytes(done), humanBytes(f.entry.Size), humanSpeed(speed))
			}
		},
	})
	src.Close()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			if itemID > 0 {
				_ = e.st.UpdateRunItem(itemID, "canceled", ar.Snapshot().Progress, "已停止", true)
			}
			return "failed"
		}
		return fail("上传天翼失败: " + shortErr(err))
	}
	if uploaded.ID == "" {
		return fail("提交上传成功但未返回文件 ID")
	}
	ar.setSpeed(-1)
	if rapid {
		ar.setRapid(true)
		e.logs.Info(ar.RunID, "⚡ 命中秒传：%s（云端已有相同内容，无上传流量）", f.entry.Name)
	}
	ar.setPhase("cas")
	ar.setETA(-1)
	ar.setProgress(95)

	info := &cas.Info{
		Name:      f.entry.Name,
		Size:      f.entry.Size,
		MD5:       strings.ToUpper(hashes.MD5),
		SliceMD5:  strings.ToUpper(hashes.SliceMD5),
		SliceMD5s: hashes.SliceMD5s,
		SliceSize: sliceSize,
	}
	if _, err := e.uploadCAS(ctx, st.c, dirID, f.entry.Name, info); err != nil {
		// The real file was uploaded but is unusable without its CAS; remove it
		// so a failed run does not waste cloud space. The Quark source is kept.
		if cleanupErr := st.c.DeleteFile(context.Background(), uploaded.ID, f.entry.Name); cleanupErr != nil {
			e.logs.Warn(ar.RunID, "生成 CAS 失败后清理天翼实体文件也失败: %v", cleanupErr)
		}
		return fail("生成 CAS 失败: " + shortErr(err))
	}
	st.markCAS(f.relDir, casName)
	ar.setProgress(97)
	e.logs.Info(ar.RunID, "已生成 CAS：%s", casName)

	if err := st.c.DeleteFile(ctx, uploaded.ID, f.entry.Name); err != nil {
		return fail("删除天翼源文件失败: " + shortErr(err))
	}
	e.logs.Info(ar.RunID, "已删除天翼源文件，仅保留 %s", casName)

	if err := e.st.MarkDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli(), casName); err != nil {
		e.logs.Warn(ar.RunID, "写入同步记录失败: %v", err)
	}

	if job.DeleteSource {
		if err := st.q.Delete(ctx, f.entry.FID); err != nil {
			e.logs.Warn(ar.RunID, "传输完成，但删除夸克源文件失败 %s: %v", f.entry.Name, err)
		} else {
			e.logs.Info(ar.RunID, "已删除夸克源文件：%s", f.entry.Name)
		}
	}
	ar.setProgress(100)
	if itemID > 0 {
		_ = e.st.UpdateRunItemEx(itemID, "success", 100, "", true, rapid)
	}
	return "success"
}

// uploadLogInterval is how often the upload phase writes a progress line to
// the run log (a variable so tests can shrink it).
func uploadLogInterval() time.Duration {
	if v := os.Getenv("Q2T_UPLOAD_LOG_INTERVAL"); v != "" {
		var sec int
		if _, err := fmt.Sscan(v, &sec); err == nil && sec >= 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 15 * time.Second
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

func (e *Engine) downloadToTemp(ctx context.Context, ar *ActiveRun, q *quark.Client, f sourceFile, sliceSize int64, onProgress func(read, total int64, speed float64)) (string, *cas.Hashes, error) {
	tmpDir := e.tempDir()
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", nil, err
	}
	// Deterministic temp name: a failed attempt leaves a resumable partial
	// behind and the next attempt (or the next process run) continues it.
	tmpPath := e.partPath(ar.JobID, f)
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if attempt > 1 {
			e.logs.Warn(ar.RunID, "下载重试 %d/3：%s（上次失败: %s，已下载部分将续传）", attempt, f.entry.Name, shortErr(lastErr))
			select {
			case <-ctx.Done():
				return "", nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 3 * time.Second):
			}
		}
		hashes, err := e.downloadOnce(ctx, ar, q, f, sliceSize, tmpPath, onProgress)
		if err == nil {
			return tmpPath, hashes, nil
		}
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		lastErr = err
	}
	// Keep the partial file and manifest so a later run resumes instead of
	// downloading the whole file again.
	return "", nil, lastErr
}

// partPath names the temp file after the job and source identity
// (jobID/fid/size/mtime), so partial downloads survive retries and process
// restarts and can be attributed to a job for resume/cleanup.
func (e *Engine) partPath(jobID int64, f sourceFile) string {
	fid := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, f.entry.FID)
	return filepath.Join(e.tempDir(), fmt.Sprintf("%s%s-%d-%d.part", partialPrefix(jobID), fid, f.entry.Size, f.entry.Modified.UnixMilli()))
}

// partialSourceOf builds the resume manifest source record of a file.
func partialSourceOf(jobID int64, f sourceFile) partialSource {
	return partialSource{
		JobID:    jobID,
		FID:      f.entry.FID,
		ParentID: f.parentID,
		Name:     f.entry.Name,
		Size:     f.entry.Size,
		MTimeMs:  f.entry.Modified.UnixMilli(),
		RelDir:   f.relDir,
		SrcPath:  f.src,
	}
}

// sourceUnchanged re-checks the quark source still has the scanned size and
// mtime. It guards resuming into a file that changed in the meantime.
func (e *Engine) sourceUnchanged(ctx context.Context, q *quark.Client, f sourceFile) bool {
	entries, err := q.List(ctx, f.parentID)
	if err != nil {
		return false
	}
	for _, en := range entries {
		if en.FID == f.entry.FID {
			return en.Size == f.entry.Size && en.Modified.Equal(f.entry.Modified)
		}
	}
	return false
}

// cleanStaleTemps removes orphaned partial downloads (e.g. after sources
// disappeared) so they cannot fill the disk forever.
func (e *Engine) cleanStaleTemps(olderThan time.Duration) {
	dir := e.tempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, en := range entries {
		if en.IsDir() || !strings.HasPrefix(en.Name(), "dl-") {
			continue
		}
		info, err := en.Info()
		if err != nil || time.Since(info.ModTime()) < olderThan {
			continue
		}
		_ = os.Remove(filepath.Join(dir, en.Name()))
		removeResume(filepath.Join(dir, en.Name()))
	}
}

func (e *Engine) downloadOnce(ctx context.Context, ar *ActiveRun, q *quark.Client, f sourceFile, sliceSize int64, tmpPath string, onProgress func(read, total int64, speed float64)) (*cas.Hashes, error) {
	// Bound the metadata calls: a wedged API request must not hang the run.
	linkCtx, linkCancel := context.WithTimeout(ctx, 60*time.Second)
	link, headers, err := q.DownloadLink(linkCtx, f.entry.FID)
	linkCancel()
	if err != nil {
		return nil, fmt.Errorf("获取下载地址失败: %w", err)
	}
	info := quark.DownloadInfo{URL: link, Header: headers}

	// Reuse a partial download only while the source is unchanged.
	if st, err := os.Stat(tmpPath); err == nil && st.Size() == f.entry.Size {
		if !e.sourceUnchanged(ctx, q, f) {
			discardPartial(tmpPath)
		}
	}

	cfg := e.st.Config()
	partSize := dlPartSize(cfg.DownloadPartMB)
	concurrency := dlConcurrency(cfg.DownloadConcurrency)

	// Large files go through parallel range connections: the CDN throttles
	// per connection, so N streams are several times faster than one.
	if f.entry.Size >= 2*partSize && q.SupportsRange(ctx, info) {
		return e.downloadRangedOnce(ctx, ar, q, f, info, sliceSize, tmpPath, partSize, concurrency, onProgress)
	}
	return e.downloadSingleOnce(ctx, ar, q, f, info, sliceSize, tmpPath, onProgress)
}

// downloadRangedOnce fetches the file with concurrent ranges and hashes it in
// a fast second pass over the temp file.
func (e *Engine) downloadRangedOnce(ctx context.Context, ar *ActiveRun, q *quark.Client, f sourceFile, info quark.DownloadInfo, sliceSize int64, tmpPath string, partSize int64, concurrency int, onProgress func(read, total int64, speed float64)) (*cas.Hashes, error) {
	openRange := func(rctx context.Context, start, end int64) (io.ReadCloser, error) {
		return q.OpenRange(rctx, info, start, end)
	}
	resume := loadResume(tmpPath, f.entry.Size)
	if resume == nil {
		resume = newResume(tmpPath, f.entry.Size, partialSourceOf(ar.JobID, f))
	} else {
		e.logs.Info(ar.RunID, "续传：%s 已完成 %s，继续下载剩余部分",
			f.entry.Name, humanBytes(resume.completedBytes()))
	}
	err := downloadRanged(ctx, tmpPath, f.entry.Size, partSize, concurrency, openRange,
		onProgress,
		func(reason string) {
			e.logs.Warn(ar.RunID, "%s：%s，准备重试", f.entry.Name, reason)
		},
		resume)
	if err != nil {
		return nil, err
	}
	if onProgress != nil {
		onProgress(f.entry.Size, f.entry.Size, 0)
	}
	ar.setPhase("hash")
	hashes, err := hashFile(tmpPath, sliceSize, func(read, total int64) {
		ar.setProgress(55 + int(read*7/total))
		ar.setCurrentDetail(fmt.Sprintf("%s（计算哈希 %d%%）", f.entry.Name, int(read*100/total)))
	})
	if err != nil {
		return nil, fmt.Errorf("计算文件哈希失败: %w", err)
	}
	return hashes, nil
}

func (e *Engine) downloadSingleOnce(ctx context.Context, ar *ActiveRun, q *quark.Client, f sourceFile, info quark.DownloadInfo, sliceSize int64, tmpPath string, onProgress func(read, total int64, speed float64)) (*cas.Hashes, error) {
	dlCtx, guard := newStallGuard(ctx, stallTimeout(), func(reason string) {
		e.logs.Warn(ar.RunID, "%s：%s，准备重试", f.entry.Name, reason)
	})
	defer guard.close()

	body, _, err := q.OpenDownload(dlCtx, info, 0)
	if err != nil {
		return nil, err
	}
	defer body.Close()

	out, err := os.Create(tmpPath)
	if err != nil {
		return nil, err
	}
	defer out.Close()

	hasher := cas.NewHasher(sliceSize)
	counter := newSpeedReader(body, f.entry.Size, guard, onProgress)
	buf := make([]byte, 1024*1024)
	written, err := io.CopyBuffer(io.MultiWriter(out, hasher), counter, buf)
	if serr := guard.stalledErr(); serr != nil {
		return nil, serr
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if f.entry.Size > 0 && written != f.entry.Size {
		return nil, fmt.Errorf("下载大小不一致: 期望 %d，实际 %d", f.entry.Size, written)
	}
	if onProgress != nil {
		onProgress(written, f.entry.Size, 0)
	}
	return hasher.Hashes(), nil
}

// partialsAsFiles converts the job's resumable downloads into source files,
// dropping partials whose source disappeared or changed (their temp data is
// discarded: a changed source must never feed a CAS).
func (e *Engine) partialsAsFiles(ctx context.Context, q *quark.Client, jobID int64) ([]sourceFile, error) {
	var out []sourceFile
	for _, p := range e.listPartials(jobID) {
		f := sourceFile{
			entry: quark.Entry{
				FID:      p.Source.FID,
				Name:     p.Source.Name,
				Size:     p.Source.Size,
				Modified: time.UnixMilli(p.Source.MTimeMs),
			},
			parentID: p.Source.ParentID,
			relDir:   p.Source.RelDir,
			src:      p.Source.SrcPath,
		}
		if f.entry.FID == "" || f.src == "" || !e.sourceUnchanged(ctx, q, f) {
			e.logs.Warn(0, "续传跳过：%s（源文件已变化或不存在）", p.Source.Name)
			discardPartial(p.TmpPath)
			continue
		}
		out = append(out, f)
	}
	return out, nil
}
