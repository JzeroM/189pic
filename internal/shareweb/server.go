// Package shareweb is the standalone share-save module's admin UI/API.
package shareweb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/backup"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/resource"
	"github.com/JzeroM/189pic/internal/share"
	"github.com/JzeroM/189pic/internal/store"
	"golang.org/x/crypto/bcrypt"
)

//go:embed ui/*
var uiFS embed.FS

// Server is the standalone share module HTTP server.
type Server struct {
	st       *store.Store
	logs     *logx.Hub
	manager  *share.Manager
	backup   *backup.Service
	resource *resource.Service
	secret   []byte
	mux      *http.ServeMux

	qmu            sync.Mutex
	quark          *quark.Client
	qclients       map[int64]*quark.Client
	localDefaultID int64
	tokMu          sync.Mutex
	tokens         map[string]shareToken

	tmdbBase      string
	tmdbImageBase string
	cleanupMu     sync.Mutex

	browseMu       sync.Mutex
	browseCache    map[string]browseCacheEntry
	browseInflight map[string]*browseInflight

	gateMu            sync.Mutex
	gateJobsCache     []gateJob
	gateJobsCacheSet  bool
	gateJobsExpires   time.Time
	gateJobsCall      chan struct{}
	gateProgressCache map[string]gateProgressCacheEntry
	gateProgressCalls map[string]*gateProgressCall
}

type shareToken struct {
	stoken string
	exp    time.Time
}

// New creates a share web server and starts the share scheduler.
func New(st *store.Store, logs *logx.Hub) *Server {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	s := &Server{
		st: st, logs: logs, secret: secret, mux: http.NewServeMux(),
		tokens: map[string]shareToken{}, qclients: map[int64]*quark.Client{},
	}
	st.CleanupLegacyLocalPlaceholder()
	_, _ = st.EnsureDefaultTransferNode()
	_, _ = st.RecoverStaleSourceCleanupTasks(0, "上次清理中断，已自动恢复重试")
	s.ReloadQuark()
	_ = st.EnsureBuiltinTemplates()
	s.backup = backup.NewService(st, logs, backup.ModuleBench)
	s.resource = resource.New(st)
	s.manager = share.New(st, logs, s.Quark)
	s.manager.SetAccountResolver(s.QuarkFor)
	s.manager.SetOnCheck(func(id int64) {
		s.invalidateGateProgressCache()
		go s.reconcileShareCleanups(id, false)
	})
	go s.cleanupLoop()
	s.resource.SetProxyResolver(s.resourceProxyFor)
	s.routes()
	return s
}

// resourceProxyFor returns the global proxy for a source type. Only Telegram
// resource search currently supports the proxy; all other sources stay direct.
func (s *Server) resourceProxyFor(sourceType string) string {
	if sourceType != resource.TypeTelegram {
		return ""
	}
	cfg := s.st.Config()
	if cfg.Proxy.UseForTelegram {
		return cfg.Proxy.URL
	}
	return ""
}

// BackupService exposes the backup service to the process entrypoint.
func (s *Server) BackupService() *backup.Service { return s.backup }

// ReloadQuark rebuilds the default local Quark client from the account table
// (its cookie mirrors the legacy QuarkCookie setting at migration).
func (s *Server) ReloadQuark() {
	defaultID, _ := s.st.EnsureDefaultLocalQuarkAccount()
	cookie := ""
	if defaultID > 0 {
		if a, err := s.st.CloudAccount(defaultID); err == nil && a != nil {
			cookie = a.Cookie
		}
	}
	q := quark.New(quark.Options{
		Cookie: cookie,
		OnCookie: func(c string) {
			if defaultID > 0 {
				_ = s.st.SetCloudAccountQuarkCookie(defaultID, c)
			}
		},
	})
	s.qmu.Lock()
	s.quark = q
	s.localDefaultID = defaultID
	if s.qclients == nil {
		s.qclients = map[int64]*quark.Client{}
	}
	delete(s.qclients, defaultID)
	s.qmu.Unlock()
}

// Quark returns the default local Quark client.
func (s *Server) Quark() *quark.Client {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	return s.quark
}

