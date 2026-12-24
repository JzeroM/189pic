// Package web serves the admin UI and JSON API.
package web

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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
	"golang.org/x/crypto/bcrypt"
)

//go:embed ui/*
var uiFS embed.FS

// Server is the HTTP front end.
type Server struct {
	st     *store.Store
	logs   *logx.Hub
	engine *syncer.Engine
	secret []byte
	mux    *http.ServeMux

	authMu  sync.Mutex
	pwdAuth *passwordAuth
	qrAuth  *cloud189.Client

	acctMu   sync.Mutex
	pwdAuths map[int64]*passwordAuth
	qrAuths  map[int64]*cloud189.Client
}

type passwordAuth struct {
	client   *cloud189.Client
	username string
	password string
}

// New creates a server.
func New(st *store.Store, logs *logx.Hub, engine *syncer.Engine) *Server {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	s := &Server{st: st, logs: logs, engine: engine, secret: secret, mux: http.NewServeMux(),
		pwdAuths: map[int64]*passwordAuth{}, qrAuths: map[int64]*cloud189.Client{}}
	s.routes()
	return s
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	return s.withSecurity(s.mux)
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	sub, _ := fs.Sub(uiFS, "ui")
	static := http.FileServer(http.FS(sub))
	// Never cache the UI: a stale app.js + new index.html (or vice versa)
	// breaks the page in ways users experience as "无法点击".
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

	s.mux.HandleFunc("GET /api/status", s.auth(s.status))
	s.mux.HandleFunc("GET /api/stats", s.auth(s.stats))

	s.mux.HandleFunc("GET /api/jobs", s.auth(s.listJobs))
	s.mux.HandleFunc("POST /api/jobs", s.auth(s.createJob))
	s.mux.HandleFunc("PUT /api/jobs/{id}", s.auth(s.updateJob))
	s.mux.HandleFunc("DELETE /api/jobs/{id}", s.auth(s.deleteJob))
	s.mux.HandleFunc("POST /api/jobs/{id}/run", s.auth(s.runJob))
	s.mux.HandleFunc("POST /api/jobs/{id}/stop", s.auth(s.stopJob))
	s.mux.HandleFunc("POST /api/jobs/{id}/files/stop", s.auth(s.stopJobFile))
	s.mux.HandleFunc("POST /api/jobs/{id}/files/resume", s.auth(s.resumeJobFile))
	s.mux.HandleFunc("POST /api/jobs/{id}/forget", s.auth(s.forgetJob))

	s.mux.HandleFunc("GET /api/runs", s.auth(s.listRuns))
	s.mux.HandleFunc("GET /api/runs/{id}", s.auth(s.getRun))
	s.mux.HandleFunc("GET /api/runs/{id}/items", s.auth(s.getRunItems))
	s.mux.HandleFunc("GET /api/logs", s.auth(s.getLogs))

	s.mux.HandleFunc("GET /api/settings", s.auth(s.getSettings))
	s.mux.HandleFunc("PUT /api/settings", s.auth(s.saveSettings))
	s.mux.HandleFunc("POST /api/password", s.auth(s.changePassword))
	s.mux.HandleFunc("POST /api/quark/test", s.auth(s.testQuark))
	s.mux.HandleFunc("POST /api/tianyi/login", s.auth(s.loginTianyi))
	s.mux.HandleFunc("POST /api/tianyi/qr/start", s.auth(s.startTianyiQR))
	s.mux.HandleFunc("POST /api/tianyi/qr/poll", s.auth(s.pollTianyiQR))

	s.mux.HandleFunc("GET /api/browse", s.auth(s.browse))
	s.mux.HandleFunc("POST /api/speedtest", s.auth(s.speedTest))

	s.mux.HandleFunc("POST /api/integration/token", s.auth(s.rotateIntegrationToken))
	s.mux.HandleFunc("GET /api/integration/v1/health", s.integrationAuth(s.integrationHealth))
	s.mux.HandleFunc("GET /api/integration/v1/jobs", s.integrationAuth(s.integrationJobs))
	s.mux.HandleFunc("POST /api/integration/v1/jobs", s.integrationAuth(s.integrationCreateJob))
	s.mux.HandleFunc("GET /api/integration/v1/jobs/{id}", s.integrationAuth(s.integrationGetJob))
	s.mux.HandleFunc("PUT /api/integration/v1/jobs/{id}", s.integrationAuth(s.integrationUpdateJob))
	s.mux.HandleFunc("DELETE /api/integration/v1/jobs/{id}", s.integrationAuth(s.integrationDeleteJob))
	s.mux.HandleFunc("POST /api/integration/v1/jobs/{id}/run", s.integrationAuth(s.integrationRunJob))
	s.mux.HandleFunc("POST /api/integration/v1/jobs/{id}/stop", s.integrationAuth(s.integrationStopJob))
	s.mux.HandleFunc("GET /api/integration/v1/jobs/{id}/runs", s.integrationAuth(s.integrationJobRuns))
	s.mux.HandleFunc("GET /api/integration/v1/browse", s.integrationAuth(s.integrationBrowse))
	s.mux.HandleFunc("GET /api/integration/v1/accounts", s.integrationAuth(s.integrationAccounts))
	s.mux.HandleFunc("POST /api/integration/v1/accounts", s.integrationAuth(s.integrationCreateAccount))
	s.mux.HandleFunc("PUT /api/integration/v1/accounts/{id}", s.integrationAuth(s.integrationUpdateAccount))
	s.mux.HandleFunc("DELETE /api/integration/v1/accounts/{id}", s.integrationAuth(s.integrationDeleteAccount))
	s.mux.HandleFunc("POST /api/integration/v1/accounts/{id}/test", s.integrationAuth(s.integrationTestAccount))
	s.mux.HandleFunc("POST /api/integration/v1/accounts/{id}/tianyi/login", s.integrationAuth(s.integrationTianyiLogin))
	s.mux.HandleFunc("POST /api/integration/v1/accounts/{id}/tianyi/qr/start", s.integrationAuth(s.integrationTianyiQRStart))
	s.mux.HandleFunc("POST /api/integration/v1/accounts/{id}/tianyi/qr/poll", s.integrationAuth(s.integrationTianyiQRPoll))
	s.mux.HandleFunc("GET /api/integration/v1/progress", s.integrationAuth(s.integrationListProgress))
	s.mux.HandleFunc("PUT /api/integration/v1/progress/{externalId}", s.integrationAuth(s.integrationPutProgress))
	s.mux.HandleFunc("DELETE /api/integration/v1/progress/{externalId}", s.integrationAuth(s.integrationDeleteProgress))

	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusNotFound, "接口不存在")
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			noStore.ServeHTTP(w, r)
			return
		}
		// Serve static files when they exist, otherwise fall back to the SPA.
		if f, err := sub.Open(strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			f.Close()
			noStore.ServeHTTP(w, r)
			return
		}
		r.URL.Path = "/"
		noStore.ServeHTTP(w, r)
	})
}

