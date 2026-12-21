package syncer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
)

// readConcurrency resolves how many range streams feed the read side.
// This mirrors OpenList's Link.Concurrency (3): a few parallel reads while the
// target upload runs its own workers.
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

// uploadFetchBatch is how many slice URLs are requested per API call. Small
// batches let the upload start almost immediately on slow links (a large batch
// leaves the uploader idle for minutes).
func uploadFetchBatch() int {
	if v := os.Getenv("Q2T_UPLOAD_FETCH_BATCH"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			if n > 16 {
				n = 16
			}
			return n
		}
	}
	return 2
}

// singleSlice is one complete slice handed from the reader to the uploader.
// release returns its memory-window token and must be called exactly once
// after the slice's buffer is no longer needed (upload finished, or dropped
// on the rapid/drain path).
type singleSlice struct {
	part    int
	data    []byte
	release func()
}

type fetchedSliceData struct {
	idx     int
	data    []byte
	release func()
}

// streamTransferHybrid is the merged read/write pipeline:
//
//	read:  readN parallel range streams, assembled strictly in ORDER so the
//	       hasher (and slice numbering) behaves like a single stream;
//	write: each completed slice is queued immediately, upload workers fetch
//	       signed URLs in small batches and PUT them in parallel.
//
// Nothing touches disk. A token pool of `window` slots bounds how many
// slices may be fetched but not yet uploaded; when the uploader is slower
// the readers block until a slot is released, so memory stays bounded at
// roughly window × slice size instead of growing with the whole file.
func (e *Engine) streamTransferHybrid(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads, readN int, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	size := f.entry.Size
	if size <= 0 || sliceSize <= 0 {
		return nil, fmt.Errorf("无效的文件大小: %d", size)
	}
	if readN < 1 {
		readN = 1
	}
	ar.setChannel(fmt.Sprintf("混合通道/读%d", readN))

	linkCtx, linkCancel := context.WithTimeout(ctx, 60*time.Second)
	link, headers, err := q.DownloadLink(linkCtx, f.entry.FID)
	linkCancel()
	if err != nil {
		return nil, fmt.Errorf("获取下载地址失败: %w", err)
	}
	info := quark.DownloadInfo{URL: link, Header: headers}

	session, acceptedSlice, err := c.BeginUploadWithSize(ctx, parentID, f.entry.Name, size, sliceSize)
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
	partCount := cas.ExpectedParts(size, sliceSize)
	if rapid {
		ar.setRapid(true)
		e.logs.Info(ar.RunID, "⚡ 命中秒传：%s（云端已有相同内容，跳过上传）", f.entry.Name)
	}

	preferredWindow := 0
	if e.st != nil {
		preferredWindow = e.st.Config().StreamWindow
	}
	window := streamWindow(preferredWindow)
	upWorkers := clampUploadWorkers(threads)
	e.logs.Info(ar.RunID, "开始传输：%s（分片 %s · %d 片，读并发 %d，上传线程 %d，内存窗口 %d ≈ %s）",
		f.entry.Name, humanBytes(sliceSize), partCount, readN, upWorkers, window, humanBytes(int64(window)*sliceSize))

	tCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopMemLog := e.startMemLog(tCtx, ar.RunID)
	defer stopMemLog()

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
				if instD > 0 || instU > 0 {
					lastMove = now
				}
				ar.setStalled(now.Sub(lastMove) > 20*time.Second)
				if onProgress != nil {
					onProgress(d, u, smoothD, smoothU)
				}
			}
		}
	}()
	defer close(progressDone)

	hasher := cas.NewHasher(sliceSize)

	// Memory window: tokens are acquired before a slice is fetched and
	// returned only after it has been uploaded (or hashed, for 秒传). This
	// caps in-flight slice buffers at `window` regardless of file size.
	slots := make(chan struct{}, window)
	releaseSlot := func() { <-slots }

	// Upload side.
	sliceCh := make(chan singleSlice, window)
	var upWg sync.WaitGroup
	if !rapid {
		upWg.Add(1)
		go func() {
			defer upWg.Done()
			dispatchSlices(tCtx, session, sliceCh, upWorkers, window, &upBytes, fail)
		}()
	} else {
		// Rapid: drain the queue and return tokens without uploading.
		upWg.Add(1)
		go func() {
			defer upWg.Done()
			for s := range sliceCh {
				if s.release != nil {
					s.release()
				}
			}
		}()
	}

	// ---- read side: readN ordered range streams ----
	results := make(chan fetchedSliceData, readN)
	idxCh := make(chan int)
	var fetchWg sync.WaitGroup
	workers := readN
	if workers > partCount {
		workers = partCount
	}
	for i := 0; i < workers; i++ {
		fetchWg.Add(1)
		go func() {
			defer fetchWg.Done()
			for idx := range idxCh {
				// The window token was acquired in index order by the feeder
				// before this index was handed out.
				if tCtx.Err() != nil {
					releaseSlot()
					return
				}
				startOff := int64(idx) * sliceSize
				endOff := startOff + sliceSize - 1
				if endOff >= size {
					endOff = size - 1
				}
				data, err := e.fetchSliceOnce(tCtx, q, info, startOff, endOff, endOff-startOff+1, &downBytes)
				if err != nil {
					releaseSlot()
					fail(fmt.Errorf("下载分片 %d 失败: %w", idx+1, err))
					return
				}
				select {
				case results <- fetchedSliceData{idx: idx, data: data, release: releaseSlot}:
				case <-tCtx.Done():
					releaseSlot()
					return
				}
			}
		}()
	}
	go func() {
		defer close(idxCh)
		for i := 0; i < partCount; i++ {
			// Acquire tokens strictly in index order. A worker may finish
			// out of order, but the next slice the assembler needs is
			// guaranteed to own a token, so small windows cannot deadlock.
			select {
			case slots <- struct{}{}:
			case <-tCtx.Done():
				return
			}
			select {
			case idxCh <- i:
			case <-tCtx.Done():
				releaseSlot()
				return
			}
		}
	}()
	go func() {
		fetchWg.Wait()
		close(results)
	}()

	// Assembler: hash strictly in order, queue slices for upload immediately.
	assembled := make(chan struct{})
	go func() {
		defer close(assembled)
		defer close(sliceCh)
		pending := map[int][]byte{}
		pendingRel := map[int]func(){}
		releasePending := func() {
			for _, rel := range pendingRel {
				if rel != nil {
					rel()
				}
			}
			pendingRel = map[int]func(){}
		}
		next := 0
		for res := range results {
			pending[res.idx] = res.data
			pendingRel[res.idx] = res.release
			for {
				data, ok := pending[next]
				if !ok {
					break
				}
				rel := pendingRel[next]
				delete(pending, next)
				delete(pendingRel, next)
				if _, err := hasher.Write(data); err != nil {
					if rel != nil {
						rel()
					}
					releasePending()
					fail(fmt.Errorf("哈希分片 %d: %w", next+1, err))
					return
				}
				select {
				case sliceCh <- singleSlice{part: next + 1, data: data, release: rel}:
				case <-tCtx.Done():
					if rel != nil {
						rel()
					}
					releasePending()
					return
				}
				next++
			}
		}
		releasePending()
	}()

	<-assembled
	upWg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if failErr != nil {
		return nil, failErr
	}
	if tCtx.Err() != nil {
		return nil, fmt.Errorf("传输被中止")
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
		onProgress(size, size, 0, 0)
	}
	dur := time.Since(start).Seconds()
	res := &streamResult{
		Hashes:     hashes,
		UploadedID: entry.ID,
		Rapid:      rapid,
		SliceSize:  sliceSize,
	}
	if dur > 0 {
		res.DownSpeed = int64(float64(downBytes.Load()) / dur)
		res.UpSpeed = int64(float64(upBytes.Load()) / dur)
	}
	return res, nil
}

