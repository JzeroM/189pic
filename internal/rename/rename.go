// Package rename implements user-defined batch rename rules (regex replace +
// template tokens) and a preview/apply service for Quark folders.
package rename

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Rule is one rename rule. Pattern is a regex matched against the filename
// stem (without extension); empty means match every file. Template is the
// replacement text and supports Go regex captures ($1, ${1}) plus tokens:
// {name} original stem, {ext} extension without dot, {orig} full original
// filename, {task} task/folder label, {seq} / {seq:03} sequence number.
type Rule struct {
	Pattern  string `json:"pattern"`
	Template string `json:"template"`
}

var reToken = regexp.MustCompile(`\{([a-z]+)(?::(\d+))?\}`)

// Validate checks the regex and template tokens without touching any files.
func (r Rule) Validate() error {
	if strings.TrimSpace(r.Template) == "" {
		return errors.New("重命名模板不能为空")
	}
	if strings.TrimSpace(r.Pattern) != "" {
		if _, err := regexp.Compile(r.Pattern); err != nil {
			return fmt.Errorf("正则表达式无效: %w", err)
		}
	}
	for _, m := range reToken.FindAllStringSubmatch(r.Template, -1) {
		switch m[1] {
		case "name", "ext", "orig", "task", "seq":
		default:
			return fmt.Errorf("不支持的模板变量: {%s}", m[1])
		}
	}
	return nil
}

// Matches reports whether the rule's pattern matches the file's stem.
func (r Rule) Matches(filename string) (bool, error) {
	if strings.TrimSpace(r.Template) == "" {
		return false, nil
	}
	pat := strings.TrimSpace(r.Pattern)
	if pat == "" {
		return true, nil
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return false, fmt.Errorf("正则表达式无效: %w", err)
	}
	return re.MatchString(fileStem(filename)), nil
}

// Apply returns the new filename. matched is false when the pattern did not
// match (or no template is configured), in which case the original name is
// returned unchanged with a nil error.
func (r Rule) Apply(filename, task string, seq int) (newName string, matched bool, err error) {
	pat := strings.TrimSpace(r.Pattern)
	if strings.TrimSpace(r.Template) == "" {
		return filename, false, nil
	}
	if pat != "" {
		if _, err := regexp.Compile(pat); err != nil {
			return filename, false, fmt.Errorf("正则表达式无效: %w", err)
		}
	}
	if ok, err := r.Matches(filename); err != nil || !ok {
		return filename, false, err
	}
	extDot := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, extDot)
	ext := strings.TrimPrefix(extDot, ".")
	rendered, usesExt, err := renderTemplate(r.Template, stem, ext, filename, task, seq, pat != "")
	if err != nil {
		return filename, false, err
	}
	var body string
	if pat == "" {
		body = rendered
	} else {
		re := regexp.MustCompile(pat)
		body = re.ReplaceAllString(stem, rendered)
	}
	if strings.TrimSpace(body) == "" {
		return filename, false, errors.New("重命名结果为空")
	}
	out := body
	if !usesExt && extDot != "" && !strings.HasSuffix(strings.ToLower(out), strings.ToLower(extDot)) {
		out += extDot
	}
	if strings.ContainsAny(out, "/\\") || out == "." || out == ".." {
		return filename, false, fmt.Errorf("非法文件名: %s", out)
	}
	return out, true, nil
}

func fileStem(filename string) string {
	return strings.TrimSuffix(filename, filepath.Ext(filename))
}

func renderTemplate(tmpl, stem, ext, full, task string, seq int, escapeDollar bool) (string, bool, error) {
	usesExt := false
	var firstErr error
	out := reToken.ReplaceAllStringFunc(tmpl, func(tok string) string {
		if firstErr != nil {
			return tok
		}
		m := reToken.FindStringSubmatch(tok)
		name, widthStr := m[1], m[2]
		var val string
		switch name {
		case "name":
			val = stem
		case "ext":
			val = ext
			usesExt = true
		case "orig":
			val = full
			usesExt = true
		case "task":
			val = task
		case "seq":
			w, _ := strconv.Atoi(widthStr)
			if w > 0 {
				val = fmt.Sprintf("%0*d", w, seq)
			} else {
				val = strconv.Itoa(seq)
			}
		default:
			firstErr = fmt.Errorf("不支持的模板变量: {%s}", name)
			return tok
		}
		if escapeDollar {
			val = strings.ReplaceAll(val, "$", "$$")
		}
		return val
	})
	if firstErr != nil {
		return "", false, firstErr
	}
	return out, usesExt, nil
}
