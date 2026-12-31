package emby

import (
	"path/filepath"
	"testing"

	"github.com/JzeroM/189pic/internal/cloud189"
)

func TestOpenDefaultsAndConfigPersistence(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	strmDir := filepath.Join(t.TempDir(), "strm")
	st, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Config()
	if cfg.STRMDir != strmDir {
		t.Fatalf("STRMDir = %q, want %q", cfg.STRMDir, strmDir)
	}
	if cfg.TempDir != "/189pic_emby_temp" || cfg.BackendURL != "http://127.0.0.1:8096" || !cfg.EmbyStrictStream {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.DirectURLCacheSec != 1800 {
		t.Fatalf("DirectURLCacheSec default = %d, want 1800", cfg.DirectURLCacheSec)
	}
	if cfg.ScanIntervalMin != 60 || cfg.MaxDirsPerScan != 500 || cfg.MaxRequestsScan != 500 || cfg.MaxScanSeconds != 300 {
		t.Fatalf("scan defaults = %+v", cfg)
	}
	if err := st.SaveConfig(func(c *Config) {
		c.PlayBaseURL = "https://emby.example.com"
		c.TempDir = "/temp2"
		c.MaxDirsPerScan = 7
	}); err != nil {
		t.Fatal(err)
	}
	cfg = st.Config()
	if cfg.PlayBaseURL != "https://emby.example.com" || cfg.TempDir != "/temp2" || cfg.MaxDirsPerScan != 7 {
		t.Fatalf("saved config = %+v", cfg)
	}
	// Reopen must preserve persisted config.
	_ = st.Close()
	st2, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	cfg = st2.Config()
	if cfg.PlayBaseURL != "https://emby.example.com" || cfg.TempDir != "/temp2" {
		t.Fatalf("reopened config = %+v", cfg)
	}
}

func TestAccountsStoreCRUDAndDefaults(t *testing.T) {
	st, _, _ := newTestStore(t)
	a1 := &Account{Name: "主号", Remark: "r1", Token: &cloud189.Token{SessionKey: "k1", SessionSecret: "s1"}}
	id1, err := st.SaveAccount(a1)
	if err != nil || id1 == 0 {
		t.Fatalf("SaveAccount: %v id=%d", err, id1)
	}
	got, err := st.Account(id1)
	if err != nil || !got.IsDefault || got.Token == nil || got.Token.SessionKey != "k1" {
		t.Fatalf("first account = %+v err=%v", got, err)
	}
	id2, err := st.SaveAccount(&Account{Name: "副号"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDefaultAccount(id2); err != nil {
		t.Fatal(err)
	}
	list, err := st.Accounts()
	if err != nil || len(list) != 2 {
		t.Fatalf("Accounts = %+v err=%v", list, err)
	}
	if list[0].ID != id2 || !list[0].IsDefault || list[1].ID != id1 || list[1].IsDefault {
		t.Fatalf("default ordering wrong: %+v", list)
	}
	// Updating name/remark without token keeps the stored token.
	upd, _ := st.Account(id1)
	upd.Name = "主号改名"
	upd.Remark = "rr"
	upd.Token = nil
	if _, err := st.SaveAccount(upd); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Account(id1)
	if got.Name != "主号改名" || got.Token == nil || got.Token.SessionKey != "k1" {
		t.Fatalf("updated account = %+v", got)
	}
	if err := st.SetAccountToken(id1, cloud189.Token{SessionKey: "k2", SessionSecret: "s2"}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Account(id1)
	if got.Token.SessionKey != "k2" || got.Status != "logged_in" {
		t.Fatalf("token update = %+v", got)
	}
	if err := st.UpdateAccountState(id1, "error", "boom"); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Account(id1)
	if got.Status != "error" || got.LastError != "boom" || got.LastCheckAt == 0 {
		t.Fatalf("state update = %+v", got)
	}
	// Account referenced by a root cannot be deleted.
	rootID, err := st.SaveRoot(&Root{AccountID: id1, Name: "根", RemotePath: "/媒体", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAccount(id1); err == nil {
		t.Fatal("DeleteAccount should fail while root references it")
	}
	if err := st.DeleteRoot(rootID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAccount(id1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Account(id1); err == nil {
		t.Fatal("deleted account still exists")
	}
}

func TestDirsMissingFlagAndResourceMissingMarking(t *testing.T) {
	st, _, _ := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	d := DirRecord{AccountID: accID, RootID: rootID, DirID: "D1", ParentID: "R", Path: "子目录", Missing: true, LastError: "目录不存在或不可达"}
	if err := st.SaveDir(d); err != nil {
		t.Fatal(err)
	}
	got, err := st.Dir(accID, "D1")
	if err != nil || got == nil || !got.Missing || got.Path != "子目录" {
		t.Fatalf("Dir = %+v err=%v", got, err)
	}
	d.Missing = false
	d.LastError = ""
	if err := st.SaveDir(d); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Dir(accID, "D1")
	if got.Missing {
		t.Fatalf("Missing should reset: %+v", got)
	}
	resActive := Resource{AccountID: accID, CASID: "C1", RootID: rootID, ParentDirID: "D1", CASPath: "/a.cas", CASName: "a.cas", TargetName: "a.mkv", Token: "t1", Status: "active", UpdatedAt: 1}
	resDeleted := Resource{AccountID: accID, CASID: "C2", RootID: rootID, ParentDirID: "D1", CASPath: "/b.cas", CASName: "b.cas", TargetName: "b.mkv", Token: "t2", Status: "cas_deleted", UpdatedAt: 1}
	resInvalid := Resource{AccountID: accID, CASID: "C3", RootID: rootID, ParentDirID: "D1", CASPath: "/c.cas", CASName: "c.cas", TargetName: "c.mkv", Token: "t3", Status: "invalid", UpdatedAt: 1}
	for _, r := range []Resource{resActive, resDeleted, resInvalid} {
		if err := st.SaveResource(r); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.MarkResourcesUnderDirMissing(accID, "D1")
	if err != nil || n != 1 {
		t.Fatalf("MarkResourcesUnderDirMissing n=%d err=%v", n, err)
	}
	r1, _ := st.ResourceByToken("t1")
	if r1.Status != "cas_missing" {
		t.Fatalf("active resource status = %q", r1.Status)
	}
	r2, _ := st.ResourceByToken("t2")
	if r2.Status != "cas_deleted" {
		t.Fatalf("cas_deleted overwritten: %q", r2.Status)
	}
	r3, _ := st.ResourceByToken("t3")
	if r3.Status != "invalid" {
		t.Fatalf("invalid overwritten: %q", r3.Status)
	}
}

func TestResourcesStoreAndResolveByEmbyPath(t *testing.T) {
	st, _, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	r := Resource{
		AccountID: accID, CASID: "CAS1", RootID: rootID, ParentDirID: "D1",
		CASPath: "/媒体/剧集/E01.mkv.cas", CASName: "E01.mkv.cas", TargetName: "E01.mkv",
		Size: 100, MD5: "AA", SliceMD5: "BB", SliceMD5s: []string{"AA"}, SliceSize: 50,
		EffectiveSlice: 50, SliceSource: "payload", STRMPath: "媒体/剧集/E01.strm", Token: "tok1", Status: "active",
	}
	if err := st.SaveResource(r); err != nil {
		t.Fatal(err)
	}
	got, err := st.ResourceByToken("tok1")
	if err != nil || got == nil || got.CASID != "CAS1" || len(got.SliceMD5s) != 1 || got.EffectiveSlice != 50 {
		t.Fatalf("ResourceByToken = %+v err=%v", got, err)
	}
	// Upsert same CAS.
	r.TargetName = "E01-rename.mkv"
	if err := st.SaveResource(r); err != nil {
		t.Fatal(err)
	}
	got, _ = st.ResourceByCAS(accID, "CAS1")
	if got.TargetName != "E01-rename.mkv" {
		t.Fatalf("upsert = %+v", got)
	}
	// Resolve exact local path.
	if res, err := st.ResolveResourceByEmbyPath(filepath.Join(strmDir, "媒体", "剧集", "E01.strm"), strmDir, ""); err != nil || res == nil || res.Token != "tok1" {
		t.Fatalf("exact resolve = %+v err=%v", res, err)
	}
	// Resolve configured prefix mapping where the Emby path uses a different
	// prefix (the relative suffix alone would not match).
	pathMap := "/media/动漫=" + normalizeSlashPath(strmDir) + "/媒体"
	if res, err := st.ResolveResourceByEmbyPath("/media/动漫/剧集/E01.strm", strmDir, pathMap); err != nil || res == nil || res.Token != "tok1" {
		t.Fatalf("mapped resolve = %+v err=%v", res, err)
	}
	// Unique suffix fallback.
	if res, err := st.ResolveResourceByEmbyPath("/some/mount/媒体/剧集/E01.strm", strmDir, ""); err != nil || res == nil || res.Token != "tok1" {
		t.Fatalf("suffix resolve = %+v err=%v", res, err)
	}
	// Windows backslash paths are normalized before suffix matching.
	for _, wp := range []string{
		`Z:\emby-strm\媒体\剧集\E01.strm`,
		`\\nas\share\emby-strm\媒体\剧集\E01.strm`,
	} {
		if res, err := st.ResolveResourceByEmbyPath(wp, strmDir, ""); err != nil || res == nil || res.Token != "tok1" {
			t.Fatalf("windows resolve(%q) = %+v err=%v", wp, res, err)
		}
	}
	// Ambiguous basenames must not guess.
	r2 := r
	r2.CASID = "CAS2"
	r2.CASPath = "/媒体/其他/E01.mkv.cas"
	r2.STRMPath = "媒体/其他/E01.strm"
	r2.Token = "tok2"
	if err := st.SaveResource(r2); err != nil {
		t.Fatal(err)
	}
	if res, _ := st.ResolveResourceByEmbyPath("/unrelated/E01.strm", strmDir, ""); res != nil {
		t.Fatalf("ambiguous suffix should not resolve: %+v", res)
	}
	// But a unique relative suffix still resolves.
	if res, _ := st.ResolveResourceByEmbyPath("/unrelated/媒体/其他/E01.strm", strmDir, ""); res == nil || res.Token != "tok2" {
		t.Fatalf("unique relative suffix = %+v", res)
	}
	// Prefix mapping resolves an otherwise ambiguous basename; Windows path map too.
	ambigMap := "/media/馆藏=" + normalizeSlashPath(strmDir) + "/媒体/剧集"
	if res, err := st.ResolveResourceByEmbyPath("/media/馆藏/E01.strm", strmDir, ambigMap); err != nil || res == nil || res.Token != "tok1" {
		t.Fatalf("ambiguous mapped resolve = %+v err=%v", res, err)
	}
	if res, _ := st.ResolveResourceByEmbyPath("/media/馆藏/E01.strm", strmDir, ""); res != nil {
		t.Fatalf("ambiguous path without map should not resolve: %+v", res)
	}
	winMap := `Z:/media/馆藏=` + normalizeSlashPath(strmDir) + "/媒体/剧集"
	if res, err := st.ResolveResourceByEmbyPath(`z:\media\馆藏\E01.strm`, strmDir, winMap); err != nil || res == nil || res.Token != "tok1" {
		t.Fatalf("windows mapped resolve = %+v err=%v", res, err)
	}
	resources, err := st.Resources()
	if err != nil || len(resources) != 2 {
		t.Fatalf("Resources = %d err=%v", len(resources), err)
	}
	under, err := st.ResourcesUnderDir(accID, "D1")
	if err != nil || len(under) != 2 {
		t.Fatalf("ResourcesUnderDir = %d err=%v", len(under), err)
	}
}

func TestBlockedStoreLifecycle(t *testing.T) {
	st, _, _ := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	r := &Resource{AccountID: accID, CASID: "CAS1", RootID: rootID, CASPath: "/a.cas", TargetName: "a.mkv", STRMPath: "a.strm", Token: "tok1"}
	if err := st.RecordBlocked(r, "fileDataExists=0"); err != nil {
		t.Fatal(err)
	}
	b, err := st.BlockedByToken("tok1")
	if err != nil || b == nil || b.Attempts != 1 || b.Status != "active" || b.Reason != "fileDataExists=0" {
		t.Fatalf("blocked = %+v err=%v", b, err)
	}
	first := b.FirstFailedAt
	if err := st.RecordBlocked(r, "still missing"); err != nil {
		t.Fatal(err)
	}
	b, _ = st.BlockedByToken("tok1")
	if b.Attempts != 2 || b.FirstFailedAt != first || b.Reason != "still missing" {
		t.Fatalf("second blocked = %+v", b)
	}
	list, err := st.BlockedItems()
	if err != nil || len(list) != 1 {
		t.Fatalf("BlockedItems = %+v err=%v", list, err)
	}
	if n := st.Counts()["blocked"]; n != 1 {
		t.Fatalf("blocked count = %d", n)
	}
	if err := st.MarkBlockedByCAS(accID, "CAS1"); err != nil {
		t.Fatal(err)
	}
	b, _ = st.BlockedByToken("tok1")
	if b.Status != "cas_deleted" {
		t.Fatalf("status = %q", b.Status)
	}
	if err := st.DeleteBlocked("tok1"); err != nil {
		t.Fatal(err)
	}
	b, _ = st.BlockedByToken("tok1")
	if b != nil {
		t.Fatal("blocked still exists after delete")
	}
	// Recording again after deletion starts a fresh archive.
	if err := st.RecordBlocked(r, "again"); err != nil {
		t.Fatal(err)
	}
	b, _ = st.BlockedByToken("tok1")
	if b.Attempts != 1 || b.Status != "active" {
		t.Fatalf("re-record = %+v", b)
	}
}

func TestResetScanDue(t *testing.T) {
	st, _, _ := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	if err := st.SaveDir(DirRecord{AccountID: accID, RootID: rootID, DirID: "D1", NextScanAt: 9999999999}); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	d, _ := st.Dir(accID, "D1")
	if d.NextScanAt != 0 {
		t.Fatalf("NextScanAt = %d", d.NextScanAt)
	}
}

func TestConfigProxyMigrationAndTmdbBases(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	strmDir := filepath.Join(t.TempDir(), "strm")
	st, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy single-field TMDB proxy + new base overrides.
	if err := st.SaveConfig(func(c *Config) {
		c.TMDBProxy = "http://legacy-proxy:7890"
		c.TMDBAPIBase = "https://api.tmdb.example/3"
		c.TMDBImageBase = "https://image.tmdb.example/t/p"
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	// Reopen runs the migration: legacy tmdbProxy maps onto Proxy with TMDB scope.
	st2, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	cfg := st2.Config()
	if cfg.Proxy.URL != "http://legacy-proxy:7890" || !cfg.Proxy.UseForTMDB {
		t.Fatalf("legacy proxy migration = %+v", cfg.Proxy)
	}
	if cfg.TMDBProxy != "" {
		t.Fatalf("legacy tmdbProxy should be cleared, got %q", cfg.TMDBProxy)
	}
	if cfg.TMDBAPIBase != "https://api.tmdb.example/3" || cfg.TMDBImageBase != "https://image.tmdb.example/t/p" {
		t.Fatalf("tmdb bases = %+v", cfg)
	}
	// Structured proxy survives further reopens and legacy field stays empty.
	_ = st2.Close()
	st3, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	cfg = st3.Config()
	if cfg.Proxy.URL != "http://legacy-proxy:7890" || !cfg.Proxy.UseForTMDB || cfg.TMDBProxy != "" {
		t.Fatalf("proxy persist = %+v", cfg.Proxy)
	}
}
