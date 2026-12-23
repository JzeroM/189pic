// Package media recognizes media type and structured metadata from irregular
// file/folder names (TV, movie, variety, anime).
package media

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Info is the recognized media metadata.
type Info struct {
	MediaType     string  `json:"mediaType"` // tv / movie / variety / anime / unknown
	Title         string  `json:"title"`
	OriginalTitle string  `json:"originalTitle,omitempty"`
	Year          int     `json:"year"`
	Season        int     `json:"season"`
	Episode       int     `json:"episode"`
	EpisodeEnd    int     `json:"episodeEnd,omitempty"`
	IsSpecial     bool    `json:"isSpecial,omitempty"`
	Date          string  `json:"date,omitempty"`
	Part          int     `json:"part,omitempty"`
	Quality       string  `json:"quality,omitempty"`
	ReleaseGroup  string  `json:"releaseGroup,omitempty"`
	Confidence    float64 `json:"confidence"`
}

var (
	reSxxExx    = regexp.MustCompile(`(?i)\bS(\d{1,2})[\s._-]*E(\d{1,3})(?:[\s._~-]*E?(\d{1,3}))?`)
	reXFormat   = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reCNSeasonE = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季[\s._-]*(?:第)?([0-9一二三四五六七八九十]+)[集话話回期]`)
	reCNEp      = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)[集话話回期]`)
	reCNSeason  = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季`)
	reSeasonEn  = regexp.MustCompile(`(?i)\bseason[\s._-]*(\d{1,2})\b`)
	reSAlone    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S(\d{1,2})(?:[\s._\-\]\)]|$)`)
	reEpEn      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【])(?:EP?|Episode)[\s._-]*(\d{1,3})(?:[\s._~-]*(\d{1,3}))?`)
	reEpRange   = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【])E(\d{1,3})[-~]E?(\d{1,3})(?:[\s._\-\]\)]|$)`)
	reBracketN  = regexp.MustCompile(`[\[【](\d{1,3})[\]】]`)
	reDashEp    = regexp.MustCompile(`\s[-–]\s(\d{1,3})(?:\s|$|\.)`)
	reDate      = regexp.MustCompile(`(20\d{2})[-._年]?(\d{1,2})[-._月]?(\d{1,2})日?`)
	reYear      = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reQuality   = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|576p|480p|4k|8k|uhd)\b`)
	rePart      = regexp.MustCompile(`(?i)(?:part|cd|disc)[\s._-]*(\d{1,2})|第([一二三四五六七八九十\d]+)(?:部|季)`)
	reNoise     = regexp.MustCompile(`(?i)(?:^|[\s._\-])(2160p|1080p|720p|576p|480p|4k|8k|uhd|web-?dl|webrip|bluray|bdrip|brrip|hdtv|remux|dvdrip|hdrip|hevc|avc|h\.?265|h\.?264|x265|x264|xvid|10bit|8bit|hi10p?|dts-?hd|dts|eac3|ac3|atmos|truehd|aac|flac|opus|hdr10\+?|hdr|hlg|sdr|do?vi|proper|repack|remastered|complete|internal)(?:[\s._\-]|$)`)
	reSpecial   = regexp.MustCompile(`(?i)(OVA|OAD|\bSP(\d{1,3})?\b|特别篇|番外|先导|加更|纯享|花絮|预告|彩蛋)`)
	reIssue     = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)期`)
	reFansub    = regexp.MustCompile(`(?i)(fansub|sub|字幕组|字幕社|压制组|rip)`)
	reAnimeWord = regexp.MustCompile(`[话話]|OVA|OAD|BDRip|10bit|Hi10P?`)
)

func normalize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == 0x3000:
			b.WriteByte(' ')
		case r == 0xFEFF || r == 0x200B:
		case unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func cnNum(s string) int {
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

func cleanTitle(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.TrimFunc(s, func(r rune) bool {
		return strings.ContainsRune(" -–—.:·_[]【】()（）", r)
	})
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " -–—.:·_")
	return s
}

