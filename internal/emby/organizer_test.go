package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/meta"
)

type fakeTMDB struct {
	mu          sync2Mutex
	searchTV    map[string][]map[string]any
	searchMV    map[string][]map[string]any
	movies      map[string]map[string]any
	tvs         map[string]map[string]any
	status      int32
	calls       int32
	yearFilters int32
}

type sync2Mutex struct{ ch chan struct{} }

func newFakeTMDB() *fakeTMDB {
	return &fakeTMDB{
		searchTV: map[string][]map[string]any{}, searchMV: map[string][]map[string]any{},
		movies: map[string]map[string]any{}, tvs: map[string]map[string]any{},
	}
}

func (f *fakeTMDB) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&f.calls, 1)
		if st := atomic.LoadInt32(&f.status); st != 0 {
			http.Error(w, "upstream failure", int(st))
			return
		}
		p := r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case p == "/search/tv":
			q := r.URL.Query().Get("query")
			if r.URL.Query().Get("first_air_date_year") != "" {
				atomic.AddInt32(&f.yearFilters, 1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": f.searchTV[q]})
		case p == "/search/movie":
			q := r.URL.Query().Get("query")
			if r.URL.Query().Get("year") != "" {
				atomic.AddInt32(&f.yearFilters, 1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": f.searchMV[q]})
		case strings.HasPrefix(p, "/movie/"):
			id := strings.TrimPrefix(p, "/movie/")
			if d, ok := f.movies[id]; ok {
				_ = json.NewEncoder(w).Encode(d)
			} else {
				http.Error(w, `{"status_message":"not found"}`, http.StatusNotFound)
			}
		case strings.HasPrefix(p, "/tv/"):
			id := strings.TrimPrefix(p, "/tv/")
			if d, ok := f.tvs[id]; ok {
				_ = json.NewEncoder(w).Encode(d)
			} else {
				http.Error(w, `{"status_message":"not found"}`, http.StatusNotFound)
			}
		default:
			http.NotFound(w, r)
		}
	})
}

func (f *fakeTMDB) addTVResult(query string, id int, name, date string, popularity float64) {
	f.searchTV[query] = append(f.searchTV[query], map[string]any{
		"id": id, "name": name, "first_air_date": date, "popularity": popularity,
	})
}

func (f *fakeTMDB) addMovieResult(query string, id int, title, date string, popularity float64) {
	f.searchMV[query] = append(f.searchMV[query], map[string]any{
		"id": id, "title": title, "release_date": date, "popularity": popularity,
	})
}

func (f *fakeTMDB) addTV(id int, name, date, lang string, countries []string, genres []int) {
	gs := []map[string]any{}
	for _, g := range genres {
		gs = append(gs, map[string]any{"id": g, "name": "g" + string(rune('0'+g%10))})
	}
	f.tvs[itoa(id)] = map[string]any{
		"id": id, "name": name, "first_air_date": date, "original_language": lang,
		"origin_country": countries, "genres": gs,
		"seasons": []map[string]any{{"season_number": 1, "name": "Season 1", "episode_count": 12}, {"season_number": 2, "name": "Season 2", "episode_count": 12}},
	}
}

func (f *fakeTMDB) addMovie(id int, title, date, lang string, countries []string, genres []int) {
	gs := []map[string]any{}
	for _, g := range genres {
		gs = append(gs, map[string]any{"id": g, "name": "g" + string(rune('0'+g%10))})
	}
	pcs := []map[string]any{}
	for _, c := range countries {
		pcs = append(pcs, map[string]any{"iso_3166_1": c})
	}
	f.movies[itoa(id)] = map[string]any{
		"id": id, "title": title, "release_date": date, "original_language": lang,
		"production_countries": pcs, "genres": gs,
	}
}

func itoa(n int) string {
	return strings.TrimSpace(strings.ReplaceAll(jsonNumber(n), "\"", ""))
}
func jsonNumber(n int) string { b, _ := json.Marshal(n); return string(b) }

func organizerFixture(t *testing.T) (*Store, *Service, *fakeTMDB) {
	t.Helper()
	st, _, _ := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	_ = accID
	_ = rootID
	ft := newFakeTMDB()
	srv := httptest.NewServer(ft.handler())
	t.Cleanup(srv.Close)
	svc, err := newService(st, 9999, 6666, func(accountID int64) (Cloud, error) { return newFakeCloud(), nil })
	if err != nil {
		t.Fatal(err)
	}
	svc.SetTMDBBases(srv.URL, srv.URL)
	if err := st.SaveConfig(func(c *Config) { c.TMDBAPIKey = "test-key"; c.OrganizeEnabled = true }); err != nil {
		t.Fatal(err)
	}
	return st, svc, ft
}

