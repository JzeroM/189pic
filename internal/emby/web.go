package emby

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/media"
	"golang.org/x/crypto/bcrypt"
)

//go:embed ui/*
var uiFS embed.FS

const sessionCookie = "189pic_emby_session"

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func decodeBody(w http.ResponseWriter, r *http.Request, out any) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(out); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request, key string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue(key)), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "ID 无效")
		return 0, false
	}
	return id, true
}

func (s *Service) signSession(exp int64) string {
	cfg := s.st.Config()
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp, 10)))
	mac := hmac.New(sha256.New, []byte(cfg.SessionSecret))
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	parts := strings.SplitN(c.Value, ".", 2)
	if len(parts) != 2 {
		return false
	}
	cfg := s.st.Config()
	mac := hmac.New(sha256.New, []byte(cfg.SessionSecret))
	mac.Write([]byte(parts[0]))
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(want)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	exp, err := strconv.ParseInt(string(raw), 10, 64)
	return err == nil && time.Now().Unix() <= exp
}

func (s *Service) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(r) {
			writeErr(w, http.StatusUnauthorized, "未登录")
			return
		}
		next(w, r)
	}
}

func (s *Service) accountView(a Account) map[string]any {
	return map[string]any{
		"id": a.ID, "name": a.Name, "remark": a.Remark, "username": a.Username,
		"status": a.Status, "lastError": a.LastError, "lastCheckAt": a.LastCheckAt,
		"isDefault": a.IsDefault, "loggedIn": a.Token != nil && strings.TrimSpace(a.Token.SessionKey) != "",
		"hasToken":  a.Token != nil && strings.TrimSpace(a.Token.SessionKey) != "",
		"createdAt": a.CreatedAt, "updatedAt": a.UpdatedAt,
	}
}

func (s *Service) settingsView(cfg Config) map[string]any {
	return map[string]any{
		"playBaseUrl": cfg.PlayBaseURL, "backendUrl": cfg.BackendURL,
		"embyApiKey": "", "hasEmbyApiKey": strings.TrimSpace(cfg.EmbyAPIKey) != "",
		"embyAutoRefresh": cfg.EmbyAutoRefresh, "embyStrictStream": cfg.EmbyStrictStream, "tempDir": cfg.TempDir,
		"strmDir": cfg.STRMDir, "scanIntervalMinutes": cfg.ScanIntervalMin,
		"requestIntervalMs": cfg.RequestIntervalMS, "maxDirsPerScan": cfg.MaxDirsPerScan,
		"maxRequestsPerScan": cfg.MaxRequestsScan, "maxScanSeconds": cfg.MaxScanSeconds,
		"tianyiExtraHosts": cfg.TianyiExtraHosts, "strictDirectHost": cfg.StrictDirectHost,
		"embyPathMap": cfg.EmbyPathMap, "adminPort": s.adminPort, "clientPort": s.clientPort,
		"localIPs":              LocalIPs(),
		"directUrlCacheSeconds": cfg.DirectURLCacheSec,
		"tmdbApiKey":            "", "hasTmdbApiKey": strings.TrimSpace(cfg.TMDBAPIKey) != "",
		"tmdbProxy": cfg.Proxy.URL, "tmdbLanguage": cfg.TMDBLanguage,
		"tmdbApiBase": cfg.TMDBAPIBase, "tmdbImageBase": cfg.TMDBImageBase,
		"proxy":           map[string]any{"url": cfg.Proxy.URL, "useForTMDB": cfg.Proxy.UseForTMDB},
		"organizeEnabled": cfg.OrganizeEnabled, "organizedDir": cfg.OrganizedDir,
		"organizeMovieTemplate": cfg.OrganizeMovieTemplate, "organizeTvTemplate": cfg.OrganizeTVTemplate,
		"organizeRulesJson": cfg.OrganizeRulesJSON, "organizeRulesVersion": cfg.OrganizeRulesVersion,
	}
}