func parseTitle(s string) (title string, cut int) {
	s = strings.TrimSpace(s)
	// Fan-sub bracket format: [Group][Title][01][1080p]
	if strings.HasPrefix(s, "[") || strings.HasPrefix(s, "【") {
		reB := regexp.MustCompile(`[\[【]([^\]】]+)[\]】]`)
		var parts [][2]int
		for _, m := range reB.FindAllStringSubmatchIndex(s, -1) {
			parts = append(parts, [2]int{m[2], m[3]})
		}
		if len(parts) > 0 {
			found := false
			for _, idx := range parts {
				cand := strings.TrimSpace(s[idx[0]:idx[1]])
				if cand == "" || reFansub.MatchString(cand) && len(cand) < 12 {
					continue
				}
				if reYear.MatchString(cand) || reQuality.MatchString(cand) || reSxxExx.MatchString(cand) || reCNEp.MatchString(cand) || reIssue.MatchString(cand) || reBracketN.MatchString("["+cand+"]") && len(cand) <= 3 {
					continue
				}
				if reFansub.MatchString(cand) && len(cand) <= 6 {
					continue
				}
				found = true
				return cleanTitle(cand), strings.Index(s, "["+cand+"]")
			}
			if !found {
				// Fan-sub layout without a bracketed title: drop leading tags
				// and parse the remaining text as the title.
				reLead := regexp.MustCompile(`^(?:[\[【][^\]】]*[\]】]\s*)+`)
				rest := strings.TrimSpace(reLead.ReplaceAllString(s, ""))
				if rest != "" && rest != s {
					t, _ := parseTitle(rest)
					return t, 0
				}
			}
		}
	}
	cut = len(s)
	earliest := func(pos int) {
		if pos >= 0 && pos < cut {
			cut = pos
		}
	}
	for _, re := range []*regexp.Regexp{reSxxExx, reXFormat, reCNSeasonE, reCNEp, reEpRange, reEpEn, reDate, reYear, reQuality, reNoise, reIssue, reSpecial} {
		if loc := re.FindStringIndex(s); loc != nil {
			earliest(loc[0])
		}
	}
	if loc := reSeasonEn.FindStringIndex(s); loc != nil {
		earliest(loc[0])
	}
	if loc := reBracketN.FindStringIndex(s); loc != nil && loc[0] > 0 {
		earliest(loc[0])
	}
	// First bracket tag ends a normal title unless the whole name begins with one.
	if loc := regexp.MustCompile(`[\[【]`).FindStringIndex(s); loc != nil && loc[0] > 0 {
		earliest(loc[0])
	}
	title = cleanTitle(s[:cut])
	if title == "" {
		return "", 0
	}
	return title, cut
}