func addOrganizeResource(t *testing.T, st *Store, accID, rootID int64, token, casName, relPath, strmPath string) Resource {
	t.Helper()
	targetName := stripCASName(casName)
	r := Resource{
		AccountID: accID, CASID: "CAS-" + token, RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/" + relPath + ".cas", CASName: casName, TargetName: targetName, RelPath: relPath,
		Size: 10, SliceSource: "pending", ModTime: 1700000000, STRMPath: strmPath, Token: token,
		Status: "active",
	}
	if err := st.SaveResource(r); err != nil {
		t.Fatal(err)
	}
	cfg := st.Config()
	if err := writeSTRM(cfg.STRMDir, strmPath, "http://192.168.1.10:9999", token); err != nil {
		t.Fatal(err)
	}
	st.EnqueueOrganize(token, "test")
	return r
}

func forceAllTMDBEnrich(t *testing.T, st *Store, svc *Service) {
	t.Helper()
	rows, err := st.db.Query(`SELECT token FROM organize_queue WHERE reason=?`, organizeReasonTMDBEnrich)
	if err != nil {
		t.Fatal(err)
	}
	tokens := []string{}
	for rows.Next() {
		var tok string
		if err := rows.Scan(&tok); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, tok)
	}
	rows.Close()
	due := time.Now().Unix() - 1
	for _, tok := range tokens {
		st.SetOrganizeQueueRetry(tok, due)
	}
	if len(tokens) > 0 {
		svc.Organizer().ProcessOnce(context.Background())
	}
}

func TestOrganizerAutoClassifyHardlinkAndFolderRecognition(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	cfg := st.Config()
	// TV show recognized from folders: title/year/season/episode from folder hierarchy.
	ft.addTVResult("某剧", 20, "某剧", "2024-01-01", 10)
	ft.addTV(20, "某剧", "2024-01-01", "zh", []string{"CN"}, []int{18})
	// Movie recognized from filename.
	ft.addMovieResult("Dune", 10, "Dune", "2021-10-22", 20)
	ft.addMovie(10, "Dune", "2021-10-22", "en", []string{"US"}, []int{878})
	// Embedded TMDB ID in folder without year.
	ft.addTV(30, "带ID剧", "2020-03-01", "zh", []string{"CN"}, []int{18})

	rTV := addOrganizeResource(t, st, 1, 1, "tokTV", "第03集.mkv.cas", "某剧 (2024)/Season 02/第03集.mkv", "媒体/某剧 (2024)/Season 02/第03集.strm")
	rMovie := addOrganizeResource(t, st, 1, 1, "tokMovie", "Dune.2021.mkv.cas", "Dune.2021.mkv", "媒体/Dune.2021.strm")
	rEmbed := addOrganizeResource(t, st, 1, 1, "tokEmbed", "01.mkv.cas", "带ID剧 [tmdbid=30]/Season 01/01.mkv", "媒体/带ID剧/Season 01/01.strm")

	svc.Organizer().ProcessOnce(context.Background())
	// Local-first: every resource is organized immediately without waiting TMDB.
	recTV, _ := st.OrganizeRecordByToken(rTV.Token)
	if recTV == nil || recTV.Status != "organized" || recTV.MatchSource != "local" || recTV.TMDBID != 0 {
		t.Fatalf("local tv record = %+v", recTV)
	}
	forceAllTMDBEnrich(t, st, svc)
	recTV, _ = st.OrganizeRecordByToken(rTV.Token)
	if recTV == nil || recTV.Status != "organized" {
		t.Fatalf("tv record = %+v", recTV)
	}
	if recTV.Category != "国产剧" || recTV.TMDBID != 20 || recTV.Season != 2 || recTV.Episode != 3 || recTV.Year != 2024 {
		t.Fatalf("tv metadata = %+v", recTV)
	}
	wantTV := "国产剧/某剧 (2024) {tmdb=20}/Season 02/某剧 (2024) - S02E03 {tmdb=20}.strm"
	if recTV.TargetRel != wantTV {
		t.Fatalf("tv target = %q, want %q", recTV.TargetRel, wantTV)
	}
	tvSrc := filepath.Join(cfg.STRMDir, filepath.FromSlash(rTV.STRMPath))
	tvDst := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(wantTV))
	if fi1, err1 := os.Stat(tvSrc); err1 != nil {
		t.Fatal(err1)
	} else if fi2, err2 := os.Stat(tvDst); err2 != nil || !os.SameFile(fi1, fi2) {
		t.Fatalf("tv hardlink mismatch: %v", err2)
	}

	recMovie, _ := st.OrganizeRecordByToken(rMovie.Token)
	if recMovie == nil || recMovie.Status != "organized" || recMovie.Category != "欧美电影" || recMovie.MatchSource != "auto" {
		t.Fatalf("movie record = %+v", recMovie)
	}
	wantMovie := "欧美电影/Dune (2021) {tmdb=10}/Dune (2021) {tmdb=10}.strm"
	if recMovie.TargetRel != wantMovie {
		t.Fatalf("movie target = %q, want %q", recMovie.TargetRel, wantMovie)
	}

	recEmbed, _ := st.OrganizeRecordByToken(rEmbed.Token)
	if recEmbed == nil || recEmbed.Status != "organized" || recEmbed.MatchSource != "embedded" || recEmbed.TMDBID != 30 || recEmbed.Year != 2020 {
		t.Fatalf("embedded record = %+v", recEmbed)
	}
	if recEmbed.TargetRel != "国产剧/带ID剧 (2020) {tmdb=30}/Season 01/带ID剧 (2020) - S01E01 {tmdb=30}.strm" {
		t.Fatalf("embedded target = %q", recEmbed.TargetRel)
	}

	// Re-running is incremental: hardlink stays valid and status organized.
	beforeCalls := atomic.LoadInt32(&ft.calls)
	svc.Organizer().ProcessOnce(context.Background())
	if recTV2, _ := st.OrganizeRecordByToken(rTV.Token); recTV2.Status != "organized" {
		t.Fatalf("tv after second run = %+v", recTV2)
	}
	if atomic.LoadInt32(&ft.calls) != beforeCalls {
		t.Fatalf("incremental rerun should not re-query TMDB")
	}
}

