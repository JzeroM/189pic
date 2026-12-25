package share

import (
	"errors"
	"strings"
)

// LinkInvalidError marks a share link as unusable (expired/cancelled/empty)
// so the UI can show a dedicated warning and offer replacing the link.
type LinkInvalidError struct {
	Reason string
}

func (e *LinkInvalidError) Error() string { return e.Reason }

// IsLinkInvalid reports whether err is a LinkInvalidError.
func IsLinkInvalid(err error) (*LinkInvalidError, bool) {
	var le *LinkInvalidError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}

// classifyShareError converts known Quark share-link failures into a
// LinkInvalidError with a user-facing reason, while leaving network/cookie
// errors untouched.
func classifyShareError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := IsLinkInvalid(err); ok {
		return err
	}
	msg := strings.TrimSpace(err.Error())
	low := strings.ToLower(msg)
	reason := ""
	switch {
	case strings.Contains(low, "提取码") || strings.Contains(low, "passcode") || strings.Contains(low, "密码错误"):
		reason = "分享提取码错误"
	case strings.Contains(low, "过期") || strings.Contains(low, "失效") || strings.Contains(low, "expired") || strings.Contains(low, "有效期"):
		reason = "分享链接已过期或失效"
	case strings.Contains(low, "取消") || strings.Contains(low, "不存在") || strings.Contains(low, "删除") ||
		strings.Contains(low, "not found") || strings.Contains(low, "not exist") || strings.Contains(low, "stoken"):
		reason = "分享链接已取消或不存在"
	}
	if reason == "" {
		// A malformed share URL is also a link problem the user must fix.
		if strings.Contains(msg, "分享链接") || strings.Contains(msg, "无法识别夸克分享") {
			reason = msg
		}
	}
	if reason == "" {
		return err
	}
	return &LinkInvalidError{Reason: reason}
}