// Recognize extracts structured metadata from a file name plus its relative
// folder path and optional root/task names.
func Recognize(filename, relPath, rootName, taskName string) Info {
	origName := normalize(filename)
	ext := path.Ext(origName)
	base := strings.TrimSuffix(origName, ext)
	relDir := path.Dir(normalize(relPath))
	if relDir == "." {
		relDir = ""
	}
	folders := []string{}
	if relDir != "" {
		for _, p := range strings.Split(relDir, "/") {
			if p = strings.TrimSpace(p); p != "" {
				folders = append(folders, p)
			}
		}
	}
	if rootName = strings.TrimSpace(normalize(rootName)); rootName != "" {
		folders = append([]string{rootName}, folders...)
	}
	// Nearest folder first for title fallback; near-to-far for year.
	info := Info{MediaType: "unknown"}
	allNames := append([]string{base}, folders...)
	if taskName = strings.TrimSpace(normalize(taskName)); taskName != "" {
		allNames = append(allNames, taskName)
	}

	// --- season / episode ---
	season, ep, epEnd := 0, 0, 0
	onlyBase := base
	if m := reSxxExx.FindStringSubmatch(onlyBase); m != nil {
		season, _ = strconv.Atoi(m[1])
		ep, _ = strconv.Atoi(m[2])
		if m[3] != "" {
			epEnd, _ = strconv.Atoi(m[3])
		}
	} else if m := reCNSeasonE.FindStringSubmatch(onlyBase); m != nil {
		season = cnNum(m[1])
		ep = cnNum(m[2])
	} else if m := reXFormat.FindStringSubmatch(onlyBase); m != nil {
		season, _ = strconv.Atoi(m[1])
		ep, _ = strconv.Atoi(m[2])
	} else {
		if m := reEpRange.FindStringSubmatch(onlyBase); m != nil {
			ep, _ = strconv.Atoi(m[1])
			epEnd, _ = strconv.Atoi(m[2])
		} else if m := reEpEn.FindStringSubmatch(onlyBase); m != nil {
			ep, _ = strconv.Atoi(m[1])
			if m[2] != "" {
				epEnd, _ = strconv.Atoi(m[2])
			}
		} else if m := reCNEp.FindStringSubmatch(onlyBase); m != nil {
			ep = cnNum(m[1])
		} else if m := reIssue.FindStringSubmatch(onlyBase); m != nil {
			ep = cnNum(m[1])
		} else if m := reBracketN.FindStringSubmatch(onlyBase); m != nil && (strings.Contains(onlyBase, "[") || strings.Contains(onlyBase, "【")) {
			ep, _ = strconv.Atoi(m[1])
		} else if m := reDashEp.FindStringSubmatch(" " + onlyBase + " "); m != nil {
			ep, _ = strconv.Atoi(m[1])
		}
		if m := reEpRange.FindStringSubmatch(onlyBase); m != nil {
			ep, _ = strconv.Atoi(m[1])
			epEnd, _ = strconv.Atoi(m[2])
		}
	}
	// Special SPxx
	if m := regexp.MustCompile(`(?i)\bSP(\d{1,3})\b`).FindStringSubmatch(base); m != nil && ep == 0 {
		ep, _ = strconv.Atoi(m[1])
	}
	if ep == 0 && season > 0 {
		if m := regexp.MustCompile(`^\s*(\d{1,3})(?:[\s._-]|$)`).FindStringSubmatch(base); m != nil {
			ep, _ = strconv.Atoi(m[1])
		}
	}
	// Season from file, folder context (nearest folder wins)
	if season == 0 {
		if m := reCNSeason.FindStringSubmatch(base); m != nil {
			season = cnNum(m[1])
		} else if m := reSeasonEn.FindStringSubmatch(base); m != nil {
			season, _ = strconv.Atoi(m[1])
		} else if m := reSAlone.FindStringSubmatch(base); m != nil {
			season, _ = strconv.Atoi(m[1])
		}
	}
	if season == 0 {
		for _, f := range folders {
			if m := reCNSeason.FindStringSubmatch(f); m != nil {
				season = cnNum(m[1])
				break
			}
			if m := reSeasonEn.FindStringSubmatch(f); m != nil {
				season, _ = strconv.Atoi(m[1])
				break
			}
			if m := reSxxExx.FindStringSubmatch(f); m != nil {
				season, _ = strconv.Atoi(m[1])
				break
			}
			if m := reSAlone.FindStringSubmatch(f); m != nil {
				season, _ = strconv.Atoi(m[1])
				break
			}
		}
	}

	if ep == 0 && season > 0 && epEnd == 0 {
		if m := regexp.MustCompile(`^\s*(\d{1,3})(?:[\s._-]|$)`).FindStringSubmatch(base); m != nil {
			ep, _ = strconv.Atoi(m[1])
		}
	}

	// --- date ---
	date := ""
	for _, s := range []string{base, strings.Join(folders, " ")} {
		for _, m := range reDate.FindAllStringSubmatch(s, -1) {
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			d, _ := strconv.Atoi(m[3])
			if y >= 1990 && y <= 2100 && mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
				date = formatDate(y, mo, d)
				break
			}
		}
		if date != "" {
			break
		}
	}
	if date == "" {
		if m := regexp.MustCompile(`(20\d{2})(\d{2})(\d{2})`).FindStringSubmatch(base); m != nil {
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			d, _ := strconv.Atoi(m[3])
			if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
				date = formatDate(y, mo, d)
			}
		}
	}

	// --- year: nearest folder year first, then filename year ---
	year := 0
	for _, f := range folders {
		if m := reYear.FindStringSubmatch(f); m != nil {
			y, _ := strconv.Atoi(m[1])
			if !isQualityNumber(y) {
				year = y
				break
			}
		}
	}
	if year == 0 {
		if m := reYear.FindStringSubmatch(base); m != nil {
			y, _ := strconv.Atoi(m[1])
			if !isQualityNumber(y) {
				year = y
			}
		}
	}

	// --- quality / release group / part / special ---
	if m := reQuality.FindStringSubmatch(base); m != nil {
		info.Quality = strings.ToLower(m[1])
	}
	reGroup := regexp.MustCompile(`^[\[【]([^\]】]+)[\]】]`)
	if m := reGroup.FindStringSubmatch(base); m != nil {
		g := strings.TrimSpace(m[1])
		if g != "" && !reFansub.MatchString(g) && !reYear.MatchString(g) && !reQuality.MatchString(g) && len([]rune(g)) <= 16 {
			info.ReleaseGroup = g
		}
	}
	if m := rePart.FindStringSubmatch(onlyBase); m != nil {
		if m[1] != "" {
			info.Part, _ = strconv.Atoi(m[1])
		} else {
			info.Part = cnNum(m[2])
		}
	} else if m := regexp.MustCompile(`(?i)(?:^|[\s._\-])(?:CD|Disc|Part)[\s._-]*(\d{1,2})`).FindStringSubmatch(onlyBase); m != nil {
		info.Part, _ = strconv.Atoi(m[1])
	}
	if m := reSpecial.FindStringSubmatch(base); m != nil {
		info.IsSpecial = true
		if m[2] != "" && ep == 0 {
			ep, _ = strconv.Atoi(m[2])
		}
	}

	// --- title ---
	title, _ := parseTitle(base)
	if title == "" || titleLooksBad(title) {
		for _, f := range folders {
			if t, _ := parseTitle(f); t != "" && !titleLooksBad(t) {
				title = t
				break
			}
		}
	}
	if title == "" && taskName != "" {
		title = cleanTitle(taskName)
	}
	if title == "" {
		title = cleanTitle(base)
	}
	info.Title = title
	if info.OriginalTitle == "" {
		info.OriginalTitle = splitOriginal(title, base)
	}

	// --- type inference ---
	seasonScore, epScore, dateScore, issueScore, animeScore, movieScore := 0, 0, 0, 0, 0, 0
	if season > 0 {
		seasonScore += 2
	}
	if ep > 0 {
		epScore += 2
	}
	if reSxxExx.MatchString(base) {
		epScore += 3
	}
	if date != "" {
		dateScore += 2 + 1
	}
	if reIssue.MatchString(base) || strings.Contains(base, "期") {
		dateScore += 3
		issueScore += 2
	}
	if reSpecial.MatchString(base) && strings.Contains(base, "先导") {
		dateScore += 2
	}
	if reAnimeWord.MatchString(base) || hasJapanese(base) {
		animeScore += 3
	}
	if reFansub.MatchString(base) && strings.ContainsAny(base, "[]【】") {
		animeScore += 2
	}
	if info.ReleaseGroup != "" {
		animeScore += 1
	}
	if ep == 0 {
		movieScore += 2
	}
	if year > 0 {
		movieScore += 1
	}
	if strings.Contains(base, "剧场版") || strings.Contains(base, "电影") {
		movieScore += 3
	}
	if info.Part > 0 {
		movieScore += 1
	}
	if season > 0 || ep > 0 {
		// episode-based candidates
		best := "tv"
		bestScore := seasonScore*2 + epScore
		if dateScore > 0 && (issueScore > 0 || date != "") {
			sc := dateScore + issueScore
			if sc >= bestScore-1 {
				best, bestScore = "variety", sc
			}
		}
		if animeScore >= 3 && animeScore >= bestScore-2 {
			best, bestScore = "anime", animeScore+epScore
		}
		if best == "tv" && strings.Contains(base, "期") {
			best = "variety"
		}
		info.MediaType = best
	} else if movieScore >= 3 {
		info.MediaType = "movie"
	} else if year > 0 || info.Quality != "" {
		info.MediaType = "movie"
	} else {
		info.MediaType = "unknown"
	}

	if info.MediaType == "tv" || info.MediaType == "variety" || info.MediaType == "anime" {
		if ep > 0 && season == 0 {
			if info.IsSpecial || info.MediaType == "variety" {
				season = 1
			} else {
				season = 1
			}
		}
	}
	if info.IsSpecial && season == 0 {
		season = 0
	}
	info.Season = season
	info.Episode = ep
	info.EpisodeEnd = epEnd
	info.Year = year
	info.Date = date

	conf := 0.25
	if info.Title != "" && info.Title != base {
		conf += 0.25
	}
	switch info.MediaType {
	case "tv":
		conf += 0.3
	case "variety", "anime":
		conf += 0.35
	case "movie":
		conf += 0.25
	}
	if year > 0 {
		conf += 0.1
	}
	if ep > 0 {
		conf += 0.1
	}
	if conf > 0.98 {
		conf = 0.98
	}
	info.Confidence = conf
	return info
}

