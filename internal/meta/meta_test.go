package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestParseFilename(t *testing.T) {
	cases := []struct {
		name    string
		title   string
		season  int
		episode int
		year    int
	}{
		{"怪奇物语.S01E08.2160p.WEB-DL.DTS-HD.MA.7.1.DV.HDR.H.265.libitv.mkv", "怪奇物语", 1, 8, 0},
		{"怪奇物语.S04E09.1080p.mkv", "怪奇物语", 4, 9, 0},
		{"Stranger.Things.S01E08.1080p.WEBRip.x265.mkv", "Stranger Things", 1, 8, 0},
		{"深海异兽.2020.libitv.mkv", "深海异兽", 0, 0, 2020},
		{"The.Matrix.1999.2160p.BluRay.x265.mkv", "The Matrix", 0, 0, 1999},
		{"[Fansub] 进击的巨人 第1季第8集 1080p.mkv", "进击的巨人", 1, 8, 0},
		{"某动画 第12集.mkv", "某动画", 1, 12, 0},
		{"Show.1x08.mkv", "Show", 1, 8, 0},
		{"陈情令.E12.1080p.mkv", "陈情令", 1, 12, 0},
	}
	for _, c := range cases {
		p := ParseFilename(c.name)
		if p.Title != c.title || p.Season != c.season || p.Episode != c.episode || p.Year != c.year {
			t.Errorf("%s → %+v, want title=%q S%dE%d year=%d", c.name, p, c.title, c.season, c.episode, c.year)
		}
	}
}

func TestParseFilenameAlias(t *testing.T) {
	p := ParseFilename("怪奇物语（又名：Stranger Things）.S01E08.mkv")
	if p.Title != "怪奇物语" {
		t.Fatalf("title = %q", p.Title)
	}
	found := false
	for _, a := range p.TitleCandidates() {
		if strings.Contains(a, "Stranger Things") {
			found = true
		}
	}
	if !found {
		t.Fatalf("alias missing: %v", p.TitleCandidates())
	}
}

func TestParseFilenameNoiseTitle(t *testing.T) {
	p := ParseFilename("The.Matrix.1999.2160p.BluRay.x265.10bit.mkv")
	if p.Title != "The Matrix" {
		t.Fatalf("title = %q", p.Title)
	}
	if p.Year != 1999 {
		t.Fatalf("year = %d", p.Year)
	}
}

