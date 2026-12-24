package share

import (
	"math/rand"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// shareExtPriority defines the preferred container formats when two otherwise
// equivalent candidates have the same size. Larger value wins.
var shareExtPriority = map[string]int{
	"mp4":  100,
	"m4v":  95,
	"mkv":  90,
	"ts":   80,
	"m2ts": 78,
	"mov":  70,
	"wmv":  65,
	"avi":  60,
	"flv":  55,
	"webm": 50,
	"mpg":  45,
	"mpeg": 44,
	"vob":  40,
	"rmvb": 35,
	"rm":   34,
	"3gp":  30,
	"3g2":  29,
	"f4v":  28,
	"asf":  25,
}

var reQualityFPS = regexp.MustCompile(`(\d{2,3})\s*(?:fps|帧)`)

// mediaQuality is a comparable tuple of quality signals parsed from a file
// name. Absent signals stay at zero so untouched names compare equal.
type mediaQuality struct {
	Resolution int
	HDR        int
	BitDepth   int
	Source     int
	FPS        int
	Audio      int
}

func (q mediaQuality) compare(o mediaQuality) int {
	if c := cmpInt(q.Resolution, o.Resolution); c != 0 {
		return c
	}
	if c := cmpInt(q.HDR, o.HDR); c != 0 {
		return c
	}
	if c := cmpInt(q.BitDepth, o.BitDepth); c != 0 {
		return c
	}
	if c := cmpInt(q.Source, o.Source); c != 0 {
		return c
	}
	if c := cmpInt(q.FPS, o.FPS); c != 0 {
		return c
	}
	return cmpInt(q.Audio, o.Audio)
}

func cmpInt(a, b int) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	default:
		return 0
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func nameTokens(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

func hasToken(tokens []string, want string) bool {
	for _, t := range tokens {
		if t == want {
			return true
		}
	}
	return false
}

// qualityRankOf extracts comparable quality signals from a file name.
func qualityRankOf(filename string) mediaQuality {
	lower := strings.ToLower(filename)
	tokens := nameTokens(lower)
	var q mediaQuality
	for _, t := range tokens {
		switch t {
		case "8k", "4320p":
			q.Resolution = maxInt(q.Resolution, 4320)
		case "4k", "2160p", "uhd":
			q.Resolution = maxInt(q.Resolution, 2160)
		case "2k", "1440p":
			q.Resolution = maxInt(q.Resolution, 1440)
		case "1080p", "fhd":
			q.Resolution = maxInt(q.Resolution, 1080)
		case "1080i":
			q.Resolution = maxInt(q.Resolution, 1075)
		case "720p":
			q.Resolution = maxInt(q.Resolution, 720)
		case "576p":
			q.Resolution = maxInt(q.Resolution, 576)
		case "480p":
			q.Resolution = maxInt(q.Resolution, 480)
		case "360p":
			q.Resolution = maxInt(q.Resolution, 360)
		case "12bit":
			q.BitDepth = maxInt(q.BitDepth, 12)
		case "10bit", "hi10p", "hi10":
			q.BitDepth = maxInt(q.BitDepth, 10)
		case "8bit":
			q.BitDepth = maxInt(q.BitDepth, 8)
		case "remux":
			q.Source = maxInt(q.Source, 6)
		case "bluray", "bdrip", "brrip", "bdmv":
			q.Source = maxInt(q.Source, 5)
		case "webdl":
			q.Source = maxInt(q.Source, 4)
		case "webrip":
			q.Source = maxInt(q.Source, 3)
		case "hdtv":
			q.Source = maxInt(q.Source, 2)
		case "dvdrip", "hdrip", "dvd":
			q.Source = maxInt(q.Source, 1)
		case "truehd", "atmos":
			q.Audio = maxInt(q.Audio, 5)
		case "dtshd", "dtsx":
			q.Audio = maxInt(q.Audio, 4)
		case "dts", "flac":
			q.Audio = maxInt(q.Audio, 3)
		case "ddp", "eac3", "ac3", "dd":
			q.Audio = maxInt(q.Audio, 2)
		case "aac":
			q.Audio = maxInt(q.Audio, 1)
		}
		if strings.HasSuffix(t, "fps") {
			if n, err := strconv.Atoi(strings.TrimSuffix(t, "fps")); err == nil && n >= 15 && n <= 240 {
				q.FPS = maxInt(q.FPS, n)
			}
		}
		if strings.HasPrefix(t, "ddp") || strings.HasPrefix(t, "eac3") || strings.HasPrefix(t, "ac3") || strings.HasPrefix(t, "dd5") {
			q.Audio = maxInt(q.Audio, 2)
		}
		if strings.HasPrefix(t, "aac") {
			q.Audio = maxInt(q.Audio, 1)
		}
	}
	if strings.Contains(lower, "web-dl") || strings.Contains(lower, "web.dl") || strings.Contains(lower, "web dl") {
		q.Source = maxInt(q.Source, 4)
	}
	if strings.Contains(lower, "dts-hd") || strings.Contains(lower, "dtshd") {
		q.Audio = maxInt(q.Audio, 4)
	}
	for _, m := range reQualityFPS.FindAllStringSubmatch(lower, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 15 && n <= 240 {
			q.FPS = maxInt(q.FPS, n)
		}
	}
	switch {
	case strings.Contains(lower, "dolby vision") || strings.Contains(lower, "dolbyvision") ||
		strings.Contains(lower, "杜比视界") || hasToken(tokens, "dovi") || hasToken(tokens, "dv"):
		q.HDR = 4
	case strings.Contains(lower, "hdr10+") || hasToken(tokens, "hdr10plus"):
		q.HDR = 3
	case hasToken(tokens, "hdr10"):
		q.HDR = 2
	case hasToken(tokens, "hdr") || hasToken(tokens, "hlg"):
		q.HDR = 1
	}
	return q
}

func extensionPriority(filename string) int {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	return shareExtPriority[ext]
}

// compareCandidates defines the ignore-extension preference order:
// 1. name quality (resolution/HDR/bit depth/source/fps/audio)
// 2. actual byte size
// 3. extension priority (mp4 > mkv > ts ...)
// Equal candidates return 0 and are resolved randomly by the caller.
func compareCandidates(a, b plannedFile) int {
	if c := qualityRankOf(a.sf.entry.Name).compare(qualityRankOf(b.sf.entry.Name)); c != 0 {
		return c
	}
	if c := cmpInt(int(a.sf.entry.Size), int(b.sf.entry.Size)); c != 0 {
		return c
	}
	return cmpInt(extensionPriority(a.sf.entry.Name), extensionPriority(b.sf.entry.Name))
}

// candidateRandIntn is replaceable in tests for deterministic tie-break checks.
var candidateRandIntn = rand.Intn

func bestCandidateIndex(grp []plannedFile) int {
	best := []int{0}
	for i := 1; i < len(grp); i++ {
		switch compareCandidates(grp[i], grp[best[0]]) {
		case 1:
			best = []int{i}
		case 0:
			best = append(best, i)
		}
	}
	if len(best) == 1 {
		return best[0]
	}
	return best[candidateRandIntn(len(best))]
}
