package emby

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/meta"
)

type OrganizeStatus struct {
	Running      bool   `json:"running"`
	Phase        string `json:"phase"`
	LastRunAt    int64  `json:"lastRunAt"`
	NextRetryAt  int64  `json:"nextRetryAt"`
	Processed    int    `json:"processed"`
	Organized    int    `json:"organized"`
	Relinked     int    `json:"relinked"`
	Removed      int    `json:"removed"`
	Skipped      int    `json:"skipped"`
	Pending      int    `json:"pending"`
	Failed       int    `json:"failed"`
	NeedsConfirm int    `json:"needsConfirm"`
	PendingTMDB  int    `json:"pendingTmdb"`
	LastError    string `json:"lastError,omitempty"`
}

type Organizer struct {
	st  *Store
	svc *Service

	runMu   sync.Mutex
	mu      sync.Mutex
	status  OrganizeStatus
	dirty   bool
	trigger chan struct{}
}

func NewOrganizer(st *Store, svc *Service) *Organizer {
	return &Organizer{st: st, svc: svc, trigger: make(chan struct{}, 1)}
}

func (o *Organizer) Status() OrganizeStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := o.status
	st.Pending = o.st.PendingOrganizeCount()
	return st
}

func (o *Organizer) Trigger() {
	select {
	case o.trigger <- struct{}{}:
	default:
	}
}

func (o *Organizer) update(fn func(*OrganizeStatus)) {
	o.mu.Lock()
	fn(&o.status)
	o.mu.Unlock()
}

func (o *Organizer) markDirty() {
	o.mu.Lock()
	o.dirty = true
	o.mu.Unlock()
}

func (o *Organizer) takeDirty() bool {
	o.mu.Lock()
	d := o.dirty
	o.dirty = false
	o.mu.Unlock()
	return d
}

