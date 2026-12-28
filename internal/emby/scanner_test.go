package emby

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

func scannerFixture(t *testing.T) (*Store, *fakeCloud, *Scanner, int64, string) {
	t.Helper()
	st, _, strmDir := newTestStore(t)
	_, rootID := addScanRoot(t, st)
	fake := newFakeCloud()
	fake.dirIDs["/媒体"] = "ROOT"
	sc := NewScanner(st, func(accountID int64) (Cloud, error) { return fake, nil })
	return st, fake, sc, rootID, strmDir
}

func TestScanCreatesResourcesSTRMAndLegacySlice(t *testing.T) {
	st, fake, sc, _, strmDir := scannerFixture(t)
	fake.setEntries("ROOT",
		dirEntry("SUB1", "剧集"),
		casMetaEntry("CAS-M", "影片A.mkv.cas", 1700000000),
		casMetaEntry("CAS-L", "旧片.mp4.cas", 1700000001),
	)
	fake.setEntries("SUB1",
		casMetaEntry("CAS-E", "E01.mp4.cas", 1700000002),
		dirEntry("SUB2", "特别篇"),
	)
	fake.setEntries("SUB2", casMetaEntry("CAS-S", "SP.mkv.cas", 1700000003))

	// Modern CAS with explicit slice_size (5 MiB) different from formula (10 MiB).
	fake.files["CAS-M"] = encodeCAS(t, &cas.Info{
		Name: "影片A.mkv", Size: 20 << 20, MD5: "aabb", SliceMD5: "ccdd", SliceSize: 5 << 20,
	})
	// Legacy five-field CAS: no slice_size / slice_md5s, formula must be used.
	legacySize := int64(30) << 30
	fake.files["CAS-L"] = legacyCAS(t, "旧片.mp4", legacySize, "cc", "dd")
	fake.files["CAS-E"] = encodeCAS(t, &cas.Info{Name: "E01.mp4", Size: 4096, MD5: "ee", SliceMD5: "ff"})
	fake.files["CAS-S"] = encodeCAS(t, &cas.Info{Name: "SP.mkv", Size: 1024, MD5: "11", SliceMD5: "22"})

	if err := sc.Scan(context.Background()); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	status := sc.Status()
	if status.NewResources != 4 || status.Errors != 0 || status.Missing != 0 || status.Invalid != 0 {
		t.Fatalf("status = %+v", status)
	}
	resources, _ := st.Resources()
	if len(resources) != 4 {
		t.Fatalf("resources = %d", len(resources))
	}
	byCAS := map[string]Resource{}
	for _, r := range resources {
		byCAS[r.CASID] = r
	}
	modern := byCAS["CAS-M"]
	if modern.EffectiveSlice != 5<<20 || modern.SliceSize != 5<<20 || modern.SliceSource != "payload" || modern.MD5 != "AABB" {
		t.Fatalf("modern resource = %+v", modern)
	}
	if modern.STRMPath != "媒体/影片A.strm" || len(modern.Token) != 32 || modern.Status != "active" {
		t.Fatalf("modern strm info = %+v", modern)
	}
	legacy := byCAS["CAS-L"]
	if legacy.SliceSize != 0 || legacy.EffectiveSlice != cas.SliceSize(legacySize) || legacy.SliceSource != "formula" || legacy.SliceMD5 != "DD" {
		t.Fatalf("legacy resource = %+v (want slice %d)", legacy, cas.SliceSize(legacySize))
	}
	if byCAS["CAS-E"].STRMPath != "媒体/剧集/E01.strm" || byCAS["CAS-S"].STRMPath != "媒体/剧集/特别篇/SP.strm" {
		t.Fatalf("nested strm paths = %q / %q", byCAS["CAS-E"].STRMPath, byCAS["CAS-S"].STRMPath)
	}
	// STRM content uses configured complete base URL and token.
	for _, id := range []string{"CAS-M", "CAS-L", "CAS-E", "CAS-S"} {
		r := byCAS[id]
		full := filepath.Join(strmDir, filepath.FromSlash(r.STRMPath))
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read STRM %s: %v", r.STRMPath, err)
		}
		want := "http://192.168.1.10:9999/play/" + r.Token + "\n"
		if string(data) != want {
			t.Fatalf("STRM %s = %q, want %q", r.STRMPath, data, want)
		}
	}
	dirs, _ := st.Dirs(modern.AccountID, modern.RootID)
	if len(dirs) != 3 {
		t.Fatalf("dirs = %d: %+v", len(dirs), dirs)
	}
	for _, d := range dirs {
		if d.LastScanAt == 0 || d.Generation != 1 {
			t.Fatalf("dir snapshot = %+v", d)
		}
	}
	// A second scan must be incremental: unchanged CAS payloads are not re-read.
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"CAS-M", "CAS-L", "CAS-E", "CAS-S"} {
		if fake.readCalls[id] != 1 {
			t.Fatalf("ReadFile(%s) calls = %d, want 1 (incremental)", id, fake.readCalls[id])
		}
	}
}