// auth wraps handlers with the session check.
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
	c, err := r.Cookie("q2t_session")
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
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	return true
}

func (s *Server) setSession(w http.ResponseWriter) {
	exp := time.Now().Add(7 * 24 * time.Hour).Unix()
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp, 10)))
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(payload))
	http.SetCookie(w, &http.Cookie{
		Name:     "q2t_session",
		Value:    payload + "." + hex.EncodeToString(mac.Sum(nil)),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 24 * 3600,
	})
}

// --- auth handlers ---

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
	http.SetCookie(w, &http.Cookie{Name: "q2t_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
}

// --- status ---

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	jobs, _ := s.st.Jobs()
	runs, _ := s.st.Runs(0, 8)
	jobCount, runCount, okFiles, bytes, _ := s.st.Summary()
	cfg := s.st.Config()
	writeJSON(w, map[string]any{
		"uptime":          int64(time.Since(s.engine.Started()).Seconds()),
		"jobs":            len(jobs),
		"active":          s.engine.Active(),
		"recentRuns":      runs,
		"summary":         map[string]any{"jobs": jobCount, "runs": runCount, "files": okFiles, "bytes": bytes},
		"defaultPassword": bcrypt.CompareHashAndPassword([]byte(cfg.AdminPasswordHash), []byte("admin")) == nil,
		"quarkReady":      strings.TrimSpace(cfg.QuarkCookie) != "",
		"tianyiReady":     s.engine.Tianyi() != nil && s.engine.Tianyi().LoggedIn(),
	})
}

