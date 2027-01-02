// Package emby implements the standalone 189pic_emby module: Tianyi CAS
// scanning, STRM generation, 302 playback proxy and Emby client proxy.
package emby

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	_ "modernc.org/sqlite"
)

type Config struct {
	AdminPasswordHash     string      `json:"adminPasswordHash"`
	SessionSecret         string      `json:"sessionSecret"`
	PlayBaseURL           string      `json:"playBaseUrl"`
	BackendURL            string      `json:"backendUrl"`
	EmbyAPIKey            string      `json:"embyApiKey"`
	EmbyAutoRefresh       bool        `json:"embyAutoRefresh"`
	EmbyStrictStream      bool        `json:"embyStrictStream"`
	TempDir               string      `json:"tempDir"`
	STRMDir               string      `json:"strmDir"`
	ScanIntervalMin       int         `json:"scanIntervalMinutes"`
	RequestIntervalMS     int         `json:"requestIntervalMs"`
	MaxDirsPerScan        int         `json:"maxDirsPerScan"`
	MaxRequestsScan       int         `json:"maxRequestsPerScan"`
	MaxScanSeconds        int         `json:"maxScanSeconds"`
	TianyiExtraHosts      string      `json:"tianyiExtraHosts"`
	StrictDirectHost      bool        `json:"strictDirectHost"`
	EmbyPathMap           string      `json:"embyPathMap"`
	DirectURLCacheSec     int         `json:"directUrlCacheSeconds"`
	TMDBAPIKey            string      `json:"tmdbApiKey"`
	TMDBProxy             string      `json:"tmdbProxy"`
	TMDBLanguage          string      `json:"tmdbLanguage"`
	TMDBAPIBase           string      `json:"tmdbApiBase"`
	TMDBImageBase         string      `json:"tmdbImageBase"`
	Proxy                 ProxyConfig `json:"proxy"`
	OrganizeEnabled       bool        `json:"organizeEnabled"`
	OrganizedDir          string      `json:"organizedDir"`
	OrganizeMovieTemplate string      `json:"organizeMovieTemplate"`
	OrganizeTVTemplate    string      `json:"organizeTvTemplate"`
	OrganizeRulesJSON     string      `json:"organizeRulesJson"`
	OrganizeRulesVersion  int64       `json:"organizeRulesVersion"`
}

// ProxyConfig is the emby module global network proxy. Only TMDB metadata
// requests may use it; everything else (cloud189, Emby) stays direct.
type ProxyConfig struct {
	URL        string `json:"url"`
	UseForTMDB bool   `json:"useForTMDB"`
}

type Account struct {
	ID          int64           `json:"id"`
	Name        string          `json:"name"`
	Remark      string          `json:"remark"`
	Username    string          `json:"username,omitempty"`
	Token       *cloud189.Token `json:"-"`
	Status      string          `json:"status"`
	LastError   string          `json:"lastError,omitempty"`
	LastCheckAt int64           `json:"lastCheckAt"`
	IsDefault   bool            `json:"isDefault"`
	CreatedAt   int64           `json:"createdAt"`
	UpdatedAt   int64           `json:"updatedAt"`
}