func TestScanNeverAutoDeletesMarksMissingAndManualSTRM(t *testing.T) {
	st, fake, sc, _, strmDir := scannerFixture(t)
	fake.setEntries("ROOT",
		dirEntry("SUB1", "剧集"),
		casMetaEntry("CAS-1", "one.mkv.cas", 1700000010),
	)
	fake.setEntries("SUB1", casMetaEntry("CAS-2", "two.mkv.cas", 1700000011))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 100, MD5: "11", SliceMD5: "12"})
	fake.files["CAS-2"] = encodeCAS(t, &cas.Info{Name: "two.mkv", Size: 100, MD5: "21", SliceMD5: "22"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	r1, _ := st.ResourceByCAS(1, "CAS-1")
	r2, _ := st.ResourceByCAS(1, "CAS-2")
	if r1 == nil || r2 == nil {
		t.Fatalf("resources missing: %+v %+v", r1, r2)
	}
	strm1 := filepath.Join(strmDir, filepath.FromSlash(r1.STRMPath))
	strm2 := filepath.Join(strmDir, filepath.FromSlash(r2.STRMPath))

	// Remove CAS-2 and the SUB1 directory from the cloud. No auto-delete may happen.
	fake.removeEntry("SUB1", "CAS-2")
	fake.removeEntry("ROOT", "SUB1")
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	got1, _ := st.ResourceByToken(r1.Token)
	got2, _ := st.ResourceByToken(r2.Token)
	if got1.Status != "active" {
		t.Fatalf("unchanged resource status = %q", got1.Status)
	}
	if got2.Status != "cas_missing" {
		t.Fatalf("missing CAS resource status = %q", got2.Status)
	}
	if _, err := os.Stat(strm1); err != nil {
		t.Fatalf("STRM1 should be retained: %v", err)
	}
	if _, err := os.Stat(strm2); err != nil {
		t.Fatalf("STRM2 should be retained: %v", err)
	}
	if len(fake.deleteCalls) != 0 {
		t.Fatalf("scanner must never call DeleteFile: %+v", fake.deleteCalls)
	}
	if _, ok := fake.files["CAS-2"]; !ok {
		t.Fatal("scanner must never delete cloud CAS data")
	}
	subDir, _ := st.Dir(1, "SUB1")
	if subDir == nil || !subDir.Missing || subDir.LastError == "" {
		t.Fatalf("missing dir record = %+v", subDir)
	}
	if fake.readCalls["CAS-1"] != 1 || fake.readCalls["CAS-2"] != 1 {
		t.Fatalf("missing CAS should reuse cached payload; reads = %v", fake.readCalls)
	}

	// Directory reappears: marked reachable again, scan resumes it, CAS returns active.
	fake.setEntries("ROOT",
		dirEntry("SUB1", "剧集"),
		casMetaEntry("CAS-1", "one.mkv.cas", 1700000010),
	)
	fake.setEntries("SUB1", casMetaEntry("CAS-2", "two.mkv.cas", 1700000011))
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	subDir, _ = st.Dir(1, "SUB1")
	if subDir == nil || subDir.Missing {
		t.Fatalf("reappeared dir = %+v", subDir)
	}
	got2, _ = st.ResourceByToken(r2.Token)
	if got2.Status != "active" {
		t.Fatalf("reappeared resource status = %q", got2.Status)
	}
	if fake.readCalls["CAS-2"] != 1 {
		t.Fatalf("reappeared CAS should reuse cached payload, reads = %d", fake.readCalls["CAS-2"])
	}

	// Manual STRM deletion removes only the local file and is not undone by scans.
	pb := NewPlaybackService(st, func(accountID int64) (Cloud, error) { return fake, nil })
	if err := pb.ManualDeleteSTRM(r1.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strm1); !os.IsNotExist(err) {
		t.Fatalf("STRM1 should be manually deleted: %v", err)
	}
	got1, _ = st.ResourceByToken(r1.Token)
	if !got1.STRMManualDeleted || got1.Status != "strm_manual_deleted" {
		t.Fatalf("manual delete state = %+v", got1)
	}
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strm1); !os.IsNotExist(err) {
		t.Fatal("scan must not recreate manually deleted STRM")
	}
	// A non-manual externally missing STRM is repaired on next scan.
	if err := os.Remove(strm2); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strm2); err != nil {
		t.Fatalf("scan should restore externally missing STRM: %v", err)
	}
}