type capacityView struct {
	Total int64  `json:"total"`
	Used  int64  `json:"used"`
	Error string `json:"error,omitempty"`
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	out := map[string]capacityView{}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	var quarkCap *quark.Capacity
	var quarkErr error
	qdone := make(chan struct{})
	go func() {
		defer close(qdone)
		if q := s.engine.Quark(); q != nil && q.Cookie() != "" {
			quarkCap, quarkErr = q.Capacity(ctx)
		} else {
			quarkErr = errors.New("未配置夸克 Cookie")
		}
	}()
	var c189Cap *cloud189.Capacity
	var c189Err error
	cdone := make(chan struct{})
	go func() {
		defer close(cdone)
		if c := s.engine.Tianyi(); c != nil && c.LoggedIn() {
			c189Cap, c189Err = c.Capacity(ctx)
		} else {
			c189Err = errors.New("天翼账号未登录")
		}
	}()
	<-qdone
	<-cdone
	if quarkErr != nil {
		out["quark"] = capacityView{Error: quarkErr.Error()}
	} else {
		out["quark"] = capacityView{Total: quarkCap.Total, Used: quarkCap.Used}
	}
	if c189Err != nil {
		out["tianyi"] = capacityView{Error: c189Err.Error()}
	} else {
		out["tianyi"] = capacityView{Total: c189Cap.Cloud.TotalSize, Used: c189Cap.Cloud.UsedSize}
	}
	writeJSON(w, out)
}

// --- jobs ---

type jobView struct {
	store.Job
	Running bool `json:"running"`
	// Resumable reports that the previous run was stopped by hand and the
	// job still has transfer checkpoints to continue from (the UI then shows
	// 续传 as the primary button).
	Resumable bool                     `json:"resumable"`
	LastRun   *store.Run               `json:"lastRun,omitempty"`
	Live      *syncer.Snapshot         `json:"live,omitempty"`
	External  []store.ExternalProgress `json:"externalProgress,omitempty"`
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.st.Jobs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	active := map[int64]syncer.Snapshot{}
	for _, a := range s.engine.Active() {
		active[a.JobID] = a
	}
	out := make([]jobView, 0, len(jobs))
	for _, j := range jobs {
		v := jobView{Job: j}
		runs, _ := s.st.Runs(j.ID, 1)
		if len(runs) > 0 {
			v.LastRun = &runs[0]
		}
		if live, ok := active[j.ID]; ok {
			v.Running = true
			v.Live = &live
		}
		if !v.Running && v.LastRun != nil && v.LastRun.Status == "canceled" {
			v.Resumable = s.engine.HasCheckpoints(j.ID)
		}
		v.External, _ = s.st.ExternalProgressForJob(j.ID)
		out = append(out, v)
	}
	writeJSON(w, out)
}

