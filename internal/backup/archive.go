package backup

import (
	"archive/zip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

const (
	// FormatVersion is the current backup archive format.
	FormatVersion = 1
	// ModuleTransfer is the transfer module (port 9696).
	ModuleTransfer = "transfer"
	// ModuleBench is the workbench module (port 9697).
	ModuleBench = "bench"

	maxArchiveDBSize = 512 << 20
)

// Manifest describes one backup archive.
type Manifest struct {
	FormatVersion int    `json:"formatVersion"`
	Module        string `json:"module"`
	AppVersion    string `json:"appVersion"`
	CreatedAt     string `json:"createdAt"`
	DBSHA256      string `json:"dbSha256"`
}

// ModuleFromDir? no.

// ArchiveFilename builds the download/upload filename for a module.
func ArchiveFilename(module, version string, now time.Time) string {
	label := module
	if module == ModuleBench {
		label = "bench"
	} else if module == ModuleTransfer {
		label = "transfer"
	}
	ver := strings.TrimSpace(version)
	ver = strings.ReplaceAll(ver, "/", "-")
	if ver == "" {
		ver = "dev"
	}
	return fmt.Sprintf("189pic-%s-backup-%s-%s.zip", label, ver, now.Format("20060102-150405"))
}

// BuildArchive creates a consistent full-database backup zip in a temporary
// file under the store data directory. The caller must remove the returned
// path when done.
func BuildArchive(st *store.Store, module, version string) (path, filename string, err error) {
	return buildArchiveAt(st, module, version, time.Now())
}

func buildArchiveAt(st *store.Store, module, version string, now time.Time) (path, filename string, err error) {
	if st == nil {
		return "", "", errors.New("数据库未初始化")
	}
	tmpDB, err := os.CreateTemp(st.Dir(), "snapshot-*.db")
	if err != nil {
		return "", "", err
	}
	tmpDBPath := tmpDB.Name()
	_ = tmpDB.Close()
	_ = os.Remove(tmpDBPath) // VACUUM INTO requires a non-existent destination.
	defer os.Remove(tmpDBPath)
	if err := st.SnapshotTo(tmpDBPath); err != nil {
		return "", "", fmt.Errorf("生成数据库快照失败: %w", err)
	}
	defer os.Remove(tmpDBPath + "-wal")
	defer os.Remove(tmpDBPath + "-shm")

	dbIn, err := os.Open(tmpDBPath)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, dbIn)
	_ = dbIn.Close()
	if copyErr != nil {
		return "", "", copyErr
	}
	manifest := Manifest{
		FormatVersion: FormatVersion,
		Module:        module,
		AppVersion:    strings.TrimSpace(version),
		CreatedAt:     now.UTC().Format(time.RFC3339),
		DBSHA256:      hex.EncodeToString(h.Sum(nil)),
	}
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", "", err
	}
	out, err := os.CreateTemp(st.Dir(), "backup-*.zip")
	if err != nil {
		return "", "", err
	}
	outPath := out.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(outPath)
		}
	}()
	zw := zip.NewWriter(out)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate, Modified: now})
	if err != nil {
		_ = zw.Close()
		return "", "", err
	}
	if _, err := w.Write(manifestRaw); err != nil {
		_ = zw.Close()
		return "", "", err
	}
	w, err = zw.CreateHeader(&zip.FileHeader{Name: "data.db", Method: zip.Deflate, Modified: now})
	if err != nil {
		_ = zw.Close()
		return "", "", err
	}
	dbIn, err = os.Open(tmpDBPath)
	if err != nil {
		_ = zw.Close()
		return "", "", err
	}
	_, copyErr = io.Copy(w, dbIn)
	_ = dbIn.Close()
	if copyErr != nil {
		_ = zw.Close()
		return "", "", copyErr
	}
	if err := zw.Close(); err != nil {
		return "", "", err
	}
	if err := out.Close(); err != nil {
		return "", "", err
	}
	cleanup = false
	return outPath, ArchiveFilename(module, version, now), nil
}