func TestCNNumber(t *testing.T) {
	for in, want := range map[string]int{"8": 8, "一": 1, "十": 10, "十二": 12, "二十三": 23} {
		if got := cnNumber(in); got != want {
			t.Errorf("cnNumber(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestPathYearPrecedence(t *testing.T) {
	cases := []struct {
		root, relDir, name string
		wantYear           int
	}{
		{"/夸克/剧集", "2020/怪奇物语 (2016)/Season 01", "怪奇物语.S01E01.2018.mkv", 2016},
		{"/夸克/2024/某剧", "Season 01", "某剧.S01E01.mkv", 2024},
		{"/夸克/剧集", "某剧/Season 01", "某剧.S01E01.2018.mkv", 2018},
		{"/夸克/剧集", "某剧/Season 01", "某剧.S01E01.mkv", 0},
		{"/夸克/剧集", "某剧 (2016)/Season 01", "某剧.S01E01.mkv", 2016},
	}
	for _, c := range cases {
		p := ParseFilenameInPath(c.root, c.relDir, c.name)
		if p.Year != c.wantYear {
			t.Errorf("%s/%s/%s → year %d, want %d", c.root, c.relDir, c.name, p.Year, c.wantYear)
		}
	}
	p := ParsePath("/夸克/剧集", "怪奇物语 (2016)/Season 01/怪奇物语.S01E08.2018.mkv")
	if p.Title != "怪奇物语" || p.Season != 1 || p.Episode != 8 || p.Year != 2016 {
		t.Fatalf("ParsePath = %+v", p)
	}
}

func TestExtractAliases(t *testing.T) {
	aliases := ExtractAliases("复仇者联盟5", "Avengers: Doomsday")
	if !containsFold(aliases, "Avengers: Doomsday") {
		t.Fatalf("aliases = %v, want English subtitle", aliases)
	}
	aliases = ExtractAliases("复仇者联盟5 Avengers: Doomsday (2026)", "")
	if !containsFold(aliases, "Avengers: Doomsday") {
		t.Fatalf("aliases = %v, want extracted English name", aliases)
	}
	for _, a := range aliases {
		if strings.Contains(a, "2026") {
			t.Fatalf("year leaked into alias: %v", aliases)
		}
	}
	aliases = ExtractAliases("怪奇物语 第一季", "Stranger Things")
	if !containsFold(aliases, "Stranger Things") || !containsFold(aliases, "怪奇物语") {
		t.Fatalf("aliases = %v", aliases)
	}
	for _, a := range aliases {
		if strings.Contains(a, "第一季") {
			t.Fatalf("season leaked into alias: %v", aliases)
		}
	}
	aliases = ExtractAliases("某剧（又名：Another Name）", "")
	if !containsFold(aliases, "Another Name") {
		t.Fatalf("别名 not extracted: %v", aliases)
	}
}

func containsFold(list []string, want string) bool {
	w := strings.ToLower(strings.TrimSpace(want))
	for _, s := range list {
		if strings.ToLower(strings.TrimSpace(s)) == w {
			return true
		}
	}
	return false
}

// --- Douban ---

type doubanFake struct {
	mu      sync.Mutex
	items   map[string][]map[string]any
	details map[string]string
	queries []string
	srv     *httptest.Server
}

func newDoubanFake(t *testing.T, items map[string][]map[string]any, details map[string]string) *doubanFake {
	t.Helper()
	f := &doubanFake{items: items, details: details}
	mux := http.NewServeMux()
	mux.HandleFunc("/j/subject_suggest", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		f.mu.Lock()
		f.queries = append(f.queries, q)
		list := f.items[q]
		f.mu.Unlock()
		if list == nil {
			list = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("/subject/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/subject/"), "/")
		f.mu.Lock()
		html, ok := f.details[id]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(html))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *doubanFake) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

func TestDoubanIdentifyTVWithMovieTypeAndEpisodeField(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"怪奇物语": {
			{"id": "1", "title": "怪奇物语 第一季", "sub_title": "Stranger Things", "type": "movie", "year": "2016", "episode": "8"},
			{"id": "2", "title": "怪奇物语 第二季", "sub_title": "Stranger Things", "type": "movie", "year": "2017", "episode": "9"},
		},
	}, nil)
	c := NewDoubanClient("")
	c.SetBase(d.srv.URL)
	info, err := c.Identify(context.Background(), "怪奇物语", 1, 2016)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindTV || info.TotalEpisodes != 8 || info.Season != 1 || info.Provider != "douban" {
		t.Fatalf("info = %+v", info)
	}
	if !containsFold(info.Aliases, "Stranger Things") {
		t.Fatalf("aliases = %v", info.Aliases)
	}
	info, err = c.Identify(context.Background(), "怪奇物语", 2, 2017)
	if err != nil || info.TotalEpisodes != 9 || info.Season != 2 {
		t.Fatalf("season2 = %+v %v", info, err)
	}
	// 请求没有的季号不能退而取别的季。
	if _, err := c.Identify(context.Background(), "怪奇物语", 3, 2016); err == nil {
		t.Fatal("requesting a missing season must not fall back to another season")
	}
}

func TestDoubanYearFilterAndCacheKeyByYear(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"三体": {
			{"id": "1", "title": "三体", "sub_title": "三体", "type": "movie", "year": "2023", "episode": "30"},
			{"id": "2", "title": "三体", "sub_title": "三体", "type": "movie", "year": "2022", "episode": "15"},
		},
	}, nil)
	c := NewDoubanClient("")
	c.SetBase(d.srv.URL)

	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	info, err := id.Identify(context.Background(), "三体", 1, 2023)
	if err != nil || info.TotalEpisodes != 30 {
		t.Fatalf("2023 = %+v %v", info, err)
	}
	// 缓存键按年份隔离：同标题同季不同年份必须重新查询并得到不同集数。
	info, err = id.Identify(context.Background(), "三体", 1, 2022)
	if err != nil || info.TotalEpisodes != 15 {
		t.Fatalf("2022 = %+v %v", info, err)
	}
	if _, err := c.Identify(context.Background(), "三体", 1, 2024); err == nil {
		t.Fatal("year with no matching Douban candidate must error")
	}
}