type jobInput struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	QuarkAccountID  int64  `json:"quarkAccountId"`
	TianyiAccountID int64  `json:"tianyiAccountId"`
	Enabled         bool   `json:"enabled"`
	SourcePath      string `json:"sourcePath"`
	TargetPath      string `json:"targetPath"`
	Exts            string `json:"exts"`
	IncludeRules    string `json:"includeRules"`
	FileParallel    int    `json:"fileParallel"`
	TriggerMode     string `json:"triggerMode"`
	Cron            string `json:"cron"`
	IntervalMinutes int    `json:"intervalMinutes"`
	DeleteSource    bool   `json:"deleteSource"`
	SkipExistingCAS bool   `json:"skipExistingCas"`
	CleanupDirs     bool   `json:"cleanupDirs"`
	ExternalGate    bool   `json:"externalGate"`
	Threads         int    `json:"threads"`
}

func (in *jobInput) validate() (store.Job, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "quark"
	}
	if kind == "bt" {
		return store.Job{}, errors.New("BT 任务接口已预留，当前版本尚未开放")
	}
	if kind != "quark" {
		return store.Job{}, errors.New("任务类型仅支持 quark")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return store.Job{}, errors.New("任务名称不能为空")
	}
	src := cleanPath(in.SourcePath)
	if src == "" {
		return store.Job{}, errors.New("夸克源目录不能为空")
	}
	dst := cleanPath(in.TargetPath)
	if dst == "" {
		return store.Job{}, errors.New("天翼目标目录不能为空")
	}
	mode := strings.TrimSpace(in.TriggerMode)
	switch mode {
	case "interval":
		if in.IntervalMinutes < 0 {
			return store.Job{}, errors.New("间隔时间不能为负数")
		}
	case "":
		// Backward compatibility: a cron expression selects cron mode.
		if strings.TrimSpace(in.Cron) != "" {
			mode = "cron"
		} else {
			mode = "interval"
		}
	case "cron":
		if strings.TrimSpace(in.Cron) == "" {
			return store.Job{}, errors.New("请填写定时表达式")
		}
	default:
		return store.Job{}, errors.New("运行方式无效，仅支持 cron / interval")
	}
	if mode == "cron" {
		if err := syncer.ValidateCron(in.Cron); err != nil {
			return store.Job{}, fmt.Errorf("定时表达式无效: %w", err)
		}
	}
	threads := in.Threads
	if threads < 1 {
		threads = 8
	}
	if threads > 32 {
		threads = 32
	}
	fileParallel := in.FileParallel
	if fileParallel < 1 {
		fileParallel = 4
	}
	return store.Job{
		Name:            name,
		Kind:            kind,
		QuarkAccountID:  in.QuarkAccountID,
		TianyiAccountID: in.TianyiAccountID,
		Enabled:         in.Enabled,
		SourcePath:      src,
		TargetPath:      dst,
		Exts:            strings.TrimSpace(in.Exts),
		IncludeRules:    syncer.NormalizeIncludeRules(in.IncludeRules),
		FileParallel:    fileParallel,
		TriggerMode:     mode,
		Cron:            strings.TrimSpace(in.Cron),
		IntervalMinutes: in.IntervalMinutes,
		DeleteSource:    in.DeleteSource,
		SkipExistingCAS: in.SkipExistingCAS,
		CleanupDirs:     in.CleanupDirs,
		ExternalGate:    in.ExternalGate,
		Threads:         threads,
	}, nil
}

func (s *Server) createJob(w http.ResponseWriter, r *http.Request) {
	var in jobInput
	if !decodeJSON(w, r, &in) {
		return
	}
	job, err := in.validate()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.checkJobAccounts(&job); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.engine.CheckDirsForJob(r.Context(), job.SourcePath, job.TargetPath, job.QuarkAccountID, job.TianyiAccountID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.st.SaveJob(&job)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"id": id})
}

