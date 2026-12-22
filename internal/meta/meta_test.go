package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

// --- Douban ---

func newDoubanFake(t *testing.T, tvTotal int, tvTitle string, movieTitle string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/j/subject_suggest", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch {
		case strings.Contains(q, "怪奇"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "34447617", "title": "<span>怪奇物语</span> 第一季", "sub_title": "", "type": "tv", "year": "2016"},
			})
		case strings.Contains(q, "深海异兽"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "34956303", "title": movieTitle, "sub_title": "", "type": "movie", "year": "2020"},
			})
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	mux.HandleFunc("/subject/34447617/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div>集数:</span> ` + itoa(tvTotal) + `</div>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDoubanIdentifyTV(t *testing.T) {
	srv := newDoubanFake(t, 8, "怪奇物语", "深海异兽")
	d := NewDoubanClient("")
	d.SetBase(srv.URL)
	info, err := d.Identify(context.Background(), "怪奇物语", 1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindTV || info.TotalEpisodes != 8 || info.Provider != "douban" {
		t.Fatalf("info = %+v", info)
	}
}

func TestDoubanIdentifyMovie(t *testing.T) {
	srv := newDoubanFake(t, 8, "怪奇物语", "深海异兽")
	d := NewDoubanClient("")
	d.SetBase(srv.URL)
	info, err := d.Identify(context.Background(), "深海异兽", 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindMovie || info.Provider != "douban" {
		t.Fatalf("info = %+v", info)
	}
}

// --- TMDB ---

func newTMDBFake(t *testing.T, episodes int, hasTV, hasMovie bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/search/tv", func(w http.ResponseWriter, r *http.Request) {
		if !hasTV {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{
			{"id": 66732, "name": "怪奇物语", "original_name": "Stranger Things"},
		}})
	})
	mux.HandleFunc("/search/movie", func(w http.ResponseWriter, r *http.Request) {
		if !hasMovie {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{
			{"id": 123, "title": "深海异兽", "original_title": "Underwater"},
		}})
	})
	mux.HandleFunc("/tv/66732/season/1", func(w http.ResponseWriter, r *http.Request) {
		var eps []map[string]any
		for i := 1; i <= episodes; i++ {
			eps = append(eps, map[string]any{"episode_number": i})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"season_number": 1, "episodes": eps})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestTMDBIdentifyTV(t *testing.T) {
	srv := newTMDBFake(t, 8, true, true)
	c := NewTMDBClient("k", "")
	c.SetBase(srv.URL)
	info, err := c.Identify(context.Background(), "怪奇物语", 1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindTV || info.TotalEpisodes != 8 || info.Provider != "tmdb" {
		t.Fatalf("info = %+v", info)
	}
}

func TestTMDBIdentifyMovie(t *testing.T) {
	srv := newTMDBFake(t, 8, false, true)
	c := NewTMDBClient("k", "")
	c.SetBase(srv.URL)
	info, err := c.Identify(context.Background(), "深海异兽", 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != KindMovie {
		t.Fatalf("info = %+v", info)
	}
}

// --- Identifier: Douban first, TMDB fallback ---

func TestIdentifyDoubanFirstThenTMDB(t *testing.T) {
	douban := newDoubanFake(t, 8, "怪奇物语", "深海异兽")
	tmdb := newTMDBFake(t, 9, true, true)

	id := NewIdentifier(Options{})
	id.douban.SetBase(douban.URL)
	id.tmdb = NewTMDBClient("k", "")
	id.tmdb.SetBase(tmdb.URL)

	info, err := id.Identify(context.Background(), "怪奇物语", 1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "douban" || info.TotalEpisodes != 8 {
		t.Fatalf("douban should answer first: %+v", info)
	}

	// Unknown to Douban → TMDB answers.
	info, err = id.Identify(context.Background(), "另一个剧", 1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "tmdb" || info.Kind != KindTV {
		t.Fatalf("tmdb fallback: %+v", info)
	}
}

func TestIdentifyAllFail(t *testing.T) {
	id := NewIdentifier(Options{})
	id.douban.SetBase((&httptest.Server{URL: "http://127.0.0.1:1"}).URL)
	if _, err := id.Identify(context.Background(), "无名", 1); err == nil {
		t.Fatal("expected error when no provider resolves the title")
	}
}

func TestIdentifyCacheHit(t *testing.T) {
	douban := newDoubanFake(t, 8, "怪奇物语", "深海异兽")
	id := NewIdentifier(Options{})
	id.douban.SetBase(douban.URL)
	if _, err := id.Identify(context.Background(), "怪奇物语", 1); err != nil {
		t.Fatal(err)
	}
	// Close the provider: a cached result must still be served.
	douban.Close()
	if info, err := id.Identify(context.Background(), "怪奇物语", 1); err != nil || info.TotalEpisodes != 8 {
		t.Fatalf("cache miss: %+v %v", info, err)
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
	// An HTTP proxy that records the CONNECT target and then serves the fake
	// API locally (absolute-form GET through the proxy).
	var seen string
	api := newTMDBFake(t, 8, true, false)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen += r.URL.String() + "\n"
		path := strings.TrimPrefix(r.URL.Path, "/3")
		target := "http://" + api.Listener.Addr().String() + path + "?" + r.URL.RawQuery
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
	t.Cleanup(proxy.Close)

	c := NewTMDBClient("k", proxy.URL)
	c.SetBase("http://api.themoviedb.org/3")
	info, err := c.Identify(context.Background(), "怪奇物语", 1)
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