func TestDoubanEpisodeDetailOverridesSuggestField(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"某剧": {{"id": "42", "title": "某剧", "type": "movie", "year": "2020", "episode": "8"}},
	}, map[string]string{"42": `<div>集数:</span> 10</div>`})
	c := NewDoubanClient("")
	c.SetBase(d.srv.URL)
	info, err := c.Identify(context.Background(), "某剧", 1, 2020)
	if err != nil || info.TotalEpisodes != 10 {
		t.Fatalf("detail page count should win: %+v %v", info, err)
	}
}

func TestDoubanIdentifyMovieAndTitleMismatch(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"深海异兽": {{"id": "3", "title": "深海异兽", "sub_title": "Underwater", "type": "movie", "year": "2020", "episode": ""}},
		"别的":   {{"id": "4", "title": "完全无关", "type": "movie", "year": "2021"}},
	}, nil)
	c := NewDoubanClient("")
	c.SetBase(d.srv.URL)
	info, err := c.Identify(context.Background(), "深海异兽", 0, 2020)
	if err != nil || info.Kind != KindMovie || info.Provider != "douban" {
		t.Fatalf("movie = %+v %v", info, err)
	}
	if _, err := c.Identify(context.Background(), "别的", 0, 0); err == nil {
		t.Fatal("unmatched title must error")
	}
}

// --- TMDB ---

type tmdbFake struct {
	mu            sync.Mutex
	tv            []map[string]any
	movies        []map[string]any
	seasons       map[string]int
	tvQueries     []url.Values
	movieQueries  []url.Values
	seasonQueries []string
	srv           *httptest.Server
}

func newTMDBFake(t *testing.T, tv, movies []map[string]any, seasons map[string]int) *tmdbFake {
	t.Helper()
	f := &tmdbFake{tv: tv, movies: movies, seasons: seasons}
	mux := http.NewServeMux()
	mux.HandleFunc("/search/tv", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.tvQueries = append(f.tvQueries, q)
		results := f.tv
		f.mu.Unlock()
		if y := q.Get("first_air_date_year"); y != "" {
			results = filterTMDBYear(results, "first_air_date", y)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	mux.HandleFunc("/search/movie", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.movieQueries = append(f.movieQueries, q)
		results := f.movies
		f.mu.Unlock()
		if y := q.Get("year"); y != "" {
			results = filterTMDBYear(results, "release_date", y)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	mux.HandleFunc("/tv/", func(w http.ResponseWriter, r *http.Request) {
		// /tv/{id}/season/{season}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) != 4 || parts[2] != "season" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key := parts[1] + "|" + parts[3]
		f.mu.Lock()
		f.seasonQueries = append(f.seasonQueries, key)
		n := f.seasons[key]
		f.mu.Unlock()
		eps := make([]map[string]any, 0, n)
		for i := 1; i <= n; i++ {
			eps = append(eps, map[string]any{"episode_number": i})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"season_number": 1, "episodes": eps})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func filterTMDBYear(results []map[string]any, field, year string) []map[string]any {
	var out []map[string]any
	for _, r := range results {
		date, _ := r[field].(string)
		if strings.HasPrefix(date, year) {
			out = append(out, r)
		}
	}
	return out
}

func TestTMDBIdentifyTVUsesYearParam(t *testing.T) {
	f := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "怪奇物语", "original_name": "Stranger Things", "first_air_date": "2016-07-15", "popularity": 10},
		{"id": 2, "name": "怪奇物语", "original_name": "Stranger Things", "first_air_date": "2026-01-01", "popularity": 1},
	}, nil, map[string]int{"1|1": 8, "2|1": 3})
	c := NewTMDBClient("k", "")
	c.SetBase(f.srv.URL)
	info, err := c.Identify(context.Background(), "怪奇物语", 1, 2016)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindTV || info.TotalEpisodes != 8 || info.Provider != "tmdb" {
		t.Fatalf("info = %+v", info)
	}
	f.mu.Lock()
	gotTVYear := ""
	if len(f.tvQueries) > 0 {
		gotTVYear = f.tvQueries[0].Get("first_air_date_year")
	}
	f.mu.Unlock()
	if gotTVYear != "2016" {
		t.Fatalf("tv query first_air_date_year = %q, want 2016", gotTVYear)
	}
}

func TestTMDBPickTVYearAndStrictTitle(t *testing.T) {
	f := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "怪奇物语", "first_air_date": "2016-07-15"},
		{"id": 2, "name": "完全无关", "first_air_date": "2016-01-01"},
	}, nil, map[string]int{"1|1": 8})
	c := NewTMDBClient("k", "")
	c.SetBase(f.srv.URL)
	if _, err := c.Identify(context.Background(), "查无此剧", 1, 0); err == nil {
		t.Fatal("no title match must not return the first search hit")
	}
	// 年份明确不符的候选不能选中。
	if _, err := c.Identify(context.Background(), "怪奇物语", 1, 2019); err == nil {
		t.Fatal("known different year must not match")
	}
}