func (s *Server) updateJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in jobInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if s.engine.IsRunning(id) {
		writeErr(w, http.StatusConflict, "任务运行中，不可编辑，请先停止")
		return
	}
	job, err := in.validate()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	job.ID = id
	existing, err := s.st.Job(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if err := s.checkJobAccounts(&job); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.engine.CheckDirsForJob(r.Context(), job.SourcePath, job.TargetPath, job.QuarkAccountID, job.TianyiAccountID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	job.Paused = existing.Paused
	if _, err := s.st.SaveJob(&job); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.engine.IsRunning(id) {
		writeErr(w, http.StatusConflict, "任务正在运行，请先停止")
		return
	}
	// Drop the job's transfer checkpoints before deleting the job record:
	// ClearCheckpoints resolves the source directory from the job, and
	// orphaned checkpoints would otherwise linger until they expire.
	if _, err := s.engine.ClearCheckpoints(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.st.DeleteJob(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) runJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.Mode == "" {
		req.Mode = "run"
	}
	switch req.Mode {
	case "run":
		// Normal start: keeps checkpoints (they only save bandwidth).
		runID, err := s.engine.StartRun(id, "run")
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode})
	case "resume":
		// Continue a stopped run from its checkpoints (new run record).
		runID, err := s.engine.StartResume(id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode})
	case "fresh":
		// From scratch: drop this job's checkpoints first (the UI asks for
		// confirmation before calling this).
		cleared, err := s.engine.ClearCheckpoints(id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		runID, err := s.engine.Start(id, "fresh", false)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode, "cleared": cleared})
	default:
		writeErr(w, http.StatusBadRequest, "mode 仅支持 run / resume / fresh")
	}
}

