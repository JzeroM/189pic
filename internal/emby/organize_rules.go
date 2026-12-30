package emby

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/rename"
)

const (
	DefaultMovieTemplate = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}.strm`
	DefaultTVTemplate    = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/Season {season:02}/{title}{if:year} ({year}){/if} - {season_episode}{if:tmdbid} {tmdb={tmdbid}}{/if}.strm`

	// Legacy defaults are only used to migrate existing databases whose
	// template still equals the old built-in value. Custom templates are kept.
	legacyMovieTemplate = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} - tmdb-{tmdbid}{/if}/{title}{if:year} ({year}){/if}{if:tmdbid} - tmdb-{tmdbid}{/if}.strm`
	legacyTVTemplate    = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} - tmdb-{tmdbid}{/if}/Season {season:02}/{title}{if:year} ({year}){/if} - {season_episode}{if:tmdbid} - tmdb-{tmdbid}{/if}.strm`
)

type OrganizeRule struct {
	Name         string   `json:"name"`
	Category     string   `json:"category"`
	MediaType    string   `json:"mediaType,omitempty"` // movie / tv / ""
	GenresAny    []int    `json:"genresAny,omitempty"`
	CountriesAny []string `json:"countriesAny,omitempty"`
	LanguagesAny []string `json:"languagesAny,omitempty"`
	Enabled      *bool    `json:"enabled,omitempty"`
	Builtin      bool     `json:"builtin,omitempty"`
}

func (r OrganizeRule) isEnabled() bool {
	if r.Enabled == nil {
		return true
	}
	return *r.Enabled
}

var (
	defaultEuroCountries = []string{
		"US", "GB", "CA", "AU", "NZ", "IE", "DE", "FR", "IT", "ES", "PT", "NL", "BE", "AT", "CH",
		"SE", "NO", "DK", "FI", "IS", "PL", "CZ", "SK", "HU", "RO", "BG", "GR", "HR", "SI",
		"EE", "LV", "LT", "LU", "MT", "CY", "UA", "RU",
	}
	defaultEuroLanguages = []string{
		"en", "de", "fr", "es", "it", "pt", "nl", "sv", "no", "da", "fi", "pl", "cs", "el", "hu", "ro", "bg", "uk", "ru",
	}
)

func DefaultOrganizeRules() []OrganizeRule {
	return []OrganizeRule{
		{Name: "动画电影", Category: "动画电影", MediaType: "movie", GenresAny: []int{16}, Builtin: true},
		{Name: "动漫", Category: "动漫", MediaType: "tv", GenresAny: []int{16}, Builtin: true},
		{Name: "儿童", Category: "儿童", MediaType: "tv", GenresAny: []int{10762}, Builtin: true},
		{Name: "综艺", Category: "综艺", MediaType: "tv", GenresAny: []int{10764, 10767}, Builtin: true},
		{Name: "纪录片", Category: "纪录片", GenresAny: []int{99}, Builtin: true},
		{Name: "华语电影", Category: "华语电影", MediaType: "movie", CountriesAny: []string{"CN", "HK", "TW", "MO"}, LanguagesAny: []string{"zh", "cn"}, Builtin: true},
		{Name: "港台剧", Category: "港台剧", MediaType: "tv", CountriesAny: []string{"HK", "TW", "MO"}, LanguagesAny: []string{"cn"}, Builtin: true},
		{Name: "国产剧", Category: "国产剧", MediaType: "tv", CountriesAny: []string{"CN"}, LanguagesAny: []string{"zh"}, Builtin: true},
		{Name: "日韩电影", Category: "日韩电影", MediaType: "movie", CountriesAny: []string{"JP", "KR"}, LanguagesAny: []string{"ja", "ko"}, Builtin: true},
		{Name: "日韩剧", Category: "日韩剧", MediaType: "tv", CountriesAny: []string{"JP", "KR"}, LanguagesAny: []string{"ja", "ko"}, Builtin: true},
		{Name: "欧美电影", Category: "欧美电影", MediaType: "movie", CountriesAny: defaultEuroCountries, LanguagesAny: defaultEuroLanguages, Builtin: true},
		{Name: "欧美剧", Category: "欧美剧", MediaType: "tv", CountriesAny: defaultEuroCountries, LanguagesAny: defaultEuroLanguages, Builtin: true},
		{Name: "其他剧集", Category: "其他剧集", MediaType: "tv", Builtin: true},
		{Name: "其他电影", Category: "其他电影", MediaType: "movie", Builtin: true},
	}
}