type Root struct {
	ID          int64  `json:"id"`
	AccountID   int64  `json:"accountId"`
	Name        string `json:"name"`
	RemotePath  string `json:"remotePath"`
	LocalSubdir string `json:"localSubdir"`
	Exclude     string `json:"exclude,omitempty"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
}

type DirRecord struct {
	AccountID     int64  `json:"accountId"`
	RootID        int64  `json:"rootId"`
	DirID         string `json:"dirId"`
	ParentID      string `json:"parentId"`
	Path          string `json:"path"` // relative to root remote path
	Missing       bool   `json:"missing"`
	LastScanAt    int64  `json:"lastScanAt"`
	NextScanAt    int64  `json:"nextScanAt"`
	Generation    int64  `json:"generation"`
	LastError     string `json:"lastError,omitempty"`
	LastChangedAt int64  `json:"lastChangedAt"`
}

type Resource struct {
	AccountID         int64    `json:"accountId"`
	CASID             string   `json:"casId"`
	RootID            int64    `json:"rootId"`
	ParentDirID       string   `json:"parentDirId"`
	CASPath           string   `json:"casPath"`
	CASName           string   `json:"casName"`
	TargetName        string   `json:"targetName"`
	RelPath           string   `json:"relPath"`
	Size              int64    `json:"size"`
	MD5               string   `json:"md5"`
	SliceMD5          string   `json:"sliceMd5"`
	SliceMD5s         []string `json:"sliceMd5s,omitempty"`
	SliceSize         int64    `json:"sliceSize"`
	EffectiveSlice    int64    `json:"effectiveSliceSize"`
	SliceSource       string   `json:"sliceSource"`
	ModTime           int64    `json:"modTime"`
	STRMPath          string   `json:"strmPath"` // relative to STRM_DIR
	Token             string   `json:"token"`
	Status            string   `json:"status"`            // active / strm_missing / cas_missing / invalid / cas_deleted
	STRMManualDeleted bool     `json:"strmManualDeleted"` // legacy flag kept for DB/API compatibility
	LastSeenAt        int64    `json:"lastSeenAt"`
	UpdatedAt         int64    `json:"updatedAt"`
}

type BlockedItem struct {
	Token         string `json:"token"`
	AccountID     int64  `json:"accountId"`
	CASID         string `json:"casId"`
	RootID        int64  `json:"rootId"`
	CASPath       string `json:"casPath"`
	TargetName    string `json:"targetName"`
	STRMPath      string `json:"strmPath"`
	Reason        string `json:"reason"`
	Attempts      int    `json:"attempts"`
	FirstFailedAt int64  `json:"firstFailedAt"`
	LastFailedAt  int64  `json:"lastFailedAt"`
	Status        string `json:"status"` // active / cas_deleted
}

type Store struct {
	db   *sql.DB
	path string
}

func DefaultConfig(strmDir string) Config {
	if strings.TrimSpace(strmDir) == "" {
		strmDir = "./emby-strm"
	}
	return Config{
		BackendURL:            "http://127.0.0.1:8096",
		EmbyStrictStream:      true,
		TempDir:               "/189pic_emby_temp",
		STRMDir:               strmDir,
		ScanIntervalMin:       60,
		RequestIntervalMS:     500,
		MaxDirsPerScan:        500,
		MaxRequestsScan:       500,
		MaxScanSeconds:        300,
		DirectURLCacheSec:     1800,
		TMDBLanguage:          "zh-CN",
		OrganizeEnabled:       true,
		OrganizedDir:          "./emby-organized",
		OrganizeMovieTemplate: DefaultMovieTemplate,
		OrganizeTVTemplate:    DefaultTVTemplate,
		OrganizeRulesVersion:  1,
	}
}

func Open(dataDir, strmDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "data.db")
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// Older versions treated manual STRM deletion as permanent. Clear that
	// blocking flag on startup so the next scan can rebuild and re-organize.
	s.ClearLegacySTRMDeleted()
	// Old restore requests sent lazyCheck=1 and falsely archived every
	// resource as harmonized. Clear those false positives once and let
	// playback re-check on demand; genuine failures will re-archive.
	s.ClearLegacyFalseBlocked()
	cfg := s.Config()
	if cfg.STRMDir == "" || cfg.STRMDir == "./emby-strm" && strings.TrimSpace(strmDir) != "" {
		cfg.STRMDir = strmDir
	}
	if cfg.ScanIntervalMin <= 0 {
		cfg.ScanIntervalMin = 60
	}
	if cfg.RequestIntervalMS < 0 {
		cfg.RequestIntervalMS = 500
	}
	if cfg.MaxDirsPerScan <= 0 {
		cfg.MaxDirsPerScan = 500
	}
	if cfg.MaxRequestsScan <= 0 {
		cfg.MaxRequestsScan = 500
	}
	if cfg.MaxScanSeconds <= 0 {
		cfg.MaxScanSeconds = 300
	}
	if cfg.TempDir == "" {
		cfg.TempDir = "/189pic_emby_temp"
	}
	if cfg.BackendURL == "" {
		cfg.BackendURL = "http://127.0.0.1:8096"
	}
	if cfg.DirectURLCacheSec < 0 {
		cfg.DirectURLCacheSec = 1800
	}
	if cfg.TMDBLanguage == "" {
		cfg.TMDBLanguage = "zh-CN"
	}
	// Migrate the legacy single-field TMDB proxy to the structured proxy config.
	if strings.TrimSpace(cfg.Proxy.URL) == "" && strings.TrimSpace(cfg.TMDBProxy) != "" {
		cfg.Proxy.URL = strings.TrimSpace(cfg.TMDBProxy)
		cfg.Proxy.UseForTMDB = true
		cfg.TMDBProxy = ""
	}
	if cfg.OrganizedDir == "" {
		cfg.OrganizedDir = "./emby-organized"
	}
	if cfg.OrganizeMovieTemplate == "" {
		cfg.OrganizeMovieTemplate = DefaultMovieTemplate
	}
	if cfg.OrganizeTVTemplate == "" {
		cfg.OrganizeTVTemplate = DefaultTVTemplate
	}
	if cfg.OrganizeRulesVersion <= 0 {
		cfg.OrganizeRulesVersion = 1
	}
	templatesUpgraded := false
	if cfg.OrganizeMovieTemplate == legacyMovieTemplate {
		cfg.OrganizeMovieTemplate = DefaultMovieTemplate
		templatesUpgraded = true
	}
	if cfg.OrganizeTVTemplate == legacyTVTemplate {
		cfg.OrganizeTVTemplate = DefaultTVTemplate
		templatesUpgraded = true
	}
	if templatesUpgraded {
		cfg.OrganizeRulesVersion++
	}
	if err := s.SaveConfig(func(c *Config) { *c = cfg }); err != nil {
		db.Close()
		return nil, err
	}
	if templatesUpgraded {
		s.EnqueueAllOrganize("default_template_upgrade")
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Path() string { return s.path }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS settings (k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS accounts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  remark TEXT NOT NULL DEFAULT '',
  username TEXT NOT NULL DEFAULT '',
  token_json TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  last_check_at INTEGER NOT NULL DEFAULT 0,
  is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS roots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL,
  name TEXT NOT NULL,
  remote_path TEXT NOT NULL,
  local_subdir TEXT NOT NULL DEFAULT '',
  exclude TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS dirs (
  account_id INTEGER NOT NULL,
  root_id INTEGER NOT NULL,
  dir_id TEXT NOT NULL,
  parent_id TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  missing INTEGER NOT NULL DEFAULT 0,
  last_scan_at INTEGER NOT NULL DEFAULT 0,
  next_scan_at INTEGER NOT NULL DEFAULT 0,
  generation INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  last_changed_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(account_id, dir_id)
);
CREATE TABLE IF NOT EXISTS resources (
  account_id INTEGER NOT NULL,
  cas_id TEXT NOT NULL,
  root_id INTEGER NOT NULL,
  parent_dir_id TEXT NOT NULL DEFAULT '',
  cas_path TEXT NOT NULL,
  cas_name TEXT NOT NULL,
  target_name TEXT NOT NULL,
  rel_path TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  md5 TEXT NOT NULL DEFAULT '',
  slice_md5 TEXT NOT NULL DEFAULT '',
  slice_md5s TEXT NOT NULL DEFAULT '',
  slice_size INTEGER NOT NULL DEFAULT 0,
  effective_slice_size INTEGER NOT NULL DEFAULT 0,
  slice_source TEXT NOT NULL DEFAULT '',
  mod_time INTEGER NOT NULL DEFAULT 0,
  strm_path TEXT NOT NULL DEFAULT '',
  token TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL DEFAULT 'active',
  strm_manual_deleted INTEGER NOT NULL DEFAULT 0,
  last_seen_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(account_id, cas_id)
);
CREATE TABLE IF NOT EXISTS blocked (
  token TEXT PRIMARY KEY,
  account_id INTEGER NOT NULL,
  cas_id TEXT NOT NULL,
  root_id INTEGER NOT NULL,
  cas_path TEXT NOT NULL,
  target_name TEXT NOT NULL,
  strm_path TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 1,
  first_failed_at INTEGER NOT NULL,
  last_failed_at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'active'
);
`)
	if err != nil {
		return err
	}
	// Upgrade databases created before newer columns were added.
	_, _ = s.db.Exec(`ALTER TABLE dirs ADD COLUMN missing INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE resources ADD COLUMN rel_path TEXT NOT NULL DEFAULT ''`)
	if err := s.migrateOrganize(); err != nil {
		return err
	}
	return nil
}