func (s *Server) stopJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.engine.Stop(id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// stopJobFile stops one in-flight file attempt in place: the file keeps its
// row in the running tab as "paused" and can be resumed from its checkpoint.
func (s *Server) stopJobFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	rel := strings.TrimSpace(req.Path)
	if rel == "" {
		writeErr(w, http.StatusBadRequest, "缺少文件路径")
		return
	}
	if err := s.engine.StopFile(id, rel); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// resumeJobFile continues a paused file from its checkpoint (one click).
func (s *Server) resumeJobFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	rel := strings.TrimSpace(req.Path)
	if rel == "" {
		writeErr(w, http.StatusBadRequest, "缺少文件路径")
		return
	}
	if err := s.engine.ResumeFile(id, rel); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) forgetJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.ClearDone(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// --- runs ---

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	jobID, _ := strconv.ParseInt(r.URL.Query().Get("jobId"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.st.Runs(jobID, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	active := map[int64]syncer.Snapshot{}
	for _, a := range s.engine.Active() {
		active[a.RunID] = a
	}
	type runView struct {
		store.Run
		Live *syncer.Snapshot `json:"live,omitempty"`
	}
	out := make([]runView, 0, len(runs))
	for _, run := range runs {
		v := runView{Run: run}
		if live, ok := active[run.ID]; ok {
			v.Live = &live
		}
		out = append(out, v)
	}
	writeJSON(w, out)
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	run, err := s.st.Run(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "运行记录不存在")
		return
	}
	resp := map[string]any{"run": run}
	for _, a := range s.engine.Active() {
		if a.RunID == id {
			resp["live"] = a
		}
	}
	writeJSON(w, resp)
}

func (s *Server) getRunItems(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	items, err := s.st.RunItems(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, items)
}

func (s *Server) getLogs(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	runID, _ := strconv.ParseInt(r.URL.Query().Get("runId"), 10, 64)
	entries, last := s.logs.Entries(since, runID, 500)
	writeJSON(w, map[string]any{"entries": entries, "last": last})
}

// --- settings ---

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	writeJSON(w, map[string]any{
		"quarkCookie":         cfg.QuarkCookie,
		"tianyiUsername":      cfg.TianyiUsername,
		"tianyiPassword":      cfg.TianyiPassword,
		"streamWindow":        cfg.StreamWindow,
		"memBudgetMB":         cfg.MemBudgetMB,
		"minFreeMemMB":        cfg.MinFreeMemMB,
		"maxConn":             cfg.MaxConn,
		"downLimitKbps":       cfg.DownLimitKbps,
		"upLimitKbps":         cfg.UpLimitKbps,
		"fileParallel":        cfg.FileParallel,
		"failCooldownMinutes": cfg.FailCooldownMinutes,
		"readConcurrency":     cfg.ReadConcurrency,
		"integrationToken":    cfg.IntegrationToken,
		"washEnabled":         cfg.WashEnabled,
		"washBytes":           cfg.WashBytes,
		"tianyiLoggedIn":      s.engine.Tianyi() != nil && s.engine.Tianyi().LoggedIn(),
		"tianyiAccount":       tokenLoginName(cfg.TianyiToken),
		"defaultExts":         "mp4,mkv,avi,ts,m2ts,rmvb,rm,wmv,mov,flv,webm,mpg,mpeg,vob,3gp,m4v,f4v,asf,iso",
		"casFormat":           "base64(JSON{name,size,md5,sliceMd5,slice_size,create_time})",
	})
}

func tokenLoginName(t *cloud189.Token) string {
	if t == nil {
		return ""
	}
	return t.LoginName
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		QuarkCookie         *string `json:"quarkCookie"`
		TianyiUsername      *string `json:"tianyiUsername"`
		TianyiPassword      *string `json:"tianyiPassword"`
		StreamWindow        *int    `json:"streamWindow"`
		MemBudgetMB         *int    `json:"memBudgetMB"`
		MinFreeMemMB        *int    `json:"minFreeMemMB"`
		MaxConn             *int    `json:"maxConn"`
		DownLimitKbps       *int    `json:"downLimitKbps"`
		UpLimitKbps         *int    `json:"upLimitKbps"`
		FileParallel        *int    `json:"fileParallel"`
		FailCooldownMinutes *int    `json:"failCooldownMinutes"`
		ReadConcurrency     *int    `json:"readConcurrency"`
		WashEnabled         *bool   `json:"washEnabled"`
		WashBytes           *int64  `json:"washBytes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	old := s.st.Config()
	if err := s.st.UpdateConfig(func(c *store.Config) {
		if req.QuarkCookie != nil {
			c.QuarkCookie = strings.TrimSpace(*req.QuarkCookie)
		}
		if req.TianyiUsername != nil && strings.TrimSpace(*req.TianyiUsername) != old.TianyiUsername {
			c.TianyiUsername = strings.TrimSpace(*req.TianyiUsername)
			c.TianyiToken = nil
		}
		if req.TianyiPassword != nil && *req.TianyiPassword != old.TianyiPassword {
			c.TianyiPassword = *req.TianyiPassword
			c.TianyiToken = nil
		}
		if req.StreamWindow != nil {
			n := *req.StreamWindow
			if n < 0 {
				n = 0
			}
			if n > 64 {
				n = 64
			}
			c.StreamWindow = n
		}
		if req.MemBudgetMB != nil {
			n := *req.MemBudgetMB
			if n < 0 {
				n = 0
			}
			if n > 16384 {
				n = 16384
			}
			c.MemBudgetMB = n
		}
		if req.MinFreeMemMB != nil {
			n := *req.MinFreeMemMB
			if n < 0 {
				n = 0
			}
			if n > 16384 {
				n = 16384
			}
			c.MinFreeMemMB = n
		}
		if req.MaxConn != nil {
			n := *req.MaxConn
			if n < 0 {
				n = 0
			}
			if n > store.MaxConnLimit {
				n = store.MaxConnLimit
			}
			c.MaxConn = n
		}
		if req.DownLimitKbps != nil {
			n := *req.DownLimitKbps
			if n < 0 {
				n = 0
			}
			c.DownLimitKbps = n
		}
		if req.UpLimitKbps != nil {
			n := *req.UpLimitKbps
			if n < 0 {
				n = 0
			}
			c.UpLimitKbps = n
		}
		if req.FileParallel != nil {
			n := *req.FileParallel
			if n < 0 {
				n = 0
			}
			if n > 4 {
				n = 4
			}
			c.FileParallel = n
		}
		if req.FailCooldownMinutes != nil {
			n := *req.FailCooldownMinutes
			if n < 0 {
				n = 0
			}
			if n > 1440 {
				n = 1440
			}
			c.FailCooldownMinutes = n
		}
		if req.ReadConcurrency != nil {
			n := *req.ReadConcurrency
			if n < 0 {
				n = 0
			}
			if n > 16 {
				n = 16
			}
			c.ReadConcurrency = n
		}
		if req.WashEnabled != nil {
			c.WashEnabled = *req.WashEnabled
		}
		if req.WashBytes != nil {
			n := *req.WashBytes
			const (
				minWashBytes     int64 = 19
				maxWashBytes     int64 = 1 << 20
				defaultWashBytes int64 = 4096
			)
			switch {
			case n <= 0:
				n = defaultWashBytes
			case n < minWashBytes:
				n = minWashBytes
			case n > maxWashBytes:
				n = maxWashBytes
			}
			c.WashBytes = n
		}
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.syncLegacyDefaultAccounts(req.QuarkCookie != nil, req.TianyiUsername != nil || req.TianyiPassword != nil)
	s.engine.ReloadClients()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.New) < 4 {
		writeErr(w, http.StatusBadRequest, "新密码至少 4 位")
		return
	}
	cfg := s.st.Config()
	if bcrypt.CompareHashAndPassword([]byte(cfg.AdminPasswordHash), []byte(req.Current)) != nil {
		writeErr(w, http.StatusBadRequest, "当前密码错误")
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

func (s *Server) testQuark(w http.ResponseWriter, r *http.Request) {
	q := s.engine.Quark()
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "请先填写夸克 Cookie")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	entries, err := q.List(ctx, quark.DriveRoot)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "夸克 Cookie 无效: "+err.Error())
		return
	}
	cap, _ := q.Capacity(ctx)
	resp := map[string]any{"ok": true, "entries": len(entries)}
	if cap != nil {
		resp["total"] = cap.Total
		resp["used"] = cap.Used
	}
	writeJSON(w, resp)
}

func (s *Server) loginTianyi(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Captcha  string `json:"captcha"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	cfg := s.st.Config()
	if req.Username == "" {
		req.Username = cfg.TianyiUsername
	}
	if req.Password == "" {
		req.Password = cfg.TianyiPassword
	}
	if req.Username == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "请输入天翼账号和密码")
		return
	}

	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.pwdAuth == nil || s.pwdAuth.username != req.Username || s.pwdAuth.password != req.Password {
		s.pwdAuth = &passwordAuth{
			client:   s.newAuthClient(req.Username, req.Password),
			username: req.Username,
			password: req.Password,
		}
	}
	client := s.pwdAuth.client

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := client.Login(ctx, strings.TrimSpace(req.Captcha)); err != nil {
		var capErr *cloud189.CaptchaRequired
		if errors.As(err, &capErr) {
			// Keep the same login session so the code shown now stays valid.
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{
				"error":   "请输入验证码",
				"captcha": capErr.Image,
			})
			return
		}
		s.pwdAuth = nil
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.pwdAuth = nil
	if err := s.st.UpdateConfig(func(c *store.Config) {
		c.TianyiUsername = req.Username
		c.TianyiPassword = req.Password
		if tok := client.Token(); tok != nil {
			c.TianyiToken = tok
		}
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.syncLegacyDefaultAccounts(false, true)
	s.engine.ReloadClients()
	token := client.Token()
	name := req.Username
	if token != nil && token.LoginName != "" {
		name = token.LoginName
	}
	writeJSON(w, map[string]any{"ok": true, "account": name})
}

func (s *Server) startTianyiQR(w http.ResponseWriter, r *http.Request) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	client := s.newAuthClient("", "")
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	image, err := client.StartQRLogin(ctx)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.qrAuth = client
	writeJSON(w, map[string]any{"image": image})
}

