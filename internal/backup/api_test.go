package backup_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/backup"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/shareweb"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
	"github.com/JzeroM/189pic/internal/web"
	"golang.org/x/crypto/bcrypt"
)

type apiEnv struct {
	st      *store.Store
	handler http.Handler
	cookie  *http.Cookie
	svc     *backup.Service
	dir     string
}

func newAPIEnv(t *testing.T, module string) apiEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hash, _ := bcrypt.GenerateFromPassword([]byte("admin"), bcrypt.MinCost)
	_ = st.UpdateConfig(func(c *store.Config) { c.AdminPasswordHash = string(hash) })
	logs, _ := logx.New(filepath.Join(dir, "logs"))
	t.Cleanup(logs.Close)
	var srv *backup.Service
	var handler http.Handler
	if module == backup.ModuleTransfer {
		ws := web.New(st, logs, syncer.New(st, logs))
		srv = ws.BackupService()
		handler = ws.Handler()
	} else {
		ss := shareweb.New(st, logs)
		srv = ss.BackupService()
		handler = ss.Handler()
	}
	srv.SetVersion("v0.6.6")
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"password":"admin"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s = %d %s", module, rec.Code, rec.Body.String())
	}
	var ck *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if strings.HasPrefix(c.Name, "q2") {
			ck = c
		}
	}
	if ck == nil {
		t.Fatal("missing session cookie")
	}
	return apiEnv{st: st, handler: handler, cookie: ck, svc: srv, dir: dir}
}

func TestBackupAPIRoutesBothModules(t *testing.T) {
	for _, module := range []string{backup.ModuleTransfer, backup.ModuleBench} {
		env := newAPIEnv(t, module)
		// Export requires login.
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/backup/export", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth export = %d", module, rec.Code)
		}
		// Export archive is valid and carries the right module.
		req := httptest.NewRequest("GET", "/api/backup/export", nil)
		req.AddCookie(env.cookie)
		rec = httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" {
			t.Fatalf("%s export = %d %s", module, rec.Code, rec.Header().Get("Content-Type"))
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "189pic-"+module+"-backup-v0.6.6-") {
			t.Fatalf("%s content-disposition = %q", module, cd)
		}
		archive := filepath.Join(t.TempDir(), "export.zip")
		if err := os.WriteFile(archive, rec.Body.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if m, err := backup.ValidateArchive(archive, module, filepath.Join(t.TempDir(), "s.db")); err != nil || m.Module != module {
			t.Fatalf("%s archive validate = %+v err=%v", module, m, err)
		}
		// WebDAV config endpoint reports module and hides password.
		req = httptest.NewRequest("GET", "/api/backup/webdav", nil)
		req.AddCookie(env.cookie)
		rec = httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"module":"`+module+`"`) {
			t.Fatalf("%s webdav get = %d %s", module, rec.Code, rec.Body.String())
		}
		// Cross-module import rejected.
		wrong := backup.ModuleTransfer
		if module == backup.ModuleTransfer {
			wrong = backup.ModuleBench
		}
		wrongArchive, _, err := backup.BuildArchive(env.st, wrong, "v0.6.6")
		if err != nil {
			t.Fatal(err)
		}
		wrongRaw, _ := os.ReadFile(wrongArchive)
		_ = os.Remove(wrongArchive)
		req = httptest.NewRequest("POST", "/api/backup/import", bytes.NewReader(wrongRaw))
		req.AddCookie(env.cookie)
		req.Header.Set("Content-Type", "application/zip")
		rec = httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "模块不匹配") {
			t.Fatalf("%s cross import = %d %s", module, rec.Code, rec.Body.String())
		}
		// Correct module import stages restore and requests restart.
		restarted := make(chan struct{}, 1)
		env.svc.SetRestartDelay(0)
		env.svc.SetRestart(func() { restarted <- struct{}{} })
		req = httptest.NewRequest("POST", "/api/backup/import", bytes.NewReader(rec.Body.Bytes()))
		// Use a fresh valid export body for correct upload.
		req = httptest.NewRequest("POST", "/api/backup/import", bytes.NewReader(mustRead(t, archive)))
		req.AddCookie(env.cookie)
		req.Header.Set("Content-Type", "application/zip")
		rec = httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s import = %d %s", module, rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out["ok"] != true || out["restarting"] != true {
			t.Fatalf("%s import body = %v", module, out)
		}
		select {
		case <-restarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s restart callback not called", module)
		}
		if _, err := os.Stat(filepath.Join(env.dir, "restore-pending.json")); err != nil {
			t.Fatalf("%s pending marker missing: %v", module, err)
		}
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