// QuarkFor returns the local Quark client bound to accountID. Zero or the
// default account id returns the primary client (keeps test bases attached).
func (s *Server) QuarkFor(accountID int64) *quark.Client {
	if accountID <= 0 {
		return s.Quark()
	}
	s.qmu.Lock()
	if accountID == s.localDefaultID && s.quark != nil {
		q := s.quark
		s.qmu.Unlock()
		return q
	}
	if q := s.qclients[accountID]; q != nil {
		s.qmu.Unlock()
		return q
	}
	s.qmu.Unlock()
	a, err := s.st.CloudAccount(accountID)
	if err != nil || a.Provider != "local_quark" {
		return nil
	}
	q := quark.New(quark.Options{
		Cookie: a.Cookie,
		OnCookie: func(c string) {
			_ = s.st.SetCloudAccountQuarkCookie(accountID, c)
		},
	})
	if base := s.Quark().TestBase(); base != "" {
		q.SetTestBase(base)
	}
	s.qmu.Lock()
	if accountID == s.localDefaultID {
		// Default account edited elsewhere: refresh primary client.
		s.quark = q
	}
	s.qclients[accountID] = q
	s.qmu.Unlock()
	return q
}

// invalidateQuarkAccount drops a cached account client after edits/deletes.
func (s *Server) invalidateQuarkAccount(id int64) {
	s.qmu.Lock()
	delete(s.qclients, id)
	isDefault := id == s.localDefaultID
	s.qmu.Unlock()
	if isDefault {
		s.ReloadQuark()
	}
}

// SetTMDBBases overrides TMDB API/image hosts (tests).
func (s *Server) SetTMDBBases(apiBase, imageBase string) {
	s.tmdbBase = apiBase
	s.tmdbImageBase = imageBase
}

