// Package media recognizes media type and structured metadata from irregular
// file/folder names (TV, movie, variety, anime).
package media

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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
	Resolution    string  `json:"resolution,omitempty"`
	Source        string  `json:"source,omitempty"`
	Platform      string  `json:"platform,omitempty"`
	VideoCodec    string  `json:"videoCodec,omitempty"`
	BitDepth      string  `json:"bitDepth,omitempty"`
	HDR           string  `json:"hdr,omitempty"`
	AudioCodec    string  `json:"audioCodec,omitempty"`
	AudioChannels string  `json:"audioChannels,omitempty"`
	AudioTag      string  `json:"audioTag,omitempty"`
	Edition       string  `json:"edition,omitempty"`
	Customization string  `json:"customization,omitempty"`
	ReleaseGroup  string  `json:"releaseGroup,omitempty"`
	Confidence    float64 `json:"confidence"`
}

var (
	reSxxExx       = regexp.MustCompile(`(?i)\bS(\d{1,2})[\s._-]*E(\d{1,3})\b(?:(?:[-~][\s._-]*E?|[\s._-]*E)(\d{1,3})\b)?`)
	reXFormat      = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reCNSeasonE    = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季[\s._-]*(?:第)?([0-9一二三四五六七八九十]+)[集话話回期]`)
	reCNEp         = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)[集话話回期]`)
	reCNSeason     = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)季`)
	reSeasonEn     = regexp.MustCompile(`(?i)\bseason[\s._-]*(\d{1,2})\b`)
	reSAlone       = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S(\d{1,2})(?:[\s._\-\]\)]|$)`)
	reEpEn         = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【])(?:EP?|Episode)[\s._-]*(\d{1,3})\b(?:(?:[-~][\s._-]*E?|E)(\d{1,3})\b)?`)
	reEpRange      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【])E(\d{1,3})[-~]E?(\d{1,3})\b`)
	reBracketN     = regexp.MustCompile(`[\[【](\d{1,3})[\]】]`)
	reDashEp       = regexp.MustCompile(`\s[-–]\s(\d{1,3})(?:\s|$|\.)`)
	reDate         = regexp.MustCompile(`(20\d{2})[-._年]?(\d{1,2})[-._月]?(\d{1,2})日?`)
	reYear         = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reQuality      = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|576p|480p|4k|8k|uhd)\b`)
	rePart         = regexp.MustCompile(`(?i)(?:part|cd|disc)[\s._-]*(\d{1,2})|第([一二三四五六七八九十\d]+)(?:部|季)`)
	reNoise        = regexp.MustCompile(`(?i)(?:^|[\s._\-])(2160p|1080p|720p|576p|480p|4k|8k|uhd|web-?dl|webrip|bluray|bdrip|brrip|hdtv|remux|dvdrip|hdrip|hevc|avc|h\.?265|h\.?264|x265|x264|xvid|10bit|8bit|hi10p?|dts-?hd|dts|eac3|ac3|atmos|truehd|aac|flac|opus|hdr10\+?|hdr|hlg|sdr|do?vi|dv|proper|repack|remastered|complete|internal)(?:[\s._\-]|$)`)
	reSpecial      = regexp.MustCompile(`(?i)(OVA|OAD|\bSP(\d{1,3})?\b|特别篇|番外|先导|加更|纯享|花絮|预告|彩蛋)`)
	reIssue        = regexp.MustCompile(`第([0-9一二三四五六七八九十]+)期`)
	reFansub       = regexp.MustCompile(`(?i)(fansub|sub|字幕组|字幕社|压制组|rip)`)
	reAnimeWord    = regexp.MustCompile(`[话話]|OVA|OAD|BDRip|10bit|Hi10P?`)
	reBracketTag   = regexp.MustCompile(`[\[【]([^\]】]*)[\]】]`)
	reBareNumStrip = regexp.MustCompile(`(?:^|[._\-\s])\d{1,4}(?:$|[._\-\s])`)
	reMetaWordTag  = regexp.MustCompile(`^[\[【]([^\]】]*)[\]】]$`)
)

func normalize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == 0x3000:
			b.WriteByte(' ')
		case r == '·' || r == '・' || r == '•':
			b.WriteByte('.')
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
	for _, re := range []*regexp.Regexp{reSxxExx, reXFormat, reCNSeasonE, reCNEp, reEpRange, reEpEn, reDate, reYear, reQuality, rePlatformTok, reNoise, reIssue, reSpecial} {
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

type bareDigitTok struct {
	start, end, val int
}

var bareResolutionNumbers = map[int]bool{
	240: true, 360: true, 480: true, 540: true, 576: true, 720: true,
}

// scanBareDigits finds standalone 1-3 digit numeric tokens (surrounded by
// non-letter separators) in a filename stem. Four-digit years and numbers
// glued to letters (1080p, 10bit, x264) are ignored.
func scanBareDigits(base string) []bareDigitTok {
	var out []bareDigitTok
	for i := 0; i < len(base); {
		r, size := utf8.DecodeRuneInString(base[i:])
		if r < '0' || r > '9' {
			i += size
			continue
		}
		start := i
		for i < len(base) && base[i] >= '0' && base[i] <= '9' {
			i++
		}
		end := i
		if end-start > 3 {
			continue
		}
		if start > 0 {
			pr, _ := utf8.DecodeLastRuneInString(base[:start])
			if unicode.IsLetter(pr) || pr == '%' {
				continue
			}
		}
		if end < len(base) {
			nr, _ := utf8.DecodeRuneInString(base[end:])
			if unicode.IsLetter(nr) || nr == '%' {
				continue
			}
		}
		val, _ := strconv.Atoi(base[start:end])
		if val <= 0 || bareResolutionNumbers[val] || val == 264 || val == 265 {
			continue
		}
		// Skip audio channel decimals such as 5.1 / 7.1 / 2.0 and codec
		// numbers such as H.264.
		if start >= 2 && base[start-1] == '.' {
			switch base[start-2] {
			case 'H', 'h', 'X', 'x':
				continue
			}
		}
		// Audio channel decimals are exactly one integer digit 2/5/6/7 and
		// one fractional digit 0/1 (5.1, 7.1, 2.0), not 1.08.
		if end-start == 1 && (val == 2 || val == 5 || val == 6 || val == 7) &&
			end+2 < len(base) && base[end] == '.' && (base[end+1] == '0' || base[end+1] == '1') &&
			(end+2 == len(base) || base[end+2] < '0' || base[end+2] > '9') {
			continue
		}
		if end-start == 1 && (val == 0 || val == 1) && start >= 2 && base[start-1] == '.' &&
			(base[start-2] == '2' || base[start-2] == '5' || base[start-2] == '6' || base[start-2] == '7') &&
			(start-2 == 0 || base[start-3] < '0' || base[start-3] > '9') {
			continue
		}
		out = append(out, bareDigitTok{start: start, end: end, val: val})
	}
	return out
}

// metaOnlyText reports whether the remaining text only contains quality,
// release-group, season/date metadata or separators (no real title words).
func metaOnlyText(s string) bool {
	s = reBracketTag.ReplaceAllStringFunc(s, func(raw string) string {
		m := reMetaWordTag.FindStringSubmatch(raw)
		if len(m) < 2 {
			return " "
		}
		inner := strings.TrimSpace(m[1])
		if inner == "" || regexp.MustCompile(`^\d+$`).MatchString(inner) ||
			reQuality.MatchString(inner) || reNoise.MatchString(" "+inner+" ") || rePlatformTok.MatchString(" "+inner+" ") ||
			reSeasonEn.MatchString(inner) || reCNSeason.MatchString(inner) ||
			reSxxExx.MatchString(inner) || reFansub.MatchString(inner) {
			return " "
		}
		return raw
	})
	// Strip repeatedly until stable: a single pass can consume the separator
	// bordering a metadata token (e.g. "_4K_" in "_4K_HDR") and leave the next
	// token ("HDR") without a boundary for the following pass.
	for {
		prev := s
		for _, re := range []*regexp.Regexp{reQuality, reDate, reCNSeasonE, reCNSeason, reSeasonEn, reSxxExx, reSAlone, rePlatformTok, reNoise, reSpecial} {
			s = re.ReplaceAllString(s, " ")
		}
		s = reBareNumStrip.ReplaceAllString(s, " ")
		if s == prev {
			break
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

func onlySeparators(s string) bool {
	return strings.Trim(s, " ._-~·") == ""
}

// detectBareEpisode selects an episode number from standalone bare digits
// when no explicit SxxExx/E08/第8集 marker matched. Multiple candidates use
// the last valid number before quality/release metadata; a leading bare
// number is an episode only when the rest is metadata (no title words).
func detectBareEpisode(base string) (ep, epEnd, cutPos int) {
	toks := scanBareDigits(base)
	if len(toks) == 0 {
		return 0, 0, -1
	}
	// A leading bare number followed by real title words belongs to the title
	// (e.g. 86.不存在的战区.01.1080p -> title "86 不存在的战区", ep 01).
	if strings.Trim(base[:toks[0].start], " ._-~·[]()【】") == "" {
		if !metaOnlyText(base[toks[0].end:]) {
			toks = toks[1:]
		}
	}
	if len(toks) == 0 {
		return 0, 0, -1
	}
	// Drop common audio channel pairs like 5.1 / 7.1 / 2.0.
	filtered := make([]bareDigitTok, 0, len(toks))
	for i := 0; i < len(toks); i++ {
		if i+1 < len(toks) {
			gap := base[toks[i].end:toks[i+1].start]
			first, second := toks[i].val, toks[i+1].val
			if gap == "." && (first == 2 || first == 5 || first == 6 || first == 7) && (second == 0 || second == 1) {
				if i+1 == len(toks)-1 || metaOnlyText(base[toks[i+1].end:]) {
					i++
					continue
				}
			}
		}
		filtered = append(filtered, toks[i])
	}
	toks = filtered
	if len(toks) == 0 {
		return 0, 0, -1
	}
	noisePos := len(base)
	for _, re := range []*regexp.Regexp{reQuality, reNoise} {
		if loc := re.FindStringIndex(base); loc != nil && loc[0] < noisePos {
			noisePos = loc[0]
		}
	}
	chosen := len(toks) - 1
	for i := len(toks) - 1; i >= 0; i-- {
		if toks[i].start < noisePos {
			chosen = i
			break
		}
	}
	// Contiguous bare-number group ending at the chosen token: title cuts at
	// the group start (Show.1.08 -> title Show, ep 8).
	groupStart := chosen
	for groupStart > 0 && onlySeparators(base[toks[groupStart-1].end:toks[groupStart].start]) {
		groupStart--
	}
	cutPos = toks[groupStart].start
	if chosen-groupStart == 1 {
		gap := strings.TrimSpace(base[toks[groupStart].end:toks[chosen].start])
		if gap == "-" || gap == "~" {
			return toks[groupStart].val, toks[chosen].val, cutPos
		}
	}
	return toks[chosen].val, 0, cutPos
}

var (
	reSourceTok   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(bdremux|remux|bluray|blu-ray|bdrip|brrip|bdmv|web-?dl|webdl|webrip|hdtvrip|hdtv|dvdrip|dvd|hdrip)(?:[^a-z0-9]|$)`)
	rePlatformTok = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(hmax|hbo[\s._-]?max|hbomax|hbo|nf|netflix|dsnp|disney\+?|disneyplus|amzn|amazon(?:[\s._-]?prime)?|atvp|apple[\s._-]?tv\+?|appletv|hulu|pmtp|paramount\+?|pcok|peacock|iqiyi|爱奇艺|youku|优酷|tencent|腾讯视频|wetv|bilibili|bili|哔哩哔哩)(?:[^a-z0-9]|$)`)
	reCodecTok    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(hevc|h\.?265|x265|avc|h\.?264|x264|av1|vp9|mpeg-?2|xvid|divx)(?:[^a-z0-9]|$)`)
	reBitDepth    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(12|10|8)[\s._-]?bit(?:[^a-z0-9]|$)|(?:^|[^a-z0-9])(hi10p?)(?:[^a-z0-9]|$)`)
	reHDRTok      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(hdr10\+|hdr10|dolby[\s._-]?vision|dovi|dv|dolby[\s._-]?atmos|hdr|hlg|sdr)(?:[^a-z0-9]|$)`)
	reAudioTok    = regexp.MustCompile(`(?i)(?:^|[^a-z])(dts[\s._-]?hd(?:[\s._-]?ma)?|dts[\s._-]?x|dts|truehd|atmos|ddp|dd\+|eac3|ac3|aac|flac|alac|lpcm|pcm|opus|mp3)(?:[^a-z]|$)`)
	reChannel     = regexp.MustCompile(`(?:^|[^0-9])([1-7]\.[0-9])(?:[^0-9]|$)`)
	reEdition     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(director'?s?[\s._-]?cut|extended|unrated|imax|theatrical)(?:[^a-z0-9]|$)`)
	reCustom      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(proper|repack|remastered|internal|complete)(?:[^a-z0-9]|$)`)
	reTailGroup   = regexp.MustCompile(`-([\p{L}\p{N}][\p{L}\p{N}._]{0,30})$`)
)

func canonicalPlatform(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	switch k {
	case "hmax", "hbo max", "hbo.max", "hbo_max", "hbo-max", "hbomax", "hbo":
		return "HMAX"
	case "nf", "netflix":
		return "NF"
	case "dsnp", "disney", "disney+", "disneyplus":
		return "DSNP"
	case "amzn", "amazon", "amazonprime", "amazon prime", "amazon.prime", "amazon_prime", "amazon-prime":
		return "AMZN"
	case "atvp", "apple tv", "apple tv+", "apple_tv", "apple-tv", "appletv", "appletv+":
		return "ATVP"
	case "hulu":
		return "HULU"
	case "pmtp", "paramount", "paramount+":
		return "PMTP"
	case "pcok", "peacock":
		return "PCOK"
	case "iqiyi", "爱奇艺":
		return "iQIYI"
	case "youku", "优酷":
		return "YOUKU"
	case "tencent", "腾讯视频", "wetv":
		return "TENCENT"
	case "bilibili", "bili", "哔哩哔哩":
		return "BILI"
	}
	return raw
}

func formatAudioTag(codec, channels string, atmos bool) string {
	if codec == "" && !atmos {
		return ""
	}
	if codec == "" {
		codec = "Atmos"
	}
	out := codec
	if channels != "" {
		switch codec {
		case "DDP", "AAC", "FLAC", "ALAC", "OPUS", "MP3", "PCM", "LPCM":
			out += channels
		default:
			out += " " + channels
		}
	}
	if atmos && !strings.Contains(strings.ToUpper(codec), "ATMOS") {
		out += ".Atmos"
	}
	return strings.TrimSpace(out)
}

func parseTechTags(base string, info *Info) {
	if m := reQuality.FindStringSubmatch(base); m != nil {
		info.Quality = strings.ToLower(m[1])
		info.Resolution = info.Quality
	}
	if m := reSourceTok.FindStringSubmatch(base); m != nil {
		switch strings.ToLower(m[1]) {
		case "remux", "bdremux":
			info.Source = "REMUX"
		case "bluray", "blu-ray", "bdrip", "brrip", "bdmv":
			info.Source = "BluRay"
		case "web-dl", "webdl":
			info.Source = "WEB-DL"
		case "webrip":
			info.Source = "WEBRip"
		case "hdtv", "hdtvrip":
			info.Source = "HDTV"
		case "dvd", "dvdrip":
			info.Source = "DVD"
		case "hdrip":
			info.Source = "HDRip"
		}
	}
	if m := rePlatformTok.FindStringSubmatch(base); m != nil {
		info.Platform = canonicalPlatform(m[1])
	}
	if m := reCodecTok.FindStringSubmatch(base); m != nil {
		switch strings.ToLower(m[1]) {
		case "hevc":
			info.VideoCodec = "HEVC"
		case "h.265", "h265":
			info.VideoCodec = "H.265"
		case "x265":
			info.VideoCodec = "x265"
		case "avc":
			info.VideoCodec = "AVC"
		case "h.264", "h264":
			info.VideoCodec = "H.264"
		case "x264":
			info.VideoCodec = "x264"
		case "av1":
			info.VideoCodec = "AV1"
		case "vp9":
			info.VideoCodec = "VP9"
		case "mpeg2", "mpeg-2":
			info.VideoCodec = "MPEG2"
		case "xvid":
			info.VideoCodec = "XviD"
		case "divx":
			info.VideoCodec = "DivX"
		}
	}
	if m := reBitDepth.FindStringSubmatch(base); m != nil {
		if m[1] != "" {
			info.BitDepth = m[1] + "bit"
		} else {
			info.BitDepth = "10bit"
		}
	}
	if m := reHDRTok.FindStringSubmatch(base); m != nil {
		switch strings.ToLower(m[1]) {
		case "hdr10+":
			info.HDR = "HDR10+"
		case "hdr10":
			info.HDR = "HDR10"
		case "dolby vision", "dolby.vision", "dolby_vision", "dolby-vision", "dovi", "dv":
			info.HDR = "DV"
		case "hdr":
			info.HDR = "HDR"
		case "hlg":
			info.HDR = "HLG"
		case "sdr":
			info.HDR = "SDR"
		}
	}
	audioSeen := map[string]bool{}
	for _, m := range reAudioTok.FindAllStringSubmatch(base, -1) {
		v := strings.ToUpper(strings.NewReplacer(".", " ", "_", " ", "-", "-").Replace(m[1]))
		switch {
		case strings.HasPrefix(v, "DTS") && strings.Contains(v, "HD"):
			if strings.Contains(v, "MA") {
				audioSeen["DTS-HD MA"] = true
			} else {
				audioSeen["DTS-HD"] = true
			}
		case strings.HasPrefix(v, "DTS") && strings.Contains(v, "X"):
			audioSeen["DTS:X"] = true
		case v == "DTS":
			audioSeen["DTS"] = true
		case v == "TRUEHD":
			audioSeen["TrueHD"] = true
		case v == "ATMOS":
			audioSeen["Atmos"] = true
		case v == "DDP":
			audioSeen["DDP"] = true
		case v == "DD+":
			audioSeen["DD+"] = true
		case v == "EAC3":
			audioSeen["EAC3"] = true
		case v == "AC3":
			audioSeen["AC3"] = true
		case v == "AAC":
			audioSeen["AAC"] = true
		case v == "FLAC":
			audioSeen["FLAC"] = true
		case v == "ALAC":
			audioSeen["ALAC"] = true
		case v == "LPCM":
			audioSeen["LPCM"] = true
		case v == "PCM":
			audioSeen["PCM"] = true
		case v == "OPUS":
			audioSeen["OPUS"] = true
		case v == "MP3":
			audioSeen["MP3"] = true
		}
	}
	for _, k := range []string{"TrueHD", "DTS-HD MA", "DTS:X", "DTS-HD", "DTS", "DDP", "DD+", "EAC3", "AC3", "AAC", "FLAC", "ALAC", "LPCM", "PCM", "OPUS", "MP3", "Atmos"} {
		if audioSeen[k] {
			info.AudioCodec = k
			break
		}
	}
	if m := reChannel.FindStringSubmatch(base); m != nil {
		info.AudioChannels = m[1]
	}
	info.AudioTag = formatAudioTag(info.AudioCodec, info.AudioChannels, audioSeen["Atmos"])
	// Capture platform after audio parsing too (kept in one place above).
	if m := reEdition.FindStringSubmatch(base); m != nil {
		v := strings.TrimSpace(m[1])
		switch strings.ToLower(strings.NewReplacer("_", " ", ".", " ").Replace(v)) {
		case "extended":
			info.Edition = "EXTENDED"
		case "unrated":
			info.Edition = "UNRATED"
		case "imax":
			info.Edition = "IMAX"
		case "theatrical":
			info.Edition = "THEATRICAL"
		default:
			info.Edition = strings.ToUpper(strings.ReplaceAll(v, "_", " "))
		}
	}
	if m := reCustom.FindStringSubmatch(base); m != nil {
		info.Customization = strings.ToUpper(m[1])
	}
	// Trailing -GROUP (ignore DTS-HD / WEB-DL style suffix words, pure
	// episode-range suffixes such as -E02/-02, and technical codec/HDR tokens).
	if m := reTailGroup.FindStringSubmatch(strings.TrimRight(base, " ._-")); m != nil {
		g := strings.TrimSpace(m[1])
		low := strings.ToLower(g)
		switch low {
		case "dl", "hd", "ray", "fhd", "ma", "x", "plus", "dts", "hevc", "avc":
			// not a group
		default:
			isRange := regexp.MustCompile(`(?i)^E?\d{1,3}$`).MatchString(g)
			isTech := reCodecTok.MatchString(g) || reHDRTok.MatchString(g) || reChannel.MatchString(g) || rePlatformTok.MatchString(g) || reAudioTok.MatchString(g)
			if !isRange && !isTech && !reFansub.MatchString(g) {
				info.ReleaseGroup = g
			}
		}
	}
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

	bareCut := -1
	if ep == 0 {
		if bep, bend, cut := detectBareEpisode(base); bep > 0 {
			ep, epEnd, bareCut = bep, bend, cut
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

	// --- quality / technical tags / release group / part / special ---
	parseTechTags(base, &info)
	reGroup := regexp.MustCompile(`^[\[【]([^\]】]+)[\]】]`)
	if info.ReleaseGroup == "" {
		if m := reGroup.FindStringSubmatch(base); m != nil {
			g := strings.TrimSpace(m[1])
			if g != "" && !reFansub.MatchString(g) && !reYear.MatchString(g) && !reQuality.MatchString(g) && len([]rune(g)) <= 16 {
				info.ReleaseGroup = g
			}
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
	titleBase := base
	if bareCut >= 0 && bareCut < len(titleBase) {
		titleBase = titleBase[:bareCut]
	}
	title, _ := parseTitle(titleBase)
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
	if title == "" && bareCut != 0 {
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