// dispatchSlices uploads slices with N workers, fetching signed URLs in small
// batches (uploadFetchBatch) so uploads start as soon as slices arrive. Each
// slice owns a memory-window token; it is returned as soon as the slice's PUT
// finishes (or the batch is abandoned on error/cancel).
func dispatchSlices(ctx context.Context, session *cloud189.UploadSession, in <-chan singleSlice, workers, window int, upBytes *atomic.Int64, fail func(error)) {
	type job struct {
		url     cloud189.PartURL
		data    []byte
		release func()
	}
	workers = clampUploadWorkers(workers)
	batchSize := uploadFetchBatch()
	if batchSize > window {
		// Every slice in a fetch batch holds a window token until its PUT
		// finishes; a batch larger than the window could wait forever for
		// slices that cannot be fetched yet.
		batchSize = window
	}
	if batchSize < 1 {
		batchSize = 1
	}
	jobCh := make(chan job, workers*2)
	var fetchWg sync.WaitGroup

	fetchWg.Add(1)
	go func() {
		defer fetchWg.Done()
		defer close(jobCh)
		batch := make([]singleSlice, 0, batchSize)
		infos := make([]string, 0, batchSize)
		releaseAll := func() {
			for _, s := range batch {
				if s.release != nil {
					s.release()
				}
			}
			batch = batch[:0]
			infos = infos[:0]
		}
		flush := func() bool {
			if len(batch) == 0 {
				return true
			}
			urls, err := session.FetchPartURLs(ctx, infos)
			if err != nil {
				releaseAll()
				fail(fmt.Errorf("获取分片上传地址失败: %w", err))
				return false
			}
			byPart := map[int]cloud189.PartURL{}
			for _, u := range urls {
				byPart[u.PartNumber] = u
			}
			for i, s := range batch {
				u, ok := byPart[s.part]
				if !ok {
					for _, rest := range batch[i:] {
						if rest.release != nil {
							rest.release()
						}
					}
					batch = batch[:0]
					infos = infos[:0]
					fail(fmt.Errorf("分片 %d 缺少上传地址", s.part))
					return false
				}
				select {
				case jobCh <- job{url: u, data: s.data, release: s.release}:
				case <-ctx.Done():
					for _, rest := range batch[i:] {
						if rest.release != nil {
							rest.release()
						}
					}
					batch = batch[:0]
					infos = infos[:0]
					return false
				}
			}
			batch = batch[:0]
			infos = infos[:0]
			return true
		}
		for s := range in {
			batch = append(batch, s)
			infos = append(infos, fmt.Sprintf("%d-%s", s.part, base64SliceMD5(s.data)))
			if len(batch) >= batchSize {
				if !flush() {
					return
				}
			}
		}
		flush()
	}()

	var putWg sync.WaitGroup
	for i := 0; i < workers; i++ {
		putWg.Add(1)
		go func() {
			defer putWg.Done()
			for {
				var (
					j  job
					ok bool
				)
				select {
				case j, ok = <-jobCh:
				case <-ctx.Done():
					return
				}
				if !ok {
					return
				}
				counter := &countingReader{r: bytes.NewReader(j.data), counter: upBytes}
				err := session.SendPart(ctx, j.url, counter, int64(len(j.data)))
				if j.release != nil {
					j.release()
				}
				if err != nil {
					fail(fmt.Errorf("上传分片 %d 失败: %w", j.url.PartNumber, err))
					return
				}
			}
		}()
	}
	putWg.Wait()
	fetchWg.Wait()
	// On error/cancel some queued jobs may not have been picked up; return
	// their tokens so the window accounting stays balanced.
	for j := range jobCh {
		if j.release != nil {
			j.release()
		}
	}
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

// base64SliceMD5 returns the base64(raw md5) of a slice, the 189 partInfo form.
func base64SliceMD5(data []byte) string {
	sum := md5.Sum(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}