// Start runs the background organizer loop until ctx is canceled.
func (o *Organizer) Start(ctx context.Context) {
	go func() {
		o.st.TMDBGet("__noop__")
		o.st.TMDBCachePrune()
		// Recover any placeholder resources that never got queued (e.g. upgrade).
		o.st.EnqueueUnorganized("startup")
		_, _ = o.st.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at)
			SELECT token,'startup',0,?,? FROM organize_records WHERE status IN ('waiting','pending','pending_tmdb')
			ON CONFLICT(token) DO UPDATE SET next_retry_at=0,updated_at=excluded.updated_at`, time.Now().Unix(), time.Now().Unix())
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-o.trigger:
				o.ProcessOnce(ctx)
			case <-timer.C:
				o.ProcessOnce(ctx)
			}
			next := int64(0)
			if n, err := o.st.NextOrganizeQueueAt(); err == nil {
				next = n
			}
			wait := 5 * time.Second
			if next > 0 {
				if d := time.Until(time.Unix(next, 0)); d > 0 && d < wait {
					wait = d
				}
			}
			if wait < 500*time.Millisecond {
				wait = 500 * time.Millisecond
			}
			timer.Reset(wait)
		}
	}()
}

// ProcessOnce drains due queue items in bounded batches.
func (o *Organizer) ProcessOnce(ctx context.Context) {
	if !o.runMu.TryLock() {
		return
	}
	defer o.runMu.Unlock()
	cfg := o.st.Config()
	if !cfg.OrganizeEnabled || strings.TrimSpace(cfg.OrganizedDir) == "" {
		return
	}
	o.takeDirty()
	o.update(func(s *OrganizeStatus) {
		s.Running = true
		s.Phase = "organizing"
		s.Processed, s.Organized, s.Relinked, s.Removed, s.Skipped = 0, 0, 0, 0, 0
		s.Failed, s.NeedsConfirm, s.PendingTMDB = 0, 0, 0
		s.LastError = ""
	})
	defer func() {
		now := time.Now().Unix()
		changed := o.takeDirty()
		next, _ := o.st.NextOrganizeQueueAt()
		o.update(func(s *OrganizeStatus) {
			s.Running = false
			s.Phase = "idle"
			s.LastRunAt = now
			s.NextRetryAt = next
			s.Pending = o.st.PendingOrganizeCount()
		})
		if changed && cfg.EmbyAutoRefresh && strings.TrimSpace(cfg.BackendURL) != "" && strings.TrimSpace(cfg.EmbyAPIKey) != "" {
			rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := refreshEmby(rctx, cfg)
			cancel()
			if err != nil {
				o.update(func(s *OrganizeStatus) {
					if s.LastError == "" {
						s.LastError = "刷新 Emby 媒体库失败: " + err.Error()
					}
				})
			}
		}
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		items, err := o.st.DueOrganizeQueue(time.Now().Unix(), 50)
		if err != nil {
			o.update(func(s *OrganizeStatus) { s.LastError = err.Error() })
			return
		}
		if len(items) == 0 {
			return
		}
		for _, it := range items {
			if ctx.Err() != nil {
				return
			}
			o.processToken(ctx, it.Token)
			o.update(func(s *OrganizeStatus) { s.Processed++ })
		}
	}
}

func (o *Organizer) retryDelay(retryCount int) time.Duration {
	switch {
	case retryCount <= 1:
		return 10 * time.Second
	case retryCount == 2:
		return 30 * time.Second
	case retryCount == 3:
		return 2 * time.Minute
	case retryCount == 4:
		return 10 * time.Minute
	default:
		return 30 * time.Minute
	}
}

func (o *Organizer) markStatus(rec *OrganizeRecord, status, errMsg string, retry bool) {
	now := time.Now()
	rec.Status = status
	rec.Error = errMsg
	rec.UpdatedAt = now.Unix()
	if retry {
		rec.RetryCount++
		rec.NextRetryAt = now.Add(o.retryDelay(rec.RetryCount)).Unix()
		_ = o.st.SaveOrganizeRecord(*rec)
		o.st.SetOrganizeQueueRetry(rec.Token, rec.NextRetryAt)
		o.update(func(s *OrganizeStatus) {
			s.PendingTMDB++
			if s.LastError == "" {
				s.LastError = errMsg
			}
		})
		return
	}
	rec.NextRetryAt = 0
	_ = o.st.SaveOrganizeRecord(*rec)
	o.st.DeleteOrganizeQueue(rec.Token)
	switch status {
	case "needs_confirm":
		o.update(func(s *OrganizeStatus) { s.NeedsConfirm++ })
	case "failed":
		o.update(func(s *OrganizeStatus) { s.Failed++ })
	}
}

func (o *Organizer) processToken(ctx context.Context, token string) {
	res, err := o.st.ResourceByToken(token)
	if err != nil {
		o.update(func(s *OrganizeStatus) { s.LastError = err.Error() })
		return
	}
	rec, _ := o.st.OrganizeRecordByToken(token)
	oldTargetRel := ""
	if rec != nil {
		oldTargetRel = rec.TargetRel
	}
	if res == nil {
		if rec != nil {
			if err := o.removeOrganizedLink(rec); err == nil && rec.TargetRel != "" {
				o.markDirty()
			}
			_ = o.st.DeleteOrganizeRecord(token)
			o.update(func(s *OrganizeStatus) { s.Removed++ })
		}
		o.st.DeleteOrganizeQueue(token)
		return
	}
	now := time.Now().Unix()
	if rec == nil {
		rec = &OrganizeRecord{Token: token, CreatedAt: now, RulesVersion: o.st.Config().OrganizeRulesVersion}
	}
	// Always refresh source path snapshot from resources.
	rec.AccountID, rec.RootID, rec.CASID, rec.CASPath = res.AccountID, res.RootID, res.CASID, res.CASPath
	rec.SourceRel = res.RelPath
	if strings.TrimSpace(rec.SourceRel) == "" {
		rec.SourceRel = stripCASName(res.CASName)
		if rec.SourceRel == "" {
			rec.SourceRel = res.TargetName
		}
	}
	rec.SourceName = res.CASName
	rec.Token = token
	// Restore a manual TMDB choice saved at resource level even when the
	// organize record was deleted together with the STRM.
	ov, _ := o.st.ResourceOverride(token)
	fromIdentity := false
	if ov == nil {
		ov, _ = o.st.ResourceIdentityOverride(res.AccountID, res.CASID)
		fromIdentity = ov != nil
	}
	if ov != nil && !rec.ManualOverride {
		applyManualOverride(rec, ov)
		if fromIdentity {
			_ = o.st.SaveResourceOverride(*rec)
		}
	} else if rec.ManualOverride && ov == nil {
		_ = o.st.SaveResourceOverride(*rec)
	}

	// Archived or non-playable resources do not keep organized hardlinks.
	blocked, _ := o.st.BlockedByToken(token)
	if blocked != nil && blocked.Status == "active" {
		if err := o.removeOrganizedLink(rec); err != nil {
			o.markStatus(rec, "failed", err.Error(), false)
			return
		}
		if oldTargetRel != "" {
			o.markDirty()
		}
		rec.TargetDir, rec.TargetName, rec.TargetRel = "", "", ""
		rec.TargetDev, rec.TargetIno = 0, 0
		o.markStatus(rec, "blocked", "资源已在和谐资源留档", false)
		return
	}
	if res.Status != "active" || res.STRMPath == "" {
		if err := o.removeOrganizedLink(rec); err != nil {
			o.markStatus(rec, "failed", err.Error(), false)
			return
		}
		if oldTargetRel != "" {
			o.markDirty()
		}
		rec.TargetDir, rec.TargetName, rec.TargetRel = "", "", ""
		rec.TargetDev, rec.TargetIno = 0, 0
		reason := "资源当前不可整理"
		switch {
		case res.Status == "strm_missing":
			reason = "STRM 已删除，等待扫描重建"
		case res.Status == "cas_missing":
			reason = "CAS 文件缺失"
		case res.Status == "cas_deleted":
			reason = "CAS 已手动删除"
		case res.Status == "invalid":
			reason = "CAS 无效"
		}
		o.markStatus(rec, "unavailable", reason, false)
		return
	}

	cfg := o.st.Config()
	rules, err := loadOrganizeRules(cfg.OrganizeRulesJSON)
	if err != nil {
		o.markStatus(rec, "failed", err.Error(), false)
		return
	}
	// Use the monitored root folder (when meaningful) plus the relative folder
	// hierarchy so year/title in a show root folder is not lost.
	rc := recognizeResourceForStore(o.st, res)

	tmdbType := rec.MediaType
	title, origTitle := rec.Title, rec.OriginalTitle
	year, season, episode := rec.Year, rec.Season, rec.Episode
	tmdbID := rec.TMDBID
	genresStr, genreIDsStr, countriesStr, lang := rec.TMDBGenres, rec.TMDBGenreIDs, rec.TMDBCountries, rec.TMDBLanguage
	poster := rec.PosterPath
	matchSource := rec.MatchSource
	genreList := parseGenreIDs(genreIDsStr)

	if rec.ManualOverride {
		if tmdbType == "" {
			tmdbType = rec.TMDBType
		}
		if title == "" {
			title = rec.TMDBTitle
		}
		if matchSource == "" {
			matchSource = "manual"
		}
	} else {
		// Reset auto-match derived fields before re-recognizing.
		rec.ManualOverride = false
		embedded, eerr := extractEmbeddedTMDB(res.CASPath, res.RelPath, res.CASName, res.TargetName, rc.RelPath)
		if eerr != nil {
			o.markStatus(rec, "needs_confirm", eerr.Error(), false)
			return
		}
		var details meta.Details
		if embedded > 0 {
			d, rerr := o.resolveTMDBByID(ctx, embedded, rc.Info.MediaType)
			if rerr != nil {
				o.handleIdentifyError(rec, rerr)
				return
			}
			details = d
			matchSource = "embedded"
		} else {
			titleHint := strings.TrimSpace(rc.Info.Title)
			if titleHint == "" {
				o.markStatus(rec, "needs_confirm", "无法识别媒体标题，请手动匹配 TMDB", false)
				return
			}
			hintType := tmdbHintType(rc.Info.MediaType)
			// Search without a server-side year filter; choose locally from
			// the full candidate list using the parsed filename/folder year.
			results, serr := o.svc.TMDBSearch(ctx, titleHint, 0, hintType)
			if serr != nil {
				o.handleIdentifyError(rec, serr)
				return
			}
			chosen, found, cerr := chooseTMDBCandidate(results, hintType, titleHint, rc.Info.Year)
			if cerr != nil {
				o.markStatus(rec, "needs_confirm", cerr.Error(), false)
				return
			}
			if !found {
				o.markStatus(rec, "needs_confirm", "未匹配到 TMDB 资源，请手动匹配", false)
				return
			}
			d, derr := o.svc.TMDBDetails(ctx, chosen.MediaType, chosen.ID)
			if derr != nil {
				o.handleIdentifyError(rec, derr)
				return
			}
			details = d
			matchSource = "auto"
		}
		tmdbType = details.MediaType
		title = details.Title
		origTitle = details.OriginalTitle
		year = details.Year
		tmdbID = int64(details.ID)
		poster = details.PosterPath
		genresStr, genreIDsStr, countriesStr, lang = formatTMDBDetails(details)
		genreList = details.Genres
		season, episode = rc.Info.Season, rc.Info.Episode
		if tmdbType == "movie" {
			season, episode = 0, 0
		}
	}
	rec.MediaType = tmdbType
	rec.Title = title
	rec.OriginalTitle = origTitle
	rec.Year = year
	rec.Season = season
	rec.Episode = episode
	rec.TMDBID = tmdbID
	rec.TMDBType = tmdbType
	rec.TMDBTitle = title
	rec.TMDBOriginalTitle = origTitle
	rec.TMDBYear = year
	rec.TMDBGenres = genresStr
	rec.TMDBGenreIDs = genreIDsStr
	rec.TMDBCountries = countriesStr
	rec.TMDBLanguage = lang
	rec.PosterPath = poster
	rec.MatchSource = matchSource
	rec.RulesVersion = cfg.OrganizeRulesVersion

	if title == "" {
		o.markStatus(rec, "needs_confirm", "缺少标题，请手动匹配 TMDB", false)
		return
	}
	if tmdbType == "tv" {
		if season <= 0 || episode <= 0 {
			o.markStatus(rec, "needs_confirm", "剧集缺少季/集信息，请手动选择季和集", false)
			return
		}
	} else if tmdbType != "movie" {
		o.markStatus(rec, "needs_confirm", "无法确定电影或剧集类型，请手动选择", false)
		return
	}
	category := classifyByTMDB(rules, tmdbType, genreList, splitCommaList(countriesStr), lang)
	rec.Category = category

	info := media.Info{
		MediaType: tmdbType, Title: title, OriginalTitle: origTitle, Year: year,
		Season: season, Episode: episode, EpisodeEnd: rc.Info.EpisodeEnd,
		IsSpecial: rc.Info.IsSpecial, Part: rc.Info.Part, Date: rc.Info.Date,
		Quality: rc.Info.Quality, Resolution: rc.Info.Resolution, Source: rc.Info.Source,
		Platform: rc.Info.Platform, VideoCodec: rc.Info.VideoCodec, BitDepth: rc.Info.BitDepth,
		HDR: rc.Info.HDR, AudioCodec: rc.Info.AudioCodec, AudioChannels: rc.Info.AudioChannels,
		AudioTag: rc.Info.AudioTag, Edition: rc.Info.Edition, Customization: rc.Info.Customization,
		ReleaseGroup: rc.Info.ReleaseGroup,
	}
	if rec.ManualOverride {
		info.EpisodeEnd = 0
	}
	template := cfg.OrganizeMovieTemplate
	if tmdbType == "tv" {
		template = cfg.OrganizeTVTemplate
	}
	targetRel, err := renderOrganizePath(template, rc.MediaName, info, tmdbID, tmdbType, category, genresStr, countriesStr, lang)
	if err != nil {
		o.markStatus(rec, "failed", "模板渲染失败: "+err.Error(), false)
		return
	}
	if err := validateEmbyPath(tmdbType, targetRel, tmdbType == "tv" && season > 0 && episode > 0); err != nil {
		o.markStatus(rec, "failed", "Emby 命名校验失败: "+err.Error(), false)
		return
	}

	sourceFull, err := safeJoinUnder(cfg.STRMDir, res.STRMPath)
	if err != nil {
		o.markStatus(rec, "failed", "源 STRM 路径无效: "+err.Error(), false)
		return
	}
	srcInfo, err := os.Stat(sourceFull)
	if err != nil {
		if os.IsNotExist(err) {
			if lerr := o.removeOrganizedLink(rec); lerr != nil {
				o.markStatus(rec, "failed", lerr.Error(), false)
				return
			}
			if oldTargetRel != "" {
				o.markDirty()
			}
			rec.TargetDir, rec.TargetName, rec.TargetRel = "", "", ""
			rec.SourceDev, rec.SourceIno, rec.TargetDev, rec.TargetIno = 0, 0, 0, 0
			rec.Status = "waiting"
			rec.Error = "源 STRM 文件缺失，等待扫描重建"
			rec.RetryCount = 0
			rec.NextRetryAt = 0
			rec.UpdatedAt = time.Now().Unix()
			_ = o.st.SaveOrganizeRecord(*rec)
			o.st.DeleteOrganizeQueue(token)
			o.update(func(s *OrganizeStatus) { s.Skipped++ })
			return
		}
		o.markStatus(rec, "failed", "读取源 STRM 失败: "+err.Error(), false)
		return
	}

	// Resolve collisions with other records or unowned files.
	targetRel, existingOwned, err := o.resolveTargetPath(token, cfg.OrganizedDir, targetRel, sourceFull, srcInfo, rec)
	if err != nil {
		o.markStatus(rec, "conflict", err.Error(), false)
		return
	}
	targetFull, err := safeJoinUnder(cfg.OrganizedDir, targetRel)
	if err != nil {
		o.markStatus(rec, "failed", "整理路径无效: "+err.Error(), false)
		return
	}
	if err := os.MkdirAll(filepath.Dir(targetFull), 0o755); err != nil {
		o.markStatus(rec, "failed", "创建整理目录失败: "+err.Error(), false)
		return
	}
	relinked := false
	if !existingOwned {
		tmp := targetFull + ".tmp-" + token[:minInt(8, len(token))]
		_ = os.Remove(tmp)
		if err := os.Link(sourceFull, tmp); err != nil {
			o.markStatus(rec, "failed", hardlinkErr(err), false)
			return
		}
		if err := os.Rename(tmp, targetFull); err != nil {
			_ = os.Remove(tmp)
			o.markStatus(rec, "failed", "移动整理文件失败: "+err.Error(), false)
			return
		}
		relinked = rec.TargetRel != "" && rec.TargetRel != targetRel
	} else {
		relinked = rec.TargetRel != "" && rec.TargetRel != targetRel
	}
	// Remove old target if path changed.
	if rec.TargetRel != "" && rec.TargetRel != targetRel {
		oldFull, oerr := safeJoinUnder(cfg.OrganizedDir, rec.TargetRel)
		if oerr == nil {
			if fi, serr := os.Lstat(oldFull); serr == nil {
				if rec.TargetIno == 0 || inodeMatches(fi, rec.TargetDev, rec.TargetIno) {
					_ = os.Remove(oldFull)
					cleanupEmptyDirs(cfg.OrganizedDir, filepath.Dir(oldFull))
				}
			}
		}
	}
	newFi, err := os.Stat(targetFull)
	if err != nil {
		o.markStatus(rec, "failed", "整理文件创建后不存在", false)
		return
	}
	dev, ino := fileIdentity(newFi)
	sdev, sino := fileIdentity(srcInfo)
	if !inodeMatches(newFi, sdev, sino) {
		o.markStatus(rec, "failed", "整理文件未指向源 STRM 硬链接", false)
		return
	}
	dir := path.Dir(targetRel)
	if dir == "." {
		dir = ""
	}
	rec.TargetDir = dir
	rec.TargetName = path.Base(targetRel)
	rec.TargetRel = targetRel
	rec.SourceDev, rec.SourceIno = sdev, sino
	rec.TargetDev, rec.TargetIno = dev, ino
	rec.Status = "organized"
	rec.Error = ""
	rec.RetryCount = 0
	rec.NextRetryAt = 0
	rec.OrganizedAt = time.Now().Unix()
	rec.UpdatedAt = rec.OrganizedAt
	if err := o.st.SaveOrganizeRecord(*rec); err != nil {
		o.markStatus(rec, "failed", "保存整理记录失败: "+err.Error(), false)
		return
	}
	if oldTargetRel != targetRel || !existingOwned {
		o.markDirty()
	}
	o.st.DeleteOrganizeQueue(token)
	o.update(func(s *OrganizeStatus) {
		s.Organized++
		if relinked {
			s.Relinked++
		}
	})
}

func (o *Organizer) handleIdentifyError(rec *OrganizeRecord, err error) {
	if err == nil {
		return
	}
	kind := tmdbErrorKind(err)
	if kind == "not_found" {
		o.markStatus(rec, "needs_confirm", "TMDB 查询不到对应资源，请手动匹配", false)
		return
	}
	if kind == "auth" || kind == "config" || kind == "transient" || kind == "rate_limit" || kind == "" {
		o.markStatus(rec, "pending_tmdb", "TMDB 暂时不可用，稍后重试: "+err.Error(), true)
		return
	}
	o.markStatus(rec, "needs_confirm", err.Error(), false)
}

func tmdbHintType(mediaType string) string {
	switch mediaType {
	case "movie":
		return "movie"
	case "tv", "anime", "variety":
		return "tv"
	default:
		return ""
	}
}

func (o *Organizer) resolveTMDBByID(ctx context.Context, id int, hintMediaType string) (meta.Details, error) {
	order := []string{"movie", "tv"}
	if hintMediaType == "tv" || hintMediaType == "anime" || hintMediaType == "variety" {
		order = []string{"tv", "movie"}
	}
	var found []meta.Details
	var lastErr error
	for _, typ := range order {
		d, err := o.svc.TMDBDetails(ctx, typ, id)
		if err != nil {
			lastErr = err
			if tmdbErrorKind(err) == "not_found" {
				continue
			}
			return meta.Details{}, err
		}
		found = append(found, d)
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		return meta.Details{}, errors.New("该 TMDB ID 同时存在电影和剧集，请手动选择类型")
	}
	if lastErr != nil {
		return meta.Details{}, lastErr
	}
	return meta.Details{}, fmt.Errorf("TMDB HTTP 404: TMDB ID %d 不存在", id)
}

func chooseTMDBCandidate(results []meta.SearchResult, hintType, titleHint string, year int) (meta.SearchResult, bool, error) {
	if len(results) == 0 {
		return meta.SearchResult{}, false, nil
	}
	filtered := make([]meta.SearchResult, 0, len(results))
	for _, r := range results {
		if hintType != "" && r.MediaType != hintType {
			continue
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return meta.SearchResult{}, false, nil
	}
	// Prefer exact-title matches so substring hits (e.g. "功夫女足" when the
	// title is "功夫") are not treated as the same show/movie. Falls back to the
	// full type-filtered list when TMDB returns titles in another language.
	if th := meta.NormalizeTitle(titleHint); th != "" {
		exact := make([]meta.SearchResult, 0, len(filtered))
		for _, r := range filtered {
			if meta.NormalizeTitle(r.Title) == th || meta.NormalizeTitle(r.OriginalTitle) == th {
				exact = append(exact, r)
			}
		}
		if len(exact) > 0 {
			filtered = exact
		}
	}
	if year > 0 {
		exact := make([]meta.SearchResult, 0, len(filtered))
		for _, r := range filtered {
			if r.Year == year {
				exact = append(exact, r)
			}
		}
		if len(exact) == 1 {
			return exact[0], true, nil
		}
		if len(exact) > 1 {
			return meta.SearchResult{}, false, fmt.Errorf("同名作品存在多个同一年份（%d）的 TMDB 候选，请手动选择", year)
		}
		if len(filtered) == 1 && filtered[0].Year == 0 {
			return filtered[0], true, nil
		}
		return meta.SearchResult{}, false, fmt.Errorf("文件年份 %d 未匹配到 TMDB 候选年份（%s），请手动选择", year, tmdbCandidateYears(filtered))
	}
	if len(filtered) == 1 {
		return filtered[0], true, nil
	}
	return meta.SearchResult{}, false, errors.New("同名作品存在多个 TMDB 候选，请结合年份或手动选择")
}

func tmdbCandidateYears(results []meta.SearchResult) string {
	seen := map[int]bool{}
	var years []string
	for _, r := range results {
		if r.Year <= 0 || seen[r.Year] {
			continue
		}
		seen[r.Year] = true
		years = append(years, strconv.Itoa(r.Year))
	}
	if len(years) == 0 {
		return "未知"
	}
	return strings.Join(years, "、")
}

func formatTMDBDetails(d meta.Details) (genresStr, genreIDsStr, countriesStr, lang string) {
	names := make([]string, 0, len(d.Genres))
	ids := make([]string, 0, len(d.Genres))
	for _, g := range d.Genres {
		names = append(names, g.Name)
		ids = append(ids, strconv.Itoa(g.ID))
	}
	return strings.Join(names, ","), strings.Join(ids, ","), strings.Join(d.OriginCountries, ","), d.OriginalLanguage
}

func parseGenreIDs(raw string) []meta.Genre {
	parts := splitCommaList(raw)
	out := make([]meta.Genre, 0, len(parts))
	for _, p := range parts {
		id, err := strconv.Atoi(p)
		if err == nil && id > 0 {
			out = append(out, meta.Genre{ID: id})
		}
	}
	return out
}

func splitCommaList(raw string) []string {
	out := []string{}
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fileIdentity(fi os.FileInfo) (int64, int64) {
	if fi == nil {
		return 0, 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int64(st.Dev), int64(st.Ino)
	}
	return 0, 0
}

func inodeMatches(fi os.FileInfo, dev, ino int64) bool {
	if fi == nil || dev == 0 || ino == 0 {
		return false
	}
	d, i := fileIdentity(fi)
	return d == dev && i == ino
}

func hardlinkErr(err error) string {
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "cross-device") || strings.Contains(low, "invalid cross-device link") || strings.Contains(low, "exdev") {
		return "整理目录必须与 STRM 目录位于同一文件系统，无法创建硬链接: " + err.Error()
	}
	return "创建硬链接失败: " + err.Error()
}

func (o *Organizer) resolveTargetPath(token, organizedDir, targetRel, sourceFull string, srcInfo os.FileInfo, rec *OrganizeRecord) (string, bool, error) {
	base := strings.TrimSuffix(targetRel, ".strm")
	try := 0
	for {
		candidate := targetRel
		if try > 0 {
			suffix := token
			if len(suffix) > 8 {
				suffix = suffix[:8]
			}
			if try > 1 {
				suffix += "-" + strconv.Itoa(try)
			}
			candidate = base + " - " + suffix + ".strm"
		}
		// DB collision with another resource.
		var owner string
		err := o.st.db.QueryRow(`SELECT token FROM organize_records WHERE target_rel=? AND token<>? AND target_rel<>'' LIMIT 1`, candidate, token).Scan(&owner)
		if err == nil && owner != "" {
			try++
			continue
		}
		full, err := safeJoinUnder(organizedDir, candidate)
		if err != nil {
			return "", false, err
		}
		fi, serr := os.Lstat(full)
		if os.IsNotExist(serr) {
			return candidate, false, nil
		}
		if serr != nil {
			return "", false, serr
		}
		if _, ok := fi.Sys().(*syscall.Stat_t); ok && os.SameFile(fi, srcInfo) {
			return candidate, true, nil
		}
		if rec != nil && candidate == rec.TargetRel && inodeMatches(fi, rec.TargetDev, rec.TargetIno) && rec.TargetIno != 0 {
			return candidate, true, nil
		}
		try++
		if try > 100 {
			return "", false, errors.New("无法找到可用的整理目标路径")
		}
	}
}

func (o *Organizer) removeOrganizedLink(rec *OrganizeRecord) error {
	if rec == nil || rec.TargetRel == "" {
		return nil
	}
	cfg := o.st.Config()
	if strings.TrimSpace(cfg.OrganizedDir) == "" {
		return nil
	}
	full, err := safeJoinUnder(cfg.OrganizedDir, rec.TargetRel)
	if err != nil {
		return err
	}
	fi, statErr := os.Lstat(full)
	if os.IsNotExist(statErr) {
		cleanupEmptyDirs(cfg.OrganizedDir, filepath.Dir(full))
		return nil
	}
	if statErr != nil {
		return statErr
	}
	if rec.TargetIno != 0 && !inodeMatches(fi, rec.TargetDev, rec.TargetIno) {
		return fmt.Errorf("整理目标文件已被外部修改，跳过删除: %s", rec.TargetRel)
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	cleanupEmptyDirs(cfg.OrganizedDir, filepath.Dir(full))
	return nil
}

func cleanupEmptyDirs(root, start string) {
	rootClean := filepath.Clean(root)
	dir := filepath.Clean(start)
	for dir != rootClean && strings.HasPrefix(dir, rootClean+string(filepath.Separator)) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// RemoveAndDeleteResource removes a resource, its archive record and its
// organized hardlink after the caller has deleted the cloud CAS/local STRM.
func (o *Organizer) RemoveAndDeleteResource(token string) error {
	rec, err := o.st.OrganizeRecordByToken(token)
	if err != nil {
		return err
	}
	if rec != nil {
		if err := o.removeOrganizedLink(rec); err != nil {
			return err
		}
	}
	return o.st.DeleteResourceAndBlocked(token)
}

// DetachForSTRMDelete removes the organized hardlink and cleans empty
// organize directories while preserving a manual TMDB override.
func (o *Organizer) DetachForSTRMDelete(token string) error {
	rec, err := o.st.OrganizeRecordByToken(token)
	if err != nil {
		return err
	}
	if rec == nil {
		return nil
	}
	if rec.ManualOverride {
		if err := o.st.SaveResourceOverride(*rec); err != nil {
			return err
		}
	}
	return o.removeOrganizedLink(rec)
}

func applyManualOverride(rec *OrganizeRecord, ov *OrganizeRecord) {
	rec.MediaType = ov.MediaType
	rec.Title = ov.Title
	rec.OriginalTitle = ov.OriginalTitle
	rec.Year = ov.Year
	rec.Season = ov.Season
	rec.Episode = ov.Episode
	rec.TMDBID = ov.TMDBID
	rec.TMDBType = ov.TMDBType
	rec.TMDBTitle = ov.TMDBTitle
	rec.TMDBOriginalTitle = ov.TMDBOriginalTitle
	rec.TMDBYear = ov.TMDBYear
	rec.TMDBGenres = ov.TMDBGenres
	rec.TMDBGenreIDs = ov.TMDBGenreIDs
	rec.TMDBCountries = ov.TMDBCountries
	rec.TMDBLanguage = ov.TMDBLanguage
	rec.PosterPath = ov.PosterPath
	rec.MatchSource = "manual"
	rec.ManualOverride = true
	rec.Category = ov.Category
	if ov.RulesVersion > 0 {
		rec.RulesVersion = ov.RulesVersion
	}
}

// RemoveLinkForToken removes any organized hardlink for a token and marks the record.
func (o *Organizer) RemoveLinkForToken(token, status, reason string) error {
	rec, err := o.st.OrganizeRecordByToken(token)
	if err != nil || rec == nil {
		return err
	}
	if err := o.removeOrganizedLink(rec); err != nil {
		return err
	}
	rec.TargetDev, rec.TargetIno = 0, 0
	rec.Status = status
	rec.Error = reason
	rec.UpdatedAt = time.Now().Unix()
	return o.st.SaveOrganizeRecord(*rec)
}