func (s *Server) tmdb() *meta.TMDBClient {
	cfg := s.st.Config()
	key := strings.TrimSpace(cfg.TMDBAPIKey)
	if key == "" {
		return nil
	}
	proxy := ""
	if cfg.Proxy.UseForTMDB {
		proxy = cfg.Proxy.URL
	}
	c := meta.NewTMDBClient(key, proxy)
	apiBase := strings.TrimSpace(cfg.TMDBAPIBase)
	if s.tmdbBase != "" {
		apiBase = s.tmdbBase
	}
	if apiBase != "" {
		c.SetBase(apiBase)
	}
	imageBase := strings.TrimSpace(cfg.TMDBImageBase)
	if s.tmdbImageBase != "" {
		imageBase = s.tmdbImageBase
	}
	if imageBase != "" {
		c.SetImageBase(imageBase)
	}
	return c
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) routes() {
	sub, _ := fs.Sub(uiFS, "ui")
	static := http.FileServer(http.FS(sub))
	noStore := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		static.ServeHTTP(w, r)
	})
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	s.mux.HandleFunc("POST /api/login", s.login)
	s.mux.HandleFunc("POST /api/logout", s.logout)
	s.mux.HandleFunc("GET /api/me", s.auth(s.me))

	s.mux.HandleFunc("GET /api/backup/export", s.auth(s.backup.HandleExport))
	s.mux.HandleFunc("POST /api/backup/import", s.auth(s.backup.HandleImport))
	s.mux.HandleFunc("GET /api/backup/webdav", s.auth(s.backup.HandleWebDAVGet))
	s.mux.HandleFunc("PUT /api/backup/webdav", s.auth(s.backup.HandleWebDAVPut))
	s.mux.HandleFunc("POST /api/backup/webdav/test", s.auth(s.backup.HandleWebDAVTest))
	s.mux.HandleFunc("POST /api/backup/webdav/list", s.auth(s.backup.HandleWebDAVList))
	s.mux.HandleFunc("POST /api/backup/webdav/mkdir", s.auth(s.backup.HandleWebDAVMkdir))
	s.mux.HandleFunc("POST /api/backup/webdav/sync", s.auth(s.backup.HandleWebDAVSync))

	s.mux.HandleFunc("GET /api/settings", s.auth(s.getSettings))
	s.mux.HandleFunc("PUT /api/settings", s.auth(s.saveSettings))
	s.mux.HandleFunc("GET /api/dedupe-priority", s.auth(s.getDedupePriority))
	s.mux.HandleFunc("PUT /api/dedupe-priority", s.auth(s.saveDedupePriority))
	s.mux.HandleFunc("POST /api/dedupe-priority/reset", s.auth(s.resetDedupePriority))
	s.mux.HandleFunc("POST /api/password", s.auth(s.changePassword))
	s.mux.HandleFunc("POST /api/tmdb/test", s.auth(s.testTMDB))
	s.mux.HandleFunc("GET /api/transfer/jobs", s.auth(s.transferJobs))
	s.mux.HandleFunc("POST /api/transfer/jobs", s.auth(s.transferCreateJob))
	s.mux.HandleFunc("GET /api/transfer/jobs/{id}", s.auth(s.transferGetJob))
	s.mux.HandleFunc("PUT /api/transfer/jobs/{id}", s.auth(s.transferUpdateJob))
	s.mux.HandleFunc("DELETE /api/transfer/jobs/{id}", s.auth(s.transferDeleteJob))
	s.mux.HandleFunc("POST /api/transfer/jobs/{id}/run", s.auth(s.transferRunJob))
	s.mux.HandleFunc("POST /api/transfer/jobs/{id}/stop", s.auth(s.transferStopJob))
	s.mux.HandleFunc("POST /api/transfer/jobs/{id}/files/retry", s.auth(s.transferRetryFile))
	s.mux.HandleFunc("POST /api/transfer/jobs/{id}/files/abandon", s.auth(s.transferAbandonFile))
	s.mux.HandleFunc("POST /api/transfer/jobs/{id}/forget", s.auth(s.transferForgetJob))
	s.mux.HandleFunc("GET /api/transfer/jobs/{id}/runs", s.auth(s.transferJobRuns))
	s.mux.HandleFunc("GET /api/transfer/jobs/{id}/logs", s.auth(s.transferJobLogs))
	s.mux.HandleFunc("GET /api/transfer/snapshots", s.auth(s.transferSnapshots))
	s.mux.HandleFunc("GET /api/transfer/snapshots/{id}", s.auth(s.transferSnapshotGet))
	s.mux.HandleFunc("POST /api/transfer/snapshots/batch-delete", s.auth(s.transferSnapshotsBatchDelete))
	s.mux.HandleFunc("DELETE /api/transfer/snapshots/{id}", s.auth(s.transferSnapshotDelete))
	s.mux.HandleFunc("GET /api/transfer/browse", s.auth(s.transferBrowse))

	s.mux.HandleFunc("GET /api/nodes", s.auth(s.listNodes))
	s.mux.HandleFunc("POST /api/nodes", s.auth(s.createNode))
	s.mux.HandleFunc("PUT /api/nodes/{id}", s.auth(s.updateNode))
	s.mux.HandleFunc("DELETE /api/nodes/{id}", s.auth(s.deleteNode))
	s.mux.HandleFunc("POST /api/nodes/{id}/test", s.auth(s.testNode))
	s.mux.HandleFunc("GET /api/nodes/{id}/transfer-settings", s.auth(s.nodeTransferSettingsGet))
	s.mux.HandleFunc("PUT /api/nodes/{id}/transfer-settings", s.auth(s.nodeTransferSettingsPut))
	s.mux.HandleFunc("GET /api/accounts", s.auth(s.listAccounts))
	s.mux.HandleFunc("POST /api/accounts", s.auth(s.createAccount))
	s.mux.HandleFunc("PUT /api/accounts/{id}", s.auth(s.updateAccount))
	s.mux.HandleFunc("DELETE /api/accounts/{id}", s.auth(s.deleteAccount))
	s.mux.HandleFunc("POST /api/accounts/{id}/test", s.auth(s.testAccount))
	s.mux.HandleFunc("POST /api/accounts/{id}/default", s.auth(s.setDefaultAccount))
	s.mux.HandleFunc("GET /api/tmdb/search", s.auth(s.tmdbSearch))
	s.mux.HandleFunc("GET /api/tmdb/tv/{id}/seasons", s.auth(s.tmdbSeasons))
	s.mux.HandleFunc("GET /api/tmdb/image", s.auth(s.tmdbImage))

	s.mux.HandleFunc("GET /api/browse", s.auth(s.browse))
	s.mux.HandleFunc("POST /api/quark/mkdir", s.auth(s.mkdir))
	s.mux.HandleFunc("POST /api/quark/rename-dir", s.auth(s.renameDir))
	s.mux.HandleFunc("POST /api/shares/browse", s.auth(s.browseShare))

	s.mux.HandleFunc("GET /api/shares", s.auth(s.listShares))
	s.mux.HandleFunc("GET /api/shares/gate-status", s.auth(s.listShareGateStatus))
	s.mux.HandleFunc("POST /api/shares", s.auth(s.createShare))
	s.mux.HandleFunc("PUT /api/shares/{id}", s.auth(s.updateShare))
	s.mux.HandleFunc("DELETE /api/shares/{id}", s.auth(s.deleteShare))
	s.mux.HandleFunc("POST /api/shares/{id}/check", s.auth(s.checkShare))
	s.mux.HandleFunc("POST /api/shares/{id}/stop", s.auth(s.stopShare))
	s.mux.HandleFunc("POST /api/shares/{id}/reset", s.auth(s.resetShare))
	s.mux.HandleFunc("POST /api/shares/{id}/complete", s.auth(s.completeShare))

	s.mux.HandleFunc("GET /api/resource/sources", s.auth(s.listResourceSources))
	s.mux.HandleFunc("POST /api/resource/sources", s.auth(s.createResourceSource))
	s.mux.HandleFunc("PUT /api/resource/sources/{id}", s.auth(s.updateResourceSource))
	s.mux.HandleFunc("DELETE /api/resource/sources/{id}", s.auth(s.deleteResourceSource))
	s.mux.HandleFunc("POST /api/resource/sources/{id}/test", s.auth(s.testResourceSource))
	s.mux.HandleFunc("POST /api/resource/sources/{id}/sync", s.auth(s.syncResourceSource))
	s.mux.HandleFunc("POST /api/resource/search", s.auth(s.searchResources))

	s.mux.HandleFunc("POST /api/rename/template/preview", s.auth(s.templatePreview))
	s.mux.HandleFunc("POST /api/media/recognize", s.auth(s.recognizeMedia))

	s.mux.HandleFunc("GET /api/templates", s.auth(s.listTemplates))
	s.mux.HandleFunc("POST /api/templates", s.auth(s.createTemplate))
	s.mux.HandleFunc("PUT /api/templates/{id}", s.auth(s.updateTemplate))
	s.mux.HandleFunc("DELETE /api/templates/{id}", s.auth(s.deleteTemplate))
	s.mux.HandleFunc("POST /api/templates/{id}/copy", s.auth(s.copyTemplate))
	s.mux.HandleFunc("PUT /api/templates/{id}/enabled", s.auth(s.setTemplateEnabled))
	s.mux.HandleFunc("GET /api/templates/export", s.auth(s.exportTemplates))
	s.mux.HandleFunc("POST /api/templates/import", s.auth(s.importTemplates))

	s.mux.HandleFunc("GET /api/snapshots", s.auth(s.listSnapshots))
	s.mux.HandleFunc("GET /api/snapshots/{id}", s.auth(s.getSnapshot))
	s.mux.HandleFunc("DELETE /api/snapshots/{id}", s.auth(s.deleteSnapshot))

	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusNotFound, "接口不存在")
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			noStore.ServeHTTP(w, r)
			return
		}
		if f, err := sub.Open(strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			f.Close()
			noStore.ServeHTTP(w, r)
			return
		}
		r.URL.Path = "/"
		noStore.ServeHTTP(w, r)
	})
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(r) {
			writeErr(w, http.StatusUnauthorized, "请先登录")
			return
		}
		next(w, r)
	}
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie("q2s_session")
	if err != nil {
		return false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return false
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(parts[0]))
	if !hmac.Equal([]byte(parts[1]), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	exp, err := strconv.ParseInt(string(raw), 10, 64)
	return err == nil && time.Now().Unix() <= exp
}