func TestScanExcludePaths(t *testing.T) {
	st, fake, sc, rootID, _ := scannerFixture(t)
	root, _ := st.Root(rootID)
	root.Exclude = "剧集/临时"
	if _, err := st.SaveRoot(root); err != nil {
		t.Fatal(err)
	}
	fake.setEntries("ROOT",
		dirEntry("SUB1", "剧集"),
		dirEntry("SKIP", "临时"),
	)
	fake.setEntries("SUB1",
		dirEntry("SUB2", "临时"),
		dirEntry("SUB3", "正片"),
		casMetaEntry("CAS-1", "a.mkv.cas", 1700000020),
	)
	fake.setEntries("SUB2", casMetaEntry("CAS-X", "x.mkv.cas", 1700000021))
	fake.setEntries("SUB3", casMetaEntry("CAS-3", "c.mkv.cas", 1700000022))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "a.mkv", Size: 10, MD5: "aa", SliceMD5: "bb"})
	fake.files["CAS-X"] = encodeCAS(t, &cas.Info{Name: "x.mkv", Size: 10, MD5: "cc", SliceMD5: "dd"})
	fake.files["CAS-3"] = encodeCAS(t, &cas.Info{Name: "c.mkv", Size: 10, MD5: "ee", SliceMD5: "ff"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-X"); r != nil {
		t.Fatalf("excluded nested dir was scanned: %+v", r)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-3"); r == nil {
		t.Fatal("non-excluded dir should be scanned")
	}
	if r, _ := st.ResourceByCAS(1, "CAS-1"); r == nil {
		t.Fatal("parent dir CAS should be scanned")
	}
	if fake.readCalls["CAS-X"] != 0 {
		t.Fatal("excluded CAS should not be read")
	}
	if d, _ := st.Dir(1, "SUB2"); d != nil {
		t.Fatalf("excluded dir record should not exist: %+v", d)
	}
}

