package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DoubanClient identifies titles via Douban (no API key required). Douban is
// queried before TMDB because it needs no key and matches Chinese titles and
// 又名 well.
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
	Type     string `json:"type"` // "movie" / "tv"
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

// Identify classifies a title and resolves the season episode count.
func (c *DoubanClient) Identify(ctx context.Context, title string, season int) (Info, error) {
	items, err := c.suggest(ctx, title)
	if err != nil {
		return Info{}, err
	}
	if len(items) == 0 {
		return Info{}, fmt.Errorf("豆瓣未找到：%s", title)
	}

	var (
		bestTV    *suggestItem
		bestMovie *suggestItem
	)
	for i := range items {
		it := &items[i]
		switch it.Type {
		case "tv":
			s := itemSeason(it)
			if bestTV == nil {
				bestTV = it
			}
			// Prefer the entry that matches the requested season exactly.
			if s == season && (bestTV == nil || itemSeason(bestTV) != season) {
				bestTV = it
			}
		case "movie":
			if bestMovie == nil {
				bestMovie = it
			}
		}
	}

	if bestTV != nil && (season > 0 || bestMovie == nil) {
		total := c.episodeCount(ctx, bestTV)
		if total <= 0 {
			return Info{}, fmt.Errorf("豆瓣未给出集数：%s", bestTV.Title)
		}
		return Info{
			Kind:          KindTV,
			Title:         cleanHTML(bestTV.Title),
			Season:        season,
			TotalEpisodes: total,
			Provider:      "douban",
		}, nil
	}
	if bestMovie != nil {
		return Info{
			Kind:     KindMovie,
			Title:    cleanHTML(bestMovie.Title),
			Provider: "douban",
		}, nil
	}
	if bestTV != nil {
		total := c.episodeCount(ctx, bestTV)
		if total > 0 {
			return Info{Kind: KindTV, Title: cleanHTML(bestTV.Title), Season: season, TotalEpisodes: total, Provider: "douban"}, nil
		}
	}
	return Info{}, fmt.Errorf("豆瓣结果无法分类：%s", title)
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
// falling back to the suggest item's episode hint.
func (c *DoubanClient) episodeCount(ctx context.Context, it *suggestItem) int {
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
	// Fallback: the suggest payload sometimes carries "共8集"/"更新至8集".
	if m := reEpisodeCnt.FindStringSubmatch(it.Episode); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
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
