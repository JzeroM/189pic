package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TMDBClient identifies titles via The Movie Database. It is the fallback for
// titles Douban cannot resolve (needs an API key, free at themoviedb.org).
type TMDBClient struct {
	base  string
	hc    *http.Client
	key   string
	proxy *url.URL
}

// NewTMDBClient builds a client. proxyURL is optional:
// http://[user:pass@]host:port / https://… / socks5://… (empty = direct).
func NewTMDBClient(apiKey, proxyURL string) *TMDBClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	var proxy *url.URL
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil {
			proxy = u
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &TMDBClient{
		base:  "https://api.themoviedb.org/3",
		hc:    &http.Client{Timeout: 30 * time.Second, Transport: tr},
		key:   strings.TrimSpace(apiKey),
		proxy: proxy,
	}
}

// SetBase overrides the base URL (tests).
func (c *TMDBClient) SetBase(base string) { c.base = strings.TrimRight(base, "/") }

// ProxyURL returns the proxy the client dials through ("" = direct).
func (c *TMDBClient) ProxyURL() string {
	if c.proxy == nil {
		return ""
	}
	return c.proxy.String()
}

type tmdbResult struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	OriginalName  string `json:"original_name"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title"`
}

type tmdbSearchResp struct {
	Results []tmdbResult `json:"results"`
}

type tmdbSeasonResp struct {
	SeasonNumber int `json:"season_number"`
	Episodes     []struct {
		EpisodeNumber int `json:"episode_number"`
	} `json:"episodes"`
}

// Identify classifies a title and resolves the season episode count.
func (c *TMDBClient) Identify(ctx context.Context, title string, season int) (Info, error) {
	// TV first: a title with an explicit season is almost certainly a series.
	tv, err := c.searchTV(ctx, title)
	if err != nil {
		return Info{}, err
	}
	if len(tv) > 0 {
		id := pickTV(tv, title)
		total := c.seasonEpisodes(ctx, tv[id].ID, season)
		return Info{
			Kind:          KindTV,
			Title:         title,
			Season:        season,
			TotalEpisodes: total,
			Provider:      "tmdb",
		}, nil
	}
	mov, err := c.searchMovie(ctx, title)
	if err != nil {
		return Info{}, err
	}
	if len(mov) > 0 {
		return Info{Kind: KindMovie, Title: title, Provider: "tmdb"}, nil
	}
	return Info{}, fmt.Errorf("TMDB 未找到：%s", title)
}

func (c *TMDBClient) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.getWithBase(ctx, apiRoot(c.base), path, q, out)
}

// apiRoot strips a trailing "/3" so tests can point base at a fake server.
func apiRoot(base string) string {
	return strings.TrimSuffix(base, "/3")
}

func (c *TMDBClient) getWithBase(ctx context.Context, base, path string, q url.Values, out any) error {
	if q == nil {
		q = url.Values{}
	}
	u := base + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if strings.Count(c.key, ".") == 2 {
		req.Header.Set("Authorization", "Bearer "+c.key) // v4 token
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("TMDB HTTP %d: %.120s", resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}

func (c *TMDBClient) searchTV(ctx context.Context, title string) ([]tmdbResult, error) {
	q := url.Values{"query": {title}, "language": {"zh-CN"}}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var resp tmdbSearchResp
	if err := c.getWithBase(ctx, c.base, "/search/tv", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *TMDBClient) searchMovie(ctx context.Context, title string) ([]tmdbResult, error) {
	q := url.Values{"query": {title}, "language": {"zh-CN"}}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var resp tmdbSearchResp
	if err := c.getWithBase(ctx, c.base, "/search/movie", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *TMDBClient) seasonEpisodes(ctx context.Context, tvID, season int) int {
	if season <= 0 {
		season = 1
	}
	q := url.Values{"language": {"zh-CN"}}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var resp tmdbSeasonResp
	path := "/tv/" + strconv.Itoa(tvID) + "/season/" + strconv.Itoa(season)
	if err := c.getWithBase(ctx, apiRoot(c.base), path, q, &resp); err != nil {
		return 0
	}
	return len(resp.Episodes)
}

// pickTV chooses the search result whose name matches the query best
// (exact > contains > first).
func pickTV(results []tmdbResult, title string) int {
	low := strings.ToLower(strings.TrimSpace(title))
	best, bestScore := 0, -1
	for i, r := range results {
		score := 0
		for _, n := range []string{r.Name, r.OriginalName} {
			nl := strings.ToLower(n)
			switch {
			case nl == low:
				score = 3
			case nl != "" && (strings.Contains(nl, low) || strings.Contains(low, nl)):
				if score < 2 {
					score = 2
				}
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// BuildProxyURL assembles a proxy URL from the settings form fields
// (protocol/host/port/user/pass). Empty host returns "" (direct).
func BuildProxyURL(proto, host, port, user, pass string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", nil
	}
	switch strings.ToUpper(strings.TrimSpace(proto)) {
	case "HTTP", "HTTPS", "SOCKS5":
	default:
		return "", fmt.Errorf("不支持的代理协议: %s", proto)
	}
	scheme := strings.ToLower(strings.TrimSpace(proto))
	u := &url.URL{Scheme: scheme, Host: host}
	if p := strings.TrimSpace(port); p != "" {
		u.Host += ":" + p
	}
	if user != "" {
		if pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}
	return u.String(), nil
}
