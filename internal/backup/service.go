package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/robfig/cron/v3"
)

// ErrSyncBusy is returned when a WebDAV sync is already running.
var ErrSyncBusy = errors.New("WebDAV 备份同步正在进行中")

const maxImportBytes = 512 << 20

// SyncResult summarizes one successful WebDAV upload.
type SyncResult struct {
	File    string   `json:"file"`
	Deleted []string `json:"deleted,omitempty"`
}

// Service provides backup/restore and scheduled WebDAV sync for one module.
type Service struct {
	st     *store.Store
	logs   *logx.Hub
	module string

	versionMu sync.RWMutex
	version   string

	restartMu    sync.Mutex
	restart      func()
	restartDelay time.Duration

	opsMu       sync.Mutex
	syncRunning atomic.Bool

	startOnce sync.Once
	wakeCh    chan struct{}
	stopCh    chan struct{}
	stopOnce  sync.Once
}

// NewService creates a backup service for a module.
func NewService(st *store.Store, logs *logx.Hub, module string) *Service {
	return &Service{
		st:           st,
		logs:         logs,
		module:       module,
		version:      "dev",
		restartDelay: 700 * time.Millisecond,
		wakeCh:       make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
	}
}

// SetVersion sets the application version embedded in backup manifests and
// filenames.
func (s *Service) SetVersion(v string) {
	s.versionMu.Lock()
	s.version = strings.TrimSpace(v)
	if s.version == "" {
		s.version = "dev"
	}
	s.versionMu.Unlock()
}

// Version returns the configured application version.
func (s *Service) Version() string {
	s.versionMu.RLock()
	defer s.versionMu.RUnlock()
	if s.version == "" {
		return "dev"
	}
	return s.version
}

// SetRestart sets the callback that restarts the process after a restore.
func (s *Service) SetRestart(fn func()) {
	s.restartMu.Lock()
	s.restart = fn
	s.restartMu.Unlock()
}

// SetRestartDelay overrides the delay before restart (tests).
func (s *Service) SetRestartDelay(d time.Duration) {
	s.restartMu.Lock()
	s.restartDelay = d
	s.restartMu.Unlock()
}

func (s *Service) scheduleRestart() {
	s.restartMu.Lock()
	fn := s.restart
	delay := s.restartDelay
	s.restartMu.Unlock()
	if fn == nil {
		return
	}
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		fn()
	}()
}

// BuildExport creates a downloadable archive and returns its temp path and
// suggested filename.
func (s *Service) BuildExport() (string, string, error) {
	return BuildArchive(s.st, s.module, s.Version())
}

// StageRestore validates an uploaded archive, saves a safety backup of the
// current database, and stages the restored database for the next startup.
func (s *Service) StageRestore(archivePath string) (Manifest, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	dir := s.st.Dir()
	staging := filepath.Join(dir, "restore-staging.db")
	m, err := ValidateArchive(archivePath, s.module, staging)
	if err != nil {
		return m, err
	}
	// Safety backup of the current database before replacing it.
	safeTmp, safeName, err := BuildArchive(s.st, s.module, s.Version())
	if err != nil {
		_ = os.Remove(staging)
		return m, fmt.Errorf("生成还原前安全备份失败: %w", err)
	}
	backupDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		_ = os.Remove(safeTmp)
		_ = os.Remove(staging)
		return m, err
	}
	safeDst := filepath.Join(backupDir, "pre-restore-"+time.Now().Format("20060102-150405")+"-"+safeName)
	if err := os.Rename(safeTmp, safeDst); err != nil {
		_ = os.Remove(safeTmp)
		_ = os.Remove(staging)
		return m, err
	}
	pendingPath := filepath.Join(dir, pendingDBName)
	_ = os.Remove(pendingPath)
	_ = os.Remove(pendingPath + "-wal")
	_ = os.Remove(pendingPath + "-shm")
	if err := os.Rename(staging, pendingPath); err != nil {
		_ = os.Remove(staging)
		return m, err
	}
	marker := pendingMarker{DB: pendingDBName, Module: s.module, At: time.Now().Unix()}
	raw, _ := json.MarshalIndent(marker, "", "  ")
	markerPath := filepath.Join(dir, pendingMarkerName)
	tmpMarker := markerPath + ".tmp"
	if err := os.WriteFile(tmpMarker, raw, 0o600); err != nil {
		_ = os.Remove(pendingPath)
		return m, err
	}
	if err := os.Rename(tmpMarker, markerPath); err != nil {
		_ = os.Remove(tmpMarker)
		_ = os.Remove(pendingPath)
		return m, err
	}
	return m, nil
}

// HandleExport serves a full backup zip download.
func (s *Service) HandleExport(w http.ResponseWriter, r *http.Request) {
	archivePath, filename, err := s.BuildExport()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.Remove(archivePath)
	f, err := os.Open(archivePath)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, f)
}