func (s *Service) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "189pic-emby", "adminPort": s.adminPort})
	})
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/me", s.auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "adminPort": s.adminPort, "clientPort": s.clientPort})
	}))
	mux.HandleFunc("GET /api/status", s.auth(s.handleStatus))
	mux.HandleFunc("GET /api/playback/logs", s.auth(s.handlePlaybackLogs))
	mux.HandleFunc("POST /api/playback/logs/clear", s.auth(s.handlePlaybackLogsClear))
	mux.HandleFunc("GET /api/settings", s.auth(s.handleGetSettings))
	mux.HandleFunc("PUT /api/settings", s.auth(s.handlePutSettings))
	mux.HandleFunc("POST /api/emby/test", s.auth(s.handleEmbyTest))
	mux.HandleFunc("GET /api/accounts", s.auth(s.handleAccounts))
	mux.HandleFunc("POST /api/accounts", s.auth(s.handleAccountCreate))
	mux.HandleFunc("PUT /api/accounts/{id}", s.auth(s.handleAccountUpdate))
	mux.HandleFunc("DELETE /api/accounts/{id}", s.auth(s.handleAccountDelete))
	mux.HandleFunc("POST /api/accounts/{id}/test", s.auth(s.handleAccountTest))
	mux.HandleFunc("POST /api/accounts/{id}/default", s.auth(s.handleAccountDefault))
	mux.HandleFunc("POST /api/accounts/{id}/qr/start", s.auth(s.handleAccountQRStart))
	mux.HandleFunc("POST /api/accounts/{id}/qr/poll", s.auth(s.handleAccountQRPoll))
	mux.HandleFunc("GET /api/roots", s.auth(s.handleRoots))
	mux.HandleFunc("POST /api/roots", s.auth(s.handleRootCreate))
	mux.HandleFunc("PUT /api/roots/{id}", s.auth(s.handleRootUpdate))
	mux.HandleFunc("DELETE /api/roots/{id}", s.auth(s.handleRootDelete))
	mux.HandleFunc("POST /api/scan", s.auth(s.handleScanStart))
	mux.HandleFunc("POST /api/scan/pause", s.auth(func(w http.ResponseWriter, r *http.Request) {
		s.scanner.SetPaused(true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.scanner.Status()})
	}))
	mux.HandleFunc("POST /api/scan/resume", s.auth(func(w http.ResponseWriter, r *http.Request) {
		s.scanner.SetPaused(false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.scanner.Status()})
	}))
	mux.HandleFunc("GET /api/resources", s.auth(s.handleResources))
	mux.HandleFunc("POST /api/resources/{token}/delete-strm", s.auth(s.handleResourceDeleteSTRM))
	mux.HandleFunc("POST /api/resources/batch-delete-strm", s.auth(s.handleResourceBatchDeleteSTRM))
	mux.HandleFunc("GET /api/blocked", s.auth(s.handleBlocked))
	mux.HandleFunc("POST /api/blocked/{token}/recheck", s.auth(s.handleBlockedRecheck))
	mux.HandleFunc("POST /api/blocked/{token}/delete", s.auth(s.handleBlockedDeleteFull))
	mux.HandleFunc("GET /api/tianyi/browse", s.auth(s.handleTianyiBrowse))
	mux.HandleFunc("POST /api/tianyi/mkdir", s.auth(s.handleTianyiMkdir))
	mux.HandleFunc("POST /api/tmdb/test", s.auth(s.handleTMDBTest))
	mux.HandleFunc("GET /api/tmdb/search", s.auth(s.handleTMDBSearch))
	mux.HandleFunc("GET /api/tmdb/tv/{id}/seasons", s.auth(s.handleTMDBSeasons))
	mux.HandleFunc("GET /api/tmdb/image", s.auth(s.handleTMDBImage))
	mux.HandleFunc("GET /api/organize/records", s.auth(s.handleOrganizeRecords))
	mux.HandleFunc("POST /api/organize/records/{token}/reorganize", s.auth(s.handleOrganizeOne))
	mux.HandleFunc("POST /api/organize/records/{token}/manual-match", s.auth(s.handleOrganizeManualMatch))
	mux.HandleFunc("POST /api/organize/records/{token}/delete", s.auth(s.handleOrganizeDelete))
	mux.HandleFunc("POST /api/organize/batch-manual-match", s.auth(s.handleOrganizeBatchManualMatch))
	mux.HandleFunc("POST /api/organize/batch-delete", s.auth(s.handleOrganizeBatchDelete))
	mux.HandleFunc("POST /api/organize/reorganize", s.auth(s.handleOrganizeBatch))
	mux.HandleFunc("POST /api/organize/preview", s.auth(s.handleOrganizePreview))
	mux.HandleFunc("POST /api/organize/run", s.auth(s.handleOrganizeRun))
	mux.HandleFunc("POST /api/organize/verify", s.auth(s.handleOrganizeVerify))

	// Playback content endpoint is exposed on the management/STRM port.
	mux.HandleFunc("/play/", s.playback.ServePlayback)
	mux.HandleFunc("/", s.handleStatic)
	return mux
}

