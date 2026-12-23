package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DoubanClient identifies titles via Douban (no API key required). It is the
// fallback provider and supplies alternate titles (sub_title/original name)
// that can be used to retry TMDB.
type DoubanClient struct {
	base string
	hc   *http.Client
	// cookie is optional; some environments rate-limit anonymous suggest.
	cookie string
}

func NewDoubanClient(cookie string) *DoubanClient {
	return &DoubanClient{
		base:   "https://movie.douban.com",
		hc:     &http.Client{Timeout: 30 * time.Second},
		cookie: strings.TrimSpace(cookie),
	}
}

// SetBase overrides the base URL (tests).
func (c *DoubanClient) SetBase(base string) { c.base = strings.TrimRight(base, "/") }

type suggestItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	SubTitle string `json:"sub_title"`
	Type     string `json:"type"` // "movie" / "tv" (TV entries now often say "movie")
	Year     string `json:"year"`
	Episode  string `json:"episode"`
	URL      string `json:"url"`
}

var (
	reStripSpan  = regexp.MustCompile(`<[^>]+>`)
	reSeasonWord = regexp.MustCompile(`(?i)第\s*([0-9一二三四五六七八九十]+)\s*季|season\s*(\d+)`)
	reEpisodeCnt = regexp.MustCompile(`(?:共|更新至)?\s*(\d+)\s*集`)
	reDoubanCnt  = regexp.MustCompile(`集数:</span>\s*(\d+)`)
)

type doubanCand struct {
	it    *suggestItem
	score int
}

func bestCand(cands []doubanCand) doubanCand {
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	return cands[0]
}

// Identify classifies a title/season/year and resolves the episode count.
// Douban's suggest API has no year parameter, so candidates are filtered
// locally by their year field.
func (c *DoubanClient) Identify(ctx context.Context, title string, season, year int) (Info, error) {
	items, err := c.suggest(ctx, title)
	if err != nil {
		return Info{}, err
	}
	if len(items) == 0 {
		return Info{}, fmt.Errorf("豆瓣未找到：%s", title)
	}

	var cands []doubanCand
	for i := range items {
		it := &items[i]
		score := doubanTitleScore(it, title)
		if score <= 0 {
			continue
		}
		cands = append(cands, doubanCand{it: it, score: score})
	}
	if len(cands) == 0 {
		return Info{}, fmt.Errorf("豆瓣未找到匹配标题：%s", title)
	}

	if year > 0 {
		var exact, unknown []doubanCand
		for _, cnd := range cands {
			y := itemYear(cnd.it)
			switch {
			case y == year:
				exact = append(exact, cnd)
			case y == 0:
				unknown = append(unknown, cnd)
			}
		}
		if len(exact) > 0 {
			cands = exact
		} else if len(unknown) > 0 {
			cands = unknown
		} else {
			return Info{}, fmt.Errorf("豆瓣结果年份不匹配：%s（%d）", title, year)
		}
	}

	var series, movies []doubanCand
	for _, cnd := range cands {
		if looksLikeSeries(cnd.it) {
			series = append(series, cnd)
		} else {
			movies = append(movies, cnd)
		}
	}

	if season > 0 {
		if len(series) > 0 {
			var exactSeason, noSeason []doubanCand
			for _, cnd := range series {
				switch s := itemSeason(cnd.it); {
				case s == season:
					exactSeason = append(exactSeason, cnd)
				case s == 0:
					noSeason = append(noSeason, cnd)
				}
			}
			ordered := append(exactSeason, noSeason...)
			if len(ordered) == 0 {
				return Info{}, fmt.Errorf("豆瓣未找到匹配季：%s S%02d", title, season)
			}
			sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].score > ordered[j].score })
			for _, cnd := range ordered {
				if total := c.episodeCount(ctx, cnd.it); total > 0 {
					return doubanTVInfo(cnd.it, season, total), nil
				}
			}
			return Info{}, fmt.Errorf("豆瓣未给出集数：%s", ordered[0].it.Title)
		}
		if len(movies) > 0 {
			return doubanMovieInfo(bestCand(movies).it), nil
		}
		return Info{}, fmt.Errorf("豆瓣结果无法分类：%s", title)
	}

	// season == 0: movie-like file, prefer a movie entry.
	if len(movies) > 0 {
		return doubanMovieInfo(bestCand(movies).it), nil
	}
	if len(series) > 0 {
		ordered := append([]doubanCand(nil), series...)
		sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].score > ordered[j].score })
		for _, cnd := range ordered {
			if total := c.episodeCount(ctx, cnd.it); total > 0 {
				return doubanTVInfo(cnd.it, season, total), nil
			}
		}
		return Info{}, fmt.Errorf("豆瓣未给出集数：%s", ordered[0].it.Title)
	}
	return Info{}, fmt.Errorf("豆瓣结果无法分类：%s", title)
}

