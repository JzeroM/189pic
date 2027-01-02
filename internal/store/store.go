package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/dedupe"

	_ "modernc.org/sqlite"
)

// Wash tail limits mirror internal/wash (kept here to avoid a store→wash
// dependency; tests in the wash package pin the same values).
const (
	washMinTailBytes     int64 = 19
	washMaxTailBytes     int64 = 1 << 20
	washDefaultTailBytes int64 = 4096
)

// MaxConnLimit is the single source of truth for the maximum-connections
// ceiling: the web form clamps to it and the Q2T_MAX_CONN env var clamps to
// the same value (the env var used to be unbounded).
const MaxConnLimit = 128

// ProxyConfig is the workbench global network proxy configuration.
type ProxyConfig struct {
	URL            string `json:"url"`
	UseForTMDB     bool   `json:"useForTMDB"`
	UseForTelegram bool   `json:"useForTelegram"`
}

// Config is the persisted application configuration.
type Config struct {
	AdminPasswordHash string          `json:"adminPasswordHash"`
	QuarkCookie       string          `json:"quarkCookie"`
	TianyiUsername    string          `json:"tianyiUsername"`
	TianyiPassword    string          `json:"tianyiPassword"`
	TianyiToken       *cloud189.Token `json:"tianyiToken,omitempty"`
	// StreamWindow is the pipeline prefetch depth: how many slices may be
	// downloaded but not yet uploaded at once (upstream errgroup limit).
	// 0 = default (the upload worker count).
	StreamWindow int `json:"streamWindow"`
	// MemBudgetMB caps how much RAM the slice buffer store may use; buffers
	// beyond it spill to a temp file (upstream hybrid_cache strategy) so a deep
	// pipeline can never OOM. 0 = default (256 MiB).
	MemBudgetMB int `json:"memBudgetMB"`
	// MinFreeMemMB is the real free-memory floor (umem.MemoryGrowCheck): the
	// buffer store spills to disk rather than eat below this. 0 = default (256).
	MinFreeMemMB int `json:"minFreeMemMB"`
	// MaxConn caps concurrent chunk fetches process-wide (upstream
	// ConcurrencyLimit). 0 = default (64); clamped to MaxConnLimit.
	MaxConn int `json:"maxConn"`
	// DownLimitKbps / UpLimitKbps throttle transfer bandwidth (KiB/s, 0 = off).
	DownLimitKbps int `json:"downLimitKbps"`
	UpLimitKbps   int `json:"upLimitKbps"`
	// FileParallel is the legacy global fallback for how many files of one
	// job stream at the same time. Per-job Job.FileParallel is authoritative;
	// 0 = default (4).
	FileParallel int `json:"fileParallel"`
	// FailCooldownMinutes is how long a failed file is skipped by later runs
	// (monitor mode would otherwise retry it every 10 seconds).
	FailCooldownMinutes int `json:"failCooldownMinutes"`
	// ReadConcurrency is how many range streams feed the read side of the
	// hybrid channel (mirrors OpenList's Link.Concurrency). 0 = default (3).
	ReadConcurrency int `json:"readConcurrency"`
	// MetaGating gates source deletion for TV seasons: source videos and
	// folders are only removed once the season's final episode has its CAS.
	// Movies delete as soon as their CAS exists. Identification uses TMDB
	// first when configured (Douban aliases retry TMDB, then the Douban total
	// as fallback). Enabled unless explicitly turned off.
	MetaGating bool `json:"metaGating"`
	// DoubanCookie is an optional cookie string for Douban lookups.
	DoubanCookie string `json:"doubanCookie"`
	// TMDBAPIKey is an optional TMDB key (v3 api_key or v4 bearer token).
	TMDBAPIKey string `json:"tmdbAPIKey"`
	// TMDBAPIBase / TMDBImageBase are optional TMDB host overrides (relay or
	// mirror addresses, e.g. https://api.tmdb.example/3 and
	// https://image.tmdb.example/t/p). Empty uses the official hosts.
	TMDBAPIBase   string `json:"tmdbApiBase"`
	TMDBImageBase string `json:"tmdbImageBase"`
	// MetaProxy is the legacy TMDB-only proxy field. New configs use Proxy;
	// loadConfig migrates a non-empty legacy value to Proxy (TMDB scope on).
	MetaProxy string `json:"metaProxy"`
	// Proxy is the workbench global network proxy. Only selected features use
	// it (currently TMDB and Telegram resource search); all other requests
	// stay direct.
	Proxy ProxyConfig `json:"proxy"`
	// IntegrationToken authenticates /api/integration/v1/* on the transfer
	// module. TransferURL / TransferToken are the share module's connection
	// settings for that API (separate databases, same struct).
	IntegrationToken string `json:"integrationToken"`
	TransferURL      string `json:"transferURL"`
	TransferToken    string `json:"transferToken"`
	// GlobalCron is the share module's optional global cron schedule used by
	// share tasks whose trigger mode is "global".
	GlobalCron string `json:"globalCron"`
	// WashEnabled turns on in-stream fingerprint washing: a deterministic
	// tail (Beijing timestamp + filler) is appended to every uploaded video
	// so the entity, digests and .cas describe the washed file. Off by default.
	WashEnabled bool `json:"washEnabled"`
	// WashBytes is the appended tail length used when a job enables washing.
	// 0/out-of-range values fall back to wash.DefaultTailBytes.
	WashBytes int64 `json:"washBytes"`
	// DedupePriority holds the workbench global duplicate priority used by
	// share tasks. nil means built-in defaults.
	DedupePriority *dedupe.Config `json:"dedupePriority,omitempty"`
	// BackupWebDAV holds optional scheduled backup sync settings (shared by
	// the transfer and workbench modules; each has its own database).
	BackupWebDAV BackupWebDAVConfig `json:"backupWebDAV"`
}