// HandleImport accepts a raw backup zip body and stages it for restore.
func (s *Service) HandleImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxImportBytes+1)
	tmp, err := os.CreateTemp(s.st.Dir(), "import-*.zip")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	n, err := io.Copy(tmp, r.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || n > maxImportBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "备份文件超过大小限制（512 MiB）")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "读取上传文件失败: "+err.Error())
		return
	}
	if n == 0 {
		writeJSONError(w, http.StatusBadRequest, "请选择备份文件")
		return
	}
	m, err := s.StageRestore(tmpPath)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":         true,
		"restarting": true,
		"manifest":   m,
	})
	s.scheduleRestart()
}

// --- WebDAV config API ---

// WebDAVInput is the mutable configuration submitted by the UI.
type WebDAVInput struct {
	Enabled         bool   `json:"enabled"`
	URL             string `json:"url"`
	Username        string `json:"username"`
	Password        string `json:"password"`
	ClearPassword   bool   `json:"clearPassword"`
	Directory       string `json:"directory"`
	TriggerMode     string `json:"triggerMode"`
	IntervalMinutes int    `json:"intervalMinutes"`
	Cron            string `json:"cron"`
	Retention       int    `json:"retention"`
}

func webDAVInfo(cfg store.BackupWebDAVConfig, module, version string) map[string]any {
	nextAt, nextErr := nextSyncTime(cfg, time.Now())
	var next int64
	if !nextAt.IsZero() {
		next = nextAt.Unix()
	}
	mode := cfg.TriggerMode
	if mode == "" {
		mode = "interval"
	}
	mins := cfg.IntervalMinutes
	if mins <= 0 {
		mins = 1440
	}
	return map[string]any{
		"enabled":         cfg.Enabled,
		"url":             cfg.URL,
		"username":        cfg.Username,
		"hasPassword":     cfg.Password != "",
		"directory":       NormalizeRemoteDir(cfg.Directory),
		"triggerMode":     mode,
		"intervalMinutes": mins,
		"cron":            cfg.Cron,
		"retention":       cfg.Retention,
		"lastSyncAt":      cfg.LastSyncAt,
		"lastStatus":      cfg.LastStatus,
		"lastError":       cfg.LastError,
		"lastFile":        cfg.LastFile,
		"nextSyncAt":      next,
		"nextSyncError":   errString(nextErr),
		"module":          module,
		"version":         version,
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// HandleWebDAVGet returns the saved config with secrets omitted.
func (s *Service) HandleWebDAVGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config().BackupWebDAV
	writeJSON(w, webDAVInfo(cfg, s.module, s.Version()))
}

// HandleWebDAVPut saves WebDAV sync configuration.
func (s *Service) HandleWebDAVPut(w http.ResponseWriter, r *http.Request) {
	var in WebDAVInput
	if !decodeJSON(w, r, &in) {
		return
	}
	in.URL = strings.TrimSpace(in.URL)
	in.Username = strings.TrimSpace(in.Username)
	in.Directory = NormalizeRemoteDir(in.Directory)
	in.TriggerMode = strings.ToLower(strings.TrimSpace(in.TriggerMode))
	if in.TriggerMode == "" {
		in.TriggerMode = "interval"
	}
	if in.TriggerMode != "interval" && in.TriggerMode != "cron" {
		writeJSONError(w, http.StatusBadRequest, "同步运行方式只能是 interval 或 cron")
		return
	}
	if in.IntervalMinutes <= 0 {
		in.IntervalMinutes = 1440
	}
	if in.Retention < 0 {
		writeJSONError(w, http.StatusBadRequest, "保留份数不能为负数")
		return
	}
	if in.TriggerMode == "cron" {
		norm, err := NormalizeCron(in.Cron)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "cron 表达式无效: "+err.Error())
			return
		}
		in.Cron = norm
	}
	if in.URL != "" {
		if _, err := NewWebDAVClient(in.URL, in.Username, ""); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if in.Enabled && in.URL == "" {
		writeJSONError(w, http.StatusBadRequest, "启用定时同步前请填写 WebDAV 地址")
		return
	}
	err := s.st.UpdateConfig(func(c *store.Config) {
		old := c.BackupWebDAV
		c.BackupWebDAV = store.BackupWebDAVConfig{
			Enabled:         in.Enabled,
			URL:             in.URL,
			Username:        in.Username,
			Password:        old.Password,
			Directory:       in.Directory,
			TriggerMode:     in.TriggerMode,
			IntervalMinutes: in.IntervalMinutes,
			Cron:            in.Cron,
			Retention:       in.Retention,
			LastSyncAt:      old.LastSyncAt,
			LastStatus:      old.LastStatus,
			LastError:       old.LastError,
			LastFile:        old.LastFile,
		}
		if in.ClearPassword {
			c.BackupWebDAV.Password = ""
		} else if in.Password != "" {
			c.BackupWebDAV.Password = in.Password
		}
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.wakeScheduler()
	writeJSON(w, webDAVInfo(s.st.Config().BackupWebDAV, s.module, s.Version()))
}

// WebDAVRequestInput is used by test/list/mkdir endpoints with optional
// unsaved form values. An empty password falls back to the saved password.
type WebDAVRequestInput struct {
	URL       string `json:"url"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	Directory string `json:"directory"`
	Name      string `json:"name"`
}

func (s *Service) resolveWebDAVClient(in WebDAVRequestInput) (*WebDAVClient, error) {
	cfg := s.st.Config().BackupWebDAV
	rawURL := strings.TrimSpace(in.URL)
	if rawURL == "" {
		rawURL = cfg.URL
	}
	user := strings.TrimSpace(in.Username)
	if in.URL == "" && in.Username == "" {
		user = cfg.Username
	}
	pass := in.Password
	if pass == "" {
		pass = cfg.Password
	}
	return NewWebDAVClient(rawURL, user, pass)
}

// HandleWebDAVTest verifies connection/auth and ensures the target directory.
func (s *Service) HandleWebDAVTest(w http.ResponseWriter, r *http.Request) {
	var in WebDAVRequestInput
	if !decodeJSON(w, r, &in) {
		return
	}
	client, err := s.resolveWebDAVClient(in)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir := NormalizeRemoteDir(in.Directory)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := client.EnsureDir(ctx, dir); err != nil {
		writeJSONError(w, http.StatusBadRequest, "WebDAV 连接失败: "+err.Error())
		return
	}
	if _, err := client.List(ctx, dir); err != nil {
		writeJSONError(w, http.StatusBadRequest, "WebDAV 目录访问失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "directory": dir})
}

// HandleWebDAVList lists subdirectories for the directory picker.
func (s *Service) HandleWebDAVList(w http.ResponseWriter, r *http.Request) {
	var in WebDAVRequestInput
	if !decodeJSON(w, r, &in) {
		return
	}
	client, err := s.resolveWebDAVClient(in)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir := NormalizeRemoteDir(in.Directory)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	entries, err := client.List(ctx, dir)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "读取目录失败: "+err.Error())
		return
	}
	dirs := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		dirs = append(dirs, map[string]any{"name": e.Name, "path": e.Path, "isDir": true})
	}
	parent := path.Dir(dir)
	if parent == "." {
		parent = "/"
	}
	writeJSON(w, map[string]any{"path": dir, "parent": parent, "dirs": dirs})
}

// HandleWebDAVMkdir creates one directory for the picker.
func (s *Service) HandleWebDAVMkdir(w http.ResponseWriter, r *http.Request) {
	var in WebDAVRequestInput
	if !decodeJSON(w, r, &in) {
		return
	}
	client, err := s.resolveWebDAVClient(in)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	created, err := client.Mkdir(ctx, in.Directory, in.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "path": created})
}

// HandleWebDAVSync uploads a fresh backup now using the saved config.
func (s *Service) HandleWebDAVSync(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config().BackupWebDAV
	if strings.TrimSpace(cfg.URL) == "" {
		writeJSONError(w, http.StatusBadRequest, "尚未配置 WebDAV 地址")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	res, err := s.SyncNow(ctx, cfg)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":     true,
		"result": res,
		"config": webDAVInfo(s.st.Config().BackupWebDAV, s.module, s.Version()),
	})
}

// SyncNow builds an archive and uploads it to WebDAV, updating status fields.
func (s *Service) SyncNow(ctx context.Context, cfg store.BackupWebDAVConfig) (SyncResult, error) {
	if !s.syncRunning.CompareAndSwap(false, true) {
		return SyncResult{}, ErrSyncBusy
	}
	defer s.syncRunning.Store(false)
	// Re-read config if caller passed a stale copy with empty URL/password.
	live := s.st.Config().BackupWebDAV
	if cfg.URL == "" {
		cfg = live
	}
	if strings.TrimSpace(cfg.URL) == "" {
		return SyncResult{}, errors.New("尚未配置 WebDAV 地址")
	}
	now := time.Now()
	started := now.Unix()
	_ = s.st.UpdateConfig(func(c *store.Config) {
		c.BackupWebDAV.LastStatus = "running"
		c.BackupWebDAV.LastError = ""
	})
	var result SyncResult
	err := func() error {
		archivePath, filename, err := BuildArchive(s.st, s.module, s.Version())
		if err != nil {
			return err
		}
		defer os.Remove(archivePath)
		client, err := NewWebDAVClient(cfg.URL, cfg.Username, cfg.Password)
		if err != nil {
			return err
		}
		dir := NormalizeRemoteDir(cfg.Directory)
		if err := client.Put(ctx, dir, filename, archivePath); err != nil {
			return err
		}
		result.File = filename
		if cfg.Retention > 0 {
			prefix := "189pic-" + s.module + "-backup-"
			deleted, derr := client.Prune(ctx, dir, prefix, cfg.Retention)
			result.Deleted = deleted
			if derr != nil {
				if s.logs != nil {
					s.logs.Warn(0, "WebDAV 备份旧文件清理失败: %v", derr)
				}
			}
		}
		return nil
	}()
	finished := time.Now().Unix()
	_ = s.st.UpdateConfig(func(c *store.Config) {
		c.BackupWebDAV.LastSyncAt = finished
		if err != nil {
			c.BackupWebDAV.LastStatus = "failed"
			c.BackupWebDAV.LastError = err.Error()
		} else {
			c.BackupWebDAV.LastStatus = "success"
			c.BackupWebDAV.LastError = ""
			c.BackupWebDAV.LastFile = result.File
		}
	})
	if s.logs != nil {
		if err != nil {
			s.logs.Warn(0, "WebDAV 定时备份失败（耗时 %ds）: %v", finished-started, err)
		} else {
			s.logs.Info(0, "WebDAV 备份已同步: %s → %s", result.File, NormalizeRemoteDir(cfg.Directory))
		}
	}
	return result, err
}

// --- scheduler ---

// StartScheduler starts the background WebDAV sync scheduler. It is
// idempotent.
func (s *Service) StartScheduler() {
	s.startOnce.Do(func() { go s.scheduleLoop() })
}

// StopScheduler stops the scheduler goroutine (mainly for tests).
func (s *Service) StopScheduler() {
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *Service) wakeScheduler() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) scheduleLoop() {
	for {
		cfg := s.st.Config().BackupWebDAV
		next, err := nextSyncTime(cfg, time.Now())
		if err != nil && s.logs != nil {
			s.logs.Warn(0, "WebDAV 定时备份配置无效: %v", err)
		}
		if next.IsZero() {
			select {
			case <-s.stopCh:
				return
			case <-s.wakeCh:
				continue
			}
		}
		delay := time.Until(next)
		if delay < 0 {
			delay = 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.stopCh:
			timer.Stop()
			return
		case <-s.wakeCh:
			timer.Stop()
			continue
		case <-timer.C:
			cfg := s.st.Config().BackupWebDAV
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
				defer cancel()
				if _, err := s.SyncNow(ctx, cfg); err != nil && !errors.Is(err, ErrSyncBusy) && s.logs != nil {
					s.logs.Warn(0, "WebDAV 定时备份失败: %v", err)
				}
			}()
		}
	}
}

func cronParser() cron.Parser {
	return cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
}

// NormalizeCron validates/normalizes 5/6-field cron expressions and
// descriptors, accepting '?' as '*'.
func NormalizeCron(expr string) (string, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "", errors.New("cron 表达式不能为空")
	}
	if strings.HasPrefix(expr, "@") {
		if _, err := cronParser().Parse(expr); err != nil {
			return "", err
		}
		return expr, nil
	}
	expr = strings.ReplaceAll(expr, "?", "*")
	fields := strings.Fields(expr)
	if len(fields) == 7 {
		if fields[6] == "*" || fields[6] == "?" {
			fields = fields[:6]
		} else {
			return "", errors.New("cron 暂不支持年份字段（第 7 段只能为 * 或 ?）")
		}
	}
	if len(fields) != 5 && len(fields) != 6 {
		return "", errors.New("cron 表达式需为 5 段（分 时 日 月 周）或 6 段（秒 分 时 日 月 周）")
	}
	norm := strings.Join(fields, " ")
	if _, err := cronParser().Parse(norm); err != nil {
		return "", err
	}
	return norm, nil
}

func nextSyncTime(cfg store.BackupWebDAVConfig, now time.Time) (time.Time, error) {
	if !cfg.Enabled || strings.TrimSpace(cfg.URL) == "" {
		return time.Time{}, nil
	}
	mode := cfg.TriggerMode
	if mode == "" {
		mode = "interval"
	}
	if mode == "cron" {
		norm, err := NormalizeCron(cfg.Cron)
		if err != nil {
			return time.Time{}, err
		}
		sched, err := cronParser().Parse(norm)
		if err != nil {
			return time.Time{}, err
		}
		return sched.Next(now), nil
	}
	mins := cfg.IntervalMinutes
	if mins <= 0 {
		mins = 1440
	}
	return now.Add(time.Duration(mins) * time.Minute), nil
}

// --- HTTP helpers ---

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(out); err != nil {
		writeJSONError(w, http.StatusBadRequest, "请求格式错误: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
