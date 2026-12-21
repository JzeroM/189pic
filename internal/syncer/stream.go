package syncer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
)

// streamResult is the outcome of one streaming transfer.
type streamResult struct {
	Hashes     *cas.Hashes
	UploadedID string
	Rapid      bool
	DownSpeed  int64 // average bytes/sec
	UpSpeed    int64 // average bytes/sec (0 when rapid)
	// SliceSize is the slice size actually accepted by the endpoint; the CAS
	// must record this value (it may differ from the formula's guess).
	SliceSize int64
}

// streamWindow bounds how many slices are held in memory at once
// (memory ≈ window × slice size).
func streamWindow(preferred int) int {
	if v := os.Getenv("Q2T_STREAM_WINDOW"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampWindow(n)
		}
	}
	if preferred > 0 {
		return clampWindow(preferred)
	}
	return 16
}

func clampWindow(n int) int {
	if n > 64 {
		return 64
	}
	return n
}

// fileParallel resolves how many files stream concurrently (env > web
// setting > default), bounded to 1..4.
func fileParallel(preferred int) int {
	if v := os.Getenv("Q2T_FILE_PARALLEL"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampFileParallel(n)
		}
	}
	if preferred > 0 {
		return clampFileParallel(preferred)
	}
	return 2
}

func clampFileParallel(n int) int {
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

// upBatch is how many slice URLs are requested per getMultiUploadUrls call.
const upBatch = 8

type fetchedSlice struct {
	idx  int
	data []byte
	b64  string
}

type uploadJob struct {
	part int
	b64  string
	data *[]byte
}

// streamTransfer moves one file from quark to 189 in a single pass: slices
// are fetched by parallel range requests, hashed in order, and each slice is
// uploaded as soon as its digest is known. Nothing touches disk.
//
// The per-slice token limits memory: a slice's buffer lives from fetch until
// its upload finished (or, on 秒传, until it was hashed).
func (e *Engine) streamTransfer(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads int, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	size := f.entry.Size

	linkCtx, linkCancel := context.WithTimeout(ctx, 60*time.Second)
	link, headers, err := q.DownloadLink(linkCtx, f.entry.FID)
	linkCancel()
	if err != nil {
		return nil, fmt.Errorf("获取下载地址失败: %w", err)
	}
	info := quark.DownloadInfo{URL: link, Header: headers}

	// Open the upload session first: it reports whether the cloud already
	// has the data (秒传), which lets us skip sending parts entirely.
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

	tCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		downBytes atomic.Int64
		upBytes   atomic.Int64
		firstErr  error
		errOnce   sync.Once
	)
	fail := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	preferred := 0
	if e.st != nil {
		preferred = e.st.Config().StreamWindow
	}
	window := streamWindow(preferred)
	tokens := make(chan struct{}, window)
	for i := 0; i < window; i++ {
		tokens <- struct{}{}
	}

	results := make(chan fetchedSlice, window)
	idxCh := make(chan int)
	ready := make(chan uploadJob, window)
	putJobs := make(chan putJob, window)

	// ---- upload workers: PUT slices to their signed URLs ----
	var upWg sync.WaitGroup
	if !rapid {
		if threads < 1 {
			threads = 3
		}
		if threads > 32 {
			threads = 32
		}
		for i := 0; i < threads; i++ {
			upWg.Add(1)
			go func() {
				defer upWg.Done()
				for job := range putJobs {
					if tCtx.Err() != nil {
						return
					}
					counter := &countingReader{r: bytes.NewReader(*job.data), counter: &upBytes}
					err := session.SendPart(tCtx, job.url, counter, int64(len(*job.data)))
					*job.data = nil
					tokens <- struct{}{}
					if err != nil {
						fail(fmt.Errorf("上传分片 %d 失败: %w", job.part, err))
						return
					}
				}
			}()
		}
	}

	// ---- upload dispatcher: batch-fetch signed URLs, feed the workers ----
	var dispWg sync.WaitGroup
	if !rapid {
		dispWg.Add(1)
		go func() {
			defer dispWg.Done()
			defer close(putJobs)
			batch := make([]uploadJob, 0, upBatch)
			flush := func() {
				if len(batch) == 0 {
					return
				}
				infos := make([]string, len(batch))
				for i, j := range batch {
					infos[i] = fmt.Sprintf("%d-%s", j.part, j.b64)
				}
				urls, err := session.FetchPartURLs(tCtx, infos)
				if err != nil {
					fail(fmt.Errorf("获取分片上传地址失败: %w", err))
					return
				}
				byPart := map[int]cloud189.PartURL{}
				for _, u := range urls {
					byPart[u.PartNumber] = u
				}
				for _, j := range batch {
					u, ok := byPart[j.part]
					if !ok {
						fail(fmt.Errorf("分片 %d 缺少上传地址", j.part))
						return
					}
					select {
					case putJobs <- putJob{part: j.part, url: u, data: j.data}:
					case <-tCtx.Done():
						return
					}
				}
				batch = batch[:0]
			}
			for {
				j, ok := <-ready
				if !ok {
					flush()
					return
				}
				batch = append(batch, j)
			drain:
				for len(batch) < upBatch {
					select {
					case j2, ok2 := <-ready:
						if !ok2 {
							flush()
							return
						}
						batch = append(batch, j2)
					default:
						break drain
					}
				}
				flush()
			}
		}()
	}

	// ---- fetch workers: parallel range GETs, one slice per request ----
	var fetchWg sync.WaitGroup
	dlWorkers := dlConcurrency(0)
	if dlWorkers > window {
		dlWorkers = window
	}
	for i := 0; i < dlWorkers; i++ {
		fetchWg.Add(1)
		go func() {
			defer fetchWg.Done()
			for idx := range idxCh {
				if tCtx.Err() != nil {
					return
				}
				select {
				case <-tCtx.Done():
					return
				case <-tokens:
				}
				data, b64, err := e.fetchSlice(tCtx, q, info, idx, sliceSize, size, &downBytes)
				if err != nil {
					tokens <- struct{}{}
					fail(fmt.Errorf("下载分片 %d 失败: %w", idx+1, err))
					return
				}
				select {
				case results <- fetchedSlice{idx: idx, data: data, b64: b64}:
				case <-tCtx.Done():
					tokens <- struct{}{}
					return
				}
			}
		}()
	}

	go func() {
		defer close(idxCh)
		for i := 0; i < partCount; i++ {
			select {
			case idxCh <- i:
			case <-tCtx.Done():
				return
			}
		}
	}()
	go func() {
		fetchWg.Wait()
		close(results)
	}()

	// ---- assembler: hashes slices in order, schedules their upload ----
	hasher := cas.NewHasher(sliceSize)
	go func() {
		defer close(ready)
		pending := map[int]fetchedSlice{}
		next := 0
		for fs := range results {
			pending[fs.idx] = fs
			for {
				cur, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				if _, err := hasher.Write(cur.data); err != nil {
					fail(fmt.Errorf("哈希分片 %d: %w", next+1, err))
					return
				}
				if rapid {
					cur.data = nil
					tokens <- struct{}{}
				} else {
					data := cur.data
					select {
					case ready <- uploadJob{part: next + 1, b64: cur.b64, data: &data}:
					case <-tCtx.Done():
						return
					}
				}
				next++
			}
		}
	}()

	// Progress ticker: smoothed dual speeds + stall badge.
	start := time.Now()
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var lastDown, lastUp int64
		last := time.Now()
		smoothD, smoothU := 0.0, 0.0
		lastMove := time.Now()
		for {
			select {
			case <-done:
				return
			case <-tCtx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				elapsed := now.Sub(last).Seconds()
				d := downBytes.Load()
				u := upBytes.Load()
				instD, instU := 0.0, 0.0
				if elapsed >= 0.05 {
					instD = float64(d-lastDown) / elapsed
					instU = float64(u-lastUp) / elapsed
				}
				lastDown, lastUp, last = d, u, now
				// EMA smoothing so brief silences do not flash 0 B/s.
				const alpha = 0.35
				smoothD = alpha*instD + (1-alpha)*smoothD
				smoothU = alpha*instU + (1-alpha)*smoothU
				if instD > 0 || instU > 0 {
					lastMove = now
				}
				stalled := now.Sub(lastMove) > 20*time.Second
				ar.setStalled(stalled)
				if onProgress != nil {
					onProgress(d, u, smoothD, smoothU)
				}
			}
		}
	}()

	upWg.Wait()
	dispWg.Wait()
	close(done)
	ar.setStalled(false)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if firstErr != nil {
		return nil, firstErr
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
	if onProgress != nil {
		onProgress(size, size, 0, 0)
	}
	return res, nil
}

