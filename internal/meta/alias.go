package meta

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	reTrailYear = regexp.MustCompile(`[（(]\s*(?:19|20)\d{2}\s*[）)]\s*$`)
	reAka       = regexp.MustCompile(`又名\s*[:：]?\s*([^;；|/\n]+)`)
	reLatinRun  = regexp.MustCompile(`[A-Za-z][A-Za-z0-9 .:'’&!?+\-]*`)
	reYearOnly  = regexp.MustCompile(`^[（(]?\s*(?:19|20)\d{2}\s*[）)]?$`)
)

// NormalizeTitle returns a canonical form for loose title comparison:
// lowercased with punctuation and whitespace stripped.
func NormalizeTitle(s string) string { return normalizeTitle(s) }

// normalizeTitle lowercases and strips punctuation/separators so title
// comparisons are insensitive to case, spacing and punctuation.
func normalizeTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// yearFromText extracts the first four-digit year from a string.
func yearFromText(s string) int {
	m := reYear.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// YearFromFolders walks the directory path from the nearest segment (the
// file's parent) upwards and returns the first folder name carrying a year.
func YearFromFolders(dir string) int {
	parts := strings.FieldsFunc(strings.TrimSpace(dir), func(r rune) bool {
		return r == '/' || r == '\\'
	})
	for i := len(parts) - 1; i >= 0; i-- {
		if y := yearFromText(parts[i]); y > 0 {
			return y
		}
	}
	return 0
}

// ParseFilenameInPath parses a file name and resolves its year from the
// nearest year-bearing ancestor folder first, falling back to the filename's
// own year when no folder carries one.
func ParseFilenameInPath(sourceRoot, relDir, name string) ParsedName {
	p := ParseFilename(name)
	dir := path.Join(strings.TrimSpace(sourceRoot), strings.TrimSpace(relDir))
	if y := YearFromFolders(dir); y > 0 {
		p.Year = y
	}
	return p
}

// ParsePath parses a source-root-relative path (directories plus file name)
// with the same folder-first year rule.
func ParsePath(sourceRoot, rel string) ParsedName {
	clean := strings.TrimPrefix(path.Clean(rel), "/")
	dir := path.Dir(clean)
	if dir == "." {
		dir = ""
	}
	return ParseFilenameInPath(sourceRoot, dir, path.Base(clean))
}

// cleanAliasSource strips HTML, a trailing year parenthetical and season
// markers so the remaining text can be used as a provider search query.
func cleanAliasSource(s string) string {
	s = cleanHTML(s)
	s = reTrailYear.ReplaceAllString(s, "")
	s = reSeasonWord.ReplaceAllString(s, "")
	s = strings.Trim(s, " \t\r\n-–—:：/|,，.。()（）[]【】")
	return strings.Join(strings.Fields(s), " ")
}

// ExtractAliases builds deduplicated alternate-title candidates from a
// Douban suggest entry. sub_title (often the original/English title) comes
// first, then the cleaned title and mixed Chinese/English segments.
func ExtractAliases(title, subTitle string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		s = strings.Trim(s, " \t\r\n-–—:：/|,，.。()（）[]【】")
		if s == "" {
			return
		}
		key := normalizeTitle(s)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	addSource := func(src string) {
		raw := cleanHTML(src)
		if raw == "" {
			return
		}
		for _, m := range reAka.FindAllStringSubmatch(raw, -1) {
			add(cleanAliasSource(m[1]))
		}
		for _, m := range reParen.FindAllStringSubmatch(raw, -1) {
			inner := strings.TrimSpace(m[1])
			if inner == "" || reYearOnly.MatchString(inner) || isNoiseWord(inner) {
				continue
			}
			add(cleanAliasSource(inner))
		}
		cleaned := cleanAliasSource(raw)
		add(cleaned)
		for _, seg := range strings.FieldsFunc(cleaned, func(r rune) bool {
			return r == '/' || r == '|'
		}) {
			add(seg)
		}
		for _, run := range reLatinRun.FindAllString(cleaned, -1) {
			add(cleanAliasSource(run))
		}
	}
	addSource(subTitle)
	addSource(title)
	return out
}
