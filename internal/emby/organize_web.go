package emby

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/meta"
)

func (s *Service) handleTMDBTest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.TestTMDB(ctx); err != nil {
		writeErr(w, http.StatusBadRequest, "TMDB 连接失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleTMDBSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "请输入搜索关键词")
		return
	}
	year, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("year")))
	mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res, err := s.TMDBSearch(ctx, q, year, mediaType)
	if err != nil {
		status := http.StatusBadRequest
		if tmdbErrorKind(err) == "transient" || tmdbErrorKind(err) == "rate_limit" {
			status = http.StatusBadGateway
		}
		writeErr(w, status, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(res))
	for _, x := range res {
		item := map[string]any{
			"id": x.ID, "mediaType": x.MediaType, "title": x.Title, "originalTitle": x.OriginalTitle,
			"year": x.Year, "overview": x.Overview, "popularity": x.Popularity, "voteAverage": x.VoteAverage,
		}
		if x.PosterPath != "" {
			item["posterUrl"] = "/api/tmdb/image?size=w342&path=" + url.QueryEscape(x.PosterPath)
			item["posterPath"] = x.PosterPath
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleTMDBSeasons(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(strings.TrimSpace(r.PathValue("id")))
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "TMDB ID 无效")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seasons, err := s.TMDBSeasons(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, seasons)
}

func (s *Service) handleTMDBImage(w http.ResponseWriter, r *http.Request) {
	size := strings.TrimSpace(r.URL.Query().Get("size"))
	if size == "" {
		size = "w342"
	}
	posterPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if posterPath == "" {
		http.Error(w, "缺少图片路径", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	data, ctype, err := s.TMDBImage(ctx, size, posterPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if ctype == "" {
		ctype = "image/jpeg"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

func (s *Service) handleOrganizeRecords(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))
	query := OrganizeListQuery{
		Page: page, PageSize: pageSize, Q: q.Get("q"), Path: q.Get("path"),
		Scope: q.Get("scope"), Category: q.Get("category"), Status: q.Get("status"),
		Sort: q.Get("sort"), Order: q.Get("order"),
	}
	res, err := s.st.OrganizeRecordsPage(query)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": res.Items, "total": res.Total, "page": res.Page, "pageSize": res.PageSize,
		"organize": s.organizer.Status(), "tmdb": s.tmdbStatusView(),
	})
}

func (s *Service) handleOrganizeOne(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		writeErr(w, http.StatusBadRequest, "资源不存在")
		return
	}
	rec, err := s.st.OrganizeRecordByToken(token)
	if err != nil || rec == nil {
		if res, _ := s.st.ResourceByToken(token); res == nil {
			writeErr(w, http.StatusNotFound, "资源不存在")
			return
		}
	}
	s.st.EnqueueOrganize(token, "manual_reorganize")
	if s.organizer != nil {
		s.organizer.Trigger()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": 1})
}

func (s *Service) handleOrganizeBatch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tokens    []string `json:"tokens"`
		SelectAll bool     `json:"selectAll"`
		Q         string   `json:"q"`
		Path      string   `json:"path"`
		Scope     string   `json:"scope"`
		Category  string   `json:"category"`
		Status    string   `json:"status"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	queued := 0
	if in.SelectAll {
		n, err := s.st.EnqueueMatchingOrganize(OrganizeListQuery{
			Q: in.Q, Path: in.Path, Scope: in.Scope, Category: in.Category, Status: in.Status,
		}, "batch_reorganize")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		queued = n
	} else {
		seen := map[string]bool{}
		for _, t := range in.Tokens {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			if res, _ := s.st.ResourceByToken(t); res == nil {
				continue
			}
			s.st.EnqueueOrganize(t, "batch_reorganize")
			queued++
		}
	}
	if s.organizer != nil {
		s.organizer.Trigger()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": queued})
}

func (s *Service) handleOrganizeDelete(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if s.organizer == nil {
		writeErr(w, http.StatusInternalServerError, "整理器未初始化")
		return
	}
	if err := s.organizer.DeleteRecordCascade(token); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.refreshEmbyAfterOrganizeDelete(1)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": 1})
}

func (s *Service) refreshEmbyAfterOrganizeDelete(deleted int) {
	if deleted <= 0 {
		return
	}
	cfg := s.st.Config()
	if !cfg.EmbyAutoRefresh || strings.TrimSpace(cfg.BackendURL) == "" || strings.TrimSpace(cfg.EmbyAPIKey) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = refreshEmby(ctx, cfg)
}

func (s *Service) handleOrganizeBatchDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tokens    []string `json:"tokens"`
		SelectAll bool     `json:"selectAll"`
		Q         string   `json:"q"`
		Path      string   `json:"path"`
		Scope     string   `json:"scope"`
		Category  string   `json:"category"`
		Status    string   `json:"status"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if s.organizer == nil {
		writeErr(w, http.StatusInternalServerError, "整理器未初始化")
		return
	}
	tokens := []string{}
	if in.SelectAll {
		list, err := s.st.OrganizeTokensMatching(OrganizeListQuery{
			Q: in.Q, Path: in.Path, Scope: in.Scope, Category: in.Category, Status: in.Status,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		tokens = list
	} else {
		seen := map[string]bool{}
		for _, t := range in.Tokens {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			tokens = append(tokens, t)
		}
	}
	if len(tokens) == 0 {
		writeErr(w, http.StatusBadRequest, "请选择要删除的记录")
		return
	}
	if len(tokens) > 2000 {
		tokens = tokens[:2000]
	}
	deleted := 0
	errs := []string{}
	for _, token := range tokens {
		if err := s.organizer.DeleteRecordCascade(token); err != nil {
			errs = append(errs, token+": "+err.Error())
			continue
		}
		deleted++
	}
	s.refreshEmbyAfterOrganizeDelete(deleted)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "total": len(tokens), "deleted": deleted, "failed": len(errs), "errors": errs,
	})
}

func (s *Service) handleOrganizeRun(w http.ResponseWriter, r *http.Request) {
	if s.organizer != nil {
		s.organizer.Trigger()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": s.st.PendingOrganizeCount()})
}

func (s *Service) handleOrganizeVerify(w http.ResponseWriter, r *http.Request) {
	s.st.EnqueueAllOrganize("verify")
	if s.organizer != nil {
		s.organizer.Trigger()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": s.st.PendingOrganizeCount()})
}

type manualMatchInput struct {
	TMDBID        int64  `json:"tmdbId"`
	MediaType     string `json:"mediaType"`
	Title         string `json:"title"`
	OriginalTitle string `json:"originalTitle"`
	Year          int    `json:"year"`
	PosterPath    string `json:"posterPath"`
	Category      string `json:"category"`
	Season        *int   `json:"season"`
	Episode       *int   `json:"episode"`
}

type manualShared struct {
	in            manualMatchInput
	hasDetails    bool
	details       meta.Details
	tmdbErr       error
	mediaType     string
	title         string
	originalTitle string
	year          int
	poster        string
	tmdbID        int64
}

func resolveManualShared(ctx context.Context, s *Service, in manualMatchInput) (manualShared, error) {
	sh := manualShared{in: in}
	in.MediaType = strings.ToLower(strings.TrimSpace(in.MediaType))
	if in.MediaType != "" && in.MediaType != "movie" && in.MediaType != "tv" {
		return sh, errors.New("媒体类型必须是电影或剧集")
	}
	if in.TMDBID > 0 {
		var details meta.Details
		var err error
		if in.MediaType != "" {
			details, err = s.TMDBDetails(ctx, in.MediaType, int(in.TMDBID))
		} else {
			details, err = s.TMDBDetails(ctx, "movie", int(in.TMDBID))
			if err != nil && tmdbErrorKind(err) == "not_found" {
				details, err = s.TMDBDetails(ctx, "tv", int(in.TMDBID))
			}
		}
		if err == nil {
			sh.hasDetails = true
			sh.details = details
			sh.mediaType = strings.ToLower(strings.TrimSpace(details.MediaType))
			sh.title = strings.TrimSpace(details.Title)
			sh.originalTitle = strings.TrimSpace(details.OriginalTitle)
			sh.year = details.Year
			sh.poster = details.PosterPath
			sh.tmdbID = int64(details.ID)
			return sh, nil
		}
		sh.tmdbErr = err
		// TMDB unstable: keep the user-selected TMDB identity/title snapshot
		// from the client and organize locally instead of failing the request.
		sh.mediaType = in.MediaType
		sh.title = strings.TrimSpace(in.Title)
		sh.originalTitle = strings.TrimSpace(in.OriginalTitle)
		sh.year = in.Year
		sh.poster = strings.TrimSpace(in.PosterPath)
		sh.tmdbID = in.TMDBID
		if sh.title == "" {
			return sh, fmt.Errorf("获取 TMDB 详情失败: %w；可填写标题按本地整理", err)
		}
		return sh, nil
	}
	sh.mediaType = in.MediaType
	sh.title = strings.TrimSpace(in.Title)
	sh.originalTitle = strings.TrimSpace(in.OriginalTitle)
	sh.year = in.Year
	sh.poster = strings.TrimSpace(in.PosterPath)
	return sh, nil
}

func localMediaTypeFromInfo(info media.Info) string {
	switch strings.ToLower(strings.TrimSpace(info.MediaType)) {
	case "movie":
		return "movie"
	case "tv", "anime", "variety":
		return "tv"
	default:
		if info.Episode > 0 {
			return "tv"
		}
		return "movie"
	}
}

func (s *Service) buildManualRecordWith(ctx context.Context, token string, sh manualShared, persist bool) (*OrganizeRecord, string, error) {
	token = strings.TrimSpace(token)
	res, err := s.st.ResourceByToken(token)
	if err != nil {
		return nil, "", err
	}
	if res == nil {
		return nil, "", errors.New("资源不存在")
	}
	cfg := s.st.Config()
	rules, err := loadOrganizeRules(cfg.OrganizeRulesJSON)
	if err != nil {
		return nil, "", err
	}
	rc := recognizeResourceForStore(s.st, res)
	in := sh.in
	mediaType := sh.mediaType
	if mediaType == "" {
		mediaType = localMediaTypeFromInfo(rc.Info)
	}
	if mediaType != "movie" && mediaType != "tv" {
		return nil, "", errors.New("媒体类型必须是电影或剧集")
	}
	title := strings.TrimSpace(sh.title)
	if title == "" {
		title = strings.TrimSpace(rc.Info.Title)
	}
	if title == "" {
		return nil, "", errors.New("缺少标题，请填写标题或选择 TMDB 结果")
	}
	origTitle := strings.TrimSpace(sh.originalTitle)
	if origTitle == "" && !sh.hasDetails {
		origTitle = strings.TrimSpace(rc.Info.OriginalTitle)
	}
	year := sh.year
	if year <= 0 && !sh.hasDetails {
		year = rc.Info.Year
	}
	// Season/episode stay blank by default. Only explicit user input overrides
	// the values parsed from the source file name.
	season, episode := rc.Info.Season, rc.Info.Episode
	if in.Season != nil {
		if *in.Season < 0 {
			return nil, "", errors.New("季不能为负数")
		}
		season = *in.Season
	}
	if in.Episode != nil {
		if *in.Episode < 0 {
			return nil, "", errors.New("集不能为负数")
		}
		episode = *in.Episode
	}
	if mediaType == "movie" {
		season, episode = 0, 0
	} else if episode <= 0 {
		return nil, "", errors.New("剧集缺少集数：请填写集数，或在文件名中包含集数")
	}
	var genreList []meta.Genre
	var genresStr, genreIDsStr, countriesStr, lang string
	if sh.hasDetails {
		genreList = sh.details.Genres
		genresStr, genreIDsStr, countriesStr, lang = formatTMDBDetails(sh.details)
	}
	category := strings.TrimSpace(in.Category)
	if category == "" {
		category = classifyByTMDB(rules, mediaType, genreList, sh.details.OriginCountries, sh.details.OriginalLanguage)
	}
	now := time.Now().Unix()
	rec, _ := s.st.OrganizeRecordByToken(token)
	if rec == nil {
		rec = &OrganizeRecord{Token: token, CreatedAt: now, SourceRel: rc.RelPath, SourceName: res.CASName}
	}
	rec.AccountID, rec.RootID, rec.CASID, rec.CASPath = res.AccountID, res.RootID, res.CASID, res.CASPath
	rec.SourceRel, rec.SourceName = rc.RelPath, res.CASName
	rec.MediaType = mediaType
	rec.Title = title
	rec.OriginalTitle = origTitle
	rec.Year = year
	rec.Season, rec.Episode = season, episode
	tmdbID := sh.tmdbID
	if !sh.hasDetails && in.TMDBID > 0 {
		tmdbID = in.TMDBID
	}
	rec.TMDBID = tmdbID
	rec.MatchSource = "manual"
	rec.ManualOverride = true
	if tmdbID > 0 {
		rec.TMDBType = mediaType
		rec.TMDBTitle = title
		rec.TMDBOriginalTitle = origTitle
		rec.TMDBYear = year
	} else {
		rec.TMDBType, rec.TMDBTitle, rec.TMDBOriginalTitle, rec.TMDBYear = "", "", "", 0
	}
	rec.TMDBGenres, rec.TMDBGenreIDs, rec.TMDBCountries, rec.TMDBLanguage = genresStr, genreIDsStr, countriesStr, lang
	rec.PosterPath = sh.poster
	rec.Category = category
	rec.RulesVersion = cfg.OrganizeRulesVersion
	rec.Status = "waiting"
	rec.Error = ""
	rec.RetryCount = 0
	rec.NextRetryAt = 0
	rec.UpdatedAt = now
	if rec.CreatedAt == 0 {
		rec.CreatedAt = now
	}
	info := media.Info{
		MediaType: mediaType, Title: title, OriginalTitle: origTitle, Year: year,
		Season: season, Episode: episode,
		Quality: rc.Info.Quality, Resolution: rc.Info.Resolution, Source: rc.Info.Source,
		Platform: rc.Info.Platform, VideoCodec: rc.Info.VideoCodec, HDR: rc.Info.HDR,
		AudioCodec: rc.Info.AudioCodec, AudioChannels: rc.Info.AudioChannels, AudioTag: rc.Info.AudioTag,
		Edition: rc.Info.Edition, Customization: rc.Info.Customization, ReleaseGroup: rc.Info.ReleaseGroup,
	}
	tpl := cfg.OrganizeMovieTemplate
	if mediaType == "tv" {
		tpl = cfg.OrganizeTVTemplate
	}
	preview, perr := renderOrganizePath(tpl, rc.MediaName, info, tmdbID, mediaType, category, genresStr, countriesStr, lang)
	if perr != nil {
		return nil, "", fmt.Errorf("生成整理路径失败: %w", perr)
	}
	if verr := validateEmbyPath(mediaType, preview, mediaType == "tv" && season >= 0 && episode > 0); verr != nil {
		return nil, "", fmt.Errorf("Emby 命名校验失败: %w", verr)
	}
	rec.TargetDir = pathDir(preview)
	rec.TargetName = pathBase(preview)
	if persist {
		if err := s.st.SaveOrganizeRecord(*rec); err != nil {
			return nil, "", err
		}
		if err := s.st.SaveResourceOverride(*rec); err != nil {
			return nil, "", err
		}
		s.st.EnqueueOrganize(token, "manual_match")
		if s.organizer != nil {
			s.organizer.Trigger()
		}
	}
	return rec, preview, nil
}

// buildManualRecord kept as a compatibility wrapper for older callers/tests.
func (s *Service) buildManualRecord(ctx context.Context, token string, in manualMatchInput, persist bool) (*OrganizeRecord, string, error) {
	sh, err := resolveManualShared(ctx, s, in)
	if err != nil {
		return nil, "", err
	}
	return s.buildManualRecordWith(ctx, token, sh, persist)
}

func pathDir(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return ""
	}
	return p[:i]
}

func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func (s *Service) handleOrganizeManualMatch(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	var in manualMatchInput
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sh, err := resolveManualShared(ctx, s, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec, preview, err := s.buildManualRecordWith(ctx, token, sh, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "record": rec, "preview": preview})
}

func (s *Service) handleOrganizePreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		manualMatchInput
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sh, err := resolveManualShared(ctx, s, in.manualMatchInput)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec, preview, err := s.buildManualRecordWith(ctx, in.Token, sh, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "preview": preview, "category": rec.Category, "title": rec.Title,
		"year": rec.Year, "mediaType": rec.MediaType, "season": rec.Season, "episode": rec.Episode,
		"tmdbId": rec.TMDBID, "targetDir": rec.TargetDir, "targetName": rec.TargetName,
	})
}

type batchManualInput struct {
	Tokens         []string `json:"tokens"`
	SelectAll      bool     `json:"selectAll"`
	Q              string   `json:"q"`
	Path           string   `json:"path"`
	Scope          string   `json:"scope"`
	Status         string   `json:"status"`
	CategoryFilter string   `json:"categoryFilter"`
	Preview        bool     `json:"preview"`
	manualMatchInput
}

func (s *Service) handleOrganizeBatchManualMatch(w http.ResponseWriter, r *http.Request) {
	var in batchManualInput
	if !decodeBody(w, r, &in) {
		return
	}
	tokens := []string{}
	if in.SelectAll {
		list, err := s.st.OrganizeTokensMatching(OrganizeListQuery{
			Q: in.Q, Path: in.Path, Scope: in.Scope, Category: in.CategoryFilter, Status: in.Status,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		tokens = list
	} else {
		seen := map[string]bool{}
		for _, t := range in.Tokens {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			tokens = append(tokens, t)
		}
	}
	if len(tokens) == 0 {
		writeErr(w, http.StatusBadRequest, "请选择要手动整理的记录")
		return
	}
	if len(tokens) > 2000 {
		tokens = tokens[:2000]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	sh, err := resolveManualShared(ctx, s, in.manualMatchInput)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	type previewItem struct {
		Token     string `json:"token"`
		Preview   string `json:"preview,omitempty"`
		Title     string `json:"title,omitempty"`
		MediaType string `json:"mediaType,omitempty"`
		Season    int    `json:"season,omitempty"`
		Episode   int    `json:"episode,omitempty"`
		Error     string `json:"error,omitempty"`
	}
	previews := make([]previewItem, 0, len(tokens))
	errorsList := []string{}
	queued := 0
	for _, token := range tokens {
		rec, preview, berr := s.buildManualRecordWith(ctx, token, sh, !in.Preview)
		if berr != nil {
			errorsList = append(errorsList, token+": "+berr.Error())
			if len(previews) < 50 {
				previews = append(previews, previewItem{Token: token, Error: berr.Error()})
			}
			continue
		}
		if !in.Preview {
			queued++
		}
		if len(previews) < 50 {
			previews = append(previews, previewItem{
				Token: token, Preview: preview, Title: rec.Title, MediaType: rec.MediaType,
				Season: rec.Season, Episode: rec.Episode,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "total": len(tokens), "queued": queued, "previews": previews, "errors": errorsList,
	})
}

func (s *Service) handleBlockedDeleteFull(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := s.playback.DeleteBlockedResource(ctx, token); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var _ = meta.Details{}