func (s *Service) handleStatic(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p == "" || p == "." {
		p = "index.html"
	}
	data, err := fs.ReadFile(uiFS, "ui/"+p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(p, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case strings.HasSuffix(p, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	_, _ = w.Write(data)
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	cfg := s.st.Config()
	if bcrypt.CompareHashAndPassword([]byte(cfg.AdminPasswordHash), []byte(in.Password)) != nil {
		writeErr(w, http.StatusUnauthorized, "密码错误")
		return
	}
	exp := time.Now().Add(7 * 24 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: s.signSession(exp), Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 7 * 24 * 3600})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	writeJSON(w, http.StatusOK, map[string]any{
		"scan": s.scanner.Status(), "counts": s.st.Counts(),
		"settings": s.settingsView(cfg), "accounts": len(mustAccounts(s.st)),
		"organize": s.organizer.Status(), "organizeSummary": s.st.OrganizeSummary(),
		"tmdb": s.tmdbStatusView(),
	})
}

func mustAccounts(st *Store) []Account {
	list, _ := st.Accounts()
	return list
}

func (s *Service) handlePlaybackLogs(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("after")), 10, 64)
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	items := s.proxy.PlayLogs(after, limit)
	last := after
	if len(items) > 0 {
		last = items[len(items)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "last": last, "strict": s.st.Config().EmbyStrictStream,
	})
}

func (s *Service) handlePlaybackLogsClear(w http.ResponseWriter, r *http.Request) {
	s.proxy.ClearPlayLogs()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// validateProxyURL checks a proxy URL from the settings form. Empty means
// direct connection. Only http/https/socks5 schemes are supported.
func validateProxyURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("代理地址格式无效，应为 http://host:port 或 socks5://host:port")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5":
	default:
		return "", errors.New("代理协议仅支持 http、https、socks5")
	}
	return raw, nil
}

func (s *Service) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsView(s.st.Config()))
}

