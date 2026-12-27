package syncer

import (
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/JzeroM/189pic/internal/media"
)

// normalizeEpisodeTitle strips punctuation/separators so the same series title
// in different release names maps to the same CAS identity.
func normalizeEpisodeTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// episodeCASKey builds a quality-agnostic identity for a TV episode inside
// one target directory: normalized title + season + episode (+ part when
// present). Movies, specials and multi-episode ranges deliberately return
// false so they keep the conservative same-name CAS behaviour.
func episodeCASKey(relDir, name string) (string, bool) {
	info := media.Recognize(name, path.Join(relDir, name), "", "")
	if info.MediaType == "movie" || info.MediaType == "unknown" {
		return "", false
	}
	if info.Episode <= 0 || info.IsSpecial {
		return "", false
	}
	if info.EpisodeEnd > 0 && info.EpisodeEnd != info.Episode {
		return "", false
	}
	title := normalizeEpisodeTitle(info.Title)
	if title == "" {
		return "", false
	}
	season := info.Season
	if season < 0 {
		season = 0
	}
	key := fmt.Sprintf("%s|S%02dE%02d", title, season, info.Episode)
	if info.Part > 0 {
		key += fmt.Sprintf("|P%02d", info.Part)
	}
	return key, true
}

// sourceNameFromCASName strips the trailing .cas (case-insensitive).
func sourceNameFromCASName(casName string) string {
	if len(casName) < 4 {
		return casName
	}
	return casName[:len(casName)-4]
}
