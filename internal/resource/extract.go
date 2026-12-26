package resource

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	reQuarkShare = regexp.MustCompile(`(?i)(?:https?://)?pan\.quark\.cn/s/([A-Za-z0-9_-]+)(?:\?[^\s"'<>，。；，、）)】\]]*)?`)
	rePwdQuery   = regexp.MustCompile(`(?i)[?&]pwd=([A-Za-z0-9]{4,10})`)
	rePwdText    = regexp.MustCompile(`(?i)(?:提取码|提取碼|访问码|訪問碼|密码|密碼|口令)\s*[:：=]?\s*([A-Za-z0-9]{4,10})`)
	reTag        = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpace      = regexp.MustCompile(`\s+`)
	reScript     = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>`)
)

// ExtractedLink is a parsed Quark share link.
type ExtractedLink struct {
	ShareURL string
	ShareID  string
	Passcode string
}

// ExtractShareLinks extracts unique Quark share links from arbitrary text or
// HTML. Passcodes come from URL query params first, then common text labels.
func ExtractShareLinks(text string) []ExtractedLink {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	rawLinks := reQuarkShare.FindAllStringSubmatch(text, -1)
	if len(rawLinks) == 0 {
		return nil
	}
	allText := html.UnescapeString(text)
	globalPass := ""
	if m := rePwdText.FindStringSubmatch(allText); len(m) > 1 {
		globalPass = m[1]
	}
	seen := map[string]int{}
	out := make([]ExtractedLink, 0, len(rawLinks))
	for _, m := range rawLinks {
		if len(m) < 2 {
			continue
		}
		id := m[1]
		shareURL := "https://pan.quark.cn/s/" + id
		pass := ""
		if pm := rePwdQuery.FindStringSubmatch(m[0]); len(pm) > 1 {
			pass = pm[1]
		}
		if pass == "" {
			pass = globalPass
		}
		if i, ok := seen[id]; ok {
			if out[i].Passcode == "" && pass != "" {
				out[i].Passcode = pass
			}
			continue
		}
		seen[id] = len(out)
		out = append(out, ExtractedLink{ShareURL: shareURL, ShareID: id, Passcode: pass})
	}
	return out
}

// ParseShareLink parses one Quark share URL and optional passcode.
func ParseShareLink(raw, passcode string) (ExtractedLink, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ExtractedLink{}, false
	}
	u, err := url.Parse(raw)
	if err == nil && u.Query().Get("pwd") != "" && passcode == "" {
		passcode = u.Query().Get("pwd")
	}
	links := ExtractShareLinks(raw)
	if len(links) == 0 {
		return ExtractedLink{}, false
	}
	link := links[0]
	if passcode != "" {
		link.Passcode = passcode
	}
	return link, true
}

// StripHTML converts an HTML fragment to compact plain text.
func StripHTML(s string) string {
	if s == "" {
		return ""
	}
	s = reScript.ReplaceAllString(s, " ")
	s = regexp.MustCompile(`(?i)<br\s*/?>`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`(?i)</(p|div|li|tr|h[1-6])>`).ReplaceAllString(s, " ")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = reSpace.ReplaceAllString(strings.TrimSpace(s), " ")
	return s
}

// CleanText normalizes whitespace in plain text.
func CleanText(s string) string {
	return reSpace.ReplaceAllString(strings.TrimSpace(html.UnescapeString(s)), " ")
}

// TitleFromText picks a readable title from message/post text.
func TitleFromText(text, fallback string) string {
	text = strings.TrimSpace(text)
	if text != "" {
		// Prefer the first non-empty line.
		for _, line := range strings.Split(text, "\n") {
			line = CleanText(line)
			if line == "" {
				continue
			}
			return truncateRunes(line, 140)
		}
	}
	return truncateRunes(CleanText(fallback), 140)
}

// SnippetFromText returns a short text snippet.
func SnippetFromText(text string) string {
	return truncateRunes(CleanText(text), 500)
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

// TokenizeQuery splits a search query into lowercase terms.
func TokenizeQuery(q string) []string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(q)))
	out := make([]string, 0, len(fields))
	seen := map[string]bool{}
	for _, f := range fields {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// ScoreItem gives higher relevance to title matches and exact query hits.
func ScoreItem(it Item, query string) int {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 0
	}
	title := strings.ToLower(it.Title)
	text := strings.ToLower(it.Title + " " + it.Snippet)
	score := 0
	if strings.Contains(title, q) {
		score += 100
	}
	if strings.Contains(text, q) {
		score += 30
	}
	for _, tok := range TokenizeQuery(q) {
		if strings.Contains(title, tok) {
			score += 15
		} else if strings.Contains(text, tok) {
			score += 5
		}
	}
	return score
}