func TestTMDBSameTitleDifferentYears(t *testing.T) {
	f := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "三体", "original_name": "Three-Body", "first_air_date": "2023-01-15"},
		{"id": 2, "name": "三体", "original_name": "Three-Body", "first_air_date": "2022-12-10"},
	}, nil, map[string]int{"1|1": 30, "2|1": 15})
	c := NewTMDBClient("k", "")
	c.SetBase(f.srv.URL)
	for _, tc := range []struct {
		year, want int
	}{{2023, 30}, {2022, 15}} {
		info, err := c.Identify(context.Background(), "三体", 1, tc.year)
		if err != nil || info.TotalEpisodes != tc.want {
			t.Fatalf("year %d: %+v %v", tc.year, info, err)
		}
	}

	// Local year filter must also work if a server returns both years despite
	// the year query parameter.
	both := []tmdbResult{
		{ID: 1, Name: "三体", FirstAirDate: "2023-01-15"},
		{ID: 2, Name: "三体", FirstAirDate: "2022-12-10"},
	}
	if r, ok := pickTV(both, "三体", 2023); !ok || r.ID != 1 {
		t.Fatalf("pickTV year 2023 = %+v %v", r, ok)
	}
	if _, ok := pickTV(both, "三体", 2024); ok {
		t.Fatal("pickTV must reject candidates whose known year differs")
	}
}

func TestTMDBMovieYearAndPriority(t *testing.T) {
	f := newTMDBFake(t,
		[]map[string]any{{"id": 9, "name": "黑客帝国", "original_name": "The Matrix", "first_air_date": "1999-01-01"}},
		[]map[string]any{
			{"id": 603, "title": "黑客帝国", "original_title": "The Matrix", "release_date": "1999-03-31"},
			{"id": 604, "title": "黑客帝国", "original_title": "The Matrix", "release_date": "2021-12-22"},
		}, map[string]int{"9|1": 5})
	c := NewTMDBClient("k", "")
	c.SetBase(f.srv.URL)
	info, err := c.Identify(context.Background(), "黑客帝国", 0, 1999)
	if err != nil || info.Kind != KindMovie {
		t.Fatalf("movie = %+v %v", info, err)
	}
	f.mu.Lock()
	gotMovieYear := ""
	if len(f.movieQueries) > 0 {
		gotMovieYear = f.movieQueries[0].Get("year")
	}
	f.mu.Unlock()
	if gotMovieYear != "1999" {
		t.Fatalf("movie query year = %q, want 1999", gotMovieYear)
	}
	// season > 0 优先 TV，season == 0 优先电影。
	if info, err := c.Identify(context.Background(), "黑客帝国", 1, 1999); err != nil || info.Kind != KindTV {
		t.Fatalf("season>0 should prefer TV: %+v %v", info, err)
	}
}

func TestTMDBZeroEpisodesIsMiss(t *testing.T) {
	f := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "某剧", "first_air_date": "2020-01-01"},
	}, nil, map[string]int{})
	c := NewTMDBClient("k", "")
	c.SetBase(f.srv.URL)
	if _, err := c.Identify(context.Background(), "某剧", 1, 2020); err == nil {
		t.Fatal("zero episodes for the requested season must be treated as a miss")
	}
	// A TV-looking file must not be answered by a same-name movie hit alone.
	f2 := newTMDBFake(t, nil, []map[string]any{
		{"id": 2, "title": "某剧", "release_date": "2020-01-01"},
	}, nil)
	c2 := NewTMDBClient("k", "")
	c2.SetBase(f2.srv.URL)
	if _, err := c2.Identify(context.Background(), "某剧", 1, 2020); err == nil {
		t.Fatal("season>0 with only a movie hit must be a miss, not immediate movie deletion")
	}
}

