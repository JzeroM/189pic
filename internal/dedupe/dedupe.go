// Package dedupe defines the configurable duplicate-priority model used by
// share tasks: quality (ordered subcategories and ordered alias tags), byte
// order and extension priority.
package dedupe

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// Quality subcategory keys in their canonical identifiers.
const (
	KeyResolution    = "resolution"
	KeyHDR           = "hdr"
	KeyBitDepth      = "bitdepth"
	KeySource        = "source"
	KeyVideoCodec    = "video_codec"
	KeyFPS           = "fps"
	KeyAudio         = "audio"
	KeyAudioChannels = "audio_channels"
	KeyEdition       = "edition"
	KeyCustomization = "customization"
	KeyReleaseGroup  = "release_group"
)

// DefaultQualityOrder is the default quality subcategory priority.
var DefaultQualityOrder = []string{
	KeyResolution, KeyHDR, KeyBitDepth, KeySource, KeyVideoCodec, KeyFPS,
	KeyAudio, KeyAudioChannels, KeyEdition, KeyCustomization, KeyReleaseGroup,
}

// ValidQualityKeys contains all known quality subcategory keys.
var ValidQualityKeys = map[string]bool{
	KeyResolution: true, KeyHDR: true, KeyBitDepth: true, KeySource: true,
	KeyVideoCodec: true, KeyFPS: true, KeyAudio: true, KeyAudioChannels: true,
	KeyEdition: true, KeyCustomization: true, KeyReleaseGroup: true,
}

// Config is the complete duplicate-priority configuration. The top-level
// category order is fixed: quality > bytes > extension.
type Config struct {
	Quality    QualityConfig `json:"quality"`
	ByteOrder  string        `json:"byteOrder"` // desc | asc
	Extensions []string      `json:"extensions"`
}

// QualityConfig holds the draggable subcategory order and per-subcategory
// ordered alias tags. A tag like "4K/2160p/UHD" is one semantic tag with
// multiple aliases sharing the same rank.
type QualityConfig struct {
	Order  []string            `json:"order"`
	Groups map[string][]string `json:"groups"`
}

// Default returns a fresh copy of the built-in configuration.
func Default() Config {
	return Config{
		Quality: QualityConfig{
			Order: append([]string(nil), DefaultQualityOrder...),
			Groups: map[string][]string{
				KeyResolution:    {"8K/4320p", "4K/2160p/UHD", "1440p/2K/QHD", "1080p/FHD", "1080i", "720p/HD", "576p", "480p/SD", "360p", "240p"},
				KeyHDR:           {"杜比视界/Dolby Vision/DV/DoVi", "HDR Vivid/菁彩HDR", "HDR10+", "HDR10", "HDR/HLG", "SDR"},
				KeyBitDepth:      {"12bit", "10bit/Hi10P/Hi10", "8bit"},
				KeySource:        {"REMUX/BDREMUX", "BluRay/BDRip/BRRip/BDMV/Blu-ray", "WEB-DL/WEBDL", "WEBRip", "HDTV/HDTVRip", "DVD/DVDRip", "HDRip"},
				KeyVideoCodec:    {"HEVC/x265/H.265", "AV1", "AVC/x264/H.264", "VP9", "MPEG2/MPEG-2/XviD/DivX"},
				KeyFPS:           {"120fps/120帧", "60fps/60帧", "50fps/50帧", "30fps/30帧", "25fps/25帧", "24fps/24帧", "23.976fps"},
				KeyAudio:         {"TrueHD/Atmos", "DTS-HD MA/DTS-HD/DTS:X", "DTS/FLAC/ALAC/LPCM/PCM", "DDP/DD+/EAC3/AC3/DD", "AAC/LC-AAC/HE-AAC/OPUS", "MP3"},
				KeyAudioChannels: {"7.1", "6.1", "5.1", "2.0", "1.0/Mono"},
				KeyEdition:       {"IMAX", "EXTENDED/Director's Cut", "UNRATED", "REMASTERED", "THEATRICAL"},
				KeyCustomization: {"REPACK", "PROPER", "REMASTERED", "INTERNAL", "COMPLETE"},
				KeyReleaseGroup:  {},
			},
		},
		ByteOrder: "desc",
		Extensions: []string{
			"mp4", "m4v", "mkv", "ts", "m2ts", "mts", "mov", "wmv", "avi", "flv", "webm",
			"mpg", "mpeg", "vob", "rmvb", "rm", "3gp", "3g2", "f4v", "asf", "iso",
			"m2v", "ogv", "ogm", "mxf", "tp", "trp", "m3u8", "dat", "vro", "wtv",
		},
	}
}

