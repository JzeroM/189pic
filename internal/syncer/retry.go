package syncer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/uhttp"
	"github.com/JzeroM/189pic/internal/wash"
)

// backoffDelays is the escalating retry ladder (2s / 6s / 15s / 60s).
var backoffDelays = []time.Duration{
	2 * time.Second,
	6 * time.Second,
	15 * time.Second,
	60 * time.Second,
}

// streamFileWithRetry runs one file through the sequential pipeline with an
// escalating backoff. The download link is re-fetched on every attempt (quark
// URLs carry an expiry) and idle/wedged connections are dropped first, so a
// retry always starts on a fresh connection instead of a possibly-dead one.
//
// Source existence is confirmed by that per-attempt link fetch itself (and by
// 404/410 on the data request): a deleted file reports 文件不存在 there, so a
// file that just left the waiting queue is caught on its very first attempt.
// No parent-folder listing runs per attempt — listing the folder for every
// file of the same directory stalled transfers behind a directory fetch and
// kept the speed badge at zero.
func (e *Engine) streamFileWithRetry(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads int, washPlan *wash.Plan, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	attempts := len(backoffDelays) + 1
	var lastErr error
	rel := path.Join(f.relDir, f.entry.Name)

	readN := readConcurrency(0)
	if e.st != nil {
		readN = readConcurrency(e.st.Config().ReadConcurrency)
	}
	if n := ar.getJobReadN(); n > 0 {
		readN = n
	}

	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt > 0 {
			delay := backoffDelays[attempt-1]
			e.logs.Warn(ar.RunID, "%s 第 %d 次失败（%s），%s 后重试并重新获取下载直链",
				f.entry.Name, attempt, shortErr(lastErr), delay)
			ar.setFileRetrying(rel, attempt, delay, shortErr(lastErr))
			// Release the parallel slot while sleeping so other queued files
			// can keep transferring instead of waiting behind a retry.
			ar.notifyRetryWait(ctx, rel)
			ar.setSpeed(0, 0)
			ar.setStalled(false)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			ar.setFileDetail(rel, "等待空闲连接继续重试…", "retry")
		}
		if err := ar.acquireAttemptSlot(ctx); err != nil {
			return nil, err
		}
		ar.setFileRunning(rel)
		// Drop pooled connections before each attempt: a stalled/aborted
		// request can leave a half-dead HTTP/2 stream that would make every
		// subsequent request hang until the response-header timeout.
		q.CloseIdleConnections()

		res, err := e.streamTransferOrdered(ctx, ar, q, c, f, parentID, sliceSize, threads, readN, washPlan, onProgress)
		ar.releaseAttemptSlot()
		if err == nil {
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A manually deleted source file is not a transient transfer error:
		// stop immediately (no backoff, no cooldown) and report it as skipped.
		// The error text is normally conclusive (link API / HTTP 404/410); the
		// folder listing is only a fallback for generic wording.
		if isSourceMissingError(err) || sourceMissing(ctx, q, f) {
			return nil, errSourceMissing
		}
		lastErr = err
	}
	return nil, fmt.Errorf("重试 %d 次后仍失败: %w", attempts, lastErr)
}

// isSourceMissingError recognises errors that clearly mean the source file (or
// its folder) no longer exists.
func isSourceMissingError(err error) bool {
	if err == nil {
		return false
	}
	var se *uhttp.StatusError
	if errors.As(err, &se) && (se.Code == 404 || se.Code == 410) {
		return true
	}
	msg := strings.ToLower(err.Error())
	// Only trust source-missing wording from Quark API / download errors; an
	// unrelated Tianyi 404 body ("404 page not found") must still be retried.
	for _, status := range []string{"夸克 http 404", "夸克 http 410", "夸克下载失败: http 404", "夸克下载失败: http 410"} {
		if strings.Contains(msg, status) {
			return true
		}
	}
	if strings.Contains(msg, "夸克接口错误") || strings.Contains(msg, "夸克下载失败") {
		for _, key := range []string{"不存在", "已删除", "文件已删除", "not found", "not exist", "no such file", "deleted"} {
			if strings.Contains(msg, key) {
				return true
			}
		}
	}
	return false
}

// sourceMissing re-checks the source file in its Quark parent folder. This
// catches the case where the download link API reports a generic error after
// the file was removed by hand. Unknown listing errors assume it still exists
// so unrelated network failures keep their normal retry behavior.
func sourceMissing(ctx context.Context, q *quark.Client, f sourceFile) bool {
	if q == nil || f.entry.FID == "" || f.parentID == "" {
		return false
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	entries, err := q.List(lctx, f.parentID)
	if err != nil {
		return isSourceMissingError(err)
	}
	for _, en := range entries {
		if !en.IsDir && en.FID == f.entry.FID {
			return false
		}
	}
	return true
}