// --- Identifier orchestration ---

func TestIdentifyTMDBCFirstWhenConfigured(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"怪奇物语": {{"id": "1", "title": "怪奇物语 第一季", "sub_title": "Stranger Things", "type": "tv", "year": "2016", "episode": "99"}},
	}, nil)
	tmdb := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "怪奇物语", "first_air_date": "2016-07-15"},
	}, nil, map[string]int{"1|1": 8})
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.srv.URL)

	info, err := id.Identify(context.Background(), "怪奇物语", 1, 2016)
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "tmdb" || info.TotalEpisodes != 8 {
		t.Fatalf("TMDB must win when configured and found: %+v", info)
	}
	if d.queryCount() != 0 {
		t.Fatalf("Douban should not be queried when TMDB answered (queries=%d)", d.queryCount())
	}
}

func TestIdentifyTMDBMissThenDoubanAliasRetry(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"某剧": {{"id": "7", "title": "某剧 第一季", "sub_title": "Stranger Things", "type": "movie", "year": "2016", "episode": "99"}},
	}, nil)
	tmdb := newTMDBFake(t, []map[string]any{
		{"id": 1, "name": "Stranger Things", "original_name": "Stranger Things", "first_air_date": "2016-07-15"},
	}, nil, map[string]int{"1|1": 8})
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.srv.URL)

	info, err := id.Identify(context.Background(), "某剧", 1, 2016)
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "tmdb" || info.TotalEpisodes != 8 {
		t.Fatalf("alias retry must return TMDB count: %+v", info)
	}
	tmdb.mu.Lock()
	tvQueries := append([]url.Values(nil), tmdb.tvQueries...)
	tmdb.mu.Unlock()
	if len(tvQueries) < 2 || tvQueries[1].Get("query") != "Stranger Things" {
		t.Fatalf("TV queries = %v, want retry with alias", tvQueries)
	}
}

func TestIdentifyAliasRetryFailsFallsBackDouban(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"某剧": {{"id": "7", "title": "某剧 第一季", "sub_title": "Only On Douban", "type": "movie", "year": "2016", "episode": "12"}},
	}, nil)
	tmdb := newTMDBFake(t, nil, nil, nil)
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.srv.URL)

	info, err := id.Identify(context.Background(), "某剧", 1, 2016)
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "douban" || info.TotalEpisodes != 12 {
		t.Fatalf("must fall back to Douban count: %+v", info)
	}
}

func TestIdentifyNoTMDBUsesDouban(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"怪奇物语": {{"id": "1", "title": "怪奇物语 第一季", "sub_title": "Stranger Things", "type": "tv", "year": "2016", "episode": "8"}},
	}, nil)
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	info, err := id.Identify(context.Background(), "怪奇物语", 1, 2016)
	if err != nil || info.Provider != "douban" || info.TotalEpisodes != 8 {
		t.Fatalf("douban-only = %+v %v", info, err)
	}
}

func TestIdentifyAllFail(t *testing.T) {
	d := newDoubanFake(t, nil, nil)
	tmdb := newTMDBFake(t, nil, nil, nil)
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.srv.URL)
	if _, err := id.Identify(context.Background(), "无名", 1, 0); err == nil {
		t.Fatal("expected error when neither provider resolves the title")
	}
}

func TestIdentifyCacheHit(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"怪奇物语": {{"id": "1", "title": "怪奇物语 第一季", "type": "tv", "year": "2016", "episode": "8"}},
	}, nil)
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	if _, err := id.Identify(context.Background(), "怪奇物语", 1, 2016); err != nil {
		t.Fatal(err)
	}
	// 关掉服务后仍应命中缓存。
	d.srv.Close()
	info, err := id.Identify(context.Background(), "怪奇物语", 1, 2016)
	if err != nil || info.TotalEpisodes != 8 {
		t.Fatalf("cache miss: %+v %v", info, err)
	}
}

