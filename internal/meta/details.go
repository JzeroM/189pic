package meta

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Genre is a TMDB genre id/name pair.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Details is the rich TMDB metadata used by the emby organizer.
type Details struct {
	ID               int      `json:"id"`
	MediaType        string   `json:"mediaType"` // movie / tv
	Title            string   `json:"title"`
	OriginalTitle    string   `json:"originalTitle"`
	Year             int      `json:"year"`
	Overview         string   `json:"overview,omitempty"`
	PosterPath       string   `json:"posterPath,omitempty"`
	OriginalLanguage string   `json:"originalLanguage,omitempty"`
	OriginCountries  []string `json:"originCountries,omitempty"`
	Genres           []Genre  `json:"genres,omitempty"`
}

// SearchTyped queries TMDB, optionally restricted to movie or tv.
func (c *TMDBClient) SearchTyped(ctx context.Context, query string, year int, mediaType string) ([]SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("搜索关键词不能为空")
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	var tv, mov []tmdbResult
	var err error
	switch mediaType {
	case "", "all":
		tv, err = c.searchTV(ctx, query, year)
		if err != nil {
			return nil, err
		}
		mov, err = c.searchMovie(ctx, query, year)
		if err != nil {
			return nil, err
		}
	case "tv":
		tv, err = c.searchTV(ctx, query, year)
		if err != nil {
			return nil, err
		}
	case "movie":
		mov, err = c.searchMovie(ctx, query, year)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("TMDB 类型仅支持 movie / tv")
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

// Details fetches rich metadata for a TMDB movie or TV id.
func (c *TMDBClient) Details(ctx context.Context, mediaType string, id int) (Details, error) {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType != "movie" && mediaType != "tv" {
		return Details{}, errors.New("TMDB 类型仅支持 movie / tv")
	}
	if id <= 0 {
		return Details{}, errors.New("TMDB ID 无效")
	}
	q := url.Values{"language": {c.lang()}}
	if strings.Count(c.key, ".") != 2 {
		q.Set("api_key", c.key)
	}
	var raw struct {
		ID                  int      `json:"id"`
		Title               string   `json:"title"`
		Name                string   `json:"name"`
		OriginalTitle       string   `json:"original_title"`
		OriginalName        string   `json:"original_name"`
		ReleaseDate         string   `json:"release_date"`
		FirstAirDate        string   `json:"first_air_date"`
		Overview            string   `json:"overview"`
		PosterPath          string   `json:"poster_path"`
		OriginalLanguage    string   `json:"original_language"`
		OriginCountry       []string `json:"origin_country"`
		ProductionCountries []struct {
			ISO string `json:"iso_3166_1"`
		} `json:"production_countries"`
		Genres []Genre `json:"genres"`
	}
	if err := c.get(ctx, "/"+mediaType+"/"+strconv.Itoa(id), q, &raw); err != nil {
		return Details{}, err
	}
	title := raw.Title
	if mediaType == "tv" {
		title = raw.Name
	}
	if strings.TrimSpace(title) == "" {
		return Details{}, fmt.Errorf("TMDB 返回空标题")
	}
	orig := raw.OriginalTitle
	if mediaType == "tv" {
		orig = raw.OriginalName
	}
	date := raw.ReleaseDate
	if mediaType == "tv" {
		date = raw.FirstAirDate
	}
	countrySet := map[string]bool{}
	countries := []string{}
	addCountry := func(code string) {
		code = strings.ToUpper(strings.TrimSpace(code))
		if code != "" && !countrySet[code] {
			countrySet[code] = true
			countries = append(countries, code)
		}
	}
	for _, code := range raw.OriginCountry {
		addCountry(code)
	}
	for _, pc := range raw.ProductionCountries {
		addCountry(pc.ISO)
	}
	return Details{
		ID: raw.ID, MediaType: mediaType,
		Title: title, OriginalTitle: orig, Year: yearFromText(date),
		Overview: raw.Overview, PosterPath: raw.PosterPath,
		OriginalLanguage: raw.OriginalLanguage, OriginCountries: countries, Genres: raw.Genres,
	}, nil
}
