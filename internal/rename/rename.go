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
	Task         string
	Seq          int
	Info         media.Info
	Matched      bool
	TMDBID       int64
	TMDBYear     int
	OriginalName string
	Category     string
	TMDBGenres   string
	TMDBCountry  string
	TMDBLanguage string
}

var reToken = regexp.MustCompile(`\{([A-Za-z_]+)(?::([^}]+))?\}`)

var validVars = map[string]bool{
	"name": true, "ext": true, "orig": true, "task": true, "seq": true,
	"title": true, "original_title": true, "media_type": true,
	"year": true, "season": true, "episode": true, "episode_end": true,
	"date": true, "part": true, "quality": true, "resolution": true,
	"source": true, "platform": true, "video_codec": true, "bit_depth": true, "hdr": true,
	"audio_codec": true, "audio_channels": true, "audio_tag": true, "edition": true,
	"customization": true, "release_group": true, "tmdbid": true,
	"tmdb_category": true, "tmdb_genres": true, "tmdb_country": true, "tmdb_language": true,
	"original_name": true, "file_ext": true, "season_episode": true,
}

// canonicalVar maps camelCase / alias token names to the canonical snake_case
// variable used by the template renderer.
func canonicalVar(name string) string {
	switch name {
	case "videoFormat", "video_format":
		return "resolution"
	case "videoCodec", "codec":
		return "video_codec"
	case "audioCodec", "audio":
		return "audio_codec"
	case "audioChannels":
		return "audio_channels"
	case "audioTag":
		return "audio_tag"
	case "releaseGroup":
		return "release_group"
	case "fileExt":
		return "file_ext"
	case "seasonEpisode":
		return "season_episode"
	case "originalName", "original_name":
		return "original_name"
	case "originalTitle":
		return "original_title"
	case "mediaType":
		return "media_type"
	case "bitDepth":
		return "bit_depth"
	case "tmdbId", "tmdb_id":
		return "tmdbid"
	}
	return name
}

