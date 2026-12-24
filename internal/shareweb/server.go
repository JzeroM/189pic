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
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/share"
	"github.com/JzeroM/189pic/internal/store"
	"golang.org/x/crypto/bcrypt"
)

//go:embed ui/*
var uiFS embed.FS

// Server is the standalone share module HTTP server.
type Server struct {
	st      *store.Store
	logs    *logx.Hub
	manager *share.Manager
	secret  []byte
	mux     *http.ServeMux

	qmu    sync.Mutex
	quark  *quark.Client
	tokMu  sync.Mutex
	tokens map[string]shareToken

	tmdbBase      string
	tmdbImageBase string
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
		tokens: map[string]shareToken{},
	}
	s.ReloadQuark()
	_ = st.EnsureBuiltinTemplates()
	s.manager = share.New(st, logs, s.Quark)
	s.routes()
	return s
}

// ReloadQuark rebuilds the Quark client from persisted settings.
func (s *Server) ReloadQuark() {
	cfg := s.st.Config()
	q := quark.New(quark.Options{
		Cookie: cfg.QuarkCookie,
		OnCookie: func(c string) {
			_ = s.st.SetQuarkCookie(c)
		},
	})
	s.qmu.Lock()
	s.quark = q
	s.qmu.Unlock()
}

// Quark returns the current Quark client.
func (s *Server) Quark() *quark.Client {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	return s.quark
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
	c := meta.NewTMDBClient(key, cfg.MetaProxy)
	if s.tmdbBase != "" {
		c.SetBase(s.tmdbBase)
	}
	if s.tmdbImageBase != "" {
		c.SetImageBase(s.tmdbImageBase)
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

	s.mux.HandleFunc("GET /api/settings", s.auth(s.getSettings))
	s.mux.HandleFunc("PUT /api/settings", s.auth(s.saveSettings))
	s.mux.HandleFunc("POST /api/password", s.auth(s.changePassword))
	s.mux.HandleFunc("POST /api/tmdb/test", s.auth(s.testTMDB))
	s.mux.HandleFunc("POST /api/transfer/test", s.auth(s.testTransfer))
	s.mux.HandleFunc("GET /api/transfer/jobs", s.auth(s.transferJobs))
	s.mux.HandleFunc("GET /api/tmdb/search", s.auth(s.tmdbSearch))
	s.mux.HandleFunc("GET /api/tmdb/tv/{id}/seasons", s.auth(s.tmdbSeasons))
	s.mux.HandleFunc("GET /api/tmdb/image", s.auth(s.tmdbImage))

	s.mux.HandleFunc("GET /api/browse", s.auth(s.browse))
	s.mux.HandleFunc("POST /api/quark/mkdir", s.auth(s.mkdir))
	s.mux.HandleFunc("POST /api/quark/rename-dir", s.auth(s.renameDir))
	s.mux.HandleFunc("POST /api/shares/browse", s.auth(s.browseShare))

	s.mux.HandleFunc("GET /api/shares", s.auth(s.listShares))
	s.mux.HandleFunc("POST /api/shares", s.auth(s.createShare))
	s.mux.HandleFunc("PUT /api/shares/{id}", s.auth(s.updateShare))
	s.mux.HandleFunc("DELETE /api/shares/{id}", s.auth(s.deleteShare))
	s.mux.HandleFunc("POST /api/shares/{id}/check", s.auth(s.checkShare))
	s.mux.HandleFunc("POST /api/shares/{id}/stop", s.auth(s.stopShare))
	s.mux.HandleFunc("POST /api/shares/{id}/reset", s.auth(s.resetShare))
	s.mux.HandleFunc("POST /api/shares/{id}/complete", s.auth(s.completeShare))

	s.mux.HandleFunc("POST /api/rename/preview", s.auth(s.renamePreview))
	s.mux.HandleFunc("POST /api/rename/apply", s.auth(s.renameApply))
	s.mux.HandleFunc("POST /api/rename/template/preview", s.auth(s.templatePreview))
	s.mux.HandleFunc("POST /api/media/recognize", s.auth(s.recognizeMedia))

	s.mux.HandleFunc("GET /api/templates", s.auth(s.listTemplates))
	s.mux.HandleFunc("POST /api/templates", s.auth(s.createTemplate))
	s.mux.HandleFunc("PUT /api/templates/{id}", s.auth(s.updateTemplate))
	s.mux.HandleFunc("DELETE /api/templates/{id}", s.auth(s.deleteTemplate))
	s.mux.HandleFunc("POST /api/templates/{id}/copy", s.auth(s.copyTemplate))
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

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	writeJSON(w, map[string]any{
		"quarkCookie":   cfg.QuarkCookie,
		"tmdbApiKey":    cfg.TMDBAPIKey,
		"metaProxy":     cfg.MetaProxy,
		"transferUrl":   cfg.TransferURL,
		"transferToken": cfg.TransferToken,
		"globalCron":    cfg.GlobalCron,
		"defaultExts":   "mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso",
	})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		QuarkCookie   *string `json:"quarkCookie"`
		TMDBAPIKey    *string `json:"tmdbApiKey"`
		MetaProxy     *string `json:"metaProxy"`
		TransferURL   *string `json:"transferUrl"`
		TransferToken *string `json:"transferToken"`
		GlobalCron    *string `json:"globalCron"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	old := s.st.Config()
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
		if req.QuarkCookie != nil {
			c.QuarkCookie = strings.TrimSpace(*req.QuarkCookie)
		}
		if req.TMDBAPIKey != nil {
			c.TMDBAPIKey = strings.TrimSpace(*req.TMDBAPIKey)
		}
		if req.MetaProxy != nil {
			c.MetaProxy = strings.TrimSpace(*req.MetaProxy)
		}
		if req.TransferURL != nil {
			c.TransferURL = strings.TrimRight(strings.TrimSpace(*req.TransferURL), "/")
		}
		if req.TransferToken != nil {
			c.TransferToken = strings.TrimSpace(*req.TransferToken)
		}
		if req.GlobalCron != nil {
			c.GlobalCron = *req.GlobalCron
		}
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.QuarkCookie != nil && strings.TrimSpace(*req.QuarkCookie) != old.QuarkCookie {
		s.ReloadQuark()
	}
	if globalCronChanged || (req.GlobalCron != nil) {
		s.manager.ReloadScheduler()
	}
	writeJSON(w, map[string]any{"ok": true})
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

func (s *Server) testTransfer(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.TransferURL), "/")
	if base == "" || strings.TrimSpace(cfg.TransferToken) == "" {
		writeErr(w, http.StatusBadRequest, "未配置传输模块地址或 Token")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/integration/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.TransferToken))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "连接传输模块失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("传输模块返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) transferJobs(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.TransferURL), "/")
	if base == "" || strings.TrimSpace(cfg.TransferToken) == "" {
		writeErr(w, http.StatusBadRequest, "未配置传输模块地址或 Token")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/integration/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.TransferToken))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "连接传输模块失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("传输模块 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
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
	q := s.Quark()
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	fid := r.URL.Query().Get("fid")
	if rawPath := r.URL.Query().Get("path"); rawPath != "" {
		resolved, err := q.ResolvePath(ctx, rawPath)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "目录不存在: "+rawPath)
			return
		}
		fid = resolved
	}
	if fid == "" {
		fid = quark.DriveRoot
	}
	entries, err := q.List(ctx, fid)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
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
	writeJSON(w, out)
}

func (s *Server) mkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ParentPath string `json:"parentPath"`
		Name       string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateDirName(req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := s.Quark()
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
	writeJSON(w, map[string]any{"fid": fid, "path": full})
}

func (s *Server) renameDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FID        string `json:"fid"`
		ParentPath string `json:"parentPath"`
		OldName    string `json:"oldName"`
		NewName    string `json:"newName"`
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
	q := s.Quark()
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