func (s *Server) pollTianyiQR(w http.ResponseWriter, r *http.Request) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.qrAuth == nil {
		writeErr(w, http.StatusBadRequest, "二维码已失效，请重新获取")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	state, err := s.qrAuth.PollQRLogin(ctx)
	if err != nil {
		s.qrAuth = nil
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"status":  state.Status,
			"message": state.Message,
			"error":   err.Error(),
		})
		return
	}
	switch state.Status {
	case "success":
		account := state.Account
		if account != "" {
			_ = s.st.UpdateConfig(func(c *store.Config) {
				if strings.TrimSpace(c.TianyiUsername) == "" {
					c.TianyiUsername = account
				}
			})
		}
		s.qrAuth = nil
		_ = s.syncLegacyDefaultAccounts(false, true)
		s.engine.ReloadClients()
	case "expired":
		s.qrAuth = nil
	}
	writeJSON(w, state)
}

func (s *Server) newAuthClient(username, password string) *cloud189.Client {
	return cloud189.New(cloud189.Options{
		Username: username,
		Password: password,
		OnToken: func(t cloud189.Token) {
			_ = s.st.SetTianyiToken(t)
		},
	})
}

// --- browse ---

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	cloud := r.URL.Query().Get("cloud")
	fid := r.URL.Query().Get("fid")
	path := r.URL.Query().Get("path")
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	// Path mode: resolve a user typed directory. Missing paths must fail
	// loudly ("目录不存在") instead of returning an empty listing.
	if path != "" {
		switch cloud {
		case "quark":
			q := s.engine.Quark()
			if q == nil || q.Cookie() == "" {
				writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
				return
			}
			resolved, err := q.ResolvePath(ctx, path)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "目录不存在: "+path)
				return
			}
			fid = resolved
		case "tianyi":
			c := s.engine.Tianyi()
			if c == nil || !c.LoggedIn() {
				writeErr(w, http.StatusBadRequest, "天翼账号未登录")
				return
			}
			resolved, err := c.ResolveDir(ctx, path)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "目录不存在: "+path)
				return
			}
			fid = resolved
		default:
			writeErr(w, http.StatusBadRequest, "未知云盘")
			return
		}
	}
	type entry struct {
		Name  string `json:"name"`
		ID    string `json:"id"`
		IsDir bool   `json:"isDir"`
		Size  int64  `json:"size"`
	}
	out := make([]entry, 0, 32) // never nil: JSON must be [] not null
	switch cloud {
	case "quark":
		if fid == "" {
			fid = quark.DriveRoot
		}
		q := s.engine.Quark()
		if q == nil || q.Cookie() == "" {
			writeErr(w, http.StatusBadRequest, "未配置夸克 Cookie")
			return
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		for _, e := range entries {
			out = append(out, entry{Name: e.Name, ID: e.FID, IsDir: e.IsDir, Size: e.Size})
		}
	case "tianyi":
		if fid == "" {
			fid = cloud189.RootID
		}
		c := s.engine.Tianyi()
		if c == nil || !c.LoggedIn() {
			writeErr(w, http.StatusBadRequest, "天翼账号未登录")
			return
		}
		entries, err := c.List(ctx, fid)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		for _, e := range entries {
			out = append(out, entry{Name: e.Name, ID: e.ID, IsDir: e.IsDir, Size: e.Size})
		}
	default:
		writeErr(w, http.StatusBadRequest, "未知云盘")
		return
	}
	writeJSON(w, out)
}

func (s *Server) speedTest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	rep, err := s.engine.SpeedTest(ctx)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, rep)
}

// --- helpers ---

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
	writeJSONStatus(w, http.StatusOK, v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSONStatus(w, status, map[string]string{"error": msg})
}
