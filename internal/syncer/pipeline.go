package syncer

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/udownload"
	"github.com/JzeroM/189pic/internal/umem"
	"github.com/JzeroM/189pic/internal/wash"
	"golang.org/x/time/rate"
)

// readConcurrency resolves how many parallel range chunks fetch one slice.
// This mirrors upstream OpenList's Link.Concurrency (3): a handful of parallel
// reads while the target upload runs its own workers.
func readConcurrency(preferred int) int {
	if v := os.Getenv("Q2T_READ_CONCURRENCY"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampReadConcurrency(n)
		}
	}
	if preferred > 0 {
		return clampReadConcurrency(preferred)
	}
	return 3
}

func clampReadConcurrency(n int) int {
	if n < 1 {
		return 1
	}
	if n > 16 {
		return 16
	}
	return n
}

// stallHintTimeout is how long a running file may go without a progress
// update before it is flagged as stalled. It feeds BOTH the job-level stall
// badge in the progress ticker and the per-file hint computed lazily in
// ActiveRun.Snapshot, so the two can never disagree.
const stallHintTimeout = 20 * time.Second

// uploadJob is one hashed slice handed from the sequential reader to an upload
// worker (upstream 189pc's Before → Do split).
type uploadJob struct {
	part int
	blk  block
	b64  string // base64(raw slice md5), the 189 partInfo digest
	size int64
}

