package emby

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

func TestDeleteSTRMScanRebuildAndManualOverride(t *testing.T) {
	st, _, strmDir := newTestStore(t)
	accID, _ := addScanRoot(t, st)
	fake := newFakeCloud()
	fake.dirIDs["/媒体"] = "ROOT"
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "Dune.2021.mkv.cas", 1700000000))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "Dune.2021.mkv", Size: 20 << 20, MD5: "AABB", SliceMD5: "CCDD"})

	ft := newFakeTMDB()
	ft.addMovieResult("Dune", 10, "Dune", "2021-10-22", 20)
	ft.addMovie(10, "Dune", "2021-10-22", "en", []string{"US"}, []int{878})
	ft.addMovie(11, "手动匹配电影", "2021-10-22", "zh", []string{"CN"}, []int{18})
	srv := httptest.NewServer(ft.handler())
	defer srv.Close()

	svc, err := newService(st, 9999, 6666, func(accountID int64) (Cloud, error) { return fake, nil })
	if err != nil {
		t.Fatal(err)
	}
	svc.SetTMDBBases(srv.URL, srv.URL)
	if err := st.SaveConfig(func(c *Config) {
		c.TMDBAPIKey = "test-key"
		c.OrganizeEnabled = true
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := svc.ScanNow(ctx); err != nil {
		t.Fatal(err)
	}
	res, _ := st.ResourceByCAS(accID, "CAS-1")
	if res == nil {
		t.Fatal("scan did not create resource")
	}
	token := res.Token
	// Parse and persist lazy CAS metadata before deleting STRM.
	if _, err := svc.playback.Play(ctx, token); err != nil {
		t.Fatalf("lazy play: %v", err)
	}

	// Save a manual TMDB match with a different ID/category than auto match.
	if _, _, err := svc.buildManualRecord(ctx, token, manualMatchInput{
		TMDBID: 11, MediaType: "movie",
	}, true); err != nil {
		t.Fatalf("manual match: %v", err)
	}
	svc.Organizer().ProcessOnce(ctx)
	firstRec, _ := st.OrganizeRecordByToken(token)
	if firstRec == nil || firstRec.Status != "organized" || firstRec.TMDBID != 11 || firstRec.Category != "华语电影" {
		t.Fatalf("organized manual record = %+v", firstRec)
	}
	cfg := st.Config()
	strmFull := filepath.Join(strmDir, filepath.FromSlash(res.STRMPath))
	linkFull := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(firstRec.TargetRel))
	if fi1, err1 := os.Stat(strmFull); err1 != nil {
		t.Fatal(err1)
	} else if fi2, err2 := os.Stat(linkFull); err2 != nil || !os.SameFile(fi1, fi2) {
		t.Fatalf("organized hardlink mismatch: %v", err2)
	}

	svc.playback.mu.Lock()
	svc.playback.cache[token] = urlCacheEntry{url: "cached", expires: time.Now().Add(time.Minute)}
	svc.playback.mu.Unlock()
	beforeDeleteCalls := len(fake.deleteCalls)
	if err := svc.playback.DeleteSTRM(token); err != nil {
		t.Fatalf("DeleteSTRM: %v", err)
	}
	if _, err := os.Stat(strmFull); !os.IsNotExist(err) {
		t.Fatalf("original STRM still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(strmFull)); !os.IsNotExist(err) {
		t.Fatalf("empty STRM folder not removed: %v", err)
	}
	if _, err := os.Stat(strmDir); err != nil {
		t.Fatalf("STRM root must be preserved: %v", err)
	}
	if _, err := os.Stat(linkFull); !os.IsNotExist(err) {
		t.Fatalf("organized hardlink still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.OrganizedDir, "华语电影")); !os.IsNotExist(err) {
		t.Fatalf("empty organize directories not removed: %v", err)
	}
	if rec, _ := st.OrganizeRecordByToken(token); rec != nil {
		t.Fatalf("organize record still exists: %+v", rec)
	}
	var queued int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token=?`, token).Scan(&queued)
	if queued != 0 {
		t.Fatalf("organize queue still has %d rows", queued)
	}
	if got, _ := st.ResourceByToken(token); got != nil {
		t.Fatalf("resource row still exists: %+v", got)
	}
	if got, _ := st.ResourceByCAS(accID, "CAS-1"); got != nil {
		t.Fatalf("resource lookup by CAS still returns row: %+v", got)
	}
	if ov, _ := st.ResourceOverride(token); ov != nil {
		t.Fatalf("token override should be removed with resource: %+v", ov)
	}
	ov, _ := st.ResourceIdentityOverride(accID, "CAS-1")
	if ov == nil || ov.TMDBID != 11 || !ov.ManualOverride || ov.Category != "华语电影" {
		t.Fatalf("CAS-keyed manual override lost: %+v", ov)
	}
	if _, ok := fake.files["CAS-1"]; !ok {
		t.Fatal("cloud CAS data must not be deleted by delete STRM")
	}
	if len(fake.deleteCalls) != beforeDeleteCalls {
		t.Fatalf("delete STRM called cloud delete: %+v", fake.deleteCalls)
	}
	svc.playback.mu.Lock()
	_, cached := svc.playback.cache[token]
	svc.playback.mu.Unlock()
	if cached {
		t.Fatal("direct URL cache not cleared by delete STRM")
	}

	// Next scan discovers unchanged CAS as a brand-new resource, rebuilds it and queues organize.
	if err := svc.ScanNow(ctx); err != nil {
		t.Fatalf("rebuild scan: %v", err)
	}
	if _, err := os.Stat(strmFull); err != nil {
		t.Fatalf("scan did not rebuild STRM: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(strmFull)); err != nil {
		t.Fatalf("scan did not recreate STRM folder: %v", err)
	}
	rebuiltRes, _ := st.ResourceByCAS(accID, "CAS-1")
	if rebuiltRes == nil || rebuiltRes.Token == token || rebuiltRes.Status != "active" || rebuiltRes.STRMManualDeleted {
		t.Fatalf("resource after rebuild scan = %+v (old token %q)", rebuiltRes, token)
	}
	newToken := rebuiltRes.Token
	if rec, _ := st.OrganizeRecordByToken(newToken); rec == nil {
		t.Fatal("rebuild scan did not enqueue organize record")
	}

	// Organizer automatically rebuilds hardlink using CAS-keyed manual TMDB match.
	svc.Organizer().ProcessOnce(ctx)
	rebuilt, _ := st.OrganizeRecordByToken(newToken)
	if rebuilt == nil || rebuilt.Status != "organized" || !rebuilt.ManualOverride || rebuilt.MatchSource != "manual" || rebuilt.TMDBID != 11 {
		t.Fatalf("rebuilt organize record = %+v", rebuilt)
	}
	if rebuilt.TargetRel != firstRec.TargetRel || rebuilt.Category != "华语电影" {
		t.Fatalf("rebuilt target = %+v, want %+v", rebuilt, firstRec)
	}
	if fi1, err1 := os.Stat(strmFull); err1 != nil {
		t.Fatal(err1)
	} else if fi2, err2 := os.Stat(filepath.Join(cfg.OrganizedDir, filepath.FromSlash(rebuilt.TargetRel))); err2 != nil || !os.SameFile(fi1, fi2) {
		t.Fatalf("rebuilt hardlink mismatch: %v", err2)
	}
	if len(fake.deleteCalls) != beforeDeleteCalls {
		t.Fatalf("scan/organize must not call cloud delete: %+v", fake.deleteCalls)
	}
}

func TestLegacyFalseBlockedClearedOnceOnOpen(t *testing.T) {
	st, dataDir, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	res := Resource{
		AccountID: accID, CASID: "CAS-FALSE-BLOCK", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/movie.mkv.cas", CASName: "movie.mkv.cas", TargetName: "movie.mkv",
		RelPath: "movie.mkv", SliceSource: "pending", ModTime: 1700000000,
		STRMPath: "媒体/movie.strm", Token: "tokFalse", Status: "active",
	}
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordBlocked(&res, "天翼云端不存在可秒传的视频数据: fileDataExists=0"); err != nil {
		t.Fatal(err)
	}
	// Simulate upgrading an existing DB that has not run this one-time migration.
	if _, err := st.db.Exec(`DELETE FROM settings WHERE k='migration_false_blocked_lazycheck_v1'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if b, _ := reopened.BlockedByToken("tokFalse"); b != nil {
		t.Fatalf("false blocked row should be cleared on upgrade: %+v", b)
	}
	if rec, _ := reopened.OrganizeRecordByToken("tokFalse"); rec == nil {
		t.Fatal("cleared false-blocked resource should be re-queued for organize")
	}
	// The migration must run only once: later genuine archived rows stay blocked.
	if err := reopened.RecordBlocked(&res, "天翼云端不存在可秒传的视频数据: fileDataExists=0"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	reopened2, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened2.Close()
	if b, _ := reopened2.BlockedByToken("tokFalse"); b == nil || b.Status != "active" {
		t.Fatalf("new blocked row should survive later restarts: %+v", b)
	}
}

func TestLegacyManualSTRMDeletedRestoredOnOpen(t *testing.T) {
	st, dataDir, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	legacy := Resource{
		AccountID: accID, CASID: "CAS-LEGACY", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/old.mkv.cas", CASName: "old.mkv.cas", TargetName: "old.mkv",
		RelPath: "old.mkv", SliceSource: "pending", ModTime: 1700000000,
		STRMPath: "媒体/old.strm", Token: "tokLegacy", Status: "strm_manual_deleted",
		STRMManualDeleted: true,
	}
	if err := st.SaveResource(legacy); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, _ := reopened.ResourceByToken("tokLegacy")
	if got == nil || got.Status != "active" || got.STRMManualDeleted {
		t.Fatalf("legacy resource not cleared on open: %+v", got)
	}
	if rec, _ := reopened.OrganizeRecordByToken("tokLegacy"); rec == nil {
		t.Fatal("legacy resource should be queued into organize records")
	}
	var queued int
	_ = reopened.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token=?`, "tokLegacy").Scan(&queued)
	if queued != 1 {
		t.Fatalf("legacy resource organize queue rows = %d, want 1", queued)
	}
}