type putJob struct {
	part int
	url  cloud189.PartURL
	data *[]byte
}

// fetchSlice downloads one slice with per-slice retries and stall detection.
func (e *Engine) fetchSlice(ctx context.Context, q *quark.Client, info quark.DownloadInfo, idx int, sliceSize, total int64, downBytes *atomic.Int64) ([]byte, string, error) {
	start := int64(idx) * sliceSize
	end := start + sliceSize - 1
	if end >= total {
		end = total - 1
	}
	length := end - start + 1

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, "", ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		data, err := e.fetchSliceOnce(ctx, q, info, start, end, length, downBytes)
		if err == nil {
			sum := md5.Sum(data)
			return data, base64.StdEncoding.EncodeToString(sum[:]), nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		lastErr = err
	}
	return nil, "", lastErr
}

func (e *Engine) fetchSliceOnce(ctx context.Context, q *quark.Client, info quark.DownloadInfo, start, end, length int64, downBytes *atomic.Int64) ([]byte, error) {
	fCtx, guard := newStallGuard(ctx, stallTimeout(), nil)
	defer guard.close()
	rc, err := q.OpenRange(fCtx, info, start, end)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	counter := &countingReader{r: rc, guard: guard, counter: downBytes}
	raw, err := io.ReadAll(counter)
	if serr := guard.stalledErr(); serr != nil {
		return nil, serr
	}
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != length {
		return nil, fmt.Errorf("分段长度不符: %d != %d", len(raw), length)
	}
	return raw, nil
}

// countingReader feeds the stall guard and a shared byte counter.
type countingReader struct {
	r       io.Reader
	guard   *stallGuard
	counter *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		if c.guard != nil {
			c.guard.touch()
		}
		if c.counter != nil {
			c.counter.Add(int64(n))
		}
	}
	return n, err
}
