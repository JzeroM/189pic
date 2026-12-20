package syncer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
)

// transferChannel resolves which read channel to use for a file.
//
//	"single"   — one TCP stream (OpenList / taosync approach): jitter does
//	             not get amplified by many connections;
//	"parallel" — N range streams (highest throughput on a good link);
//	"auto"     — parallel first, automatic fallback to single on failure.
func transferChannel(preferred string) string {
	if v := os.Getenv("Q2T_TRANSFER_MODE"); v != "" {
		preferred = v
	}
	switch strings.ToLower(strings.TrimSpace(preferred)) {
	case "parallel":
		return "parallel"
	case "auto":
		return "auto"
	default:
		return "single"
	}
}

// backoffDelays is the escalating retry ladder (2s / 6s / 15s / 60s).
var backoffDelays = []time.Duration{
	2 * time.Second,
	6 * time.Second,
	15 * time.Second,
	60 * time.Second,
}

// streamFileWithRetry runs one file with the configured channel and an
// escalating backoff. The download link is re-fetched on every attempt
// because quark URLs carry an expiry.
func (e *Engine) streamFileWithRetry(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads int, mode string, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	attempts := len(backoffDelays) + 1
	var lastErr error
	channel := transferChannel(mode)

	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt > 0 {
			delay := backoffDelays[attempt-1]
			e.logs.Warn(ar.RunID, "%s 第 %d 次失败（%s），%s 后重试并重新获取下载直链",
				f.entry.Name, attempt, shortErr(lastErr), delay)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			ar.setSpeed(0, 0)
			ar.setStalled(false)
		}

		// After the first failure in auto mode, fall back to the stable
		// single-stream read.
		if attempt == 1 && channel == "auto" {
			channel = "single"
			e.logs.Warn(ar.RunID, "%s：并发通道失败，自动切换为单流通道", f.entry.Name)
		}

		var (
			res *streamResult
			err error
		)
		if channel == "parallel" {
			res, err = e.streamTransfer(ctx, ar, q, c, f, parentID, sliceSize, threads, onProgress)
		} else {
			res, err = e.streamTransferSingle(ctx, ar, q, c, f, parentID, sliceSize, threads, onProgress)
		}
		if err == nil {
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lastErr = err
	}
	return nil, fmt.Errorf("重试 %d 次后仍失败: %w", attempts, lastErr)
}