// BackupWebDAVConfig configures scheduled upload of full backup archives to a
// WebDAV directory. Status fields are runtime diagnostics persisted so they
// survive restarts and are visible in the UI.
type BackupWebDAVConfig struct {
	Enabled         bool   `json:"enabled"`
	URL             string `json:"url"`
	Username        string `json:"username"`
	Password        string `json:"password,omitempty"`
	Directory       string `json:"directory"`
	TriggerMode     string `json:"triggerMode"`
	IntervalMinutes int    `json:"intervalMinutes"`
	Cron            string `json:"cron"`
	Retention       int    `json:"retention"`
	LastSyncAt      int64  `json:"lastSyncAt,omitempty"`
	LastStatus      string `json:"lastStatus,omitempty"`
	LastError       string `json:"lastError,omitempty"`
	LastFile        string `json:"lastFile,omitempty"`
}

// Job is a sync task.
type Job struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	QuarkAccountID  int64  `json:"quarkAccountId"`
	TianyiAccountID int64  `json:"tianyiAccountId"`
	Enabled         bool   `json:"enabled"`
	SourcePath      string `json:"sourcePath"`
	TargetPath      string `json:"targetPath"`
	Exts            string `json:"exts"`
	// IncludeRules filters videos by file name: semicolon-separated keywords,
	// case-sensitive substring match, OR semantics. Empty = no filtering.
	IncludeRules string `json:"includeRules"`
	// FileParallel is how many files this job streams at the same time.
	// Per-job setting (default 4); values <= 0 are normalised to 4.
	FileParallel int `json:"fileParallel"`

	// TriggerMode is "cron" (scheduled) or "interval" (every N minutes).
	TriggerMode string `json:"triggerMode"`
	// Cron expression, used when TriggerMode == "cron".
	Cron string `json:"cron"`
	// IntervalMinutes is the delay between runs when TriggerMode == "interval".
	// 0 means continuous monitoring (watch for new resources nonstop).
	IntervalMinutes int `json:"intervalMinutes"`

	DeleteSource    bool `json:"deleteSource"`
	SkipExistingCAS bool `json:"skipExistingCas"`
	// CleanupDirs deletes processed source folders bottom-up (each folder
	// only once every video under it has its CAS). Never deletes the source
	// root. Only effective together with DeleteSource.
	CleanupDirs bool `json:"cleanupDirs"`
	// ExternalGate holds source deletion until a linked share task reports
	// complete through the integration API; then only CAS-completed files are
	// removed. Disabled = simple deterministic delete-after-CAS behaviour.
	ExternalGate bool `json:"externalGate"`
	// WashEnabled turns on in-stream fingerprint washing for this job using
	// the configured tail length.
	WashEnabled bool `json:"washEnabled"`
	// Paused marks a job stopped by the user: automatic triggers stay off
	// until the user runs it again ("立即运行").
	Paused    bool      `json:"paused"`
	Threads   int       `json:"threads"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Run is one execution of a job.
type Run struct {
	ID         int64      `json:"id"`
	JobID      int64      `json:"jobId"`
	JobName    string     `json:"jobName"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Total      int        `json:"total"`
	OK         int        `json:"ok"`
	Skipped    int        `json:"skipped"`
	Failed     int        `json:"failed"`
	Bytes      int64      `json:"bytes"`
	Error      string     `json:"error,omitempty"`
}

// RunItem is one file processed by a run.
type RunItem struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"runId"`
	Name       string `json:"name"`
	SourcePath string `json:"sourcePath"`
	TargetPath string `json:"targetPath"`
	Size       int64  `json:"size"`
	Status     string `json:"status"`
	Progress   int    `json:"progress"`
	Rapid      bool   `json:"rapid"`
	// DownloadSpeed / UploadSpeed are the file's average transfer speeds
	// in bytes/sec (streamed pipeline), recorded at completion.
	DownloadSpeed int64      `json:"downloadSpeed"`
	UploadSpeed   int64      `json:"uploadSpeed"`
	Error         string     `json:"error,omitempty"`
	StartedAt     time.Time  `json:"startedAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
}