func TestOrganizerSameNameAmbiguityNeedsConfirm(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	ft.addTVResult("同名剧", 100, "同名剧", "2020-01-01", 10)
	ft.addTVResult("同名剧", 101, "同名剧", "2021-01-01", 9)
	ft.addTV(100, "同名剧", "2020-01-01", "zh", []string{"CN"}, []int{18})
	ft.addTV(101, "同名剧", "2021-01-01", "zh", []string{"CN"}, []int{18})
	ft.addTVResult("同名剧", 102, "同名剧", "2022-01-01", 8)
	ft.addTV(102, "同名剧", "2022-01-01", "zh", []string{"CN"}, []int{18})

	// Local-first: all three are organized locally first.
	r1 := addOrganizeResource(t, st, 1, 1, "tokNoYear", "01.mkv.cas", "同名剧/Season 01/01.mkv", "媒体/同名剧/Season 01/01.strm")
	r2 := addOrganizeResource(t, st, 1, 1, "tokWithYear", "01.mkv.cas", "同名剧 (2021)/Season 01/01.mkv", "媒体/同名剧 (2021)/Season 01/01.strm")
	r3 := addOrganizeResource(t, st, 1, 1, "tokFileYear", "同名剧.2021.S01E01.mkv.cas", "同名剧/Season 01/同名剧.2021.S01E01.mkv", "媒体/同名剧/Season 01/同名剧.2021.S01E01.strm")

	svc.Organizer().ProcessOnce(context.Background())
	for _, tok := range []string{r1.Token, r2.Token, r3.Token} {
		rec, _ := st.OrganizeRecordByToken(tok)
		if rec == nil || rec.Status != "organized" || rec.MatchSource != "local" {
			t.Fatalf("local organize %s = %+v", tok, rec)
		}
	}
	forceAllTMDBEnrich(t, st, svc)
	if atomic.LoadInt32(&ft.yearFilters) != 0 {
		t.Fatalf("organizer TMDB search must not send server-side year filter: %d", ft.yearFilters)
	}
	// No year + multiple same-name candidates: stays locally organized.
	rec1, _ := st.OrganizeRecordByToken(r1.Token)
	if rec1 == nil || rec1.Status != "organized" || rec1.TMDBID != 0 || !strings.Contains(rec1.Error, "同名作品") || rec1.TargetRel == "" {
		t.Fatalf("ambiguous record = %+v", rec1)
	}
	rec2, _ := st.OrganizeRecordByToken(r2.Token)
	if rec2 == nil || rec2.Status != "organized" || rec2.TMDBID != 101 {
		t.Fatalf("year-disambiguated record = %+v", rec2)
	}
	rec3, _ := st.OrganizeRecordByToken(r3.Token)
	if rec3 == nil || rec3.Status != "organized" || rec3.TMDBID != 101 {
		t.Fatalf("filename year-disambiguated record = %+v", rec3)
	}
}