func loadOrganizeRules(raw string) ([]OrganizeRule, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultOrganizeRules(), nil
	}
	var rules []OrganizeRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("整理分类规则 JSON 无效: %w", err)
	}
	if len(rules) == 0 {
		return DefaultOrganizeRules(), nil
	}
	for i := range rules {
		rules[i].Category = sanitizeSegment(rules[i].Category)
		if rules[i].Category == "" {
			return nil, errors.New("整理分类规则缺少分类名称")
		}
		rules[i].MediaType = strings.ToLower(strings.TrimSpace(rules[i].MediaType))
		if rules[i].MediaType != "" && rules[i].MediaType != "movie" && rules[i].MediaType != "tv" {
			return nil, fmt.Errorf("分类规则 %q 媒体类型无效", rules[i].Name)
		}
	}
	return rules, nil
}

func classifyByTMDB(rules []OrganizeRule, mediaType string, genres []meta.Genre, countries []string, language string) string {
	mediaType = strings.ToLower(mediaType)
	lang := strings.ToLower(strings.TrimSpace(language))
	genreSet := map[int]bool{}
	for _, g := range genres {
		genreSet[g.ID] = true
	}
	countrySet := map[string]bool{}
	for _, c := range countries {
		countrySet[strings.ToUpper(strings.TrimSpace(c))] = true
	}
	containsAny := func(list []string, target string) bool {
		for _, x := range list {
			if strings.EqualFold(strings.TrimSpace(x), target) {
				return true
			}
		}
		return false
	}
	for _, r := range rules {
		if !r.isEnabled() {
			continue
		}
		if r.MediaType != "" && r.MediaType != mediaType {
			continue
		}
		hasCond := len(r.GenresAny) > 0 || len(r.CountriesAny) > 0 || len(r.LanguagesAny) > 0
		if !hasCond {
			return r.Category
		}
		matched := false
		for _, g := range r.GenresAny {
			if genreSet[g] {
				matched = true
				break
			}
		}
		if !matched {
			for _, c := range r.CountriesAny {
				if countrySet[strings.ToUpper(strings.TrimSpace(c))] {
					matched = true
					break
				}
			}
		}
		if !matched && lang != "" {
			for _, l := range r.LanguagesAny {
				if strings.EqualFold(strings.TrimSpace(l), lang) || containsAny(r.LanguagesAny, lang) {
					matched = true
					break
				}
			}
		}
		if matched {
			return r.Category
		}
	}
	if mediaType == "tv" || mediaType == "anime" || mediaType == "variety" {
		return "其他剧集"
	}
	return "其他电影"
}

var reEmbeddedTMDB = regexp.MustCompile(`(?i)(?:tmdb(?:id)?)[\s._:=#-]*(\d{2,10})`)

// extractEmbeddedTMDB scans folder/file paths for explicit TMDB IDs.
func extractEmbeddedTMDB(texts ...string) (int, error) {
	found := map[int]bool{}
	for _, text := range texts {
		for _, m := range reEmbeddedTMDB.FindAllStringSubmatch(text, -1) {
			if len(m) < 2 {
				continue
			}
			var id int
			if _, err := fmt.Sscanf(m[1], "%d", &id); err == nil && id > 0 {
				found[id] = true
			}
		}
	}
	if len(found) == 0 {
		return 0, nil
	}
	if len(found) > 1 {
		return 0, errors.New("原路径包含多个不同的 TMDB ID，无法确定使用哪一个")
	}
	for id := range found {
		return id, nil
	}
	return 0, nil
}

func stripCASName(name string) string {
	name = strings.TrimSpace(name)
	if strings.HasSuffix(strings.ToLower(name), ".cas") {
		return name[:len(name)-4]
	}
	return name
}

type recognizeContext struct {
	Info      media.Info
	MediaName string
	RelPath   string
	RelDir    string
}

