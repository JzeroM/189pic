package syncer

import (
	"context"
	"fmt"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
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
func (e *Engine) streamFileWithRetry(ctx context.Context, ar *ActiveRun, q *quark.Client, c *cloud189.Client, f sourceFile, parentID string, sliceSize int64, threads int, washPlan *wash.Plan, onProgress func(down, up int64, downSpeed, upSpeed float64)) (*streamResult, error) {
	attempts := len(backoffDelays) + 1
	var lastErr error

	readN := readConcurrency(0)
	if e.st != nil {
		readN = readConcurrency(e.st.Config().ReadConcurrency)
	}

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
		// Drop pooled connections before each attempt: a stalled/aborted
		// request can leave a half-dead HTTP/2 stream that would make every
		// subsequent request hang until the response-header timeout.
		q.CloseIdleConnections()

		res, err := e.streamTransferOrdered(ctx, ar, q, c, f, parentID, sliceSize, threads, readN, washPlan, onProgress)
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