// ValidateArchive extracts data.db from archivePath to stagingPath, checks
// module/format/checksum/SQLite integrity and required tables, then opens it
// with the current store schema to verify it can be loaded and migrated.
func ValidateArchive(archivePath, expectedModule, stagingPath string) (Manifest, error) {
	var m Manifest
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return m, fmt.Errorf("备份文件不是有效的 zip: %w", err)
	}
	defer zr.Close()
	var manifestFile, dbFile *zip.File
	for _, f := range zr.File {
		switch f.Name {
		case "manifest.json":
			manifestFile = f
		case "data.db":
			dbFile = f
		default:
			return m, fmt.Errorf("备份包含未知文件: %s", f.Name)
		}
	}
	if manifestFile == nil || dbFile == nil {
		return m, errors.New("备份缺少 manifest.json 或 data.db")
	}
	manRaw, err := readZipFile(manifestFile, 1<<20)
	if err != nil {
		return m, fmt.Errorf("读取 manifest 失败: %w", err)
	}
	if err := json.Unmarshal(manRaw, &m); err != nil {
		return m, fmt.Errorf("manifest 格式错误: %w", err)
	}
	if m.FormatVersion <= 0 || m.FormatVersion > FormatVersion {
		return m, fmt.Errorf("不支持的备份格式版本: %d", m.FormatVersion)
	}
	if expectedModule != "" && m.Module != expectedModule {
		return m, fmt.Errorf("备份模块不匹配：该备份属于 %s，当前模块为 %s", moduleLabel(m.Module), moduleLabel(expectedModule))
	}
	if m.DBSHA256 == "" {
		return m, errors.New("manifest 缺少数据库校验和")
	}
	if err := os.MkdirAll(filepath.Dir(stagingPath), 0o755); err != nil {
		return m, err
	}
	_ = os.Remove(stagingPath)
	_ = os.Remove(stagingPath + "-wal")
	_ = os.Remove(stagingPath + "-shm")
	out, err := os.OpenFile(stagingPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return m, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(stagingPath)
			_ = os.Remove(stagingPath + "-wal")
			_ = os.Remove(stagingPath + "-shm")
		}
	}()
	rc, err := dbFile.Open()
	if err != nil {
		return m, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, maxArchiveDBSize+1))
	_ = rc.Close()
	if err != nil {
		return m, err
	}
	if n > maxArchiveDBSize {
		return m, errors.New("备份数据库超过大小限制（512 MiB）")
	}
	if err := out.Sync(); err != nil {
		return m, err
	}
	if err := out.Close(); err != nil {
		return m, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, m.DBSHA256) {
		return m, errors.New("备份数据库校验和不匹配，文件可能已损坏")
	}
	if err := validateSQLite(stagingPath, expectedModule); err != nil {
		return m, err
	}
	// Opening with store.Open applies any schema migrations to the staged copy
	// and verifies the persisted config JSON can be loaded.
	st, err := store.Open(stagingPath)
	if err != nil {
		return m, fmt.Errorf("备份数据库无法加载: %w", err)
	}
	_ = st.Close()
	_ = os.Remove(stagingPath + "-wal")
	_ = os.Remove(stagingPath + "-shm")
	cleanup = false
	return m, nil
}

func moduleLabel(module string) string {
	if module == ModuleTransfer {
		return "传输模块 (transfer)"
	}
	if module == ModuleBench {
		return "工作台 (bench)"
	}
	return module
}

func readZipFile(f *zip.File, max int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, errors.New("文件过大")
	}
	return raw, nil
}

func validateSQLite(path, module string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return fmt.Errorf("数据库完整性检查失败: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		return fmt.Errorf("数据库完整性检查未通过: %s", integrity)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return err
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		tables[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	required := []string{"settings", "cloud_accounts"}
	switch module {
	case ModuleTransfer:
		required = append(required, "jobs", "runs", "run_items", "done")
	case ModuleBench:
		required = append(required, "share_tasks", "share_saved", "rename_templates", "transfer_nodes", "follow_snapshots")
	}
	for _, name := range required {
		if !tables[name] {
			return fmt.Errorf("备份数据库缺少必要数据表: %s", name)
		}
	}
	var raw string
	err = db.QueryRow(`SELECT v FROM settings WHERE k='config'`).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("备份数据库缺少配置文件")
		}
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return fmt.Errorf("备份配置文件损坏: %w", err)
	}
	return nil
}

// pendingMarker is written before exiting so the next startup can apply the
// already-validated database swap.
type pendingMarker struct {
	DB     string `json:"db"`
	Module string `json:"module"`
	At     int64  `json:"at"`
}

const (
	pendingMarkerName = "restore-pending.json"
	pendingDBName     = "restore-pending.db"
)

// ApplyPendingRestore swaps a staged database into place before store.Open.
// It is safe to call on every startup when no restore is pending.
func ApplyPendingRestore(dataDir string) error {
	markerPath := filepath.Join(dataDir, pendingMarkerName)
	raw, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var m pendingMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("还原标记损坏: %w", err)
	}
	if filepath.Base(m.DB) != m.DB || m.DB == "" {
		return errors.New("还原标记非法")
	}
	pending := filepath.Join(dataDir, m.DB)
	if _, err := os.Stat(pending); err != nil {
		return fmt.Errorf("待还原数据库不存在: %w", err)
	}
	dbPath := filepath.Join(dataDir, "data.db")
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	oldPath := dbPath + ".replacing"
	_ = os.Remove(oldPath)
	hadOld := false
	if _, err := os.Stat(dbPath); err == nil {
		if err := os.Rename(dbPath, oldPath); err != nil {
			return err
		}
		hadOld = true
	}
	if err := os.Rename(pending, dbPath); err != nil {
		if hadOld {
			_ = os.Rename(oldPath, dbPath)
		}
		return err
	}
	if hadOld {
		backupDir := filepath.Join(dataDir, "backups")
		_ = os.MkdirAll(backupDir, 0o755)
		_ = os.Rename(oldPath, filepath.Join(backupDir, "replaced-data-"+time.Now().Format("20060102-150405")+".db"))
	}
	_ = os.Remove(markerPath)
	_ = os.Remove(filepath.Join(dataDir, pendingDBName+"-wal"))
	_ = os.Remove(filepath.Join(dataDir, pendingDBName+"-shm"))
	return nil
}