func (s *Server) setSession(w http.ResponseWriter) {
	exp := time.Now().Add(7 * 24 * time.Hour).Unix()
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp, 10)))
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(payload))
	http.SetCookie(w, &http.Cookie{
		Name: "q2s_session", Value: payload + "." + hex.EncodeToString(mac.Sum(nil)),
		Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 7 * 24 * 3600,
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	cfg := s.st.Config()
	if bcrypt.CompareHashAndPassword([]byte(cfg.AdminPasswordHash), []byte(req.Password)) != nil {
		writeErr(w, http.StatusUnauthorized, "密码错误")
		return
	}
	s.setSession(w)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "q2s_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) }

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	cfg := s.st.Config()
	if bcrypt.CompareHashAndPassword([]byte(cfg.AdminPasswordHash), []byte(req.Current)) != nil {
		writeErr(w, http.StatusBadRequest, "当前密码错误")
		return
	}
	if len(req.New) < 4 {
		writeErr(w, http.StatusBadRequest, "新密码至少 4 位")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.New), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.st.UpdateConfig(func(c *store.Config) { c.AdminPasswordHash = string(hash) }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// --- settings ---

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

// validateTMDBBase accepts an empty value (reset to official hosts) or an
// http(s) base URL such as https://api.tmdb.example/3.
func validateTMDBBase(raw, errMsg string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New(errMsg)
	}
	return raw, nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	writeJSON(w, map[string]any{
		"tmdbApiKey":    cfg.TMDBAPIKey,
		"tmdbApiBase":   cfg.TMDBAPIBase,
		"tmdbImageBase": cfg.TMDBImageBase,
		"proxy": map[string]any{
			"url":            cfg.Proxy.URL,
			"useForTMDB":     cfg.Proxy.UseForTMDB,
			"useForTelegram": cfg.Proxy.UseForTelegram,
		},
		"metaProxy":   cfg.Proxy.URL,
		"globalCron":  cfg.GlobalCron,
		"washBytes":   normalizeWashBytes(cfg.WashBytes),
		"defaultExts": "mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso",
	})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TMDBAPIKey    *string `json:"tmdbApiKey"`
		TMDBAPIBase   *string `json:"tmdbApiBase"`
		TMDBImageBase *string `json:"tmdbImageBase"`
		MetaProxy     *string `json:"metaProxy"`
		Proxy         *struct {
			URL            string `json:"url"`
			UseForTMDB     bool   `json:"useForTMDB"`
			UseForTelegram bool   `json:"useForTelegram"`
		} `json:"proxy"`
		GlobalCron *string `json:"globalCron"`
		WashBytes  *int64  `json:"washBytes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	tmdbAPIBase := ""
	if req.TMDBAPIBase != nil {
		base, err := validateTMDBBase(strings.TrimSpace(*req.TMDBAPIBase), "TMDB API 替代地址无效，应为 http(s)://host[/3]")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		tmdbAPIBase = base
		req.TMDBAPIBase = &tmdbAPIBase
	}
	tmdbImageBase := ""
	if req.TMDBImageBase != nil {
		base, err := validateTMDBBase(strings.TrimSpace(*req.TMDBImageBase), "TMDB 图片替代地址无效，应为 http(s)://host[/t/p]")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		tmdbImageBase = base
		req.TMDBImageBase = &tmdbImageBase
	}
	old := s.st.Config()
	var newProxy store.ProxyConfig
	hasProxy := false
	if req.Proxy != nil {
		u, err := validateProxyURL(req.Proxy.URL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		newProxy = store.ProxyConfig{URL: u, UseForTMDB: req.Proxy.UseForTMDB, UseForTelegram: req.Proxy.UseForTelegram}
		hasProxy = true
	} else if req.MetaProxy != nil {
		u, err := validateProxyURL(*req.MetaProxy)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		newProxy = store.ProxyConfig{URL: u, UseForTMDB: u != "", UseForTelegram: false}
		hasProxy = true
	}
	globalCronChanged := false
	if req.GlobalCron != nil {
		expr := strings.TrimSpace(*req.GlobalCron)
		if expr != "" {
			norm, err := share.NormalizeCron(expr)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "全局定时表达式无效: "+err.Error())
				return
			}
			expr = norm
		}
		*req.GlobalCron = expr
		globalCronChanged = expr != old.GlobalCron
	}
	if err := s.st.UpdateConfig(func(c *store.Config) {
		if req.TMDBAPIKey != nil {
			c.TMDBAPIKey = strings.TrimSpace(*req.TMDBAPIKey)
		}
		if req.TMDBAPIBase != nil {
			c.TMDBAPIBase = *req.TMDBAPIBase
		}
		if req.TMDBImageBase != nil {
			c.TMDBImageBase = *req.TMDBImageBase
		}
		if hasProxy {
			c.Proxy = newProxy
			c.MetaProxy = ""
		}
		if req.GlobalCron != nil {
			c.GlobalCron = *req.GlobalCron
		}
		if req.WashBytes != nil {
			c.WashBytes = normalizeWashBytes(*req.WashBytes)
		}
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if globalCronChanged || (req.GlobalCron != nil) {
		s.manager.ReloadScheduler()
	}
	resp := map[string]any{"ok": true}
	if req.WashBytes != nil {
		cfg := s.st.Config()
		syncErrors := s.pushWashBytesToNodes(normalizeWashBytes(cfg.WashBytes))
		resp["washBytes"] = normalizeWashBytes(cfg.WashBytes)
		if len(syncErrors) > 0 {
			resp["washSyncErrors"] = syncErrors
		}
	}
	writeJSON(w, resp)
}

func normalizeWashBytes(n int64) int64 {
	const minWash, maxWash, defWash int64 = 19, 1 << 20, 4096
	if n == 0 {
		return defWash
	}
	if n < minWash {
		return minWash
	}
	if n > maxWash {
		return maxWash
	}
	return n
}

func (s *Server) pushWashBytesToNodes(washBytes int64) []string {
	nodes, err := s.st.TransferNodes()
	if err != nil {
		return []string{err.Error()}
	}
	var errs []string
	body, _ := json.Marshal(map[string]any{"washBytes": washBytes})
	for _, n := range nodes {
		if !n.Enabled {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		status, raw, err := callNodeRaw(ctx, &n, http.MethodPut, "/api/integration/v1/settings/wash", body)
		cancel()
		if err != nil {
			errs = append(errs, n.Name+": "+err.Error())
		} else if status != http.StatusOK {
			errs = append(errs, n.Name+": "+strings.TrimSpace(string(raw)))
		}
	}
	return errs
}

func (s *Server) testTMDB(w http.ResponseWriter, r *http.Request) {
	client := s.tmdb()
	if client == nil {
		writeErr(w, http.StatusBadRequest, "未配置 TMDB API Key")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := client.Test(ctx); err != nil {
		writeErr(w, http.StatusBadRequest, "TMDB 连接失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) requireTMDB(w http.ResponseWriter) *meta.TMDBClient {
	client := s.tmdb()
	if client == nil {
		writeErr(w, http.StatusBadRequest, "未配置 TMDB API Key（请到设置页填写）")
		return nil
	}
	return client
}

func (s *Server) tmdbSearch(w http.ResponseWriter, r *http.Request) {
	client := s.requireTMDB(w)
	if client == nil {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "请输入搜索关键词")
		return
	}
	year, _ := strconv.Atoi(r.URL.Query().Get("year"))
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res, err := client.Search(ctx, q, year)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	type item struct {
		meta.SearchResult
		PosterURL string `json:"posterUrl,omitempty"`
	}
	out := make([]item, 0, len(res))
	for _, x := range res {
		it := item{SearchResult: x}
		if x.PosterPath != "" {
			it.PosterURL = "/api/tmdb/image?size=w342&path=" + x.PosterPath
		}
		out = append(out, it)
	}
	writeJSON(w, out)
}

func (s *Server) tmdbSeasons(w http.ResponseWriter, r *http.Request) {
	client := s.requireTMDB(w)
	if client == nil {
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seasons, err := client.TVSeasons(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, seasons)
}

func (s *Server) tmdbImage(w http.ResponseWriter, r *http.Request) {
	client := s.requireTMDB(w)
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	raw, ctype, err := client.Image(ctx, r.URL.Query().Get("size"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if ctype == "" {
		ctype = "image/jpeg"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(raw)
}

// --- quark directory management ---

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	accountID := parseInt64(r.URL.Query().Get("accountId"))
	q := s.QuarkFor(accountID)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	fid := r.URL.Query().Get("fid")
	rawPath := r.URL.Query().Get("path")
	key := "own|" + strconv.FormatInt(accountID, 10) + "|fid=" + fid + "|path=" + rawPath
	force := r.URL.Query().Get("refresh") == "1"
	data, err := s.cachedBrowseJSON(ctx, key, 30*time.Second, force, func(ctx context.Context) ([]byte, error) {
		localFID := fid
		if rawPath != "" {
			resolved, err := q.ResolvePath(ctx, rawPath)
			if err != nil {
				return nil, fmt.Errorf("目录不存在: %s", rawPath)
			}
			localFID = resolved
		}
		if localFID == "" {
			localFID = quark.DriveRoot
		}
		entries, err := q.List(ctx, localFID)
		if err != nil {
			return nil, err
		}
		type entry struct {
			Name  string `json:"name"`
			ID    string `json:"id"`
			IsDir bool   `json:"isDir"`
			Size  int64  `json:"size"`
		}
		out := make([]entry, 0, len(entries))
		for _, e := range entries {
			out = append(out, entry{Name: e.Name, ID: e.FID, IsDir: e.IsDir, Size: e.Size})
		}
		return json.Marshal(out)
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeRawPass(w, http.StatusOK, data)
}

func (s *Server) mkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ParentPath     string `json:"parentPath"`
		Name           string `json:"name"`
		QuarkAccountID int64  `json:"quarkAccountId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateDirName(req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := s.QuarkFor(req.QuarkAccountID)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
		return
	}
	parent := cleanPath(req.ParentPath)
	full := path.Join(parent, strings.TrimSpace(req.Name))
	if parent == "/" {
		full = "/" + strings.TrimSpace(req.Name)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	fid, err := q.EnsureDir(ctx, full)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidateBrowseCache("own|" + strconv.FormatInt(req.QuarkAccountID, 10) + "|")
	writeJSON(w, map[string]any{"fid": fid, "path": full})
}

func (s *Server) renameDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FID            string `json:"fid"`
		ParentPath     string `json:"parentPath"`
		OldName        string `json:"oldName"`
		NewName        string `json:"newName"`
		QuarkAccountID int64  `json:"quarkAccountId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.FID) == "" {
		writeErr(w, http.StatusBadRequest, "缺少目录 id")
		return
	}
	if err := validateDirName(req.NewName); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := s.QuarkFor(req.QuarkAccountID)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := q.Rename(ctx, req.FID, strings.TrimSpace(req.NewName)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	parent := cleanPath(req.ParentPath)
	newPath := path.Join(parent, strings.TrimSpace(req.NewName))
	if parent == "/" {
		newPath = "/" + strings.TrimSpace(req.NewName)
	}
	s.invalidateBrowseCache("own|" + strconv.FormatInt(req.QuarkAccountID, 10) + "|")
	writeJSON(w, map[string]any{"ok": true, "path": newPath})
}

func validateDirName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("目录名称不能为空")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return errors.New("目录名称不能包含路径分隔符")
	}
	return nil
}

func cleanPath(p string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(p), func(r rune) bool { return r == '/' || r == '\\' })
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		clean = append(clean, part)
	}
	return "/" + strings.Join(clean, "/")
}

func parseInt64(raw string) int64 {
	id, _ := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	return id
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "无效的 ID")
		return 0, false
	}
	return id, true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(out); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

var _ = pathID
