package backup

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

func openTestStore(t *testing.T, module string) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpdateConfig(func(c *store.Config) {
		c.AdminPasswordHash = "hash-" + module
		c.BackupWebDAV.URL = "https://dav.example.com/base"
		c.BackupWebDAV.Username = "user"
		c.BackupWebDAV.Password = "secret"
		c.BackupWebDAV.Directory = "/backups"
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}
	if module == ModuleTransfer {
		if _, err := st.SaveJob(&store.Job{Name: "传输任务", SourcePath: "/src", TargetPath: "/dst", Enabled: true}); err != nil {
			t.Fatalf("save job: %v", err)
		}
	} else {
		if _, err := st.SaveShareTask(&store.ShareTask{Name: "追更任务", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/save", Extensions: "mkv", Enabled: true}); err != nil {
			t.Fatalf("save share task: %v", err)
		}
	}
	return st, dir
}

func TestBuildAndValidateArchiveRoundTrip(t *testing.T) {
	for _, module := range []string{ModuleTransfer, ModuleBench} {
		st, _ := openTestStore(t, module)
		archive, name, err := BuildArchive(st, module, "v0.6.6")
		if err != nil {
			t.Fatalf("build %s: %v", module, err)
		}
		defer os.Remove(archive)
		if !strings.HasPrefix(name, "189pic-"+module+"-backup-v0.6.6-") || !strings.HasSuffix(name, ".zip") {
			t.Fatalf("filename = %q", name)
		}
		staging := filepath.Join(t.TempDir(), "staging.db")
		m, err := ValidateArchive(archive, module, staging)
		if err != nil {
			t.Fatalf("validate %s: %v", module, err)
		}
		if m.Module != module || m.FormatVersion != FormatVersion || m.AppVersion != "v0.6.6" || len(m.DBSHA256) != 64 {
			t.Fatalf("manifest = %+v", m)
		}
		// Cross-module import must be rejected.
		other := ModuleTransfer
		if module == ModuleTransfer {
			other = ModuleBench
		}
		if _, err := ValidateArchive(archive, other, filepath.Join(t.TempDir(), "wrong.db")); err == nil || !strings.Contains(err.Error(), "模块不匹配") {
			t.Fatalf("cross-module err = %v", err)
		}
	}
}

func TestValidateArchiveRejectsCorruptionAndUnknownFiles(t *testing.T) {
	st, dir := openTestStore(t, ModuleBench)
	archive, _, err := BuildArchive(st, ModuleBench, "v-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(archive)
	// Corrupt data.db checksum by rewriting manifest.
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var manifest []byte
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			rc, _ := f.Open()
			manifest = make([]byte, f.UncompressedSize64)
			_, _ = rc.Read(manifest)
			rc.Close()
		}
	}
	bad := bytes.Replace(manifest, []byte(`"dbSha256": "`), []byte(`"dbSha256": "00`), 1)
	// create a zip preserving data.db but with mutated manifest
	badPath := filepath.Join(dir, "bad.zip")
	bf, _ := os.Create(badPath)
	zw := zip.NewWriter(bf)
	for _, f := range zr.File {
		w, _ := zw.Create(f.Name)
		if f.Name == "manifest.json" {
			_, _ = w.Write(bad)
		} else {
			rc, _ := f.Open()
			buf := new(bytes.Buffer)
			_, _ = buf.ReadFrom(rc)
			rc.Close()
			_, _ = w.Write(buf.Bytes())
		}
	}
	_ = zw.Close()
	_ = bf.Close()
	if _, err := ValidateArchive(badPath, ModuleBench, filepath.Join(dir, "s.db")); err == nil {
		t.Fatal("corrupted checksum must fail")
	}
	// Unknown zip entry rejected.
	extraPath := filepath.Join(dir, "extra.zip")
	ef, _ := os.Create(extraPath)
	zw = zip.NewWriter(ef)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write(manifest)
	w, _ = zw.Create("data.db")
	_, _ = w.Write([]byte("not sqlite"))
	w, _ = zw.Create("../evil")
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	_ = ef.Close()
	if _, err := ValidateArchive(extraPath, ModuleBench, filepath.Join(dir, "s2.db")); err == nil || !strings.Contains(err.Error(), "未知文件") {
		t.Fatalf("extra entry err = %v", err)
	}
}

func TestStageAndApplyRestore(t *testing.T) {
	st, dir := openTestStore(t, ModuleBench)
	wantHash := st.Config().AdminPasswordHash
	archive, _, err := BuildArchive(st, ModuleBench, "v1")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(archive)
	// Change the live config after taking the backup.
	if err := st.UpdateConfig(func(c *store.Config) { c.AdminPasswordHash = "changed" }); err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, nil, ModuleBench)
	m, err := svc.StageRestore(archive)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if m.Module != ModuleBench {
		t.Fatalf("manifest = %+v", m)
	}
	if _, err := os.Stat(filepath.Join(dir, pendingMarkerName)); err != nil {
		t.Fatalf("pending marker missing: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "backups"))
	foundPre := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "pre-restore-") && strings.HasSuffix(e.Name(), ".zip") {
			foundPre = true
		}
	}
	if !foundPre {
		t.Fatalf("pre-restore safety backup not found: %v", entries)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ApplyPendingRestore(dir); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, pendingMarkerName)); !os.IsNotExist(err) {
		t.Fatalf("marker should be removed: %v", err)
	}
	st2, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	if got := st2.Config().AdminPasswordHash; got != wantHash {
		t.Fatalf("restored hash = %q, want %q", got, wantHash)
	}
	tasks, err := st2.ShareTasks()
	if err != nil || len(tasks) != 1 || tasks[0].Name != "追更任务" {
		t.Fatalf("restored tasks = %+v err=%v", tasks, err)
	}
}

func TestArchiveFilename(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	if got := ArchiveFilename(ModuleTransfer, "v0.6.6", now); got != "189pic-transfer-backup-v0.6.6-20261225-180000.zip" {
		t.Fatalf("transfer filename = %q", got)
	}
	if got := ArchiveFilename(ModuleBench, "v0.6.6", now); got != "189pic-bench-backup-v0.6.6-20261225-180000.zip" {
		t.Fatalf("bench filename = %q", got)
	}
}