func TestOrganizerRootFolderYearDisambiguatesTMDB(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	ft.addTVResult("同名剧", 100, "同名剧", "2020-01-01", 10)
	ft.addTVResult("同名剧", 101, "同名剧", "2021-01-01", 9)
	ft.addTV(100, "同名剧", "2020-01-01", "zh", []string{"CN"}, []int{18})
	ft.addTV(101, "同名剧", "2021-01-01", "zh", []string{"CN"}, []int{18})
	root, _ := st.Root(1)
	if root == nil {
		t.Fatal("root missing")
	}
	root.RemotePath = "/媒体/同名剧 (2021)"
	root.LocalSubdir = ""
	if _, err := st.SaveRoot(root); err != nil {
		t.Fatal(err)
	}
	// The year only exists in the monitored root folder, not RelPath/file name.
	r := addOrganizeResource(t, st, 1, 1, "tokRootYear", "01.mkv.cas", "Season 01/01.mkv", "媒体/Season 01/01.strm")
	svc.Organizer().ProcessOnce(context.Background())
	forceAllTMDBEnrich(t, st, svc)
	rec, _ := st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.TMDBID != 101 || rec.Year != 2021 {
		t.Fatalf("root folder year recognition = %+v", rec)
	}
}

func TestChooseTMDBCandidateYearMessages(t *testing.T) {
	results := []meta.SearchResult{
		{ID: 100, MediaType: "tv", Title: "同名剧", Year: 2020},
		{ID: 101, MediaType: "tv", Title: "同名剧", Year: 2021},
	}
	chosen, found, err := chooseTMDBCandidate(results, "tv", "同名剧", 2021)
	if err != nil || !found || chosen.ID != 101 {
		t.Fatalf("year select = %+v found=%v err=%v", chosen, found, err)
	}
	_, _, err = chooseTMDBCandidate(results, "tv", "同名剧", 2026)
	if err == nil || !strings.Contains(err.Error(), "文件年份 2026") || !strings.Contains(err.Error(), "2020、2021") {
		t.Fatalf("year mismatch message = %v", err)
	}
	dup := []meta.SearchResult{
		{ID: 1, MediaType: "tv", Title: "同名剧", Year: 2021},
		{ID: 2, MediaType: "tv", Title: "同名剧", Year: 2021},
	}
	_, _, err = chooseTMDBCandidate(dup, "tv", "同名剧", 2021)
	if err == nil || !strings.Contains(err.Error(), "同一年份") {
		t.Fatalf("same-year ambiguity message = %v", err)
	}
}

func TestChooseTMDBCandidateExactTitleFilter(t *testing.T) {
	// "功夫女足" shares a substring with "功夫" but must not be treated as the
	// same title: the exact-title filter keeps only 功夫 candidates.
	results := []meta.SearchResult{
		{ID: 1, MediaType: "movie", Title: "功夫", Year: 2026},
		{ID: 2, MediaType: "movie", Title: "功夫女足", Year: 2026},
		{ID: 3, MediaType: "movie", Title: "功夫熊猫", Year: 2008},
	}
	chosen, found, err := chooseTMDBCandidate(results, "movie", "功夫", 2026)
	if err != nil || !found || chosen.ID != 1 {
		t.Fatalf("exact-title filter = %+v found=%v err=%v", chosen, found, err)
	}
	// Searching "功夫女足" selects the other movie, not 功夫.
	chosen, found, err = chooseTMDBCandidate(results, "movie", "功夫女足", 2026)
	if err != nil || !found || chosen.ID != 2 {
		t.Fatalf("exact-title 功夫女足 = %+v found=%v err=%v", chosen, found, err)
	}
	// When TMDB returns titles in another language (no exact match), fall back
	// to the year filter instead of dropping everything.
	en := []meta.SearchResult{
		{ID: 10, MediaType: "movie", Title: "Kung Fu", OriginalTitle: "Kung Fu", Year: 2026},
	}
	chosen, found, err = chooseTMDBCandidate(en, "movie", "功夫", 2026)
	if err != nil || !found || chosen.ID != 10 {
		t.Fatalf("title-language fallback = %+v found=%v err=%v", chosen, found, err)
	}
}