func templateValue(name, filename string, ctx Context) (string, error) {
	name = canonicalVar(name)
	extDot := filepath.Ext(filename)
	ext := strings.TrimPrefix(extDot, ".")
	info := ctx.Info
	switch name {
	case "name":
		return strings.TrimSuffix(filename, extDot), nil
	case "ext":
		return ext, nil
	case "orig":
		return filename, nil
	case "original_name":
		if ctx.OriginalName != "" {
			return ctx.OriginalName, nil
		}
		return filename, nil
	case "file_ext":
		return extDot, nil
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
	case "tmdbid":
		if ctx.TMDBID > 0 {
			return strconv.FormatInt(ctx.TMDBID, 10), nil
		}
		return "", nil
	case "tmdb_category":
		return ctx.Category, nil
	case "tmdb_genres":
		return ctx.TMDBGenres, nil
	case "tmdb_country":
		return ctx.TMDBCountry, nil
	case "tmdb_language":
		return ctx.TMDBLanguage, nil
	case "year":
		if ctx.TMDBYear > 0 {
			return strconv.Itoa(ctx.TMDBYear), nil
		}
		if info.Year > 0 {
			return strconv.Itoa(info.Year), nil
		}
		return "", nil
	case "season":
		// Season 00 is a valid specials season when an episode is present.
		if info.Season > 0 || (info.Season == 0 && info.Episode > 0) {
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
	case "season_episode":
		if info.Episode > 0 && info.Season >= 0 {
			out := fmt.Sprintf("S%02dE%02d", info.Season, info.Episode)
			if info.EpisodeEnd > info.Episode {
				out += fmt.Sprintf("-E%02d", info.EpisodeEnd)
			}
			return out, nil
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
	case "resolution":
		if info.Resolution != "" {
			return info.Resolution, nil
		}
		return info.Quality, nil
	case "source":
		return info.Source, nil
	case "platform":
		return info.Platform, nil
	case "video_codec":
		return info.VideoCodec, nil
	case "bit_depth":
		return info.BitDepth, nil
	case "hdr":
		return info.HDR, nil
	case "audio_codec":
		return info.AudioCodec, nil
	case "audio_channels":
		return info.AudioChannels, nil
	case "audio_tag":
		return info.AudioTag, nil
	case "edition":
		return info.Edition, nil
	case "customization":
		return info.Customization, nil
	case "release_group":
		return info.ReleaseGroup, nil
	}
	return "", fmt.Errorf("不支持的模板变量: {%s}", name)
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
// result / task context. Template output containing "/" is rejected here; use
// ApplyPathWithContext for directory-structured templates.
func (r Rule) ApplyWithContext(filename string, ctx Context) (string, bool, error) {
	out, matched, err := r.ApplyPathWithContext(filename, ctx)
	if err != nil || !matched {
		return out, matched, err
	}
	if strings.Contains(out, "/") {
		return filename, false, fmt.Errorf("非法文件名: %s", out)
	}
	return out, true, nil
}

// ApplyPathWithContext renders a relative target path (directory segments plus
// filename), validating every segment. Templates without "/" behave exactly
// like ApplyWithContext.
func (r Rule) ApplyPathWithContext(filename string, ctx Context) (string, bool, error) {
	pat := strings.TrimSpace(r.Pattern)
	if strings.TrimSpace(r.Template) == "" {
		return filename, false, nil
	}
	if ctx.OriginalName == "" {
		ctx.OriginalName = filename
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
	if !usesExt && extDot != "" && !strings.HasSuffix(strings.ToLower(body), strings.ToLower(extDot)) {
		body += extDot
	}
	body = strings.Trim(body, "/")
	if body == "" || strings.Contains(body, "\\") {
		return filename, false, fmt.Errorf("非法文件名: %s", body)
	}
	parts := strings.Split(body, "/")
	for i, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "/\\:*?\"<>|") {
			return filename, false, fmt.Errorf("非法路径段: %s", seg)
		}
		parts[i] = seg
	}
	return strings.Join(parts, "/"), true, nil
}

func fileStem(filename string) string { return strings.TrimSuffix(filename, filepath.Ext(filename)) }

// renderTemplate expands conditionals and tokens. If escapeDollar is true
// (regex replacement mode), literal $ in token values is escaped as $$.
func renderTemplate(tmpl, filename string, ctx Context, escapeDollar bool) (out string, usesExt bool, err error) {
	if ctx.OriginalName == "" {
		ctx.OriginalName = filename
	}
	usesExt = strings.Contains(tmpl, "{ext}") || strings.Contains(tmpl, "{orig}") ||
		strings.Contains(tmpl, "{file_ext}") || strings.Contains(tmpl, "{fileExt}") ||
		strings.Contains(tmpl, "{original_name}") || strings.Contains(tmpl, "{originalName}")
	conditioned, err := expandConditionals(tmpl, filename, ctx)
	if err != nil {
		return "", usesExt, err
	}

	var firstErr error
	replaced := reToken.ReplaceAllStringFunc(conditioned, func(raw string) string {
		if firstErr != nil {
			return raw
		}
		m := reToken.FindStringSubmatch(raw)
		name, spec := canonicalVar(m[1]), strings.TrimSpace(m[2])
		if !validVars[name] {
			firstErr = fmt.Errorf("不支持的模板变量: {%s}", m[1])
			return raw
		}
		val, e := templateValue(name, filename, ctx)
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
		switch {
		case name == "date" && val != "" && spec != "":
			val = formatDateToken(val, spec)
		case name == "media_type" && spec == "zh":
			val = mediaTypeZH(val)
		case spec == "upper" && val != "":
			val = strings.ToUpper(val)
		case spec == "lower" && val != "":
			val = strings.ToLower(val)
		case spec != "" && val != "":
			if width, err := strconv.Atoi(spec); err == nil && width > 0 {
				if n, err := strconv.Atoi(val); err == nil {
					val = fmt.Sprintf("%0*d", width, n)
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
	replaced = regexp.MustCompile(`\.{2,}`).ReplaceAllStringFunc(replaced, func(m string) string {
		if m == ".." {
			return m
		}
		return "."
	})
	replaced = strings.Trim(replaced, " _-")
	for strings.HasPrefix(replaced, ".") && !strings.HasPrefix(replaced, "..") {
		replaced = strings.TrimPrefix(replaced, ".")
	}
	for strings.HasSuffix(replaced, ".") && !strings.HasSuffix(replaced, "..") {
		replaced = strings.TrimSuffix(replaced, ".")
	}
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

// expandConditionals processes {if:var} / {if:var~text} / {if:var!~text}
// blocks and {{ / }} escapes.
func expandConditionals(tmpl, filename string, ctx Context) (string, error) {
	out, pos, closed, err := parseCondSegment(tmpl, 0, filename, ctx, false)
	if err != nil {
		return "", err
	}
	if closed || pos != len(tmpl) {
		return "", fmt.Errorf("条件块未闭合")
	}
	return out, nil
}

func parseCondSegment(s string, pos int, filename string, ctx Context, allowClose bool) (string, int, bool, error) {
	var b strings.Builder
	for pos < len(s) {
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
			expr := strings.TrimSpace(s[pos+len("{if:") : pos+end])
			varName, op, needle := expr, "", ""
			if i := strings.Index(expr, "!~"); i >= 0 {
				varName, op, needle = strings.TrimSpace(expr[:i]), "!~", strings.TrimSpace(expr[i+2:])
			} else if i := strings.Index(expr, "~"); i >= 0 {
				varName, op, needle = strings.TrimSpace(expr[:i]), "~", strings.TrimSpace(expr[i+1:])
			}
			varName = canonicalVar(varName)
			if !validVars[varName] {
				return "", pos, false, fmt.Errorf("条件块变量不存在: {%s}", varName)
			}
			inner, next, closed, err := parseCondSegment(s, pos+end+1, filename, ctx, true)
			if err != nil {
				return "", pos, false, err
			}
			if !closed {
				return "", pos, false, fmt.Errorf("条件块 {if:%s} 未闭合", varName)
			}
			var truthy bool
			if op != "" {
				val, verr := templateValue(varName, filename, ctx)
				if verr != nil {
					return "", pos, false, verr
				}
				has := strings.Contains(val, needle)
				if op == "~" {
					truthy = has
				} else {
					truthy = !has
				}
			} else {
				truthy, err = conditionTruthy(varName, filename, ctx)
				if err != nil {
					return "", pos, false, err
				}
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

func conditionTruthy(name, filename string, ctx Context) (bool, error) {
	name = canonicalVar(name)
	if !validVars[name] {
		return false, fmt.Errorf("不支持的条件变量: {%s}", name)
	}
	switch name {
	case "name", "ext", "orig", "original_name", "file_ext", "seq", "task", "season_episode":
		v, err := templateValue(name, filename, ctx)
		if err != nil {
			return false, err
		}
		if name == "seq" {
			return true, nil
		}
		return v != "", nil
	case "tmdbid":
		return ctx.TMDBID > 0, nil
	case "year":
		v, _ := templateValue(name, filename, ctx)
		return v != "", nil
	case "season", "episode", "episode_end", "part":
		v, _ := templateValue(name, filename, ctx)
		return v != "", nil
	default:
		v, err := templateValue(name, filename, ctx)
		if err != nil {
			return false, err
		}
		return v != "", nil
	}
}

// ExtractAliases is kept in meta package; this helper is unused placeholder.
var _ = filepath.Ext