func TestScanBudgetResumesDirectories(t *testing.T) {
	st, fake, sc, _, _ := scannerFixture(t)
	cfg := st.Config()
	cfg.MaxDirsPerScan = 1
	cfg.MaxRequestsScan = 20
	if err := st.SaveConfig(func(c *Config) { *c = cfg }); err != nil {
		t.Fatal(err)
	}
	fake.setEntries("ROOT",
		dirEntry("SUB1", "剧集1"),
		dirEntry("SUB2", "剧集2"),
		casMetaEntry("CAS-0", "zero.mkv.cas", 1700000030),
	)
	fake.setEntries("SUB1", casMetaEntry("CAS-1", "one.mkv.cas", 1700000031))
	fake.setEntries("SUB2", casMetaEntry("CAS-2", "two.mkv.cas", 1700000032))
	for id, name := range map[string]string{"CAS-0": "zero.mkv", "CAS-1": "one.mkv", "CAS-2": "two.mkv"} {
		fake.files[id] = encodeCAS(t, &cas.Info{Name: name, Size: 10, MD5: id, SliceMD5: id})
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	st1 := sc.Status()
	if !st1.LimitHit || st1.DirsScanned != 1 {
		t.Fatalf("scan1 status = %+v", st1)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-0"); r == nil || r.Status != "active" {
		t.Fatalf("root CAS should be active: %+v", r)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-1"); r != nil {
		t.Fatalf("sub1 should still be pending: %+v", r)
	}
	// Next scan (without manual reset) must resume pending directories instead of
	// re-spending the whole budget on the root dir.
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-1"); r == nil || r.Status != "active" {
		t.Fatalf("CAS-1 should be scanned on resume: %+v", r)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-2"); r != nil {
		t.Fatalf("CAS-2 should still be pending: %+v", r)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.ResourceByCAS(1, "CAS-2"); r == nil || r.Status != "active" {
		t.Fatalf("CAS-2 should be scanned on second resume: %+v", r)
	}
	if sc.Status().LimitHit {
		t.Fatalf("final scan should not hit budget: %+v", sc.Status())
	}
	for id := range fake.files {
		if fake.readCalls[id] != 1 {
			t.Fatalf("ReadFile(%s) calls = %d", id, fake.readCalls[id])
		}
	}
}

func TestScanBudgetResumesRequestsMidDirectory(t *testing.T) {
	st, fake, sc, _, _ := scannerFixture(t)
	cfg := st.Config()
	cfg.MaxDirsPerScan = 10
	cfg.MaxRequestsScan = 3 // first pass: ResolveDir + root List + one CAS read
	if err := st.SaveConfig(func(c *Config) { *c = cfg }); err != nil {
		t.Fatal(err)
	}
	fake.setEntries("ROOT",
		casMetaEntry("CAS-1", "one.mkv.cas", 1700000040),
		casMetaEntry("CAS-2", "two.mkv.cas", 1700000041),
	)
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	fake.files["CAS-2"] = encodeCAS(t, &cas.Info{Name: "two.mkv", Size: 10, MD5: "a2", SliceMD5: "b2"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !sc.Status().LimitHit {
		t.Fatalf("scan1 should hit request budget: %+v", sc.Status())
	}
	if r, _ := st.ResourceByCAS(1, "CAS-1"); r == nil {
		t.Fatal("CAS-1 should be processed before budget hit")
	}
	if r, _ := st.ResourceByCAS(1, "CAS-2"); r != nil {
		t.Fatal("CAS-2 should remain pending")
	}
	if r1, _ := st.ResourceByCAS(1, "CAS-1"); r1.Status == "cas_missing" {
		t.Fatal("partial directory listing must not mark pending CAS missing")
	}
	// Second pass resumes at CAS-2 without re-reading CAS-1.
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	r1, _ := st.ResourceByCAS(1, "CAS-1")
	r2, _ := st.ResourceByCAS(1, "CAS-2")
	if r1.Status != "active" || r2 == nil || r2.Status != "active" {
		t.Fatalf("resumed resources = %+v / %+v", r1, r2)
	}
	if fake.readCalls["CAS-1"] != 1 || fake.readCalls["CAS-2"] != 1 {
		t.Fatalf("reads = %v", fake.readCalls)
	}
}

func TestScanRateLimitBackoffStopsAndRecovers(t *testing.T) {
	st, fake, sc, _, _ := scannerFixture(t)
	fake.setEntries("ROOT", dirEntry("SUB1", "剧集"))
	fake.setEntries("SUB1", casMetaEntry("CAS-1", "a.mkv.cas", 1700000050))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "a.mkv", Size: 10, MD5: "aa", SliceMD5: "bb"})
	fake.listErr = func(folderID string, call int) error {
		return errors.New("HTTP 429 too many requests")
	}
	before := time.Now()
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := sc.Status()
	if !status.RateLimited || status.LastError == "" {
		t.Fatalf("rate limited status = %+v", status)
	}
	if status.NextScanAt < before.Add(10*time.Minute).Unix() {
		t.Fatalf("scan next time did not back off: %d", status.NextScanAt)
	}
	if fake.listCalls["ROOT"] != 1 || fake.listCalls["SUB1"] != 0 {
		t.Fatalf("rate limit should stop further directory requests: %v", fake.listCalls)
	}
	rootDir, _ := st.Dir(1, "ROOT")
	if rootDir == nil || rootDir.NextScanAt < before.Add(10*time.Minute).Unix() {
		t.Fatalf("dir backoff missing: %+v", rootDir)
	}
	fake.listErr = nil
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sc.Status().RateLimited {
		t.Fatalf("rateLimited should clear after recovery: %+v", sc.Status())
	}
	if r, _ := st.ResourceByCAS(1, "CAS-1"); r == nil || r.Status != "active" {
		t.Fatalf("resource after recovery = %+v", r)
	}
}

func TestScanReadFailureKeepsSnapshotAndRetries(t *testing.T) {
	st, fake, sc, _, _ := scannerFixture(t)
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000060))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	r1, _ := st.ResourceByCAS(1, "CAS-1")
	if r1 == nil || r1.Status != "active" {
		t.Fatalf("initial resource = %+v", r1)
	}
	// Force re-read; make CAS-1 fail transiently and add CAS-2 that also fails.
	fake.setEntries("ROOT",
		casMetaEntry("CAS-1", "one.mkv.cas", 1700000061),
		casMetaEntry("CAS-2", "two.mkv.cas", 1700000062),
	)
	fake.files["CAS-2"] = encodeCAS(t, &cas.Info{Name: "two.mkv", Size: 10, MD5: "a2", SliceMD5: "b2"})
	fake.readErr["CAS-1"] = errors.New("temporary network error")
	fake.readErr["CAS-2"] = errors.New("temporary network error")
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	got1, _ := st.ResourceByCAS(1, "CAS-1")
	if got1 == nil || got1.Status != "active" || got1.ModTime != 1700000060 {
		t.Fatalf("failed read should keep previous snapshot: %+v", got1)
	}
	if got2, _ := st.ResourceByCAS(1, "CAS-2"); got2 != nil {
		t.Fatalf("failed read must not create invalid resource: %+v", got2)
	}
	if sc.Status().Errors < 2 {
		t.Fatalf("errors not counted: %+v", sc.Status())
	}
	delete(fake.readErr, "CAS-1")
	delete(fake.readErr, "CAS-2")
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	got1, _ = st.ResourceByCAS(1, "CAS-1")
	got2, _ := st.ResourceByCAS(1, "CAS-2")
	if got1.Status != "active" || got2 == nil || got2.Status != "active" {
		t.Fatalf("retry resources = %+v / %+v", got1, got2)
	}
}

