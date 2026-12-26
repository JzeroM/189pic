package resource

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

type webConfig struct {
	URL          string            `json:"url,omitempty"`
	SearchURL    string            `json:"searchUrl,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Proxy        string            `json:"proxy,omitempty"`
	ItemPath     string            `json:"itemPath,omitempty"`
	TitlePath    string            `json:"titlePath,omitempty"`
	ContentPath  string            `json:"contentPath,omitempty"`
	URLPath      string            `json:"urlPath,omitempty"`
	TimePath     string            `json:"timePath,omitempty"`
	ItemRegex    string            `json:"itemRegex,omitempty"`
	TitleRegex   string            `json:"titleRegex,omitempty"`
	LinkRegex    string            `json:"linkRegex,omitempty"`
	FollowDetail bool              `json:"followDetail,omitempty"`
	MaxDetail    int               `json:"maxDetail,omitempty"`
	MaxResults   int               `json:"maxResults,omitempty"`
}

var (
	reAnchor     = regexp.MustCompile(`(?is)<a\b[^>]*href=["']([^"']+)["'][^>]*>(.*?)</a>`)
	rePageTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reOgTitle    = regexp.MustCompile(`(?is)<meta[^>]*property=["']og:title["'][^>]*content=["']([^"']+)["']`)
	reLinkTag    = regexp.MustCompile(`(?is)<link[^>]*>`)
	reHrefAttr   = regexp.MustCompile(`(?i)href=["']([^"']+)["']`)
	reHTTPPrefix = regexp.MustCompile(`(?i)^https?://`)
)

func buildSearchURL(tmpl, query string) (reqURL string, queried bool) {
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		return "", false
	}
	if strings.Contains(tmpl, "{query}") {
		return strings.ReplaceAll(tmpl, "{query}", url.QueryEscape(query)), true
	}
	return tmpl, false
}

func (s *Service) fetchHTML(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	var cfg webConfig
	if err := decodeConfig(src, &cfg); err != nil {
		return Result{}, err
	}
	tmpl := cfg.SearchURL
	if strings.TrimSpace(tmpl) == "" {
		tmpl = cfg.URL
	}
	reqURL, queried := buildSearchURL(tmpl, opts.Query)
	if reqURL == "" {
		return Result{}, fmt.Errorf("HTML 来源缺少 url 或 searchUrl")
	}
	client, err := newHTTPClient(cfg.Proxy)
	if err != nil {
		return Result{}, err
	}
	raw, status, err := s.doRequest(ctx, client, "GET", reqURL, cfg.Headers, nil)
	if err != nil {
		return Result{}, err
	}
	if status < 200 || status >= 300 {
		return Result{}, responseError(status, raw)
	}
	page := html.UnescapeString(string(raw))
	items := make([]store.ResourceItem, 0, 16)
	maxResults := opts.Limit
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 200
	}
	if cfg.MaxResults > 0 && cfg.MaxResults < maxResults {
		maxResults = cfg.MaxResults
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	appendLinks := func(title, content, pageURL, external string, links []ExtractedLink) {
		title = TitleFromText(title, opts.Query)
		if title == "" {
			title = src.Name
		}
		for _, lk := range links {
			if len(items) >= maxResults {
				return
			}
			items = append(items, store.ResourceItem{
				SourceID: src.ID, ExternalID: external, Title: title,
				Snippet: SnippetFromText(content), PageURL: pageURL,
				ShareURL: lk.ShareURL, ShareID: lk.ShareID, Passcode: lk.Passcode,
				PublishedAt: now.Unix(),
			})
		}
	}
	if strings.TrimSpace(cfg.ItemRegex) != "" {
		reItem, err := regexp.Compile(cfg.ItemRegex)
		if err != nil {
			return Result{}, fmt.Errorf("itemRegex 无效: %w", err)
		}
		var reTitle, reLink *regexp.Regexp
		if strings.TrimSpace(cfg.TitleRegex) != "" {
			if reTitle, err = regexp.Compile(cfg.TitleRegex); err != nil {
				return Result{}, fmt.Errorf("titleRegex 无效: %w", err)
			}
		}
		if strings.TrimSpace(cfg.LinkRegex) != "" {
			if reLink, err = regexp.Compile(cfg.LinkRegex); err != nil {
				return Result{}, fmt.Errorf("linkRegex 无效: %w", err)
			}
		}
		blocks := reItem.FindAllString(page, -1)
		maxDetail := cfg.MaxDetail
		if maxDetail <= 0 {
			maxDetail = 10
		}
		details := 0
		for _, block := range blocks {
			if len(items) >= maxResults {
				break
			}
			title := ""
			if reTitle != nil {
				if m := reTitle.FindStringSubmatch(block); len(m) > 1 {
					title = StripHTML(m[1])
				}
			}
			if title == "" {
				title = TitleFromText(StripHTML(block), opts.Query)
			}
			pageURL := ""
			if reLink != nil {
				if m := reLink.FindStringSubmatch(block); len(m) > 1 {
					pageURL = resolveURL(reqURL, m[1])
				}
			}
			if pageURL == "" {
				if m := reAnchor.FindStringSubmatch(block); len(m) > 1 {
					pageURL = resolveURL(reqURL, m[1])
				}
			}
			content := StripHTML(block)
			links := ExtractShareLinks(block + " " + html.UnescapeString(block))
			if len(links) == 0 && cfg.FollowDetail && pageURL != "" && details < maxDetail {
				details++
				dt, dc, dl := s.fetchDetailHTML(ctx, client, reqURL, pageURL, cfg.Headers, cfg.Proxy)
				if len(dl) > 0 {
					if dt != "" {
						title = dt
					}
					content = dc
					links = dl
				}
			}
			if len(links) == 0 {
				continue
			}
			if !queried && len(TokenizeQuery(opts.Query)) > 0 && !matchQuery(title+" "+content, opts.Query) {
				continue
			}
			external := pageURL
			if external == "" {
				external = "html:" + title
			}
			appendLinks(title, content, pageURL, external, links)
		}
		return Result{Items: items}, nil
	}
	// No itemRegex: optionally follow candidate detail anchors.
	maxDetail := cfg.MaxDetail
	if maxDetail <= 0 {
		maxDetail = 10
	}
	var reLink *regexp.Regexp
	if cfg.FollowDetail && strings.TrimSpace(cfg.LinkRegex) != "" {
		reLink, err = regexp.Compile(cfg.LinkRegex)
		if err != nil {
			return Result{}, fmt.Errorf("linkRegex 无效: %w", err)
		}
	}
	followed := 0
	if cfg.FollowDetail {
		seen := map[string]bool{}
		for _, m := range reAnchor.FindAllStringSubmatch(page, -1) {
			if followed >= maxDetail || len(items) >= maxResults {
				break
			}
			rawHref := strings.TrimSpace(m[1])
			if rawHref == "" || strings.HasPrefix(rawHref, "javascript:") || strings.HasPrefix(rawHref, "#") {
				continue
			}
			if reLink != nil && !reLink.MatchString(rawHref) {
				continue
			}
			pageURL := resolveURL(reqURL, rawHref)
			if pageURL == "" || seen[pageURL] || strings.Contains(pageURL, "pan.quark.cn/s/") {
				continue
			}
			seen[pageURL] = true
			followed++
			dt, dc, dl := s.fetchDetailHTML(ctx, client, reqURL, pageURL, cfg.Headers, cfg.Proxy)
			if len(dl) == 0 {
				continue
			}
			title := dt
			if title == "" {
				title = StripHTML(m[2])
			}
			if !queried && len(TokenizeQuery(opts.Query)) > 0 && !matchQuery(title+" "+dc, opts.Query) {
				continue
			}
			appendLinks(title, dc, pageURL, pageURL, dl)
		}
	}
	if len(items) == 0 {
		title := opts.Query
		if m := rePageTitle.FindStringSubmatch(page); len(m) > 1 {
			title = StripHTML(m[1])
		}
		if strings.TrimSpace(title) == "" {
			title = src.Name
		}
		content := StripHTML(page)
		links := ExtractShareLinks(page + " " + content)
		if !queried && len(TokenizeQuery(opts.Query)) > 0 && !matchQuery(title+" "+content, opts.Query) {
			return Result{Items: items}, nil
		}
		appendLinks(title, content, reqURL, reqURL, links)
	}
	return Result{Items: items}, nil
}

func (s *Service) fetchDetailHTML(ctx context.Context, client *http.Client, baseURL, pageURL string, headers map[string]string, proxy string) (string, string, []ExtractedLink) {
	if client == nil {
		var err error
		client, err = newHTTPClient(proxy)
		if err != nil {
			return "", "", nil
		}
	}
	raw, status, err := s.doRequest(ctx, client, "GET", pageURL, headers, nil)
	if err != nil || status < 200 || status >= 300 {
		return "", "", nil
	}
	page := html.UnescapeString(string(raw))
	title := ""
	if m := rePageTitle.FindStringSubmatch(page); len(m) > 1 {
		title = StripHTML(m[1])
	}
	if title == "" {
		if m := reOgTitle.FindStringSubmatch(page); len(m) > 1 {
			title = CleanText(m[1])
		}
	}
	content := StripHTML(page)
	links := ExtractShareLinks(page + " " + content)
	return title, content, links
}

func resolveURL(base, raw string) string {
	raw = strings.TrimSpace(html.UnescapeString(raw))
	if raw == "" {
		return ""
	}
	if reHTTPPrefix.MatchString(raw) {
		return raw
	}
	bu, err := url.Parse(base)
	if err != nil {
		return raw
	}
	ru, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return bu.ResolveReference(ru).String()
}

func matchQuery(text, query string) bool {
	tokens := TokenizeQuery(query)
	if len(tokens) == 0 {
		return true
	}
	low := strings.ToLower(text)
	for _, tok := range tokens {
		if !strings.Contains(low, tok) {
			return false
		}
	}
	return true
}

type rssFeed struct {
	Channel struct {
		Title string    `xml:"title"`
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
	Entries []atomEntry `xml:"entry"`
	Title   string      `xml:"title"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	Content     string `xml:"encoded"`
	GUID        string `xml:"guid"`
	PubDate     string `xml:"pubDate"`
	Date        string `xml:"date"`
}

type atomEntry struct {
	Title   string     `xml:"title"`
	Summary string     `xml:"summary"`
	Content string     `xml:"content"`
	ID      string     `xml:"id"`
	Updated string     `xml:"updated"`
	Pub     string     `xml:"published"`
	Links   []atomLink `xml:"link"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
}

func (s *Service) fetchRSS(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	var cfg webConfig
	if err := decodeConfig(src, &cfg); err != nil {
		return Result{}, err
	}
	tmpl := cfg.SearchURL
	if strings.TrimSpace(tmpl) == "" {
		tmpl = cfg.URL
	}
	reqURL, queried := buildSearchURL(tmpl, opts.Query)
	if reqURL == "" {
		return Result{}, fmt.Errorf("RSS 来源缺少 url")
	}
	client, err := newHTTPClient(cfg.Proxy)
	if err != nil {
		return Result{}, err
	}
	raw, status, err := s.doRequest(ctx, client, "GET", reqURL, cfg.Headers, nil)
	if err != nil {
		return Result{}, err
	}
	if status < 200 || status >= 300 {
		return Result{}, responseError(status, raw)
	}
	var feed rssFeed
	if err := xml.Unmarshal(raw, &feed); err != nil {
		return Result{}, fmt.Errorf("RSS 解析失败: %w", err)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	items := make([]store.ResourceItem, 0, 32)
	maxResults := opts.Limit
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 200
	}
	maxDetail := cfg.MaxDetail
	if maxDetail <= 0 {
		maxDetail = 5
	}
	details := 0
	addEntry := func(title, content, pageURL, external string, ts int64) {
		if len(items) >= maxResults {
			return
		}
		rawText := html.UnescapeString(content)
		links := ExtractShareLinks(rawText + " " + pageURL + " " + stripForRSS(rawText))
		if len(links) == 0 && cfg.FollowDetail && pageURL != "" && details < maxDetail && strings.HasPrefix(pageURL, "http") {
			details++
			dt, dc, dl := s.fetchDetailHTML(ctx, client, reqURL, pageURL, cfg.Headers, cfg.Proxy)
			if len(dl) > 0 {
				if dt != "" {
					title = dt
				}
				content = dc
				links = dl
			}
		}
		if len(links) == 0 {
			return
		}
		if !queried && len(TokenizeQuery(opts.Query)) > 0 && !matchQuery(title+" "+content, opts.Query) {
			return
		}
		title = TitleFromText(title, opts.Query)
		if title == "" {
			title = src.Name
		}
		if ts == 0 {
			ts = now.Unix()
		}
		if external == "" {
			external = pageURL
		}
		if external == "" {
			external = "rss:" + title
		}
		for _, lk := range links {
			if len(items) >= maxResults {
				return
			}
			items = append(items, store.ResourceItem{
				SourceID: src.ID, ExternalID: external, Title: title,
				Snippet: SnippetFromText(content), PageURL: pageURL,
				ShareURL: lk.ShareURL, ShareID: lk.ShareID, Passcode: lk.Passcode,
				PublishedAt: ts,
			})
		}
	}
	for _, it := range feed.Channel.Items {
		content := it.Description
		if strings.TrimSpace(content) == "" {
			content = it.Content
		}
		if strings.TrimSpace(content) == "" {
			content = it.Title
		}
		ext := it.GUID
		if ext == "" {
			ext = it.Link
		}
		pub := it.PubDate
		if pub == "" {
			pub = it.Date
		}
		addEntry(it.Title, content, it.Link, ext, parseTimeValue(pub))
	}
	for _, it := range feed.Entries {
		link := ""
		for _, l := range it.Links {
			if l.Href != "" {
				link = l.Href
				break
			}
		}
		content := it.Summary
		if strings.TrimSpace(content) == "" {
			content = it.Content
		}
		if strings.TrimSpace(content) == "" {
			content = it.Title
		}
		ext := it.ID
		if ext == "" {
			ext = link
		}
		pub := it.Pub
		if pub == "" {
			pub = it.Updated
		}
		addEntry(it.Title, content, link, ext, parseTimeValue(pub))
	}
	return Result{Items: items}, nil
}

func stripForRSS(raw string) string {
	s := raw
	s = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>`).ReplaceAllString(s, " ")
	return StripHTML(s)
}

func (s *Service) fetchJSON(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	var cfg webConfig
	if err := decodeConfig(src, &cfg); err != nil {
		return Result{}, err
	}
	tmpl := cfg.SearchURL
	if strings.TrimSpace(tmpl) == "" {
		tmpl = cfg.URL
	}
	reqURL, queried := buildSearchURL(tmpl, opts.Query)
	if reqURL == "" {
		return Result{}, fmt.Errorf("JSON 来源缺少 url 或 searchUrl")
	}
	client, err := newHTTPClient(cfg.Proxy)
	if err != nil {
		return Result{}, err
	}
	raw, status, err := s.doRequest(ctx, client, "GET", reqURL, cfg.Headers, nil)
	if err != nil {
		return Result{}, err
	}
	if status < 200 || status >= 300 {
		return Result{}, responseError(status, raw)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return Result{}, fmt.Errorf("JSON 解析失败: %w", err)
	}
	list := jsonFindList(root, cfg.ItemPath)
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	items := make([]store.ResourceItem, 0, 32)
	maxResults := opts.Limit
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 200
	}
	maxDetail := cfg.MaxDetail
	if maxDetail <= 0 {
		maxDetail = 5
	}
	details := 0
	for _, elem := range list {
		if len(items) >= maxResults {
			break
		}
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		title := firstJSONString(m, cfg.TitlePath, "title", "name", "title_cn", "name_cn")
		content := firstJSONString(m, cfg.ContentPath, "content", "description", "desc", "summary", "text", "snippet")
		pageURL := firstJSONString(m, cfg.URLPath, "url", "link", "href", "page_url", "detail_url")
		if title == "" {
			title = firstJSONString(m, "title", "name")
		}
		rawTime := firstJSONValue(m, cfg.TimePath, "published_at", "publishedAt", "pubDate", "time", "created_at", "date")
		ts := int64(0)
		if rawTime != nil {
			ts = parseTimeValue(firstJSONString(m, cfg.TimePath, "published_at", "publishedAt", "pubDate", "time", "created_at", "date"))
		}
		// Some APIs put the quark link in a dedicated field.
		extraLink := firstJSONString(m, "share_url", "shareUrl", "quark_url", "quarkUrl")
		allText := strings.TrimSpace(title + " " + content + " " + extraLink)
		links := ExtractShareLinks(allText)
		if len(links) == 0 && extraLink != "" {
			if lk, ok := ParseShareLink(extraLink, ""); ok {
				links = []ExtractedLink{lk}
			}
		}
		if len(links) == 0 && cfg.FollowDetail && pageURL != "" && details < maxDetail && strings.HasPrefix(pageURL, "http") {
			details++
			dt, dc, dl := s.fetchDetailHTML(ctx, client, reqURL, pageURL, cfg.Headers, cfg.Proxy)
			if len(dl) > 0 {
				if dt != "" {
					title = dt
				}
				content = dc
				links = dl
			}
		}
		if len(links) == 0 {
			continue
		}
		if !queried && len(TokenizeQuery(opts.Query)) > 0 && !matchQuery(title+" "+content, opts.Query) {
			continue
		}
		title = TitleFromText(title, opts.Query)
		if title == "" {
			title = src.Name
		}
		external := firstJSONString(m, "id", "guid", "uuid")
		if external == "" {
			external = pageURL
		}
		if external == "" {
			external = "json:" + title
		}
		if ts == 0 {
			ts = now.Unix()
		}
		for _, lk := range links {
			if len(items) >= maxResults {
				break
			}
			items = append(items, store.ResourceItem{
				SourceID: src.ID, ExternalID: external, Title: title,
				Snippet: SnippetFromText(content), PageURL: pageURL,
				ShareURL: lk.ShareURL, ShareID: lk.ShareID, Passcode: lk.Passcode,
				PublishedAt: ts,
			})
		}
	}
	return Result{Items: items}, nil
}

func jsonAtPath(v any, path string) any {
	path = strings.Trim(strings.TrimSpace(path), ".")
	if path == "" {
		return v
	}
	cur := v
	for _, seg := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			cur = node[seg]
		case []any:
			if idx, err := strconv.Atoi(seg); err == nil && idx >= 0 && idx < len(node) {
				cur = node[idx]
			} else {
				return nil
			}
		default:
			return nil
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

func jsonFindList(root any, itemPath string) []any {
	if strings.TrimSpace(itemPath) != "" {
		if v, ok := jsonAtPath(root, itemPath).([]any); ok {
			return v
		}
		return nil
	}
	if arr, ok := root.([]any); ok {
		return arr
	}
	if m, ok := root.(map[string]any); ok {
		for _, k := range []string{"items", "data", "results", "list", "records"} {
			if arr, ok := m[k].([]any); ok {
				return arr
			}
			if sub, ok := m[k].(map[string]any); ok {
				for _, k2 := range []string{"items", "list", "records", "results"} {
					if arr, ok := sub[k2].([]any); ok {
						return arr
					}
				}
			}
		}
		return []any{m}
	}
	return nil
}

func firstJSONValue(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if v := jsonAtPath(m, k); v != nil {
			switch x := v.(type) {
			case string:
				if strings.TrimSpace(x) != "" {
					return x
				}
			default:
				return x
			}
		}
	}
	return nil
}

func firstJSONString(m map[string]any, keys ...string) string {
	v := firstJSONValue(m, keys...)
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func parseTimeValue(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if n > 1e12 {
			return n / 1000
		}
		return n
	}
	layouts := []string{
		time.RFC3339Nano, time.RFC3339, time.RFC1123Z, time.RFC1123,
		time.RFC822Z, time.RFC822, "Mon, 02 Jan 2006 15:04:05 -0700",
		"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02", "2006/01/02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Unix()
		}
	}
	return 0
}
