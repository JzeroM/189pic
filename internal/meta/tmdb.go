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

// TMDBClient identifies titles via The Movie Database. When configured it is
// the preferred provider for episode counts.
type TMDBClient struct {
	base      string
	imageBase string
	hc        *http.Client
	key       string
	proxy     *url.URL
	language  string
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
		base:      "https://api.themoviedb.org/3",
		imageBase: "https://image.tmdb.org/t/p/",
		hc:        &http.Client{Timeout: 30 * time.Second, Transport: tr},
		key:       strings.TrimSpace(apiKey),
		proxy:     proxy,
		language:  "zh-CN",
	}
}

// SetLanguage sets the TMDB metadata language (default zh-CN).
func (c *TMDBClient) SetLanguage(lang string) {
	if lang = strings.TrimSpace(lang); lang != "" {
		c.language = lang
	}
}

func (c *TMDBClient) lang() string {
	if strings.TrimSpace(c.language) == "" {
		return "zh-CN"
	}
	return c.language
}

// SetBase overrides the base URL (tests).
func (c *TMDBClient) SetBase(base string) { c.base = strings.TrimRight(base, "/") }

// SetImageBase overrides the poster image base URL (tests).
func (c *TMDBClient) SetImageBase(base string) { c.imageBase = strings.TrimRight(base, "/") + "/" }

// ProxyURL returns the proxy the client dials through ("" = direct).
func (c *TMDBClient) ProxyURL() string {
	if c.proxy == nil {
		return ""
	}
	return c.proxy.String()
}

type tmdbResult struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	OriginalName  string  `json:"original_name"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title"`
	FirstAirDate  string  `json:"first_air_date"`
	ReleaseDate   string  `json:"release_date"`
	Overview      string  `json:"overview"`
	PosterPath    string  `json:"poster_path"`
	Popularity    float64 `json:"popularity"`
	VoteAverage   float64 `json:"vote_average"`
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

// Identify classifies a title/season/year and resolves the episode count.
// season > 0 (a series-like file) searches TV first, then movie; season == 0
// (a movie-like file) searches movie first, then TV. A TV hit with no episode
// count for the requested season is treated as a miss so the caller can try
// Douban.
func (c *TMDBClient) Identify(ctx context.Context, title string, season, year int) (Info, error) {
	if season > 0 {
		tv, err := c.searchTV(ctx, title, year)
		if err != nil {
			return Info{}, err
		}
		if res, ok := pickTV(tv, title, year); ok {
			total := c.seasonEpisodes(ctx, res.ID, season)
			if total <= 0 {
				return Info{}, fmt.Errorf("TMDB 未给出 S%02d 集数：%s", season, title)
			}
			return Info{
				Kind:          KindTV,
				Title:         displayTitle(res.Name, res.OriginalName, title),
				Season:        season,
				TotalEpisodes: total,
				Provider:      "tmdb",
			}, nil
		}
		// A TV-looking file without a TMDB TV match is treated as a miss so
		// the caller can ask Douban (and retry TMDB with Douban aliases).
		return Info{}, fmt.Errorf("TMDB 未找到剧集：%s", title)
	}

	// Movie-like file: try movie first, then TV as a fallback.
	mov, err := c.searchMovie(ctx, title, year)
	if err != nil {
		return Info{}, err
	}
	if res, ok := pickMovie(mov, title, year); ok {
		return Info{
			Kind:     KindMovie,
			Title:    displayTitle(res.Title, res.OriginalTitle, title),
			Provider: "tmdb",
		}, nil
	}
	tv, terr := c.searchTV(ctx, title, year)
	if terr != nil {
		return Info{}, terr
	}
	if res, ok := pickTV(tv, title, year); ok {
		total := c.seasonEpisodes(ctx, res.ID, 1)
		return Info{
			Kind:          KindTV,
			Title:         displayTitle(res.Name, res.OriginalName, title),
			Season:        season,
			TotalEpisodes: total,
			Provider:      "tmdb",
		}, nil
	}
	return Info{}, fmt.Errorf("TMDB 未找到：%s", title)
}

func displayTitle(primary, original, fallback string) string {
	if strings.TrimSpace(primary) != "" {
		return primary
	}
	if strings.TrimSpace(original) != "" {
		return original
	}
	return fallback
}

func (c *TMDBClient) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.getWithBase(ctx, c.base, path, q, out)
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

func (c *TMDBClient) searchTV(ctx context.Context, title string, year int) ([]tmdbResult, error) {
	q := url.Values{"query": {title}, "language": {c.lang()}}
	if year > 0 {
		q.Set("first_air_date_year", strconv.Itoa(year))
	}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var resp tmdbSearchResp
	if err := c.getWithBase(ctx, c.base, "/search/tv", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *TMDBClient) searchMovie(ctx context.Context, title string, year int) ([]tmdbResult, error) {
	q := url.Values{"query": {title}, "language": {c.lang()}}
	if year > 0 {
		q.Set("year", strconv.Itoa(year))
	}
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
	if err := c.getWithBase(ctx, c.base, path, q, &resp); err != nil {
		return 0
	}
	return len(resp.Episodes)
}

// pickResult chooses the best title+year match. It returns false when no
// result matches the title or when every title match has a known different
// year (avoids grabbing an arbitrary first search hit).
func pickResult(results []tmdbResult, names func(tmdbResult) []string, date func(tmdbResult) string, title string, year int) (tmdbResult, bool) {
	var best tmdbResult
	bestEff := -1
	bestPop := -1.0
	for _, r := range results {
		score := nameMatchScore(names(r), title)
		if score <= 0 {
			continue
		}
		y := yearFromText(date(r))
		eff := score
		if year > 0 {
			if y != 0 && y != year {
				continue
			}
			if y == year {
				eff += 10 // a matching year outranks an unknown-year candidate
			}
		}
		if eff > bestEff || (eff == bestEff && r.Popularity > bestPop) {
			best, bestEff, bestPop = r, eff, r.Popularity
		}
	}
	if bestEff < 0 {
		return tmdbResult{}, false
	}
	return best, true
}

func nameMatchScore(names []string, title string) int {
	q := normalizeTitle(title)
	if q == "" {
		return 0
	}
	best := 0
	for _, n := range names {
		nn := normalizeTitle(n)
		if nn == "" {
			continue
		}
		if nn == q {
			return 3
		}
		if strings.Contains(nn, q) || strings.Contains(q, nn) {
			if best < 2 {
				best = 2
			}
		}
	}
	return best
}

func pickTV(results []tmdbResult, title string, year int) (tmdbResult, bool) {
	return pickResult(results,
		func(r tmdbResult) []string { return []string{r.Name, r.OriginalName} },
		func(r tmdbResult) string { return r.FirstAirDate },
		title, year)
}

func pickMovie(results []tmdbResult, title string, year int) (tmdbResult, bool) {
	return pickResult(results,
		func(r tmdbResult) []string { return []string{r.Title, r.OriginalTitle} },
		func(r tmdbResult) string { return r.ReleaseDate },
		title, year)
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
