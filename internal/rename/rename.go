// Package rename implements user-defined rename rules (regex replace +
// template tokens/conditionals) and a preview/apply service for Quark folders.
package rename

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/JzeroM/189pic/internal/media"
)

// Rule is one rename rule. Pattern is a regex matched against the filename
// stem (empty = every file). Template is rendered from recognized media
// metadata, context variables and regex captures.
type Rule struct {
	Pattern  string `json:"pattern"`
	Template string `json:"template"`
}

// Context carries variables available to template rendering.
type Context struct {
	Task    string
	Seq     int
	Info    media.Info
	Matched bool
}

var reToken = regexp.MustCompile(`\{([a-z_]+)(?::([^}]+))?\}`)

var validVars = map[string]bool{
	"name": true, "ext": true, "orig": true, "task": true, "seq": true,
	"title": true, "original_title": true, "media_type": true,
	"year": true, "season": true, "episode": true, "episode_end": true,
	"date": true, "part": true, "quality": true, "release_group": true,
}

// Validate checks regex, template syntax, variables, formats and conditionals.
func (r Rule) Validate() error {
	if strings.TrimSpace(r.Template) == "" {
		return errors.New("重命名模板不能为空")
	}
	if strings.TrimSpace(r.Pattern) != "" {
		if _, err := regexp.Compile(r.Pattern); err != nil {
			return fmt.Errorf("正则表达式无效: %w", err)
		}
	}
	ctx := Context{
		Task: "test", Seq: 1,
		Info: media.Info{
			MediaType: "tv", Title: "test", OriginalTitle: "test", Year: 2024,
			Season: 1, Episode: 1, EpisodeEnd: 2, Date: "2024-01-02", Part: 1,
			Quality: "1080p", ReleaseGroup: "grp",
		},
		Matched: true,
	}
	_, _, err := renderTemplate(r.Template, "test.mp4", ctx, strings.TrimSpace(r.Pattern) != "")
	if err != nil {
		return err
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

// Apply renders with auto-recognized media info (backward-compatible helper).
func (r Rule) Apply(filename, task string, seq int) (string, bool, error) {
	info := media.Recognize(filename, "", "", task)
	return r.ApplyWithContext(filename, Context{Task: task, Seq: seq, Info: info})
}

// ApplyWithContext renders the new filename using the supplied recognition
// result / task context.
func (r Rule) ApplyWithContext(filename string, ctx Context) (string, bool, error) {
	pat := strings.TrimSpace(r.Pattern)
	if strings.TrimSpace(r.Template) == "" {
		return filename, false, nil
	}
	if pat != "" {
		if _, err := regexp.Compile(pat); err != nil {
			return filename, false, fmt.Errorf("正则表达式无效: %w", err)
		}
		stem := fileStem(filename)
		re := regexp.MustCompile(pat)
		if !re.MatchString(stem) {
			return filename, false, nil
		}
	}
	body, usesExt, err := renderTemplate(r.Template, filename, ctx, pat != "")
	if err != nil {
		return filename, false, err
	}
	if pat != "" {
		stem := fileStem(filename)
		re := regexp.MustCompile(pat)
		body = re.ReplaceAllString(stem, body)
	}
	if strings.TrimSpace(body) == "" {
		return filename, false, errors.New("重命名结果为空")
	}
	extDot := filepath.Ext(filename)
	out := body
	if !usesExt && extDot != "" && !strings.HasSuffix(strings.ToLower(out), strings.ToLower(extDot)) {
		out += extDot
	}
	if strings.ContainsAny(out, "/\\") || out == "." || out == ".." {
		return filename, false, fmt.Errorf("非法文件名: %s", out)
	}
	return out, true, nil
}

func fileStem(filename string) string { return strings.TrimSuffix(filename, filepath.Ext(filename)) }

// renderTemplate expands conditionals and tokens. If escapeDollar is true
// (regex replacement mode), literal $ in token values is escaped as $$.
func renderTemplate(tmpl, filename string, ctx Context, escapeDollar bool) (out string, usesExt bool, err error) {
	usesExt = strings.Contains(tmpl, "{ext}") || strings.Contains(tmpl, "{orig}")
	conditioned, err := expandConditionals(tmpl, ctx)
	if err != nil {
		return "", usesExt, err
	}
	extDot := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, extDot)
	ext := strings.TrimPrefix(extDot, ".")
	info := ctx.Info

	valueOf := func(name string) (string, error) {
		switch name {
		case "name":
			return stem, nil
		case "ext":
			return ext, nil
		case "orig":
			return filename, nil
		case "task":
			return ctx.Task, nil
		case "seq":
			return strconv.Itoa(ctx.Seq), nil
		case "title":
			return info.Title, nil
		case "original_title":
			return info.OriginalTitle, nil
		case "media_type":
			if info.MediaType == "" {
				return "unknown", nil
			}
			return info.MediaType, nil
		case "year":
			if info.Year > 0 {
				return strconv.Itoa(info.Year), nil
			}
			return "", nil
		case "season":
			if info.Season > 0 {
				return strconv.Itoa(info.Season), nil
			}
			return "", nil
		case "episode":
			if info.Episode > 0 {
				return strconv.Itoa(info.Episode), nil
			}
			return "", nil
		case "episode_end":
			if info.EpisodeEnd > 0 {
				return strconv.Itoa(info.EpisodeEnd), nil
			}
			return "", nil
		case "date":
			return info.Date, nil
		case "part":
			if info.Part > 0 {
				return strconv.Itoa(info.Part), nil
			}
			return "", nil
		case "quality":
			return info.Quality, nil
		case "release_group":
			return info.ReleaseGroup, nil
		}
		return "", fmt.Errorf("不支持的模板变量: {%s}", name)
	}

	var firstErr error
	replaced := reToken.ReplaceAllStringFunc(conditioned, func(raw string) string {
		if firstErr != nil {
			return raw
		}
		m := reToken.FindStringSubmatch(raw)
		name, spec := m[1], strings.TrimSpace(m[2])
		if !validVars[name] {
			firstErr = fmt.Errorf("不支持的模板变量: {%s}", name)
			return raw
		}
		val, e := valueOf(name)
		if e != nil {
			firstErr = e
			return raw
		}
		fallback := ""
		if spec != "" {
			parts := strings.SplitN(spec, "|", 2)
			spec = strings.TrimSpace(parts[0])
			if len(parts) == 2 {
				fallback = parts[1]
			}
		}
		empty := val == ""
		if empty && fallback != "" {
			val = fallback
			empty = false
		}
		switch name {
		case "date":
			if val != "" && spec != "" {
				val = formatDateToken(val, spec)
			}
		case "media_type":
			if spec == "zh" {
				val = mediaTypeZH(val)
			}
		default:
			if spec != "" && val != "" {
				if width, err := strconv.Atoi(spec); err == nil && width > 0 {
					if n, err := strconv.Atoi(val); err == nil {
						val = fmt.Sprintf("%0*d", width, n)
					}
				}
			}
		}
		if empty {
			return "\x00"
		}
		if escapeDollar {
			val = strings.ReplaceAll(val, "$", "$$")
		}
		return val
	})
	if firstErr != nil {
		return "", usesExt, firstErr
	}
	// Clean separators around empty tokens (e.g. ".{year}." with no year
	// becomes "." instead of ".."), then unescape braces.
	for strings.Contains(replaced, "\x00") {
		prev := replaced
		reSepBoth := regexp.MustCompile(`([._\- ])\x00([._\- ])`)
		replaced = reSepBoth.ReplaceAllString(replaced, "$1")
		replaced = regexp.MustCompile(`^\x00[._\- ]?`).ReplaceAllString(replaced, "")
		replaced = regexp.MustCompile(`[._\- ]?\x00$`).ReplaceAllString(replaced, "")
		replaced = strings.ReplaceAll(replaced, "\x00", "")
		if replaced == prev {
			break
		}
	}
	replaced = regexp.MustCompile(`\.{2,}`).ReplaceAllString(replaced, ".")
	replaced = strings.Trim(replaced, " ._-")
	replaced = strings.ReplaceAll(replaced, "{{", "{")
	replaced = strings.ReplaceAll(replaced, "}}", "}")
	return replaced, usesExt, nil
}

func mediaTypeZH(v string) string {
	switch v {
	case "tv":
		return "剧集"
	case "movie":
		return "电影"
	case "variety":
		return "综艺"
	case "anime":
		return "动漫"
	case "unknown", "":
		return "未知"
	}
	return v
}

func formatDateToken(date, spec string) string {
	parts := strings.SplitN(date, "-", 3)
	if len(parts) != 3 {
		return date
	}
	y, m, d := parts[0], parts[1], parts[2]
	r := strings.NewReplacer("yyyy", y, "yyyy", y, "MM", m, "dd", d)
	return r.Replace(spec)
}

// expandConditionals processes {if:var}...{/if} blocks and {{ / }} escapes.
func expandConditionals(tmpl string, ctx Context) (string, error) {
	out, pos, closed, err := parseCondSegment(tmpl, 0, ctx, false)
	if err != nil {
		return "", err
	}
	if closed || pos != len(tmpl) {
		return "", fmt.Errorf("条件块未闭合")
	}
	return out, nil
}

func parseCondSegment(s string, pos int, ctx Context, allowClose bool) (string, int, bool, error) {
	var b strings.Builder
	for pos < len(s) {
		if strings.HasPrefix(s[pos:], "{{") {
			b.WriteByte('{')
			pos += 2
			continue
		}
		if strings.HasPrefix(s[pos:], "}}") {
			b.WriteByte('}')
			pos += 2
			continue
		}
		if strings.HasPrefix(s[pos:], "{/if}") {
			if !allowClose {
				return "", pos, false, errors.New("多余的 {/if}")
			}
			return b.String(), pos + len("{/if}"), true, nil
		}
		if strings.HasPrefix(s[pos:], "{if:") {
			end := strings.IndexByte(s[pos:], '}')
			if end < 0 {
				return "", pos, false, errors.New("条件块缺少 }")
			}
			varName := strings.TrimSpace(s[pos+len("{if:") : pos+end])
			if !validVars[varName] {
				return "", pos, false, fmt.Errorf("条件块变量不存在: {%s}", varName)
			}
			inner, next, closed, err := parseCondSegment(s, pos+end+1, ctx, true)
			if err != nil {
				return "", pos, false, err
			}
			if !closed {
				return "", pos, false, fmt.Errorf("条件块 {if:%s} 未闭合", varName)
			}
			truthy, err := conditionTruthy(varName, ctx)
			if err != nil {
				return "", pos, false, err
			}
			if truthy {
				// Recursively expand tokens inside the selected branch later;
				// escaped braces inside conditionals are already resolved.
				b.WriteString(inner)
			}
			pos = next
			continue
		}
		b.WriteByte(s[pos])
		pos++
	}
	if allowClose {
		return b.String(), pos, false, nil
	}
	return b.String(), pos, false, nil
}

func conditionTruthy(name string, ctx Context) (bool, error) {
	info := ctx.Info
	switch name {
	case "year":
		return info.Year > 0, nil
	case "season":
		return info.Season > 0, nil
	case "episode":
		return info.Episode > 0, nil
	case "episode_end":
		return info.EpisodeEnd > 0, nil
	case "date":
		return info.Date != "", nil
	case "part":
		return info.Part > 0, nil
	case "quality":
		return info.Quality != "", nil
	case "release_group":
		return info.ReleaseGroup != "", nil
	case "original_title":
		return info.OriginalTitle != "", nil
	case "title":
		return info.Title != "", nil
	case "task":
		return ctx.Task != "", nil
	case "name", "ext", "orig", "seq":
		return true, nil
	}
	return false, fmt.Errorf("不支持的条件变量: {%s}", name)
}

// ExtractAliases is kept in meta package; this helper is unused placeholder.
var _ = filepath.Ext