func TestIdentifyProviderCacheSeparationAndAliasPersistence(t *testing.T) {
	d := newDoubanFake(t, map[string][]map[string]any{
		"某剧": {{"id": "7", "title": "某剧 第一季", "sub_title": "Stranger Things", "type": "movie", "year": "2016", "episode": "99"}},
	}, nil)
	tmdb := newTMDBFake(t, nil, nil, map[string]int{})
	id := NewIdentifier(Options{})
	id.douban.SetBase(d.srv.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.srv.URL)

	// 第一轮：TMDB 尚未有该剧，豆瓣兜底并缓存（含别名）。
	info, err := id.Identify(context.Background(), "某剧", 1, 2016)
	if err != nil || info.Provider != "douban" || info.TotalEpisodes != 99 {
		t.Fatalf("first round = %+v %v", info, err)
	}
	dq1 := d.queryCount()

	// 第二轮：TMDB 的别名条目上线；豆瓣应来自缓存，但别名仍能重查 TMDB 并胜出。
	tmdb.mu.Lock()
	tmdb.tv = []map[string]any{{"id": 1, "name": "Stranger Things", "original_name": "Stranger Things", "first_air_date": "2016-07-15"}}
	tmdb.seasons["1|1"] = 8
	tmdb.mu.Unlock()
	info, err = id.Identify(context.Background(), "某剧", 1, 2016)
	if err != nil || info.Provider != "tmdb" || info.TotalEpisodes != 8 {
		t.Fatalf("second round = %+v %v", info, err)
	}
	if d.queryCount() != dq1 {
		t.Fatalf("Douban result should come from cache, queries %d → %d", dq1, d.queryCount())
	}
}

// --- proxy ---

func TestBuildProxyURL(t *testing.T) {
	cases := []struct{ proto, host, port, user, pass, want string }{
		{"HTTP", "127.0.0.1", "7890", "", "", "http://127.0.0.1:7890"},
		{"HTTPS", "proxy.example.com", "443", "", "", "https://proxy.example.com:443"},
		{"SOCKS5", "127.0.0.1", "1080", "u", "p", "socks5://u:p@127.0.0.1:1080"},
		{"HTTP", "", "", "", "", ""},
	}
	for _, c := range cases {
		got, err := BuildProxyURL(c.proto, c.host, c.port, c.user, c.pass)
		if err != nil && c.want != "" {
			t.Fatalf("%+v: %v", c, err)
		}
		if got != c.want {
			t.Errorf("BuildProxyURL(%+v) = %q, want %q", c, got, c.want)
		}
	}
	if _, err := BuildProxyURL("FTP", "h", "1", "", ""); err == nil {
		t.Fatal("unsupported protocol must error")
	}
}

func TestTMDBClientUsesProxy(t *testing.T) {
	c := NewTMDBClient("k", "http://127.0.0.1:7890")
	if got := c.ProxyURL(); got != "http://127.0.0.1:7890" {
		t.Fatalf("proxy = %q", got)
	}
	c2 := NewTMDBClient("k", "")
	if got := c2.ProxyURL(); got != "" {
		t.Fatalf("direct client should have no proxy, got %q", got)
	}
}

func TestTMDBThroughProxy(t *testing.T) {
	var seen string
	api := newTMDBFake(t, []map[string]any{
		{"id": 66732, "name": "怪奇物语", "original_name": "Stranger Things", "first_air_date": "2016-07-15"},
	}, nil, map[string]int{"66732|1": 8})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen += r.URL.String() + "\n"
		path := strings.TrimPrefix(r.URL.Path, "/3")
		target := "http://" + api.srv.Listener.Addr().String() + path + "?" + r.URL.RawQuery
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(mustReadAll(t, resp))
	}))
	t.Cleanup(proxy.Close)

	c := NewTMDBClient("k", proxy.URL)
	c.SetBase("http://api.themoviedb.org/3")
	info, err := c.Identify(context.Background(), "怪奇物语", 1, 0)
	if err != nil {
		t.Fatalf("via proxy: %v", err)
	}
	if info.TotalEpisodes != 8 {
		t.Fatalf("info = %+v", info)
	}
	if !strings.Contains(seen, "/search/tv") {
		t.Fatalf("proxy did not see the request: %q", seen)
	}
}

func mustReadAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return []byte(b.String())
}