// Resolve returns a normalized config, falling back to defaults when stored
// config is missing or invalid (legacy data / manual DB edits).
func Resolve(cfg *Config) Config {
	if cfg == nil {
		return Default()
	}
	norm, err := ValidateAndNormalize(*cfg)
	if err != nil {
		return Default()
	}
	return norm
}

var reExt = regexp.MustCompile(`^[a-z0-9][a-z0-9_+-]*$`)

// ValidateAndNormalize validates a user supplied config and returns a clean
// copy. It requires all six quality subcategories in order exactly once.
func ValidateAndNormalize(c Config) (Config, error) {
	def := Default()
	out := Config{ByteOrder: strings.ToLower(strings.TrimSpace(c.ByteOrder))}
	if out.ByteOrder == "" {
		out.ByteOrder = "desc"
	}
	if out.ByteOrder != "desc" && out.ByteOrder != "asc" {
		return Config{}, errors.New("字节排序仅支持 desc（从大到小）或 asc（从小到大）")
	}

	// Legacy configs may only contain the original six quality keys; preserve
	// their order and append any newly added subcategories in default order.
	seen := map[string]bool{}
	for _, raw := range c.Quality.Order {
		k := strings.ToLower(strings.TrimSpace(raw))
		if k == "" {
			continue
		}
		if !ValidQualityKeys[k] {
			return Config{}, fmt.Errorf("未知的质量小类: %s", raw)
		}
		if seen[k] {
			return Config{}, fmt.Errorf("质量小类重复: %s", k)
		}
		seen[k] = true
		out.Quality.Order = append(out.Quality.Order, k)
	}
	for _, k := range def.Quality.Order {
		if !seen[k] {
			out.Quality.Order = append(out.Quality.Order, k)
		}
	}

	out.Quality.Groups = map[string][]string{}
	for _, key := range out.Quality.Order {
		tags, ok := c.Quality.Groups[key]
		if !ok {
			// Missing group falls back to default (legacy partial config).
			tags = def.Quality.Groups[key]
		}
		normTags, err := normalizeQualityTags(key, tags)
		if err != nil {
			return Config{}, err
		}
		out.Quality.Groups[key] = normTags
	}

	exts := c.Extensions
	if exts == nil {
		exts = def.Extensions
	}
	seenExt := map[string]bool{}
	for _, raw := range exts {
		e := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), ".")))
		if e == "" {
			return Config{}, errors.New("扩展名标签不能为空")
		}
		if !reExt.MatchString(e) {
			return Config{}, fmt.Errorf("非法扩展名标签: %s", raw)
		}
		if seenExt[e] {
			return Config{}, fmt.Errorf("扩展名标签重复: %s", e)
		}
		seenExt[e] = true
		out.Extensions = append(out.Extensions, e)
	}
	return out, nil
}

func normalizeQualityTags(key string, tags []string) ([]string, error) {
	var out []string
	seenAlias := map[string]string{}
	for _, raw := range tags {
		parts := strings.Split(raw, "/")
		var aliases []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			aliases = append(aliases, p)
		}
		if len(aliases) == 0 {
			continue
		}
		canonical := strings.Join(aliases, "/")
		for _, a := range aliases {
			ak := strings.ToLower(strings.ReplaceAll(a, " ", ""))
			if prev, ok := seenAlias[ak]; ok && prev != canonical {
				return nil, fmt.Errorf("质量小类 %s 别名冲突: %s 同时出现在 %s 和 %s", key, a, prev, canonical)
			}
			seenAlias[ak] = canonical
		}
		out = append(out, canonical)
	}
	return out, nil
}