// recognizeResource uses the same filename+folder recognition as the workbench.
func recognizeResource(res *Resource, rootName string) recognizeContext {
	sourceRel := strings.ReplaceAll(strings.TrimSpace(res.RelPath), "\\", "/")
	if sourceRel == "" {
		sourceRel = stripCASName(res.CASName)
		if sourceRel == "" {
			sourceRel = res.TargetName
		}
	}
	sourceRel = strings.TrimPrefix(path.Clean("/"+sourceRel), "/")
	if sourceRel == "." {
		sourceRel = ""
	}
	mediaName := stripCASName(path.Base(sourceRel))
	if mediaName == "" {
		mediaName = stripCASName(res.CASName)
	}
	if mediaName == "" {
		mediaName = res.TargetName
	}
	relDir := path.Dir(sourceRel)
	if relDir == "." || relDir == "/" {
		relDir = ""
	}
	relPath := sourceRel
	if !strings.EqualFold(path.Base(relPath), mediaName) {
		relPath = path.Join(relDir, mediaName)
	}
	info := media.Recognize(mediaName, relPath, rootName, "")
	if info.Year == 0 {
		if y := fallbackYearFromPath(res.CASPath); y > 0 {
			info.Year = y
		}
	}
	return recognizeContext{Info: info, MediaName: mediaName, RelPath: relPath, RelDir: relDir}
}

// meaningfulRootName returns a show/movie folder name from the monitored root
// while ignoring generic library folders such as 媒体/CAS/剧集.
func meaningfulRootName(root *Root) string {
	if root == nil {
		return ""
	}
	var candidates []string
	add := func(v string) {
		v = strings.TrimSpace(strings.ReplaceAll(v, "\\", "/"))
		v = strings.Trim(v, "/")
		if v == "" {
			return
		}
		base := path.Base(v)
		if base != "" && base != "." && base != "/" {
			candidates = append(candidates, base)
		}
	}
	add(root.LocalSubdir)
	add(root.RemotePath)
	if name := strings.TrimSpace(root.Name); name != "" {
		candidates = append(candidates, name)
	}
	generic := map[string]bool{
		"媒体": true, "影视": true, "视频": true, "电影": true, "剧集": true, "电视剧": true,
		"动漫": true, "综艺": true, "纪录片": true, "未整理": true, "整理": true, "下载": true,
		"cas": true, "emby": true, "strm": true, "downloads": true, "media": true, "movies": true,
		"tv": true, "shows": true, "video": true, "videos": true,
	}
	pureYear := regexp.MustCompile(`^(19|20)\d{2}$`)
	seasonDir := regexp.MustCompile(`(?i)^(season\s*\d+|s\d{1,2})$`)
	for _, c := range candidates {
		low := strings.ToLower(strings.TrimSpace(c))
		if low == "" || generic[low] || pureYear.MatchString(low) || seasonDir.MatchString(low) {
			continue
		}
		return strings.TrimSpace(c)
	}
	return ""
}

func recognizeResourceForStore(st *Store, res *Resource) recognizeContext {
	rootName := ""
	if st != nil && res != nil && res.RootID > 0 {
		if root, err := st.Root(res.RootID); err == nil && root != nil {
			rootName = meaningfulRootName(root)
		}
	}
	return recognizeResource(res, rootName)
}

var fallbackYearRE = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)

func fallbackYearFromPath(p string) int {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	segs := strings.Split(p, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		seg := segs[i]
		if m := fallbackYearRE.FindStringSubmatch(seg); m != nil {
			y := 0
			for _, r := range m[1] {
				y = y*10 + int(r-'0')
			}
			if y >= 1900 && y <= 2099 {
				return y
			}
		}
	}
	return 0
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	repl := strings.NewReplacer("/", " ", "\\", " ", ":", " - ", "*", " ", "?", " ", "\"", " ", "<", " ", ">", " ", "|", " ")
	s = repl.Replace(s)
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	s = strings.Trim(s, ". ")
	// Windows reserved device names.
	base := strings.ToUpper(strings.TrimSuffix(s, path.Ext(s)))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		s = "_" + s
	}
	if s == "" || s == "." || s == ".." {
		return ""
	}
	// Clamp long UTF-8 segments.
	const maxBytes = 180
	for len(s) > maxBytes {
		s = s[:maxBytes]
		for !utf8.ValidString(s) && len(s) > 0 {
			s = s[:len(s)-1]
		}
	}
	s = strings.Trim(s, ". ")
	if s == "." || s == ".." {
		return ""
	}
	return s
}