func TestOrganizerAutoRefreshEmbyAfterPathChanges(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	var refreshCalls int32
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Library/Refresh") {
			atomic.AddInt32(&refreshCalls, 1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()
	if err := st.SaveConfig(func(c *Config) {
		c.EmbyAutoRefresh = true
		c.BackendURL = embySrv.URL
		c.EmbyAPIKey = "api-key"
	}); err != nil {
		t.Fatal(err)
	}
	ft.addMovieResult("刷新电影", 70, "刷新电影", "2024-01-01", 10)
	ft.addMovie(70, "刷新电影", "2024-01-01", "zh", []string{"CN"}, []int{18})
	r := addOrganizeResource(t, st, 1, 1, "tokRefresh", "刷新电影.2024.mkv.cas", "刷新电影.2024.mkv", "媒体/刷新电影.strm")
	svc.Organizer().ProcessOnce(context.Background())
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Fatalf("refresh calls after first organize = %d, want 1", got)
	}
	// Re-running with the same target path must not refresh Emby again.
	st.EnqueueOrganize(r.Token, "verify_same")
	svc.Organizer().ProcessOnce(context.Background())
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Fatalf("refresh calls after unchanged reorganize = %d, want 1", got)
	}
	// Changing template moves the target path and triggers another refresh.
	if err := st.SaveConfig(func(c *Config) {
		c.OrganizeMovieTemplate = `{tmdb_category}/{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/renamed/{title}.strm`
	}); err != nil {
		t.Fatal(err)
	}
	st.EnqueueOrganize(r.Token, "template_move")
	svc.Organizer().ProcessOnce(context.Background())
	if got := atomic.LoadInt32(&refreshCalls); got != 2 {
		t.Fatalf("refresh calls after target move = %d, want 2", got)
	}
}

func TestOrganizerTMDBFailureRetryAndRecovery(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	ft.addTVResult("故障剧", 40, "故障剧", "2024-01-01", 10)
	ft.addTV(40, "故障剧", "2024-01-01", "zh", []string{"CN"}, []int{18})
	atomic.StoreInt32(&ft.status, 500)
	r := addOrganizeResource(t, st, 1, 1, "tokFail", "01.mkv.cas", "故障剧 (2024)/Season 01/01.mkv", "媒体/故障剧/Season 01/01.strm")

	// TMDB down: local organize still succeeds immediately.
	svc.Organizer().ProcessOnce(context.Background())
	rec, _ := st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.MatchSource != "local" || rec.TargetRel != "其他剧集/故障剧 (2024)/Season 01/故障剧 (2024) - S01E01.strm" {
		t.Fatalf("local fallback record = %+v", rec)
	}
	// Background enrichment fails transiently: local result stays, retry scheduled.
	forceAllTMDBEnrich(t, st, svc)
	rec, _ = st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.RetryCount != 1 || rec.NextRetryAt <= time.Now().Unix() || !strings.Contains(rec.Error, "TMDB 暂时不可用") {
		t.Fatalf("enrich retry record = %+v", rec)
	}
	if svc.tmdbStatusView()["state"] != "retrying" {
		t.Fatalf("tmdb status = %v", svc.tmdbStatusView())
	}
	// Not due yet: no request should be made.
	before := atomic.LoadInt32(&ft.calls)
	svc.Organizer().ProcessOnce(context.Background())
	if atomic.LoadInt32(&ft.calls) != before {
		t.Fatal("retry should wait until next_retry_at")
	}
	// Recover and force due retry: background enrichment relinks to final path.
	atomic.StoreInt32(&ft.status, 0)
	st.SetOrganizeQueueRetry(r.Token, time.Now().Unix()-1)
	svc.Organizer().ProcessOnce(context.Background())
	rec, _ = st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.Category != "国产剧" || rec.TMDBID != 40 || rec.TargetRel != "国产剧/故障剧 (2024) {tmdb=40}/Season 01/故障剧 (2024) - S01E01 {tmdb=40}.strm" {
		t.Fatalf("recovered record = %+v", rec)
	}
}

