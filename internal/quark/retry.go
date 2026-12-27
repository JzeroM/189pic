package quark

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

// APIError preserves the Quark API status/code so callers can distinguish
// transient failures from definitive auth/link errors.
type APIError struct {
	HTTPStatus int
	Status     int
	Code       int
	Message    string
	Raw        string
	Prefix     string
}

func (e *APIError) Error() string {
	if e.Prefix != "" {
		return e.Prefix
	}
	if e.Raw != "" {
		return e.Raw
	}
	return "夸克接口错误: " + e.Message
}

// RetryBackoffs are the short delays after each failed safe read attempt.
var RetryBackoffs = []time.Duration{300 * time.Millisecond, 800 * time.Millisecond, 1500 * time.Millisecond}

// IsTransientError reports whether err is likely to succeed on a short retry.
func IsTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		if ae.HTTPStatus == 429 || ae.HTTPStatus >= 500 || ae.Status == 429 || ae.Status >= 500 || ae.Code == 429 {
			return true
		}
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() || ne.Temporary() {
			return true
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, token := range []string{
		"timeout", "timed out", "超时", "connection reset", "connection refused", "broken pipe",
		"eof", "temporarily", "429", "too many requests", "rate limit", "500", "502", "503", "504",
		"系统繁忙", "请求频繁", "请求过于频繁", "稍后重试", "服务繁忙", "服务不可用", "内部错误",
	} {
		if strings.Contains(low, token) {
			return true
		}
	}
	return false
}

// IsAuthError reports whether err is a definitive authentication/cookie failure.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		if ae.HTTPStatus == 401 || ae.Status == 401 || ae.Code == 401 || ae.Code == 11001 || ae.Code == 14001 {
			return true
		}
	}
	low := strings.ToLower(err.Error())
	for _, token := range []string{
		"cookie 无效", "cookie无效", "cookie 失效", "cookie失效", "未登录", "登录失效", "登录已过期", "请重新登录", "unauthorized", "not login", "login expired", "invalid session",
	} {
		if strings.Contains(low, token) {
			return true
		}
	}
	return false
}

// sleepRetry waits for the retry backoff or the context deadline.
func sleepRetry(ctx context.Context, attempt int) bool {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(RetryBackoffs) {
		attempt = len(RetryBackoffs) - 1
	}
	d := RetryBackoffs[attempt]
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// RetryRead runs a safe read-only operation up to 3 retries (4 attempts) on
// transient errors with short backoff.
func RetryRead(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt <= len(RetryBackoffs); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = fn()
		if err == nil || !IsTransientError(err) || attempt == len(RetryBackoffs) {
			return err
		}
		if !sleepRetry(ctx, attempt) {
			return ctx.Err()
		}
	}
	return err
}

func isSafeReadRequest(method, path string) bool {
	if strings.EqualFold(method, "GET") {
		return true
	}
	if strings.EqualFold(method, "POST") {
		switch {
		case strings.HasSuffix(path, "/share/sharepage/token"),
			strings.HasSuffix(path, "/file/download"):
			return true
		}
	}
	return false
}