func sanitizeInfo(info media.Info) media.Info {
	info.Title = sanitizeSegment(info.Title)
	info.OriginalTitle = sanitizeSegment(info.OriginalTitle)
	info.ReleaseGroup = sanitizeSegment(info.ReleaseGroup)
	info.Edition = sanitizeSegment(info.Edition)
	info.Customization = sanitizeSegment(info.Customization)
	info.Platform = sanitizeSegment(info.Platform)
	info.Quality = sanitizeSegment(info.Quality)
	info.Resolution = sanitizeSegment(info.Resolution)
	info.Source = sanitizeSegment(info.Source)
	info.VideoCodec = sanitizeSegment(info.VideoCodec)
	info.AudioCodec = sanitizeSegment(info.AudioCodec)
	return info
}

func renderOrganizePath(template string, mediaName string, info media.Info, tmdbID int64, tmdbType string, category, genres, countries, language string) (string, error) {
	template = strings.TrimSpace(template)
	if template == "" {
		if tmdbType == "movie" {
			template = DefaultMovieTemplate
		} else {
			template = DefaultTVTemplate
		}
	}
	info = sanitizeInfo(info)
	// Use a synthetic .strm filename so the template engine only appends
	// .strm (never the original video extension).
	base := mediaName
	if ext := path.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	if strings.TrimSpace(base) == "" {
		base = "video"
	}
	filename := base + ".strm"
	rule := rename.Rule{Template: template}
	ctx := rename.Context{
		Info: info, TMDBID: int64(tmdbID), Category: sanitizeSegment(category),
		TMDBGenres: genres, TMDBCountry: countries, TMDBLanguage: language,
	}
	out, matched, err := rule.ApplyPathWithContext(filename, ctx)
	if err != nil {
		return "", err
	}
	if !matched {
		return "", errors.New("整理模板未生成有效路径")
	}
	out = strings.ReplaceAll(out, "\\", "/")
	out = strings.TrimPrefix(path.Clean("/"+out), "/")
	if out == "" || out == "." {
		return "", errors.New("整理路径为空")
	}
	parts := strings.Split(out, "/")
	clean := make([]string, 0, len(parts))
	for i, seg := range parts {
		seg = sanitizeSegment(seg)
		if seg == "" {
			return "", fmt.Errorf("整理路径包含无效片段: %s", out)
		}
		if i == len(parts)-1 {
			if !strings.HasSuffix(strings.ToLower(seg), ".strm") {
				seg += ".strm"
			}
		}
		clean = append(clean, seg)
	}
	return strings.Join(clean, "/"), nil
}

// validateEmbyPath checks the basic Emby naming conventions for STRM files.
func validateEmbyPath(mediaType, rel string, hasSeasonEpisode bool) error {
	rel = strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
		return errors.New("整理路径无效")
	}
	if !strings.HasSuffix(strings.ToLower(rel), ".strm") {
		return errors.New("整理文件必须是 .strm")
	}
	base := path.Base(rel)
	segs := strings.Split(rel, "/")
	for _, s := range segs {
		if sanitizeSegment(s) != s {
			return fmt.Errorf("整理路径片段包含非法字符: %s", s)
		}
	}
	if mediaType == "tv" {
		hasSeasonDir := false
		for _, s := range segs[:max(0, len(segs)-1)] {
			if strings.EqualFold(s, "Season 00") || regexp.MustCompile(`(?i)^Season\s+\d{1,2}$`).MatchString(s) {
				hasSeasonDir = true
			}
		}
		if !hasSeasonDir {
			return errors.New("剧集整理路径缺少 Season 目录")
		}
		if !hasSeasonEpisode || !regexp.MustCompile(`(?i)S\d{1,2}E\d{1,3}`).MatchString(base) {
			return errors.New("剧集整理文件名缺少 SxxEyy 季集标记")
		}
	}
	return nil
}