func TestScanInvalidCASTrackedWithoutDeletingOldSTRM(t *testing.T) {
	st, fake, sc, _, strmDir := scannerFixture(t)
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000070))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	r1, _ := st.ResourceByCAS(1, "CAS-1")
	full := filepath.Join(strmDir, filepath.FromSlash(r1.STRMPath))
	if _, err := os.Stat(full); err != nil {
		t.Fatal(err)
	}
	// CAS modified to invalid payload: mark invalid but keep the existing STRM file.
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000071))
	fake.files["CAS-1"] = []byte("not-a-valid-cas-payload")
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	bad, _ := st.ResourceByCAS(1, "CAS-1")
	if bad.Status != "invalid" || bad.Token != r1.Token || bad.STRMPath != r1.STRMPath {
		t.Fatalf("invalid resource = %+v", bad)
	}
	if _, err := os.Stat(full); err != nil {
		t.Fatalf("existing STRM must not be auto-deleted: %v", err)
	}
	// Fix the CAS: becomes active again with same token.
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000072))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixed, _ := st.ResourceByCAS(1, "CAS-1")
	if fixed.Status != "active" || fixed.Token != r1.Token {
		t.Fatalf("fixed resource = %+v", fixed)
	}
}

func TestScanAutoRefreshEmby(t *testing.T) {
	st, fake, sc, _, _ := scannerFixture(t)
	var refreshCalls atomic.Int32
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Library/Refresh" && r.Method == http.MethodPost {
			refreshCalls.Add(1)
			gotKey = r.Header.Get("X-Emby-Token")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if err := st.SaveConfig(func(c *Config) {
		c.BackendURL = srv.URL
		c.EmbyAPIKey = "secret-key"
		c.EmbyAutoRefresh = true
	}); err != nil {
		t.Fatal(err)
	}
	fake.setEntries("ROOT", casMetaEntry("CAS-1", "one.mkv.cas", 1700000080))
	fake.files["CAS-1"] = encodeCAS(t, &cas.Info{Name: "one.mkv", Size: 10, MD5: "a1", SliceMD5: "b1"})
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if refreshCalls.Load() != 1 || gotKey != "secret-key" {
		t.Fatalf("refresh calls=%d key=%q", refreshCalls.Load(), gotKey)
	}
	// No changes on the next pass: no extra refresh.
	if err := st.ResetScanDue(); err != nil {
		t.Fatal(err)
	}
	if err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refresh calls after unchanged scan = %d", refreshCalls.Load())
	}
}

func TestServiceValidateBackendURLBlocksSelfLoop(t *testing.T) {
	st, _, _ := newTestStore(t)
	svc, err := newService(st, 9999, 6666, func(int64) (Cloud, error) { return newFakeCloud(), nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://127.0.0.1:9999", "http://localhost:6666", "http://[::1]:6666", "http://0.0.0.0:9999"} {
		if _, err := svc.ValidateBackendURL(bad); err == nil {
			t.Fatalf("ValidateBackendURL(%q) should reject self-loop", bad)
		}
	}
	if got, err := svc.ValidateBackendURL("http://127.0.0.1:8096"); err != nil || got != "http://127.0.0.1:8096" {
		t.Fatalf("valid backend = %q err=%v", got, err)
	}
}