func doubanTVInfo(it *suggestItem, season, total int) Info {
	return Info{
		Kind:          KindTV,
		Title:         cleanHTML(it.Title),
		Season:        season,
		TotalEpisodes: total,
		Provider:      "douban",
		Aliases:       ExtractAliases(it.Title, it.SubTitle),
	}
}

func doubanMovieInfo(it *suggestItem) Info {
	return Info{
		Kind:     KindMovie,
		Title:    cleanHTML(it.Title),
		Provider: "douban",
		Aliases:  ExtractAliases(it.Title, it.SubTitle),
	}
}

// looksLikeSeries works around Douban's suggest type field marking TV entries
// as "movie": a season marker or a non-empty episode count also signals TV.
func looksLikeSeries(it *suggestItem) bool {
	if strings.EqualFold(strings.TrimSpace(it.Type), "tv") {
		return true
	}
	if itemSeason(it) > 0 {
		return true
	}
	if strings.TrimSpace(it.Episode) != "" {
		return true
	}
	return false
}

func doubanTitleScore(it *suggestItem, query string) int {
	q := normalizeTitle(cleanAliasSource(query))
	if q == "" {
		q = normalizeTitle(query)
	}
	if q == "" {
		return 0
	}
	names := []string{
		cleanAliasSource(it.Title),
		cleanAliasSource(it.SubTitle),
		cleanHTML(it.Title),
		cleanHTML(it.SubTitle),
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

func itemYear(it *suggestItem) int {
	return yearFromText(it.Year)
}

func itemEpisodeField(it *suggestItem) int {
	s := strings.TrimSpace(it.Episode)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	if m := reEpisodeCnt.FindStringSubmatch(s); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func (c *DoubanClient) suggest(ctx context.Context, title string) ([]suggestItem, error) {
	u := c.base + "/j/subject_suggest?q=" + url.QueryEscape(title)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", c.base+"/")
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("豆瓣搜索 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var items []suggestItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("豆瓣搜索响应解析失败: %w", err)
	}
	return items, nil
}

// episodeCount resolves a TV subject's episode count from its detail page,
// falling back to the suggest item's episode hint (plain number or "共N集").
func (c *DoubanClient) episodeCount(ctx context.Context, it *suggestItem) int {
	if strings.TrimSpace(it.ID) != "" {
		subjectURL := c.base + "/subject/" + it.ID + "/"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, subjectURL, nil)
		if err == nil {
			req.Header.Set("User-Agent", userAgent)
			req.Header.Set("Referer", c.base+"/")
			if c.cookie != "" {
				req.Header.Set("Cookie", c.cookie)
			}
			if resp, err := c.hc.Do(req); err == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					if m := reDoubanCnt.FindStringSubmatch(string(body)); m != nil {
						if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
							return n
						}
					}
				}
			}
		}
	}
	if n := itemEpisodeField(it); n > 0 {
		return n
	}
	return 0
}

// itemSeason extracts the season a suggest entry belongs to (0 when the entry
// carries no season marker).
func itemSeason(it *suggestItem) int {
	for _, s := range []string{it.Title, it.SubTitle} {
		if m := reSeasonWord.FindStringSubmatch(s); m != nil {
			if m[1] != "" {
				return cnNumber(m[1])
			}
			if n, err := strconv.Atoi(m[2]); err == nil {
				return n
			}
		}
	}
	return 0
}

func cleanHTML(s string) string {
	return strings.Join(strings.Fields(reStripSpan.ReplaceAllString(s, "")), " ")
}

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