// streamTransferSingle is the OpenList/taosync read pattern: ONE range GET
// stream is read sequentially; every completed slice is hashed in order and
// handed to the parallel upload workers immediately. Nothing touches disk.
func (e *Engine) streamTransferSingle(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads int, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	size := f.entry.Size
	if size <= 0 || sliceSize <= 0 {
		return nil, fmt.Errorf("无效的文件大小: %d", size)
	}

	linkCtx, linkCancel := context.WithTimeout(ctx, 60*time.Second)
	link, headers, err := q.DownloadLink(linkCtx, f.entry.FID)
	linkCancel()
	if err != nil {
		return nil, fmt.Errorf("获取下载地址失败: %w", err)
	}
	info := quark.DownloadInfo{URL: link, Header: headers}

	session, err := c.BeginUpload(ctx, parentID, f.entry.Name, size, sliceSize)
	if err != nil {
		return nil, err
	}
	rapid := session.Rapid
	if rapid {
		ar.setRapid(true)
		e.logs.Info(ar.RunID, "⚡ 命中秒传：%s（云端已有相同内容，跳过上传）", f.entry.Name)
	}

	tCtx, cancel := context.WithCancel(ctx)
	defer cancel()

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

	// Progress ticker: smoothed dual speeds + stall badge.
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

	// ---- upload side: workers + batched signed URL fetch ----
	hasher := cas.NewHasher(sliceSize)
	sliceCh := make(chan singleSlice, 8)
	var upWg sync.WaitGroup
	if !rapid {
		workers := threads
		if workers < 1 {
			workers = 3
		}
		if workers > 32 {
			workers = 32
		}
		// Batch URL fetch worker.
		upWg.Add(1)
		go func() {
			defer upWg.Done()
			dispatchSlices(tCtx, session, sliceCh, workers, &upBytes, fail)
		}()
	}

	// ---- read side: ONE stream, sliced in order ----
	fCtx, guard := newStallGuard(tCtx, stallTimeout(), func(reason string) {
		e.logs.Warn(ar.RunID, "%s：%s", f.entry.Name, reason)
	})
	defer guard.close()

	body, _, err := q.OpenDownload(fCtx, info, 0)
	if err != nil {
		close(sliceCh)
		upWg.Wait()
		return nil, err
	}
	defer body.Close()

	reader := &countingReader{r: body, guard: guard, counter: &downBytes}
	buf := make([]byte, 1024*1024)
	held := make([]byte, 0, sliceSize)
	part := 1

readLoop:
	for {
		if tCtx.Err() != nil {
			break
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			held = append(held, buf[:n]...)
			for int64(len(held)) >= sliceSize {
				chunk := make([]byte, sliceSize)
				copy(chunk, held)
				held = append(held[:0], held[sliceSize:]...)
				if _, err := hasher.Write(chunk); err != nil {
					fail(fmt.Errorf("哈希分片 %d: %w", part, err))
					break readLoop
				}
				if rapid {
					part++
					continue
				}
				select {
				case sliceCh <- singleSlice{part: part, data: chunk}:
				case <-tCtx.Done():
					break readLoop
				}
				part++
			}
			if int64(cap(held)) > 4*sliceSize {
				// Reclaim the growing backing array.
				held = append([]byte(nil), held...)
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			if serr := guard.stalledErr(); serr != nil {
				fail(serr)
			} else {
				fail(fmt.Errorf("读取下载流: %w", rerr))
			}
			break
		}
	}
	if len(held) > 0 && failErr == nil {
		if _, err := hasher.Write(held); err != nil {
			fail(fmt.Errorf("哈希尾分片: %w", err))
		} else if !rapid {
			select {
			case sliceCh <- singleSlice{part: part, data: held}:
			case <-tCtx.Done():
			}
		}
	}
	close(sliceCh)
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
	}
	if dur > 0 {
		res.DownSpeed = int64(float64(downBytes.Load()) / dur)
		res.UpSpeed = int64(float64(upBytes.Load()) / dur)
	}
	return res, nil
}

type singleSlice struct {
	part int
	data []byte
}

// dispatchSlices uploads slices with N workers, fetching signed URLs in
// batches so the upload side keeps up with the single download stream.
func dispatchSlices(ctx context.Context, session *cloud189.UploadSession, in <-chan singleSlice, workers int, upBytes *atomic.Int64, fail func(error)) {
	type job struct {
		url  cloud189.PartURL
		data []byte
	}
	jobCh := make(chan job, workers*2)
	var fetchWg sync.WaitGroup

	// URL fetcher: batches up to 8 slices per API call.
	fetchWg.Add(1)
	go func() {
		defer fetchWg.Done()
		defer close(jobCh)
		infos := make([]string, 0, 8)
		batch := make([]singleSlice, 0, 8)
		flush := func() bool {
			if len(batch) == 0 {
				return true
			}
			urls, err := session.FetchPartURLs(ctx, infos)
			if err != nil {
				fail(fmt.Errorf("获取分片上传地址失败: %w", err))
				return false
			}
			byPart := map[int]cloud189.PartURL{}
			for _, u := range urls {
				byPart[u.PartNumber] = u
			}
			for _, s := range batch {
				u, ok := byPart[s.part]
				if !ok {
					fail(fmt.Errorf("分片 %d 缺少上传地址", s.part))
					return false
				}
				select {
				case jobCh <- job{url: u, data: s.data}:
				case <-ctx.Done():
					return false
				}
			}
			infos = infos[:0]
			batch = batch[:0]
			return true
		}
		for s := range in {
			batch = append(batch, s)
			infos = append(infos, fmt.Sprintf("%d-%s", s.part, base64SliceMD5(s.data)))
			if len(batch) >= 8 {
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
				if err := session.SendPart(ctx, j.url, counter, int64(len(j.data))); err != nil {
					fail(fmt.Errorf("上传分片 %d 失败: %w", j.url.PartNumber, err))
					return
				}
			}
		}()
	}
	putWg.Wait()
	fetchWg.Wait()
}

// base64SliceMD5 returns the base64(raw md5) of a slice, the 189 partInfo form.
func base64SliceMD5(data []byte) string {
	sum := md5.Sum(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}