func TestOrganizerMissingSourceSTRMRemovesHardlinkAndWaitsForScan(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	ft.addMovieResult("缺失电影", 50, "缺失电影", "2023-01-01", 10)
	ft.addMovie(50, "缺失电影", "2023-01-01", "zh", []string{"CN"}, []int{18})
	r := addOrganizeResource(t, st, 1, 1, "tokLink", "缺失电影.2023.mkv.cas", "缺失电影.2023.mkv", "媒体/缺失电影.strm")
	svc.Organizer().ProcessOnce(context.Background())
	rec, _ := st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" {
		t.Fatalf("record = %+v", rec)
	}
	cfg := st.Config()
	linkFull := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(rec.TargetRel))
	sourceFull := filepath.Join(cfg.STRMDir, filepath.FromSlash(r.STRMPath))
	if err := os.Remove(sourceFull); err != nil {
		t.Fatal(err)
	}
	st.EnqueueOrganize(r.Token, "missing_source")
	svc.Organizer().ProcessOnce(context.Background())
	rec, _ = st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "waiting" || !strings.Contains(rec.Error, "等待扫描重建") || rec.TargetRel != "" {
		t.Fatalf("record after missing source = %+v", rec)
	}
	if _, err := os.Stat(linkFull); !os.IsNotExist(err) {
		t.Fatalf("organized hardlink should be removed when source STRM is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(linkFull)); !os.IsNotExist(err) {
		t.Fatalf("empty organize directory should be removed: %v", err)
	}
	var queued int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token=?`, r.Token).Scan(&queued)
	if queued != 0 {
		t.Fatalf("missing source should not spin retry queue: %d", queued)
	}
	got, _ := st.ResourceByToken(r.Token)
	if got == nil || got.Status != "active" {
		t.Fatalf("resource should stay active waiting for scan: %+v", got)
	}
}

func TestDefaultClassificationRules(t *testing.T) {
	rules := DefaultOrganizeRules()
	cases := []struct {
		mt        string
		genres    []meta.Genre
		countries []string
		lang      string
		want      string
	}{
		{"movie", []meta.Genre{{ID: 16}}, []string{"CN"}, "zh", "动画电影"},
		{"tv", []meta.Genre{{ID: 16}}, []string{"JP"}, "ja", "动漫"},
		{"tv", []meta.Genre{{ID: 10762}}, []string{"US"}, "en", "儿童"},
		{"tv", []meta.Genre{{ID: 10764}}, []string{"CN"}, "zh", "综艺"},
		{"movie", []meta.Genre{{ID: 99}}, []string{"CN"}, "zh", "纪录片"},
		{"tv", []meta.Genre{{ID: 99}}, []string{"US"}, "en", "纪录片"},
		{"movie", []meta.Genre{{ID: 18}}, []string{"CN"}, "zh", "华语电影"},
		{"movie", []meta.Genre{{ID: 18}}, []string{"HK"}, "zh", "华语电影"},
		{"tv", []meta.Genre{{ID: 18}}, []string{"TW"}, "zh", "港台剧"},
		{"tv", []meta.Genre{{ID: 18}}, []string{"CN"}, "zh", "国产剧"},
		{"movie", []meta.Genre{{ID: 18}}, []string{"JP"}, "ja", "日韩电影"},
		{"tv", []meta.Genre{{ID: 18}}, []string{"KR"}, "ko", "日韩剧"},
		{"movie", []meta.Genre{{ID: 18}}, []string{"US"}, "en", "欧美电影"},
		{"tv", []meta.Genre{{ID: 18}}, []string{"GB"}, "en", "欧美剧"},
		{"tv", []meta.Genre{{ID: 18}}, []string{"TH"}, "th", "其他剧集"},
		{"movie", []meta.Genre{{ID: 18}}, []string{"IN"}, "hi", "其他电影"},
	}
	for _, c := range cases {
		if got := classifyByTMDB(rules, c.mt, c.genres, c.countries, c.lang); got != c.want {
			t.Fatalf("classify(%s,%v,%v,%s)=%q want %q", c.mt, c.genres, c.countries, c.lang, got, c.want)
		}
	}
}

func TestTemplatesNamingAndEmbyValidation(t *testing.T) {
	info := mediaInfoForTest("movie", "流浪地球: 测试?", 2019, 0, 0)
	rel, err := renderOrganizePath(DefaultMovieTemplate, "流浪地球.mkv", info, 535167, "movie", "华语电影", "科幻", "CN", "zh")
	if err != nil {
		t.Fatal(err)
	}
	want := "华语电影/流浪地球 - 测试 (2019) {tmdb=535167}/流浪地球 - 测试 (2019) {tmdb=535167}.strm"
	if rel != want {
		t.Fatalf("movie template = %q, want %q", rel, want)
	}
	if err := validateEmbyPath("movie", rel, false); err != nil {
		t.Fatal(err)
	}
	kungfu := mediaInfoForTest("movie", "功夫", 2026, 0, 0)
	kungfuRel, err := renderOrganizePath(DefaultMovieTemplate, "功夫.mkv", kungfu, 1272405, "movie", "华语电影", "动作", "CN", "zh")
	if err != nil {
		t.Fatal(err)
	}
	if want := "华语电影/功夫 (2026) {tmdb=1272405}/功夫 (2026) {tmdb=1272405}.strm"; kungfuRel != want {
		t.Fatalf("TMDB braces template = %q, want %q", kungfuRel, want)
	}
	tvInfo := mediaInfoForTest("tv", "庆余年", 2019, 2, 1)
	tvRel, err := renderOrganizePath(DefaultTVTemplate, "第01集.mkv", tvInfo, 93741, "tv", "国产剧", "剧情", "CN", "zh")
	if err != nil {
		t.Fatal(err)
	}
	wantTV := "国产剧/庆余年 (2019) {tmdb=93741}/Season 02/庆余年 (2019) - S02E01 {tmdb=93741}.strm"
	if tvRel != wantTV {
		t.Fatalf("tv template = %q, want %q", tvRel, wantTV)
	}
	if err := validateEmbyPath("tv", tvRel, true); err != nil {
		t.Fatal(err)
	}
	// Unknown year: no empty parentheses.
	noYear := mediaInfoForTest("movie", "无年份", 0, 0, 0)
	relNoYear, err := renderOrganizePath(DefaultMovieTemplate, "无年份.mkv", noYear, 0, "movie", "其他电影", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(relNoYear, "()") || strings.Contains(relNoYear, "tmdb") {
		t.Fatalf("no year/tmdb template = %q", relNoYear)
	}
	if err := validateEmbyPath("tv", "其他剧集/无季集.strm", false); err == nil {
		t.Fatal("tv path without season dir/SxxEyy must fail validation")
	}
}

func mediaInfoForTest(mt, title string, year, season, episode int) media.Info {
	return media.Info{MediaType: mt, Title: title, Year: year, Season: season, Episode: episode}
}

var _ = cloud189.Token{}

func TestLegacyDefaultTemplateAutoUpgradePreservesCustom(t *testing.T) {
	st, dataDir, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	res := Resource{
		AccountID: accID, CASID: "CAS-TPL", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/功夫.2026.mkv.cas", CASName: "功夫.2026.mkv.cas", TargetName: "功夫.2026.mkv",
		RelPath: "功夫.2026.mkv", SliceSource: "pending", ModTime: 1700000000,
		STRMPath: "媒体/功夫.2026.strm", Token: "tokTemplate", Status: "active",
	}
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConfig(func(c *Config) {
		c.OrganizeMovieTemplate = legacyMovieTemplate
		c.OrganizeTVTemplate = legacyTVTemplate
		c.OrganizeRulesVersion = 1
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := reopened.Config()
	if cfg.OrganizeMovieTemplate != DefaultMovieTemplate || cfg.OrganizeTVTemplate != DefaultTVTemplate {
		t.Fatalf("legacy templates not upgraded: %+v", cfg)
	}
	if cfg.OrganizeRulesVersion <= 1 {
		t.Fatalf("template upgrade should bump rules version: %d", cfg.OrganizeRulesVersion)
	}
	if rec, _ := reopened.OrganizeRecordByToken("tokTemplate"); rec == nil {
		var rn, on, qn int
		_ = reopened.db.QueryRow(`SELECT COUNT(*) FROM resources`).Scan(&rn)
		_ = reopened.db.QueryRow(`SELECT COUNT(*) FROM organize_records`).Scan(&on)
		_ = reopened.db.QueryRow(`SELECT COUNT(*) FROM organize_queue`).Scan(&qn)
		t.Fatalf("template upgrade should enqueue organize rebuild (resources=%d records=%d queue=%d)", rn, on, qn)
	}
	customMovie := `{tmdb_category}/{title} custom.strm`
	if err := reopened.SaveConfig(func(c *Config) { c.OrganizeMovieTemplate = customMovie }); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	reopened2, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened2.Close()
	if got := reopened2.Config().OrganizeMovieTemplate; got != customMovie {
		t.Fatalf("custom template must not be overwritten: %q", got)
	}
}

func TestOrganizeRecordsStoreSearchPathSortPagination(t *testing.T) {
	st, _, _ := newTestStore(t)
	now := time.Now().Unix()
	records := []OrganizeRecord{
		{Token: "t1", SourceRel: "原目录/某剧/第 1 集.mkv.cas", SourceName: "第 1 集.mkv.cas", TargetRel: "国产剧/某剧 (2024) {tmdb=1}/Season 01/某剧 (2024) - S01E01 {tmdb=1}.strm", Title: "某剧", TMDBTitle: "某剧", MediaType: "tv", Year: 2024, Category: "国产剧", Status: "organized", UpdatedAt: now},
		{Token: "t2", SourceRel: "动漫/另一部/02.mkv.cas", SourceName: "02.mkv.cas", TargetRel: "动漫/另一部 (2023) {tmdb=2}/Season 01/另一部 (2023) - S01E02 {tmdb=2}.strm", Title: "另一部", TMDBTitle: "另一部", MediaType: "tv", Year: 2023, Category: "动漫", Status: "needs_confirm", UpdatedAt: now - 10},
		{Token: "t3", SourceRel: "电影/流浪地球.mkv.cas", SourceName: "流浪地球.mkv.cas", TargetRel: "华语电影/流浪地球 (2019) {tmdb=3}/流浪地球 (2019) {tmdb=3}.strm", Title: "流浪地球", TMDBTitle: "流浪地球", MediaType: "movie", Year: 2019, Category: "华语电影", Status: "organized", UpdatedAt: now - 20},
	}
	for _, r := range records {
		if err := st.SaveOrganizeRecord(r); err != nil {
			t.Fatal(err)
		}
	}
	// Keyword search across source path, target path, title and category.
	res, err := st.OrganizeRecordsPage(OrganizeListQuery{Q: "Season 01", PageSize: 10})
	if err != nil || res.Total != 2 {
		t.Fatalf("q Season 01 total=%d err=%v", res.Total, err)
	}
	// Multi-keyword AND search on original filename.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Q: "第 1 集 某剧", PageSize: 10})
	if res.Total != 1 || res.Items[0].Token != "t1" {
		t.Fatalf("multi keyword = %+v", res)
	}
	// Path search scoped to target.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Path: "动漫/另一部", Scope: "target", PageSize: 10})
	if res.Total != 1 || res.Items[0].Token != "t2" {
		t.Fatalf("target path = %+v", res)
	}
	// Path search supports backslashes and source scope.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Path: `电影\流浪地球`, Scope: "source", PageSize: 10})
	if res.Total != 1 || res.Items[0].Token != "t3" {
		t.Fatalf("source path backslash = %+v", res)
	}
	// Wildcard characters are escaped.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Q: "%", PageSize: 10})
	if res.Total != 0 {
		t.Fatalf("escaped wildcard total=%d", res.Total)
	}
	// Sort by category ascending + pagination stability.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Sort: "category", Order: "asc", PageSize: 10})
	if res.Total != 3 || len(res.Items) != 3 {
		t.Fatalf("sort result = %+v", res)
	}
	// Category and status filters.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Category: "动漫", Status: "needs_confirm", PageSize: 10})
	if res.Total != 1 || res.Items[0].Token != "t2" {
		t.Fatalf("filters = %+v", res)
	}
	// Pagination second page.
	res, _ = st.OrganizeRecordsPage(OrganizeListQuery{Sort: "updated_at", Order: "desc", Page: 2, PageSize: 2})
	if res.Total != 3 || len(res.Items) != 1 {
		t.Fatalf("pagination page2 = %+v", res)
	}
	// Enqueue matching filter.
	n, err := st.EnqueueMatchingOrganize(OrganizeListQuery{Category: "国产剧"}, "test")
	if err != nil || n != 1 {
		t.Fatalf("enqueue matching n=%d err=%v", n, err)
	}
}

func TestOrganizerLocalFirstWithoutTMDB(t *testing.T) {
	st, svc, ft := organizerFixture(t)
	atomic.StoreInt32(&ft.status, 500)
	// Break the TMDB base so any remote call would fail immediately.
	svc.SetTMDBBases("http://127.0.0.1:1", "http://127.0.0.1:1")
	r := addOrganizeResource(t, st, 1, 1, "tokLeadingEp", "04_4K_HDR.mp4.cas",
		"第一序列 (2023)/Season 02/04_4K_HDR.mp4", "媒体/第一序列 (2023)/Season 02/04_4K_HDR.strm")
	svc.Organizer().ProcessOnce(context.Background())
	rec, _ := st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.MatchSource != "local" {
		t.Fatalf("local-first record = %+v", rec)
	}
	if rec.Title != "第一序列" || rec.Year != 2023 || rec.Season != 2 || rec.Episode != 4 || rec.MediaType != "tv" {
		t.Fatalf("local metadata = %+v", rec)
	}
	want := "其他剧集/第一序列 (2023)/Season 02/第一序列 (2023) - S02E04.strm"
	if rec.TargetRel != want {
		t.Fatalf("local target = %q, want %q", rec.TargetRel, want)
	}
	cfg := st.Config()
	if _, err := os.Stat(filepath.Join(cfg.OrganizedDir, filepath.FromSlash(want))); err != nil {
		t.Fatalf("local hardlink missing: %v", err)
	}
	// Background enrichment failure must never undo the local organize.
	forceAllTMDBEnrich(t, st, svc)
	rec, _ = st.OrganizeRecordByToken(r.Token)
	if rec == nil || rec.Status != "organized" || rec.TargetRel != want {
		t.Fatalf("after failed enrich = %+v", rec)
	}
}