func titleLooksBad(t string) bool {
	t = strings.TrimSpace(t)
	if t == "" || len([]rune(t)) < 2 {
		return true
	}
	if reQuality.MatchString(t) && len([]rune(t)) <= 6 {
		return true
	}
	if regexp.MustCompile(`^\d+$`).MatchString(t) {
		return true
	}
	return false
}

func isQualityNumber(y int) bool {
	return y == 1080 || y == 2160 || y == 1920 || y == 264 || y == 265
}

func formatDate(y, m, d int) string {
	return strconv.Itoa(y) + "-" + pad2(m) + "-" + pad2(d)
}
func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func hasJapanese(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x30FF) || (r >= 0x4E00 && r <= 0x9FFF) && false {
			return true
		}
	}
	return false
}

func splitOriginal(title, base string) string {
	hasCJK := false
	for _, r := range title {
		if unicode.Is(unicode.Han, r) {
			hasCJK = true
			break
		}
	}
	if !hasCJK {
		return title
	}
	var latin []rune
	for _, r := range title {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			latin = append(latin, ' ')
		} else {
			latin = append(latin, r)
		}
	}
	part := strings.Join(strings.Fields(string(latin)), " ")
	if len(part) >= 2 && strings.IndexFunc(part, unicode.IsLetter) >= 0 {
		return cleanTitle(part)
	}
	return ""
}
