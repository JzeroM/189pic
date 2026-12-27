package cloud189

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

var tianyiRetryBackoffs = []time.Duration{300 * time.Millisecond, 800 * time.Millisecond, 1500 * time.Millisecond}

// IsTransientError reports whether a 189/network failure is likely temporary.
func IsTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"timeout", "timed out", "超时", "connection reset", "connection refused", "broken pipe",
		"eof", "temporarily", "429", "too many requests", "rate limit", "500", "502", "503", "504",
		"系统繁忙", "请求频繁", "请求过于频繁", "稍后重试", "服务繁忙", "服务不可用",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// IsAuthError reports whether err is a definitive 189 login/session failure.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"invalidsessionkey", "usersessionbo is null", "userinvalidopentoken", "token 无效", "token无效",
		"登录已失效", "登录失效", "请重新登录", "not logged in", "session expired", "unauthorized", "401",
		"refresh token is empty", "refresh token failed",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func sleepTianyiRetry(ctx context.Context, attempt int) bool {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(tianyiRetryBackoffs) {
		attempt = len(tianyiRetryBackoffs) - 1
	}
	timer := time.NewTimer(tianyiRetryBackoffs[attempt])
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// RetryRead retries a safe read-only operation up to 3 times with short
// backoff when it fails with a transient network/API error.
func RetryRead(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt <= len(tianyiRetryBackoffs); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = fn()
		if err == nil || !IsTransientError(err) || attempt == len(tianyiRetryBackoffs) {
			return err
		}
		if !sleepTianyiRetry(ctx, attempt) {
			return ctx.Err()
		}
	}
	return err
}