// --- tokenization and matching ---

// normalizeRunes lowercases and folds full-width ASCII variants.
func normalizeRunes(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == 0x3000:
			b.WriteByte(' ')
		case r == 0xFEFF || r == 0x200B:
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToLower(b.String())
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }
func isASCIILetter(r rune) bool {
	return r >= 'a' && r <= 'z'
}

// Tokenize splits a name/alias into runs of ASCII letters, ASCII digits and
// non-ASCII letters. Punctuation is a separator, '+' is treated as "plus"
// (so HDR10+ differs from HDR10), and tokens are lowercase.
func Tokenize(s string) []string {
	s = normalizeRunes(s)
	var tokens []string
	var cur []rune
	curKind := 0 // 1 ascii alpha, 2 digit, 3 other letter
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			cur = cur[:0]
		}
		curKind = 0
	}
	for _, r := range s {
		if r == '+' {
			flush()
			tokens = append(tokens, "plus")
			continue
		}
		kind := 0
		switch {
		case isASCIILetter(r):
			kind = 1
		case isASCIIDigit(r):
			kind = 2
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			kind = 3
		}
		if kind == 0 {
			flush()
			continue
		}
		if curKind != 0 && kind != curKind {
			flush()
		}
		curKind = kind
		cur = append(cur, r)
	}
	flush()
	return tokens
}

func hasTokenSequence(hay, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(hay) {
		return false
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func aliasMatch(hay []string, alias string) bool {
	return hasTokenSequence(hay, Tokenize(alias))
}

func stripExtName(filename string) string {
	ext := filepath.Ext(filename)
	if ext == "" || ext == filename {
		return filename
	}
	return strings.TrimSuffix(filename, ext)
}

// QualityRank returns a comparable map key -> rank (higher is better, 0 =
// no matching tag) for the filename. File extension is stripped first so
// ".ts" or ".dv" never affect quality matching.
func QualityRank(filename string, cfg QualityConfig) map[string]int {
	hay := Tokenize(stripExtName(filename))
	out := map[string]int{}
	for _, key := range cfg.Order {
		tags := cfg.Groups[key]
		rank := 0
		for i, tag := range tags {
			r := len(tags) - i
			for _, alias := range strings.Split(tag, "/") {
				alias = strings.TrimSpace(alias)
				if alias == "" {
					continue
				}
				if aliasMatch(hay, alias) && r > rank {
					rank = r
				}
			}
		}
		out[key] = rank
	}
	return out
}

// ExtensionRank returns the rank of a filename's extension (higher better,
// 0 = not configured).
func ExtensionRank(filename string, extensions []string) int {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	for i, e := range extensions {
		if strings.EqualFold(e, ext) {
			return len(extensions) - i
		}
	}
	return 0
}

// Compare compares two candidates under the config. skipExtension=true means
// the task ignores extension and the extension category is not considered.
// Returns 1 if a wins, -1 if b wins, 0 if tied.
func Compare(cfg Config, aName string, aSize int64, bName string, bSize int64, skipExtension bool) int {
	qa := QualityRank(aName, cfg.Quality)
	qb := QualityRank(bName, cfg.Quality)
	for _, key := range cfg.Quality.Order {
		if c := cmpInt(qa[key], qb[key]); c != 0 {
			return c
		}
	}
	if aSize != bSize {
		if cfg.ByteOrder == "asc" {
			if aSize < bSize {
				return 1
			}
			return -1
		}
		if aSize > bSize {
			return 1
		}
		return -1
	}
	if !skipExtension {
		if c := cmpInt(ExtensionRank(aName, cfg.Extensions), ExtensionRank(bName, cfg.Extensions)); c != 0 {
			return c
		}
	}
	return 0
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