func (s *Store) Config() Config {
	cfg := DefaultConfig("./emby-strm")
	var raw string
	if err := s.db.QueryRow(`SELECT v FROM settings WHERE k='config'`).Scan(&raw); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg
}

func (s *Store) SaveConfig(fn func(*Config)) error {
	cfg := s.Config()
	fn(&cfg)
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(k,v) VALUES('config',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(raw))
	return err
}

// --- accounts ---

func (s *Store) Accounts() ([]Account, error) {
	rows, err := s.db.Query(`SELECT id,name,remark,username,token_json,status,last_error,last_check_at,is_default,created_at,updated_at FROM accounts ORDER BY is_default DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		var tok string
		var def int
		if err := rows.Scan(&a.ID, &a.Name, &a.Remark, &a.Username, &tok, &a.Status, &a.LastError, &a.LastCheckAt, &def, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		if strings.TrimSpace(tok) != "" {
			var t cloud189.Token
			if json.Unmarshal([]byte(tok), &t) == nil {
				a.Token = &t
			}
		}
		a.IsDefault = def == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) Account(id int64) (*Account, error) {
	list, err := s.Accounts()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s *Store) DefaultAccount() (*Account, error) {
	list, err := s.Accounts()
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func (s *Store) SaveAccount(a *Account) (int64, error) {
	now := time.Now().Unix()
	tok := ""
	if a.Token != nil {
		if raw, err := json.Marshal(a.Token); err == nil {
			tok = string(raw)
		}
	}
	if a.ID == 0 {
		def := a.IsDefault
		if !def {
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM accounts WHERE is_default=1`).Scan(&n)
			def = n == 0
		}
		if def {
			_, _ = s.db.Exec(`UPDATE accounts SET is_default=0`)
		}
		d := 0
		if def {
			d = 1
		}
		res, err := s.db.Exec(`INSERT INTO accounts(name,remark,username,token_json,status,last_error,last_check_at,is_default,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			a.Name, a.Remark, a.Username, tok, a.Status, a.LastError, a.LastCheckAt, d, now, now)
		if err != nil {
			return 0, err
		}
		a.ID, _ = res.LastInsertId()
		a.IsDefault = def
		return a.ID, nil
	}
	if tok == "" {
		if old, err := s.Account(a.ID); err == nil && old.Token != nil {
			if raw, err := json.Marshal(old.Token); err == nil {
				tok = string(raw)
			}
		}
	}
	_, err := s.db.Exec(`UPDATE accounts SET name=?,remark=?,username=?,token_json=?,status=?,last_error=?,last_check_at=?,updated_at=? WHERE id=?`,
		a.Name, a.Remark, a.Username, tok, a.Status, a.LastError, a.LastCheckAt, now, a.ID)
	return a.ID, err
}

func (s *Store) SetAccountToken(id int64, t cloud189.Token) error {
	raw, _ := json.Marshal(t)
	_, err := s.db.Exec(`UPDATE accounts SET token_json=?, status='logged_in', last_error='', last_check_at=?, updated_at=? WHERE id=?`,
		string(raw), time.Now().Unix(), time.Now().Unix(), id)
	return err
}

func (s *Store) UpdateAccountState(id int64, status, lastError string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`UPDATE accounts SET status=?, last_error=?, last_check_at=?, updated_at=? WHERE id=?`, status, lastError, now, now, id)
	return err
}

func (s *Store) SetDefaultAccount(id int64) error {
	if _, err := s.Account(id); err != nil {
		return errors.New("账号不存在")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE accounts SET is_default=CASE WHEN id=? THEN 1 ELSE 0 END`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteAccount(id int64) error {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM roots WHERE account_id=?`, id).Scan(&n)
	if n > 0 {
		return errors.New("账号仍被监控目录引用，请先删除监控目录")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM accounts WHERE id=?`, id); err != nil {
		return err
	}
	var hasDefault int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE is_default=1`).Scan(&hasDefault)
	if hasDefault == 0 {
		var nextID int64
		if err := tx.QueryRow(`SELECT id FROM accounts ORDER BY id LIMIT 1`).Scan(&nextID); err == nil {
			_, _ = tx.Exec(`UPDATE accounts SET is_default=1 WHERE id=?`, nextID)
		}
	}
	return tx.Commit()
}

// --- roots ---

func (s *Store) Roots() ([]Root, error) {
	rows, err := s.db.Query(`SELECT id,account_id,name,remote_path,local_subdir,exclude,enabled,created_at,updated_at FROM roots ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Root{}
	for rows.Next() {
		var r Root
		var en int
		if err := rows.Scan(&r.ID, &r.AccountID, &r.Name, &r.RemotePath, &r.LocalSubdir, &r.Exclude, &en, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = en == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Root(id int64) (*Root, error) {
	list, err := s.Roots()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s *Store) SaveRoot(r *Root) (int64, error) {
	now := time.Now().Unix()
	en := 0
	if r.Enabled {
		en = 1
	}
	if r.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO roots(account_id,name,remote_path,local_subdir,exclude,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			r.AccountID, r.Name, r.RemotePath, r.LocalSubdir, r.Exclude, en, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE roots SET account_id=?,name=?,remote_path=?,local_subdir=?,exclude=?,enabled=?,updated_at=? WHERE id=?`,
		r.AccountID, r.Name, r.RemotePath, r.LocalSubdir, r.Exclude, en, now, r.ID)
	return r.ID, err
}

func (s *Store) DeleteRoot(id int64) error {
	_, err := s.db.Exec(`DELETE FROM roots WHERE id=?`, id)
	return err
}

// --- dirs ---

func (s *Store) Dirs(accountID int64, rootID int64) ([]DirRecord, error) {
	rows, err := s.db.Query(`SELECT account_id,root_id,dir_id,parent_id,path,missing,last_scan_at,next_scan_at,generation,last_error,last_changed_at FROM dirs WHERE account_id=? AND root_id=? ORDER BY last_scan_at,dir_id`, accountID, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirRecord{}
	for rows.Next() {
		var d DirRecord
		var missing int
		if err := rows.Scan(&d.AccountID, &d.RootID, &d.DirID, &d.ParentID, &d.Path, &missing, &d.LastScanAt, &d.NextScanAt, &d.Generation, &d.LastError, &d.LastChangedAt); err != nil {
			return nil, err
		}
		d.Missing = missing == 1
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Dir(accountID int64, dirID string) (*DirRecord, error) {
	var d DirRecord
	var missing int
	err := s.db.QueryRow(`SELECT account_id,root_id,dir_id,parent_id,path,missing,last_scan_at,next_scan_at,generation,last_error,last_changed_at FROM dirs WHERE account_id=? AND dir_id=?`, accountID, dirID).
		Scan(&d.AccountID, &d.RootID, &d.DirID, &d.ParentID, &d.Path, &missing, &d.LastScanAt, &d.NextScanAt, &d.Generation, &d.LastError, &d.LastChangedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.Missing = missing == 1
	return &d, nil
}

// ResetScanDue marks all persisted directories as due on the next scan. It is
// used by manual "scan now" to force an immediate bounded pass while keeping
// directories that exceed the scan budget due for the following pass.
func (s *Store) ResetScanDue() error {
	_, err := s.db.Exec(`UPDATE dirs SET next_scan_at=0`)
	return err
}

func (s *Store) SaveDir(d DirRecord) error {
	missing := 0
	if d.Missing {
		missing = 1
	}
	_, err := s.db.Exec(`INSERT INTO dirs(account_id,root_id,dir_id,parent_id,path,missing,last_scan_at,next_scan_at,generation,last_error,last_changed_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,dir_id) DO UPDATE SET root_id=excluded.root_id,parent_id=excluded.parent_id,path=excluded.path,missing=excluded.missing,
			last_scan_at=excluded.last_scan_at,next_scan_at=excluded.next_scan_at,generation=excluded.generation,last_error=excluded.last_error,last_changed_at=excluded.last_changed_at`,
		d.AccountID, d.RootID, d.DirID, d.ParentID, d.Path, missing, d.LastScanAt, d.NextScanAt, d.Generation, d.LastError, d.LastChangedAt)
	return err
}

// MarkResourcesUnderDirMissing marks resources of an unreachable directory as
// cas_missing without deleting CAS files, directories or local STRM files.
func (s *Store) MarkResourcesUnderDirMissing(accountID int64, parentDirID string) (int64, error) {
	rows, err := s.db.Query(`SELECT token FROM resources WHERE account_id=? AND parent_dir_id=? AND status NOT IN ('cas_deleted','invalid','cas_missing')`, accountID, parentDirID)
	if err != nil {
		return 0, err
	}
	tokens := []string{}
	for rows.Next() {
		var token string
		if rows.Scan(&token) == nil {
			tokens = append(tokens, token)
		}
	}
	rows.Close()
	res, err := s.db.Exec(`UPDATE resources SET status='cas_missing', updated_at=? WHERE account_id=? AND parent_dir_id=? AND status NOT IN ('cas_deleted','invalid','cas_missing')`,
		time.Now().Unix(), accountID, parentDirID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	for _, token := range tokens {
		s.EnqueueOrganize(token, "dir_missing")
	}
	return n, nil
}

// --- resources ---

func scanResource(row interface{ Scan(...any) error }) (Resource, error) {
	var r Resource
	var md5s string
	var manual int
	err := row.Scan(&r.AccountID, &r.CASID, &r.RootID, &r.ParentDirID, &r.CASPath, &r.CASName, &r.TargetName, &r.RelPath,
		&r.Size, &r.MD5, &r.SliceMD5, &md5s, &r.SliceSize, &r.EffectiveSlice, &r.SliceSource, &r.ModTime,
		&r.STRMPath, &r.Token, &r.Status, &manual, &r.LastSeenAt, &r.UpdatedAt)
	if err != nil {
		return r, err
	}
	r.STRMManualDeleted = manual == 1
	if md5s != "" {
		_ = json.Unmarshal([]byte(md5s), &r.SliceMD5s)
	}
	return r, nil
}

const resourceCols = `account_id,cas_id,root_id,parent_dir_id,cas_path,cas_name,target_name,rel_path,size,md5,slice_md5,slice_md5s,slice_size,effective_slice_size,slice_source,mod_time,strm_path,token,status,strm_manual_deleted,last_seen_at,updated_at`

func (s *Store) Resources() ([]Resource, error) {
	rows, err := s.db.Query(`SELECT ` + resourceCols + ` FROM resources ORDER BY updated_at DESC,cas_path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Resource{}
	for rows.Next() {
		r, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ResourceByToken(token string) (*Resource, error) {
	row := s.db.QueryRow(`SELECT `+resourceCols+` FROM resources WHERE token=?`, token)
	r, err := scanResource(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ResourceByCAS(accountID int64, casID string) (*Resource, error) {
	row := s.db.QueryRow(`SELECT `+resourceCols+` FROM resources WHERE account_id=? AND cas_id=?`, accountID, casID)
	r, err := scanResource(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// PendingMetadataResources returns active resources whose .cas metadata has
// not been parsed yet, newest first. Used by background prefetch.
func (s *Store) PendingMetadataResources(limit int) ([]Resource, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT `+resourceCols+` FROM resources
		WHERE status='active' AND (md5='' OR effective_slice_size=0)
		ORDER BY updated_at DESC, cas_path LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Resource{}
	for rows.Next() {
		r, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ResourcesUnderDir(accountID int64, parentDirID string) ([]Resource, error) {
	rows, err := s.db.Query(`SELECT `+resourceCols+` FROM resources WHERE account_id=? AND parent_dir_id=?`, accountID, parentDirID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Resource{}
	for rows.Next() {
		r, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) SaveResource(r Resource) error {
	md5s := ""
	if len(r.SliceMD5s) > 0 {
		raw, _ := json.Marshal(r.SliceMD5s)
		md5s = string(raw)
	}
	manual := 0
	if r.STRMManualDeleted {
		manual = 1
	}
	if r.UpdatedAt == 0 {
		r.UpdatedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`INSERT INTO resources(`+resourceCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,cas_id) DO UPDATE SET root_id=excluded.root_id,parent_dir_id=excluded.parent_dir_id,
			cas_path=excluded.cas_path,cas_name=excluded.cas_name,target_name=excluded.target_name,rel_path=excluded.rel_path,size=excluded.size,
			md5=excluded.md5,slice_md5=excluded.slice_md5,slice_md5s=excluded.slice_md5s,slice_size=excluded.slice_size,
			effective_slice_size=excluded.effective_slice_size,slice_source=excluded.slice_source,mod_time=excluded.mod_time,
			strm_path=excluded.strm_path,token=excluded.token,status=excluded.status,strm_manual_deleted=excluded.strm_manual_deleted,
			last_seen_at=excluded.last_seen_at,updated_at=excluded.updated_at`,
		r.AccountID, r.CASID, r.RootID, r.ParentDirID, r.CASPath, r.CASName, r.TargetName, r.RelPath, r.Size, r.MD5, r.SliceMD5, md5s,
		r.SliceSize, r.EffectiveSlice, r.SliceSource, r.ModTime, r.STRMPath, r.Token, r.Status, manual, r.LastSeenAt, r.UpdatedAt)
	return err
}

func (s *Store) UpdateResourceStatus(accountID int64, casID, status string) error {
	_, err := s.db.Exec(`UPDATE resources SET status=?, updated_at=? WHERE account_id=? AND cas_id=?`, status, time.Now().Unix(), accountID, casID)
	return err
}

// ResolveResourceByEmbyPath finds the resource behind an Emby media path. It
// tries exact STRM path, configured prefix maps, then a unique suffix match on
// the relative STRM path / basename.
func normalizeSlashPath(raw string) string {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" {
		return ""
	}
	clean := path.Clean(raw)
	if len(clean) >= 2 && clean[1] == ':' {
		clean = strings.ToUpper(clean[:1]) + clean[1:]
	}
	return clean
}

func (s *Store) ResolveResourceByEmbyPath(embyPath, strmDir, pathMap string) (*Resource, error) {
	return s.ResolveResourceByEmbyPathInDirs(embyPath, strmDir, "", pathMap)
}

// ResolveResourceByEmbyPathInDirs resolves an Emby media path against both
// the original STRM directory and the organized hardlink directory.
func (s *Store) ResolveResourceByEmbyPathInDirs(embyPath, strmDir, organizedDir, pathMap string) (*Resource, error) {
	p := normalizeSlashPath(embyPath)
	if p == "" || p == "." {
		return nil, nil
	}
	cleanLocal := normalizeSlashPath(strmDir)
	cleanOrg := normalizeSlashPath(organizedDir)
	all, err := s.Resources()
	if err != nil {
		return nil, err
	}
	byToken := make(map[string]Resource, len(all))
	for i := range all {
		byToken[all[i].Token] = all[i]
	}
	targets := map[string]string{}
	if cleanOrg != "" {
		targets, _ = s.OrganizedTargetPaths()
	}
	// Apply configured prefix maps: "embyPrefix=localPrefix" per line.
	candidates := []string{p}
	for _, line := range strings.Split(pathMap, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		ep := strings.TrimRight(normalizeSlashPath(parts[0]), "/")
		localPrefix := normalizeSlashPath(parts[1])
		if ep != "" && strings.HasPrefix(p, ep+"/") {
			candidates = append(candidates, path.Join(localPrefix, strings.TrimPrefix(p, ep+"/")))
		}
	}
	matchExact := func(candidate string) *Resource {
		if cleanLocal != "" {
			for i := range all {
				rel := normalizeSlashPath(all[i].STRMPath)
				if rel != "" && path.Join(cleanLocal, rel) == candidate {
					r := all[i]
					return &r
				}
			}
		}
		if cleanOrg != "" {
			for token, targetRel := range targets {
				rel := normalizeSlashPath(targetRel)
				if rel != "" && path.Join(cleanOrg, rel) == candidate {
					if r, ok := byToken[token]; ok {
						rr := r
						return &rr
					}
				}
			}
		}
		return nil
	}
	for _, candidate := range candidates {
		if r := matchExact(candidate); r != nil {
			return r, nil
		}
	}
	relMatches := map[string]Resource{}
	baseMatches := map[string]Resource{}
	addRelMatch := func(r Resource, rel string) {
		rel = strings.TrimPrefix(normalizeSlashPath(rel), "/")
		if rel == "" || rel == "." {
			return
		}
		if strings.HasSuffix(p, "/"+rel) {
			relMatches[r.Token] = r
			return
		}
		base := path.Base(rel)
		if base != "" && base != "." && strings.HasSuffix(p, "/"+base) {
			baseMatches[r.Token] = r
		}
	}
	for i := range all {
		addRelMatch(all[i], all[i].STRMPath)
		if rel := targets[all[i].Token]; rel != "" {
			addRelMatch(all[i], rel)
		}
	}
	if len(relMatches) == 1 {
		for _, r := range relMatches {
			return &r, nil
		}
	}
	if len(relMatches) > 1 {
		return nil, nil
	}
	if len(baseMatches) == 1 {
		for _, r := range baseMatches {
			return &r, nil
		}
	}
	return nil, nil
}

// --- blocked ---

func (s *Store) RecordBlocked(r *Resource, reason string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`INSERT INTO blocked(token,account_id,cas_id,root_id,cas_path,target_name,strm_path,reason,attempts,first_failed_at,last_failed_at,status)
		VALUES(?,?,?,?,?,?,?,?,1,?,?,'active')
		ON CONFLICT(token) DO UPDATE SET account_id=excluded.account_id,cas_id=excluded.cas_id,root_id=excluded.root_id,
			cas_path=excluded.cas_path,target_name=excluded.target_name,strm_path=excluded.strm_path,reason=excluded.reason,
			attempts=blocked.attempts+1,first_failed_at=CASE WHEN blocked.status='active' THEN blocked.first_failed_at ELSE excluded.first_failed_at END,
			last_failed_at=excluded.last_failed_at,status='active'`,
		r.Token, r.AccountID, r.CASID, r.RootID, r.CASPath, r.TargetName, r.STRMPath, reason, now, now)
	return err
}

func (s *Store) BlockedItems() ([]BlockedItem, error) {
	rows, err := s.db.Query(`SELECT token,account_id,cas_id,root_id,cas_path,target_name,strm_path,reason,attempts,first_failed_at,last_failed_at,status FROM blocked ORDER BY last_failed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BlockedItem{}
	for rows.Next() {
		var b BlockedItem
		if err := rows.Scan(&b.Token, &b.AccountID, &b.CASID, &b.RootID, &b.CASPath, &b.TargetName, &b.STRMPath, &b.Reason, &b.Attempts, &b.FirstFailedAt, &b.LastFailedAt, &b.Status); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) BlockedByToken(token string) (*BlockedItem, error) {
	var b BlockedItem
	err := s.db.QueryRow(`SELECT token,account_id,cas_id,root_id,cas_path,target_name,strm_path,reason,attempts,first_failed_at,last_failed_at,status FROM blocked WHERE token=?`, token).
		Scan(&b.Token, &b.AccountID, &b.CASID, &b.RootID, &b.CASPath, &b.TargetName, &b.STRMPath, &b.Reason, &b.Attempts, &b.FirstFailedAt, &b.LastFailedAt, &b.Status)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) DeleteBlocked(token string) error {
	_, err := s.db.Exec(`DELETE FROM blocked WHERE token=?`, token)
	return err
}

func (s *Store) MarkBlockedCASDeleted(token string) error {
	_, err := s.db.Exec(`UPDATE blocked SET status='cas_deleted' WHERE token=?`, token)
	return err
}

func (s *Store) MarkBlockedByCAS(accountID int64, casID string) error {
	_, err := s.db.Exec(`UPDATE blocked SET status='cas_deleted' WHERE account_id=? AND cas_id=?`, accountID, casID)
	return err
}

func (s *Store) Counts() map[string]int {
	out := map[string]int{}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM resources WHERE status='active'`).Scan(&n)
	out["resources"] = n
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM resources WHERE status='cas_missing'`).Scan(&n)
	out["missing"] = n
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM resources WHERE status='strm_missing'`).Scan(&n)
	out["strmMissing"] = n
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM blocked WHERE status='active'`).Scan(&n)
	out["blocked"] = n
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM dirs`).Scan(&n)
	out["dirs"] = n
	return out
}
