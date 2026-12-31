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
	TMDBID    int64  `json:"tmdbId"`
	MediaType string `json:"mediaType"`
	Season    int    `json:"season"`
	Episode   int    `json:"episode"`
}

func (s *Service) buildManualRecord(ctx context.Context, token string, in manualMatchInput, persist bool) (*OrganizeRecord, string, error) {
	token = strings.TrimSpace(token)
	res, err := s.st.ResourceByToken(token)
	if err != nil {
		return nil, "", err
	}
	if res == nil {
		return nil, "", errors.New("资源不存在")
	}
	if in.TMDBID <= 0 {
		return nil, "", errors.New("请选择 TMDB 匹配结果")
	}
	mediaType := strings.ToLower(strings.TrimSpace(in.MediaType))
	if mediaType != "movie" && mediaType != "tv" {
		return nil, "", errors.New("媒体类型必须是电影或剧集")
	}
	if mediaType == "tv" && (in.Season < 0 || in.Episode <= 0) {
		return nil, "", errors.New("剧集必须选择季和集")
	}
	if mediaType == "tv" && in.Season == 0 {
		return nil, "", errors.New("季不能为 0（特别篇除外，请选择有效季）")
	}
	details, err := s.TMDBDetails(ctx, mediaType, int(in.TMDBID))
	if err != nil {
		return nil, "", fmt.Errorf("获取 TMDB 详情失败: %w", err)
	}
	cfg := s.st.Config()
	rules, err := loadOrganizeRules(cfg.OrganizeRulesJSON)
	if err != nil {
		return nil, "", err
	}
	rc := recognizeResourceForStore(s.st, res)
	now := time.Now().Unix()
	rec, _ := s.st.OrganizeRecordByToken(token)
	if rec == nil {
		rec = &OrganizeRecord{Token: token, CreatedAt: now, SourceRel: rc.RelPath, SourceName: res.CASName}
	}
	// Always refresh the stable CAS identity so the identity-level override is
	// saved against the current account/cas even when the record pre-existed
	// with stale or empty identity fields.
	rec.AccountID, rec.RootID, rec.CASID, rec.CASPath = res.AccountID, res.RootID, res.CASID, res.CASPath
	genresStr, genreIDsStr, countriesStr, lang := formatTMDBDetails(details)
	category := classifyByTMDB(rules, mediaType, details.Genres, details.OriginCountries, details.OriginalLanguage)
	rec.MediaType = mediaType
	rec.Title = details.Title
	rec.OriginalTitle = details.OriginalTitle
	rec.Year = details.Year
	rec.Season = in.Season
	rec.Episode = in.Episode
	if mediaType == "movie" {
		rec.Season, rec.Episode = 0, 0
	}
	rec.TMDBID = int64(details.ID)
	rec.TMDBType = mediaType
	rec.TMDBTitle = details.Title
	rec.TMDBOriginalTitle = details.OriginalTitle
	rec.TMDBYear = details.Year
	rec.TMDBGenres = genresStr
	rec.TMDBGenreIDs = genreIDsStr
	rec.TMDBCountries = countriesStr
	rec.TMDBLanguage = lang
	rec.PosterPath = details.PosterPath
	rec.MatchSource = "manual"
	rec.ManualOverride = true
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
	// Render preview without touching the filesystem.
	info := media.Info{
		MediaType: mediaType, Title: details.Title, OriginalTitle: details.OriginalTitle, Year: details.Year,
		Season: rec.Season, Episode: rec.Episode,
		Quality: rc.Info.Quality, Resolution: rc.Info.Resolution, Source: rc.Info.Source,
		Platform: rc.Info.Platform, VideoCodec: rc.Info.VideoCodec, HDR: rc.Info.HDR,
		AudioCodec: rc.Info.AudioCodec, AudioChannels: rc.Info.AudioChannels, AudioTag: rc.Info.AudioTag,
		Edition: rc.Info.Edition, Customization: rc.Info.Customization, ReleaseGroup: rc.Info.ReleaseGroup,
	}
	tpl := cfg.OrganizeMovieTemplate
	if mediaType == "tv" {
		tpl = cfg.OrganizeTVTemplate
	}
	preview, perr := renderOrganizePath(tpl, rc.MediaName, info, rec.TMDBID, mediaType, category, genresStr, countriesStr, lang)
	if perr != nil {
		return nil, "", fmt.Errorf("生成整理路径失败: %w", perr)
	}
	if verr := validateEmbyPath(mediaType, preview, mediaType == "tv" && rec.Season > 0 && rec.Episode > 0); verr != nil {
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
	rec, preview, err := s.buildManualRecord(ctx, token, in, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "record": rec, "preview": preview})
}

func (s *Service) handleOrganizePreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token     string `json:"token"`
		TMDBID    int64  `json:"tmdbId"`
		MediaType string `json:"mediaType"`
		Season    int    `json:"season"`
		Episode   int    `json:"episode"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if in.TMDBID > 0 {
		rec, preview, err := s.buildManualRecord(ctx, in.Token, manualMatchInput{
			TMDBID: in.TMDBID, MediaType: in.MediaType, Season: in.Season, Episode: in.Episode,
		}, false)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "preview": preview, "category": rec.Category, "title": rec.Title,
			"year": rec.Year, "mediaType": rec.MediaType, "season": rec.Season, "episode": rec.Episode,
			"tmdbId": rec.TMDBID, "targetDir": rec.TargetDir, "targetName": rec.TargetName,
		})
		return
	}
	rec, err := s.st.OrganizeRecordByToken(strings.TrimSpace(in.Token))
	if err != nil || rec == nil {
		writeErr(w, http.StatusNotFound, "整理记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "preview": rec.TargetRel, "category": rec.Category, "title": rec.Title,
		"year": rec.Year, "mediaType": rec.MediaType, "season": rec.Season, "episode": rec.Episode,
		"tmdbId": rec.TMDBID, "targetDir": rec.TargetDir, "targetName": rec.TargetName,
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