// streamTransferOrdered mirrors upstream OpenList's 189pc StreamUpload flow:
//
//	read:  ONE sequential reader pulls slices in order (StreamSectionReader),
//	       each slice fetched via `readN` concurrent range chunks (net.Downloader)
//	       into a reusable buffer (hybrid_cache: memory-first, disk spill);
//	hash:  every slice is hashed in order, so the CAS digests match a plain
//	       sequential read;
//	write: hashed slices go to `threads` upload workers which fetch a signed URL
//	       and PUT (with retry) — exactly upstream's Do step.
//
// Nothing keeps a whole file in memory: at most `window` slice buffers are in
// flight (reused via the block store), and buffers beyond the memory budget
// live on a temp file instead of the heap. Memory ≈ budget + readN×10MiB.
func (e *Engine) streamTransferOrdered(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads, readN int, washPlan *wash.Plan, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	size := f.entry.Size
	if size <= 0 || sliceSize <= 0 {
		return nil, fmt.Errorf("无效的文件大小: %d", size)
	}
	// The upload entity (and the .cas) uses the washed size when enabled; the
	// source is still read at its original size.
	finalSize := size
	if washPlan != nil {
		if washPlan.SourceSize != size || len(washPlan.Tail) == 0 || washPlan.FinalSize != size+int64(len(washPlan.Tail)) {
			return nil, fmt.Errorf("洗码计划与源文件大小不一致（源 %d，计划 %d）", size, washPlan.SourceSize)
		}
		finalSize = washPlan.FinalSize
	}
	if readN < 1 {
		readN = 1
	}
	ar.setChannel(fmt.Sprintf("顺序流水线/读%d", readN))

	rel := path.Join(f.relDir, f.entry.Name)
	ar.setFileDetail(rel, "获取下载直链…", "link")
	linkCtx, linkCancel := context.WithTimeout(ctx, 60*time.Second)
	link, headers, err := q.DownloadLink(linkCtx, f.entry.FID)
	linkCancel()
	if err != nil {
		return nil, fmt.Errorf("获取下载地址失败: %w", err)
	}
	info := quark.DownloadInfo{URL: link, Header: headers}

	ar.setFileDetail(rel, "初始化上传会话…", "link")
	session, acceptedSlice, err := c.BeginUploadWithSize(ctx, parentID, f.entry.Name, finalSize, sliceSize)
	if err != nil {
		return nil, err
	}
	if acceptedSlice > 0 && acceptedSlice != sliceSize {
		// The endpoint rejected the preferred slice size; adopt the accepted
		// one so part count, digests and partInfo all agree.
		e.logs.Warn(ar.RunID, "%s：分片大小 %s 不被接受，改用 %s",
			f.entry.Name, humanBytes(sliceSize), humanBytes(acceptedSlice))
		sliceSize = acceptedSlice
	}
	rapid := session.Rapid
	partCount := cas.ExpectedParts(finalSize, sliceSize)
	if rapid {
		ar.setRapid(true)
		e.logs.Info(ar.RunID, "⚡ 命中秒传：%s（云端已有相同内容，跳过上传）", f.entry.Name)
	}

	upWorkers := clampUploadWorkers(threads)
	preferredWindow, preferredBudget := 0, 0
	downKB, upKB, minFreeMB, maxConn := 0, 0, 0, 0
	if e.st != nil {
		cfg := e.st.Config()
		preferredWindow = cfg.StreamWindow
		preferredBudget = cfg.MemBudgetMB
		downKB, upKB = cfg.DownLimitKbps, cfg.UpLimitKbps
		minFreeMB, maxConn = cfg.MinFreeMemMB, cfg.MaxConn
	}
	window := streamWindow(preferredWindow, upWorkers)
	budget := memBudget(preferredBudget)
	if minFreeMB > 0 {
		umem.SetMinFree(uint64(minFreeMB) << 20) // adaptive-memory floor
	}
	// Always push the stored setting (0 = unset → env/default) so clearing the
	// web field takes effect instead of leaving the old cap in place.
	setGlobalMaxConn(maxConn)
	upLim := newRateLimiter(upKB, "Q2T_UP_LIMIT_KBPS") // upload throttle
	// Download throttle: a user-configured cap wins with the old fixed
	// semantics; otherwise all downloads share one adaptive global bucket that
	// tracks the aggregate upload rate (downloads only need to stay AHEAD of
	// uploads — the full-speed prefetch flood starved every parallel file's
	// upload and OOM-killed small containers). Rapid transfers upload nothing,
	// so there is no upload to protect and they stay unpaced.
	var dlLim *rate.Limiter
	var pace *downPaceHandle
	if rapid {
		dlLim = newRateLimiter(downKB, "Q2T_DOWN_LIMIT_KBPS")
	} else {
		dlLim, pace = downloadLimiterFor(downKB)
	}
	if pace != nil {
		defer pace.release()
	}
	if washPlan != nil {
		e.logs.Info(ar.RunID, "开始传输：%s（洗码 +%d B → 最终 %s · 时间 %s · 分片 %s · %d 片，读并发 %d，上传线程 %d，预取 %d 片，内存预算 %s）",
			f.entry.Name, finalSize-size, humanBytes(finalSize), washPlan.Stamp,
			humanBytes(sliceSize), partCount, readN, upWorkers, window, humanBytes(budget))
	} else {
		e.logs.Info(ar.RunID, "开始传输：%s（分片 %s · %d 片，读并发 %d，上传线程 %d，预取 %d 片，内存预算 %s）",
			f.entry.Name, humanBytes(sliceSize), partCount, readN, upWorkers, window, humanBytes(budget))
	}

	tCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopMemLog := e.startMemLog(tCtx, ar.RunID)
	defer stopMemLog()

	// Stall guard cancels ONLY the download stream (gctx); upload parts keep
	// their own per-part watchdog. Created before the progress ticker so the
	// ticker can feed it overall pipeline progress (see below).
	gctx, guard := newStallGuard(tCtx, stallTimeout(), nil)
	defer guard.close()

	var (
		downBytes atomic.Int64
		upBytes   atomic.Int64
		failErr   error
		failOnce  sync.Once
	)
	fail := func(err error) {
		failOnce.Do(func() {
			failErr = err
			cancel()
		})
	}

	start := time.Now()

	// ---- progress ticker: smoothed dual speeds + stall badge ----
	progressDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var lastDown, lastUp int64
		last := time.Now()
		var smoothD, smoothU float64
		lastMove := time.Now()
		for {
			select {
			case <-progressDone:
				return
			case <-tCtx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				elapsed := now.Sub(last).Seconds()
				d, u := downBytes.Load(), upBytes.Load()
				instD, instU := 0.0, 0.0
				if elapsed >= 0.05 {
					instD = float64(d-lastDown) / elapsed
					instU = float64(u-lastUp) / elapsed
				}
				lastDown, lastUp, last = d, u, now
				const alpha = 0.35
				smoothD = alpha*instD + (1-alpha)*smoothD
				smoothU = alpha*instU + (1-alpha)*smoothU
				// Feed the shared download bucket: it paces the whole pipeline's
				// downloads to just ahead of this aggregate upload rate.
				pace.report(smoothU)
				if instD > 0 || instU > 0 {
					lastMove = now
					// Either direction moving means the pipeline is alive: slow
					// uploads legitimately pause the download (prefetch window
					// full). Feed that into the guard so backpressure is NOT
					// mistaken for a dead transfer (the old stall-restart loop).
					guard.touch()
				}
				ar.setStalled(now.Sub(lastMove) > stallHintTimeout)
				if onProgress != nil {
					onProgress(d, u, smoothD, smoothU)
				}
			}
		}
	}()
	defer close(progressDone)

	hasher := cas.NewHasher(sliceSize)
	store := newBlockStore(budget, spillDir(e.dataDir))
	// 落盘读写失败（磁盘满/只读等）原本会被分块重试和断点续传完全吞掉，
	// 表现为龟速；限频 WARN 让它们一眼可见。
	store.onError = func(err error) {
		e.logs.Warn(ar.RunID, "缓冲落盘读写失败（将自动重试，请检查磁盘剩余空间）：%v", err)
	}
	defer store.Close()

	// slots bounds how many slice buffers are alive at once (prefetch depth).
	slots := make(chan struct{}, window)
	releaseSlot := func() { <-slots }

	// Upload side: `threads` workers, each slice uploaded (with retry) and its
	// buffer returned to the store (upstream FreeSectionReader).
	jobCh := make(chan uploadJob, upWorkers)
	var upWg sync.WaitGroup
	if !rapid {
		for i := 0; i < upWorkers; i++ {
			upWg.Add(1)
			go func() {
				defer upWg.Done()
				for job := range jobCh {
					rc := &seekCounter{ctx: tCtx, r: job.blk.Reader(), counter: &upBytes, lim: upLim}
					err := session.UploadPart(tCtx, job.part, job.b64, rc, job.size)
					store.Put(job.blk)
					releaseSlot()
					if err != nil {
						fail(fmt.Errorf("上传分片 %d 失败: %w", job.part, err))
						return
					}
				}
			}()
		}
	} else {
		// 秒传: still read + hash (the CAS needs the digests) but send nothing.
		upWg.Add(1)
		go func() {
			defer upWg.Done()
			for job := range jobCh {
				store.Put(job.blk)
				releaseSlot()
			}
		}()
	}

	// ---- whole-file sequential download (upstream net.Downloader stream) ----
	// Parallel chunk fetch → ordered stream; StreamSectionReader slices it.
	down := udownload.New(udownload.Config{
		Concurrency: readN,
		PartSize:    downPartSize,
		Limiter:     globalConnLimiter(),
		Buffers:     bufferStoreAdapter{store}, // chunk buffers obey the memory budget + disk spill
		Fetch: func(ctx context.Context, s, l int64) (io.ReadCloser, error) {
			rc, err := q.FetchRange(ctx, info, s, l)
			if err != nil {
				return nil, err
			}
			return &throttledReader{ctx: ctx, r: rc, lim: dlLim}, nil
		},
		Touch:   guard.touch,
		OnBytes: func(n int64) { downBytes.Add(n) },
	})
	// ResumableReader (upstream stream.ResumableReader) wraps the whole-file
	// Downloader stream and auto-resumes from its offset if it breaks mid-file.
	resum, rerr := udownload.NewResumableReader(gctx, down.Download, 0, size)
	if rerr != nil {
		return nil, fmt.Errorf("建立下载流失败: %w", rerr)
	}
	defer resum.Close()
	// All downstream stages (slicing, whole-file/slice hashing, uploads and
	// Commit) consume the washed byte stream as one consistent source.
	var stream io.Reader = resum
	if washPlan != nil {
		stream = wash.NewReader(resum, washPlan)
	}
	ssr := newStreamSectionReader(stream, store)

	// ---- read side: ONE sequential reader, strictly in slice order ----
	readErr := func() error {
		for idx := 0; idx < partCount; idx++ {
			if tCtx.Err() != nil {
				return tCtx.Err()
			}
			select {
			case slots <- struct{}{}:
			case <-tCtx.Done():
				return tCtx.Err()
			}
			startOff := int64(idx) * sliceSize
			segLen := sliceSize
			if startOff+segLen > finalSize {
				segLen = finalSize - startOff
			}
			blk, err := ssr.Next(segLen)
			if err != nil {
				releaseSlot()
				return fmt.Errorf("读取分片 %d 失败: %w", idx+1, err)
			}
			// Hash strictly in order and derive this part's digest in one pass.
			h := md5.New()
			if _, err := io.Copy(io.MultiWriter(hasher, h), blk.Reader()); err != nil {
				store.Put(blk)
				releaseSlot()
				return fmt.Errorf("哈希分片 %d: %w", idx+1, err)
			}
			if rapid {
				store.Put(blk)
				releaseSlot()
				continue
			}
			job := uploadJob{part: idx + 1, blk: blk, b64: base64.StdEncoding.EncodeToString(h.Sum(nil)), size: segLen}
			select {
			case jobCh <- job:
			case <-tCtx.Done():
				store.Put(blk)
				releaseSlot()
				return tCtx.Err()
			}
		}
		return nil
	}()
	if readErr != nil {
		fail(readErr)
	}

	close(jobCh)
	upWg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if failErr != nil {
		return nil, failErr
	}
	if readErr != nil && !errors.Is(readErr, context.Canceled) {
		return nil, readErr
	}
	hashes := hasher.Hashes()
	if hashes == nil || hashes.MD5 == "" {
		return nil, fmt.Errorf("哈希结果为空")
	}
	entry, err := session.Commit(ctx, hashes.MD5, hashes.SliceMD5, true)
	if err != nil {
		return nil, err
	}
	if onProgress != nil {
		onProgress(size, finalSize, 0, 0)
	}
	dur := time.Since(start).Seconds()
	res := &streamResult{
		Hashes:     hashes,
		UploadedID: entry.ID,
		Rapid:      rapid,
		SliceSize:  sliceSize,
		FinalSize:  finalSize,
	}
	if dur > 0 {
		res.DownSpeed = int64(float64(downBytes.Load()) / dur)
		res.UpSpeed = int64(float64(upBytes.Load()) / dur)
	}
	return res, nil
}

func clampUploadWorkers(n int) int {
	if n < 1 {
		return 3
	}
	if n > 32 {
		return 32
	}
	return n
}