func (s *Service) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlayBaseURL       *string `json:"playBaseUrl"`
		BackendURL        *string `json:"backendUrl"`
		EmbyAPIKey        *string `json:"embyApiKey"`
		ClearEmbyAPIKey   bool    `json:"clearEmbyApiKey"`
		EmbyAutoRefresh   *bool   `json:"embyAutoRefresh"`
		EmbyStrictStream  *bool   `json:"embyStrictStream"`
		TempDir           *string `json:"tempDir"`
		STRMDir           *string `json:"strmDir"`
		ScanIntervalMin   *int    `json:"scanIntervalMinutes"`
		RequestIntervalMS *int    `json:"requestIntervalMs"`
		MaxDirsPerScan    *int    `json:"maxDirsPerScan"`
		MaxRequestsScan   *int    `json:"maxRequestsPerScan"`
		MaxScanSeconds    *int    `json:"maxScanSeconds"`
		TianyiExtraHosts  *string `json:"tianyiExtraHosts"`
		StrictDirectHost  *bool   `json:"strictDirectHost"`
		EmbyPathMap       *string `json:"embyPathMap"`
		DirectURLCacheSec *int    `json:"directUrlCacheSeconds"`
		TMDBAPIKey        *string `json:"tmdbApiKey"`
		ClearTMDBAPIKey   bool    `json:"clearTmdbApiKey"`
		TMDBProxy         *string `json:"tmdbProxy"`
		TMDBLanguage      *string `json:"tmdbLanguage"`
		TMDBAPIBase       *string `json:"tmdbApiBase"`
		TMDBImageBase     *string `json:"tmdbImageBase"`
		Proxy             *struct {
			URL        string `json:"url"`
			UseForTMDB bool   `json:"useForTMDB"`
		} `json:"proxy"`
		OrganizeEnabled   *bool   `json:"organizeEnabled"`
		OrganizedDir      *string `json:"organizedDir"`
		MovieTemplate     *string `json:"organizeMovieTemplate"`
		TVTemplate        *string `json:"organizeTvTemplate"`
		OrganizeRulesJSON *string `json:"organizeRulesJson"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	old := s.st.Config()
	next := old
	if in.PlayBaseURL != nil {
		u, err := NormalizeBaseURL(*in.PlayBaseURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.PlayBaseURL = u
	}
	if in.BackendURL != nil {
		u, err := s.ValidateBackendURL(*in.BackendURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.BackendURL = u
	}
	if in.EmbyAPIKey != nil {
		next.EmbyAPIKey = strings.TrimSpace(*in.EmbyAPIKey)
	}
	if in.ClearEmbyAPIKey {
		next.EmbyAPIKey = ""
	}
	if in.EmbyAutoRefresh != nil {
		next.EmbyAutoRefresh = *in.EmbyAutoRefresh
	}
	if in.EmbyStrictStream != nil {
		next.EmbyStrictStream = *in.EmbyStrictStream
	}
	if in.TempDir != nil {
		td := strings.TrimSpace(*in.TempDir)
		if td == "" || td == "/" {
			writeErr(w, http.StatusBadRequest, "天翼临时目录不能为空或根目录")
			return
		}
		next.TempDir = "/" + strings.Trim(td, "/")
	}
	if in.STRMDir != nil && strings.TrimSpace(*in.STRMDir) != "" {
		next.STRMDir = strings.TrimSpace(*in.STRMDir)
	}
	if in.ScanIntervalMin != nil {
		if *in.ScanIntervalMin < 1 {
			writeErr(w, http.StatusBadRequest, "扫描间隔至少 1 分钟")
			return
		}
		next.ScanIntervalMin = *in.ScanIntervalMin
	}
	if in.RequestIntervalMS != nil {
		if *in.RequestIntervalMS < 0 {
			writeErr(w, http.StatusBadRequest, "请求间隔不能为负数")
			return
		}
		next.RequestIntervalMS = *in.RequestIntervalMS
	}
	if in.MaxDirsPerScan != nil {
		if *in.MaxDirsPerScan < 1 {
			writeErr(w, http.StatusBadRequest, "每轮目录数预算至少 1")
			return
		}
		next.MaxDirsPerScan = *in.MaxDirsPerScan
	}
	if in.MaxRequestsScan != nil {
		if *in.MaxRequestsScan < 1 {
			writeErr(w, http.StatusBadRequest, "每轮请求数预算至少 1")
			return
		}
		next.MaxRequestsScan = *in.MaxRequestsScan
	}
	if in.MaxScanSeconds != nil {
		if *in.MaxScanSeconds < 10 {
			writeErr(w, http.StatusBadRequest, "每轮扫描时间预算至少 10 秒")
			return
		}
		next.MaxScanSeconds = *in.MaxScanSeconds
	}
	if in.TianyiExtraHosts != nil {
		next.TianyiExtraHosts = strings.TrimSpace(*in.TianyiExtraHosts)
	}
	if in.StrictDirectHost != nil {
		next.StrictDirectHost = *in.StrictDirectHost
	}
	if in.EmbyPathMap != nil {
		next.EmbyPathMap = strings.TrimSpace(*in.EmbyPathMap)
	}
	if in.DirectURLCacheSec != nil {
		if *in.DirectURLCacheSec < 0 || *in.DirectURLCacheSec > 43200 {
			writeErr(w, http.StatusBadRequest, "直链缓存时间需在 0～43200 秒（12 小时）之间")
			return
		}
		next.DirectURLCacheSec = *in.DirectURLCacheSec
	}
	if in.TMDBAPIKey != nil {
		next.TMDBAPIKey = strings.TrimSpace(*in.TMDBAPIKey)
	}
	if in.ClearTMDBAPIKey {
		next.TMDBAPIKey = ""
	}
	if in.TMDBProxy != nil {
		// Legacy single-field TMDB proxy input: map it onto the structured
		// proxy config so old clients keep working (empty clears the proxy).
		u, err := validateProxyURL(*in.TMDBProxy)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.Proxy = ProxyConfig{URL: u, UseForTMDB: u != ""}
	}
	if in.TMDBLanguage != nil {
		lang := strings.TrimSpace(*in.TMDBLanguage)
		if lang == "" {
			lang = "zh-CN"
		}
		next.TMDBLanguage = lang
	}
	if in.TMDBAPIBase != nil {
		base := strings.TrimSpace(*in.TMDBAPIBase)
		if base != "" {
			if u, err := url.Parse(base); err != nil || u.Scheme == "" || u.Host == "" {
				writeErr(w, http.StatusBadRequest, "TMDB API 替代地址无效，应为 http(s)://host[/3]")
				return
			}
		}
		next.TMDBAPIBase = base
	}
	if in.TMDBImageBase != nil {
		base := strings.TrimSpace(*in.TMDBImageBase)
		if base != "" {
			if u, err := url.Parse(base); err != nil || u.Scheme == "" || u.Host == "" {
				writeErr(w, http.StatusBadRequest, "TMDB 图片替代地址无效，应为 http(s)://host[/t/p]")
				return
			}
		}
		next.TMDBImageBase = base
	}
	if in.Proxy != nil {
		u, err := validateProxyURL(in.Proxy.URL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.Proxy = ProxyConfig{URL: u, UseForTMDB: in.Proxy.UseForTMDB}
	}
	if in.OrganizeEnabled != nil {
		next.OrganizeEnabled = *in.OrganizeEnabled
	}
	if in.OrganizedDir != nil {
		od := strings.TrimSpace(*in.OrganizedDir)
		if od == "" {
			writeErr(w, http.StatusBadRequest, "整理输出目录不能为空")
			return
		}
		next.OrganizedDir = od
	}
	if in.MovieTemplate != nil {
		tpl := strings.TrimSpace(*in.MovieTemplate)
		if err := validateOrganizeTemplate(tpl, "movie"); err != nil {
			writeErr(w, http.StatusBadRequest, "电影整理模板无效: "+err.Error())
			return
		}
		next.OrganizeMovieTemplate = tpl
	}
	if in.TVTemplate != nil {
		tpl := strings.TrimSpace(*in.TVTemplate)
		if err := validateOrganizeTemplate(tpl, "tv"); err != nil {
			writeErr(w, http.StatusBadRequest, "剧集整理模板无效: "+err.Error())
			return
		}
		next.OrganizeTVTemplate = tpl
	}
	if in.OrganizeRulesJSON != nil {
		raw := strings.TrimSpace(*in.OrganizeRulesJSON)
		if _, err := loadOrganizeRules(raw); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.OrganizeRulesJSON = raw
	}
	rulesChanged := next.OrganizeMovieTemplate != old.OrganizeMovieTemplate ||
		next.OrganizeTVTemplate != old.OrganizeTVTemplate ||
		next.OrganizeRulesJSON != old.OrganizeRulesJSON ||
		next.OrganizedDir != old.OrganizedDir || next.OrganizeEnabled != old.OrganizeEnabled
	if rulesChanged {
		if next.OrganizeRulesVersion <= 0 {
			next.OrganizeRulesVersion = 1
		}
		next.OrganizeRulesVersion++
	}
	tmdbChanged := next.TMDBAPIKey != old.TMDBAPIKey || next.TMDBProxy != old.TMDBProxy ||
		next.TMDBAPIBase != old.TMDBAPIBase || next.TMDBImageBase != old.TMDBImageBase ||
		next.Proxy != old.Proxy
	if err := s.st.SaveConfig(func(c *Config) { *c = next }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tmdbChanged {
		s.tmdbRuntime.mu.Lock()
		s.tmdbRuntime.authError = ""
		s.tmdbRuntime.blockedUntil = time.Time{}
		s.tmdbRuntime.consecutive = 0
		s.tmdbRuntime.lastError = ""
		s.tmdbRuntime.mu.Unlock()
		s.st.RequeueOrganizeByStatus([]string{"pending_tmdb", "needs_confirm", "failed"}, "tmdb_config_changed")
		if s.organizer != nil {
			s.organizer.Trigger()
		}
	}
	rewritten := 0
	if next.PlayBaseURL != old.PlayBaseURL || next.STRMDir != old.STRMDir {
		rewritten, _ = s.rebuildAllSTRM()
		rulesChanged = true
	}
	if rulesChanged {
		if next.OrganizeEnabled {
			s.st.EnqueueAllOrganize("rules_changed")
		}
		if s.organizer != nil {
			s.organizer.Trigger()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": s.settingsView(next), "rewritten": rewritten})
}

func validateOrganizeTemplate(tpl, mediaType string) error {
	if strings.TrimSpace(tpl) == "" {
		return errors.New("模板不能为空")
	}
	info := media.Info{MediaType: mediaType, Title: "示例片名", Year: 2024, Season: 1, Episode: 1}
	if mediaType == "movie" {
		info.Season, info.Episode = 0, 0
	}
	rel, err := renderOrganizePath(tpl, "测试视频.mkv", info, 12345, mediaType, "华语电影", "剧情", "CN", "zh")
	if err != nil {
		return err
	}
	return validateEmbyPath(mediaType, rel, mediaType == "tv")
}

func (s *Service) rebuildAllSTRM() (int, int) {
	cfg := s.st.Config()
	base, err := NormalizeBaseURL(cfg.PlayBaseURL)
	if err != nil {
		return 0, 0
	}
	resources, _ := s.st.Resources()
	count := 0
	for _, r := range resources {
		if r.Token == "" || r.STRMPath == "" {
			continue
		}
		if r.Status == "cas_deleted" || r.Status == "invalid" {
			continue
		}
		if err := writeSTRM(cfg.STRMDir, r.STRMPath, base, r.Token); err == nil {
			count++
		}
	}
	return count, 0
}

func (s *Service) handleEmbyTest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	info, err := TestEmbyConnection(ctx, s.st.Config())
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Emby 连接失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info})
}

func (s *Service) handleAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.Accounts()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, s.accountView(a))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleAccountCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string `json:"name"`
		Remark string `json:"remark"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "账号名称不能为空")
		return
	}
	a := Account{Name: name, Remark: strings.TrimSpace(in.Remark)}
	id, err := s.st.SaveAccount(&a)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.Account(id)
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "account": s.accountView(*got)})
}