// Done records a successful transfer so later runs can skip it.
type Done struct {
	SrcPath    string
	TargetPath string
	Size       int64
	SrcUpdated int64
	CASName    string
}

// Store is the SQLite backed application state.
type Store struct {
	db   *sql.DB
	dir  string
	path string

	mu  sync.Mutex
	cfg Config
}

// Open opens (and migrates) the database.
func Open(path string) (*Store, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: dir, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.loadConfig(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Dir returns the directory the database lives in (the configured data
// directory). Transfer overflow buffers spill there so they land on a real
// mounted volume instead of the container's /tmp.
func (s *Store) Dir() string { return s.dir }

// Path returns the SQLite database file path.
func (s *Store) Path() string { return s.path }

// SnapshotTo writes a transactionally consistent copy of the database to dst.
// The destination must not already exist.
func (s *Store) SnapshotTo(dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("快照目标已存在: %s", dst)
	}
	quoted := strings.ReplaceAll(dst, "'", "''")
	_, err := s.db.Exec(`VACUUM INTO '` + quoted + `'`)
	return err
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS settings (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'quark',
  quark_account_id INTEGER NOT NULL DEFAULT 0,
  tianyi_account_id INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  source_path TEXT NOT NULL,
  target_path TEXT NOT NULL,
  exts TEXT NOT NULL DEFAULT '',
  include_rules TEXT NOT NULL DEFAULT '',
  file_parallel INTEGER NOT NULL DEFAULT 4,
  trigger_mode TEXT NOT NULL DEFAULT 'cron',
  cron TEXT NOT NULL DEFAULT '',
  interval_minutes INTEGER NOT NULL DEFAULT 0,
  delete_source INTEGER NOT NULL DEFAULT 1,
  skip_existing_cas INTEGER NOT NULL DEFAULT 1,
  paused INTEGER NOT NULL DEFAULT 0,
  external_gate INTEGER NOT NULL DEFAULT 0,
  wash_enabled INTEGER NOT NULL DEFAULT 0,
  threads INTEGER NOT NULL DEFAULT 3,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id INTEGER NOT NULL,
  trigger TEXT NOT NULL,
  status TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  finished_at INTEGER,
  total INTEGER NOT NULL DEFAULT 0,
  ok INTEGER NOT NULL DEFAULT 0,
  skipped INTEGER NOT NULL DEFAULT 0,
  failed INTEGER NOT NULL DEFAULT 0,
  bytes INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_runs_job ON runs(job_id, id DESC);
CREATE TABLE IF NOT EXISTS run_items (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  name TEXT NOT NULL,
  source_path TEXT NOT NULL,
  target_path TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  progress INTEGER NOT NULL DEFAULT 0,
  rapid INTEGER NOT NULL DEFAULT 0,
  download_speed INTEGER NOT NULL DEFAULT 0,
  upload_speed INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  finished_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_run_items_run ON run_items(run_id);
`)
	// Migrate databases created before the skip_existing_cas column existed.
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN skip_existing_cas INTEGER NOT NULL DEFAULT 1`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN trigger_mode TEXT NOT NULL DEFAULT 'cron'`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN interval_minutes INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN paused INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN cleanup_dirs INTEGER NOT NULL DEFAULT 1`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN include_rules TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN file_parallel INTEGER NOT NULL DEFAULT 4`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN external_gate INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN kind TEXT NOT NULL DEFAULT 'quark'`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN quark_account_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN tianyi_account_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN wash_enabled INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE cloud_accounts ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`UPDATE cloud_accounts SET is_default=1 WHERE id IN (SELECT MIN(id) FROM cloud_accounts GROUP BY provider) AND provider NOT IN (SELECT provider FROM cloud_accounts WHERE is_default=1)`)
	_, _ = s.db.Exec(`ALTER TABLE run_items ADD COLUMN rapid INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE run_items ADD COLUMN download_speed INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE run_items ADD COLUMN upload_speed INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE meta_cache ADD COLUMN aliases TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN rename_pattern TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN rename_template TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN selected_items TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_media_type TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_title TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_original_title TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_year INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_poster_path TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_season INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_total_episodes INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_refreshed_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN transfer_job_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN manual_complete INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN template_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN tmdb_seasons TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_saved ADD COLUMN season INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN trigger_mode TEXT NOT NULL DEFAULT 'interval'`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN cron TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN ignore_extension INTEGER NOT NULL DEFAULT 1`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN ignore_year INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN reopen_pending INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN quark_account_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN transfer_node_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN max_update_days INTEGER NOT NULL DEFAULT 7`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN last_new_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN link_invalid INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN link_invalid_reason TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN link_invalid_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN archived_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE share_tasks ADD COLUMN reorg_json TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE rename_templates ADD COLUMN enabled INTEGER NOT NULL DEFAULT 0`)
	_, err = s.db.Exec(`
CREATE TABLE IF NOT EXISTS ignored_files (
  job_id INTEGER NOT NULL,
  src_path TEXT NOT NULL,
  src_fid TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  src_updated INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  PRIMARY KEY(job_id, src_path)
);
CREATE TABLE IF NOT EXISTS done (
  job_id INTEGER NOT NULL,
  src_path TEXT NOT NULL,
  target_path TEXT NOT NULL,
  size INTEGER NOT NULL,
  src_updated INTEGER NOT NULL,
  cas_name TEXT NOT NULL,
  done_at INTEGER NOT NULL,
  PRIMARY KEY (job_id, src_path, target_path)
);
CREATE TABLE IF NOT EXISTS meta_cache (
  key TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  total_episodes INTEGER NOT NULL DEFAULT 0,
  provider TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  aliases TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS share_tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  share_url TEXT NOT NULL,
  passcode TEXT NOT NULL DEFAULT '',
  save_path TEXT NOT NULL,
  extensions TEXT NOT NULL DEFAULT '',
  interval_minutes INTEGER NOT NULL DEFAULT 30,
  trigger_mode TEXT NOT NULL DEFAULT 'interval',
  cron TEXT NOT NULL DEFAULT '',
  ignore_extension INTEGER NOT NULL DEFAULT 1,
  ignore_year INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  rename_pattern TEXT NOT NULL DEFAULT '',
  rename_template TEXT NOT NULL DEFAULT '',
  selected_items TEXT NOT NULL DEFAULT '',
  tmdb_id INTEGER NOT NULL DEFAULT 0,
  tmdb_media_type TEXT NOT NULL DEFAULT '',
  tmdb_title TEXT NOT NULL DEFAULT '',
  tmdb_original_title TEXT NOT NULL DEFAULT '',
  tmdb_year INTEGER NOT NULL DEFAULT 0,
  tmdb_poster_path TEXT NOT NULL DEFAULT '',
  tmdb_season INTEGER NOT NULL DEFAULT 0,
  tmdb_total_episodes INTEGER NOT NULL DEFAULT 0,
  tmdb_seasons TEXT NOT NULL DEFAULT '',
  tmdb_refreshed_at INTEGER NOT NULL DEFAULT 0,
  template_id INTEGER NOT NULL DEFAULT 0,
  quark_account_id INTEGER NOT NULL DEFAULT 0,
  transfer_job_id INTEGER NOT NULL DEFAULT 0,
  transfer_node_id INTEGER NOT NULL DEFAULT 0,
  manual_complete INTEGER NOT NULL DEFAULT 0,
  reopen_pending INTEGER NOT NULL DEFAULT 0,
  max_update_days INTEGER NOT NULL DEFAULT 7,
  last_new_at INTEGER NOT NULL DEFAULT 0,
  link_invalid INTEGER NOT NULL DEFAULT 0,
  link_invalid_reason TEXT NOT NULL DEFAULT '',
  link_invalid_at INTEGER NOT NULL DEFAULT 0,
  last_check_at INTEGER NOT NULL DEFAULT 0,
  last_status TEXT NOT NULL DEFAULT '',
  last_message TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  archived_at INTEGER NOT NULL DEFAULT 0,
  reorg_json TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS share_saved (
  task_id INTEGER NOT NULL,
  src_fid TEXT NOT NULL,
  src_path TEXT NOT NULL,
  dst_path TEXT NOT NULL,
  file_name TEXT NOT NULL,
  saved_name TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  season INTEGER NOT NULL DEFAULT 0,
  episode INTEGER NOT NULL DEFAULT 0,
  saved_at INTEGER NOT NULL,
  PRIMARY KEY (task_id, src_fid)
);
CREATE TABLE IF NOT EXISTS rename_templates (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  media_type TEXT NOT NULL DEFAULT 'general',
  pattern TEXT NOT NULL DEFAULT '',
  template TEXT NOT NULL DEFAULT '',
  builtin INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS cloud_accounts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider TEXT NOT NULL,
  name TEXT NOT NULL,
  remark TEXT NOT NULL DEFAULT '',
  cookie TEXT NOT NULL DEFAULT '',
  username TEXT NOT NULL DEFAULT '',
  password TEXT NOT NULL DEFAULT '',
  token_json TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  last_check_at INTEGER NOT NULL DEFAULT 0,
  is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS transfer_nodes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  url TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT '',
  remark TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  is_default INTEGER NOT NULL DEFAULT 0,
  last_check_at INTEGER NOT NULL DEFAULT 0,
  last_status TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS source_cleanup_tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  share_task_id INTEGER NOT NULL,
  node_id INTEGER NOT NULL,
  job_id INTEGER NOT NULL,
  job_name TEXT NOT NULL DEFAULT '',
  season INTEGER NOT NULL DEFAULT 0,
  source_path TEXT NOT NULL,
  expected_episodes INTEGER NOT NULL DEFAULT 0,
  force INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'pending',
  deleted_files INTEGER NOT NULL DEFAULT 0,
  deleted_dirs INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(share_task_id, node_id, job_id, season, source_path)
);
CREATE TABLE IF NOT EXISTS follow_snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL DEFAULT 0,
  task_name TEXT NOT NULL,
  completed_at INTEGER NOT NULL,
  completion_type TEXT NOT NULL DEFAULT '',
  snapshot_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS external_progress (
  external_id TEXT PRIMARY KEY,
  job_id INTEGER NOT NULL,
  source_path TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  tmdb_id INTEGER NOT NULL DEFAULT 0,
  media_type TEXT NOT NULL DEFAULT '',
  season INTEGER NOT NULL DEFAULT 0,
  total_episodes INTEGER NOT NULL DEFAULT 0,
  saved_episodes INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  percent REAL NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS transfer_snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id INTEGER NOT NULL DEFAULT 0,
  job_name TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL DEFAULT 0,
  finished_at INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0,
  ok INTEGER NOT NULL DEFAULT 0,
  skipped INTEGER NOT NULL DEFAULT 0,
  failed INTEGER NOT NULL DEFAULT 0,
  bytes INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  snapshot_json TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_transfer_snapshots_job ON transfer_snapshots(job_id, id DESC);
CREATE TABLE IF NOT EXISTS resource_sources (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  config TEXT NOT NULL DEFAULT '{}',
  sync_interval_minutes INTEGER NOT NULL DEFAULT 30,
  last_sync_at INTEGER NOT NULL DEFAULT 0,
  last_status TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS resource_items (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source_id INTEGER NOT NULL,
  external_id TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  snippet TEXT NOT NULL DEFAULT '',
  page_url TEXT NOT NULL DEFAULT '',
  share_url TEXT NOT NULL,
  share_id TEXT NOT NULL,
  passcode TEXT NOT NULL DEFAULT '',
  published_at INTEGER NOT NULL DEFAULT 0,
  discovered_at INTEGER NOT NULL,
  UNIQUE(source_id, external_id, share_id)
);
CREATE INDEX IF NOT EXISTS idx_resource_items_share ON resource_items(share_id);
CREATE INDEX IF NOT EXISTS idx_resource_items_source ON resource_items(source_id, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_resource_items_published ON resource_items(published_at DESC, id DESC);
`)
	if err != nil {
		return err
	}
	return s.migrateTemplateEnabledDefault()
}

// migrateTemplateEnabledDefault makes template availability opt-in exactly
// once for databases created before the checkbox default changed to unchecked.
func (s *Store) migrateTemplateEnabledDefault() error {
	var v string
	err := s.db.QueryRow(`SELECT v FROM settings WHERE k='template_enabled_default_v1'`).Scan(&v)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := s.db.Exec(`UPDATE rename_templates SET enabled=0`); err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR REPLACE INTO settings(k, v) VALUES('template_enabled_default_v1', '1')`)
	return err
}

func (s *Store) loadConfig() error {
	var raw string
	err := s.db.QueryRow(`SELECT v FROM settings WHERE k = 'config'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		s.cfg = Config{}
		s.cfg.MetaGating = true // metadata gating on by default
		s.cfg.WashBytes = washDefaultTailBytes
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), &s.cfg); err != nil {
		return err
	}
	// Configs saved before the field existed default to gating enabled.
	if !strings.Contains(raw, `"metaGating"`) {
		s.cfg.MetaGating = true
	}
	if s.cfg.WashBytes < washMinTailBytes || s.cfg.WashBytes > washMaxTailBytes {
		s.cfg.WashBytes = washDefaultTailBytes
	}
	if s.cfg.BackupWebDAV.TriggerMode == "" {
		s.cfg.BackupWebDAV.TriggerMode = "interval"
	}
	if s.cfg.BackupWebDAV.IntervalMinutes <= 0 {
		s.cfg.BackupWebDAV.IntervalMinutes = 1440
	}
	if strings.TrimSpace(s.cfg.Proxy.URL) == "" && strings.TrimSpace(s.cfg.MetaProxy) != "" {
		s.cfg.Proxy.URL = strings.TrimSpace(s.cfg.MetaProxy)
		s.cfg.Proxy.UseForTMDB = true
		s.cfg.MetaProxy = ""
	}
	return nil
}

// Config returns a copy of the configuration.
func (s *Store) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// UpdateConfig mutates the configuration and persists it.
func (s *Store) UpdateConfig(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
	raw, err := json.Marshal(s.cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(k, v) VALUES('config', ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, string(raw))
	return err
}

// SetQuarkCookie persists a refreshed cookie.
func (s *Store) SetQuarkCookie(cookie string) error {
	return s.UpdateConfig(func(c *Config) { c.QuarkCookie = cookie })
}

// SetTianyiToken persists a refreshed login token.
func (s *Store) SetTianyiToken(t cloud189.Token) error {
	return s.UpdateConfig(func(c *Config) { c.TianyiToken = &t })
}

// Jobs returns all jobs.
func (s *Store) Jobs() ([]Job, error) {
	rows, err := s.db.Query(`SELECT id, name, kind, quark_account_id, tianyi_account_id, enabled, source_path, target_path, exts, include_rules, file_parallel,
		trigger_mode, cron, interval_minutes,
		delete_source, skip_existing_cas, cleanup_dirs, paused, external_gate, wash_enabled, threads, created_at, updated_at FROM jobs ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		var enabled, del, skip, cleanup, paused, extGate, wash int
		var created, updated int64
		if err := rows.Scan(&j.ID, &j.Name, &j.Kind, &j.QuarkAccountID, &j.TianyiAccountID, &enabled, &j.SourcePath, &j.TargetPath, &j.Exts, &j.IncludeRules, &j.FileParallel,
			&j.TriggerMode, &j.Cron, &j.IntervalMinutes,
			&del, &skip, &cleanup, &paused, &extGate, &wash, &j.Threads, &created, &updated); err != nil {
			return nil, err
		}
		if j.Kind == "" {
			j.Kind = "quark"
		}
		j.Enabled = enabled == 1
		j.DeleteSource = del == 1
		j.SkipExistingCAS = skip == 1
		j.CleanupDirs = cleanup == 1
		j.Paused = paused == 1
		j.ExternalGate = extGate == 1
		j.WashEnabled = wash == 1
		if j.TriggerMode == "" {
			j.TriggerMode = "cron"
		}
		if j.FileParallel < 1 {
			j.FileParallel = 4
		}
		j.CreatedAt = time.Unix(created, 0)
		j.UpdatedAt = time.Unix(updated, 0)
		out = append(out, j)
	}
	return out, rows.Err()
}

// Job returns one job.
func (s *Store) Job(id int64) (*Job, error) {
	jobs, err := s.Jobs()
	if err != nil {
		return nil, err
	}
	for i := range jobs {
		if jobs[i].ID == id {
			return &jobs[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// SaveJob inserts or updates a job.
func (s *Store) SaveJob(j *Job) (int64, error) {
	now := time.Now().Unix()
	enabled, del, skip, paused, extGate, wash := 0, 0, 0, 0, 0, 0
	if j.WashEnabled {
		wash = 1
	}
	if j.Enabled {
		enabled = 1
	}
	if j.DeleteSource {
		del = 1
	}
	if j.SkipExistingCAS {
		skip = 1
	}
	cleanup := 0
	if j.CleanupDirs {
		cleanup = 1
	}
	if j.Paused {
		paused = 1
	}
	if j.ExternalGate {
		extGate = 1
	}
	if j.Kind == "" {
		j.Kind = "quark"
	}
	if j.Threads < 1 {
		j.Threads = 8
	}
	if j.FileParallel < 1 {
		j.FileParallel = 4
	}
	if j.TriggerMode == "" {
		j.TriggerMode = "cron"
	}
	if j.IntervalMinutes < 0 {
		j.IntervalMinutes = 0
	}
	if j.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO jobs(name, kind, quark_account_id, tianyi_account_id, enabled, source_path, target_path, exts, include_rules, file_parallel,
			trigger_mode, cron, interval_minutes,
			delete_source, skip_existing_cas, cleanup_dirs, paused, external_gate, wash_enabled, threads, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			j.Name, j.Kind, j.QuarkAccountID, j.TianyiAccountID, enabled, j.SourcePath, j.TargetPath, j.Exts, j.IncludeRules, j.FileParallel,
			j.TriggerMode, j.Cron, j.IntervalMinutes,
			del, skip, cleanup, paused, extGate, wash, j.Threads, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE jobs SET name=?, kind=?, quark_account_id=?, tianyi_account_id=?, enabled=?, source_path=?, target_path=?, exts=?, include_rules=?, file_parallel=?,
		trigger_mode=?, cron=?, interval_minutes=?,
		delete_source=?, skip_existing_cas=?, cleanup_dirs=?, paused=?, external_gate=?, wash_enabled=?, threads=?, updated_at=? WHERE id=?`,
		j.Name, j.Kind, j.QuarkAccountID, j.TianyiAccountID, enabled, j.SourcePath, j.TargetPath, j.Exts, j.IncludeRules, j.FileParallel,
		j.TriggerMode, j.Cron, j.IntervalMinutes,
		del, skip, cleanup, paused, extGate, wash, j.Threads, now, j.ID)
	return j.ID, err
}

// DeleteJob removes a job and its related state. Existing transfer snapshots
// are kept permanently; no snapshot is synthesized on deletion (tasks that
// never transferred files have no snapshot).
func (s *Store) DeleteJob(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM run_items WHERE run_id IN (SELECT id FROM runs WHERE job_id=?)`,
		`DELETE FROM runs WHERE job_id=?`,
		`DELETE FROM done WHERE job_id=?`,
		`DELETE FROM ignored_files WHERE job_id=?`,
		`DELETE FROM jobs WHERE id=?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearDone forgets all completed transfers and abandoned-file records of a job.
func (s *Store) ClearDone(jobID int64) error {
	if _, err := s.db.Exec(`DELETE FROM done WHERE job_id=?`, jobID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM ignored_files WHERE job_id=?`, jobID)
	return err
}

// FindDone reports whether a transfer is already recorded.
func (s *Store) FindDone(jobID int64, srcPath, targetPath string, size, srcUpdated int64) (*Done, error) {
	var d Done
	err := s.db.QueryRow(`SELECT src_path, target_path, size, src_updated, cas_name FROM done
		WHERE job_id=? AND src_path=? AND target_path=? AND size=? AND src_updated=?`,
		jobID, srcPath, targetPath, size, srcUpdated).
		Scan(&d.SrcPath, &d.TargetPath, &d.Size, &d.SrcUpdated, &d.CASName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// MarkDone records a successful transfer.
func (s *Store) MarkDone(jobID int64, srcPath, targetPath string, size, srcUpdated int64, casName string) error {
	_, err := s.db.Exec(`INSERT INTO done(job_id, src_path, target_path, size, src_updated, cas_name, done_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(job_id, src_path, target_path) DO UPDATE SET
		size=excluded.size, src_updated=excluded.src_updated, cas_name=excluded.cas_name, done_at=excluded.done_at`,
		jobID, srcPath, targetPath, size, srcUpdated, casName, time.Now().Unix())
	return err
}

// CreateRun starts a run record.
func (s *Store) CreateRun(jobID int64, trigger string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO runs(job_id, trigger, status, started_at) VALUES(?,?,?,?)`,
		jobID, trigger, "running", time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateRun updates aggregate counters.
func (s *Store) UpdateRun(id int64, total, ok, skipped, failed int, bytes int64) error {
	_, err := s.db.Exec(`UPDATE runs SET total=?, ok=?, skipped=?, failed=?, bytes=? WHERE id=?`,
		total, ok, skipped, failed, bytes, id)
	return err
}

// FinishRun closes a run record.
func (s *Store) FinishRun(id int64, status string, total, ok, skipped, failed int, bytes int64, errMsg string) error {
	_, err := s.db.Exec(`UPDATE runs SET status=?, finished_at=?, total=?, ok=?, skipped=?, failed=?, bytes=?, error=? WHERE id=?`,
		status, time.Now().Unix(), total, ok, skipped, failed, bytes, errMsg, id)
	return err
}

// FailRunningRuns marks runs interrupted by a restart as failed.
func (s *Store) FailRunningRuns() error {
	_, err := s.db.Exec(`UPDATE runs SET status='failed', finished_at=?, error='程序重启，运行中断'
		WHERE status='running'`, time.Now().Unix())
	return err
}

// AddRunItem appends a run item and returns its id.
func (s *Store) AddRunItem(runID int64, name, src, dst string, size int64) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO run_items(run_id, name, source_path, target_path, size, status, started_at)
		VALUES(?,?,?,?,?, 'running', ?)`, runID, name, src, dst, size, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateRunItem updates status/progress/error of an item.
func (s *Store) UpdateRunItem(id int64, status string, progress int, errMsg string, finished bool) error {
	return s.UpdateRunItemEx(id, status, progress, errMsg, finished, false)
}

// UpdateRunItemEx also records whether the file hit 秒传.
func (s *Store) UpdateRunItemEx(id int64, status string, progress int, errMsg string, finished, rapid bool) error {
	var finishedAt any
	if finished {
		finishedAt = time.Now().Unix()
	}
	rapidInt := 0
	if rapid {
		rapidInt = 1
	}
	_, err := s.db.Exec(`UPDATE run_items SET status=?, progress=?, error=?, rapid=?, finished_at=? WHERE id=?`,
		status, progress, errMsg, rapidInt, finishedAt, id)
	return err
}

// UpdateRunItemBySource updates the latest run item matching a source path.
// Used when a task stops while a file was paused and its status must flip to
// resumable even though the item id is not tracked by the queue.
func (s *Store) UpdateRunItemBySource(runID int64, srcPath, status string, progress int, errMsg string) error {
	_, err := s.db.Exec(`UPDATE run_items SET status=?, progress=?, error=?, finished_at=? WHERE run_id=? AND source_path=?`,
		status, progress, errMsg, time.Now().Unix(), runID, srcPath)
	return err
}

// FinishRunItem closes an item and records its transfer summary.
func (s *Store) FinishRunItem(id int64, status, errMsg string, rapid bool, downSpeed, upSpeed int64) error {
	rapidInt := 0
	if rapid {
		rapidInt = 1
	}
	_, err := s.db.Exec(`UPDATE run_items SET status=?, progress=?, error=?, rapid=?,
		download_speed=?, upload_speed=?, finished_at=? WHERE id=?`,
		status, 100, errMsg, rapidInt, downSpeed, upSpeed, time.Now().Unix(), id)
	return err
}

// Runs returns the latest runs.
func (s *Store) Runs(jobID int64, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT r.id, r.job_id, COALESCE(j.name,''), r.trigger, r.status, r.started_at, r.finished_at,
		r.total, r.ok, r.skipped, r.failed, r.bytes, r.error
		FROM runs r LEFT JOIN jobs j ON j.id = r.job_id`
	var rows *sql.Rows
	var err error
	if jobID > 0 {
		rows, err = s.db.Query(q+` WHERE r.job_id=? ORDER BY r.id DESC LIMIT ?`, jobID, limit)
	} else {
		rows, err = s.db.Query(q+` ORDER BY r.id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRuns(rows)
}

func scanRuns(rows *sql.Rows) ([]Run, error) {
	out := make([]Run, 0, 8) // never nil: JSON must be [] not null
	for rows.Next() {
		var r Run
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&r.ID, &r.JobID, &r.JobName, &r.Trigger, &r.Status, &started, &finished,
			&r.Total, &r.OK, &r.Skipped, &r.Failed, &r.Bytes, &r.Error); err != nil {
			return nil, err
		}
		r.StartedAt = time.Unix(started, 0)
		if finished.Valid {
			t := time.Unix(finished.Int64, 0)
			r.FinishedAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Run returns one run.
func (s *Store) Run(id int64) (*Run, error) {
	rows, err := s.db.Query(`SELECT r.id, r.job_id, COALESCE(j.name,''), r.trigger, r.status, r.started_at,
		r.finished_at, r.total, r.ok, r.skipped, r.failed, r.bytes, r.error
		FROM runs r LEFT JOIN jobs j ON j.id = r.job_id WHERE r.id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs, err := scanRuns(rows)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, sql.ErrNoRows
	}
	return &runs[0], nil
}

// RunItems returns the items of a run.
func (s *Store) RunItems(runID int64) ([]RunItem, error) {
	rows, err := s.db.Query(`SELECT id, run_id, name, source_path, target_path, size, status, progress,
		rapid, download_speed, upload_speed, error, started_at, finished_at FROM run_items WHERE run_id=? ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RunItem, 0, 8) // never nil: JSON must be [] not null
	for rows.Next() {
		var it RunItem
		var started int64
		var finished sql.NullInt64
		var rapid int
		if err := rows.Scan(&it.ID, &it.RunID, &it.Name, &it.SourcePath, &it.TargetPath, &it.Size,
			&it.Status, &it.Progress, &rapid, &it.DownloadSpeed, &it.UploadSpeed, &it.Error, &started, &finished); err != nil {
			return nil, err
		}
		it.Rapid = rapid == 1
		it.StartedAt = time.Unix(started, 0)
		if finished.Valid {
			t := time.Unix(finished.Int64, 0)
			it.FinishedAt = &t
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RunHasResumableItems reports whether a run has files that were in progress
// when the task was stopped and can be resumed.
func (s *Store) RunHasResumableItems(runID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM run_items WHERE run_id=? AND status='resumable'`, runID).Scan(&n)
	return n > 0, err
}

// Summary aggregates overall counters for the dashboard.
func (s *Store) Summary() (jobs, runs, okFiles int, bytes int64, err error) {
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&jobs); err != nil {
		return
	}
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs); err != nil {
		return
	}
	if err = s.db.QueryRow(`SELECT COALESCE(SUM(ok),0), COALESCE(SUM(bytes),0) FROM runs`).Scan(&okFiles, &bytes); err != nil {
		return
	}
	return
}

// String helps debugging.
func (s *Store) String() string { return fmt.Sprintf("store(%p)", s.db) }
