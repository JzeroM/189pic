package meta

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// SearchResult is one TMDB search candidate for the share module UI.
type SearchResult struct {
	ID            int     `json:"id"`
	MediaType     string  `json:"mediaType"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"originalTitle"`
	Year          int     `json:"year"`
	Overview      string  `json:"overview"`
	PosterPath    string  `json:"posterPath"`
	Popularity    float64 `json:"popularity"`
	VoteAverage   float64 `json:"voteAverage"`
}

// Search queries TMDB for both TV series and movies and returns a combined
// list sorted by popularity. Year is optional (0 = any year).
func (c *TMDBClient) Search(ctx context.Context, query string, year int) ([]SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("搜索关键词不能为空")
	}
	tv, err := c.searchTV(ctx, query, year)
	if err != nil {
		return nil, err
	}
	mov, err := c.searchMovie(ctx, query, year)
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(tv)+len(mov))
	for _, r := range tv {
		out = append(out, SearchResult{
			ID: r.ID, MediaType: "tv",
			Title: displayTitle(r.Name, r.OriginalName, ""), OriginalTitle: r.OriginalName,
			Year: yearFromText(r.FirstAirDate), Overview: r.Overview, PosterPath: r.PosterPath,
			Popularity: r.Popularity, VoteAverage: r.VoteAverage,
		})
	}
	for _, r := range mov {
		out = append(out, SearchResult{
			ID: r.ID, MediaType: "movie",
			Title: displayTitle(r.Title, r.OriginalTitle, ""), OriginalTitle: r.OriginalTitle,
			Year: yearFromText(r.ReleaseDate), Overview: r.Overview, PosterPath: r.PosterPath,
			Popularity: r.Popularity, VoteAverage: r.VoteAverage,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Popularity > out[j].Popularity })
	return out, nil
}

// SeasonInfo is one season of a TMDB TV show.
type SeasonInfo struct {
	SeasonNumber int    `json:"seasonNumber"`
	Name         string `json:"name"`
	EpisodeCount int    `json:"episodeCount"`
	AirDate      string `json:"airDate"`
	PosterPath   string `json:"posterPath"`
}

// TVSeasons returns the season list of a TMDB TV show.
func (c *TMDBClient) TVSeasons(ctx context.Context, tvID int) ([]SeasonInfo, error) {
	if tvID <= 0 {
		return nil, errors.New("TMDB ID 无效")
	}
	q := url.Values{"language": {c.lang()}}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var resp struct {
		Seasons []struct {
			SeasonNumber int    `json:"season_number"`
			Name         string `json:"name"`
			EpisodeCount int    `json:"episode_count"`
			AirDate      string `json:"air_date"`
			PosterPath   string `json:"poster_path"`
		} `json:"seasons"`
	}
	if err := c.get(ctx, "/tv/"+strconv.Itoa(tvID), q, &resp); err != nil {
		return nil, err
	}
	out := make([]SeasonInfo, 0, len(resp.Seasons))
	for _, s := range resp.Seasons {
		out = append(out, SeasonInfo{s.SeasonNumber, s.Name, s.EpisodeCount, s.AirDate, s.PosterPath})
	}
	return out, nil
}

// Test verifies the API key and proxy connectivity with a lightweight search.
func (c *TMDBClient) Test(ctx context.Context) error {
	_, err := c.searchTV(ctx, "test", 0)
	return err
}

// Image fetches a TMDB poster image through the configured HTTP client/proxy.
func (c *TMDBClient) Image(ctx context.Context, size, posterPath string) ([]byte, string, error) {
	posterPath = strings.TrimSpace(posterPath)
	if !strings.HasPrefix(posterPath, "/") || strings.Contains(posterPath, "..") {
		return nil, "", errors.New("非法图片路径")
	}
	switch size {
	case "w92", "w154", "w185", "w342", "w500", "w780", "original":
	default:
		size = "w342"
	}
	u := c.imageBase + size + posterPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("TMDB 图片 HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, "", err
	}
	return b, resp.Header.Get("Content-Type"), nil
}