func (s *Service) handleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	a, err := s.st.Account(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	var in struct {
		Name   string `json:"name"`
		Remark string `json:"remark"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if n := strings.TrimSpace(in.Name); n != "" {
		a.Name = n
	}
	if in.Remark != "" {
		a.Remark = strings.TrimSpace(in.Remark)
	}
	if _, err := s.st.SaveAccount(a); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.Account(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": s.accountView(*got)})
}

func (s *Service) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if s.scanner.Status().Running {
		writeErr(w, http.StatusConflict, "扫描运行中，暂不能删除账号")
		return
	}
	if err := s.st.DeleteAccount(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.accounts.Invalidate(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleAccountDefault(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.st.SetDefaultAccount(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleAccountTest(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if err := s.accounts.Test(ctx, id); err != nil {
		writeErr(w, http.StatusBadRequest, "测试失败: "+err.Error())
		return
	}
	a, _ := s.st.Account(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": s.accountView(*a)})
}

func (s *Service) handleAccountQRStart(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	image, err := s.accounts.StartQR(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"image": image})
}

func (s *Service) handleAccountQRPoll(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	state, err := s.accounts.PollQR(ctx, id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": state.Status, "message": state.Message, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": state.Status, "message": state.Message, "account": state.Account})
}

func rootView(r Root) map[string]any {
	return map[string]any{"id": r.ID, "accountId": r.AccountID, "name": r.Name, "remotePath": r.RemotePath,
		"localSubdir": r.LocalSubdir, "exclude": r.Exclude, "enabled": r.Enabled, "createdAt": r.CreatedAt, "updatedAt": r.UpdatedAt}
}

func validateRoot(r *Root, st *Store) error {
	if r.AccountID <= 0 {
		return errors.New("请选择天翼账号")
	}
	if _, err := st.Account(r.AccountID); err != nil {
		return errors.New("所选天翼账号不存在")
	}
	r.RemotePath = "/" + strings.Trim(strings.TrimSpace(r.RemotePath), "/")
	if r.RemotePath == "/" {
		return errors.New("监控根目录不能是天翼根目录")
	}
	r.LocalSubdir = strings.Trim(path.Clean("/"+strings.TrimSpace(r.LocalSubdir)), "/")
	if strings.Contains(r.LocalSubdir, "..") {
		return errors.New("本地子目录无效")
	}
	if r.LocalSubdir == "." {
		r.LocalSubdir = ""
	}
	if strings.TrimSpace(r.Name) == "" {
		r.Name = path.Base(r.RemotePath)
	}
	return nil
}

func (s *Service) handleRoots(w http.ResponseWriter, r *http.Request) {
	list, _ := s.st.Roots()
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		out = append(out, rootView(x))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleRootCreate(w http.ResponseWriter, r *http.Request) {
	var in Root
	if !decodeBody(w, r, &in) {
		return
	}
	if err := validateRoot(&in, s.st); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.st.SaveRoot(&in)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.Root(id)
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "root": rootView(*got)})
}

func (s *Service) handleRootUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	old, err := s.st.Root(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "监控目录不存在")
		return
	}
	var in Root
	if !decodeBody(w, r, &in) {
		return
	}
	in.ID = id
	in.CreatedAt = old.CreatedAt
	if err := validateRoot(&in, s.st); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.st.SaveRoot(&in); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.Root(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "root": rootView(*got)})
}

func (s *Service) handleRootDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.st.DeleteRoot(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleScanStart(w http.ResponseWriter, r *http.Request) {
	if !s.TriggerScanAsync() {
		writeErr(w, http.StatusConflict, "扫描正在运行")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

func (s *Service) resourceView(r Resource, ex ResourceExtra) map[string]any {
	cfg := s.st.Config()
	full := ""
	if r.STRMPath != "" {
		if p, err := safeJoinUnder(cfg.STRMDir, r.STRMPath); err == nil {
			full = p
		}
	}
	return map[string]any{
		"accountId": r.AccountID, "casId": r.CASID, "rootId": r.RootID, "casPath": r.CASPath,
		"casName": r.CASName, "targetName": r.TargetName, "size": r.Size, "sliceSize": r.SliceSize,
		"effectiveSliceSize": r.EffectiveSlice, "sliceSource": r.SliceSource, "strmPath": r.STRMPath,
		"strmFullPath": full, "token": r.Token, "status": r.Status, "strmManualDeleted": r.STRMManualDeleted,
		"relPath": r.RelPath, "metadataLoaded": strings.TrimSpace(r.MD5) != "" && r.EffectiveSlice > 0,
		"lastSeenAt": r.LastSeenAt, "updatedAt": r.UpdatedAt,
		"category": ex.Category, "tmdbTitle": ex.TMDBTitle, "targetRel": ex.TargetRel,
		"matchSource": ex.MatchSource, "organizeStatus": ex.OrgStatus, "organizedAt": ex.OrganizedAt,
		"year": ex.Year, "mediaType": ex.MediaType,
	}
}

func (s *Service) handleResources(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))
	res, err := s.st.ResourcesPage(ResourceListQuery{
		Page: page, PageSize: pageSize, Q: q.Get("q"), Path: q.Get("path"), Scope: q.Get("scope"),
		Status: q.Get("status"), Category: q.Get("category"), Sort: q.Get("sort"), Order: q.Get("order"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]map[string]any, 0, len(res.Items))
	for _, x := range res.Items {
		items = append(items, s.resourceView(x, res.Extras[x.Token]))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": res.Total, "page": res.Page, "pageSize": res.PageSize,
	})
}

func (s *Service) handleResourceDeleteSTRM(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if err := s.playback.DeleteSTRM(token); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.refreshEmbyAfterOrganizeDelete(1)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleResourceBatchDeleteSTRM(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tokens    []string `json:"tokens"`
		SelectAll bool     `json:"selectAll"`
		Q         string   `json:"q"`
		Path      string   `json:"path"`
		Scope     string   `json:"scope"`
		Status    string   `json:"status"`
		Category  string   `json:"category"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	tokens := []string{}
	if in.SelectAll {
		list, err := s.st.ResourceTokensMatching(ResourceListQuery{
			Q: in.Q, Path: in.Path, Scope: in.Scope, Status: in.Status, Category: in.Category,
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
		writeErr(w, http.StatusBadRequest, "请选择要删除 STRM 的资源")
		return
	}
	if len(tokens) > 2000 {
		tokens = tokens[:2000]
	}
	deleted := 0
	errs := []string{}
	for _, token := range tokens {
		if err := s.playback.DeleteSTRM(token); err != nil {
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

func (s *Service) handleBlocked(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.BlockedItems()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cfg := s.st.Config()
	out := make([]map[string]any, 0, len(list))
	for _, b := range list {
		full := ""
		if b.STRMPath != "" {
			if p, err := safeJoinUnder(cfg.STRMDir, b.STRMPath); err == nil {
				full = p
			}
		}
		out = append(out, map[string]any{"token": b.Token, "accountId": b.AccountID, "casId": b.CASID, "casPath": b.CASPath,
			"targetName": b.TargetName, "strmPath": b.STRMPath, "strmFullPath": full, "reason": b.Reason,
			"attempts": b.Attempts, "firstFailedAt": b.FirstFailedAt, "lastFailedAt": b.LastFailedAt, "status": b.Status})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleBlockedRecheck(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := s.playback.RecheckBlocked(ctx, token); err != nil {
		writeErr(w, http.StatusBadRequest, "重新检测失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "检测通过，资源可正常播放"})
}

type tianyiDirEntry struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	IsDir bool   `json:"isDir"`
}

func (s *Service) tianyiBrowseAccount(accountID int64) (int64, Cloud, error) {
	if accountID <= 0 {
		a, err := s.st.DefaultAccount()
		if err != nil || a == nil {
			return 0, nil, errors.New("请先添加天翼账号")
		}
		accountID = a.ID
	}
	if _, err := s.st.Account(accountID); err != nil {
		return 0, nil, errors.New("天翼账号不存在")
	}
	if err := s.accounts.CheckLoggedIn(accountID); err != nil {
		return 0, nil, err
	}
	cl, err := s.cloudFor(accountID)
	if err != nil {
		return 0, nil, err
	}
	return accountID, cl, nil
}

func parseOptionalID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0, errors.New("账号 ID 无效")
	}
	return id, nil
}

func (s *Service) handleTianyiBrowse(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseOptionalID(r.URL.Query().Get("accountId"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, cl, err := s.tianyiBrowseAccount(accountID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	fid := strings.TrimSpace(r.URL.Query().Get("fid"))
	if rawPath := strings.TrimSpace(r.URL.Query().Get("path")); rawPath != "" {
		if !strings.HasPrefix(rawPath, "/") {
			rawPath = "/" + rawPath
		}
		resolved, rerr := cl.ResolveDir(ctx, rawPath)
		if rerr != nil {
			writeErr(w, http.StatusBadRequest, "目录不存在: "+rawPath)
			return
		}
		fid = resolved
	}
	if fid == "" {
		fid = cloud189.RootID
	}
	entries, lerr := cl.List(ctx, fid)
	if lerr != nil {
		writeErr(w, http.StatusBadGateway, "读取天翼目录失败: "+lerr.Error())
		return
	}
	out := make([]tianyiDirEntry, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		out = append(out, tianyiDirEntry{Name: e.Name, ID: e.ID, IsDir: true})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleTianyiMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID int64  `json:"accountId"`
		Path      string `json:"path"`
		Name      string `json:"name"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		writeErr(w, http.StatusBadRequest, "文件夹名称无效")
		return
	}
	_, cl, err := s.tianyiBrowseAccount(in.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	parent := "/" + strings.Trim(strings.TrimSpace(in.Path), "/")
	if parent == "/" {
		parent = ""
	}
	full := path.Join(parent, name)
	if !strings.HasPrefix(full, "/") {
		full = "/" + full
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	id, err := cl.EnsureDir(ctx, full)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "创建天翼目录失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "path": full})
}

// small helper used in tests/UI naming without leaking cas package elsewhere
func CASDefaults() string { return cas.Cloud189 }
