package meta

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ParsedName is the structured information extracted from a media filename:
// cleaned title (plus alias candidates), year and season/episode markers.
type ParsedName struct {
	Title   string
	Aliases []string // extra title candidates (parenthetical names, 又名)
	Year    int
	Season  int // 0 when the name carries no season marker
	Episode int // 0 when the name carries no episode marker
}

var (
	reSeasonEp   = regexp.MustCompile(`(?i)S(\d{1,2})[\s._-]*E(\d{1,3})`)
	reXFormat    = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reCNSeasonEp = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季第([0-9一二三四五六七八九十]+)[集话話回]`)
	reCNEp       = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)[集话話回]`)
	reCNSeason   = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季`)
	reLooseE     = regexp.MustCompile(`(?i)(?:^|[\s._\-([（])E(\d{1,3})(?:[\s._\-)\]）]|$)`)
	reDashEp     = regexp.MustCompile(`\s-\s(\d{1,3})(?:[\s.\[_]|$)`)
	reYear       = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reBracket    = regexp.MustCompile(`\[[^\]]*\]`)
	reParen      = regexp.MustCompile(`[（(]([^）)]*)[）)]`)
	// Noise tokens that mark the end of the title in release names.
	reNoise = regexp.MustCompile(`(?i)(?:^|[\s._\-])(2160p|1080p|720p|576p|480p|4k|8k|uhd|web-?dl|webrip|bluray|bdrip|brrip|hdtv|remux|dvdrip|hdrip|hevc|avc|h\.?265|h\.?264|x265|x264|xvid|10bit|8bit|hi10p?|dts-?hd|dts|eac3|ac3|atmos|truehd|aac|flac|opus|hdr10\+?|hdr|hlg|sdr|do?vi|proper|repack|remastered|complete|internal|libitv)(?:[\s._\-]|$)`)
)

// ParseFilename extracts title/aliases/year/season/episode from a file name.
func ParseFilename(name string) ParsedName {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	s := base

	var out ParsedName
	cut := len(s)

	// Season/episode markers (first match wins).
	if m := reSeasonEp.FindStringSubmatchIndex(s); m != nil {
		out.Season, _ = strconv.Atoi(s[m[2]:m[3]])
		out.Episode, _ = strconv.Atoi(s[m[4]:m[5]])
		cut = min(cut, m[0])
	} else if m := reXFormat.FindStringSubmatchIndex(s); m != nil {
		out.Season, _ = strconv.Atoi(s[m[2]:m[3]])
		out.Episode, _ = strconv.Atoi(s[m[4]:m[5]])
		cut = min(cut, m[0])
	} else if m := reCNSeasonEp.FindStringSubmatchIndex(s); m != nil {
		out.Season = cnNumber(s[m[2]:m[3]])
		out.Episode = cnNumber(s[m[4]:m[5]])
		cut = min(cut, m[0])
	} else if m := reCNEp.FindStringSubmatchIndex(s); m != nil {
		out.Episode = cnNumber(s[m[2]:m[3]])
		if sm := reCNSeason.FindStringSubmatchIndex(s); sm != nil {
			out.Season = cnNumber(s[sm[2]:sm[3]])
		}
		cut = min(cut, m[0])
	} else if m := reLooseE.FindStringSubmatchIndex(s); m != nil {
		out.Episode, _ = strconv.Atoi(s[m[2]:m[3]])
		cut = min(cut, m[0])
	} else if m := reDashEp.FindStringSubmatchIndex(s); m != nil {
		out.Episode, _ = strconv.Atoi(s[m[2]:m[3]])
		cut = min(cut, m[0])
	}
	if out.Season == 0 && out.Episode > 0 {
		out.Season = 1 // episode without season marker → single season
	}

	// Year.
	if m := reYear.FindStringIndex(s); m != nil {
		out.Year, _ = strconv.Atoi(s[m[0]:m[1]])
		cut = min(cut, m[0])
	}

	// First noise token ends the title.
	if m := reNoise.FindStringIndex(s); m != nil {
		cut = min(cut, m[0])
	}
	// First bracket group (fansub tag) ends the title.
	if m := reBracket.FindStringIndex(s); m != nil && strings.TrimSpace(s[:m[0]]) != "" {
		cut = min(cut, m[0])
	}

	out.Title = cleanTitle(s[:cut])

	// Parenthetical content may be an alternate title (又名).
	for _, m := range reParen.FindAllStringSubmatch(base, -1) {
		inner := strings.TrimSpace(m[1])
		if inner == "" || reYear.MatchString(inner) || isNoiseWord(inner) {
			continue
		}
		if c := cleanTitle(inner); c != "" && c != out.Title {
			out.Aliases = append(out.Aliases, c)
		}
	}
	return out
}

// TitleCandidates returns the title variants to try in metadata searches,
// most specific first.
func (p ParsedName) TitleCandidates() []string {
	out := make([]string, 0, 1+len(p.Aliases))
	if p.Title != "" {
		out = append(out, p.Title)
	}
	for _, a := range p.Aliases {
		if a != "" && a != p.Title {
			out = append(out, a)
		}
	}
	return out
}

func cleanTitle(s string) string {
	s = reBracket.ReplaceAllString(s, " ")
	s = reParen.ReplaceAllString(s, " ")
	s = strings.NewReplacer(".", " ", "_", " ").Replace(s)
	s = strings.Trim(s, " -–—　")
	return strings.Join(strings.Fields(s), " ")
}

func isNoiseWord(s string) bool {
	return reNoise.MatchString(" " + strings.TrimSpace(s) + " ")
}

// cnNumber converts "1"/"一"/"十二" to an int (0 on failure).
func cnNumber(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	digits := map[rune]int{'零': 0, '一': 1, '二': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	total, pending := 0, 0
	for _, r := range s {
		if r == '十' {
			if pending == 0 {
				pending = 1
			}
			total += pending * 10
			pending = 0
			continue
		}
		if d, ok := digits[r]; ok {
			pending = pending*10 + d
		}
	}
	return total + pending
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
