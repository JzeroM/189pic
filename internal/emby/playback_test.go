package emby

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
)

func playbackFixture(t *testing.T) (*Store, *fakeCloud, *PlaybackService, Resource, string) {
	t.Helper()
	st, _, strmDir := newTestStore(t)
	accID, rootID := addScanRoot(t, st)
	fake := newFakeCloud()
	fake.dirIDs["/媒体"] = "ROOT"
	res := Resource{
		AccountID: accID, CASID: "CAS-1", RootID: rootID, ParentDirID: "ROOT",
		CASPath: "/媒体/a.mkv.cas", CASName: "a.mkv.cas", TargetName: "a.mkv",
		Size: 20 << 20, MD5: "AABB", SliceMD5: "CCDD", SliceSize: 5 << 20,
		EffectiveSlice: 5 << 20, SliceSource: "payload", ModTime: 1700000000,
		STRMPath: "媒体/a.strm", Token: "tok1", Status: "active",
	}
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	pb := NewPlaybackService(st, func(accountID int64) (Cloud, error) { return fake, nil })
	return st, fake, pb, res, strmDir
}

func servePlayback(pb *PlaybackService, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Range", "bytes=0-1")
	rec := httptest.NewRecorder()
	pb.ServePlayback(rec, req)
	return rec
}

func TestPlaybackRedirectTempRestoreCleanupAndCache(t *testing.T) {
	_, fake, pb, res, _ := playbackFixture(t)
	rec := servePlayback(pb, http.MethodGet, "/play/"+res.Token)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "https://ctyun.cn/video/direct?id=1&token=abc" {
		t.Fatalf("Location = %q", got)
	}
	if rec.Header().Get("Content-Length") != "0" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", rec.Header())
	}
	if fake.restoreCalls != 1 {
		t.Fatalf("restoreCalls = %d", fake.restoreCalls)
	}
	opts := fake.restoreOpts[0]
	if opts.ParentID != "DIR-1" || opts.Size != 20<<20 || opts.SliceSize != 5<<20 || opts.MD5 != "AABB" || opts.SliceMD5 != "CCDD" || opts.Overwrite {
		t.Fatalf("restore opts = %+v", opts)
	}
	if !strings.HasPrefix(opts.Name, "a.") || !strings.HasSuffix(opts.Name, ".mkv") || strings.ContainsAny(opts.Name, "/\\") {
		t.Fatalf("temp restore name = %q", opts.Name)
	}
	if len(fake.ensureCalls) != 1 || fake.ensureCalls[0] != "/189pic_emby_temp" {
		t.Fatalf("ensureCalls = %v", fake.ensureCalls)
	}
	pb.WaitCleanup()
	if len(fake.deleteCalls) != 1 || fake.deleteCalls[0].ID != "tmp-1" || fake.deleteCalls[0].Name != opts.Name {
		t.Fatalf("cleanup delete calls = %+v", fake.deleteCalls)
	}
	if _, ok := fake.restored["tmp-1"]; ok {
		t.Fatal("temporary restored file should be deleted after direct URL")
	}
	if fake.downloadFileIDs[0] != "tmp-1" {
		t.Fatalf("download URL fetched for %v", fake.downloadFileIDs)
	}
	// HEAD + cache hit within 90 seconds: no second restore or cleanup.
	rec2 := servePlayback(pb, http.MethodHead, "/play/"+res.Token)
	if rec2.Code != http.StatusFound || rec2.Header().Get("Location") != rec.Header().Get("Location") {
		t.Fatalf("cached HEAD = %d %q", rec2.Code, rec2.Header().Get("Location"))
	}
	if fake.restoreCalls != 1 || len(fake.deleteCalls) != 1 {
		t.Fatalf("cache hit should not restore again: restore=%d deletes=%d", fake.restoreCalls, len(fake.deleteCalls))
	}
	// Expiring the cache makes the next request restore a fresh temporary file.
	pb.mu.Lock()
	pb.cache[res.Token] = urlCacheEntry{url: "x", expires: time.Now().Add(-time.Second)}
	pb.mu.Unlock()
	rec3 := servePlayback(pb, http.MethodGet, "/play/"+res.Token)
	if rec3.Code != http.StatusFound || fake.restoreCalls != 2 {
		t.Fatalf("expired cache = %d restore=%d", rec3.Code, fake.restoreCalls)
	}
	pb.WaitCleanup()
	if len(fake.deleteCalls) != 2 || fake.deleteCalls[1].ID != "tmp-2" {
		t.Fatalf("second cleanup = %+v", fake.deleteCalls)
	}
	// Temp dir config change must automatically use the new directory, not a
	// stale cached directory ID.
	pb.clearURL(res.Token)
	if err := pb.st.SaveConfig(func(c *Config) { c.TempDir = "/other_temp" }); err != nil {
		t.Fatal(err)
	}
	rec4 := servePlayback(pb, http.MethodGet, "/play/"+res.Token)
	if rec4.Code != http.StatusFound || fake.restoreOpts[len(fake.restoreOpts)-1].ParentID != "DIR-2" {
		t.Fatalf("temp dir change restore opts=%+v code=%d", fake.restoreOpts[len(fake.restoreOpts)-1], rec4.Code)
	}
	last := fake.ensureCalls[len(fake.ensureCalls)-1]
	if last != "/other_temp" {
		t.Fatalf("ensure last = %q", last)
	}
}

func TestPlaybackSingleflightConcurrentRequests(t *testing.T) {
	_, fake, pb, res, _ := playbackFixture(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		fake.mu.Lock()
		fake.nextTmp++
		id := "tmp-shared"
		fake.restored[id] = opts.Name
		fake.mu.Unlock()
		return &cloud189.Entry{ID: id, Name: opts.Name, Size: opts.Size}, nil
	}
	const n = 6
	var wg sync.WaitGroup
	results := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = pb.Play(context.Background(), res.Token)
		}(i)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("restore did not start")
	}
	time.Sleep(30 * time.Millisecond) // let the other callers join the flight
	close(release)
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("call %d error: %v", i, errs[i])
		}
		if results[i] != "https://ctyun.cn/video/direct?id=1&token=abc" {
			t.Fatalf("call %d url = %q", i, results[i])
		}
	}
	if fake.restoreCalls != 1 {
		t.Fatalf("restoreCalls = %d, want 1 singleflight", fake.restoreCalls)
	}
	pb.WaitCleanup()
	if len(fake.deleteCalls) != 1 {
		t.Fatalf("cleanup calls = %+v", fake.deleteCalls)
	}
}

func TestPlaybackDeterministicArchiveAndManualRecheck(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, &cloud189.CASDataMissingError{Detail: "fileDataExists=0"}
	}
	_, err := pb.Play(context.Background(), res.Token)
	var pe *PlaybackError
	if !errors.As(err, &pe) || pe.Status != http.StatusGone || pe.Code != "harmonized" {
		t.Fatalf("error = %#v", err)
	}
	b, _ := st.BlockedByToken(res.Token)
	if b == nil || b.Status != "active" || b.Attempts != 1 || !strings.Contains(b.Reason, "fileDataExists") {
		t.Fatalf("blocked = %+v", b)
	}
	if len(fake.deleteCalls) != 0 {
		t.Fatalf("failed restore has nothing to delete: %+v", fake.deleteCalls)
	}
	// Subsequent play is rejected from archive without hitting the cloud.
	_, err = pb.Play(context.Background(), res.Token)
	if !errors.As(err, &pe) || pe.Code != "harmonized" || fake.restoreCalls != 1 {
		t.Fatalf("archived replay err=%v restoreCalls=%d", err, fake.restoreCalls)
	}
	// Manual recheck still fails deterministically: attempts increment, first time kept.
	if err := pb.RecheckBlocked(context.Background(), res.Token); err == nil {
		t.Fatal("RecheckBlocked should report failure")
	}
	b, _ = st.BlockedByToken(res.Token)
	if b == nil || b.Attempts != 2 || b.FirstFailedAt > b.LastFailedAt {
		t.Fatalf("recheck blocked = %+v", b)
	}
	if fake.restoreCalls != 2 {
		t.Fatalf("recheck restoreCalls = %d", fake.restoreCalls)
	}
	// Fix upstream data; manual recheck succeeds and clears the archive.
	fake.restoreFn = nil
	if err := pb.RecheckBlocked(context.Background(), res.Token); err != nil {
		t.Fatalf("RecheckBlocked success: %v", err)
	}
	b, _ = st.BlockedByToken(res.Token)
	if b != nil {
		t.Fatalf("blocked should be cleared: %+v", b)
	}
	if fake.restoreCalls != 3 {
		t.Fatalf("restoreCalls = %d", fake.restoreCalls)
	}
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatalf("play after recheck: %v", err)
	}
}

func TestPlaybackTransientErrorsDoNotArchive(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	for _, msg := range []string{"HTTP 429 too many requests", "触发风控", "connection reset by peer"} {
		fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
			return nil, errors.New(msg)
		}
		pb.clearURL(res.Token)
		_, err := pb.Play(context.Background(), res.Token)
		var pe *PlaybackError
		if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Code != "upstream" {
			t.Fatalf("%q: error = %#v", msg, err)
		}
		if b, _ := st.BlockedByToken(res.Token); b != nil {
			t.Fatalf("%q must not be archived: %+v", msg, b)
		}
	}
	// Download URL failure cleans up the restored temp file and is not archived.
	fake.restoreFn = nil
	fake.downloadErr = errors.New("503 service unavailable")
	pb.clearURL(res.Token)
	_, err := pb.Play(context.Background(), res.Token)
	var pe *PlaybackError
	if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable {
		t.Fatalf("download error = %#v", err)
	}
	pb.WaitCleanup()
	if len(fake.restored) != 0 || len(fake.deleteCalls) == 0 {
		t.Fatalf("temp restore not cleaned up: restored=%v deletes=%+v", fake.restored, fake.deleteCalls)
	}
	if b, _ := st.BlockedByToken(res.Token); b != nil {
		t.Fatalf("download failure must not archive: %+v", b)
	}
	// Recovery works once download URL succeeds again.
	fake.downloadErr = nil
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatalf("recovery play: %v", err)
	}
}

func TestPlaybackRestorePathErrorDoesNotArchive(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	fake.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, errors.New("初始化 CAS 还原失败: 文件不存在")
	}
	_, err := pb.Play(context.Background(), res.Token)
	var pe *PlaybackError
	if !errors.As(err, &pe) || pe.Status != http.StatusBadGateway || pe.Code != "restore" {
		t.Fatalf("path error should be restore failure, got %#v", err)
	}
	if b, _ := st.BlockedByToken(res.Token); b != nil {
		t.Fatalf("path error must not archive resource as harmonized: %+v", b)
	}
}

func TestPlaybackMissingAndInvalidStatuses(t *testing.T) {
	st, _, pb, res, _ := playbackFixture(t)
	if err := st.UpdateResourceStatus(res.AccountID, res.CASID, "cas_missing"); err != nil {
		t.Fatal(err)
	}
	_, err := pb.Play(context.Background(), res.Token)
	var pe *PlaybackError
	if !errors.As(err, &pe) || pe.Status != http.StatusGone || pe.Code != "missing" {
		t.Fatalf("missing play = %#v", err)
	}
	if err := st.UpdateResourceStatus(res.AccountID, res.CASID, "invalid"); err != nil {
		t.Fatal(err)
	}
	_, err = pb.Play(context.Background(), res.Token)
	if !errors.As(err, &pe) || pe.Code != "invalid_cas" {
		t.Fatalf("invalid play = %#v", err)
	}
	// Unknown token -> 404.
	_, err = pb.Play(context.Background(), "nope")
	if !errors.As(err, &pe) || pe.Status != http.StatusNotFound {
		t.Fatalf("unknown token = %#v", err)
	}
}

func TestPlaybackDeleteSTRMRemovesRecordAndFolder(t *testing.T) {
	st, fake, pb, res, strmDir := playbackFixture(t)
	if err := writeSTRM(strmDir, res.STRMPath, "http://192.168.1.10:9999", res.Token); err != nil {
		t.Fatal(err)
	}
	strmFull := filepath.Join(strmDir, filepath.FromSlash(res.STRMPath))
	cfg := st.Config()
	linkRel := "整理/测试.strm"
	linkFull := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(linkRel))
	if err := os.MkdirAll(filepath.Dir(linkFull), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(strmFull, linkFull); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(linkFull)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino := fileIdentity(fi)
	rec := OrganizeRecord{
		Token: res.Token, AccountID: res.AccountID, RootID: res.RootID, CASID: res.CASID, CASPath: res.CASPath,
		SourceRel: res.RelPath, SourceName: res.CASName, MediaType: "movie", Title: "手动词条", Year: 2020,
		TMDBID: 99, TMDBType: "movie", TMDBTitle: "手动词条", Category: "华语电影", MatchSource: "manual",
		ManualOverride: true, Status: "organized", TargetDir: "整理", TargetName: "测试.strm", TargetRel: linkRel,
		TargetDev: dev, TargetIno: ino,
	}
	if err := st.SaveOrganizeRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveResourceOverride(rec); err != nil {
		t.Fatal(err)
	}
	st.EnqueueOrganize(res.Token, "test_delete_strm")
	pb.mu.Lock()
	pb.cache[res.Token] = urlCacheEntry{url: "cached", expires: time.Now().Add(time.Minute)}
	pb.mu.Unlock()

	if err := pb.DeleteSTRM(res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strmFull); !os.IsNotExist(err) {
		t.Fatalf("original STRM still exists: %v", err)
	}
	if _, err := os.Stat(linkFull); !os.IsNotExist(err) {
		t.Fatalf("organized hardlink still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(linkFull)); !os.IsNotExist(err) {
		t.Fatalf("empty organize directory not removed: %v", err)
	}
	if gotRec, _ := st.OrganizeRecordByToken(res.Token); gotRec != nil {
		t.Fatalf("organize record still exists: %+v", gotRec)
	}
	var queued int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token=?`, res.Token).Scan(&queued)
	if queued != 0 {
		t.Fatalf("organize queue still has %d rows", queued)
	}
	if got, _ := st.ResourceByToken(res.Token); got != nil {
		t.Fatalf("resource row still exists after delete STRM: %+v", got)
	}
	if _, got := st.ResourceByCAS(res.AccountID, res.CASID); got != nil {
		t.Fatalf("resource row still exists by CAS after delete STRM: %+v", got)
	}
	if have, err := st.ResourceByToken("nope"); have != nil || err != nil {
		t.Fatalf("unexpected resource for nope: %+v err=%v", have, err)
	}
	if ov, _ := st.ResourceOverride(res.Token); ov != nil {
		t.Fatalf("token override should be removed with resource: %+v", ov)
	}
	if ov, _ := st.ResourceIdentityOverride(res.AccountID, res.CASID); ov == nil || ov.TMDBID != 99 || !ov.ManualOverride {
		t.Fatalf("CAS-keyed manual TMDB override lost: %+v", ov)
	}
	if _, err := os.Stat(filepath.Dir(strmFull)); !os.IsNotExist(err) {
		t.Fatalf("empty STRM folder not removed: %v", err)
	}
	if len(fake.deleteCalls) != 0 {
		t.Fatalf("delete STRM must not delete cloud CAS: %+v", fake.deleteCalls)
	}
	pb.mu.Lock()
	_, cached := pb.cache[res.Token]
	pb.mu.Unlock()
	if cached {
		t.Fatal("direct URL cache entry not cleared")
	}
	if err := pb.DeleteSTRM(res.Token); err == nil {
		t.Fatal("second delete STRM should report missing resource")
	}
	if err := pb.DeleteSTRM("nope"); err == nil {
		t.Fatal("unknown token delete STRM should fail")
	}
}

func TestPlaybackDeleteSTRMKeepsNonEmptyFolder(t *testing.T) {
	st, _, pb, res, strmDir := playbackFixture(t)
	res.STRMPath = "媒体/剧集/ep01.strm"
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	strmFull := filepath.Join(strmDir, filepath.FromSlash(res.STRMPath))
	if err := writeSTRM(strmDir, res.STRMPath, "http://192.168.1.10:9999", res.Token); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(filepath.Dir(strmFull), "ep02.strm")
	if err := os.WriteFile(sibling, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pb.DeleteSTRM(res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strmFull); !os.IsNotExist(err) {
		t.Fatalf("target STRM still exists: %v", err)
	}
	if data, err := os.ReadFile(sibling); err != nil || string(data) != "keep" {
		t.Fatalf("sibling file should be preserved: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Dir(strmFull)); err != nil {
		t.Fatalf("non-empty folder should be preserved: %v", err)
	}
}

func TestPlaybackLazyCASMetadataAndCacheConfig(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	// Reset resource to pending metadata as produced by Plan A scan.
	res.Size, res.MD5, res.SliceMD5, res.SliceMD5s = 0, "", "", nil
	res.SliceSize, res.EffectiveSlice, res.SliceSource = 0, 0, "pending"
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	legacySize := int64(30) << 30
	fake.files[res.CASID] = legacyCAS(t, "a.mkv", legacySize, "aabb", "ccdd")
	u, err := pb.Play(context.Background(), res.Token)
	if err != nil {
		t.Fatalf("first lazy play: %v", err)
	}
	if !strings.HasPrefix(u, "https://ctyun.cn/") {
		t.Fatalf("url = %q", u)
	}
	if fake.readCalls[res.CASID] != 1 {
		t.Fatalf("CAS read calls = %d, want 1", fake.readCalls[res.CASID])
	}
	got, _ := st.ResourceByToken(res.Token)
	if got.MD5 != "AABB" || got.SliceMD5 != "CCDD" || got.SliceSource != "formula" || got.EffectiveSlice != cas.SliceSize(legacySize) || got.Size != legacySize {
		t.Fatalf("lazy parsed resource = %+v", got)
	}
	if len(fake.restoreOpts) != 1 || fake.restoreOpts[0].SliceSize != cas.SliceSize(legacySize) || fake.restoreOpts[0].MD5 != "AABB" {
		t.Fatalf("restore opts = %+v", fake.restoreOpts)
	}
	// Cache hit: neither CAS read nor restore repeats.
	pb.clearURL(res.Token)
	if err := st.SaveConfig(func(c *Config) { c.DirectURLCacheSec = 60 }); err != nil {
		t.Fatal(err)
	}
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatal(err)
	}
	if fake.readCalls[res.CASID] != 1 {
		t.Fatalf("CAS must not be re-read after metadata persisted: %d", fake.readCalls[res.CASID])
	}
	// Disable direct URL cache: every Play re-restores but metadata stays cached.
	if err := st.SaveConfig(func(c *Config) { c.DirectURLCacheSec = 0 }); err != nil {
		t.Fatal(err)
	}
	pb.clearURL(res.Token)
	beforeRestores := fake.restoreCalls
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatal(err)
	}
	if fake.restoreCalls != beforeRestores+2 {
		t.Fatalf("cache disabled restores = %d, want %d", fake.restoreCalls, beforeRestores+2)
	}
	if fake.readCalls[res.CASID] != 1 {
		t.Fatalf("metadata should stay cached with URL cache disabled: reads=%d", fake.readCalls[res.CASID])
	}
}

func TestPlaybackLazyMetadataExplicitSliceInvalidAndTransient(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	res.MD5, res.SliceMD5, res.SliceMD5s = "", "", nil
	res.SliceSize, res.EffectiveSlice, res.SliceSource = 0, 0, "pending"
	// Explicit slice_size (5 MiB) must win over formula (10 MiB) at first play.
	explicitSize := int64(20) << 20
	fake.files[res.CASID] = encodeCAS(t, &cas.Info{Name: "a.mkv", Size: explicitSize, MD5: "aa", SliceMD5: "bb", SliceSize: 5 << 20})
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatal(err)
	}
	got, _ := st.ResourceByToken(res.Token)
	if got.SliceSize != 5<<20 || got.EffectiveSlice != 5<<20 || got.SliceSource != "payload" || got.Size != explicitSize {
		t.Fatalf("explicit metadata = %+v", got)
	}
	if fake.restoreOpts[0].SliceSize != 5<<20 {
		t.Fatalf("restore slice = %d", fake.restoreOpts[0].SliceSize)
	}

	// Invalid CAS payload is detected on first play, marks resource invalid, does not archive.
	res2 := res
	res2.CASID = "CAS-BAD"
	res2.Token = "tokBad"
	res2.MD5, res2.SliceMD5, res2.EffectiveSlice, res2.SliceSize, res2.SliceSource = "", "", 0, 0, "pending"
	res2.STRMPath = "媒体/bad.strm"
	if err := st.SaveResource(res2); err != nil {
		t.Fatal(err)
	}
	fake.files["CAS-BAD"] = []byte("not-a-cas")
	_, err := pb.Play(context.Background(), res2.Token)
	var pe *PlaybackError
	if !errors.As(err, &pe) || pe.Status != http.StatusGone || pe.Code != "invalid_cas" {
		t.Fatalf("invalid CAS err = %#v", err)
	}
	bad, _ := st.ResourceByToken(res2.Token)
	if bad.Status != "invalid" {
		t.Fatalf("invalid resource status = %q", bad.Status)
	}
	if b, _ := st.BlockedByToken(res2.Token); b != nil {
		t.Fatalf("invalid CAS must not enter harmony archive: %+v", b)
	}

	// Transient read failure returns 503, no archive, retry works later.
	res3 := res
	res3.CASID = "CAS-FLAKY"
	res3.Token = "tokFlaky"
	res3.MD5, res3.SliceMD5, res3.EffectiveSlice, res3.SliceSize, res3.SliceSource = "", "", 0, 0, "pending"
	res3.STRMPath = "媒体/flaky.strm"
	if err := st.SaveResource(res3); err != nil {
		t.Fatal(err)
	}
	fake.files["CAS-FLAKY"] = encodeCAS(t, &cas.Info{Name: "flaky.mkv", Size: 100, MD5: "12", SliceMD5: "34"})
	fake.readErr["CAS-FLAKY"] = errors.New("connection reset by peer")
	_, err = pb.Play(context.Background(), res3.Token)
	if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Code != "upstream" {
		t.Fatalf("transient err = %#v", err)
	}
	if b, _ := st.BlockedByToken(res3.Token); b != nil {
		t.Fatalf("transient read failure archived: %+v", b)
	}
	delete(fake.readErr, "CAS-FLAKY")
	if _, err := pb.Play(context.Background(), res3.Token); err != nil {
		t.Fatalf("retry after transient: %v", err)
	}
}

func TestPlaybackCleanupIsAsyncAndNonBlocking(t *testing.T) {
	_, fake, pb, res, _ := playbackFixture(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fake.deleteFn = func(ctx context.Context, id, name string) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return nil
	}
	done := make(chan int, 1)
	go func() {
		rec := servePlayback(pb, http.MethodGet, "/play/"+res.Token)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusFound {
			t.Fatalf("status = %d", code)
		}
	case <-time.After(1500 * time.Millisecond):
		close(release)
		t.Fatal("Play blocked on temporary-file cleanup")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("background cleanup did not start")
	}
	u, timings, err := pb.PlayDetailed(context.Background(), res.Token)
	if err != nil || u == "" || timings == nil || timings.TotalMS < 0 {
		t.Fatalf("cached PlayDetailed = %q, %+v, %v", u, timings, err)
	}
	// Cleanup still running in background; release and wait for completion.
	fake.mu.Lock()
	beforeRelease := len(fake.deleteCalls)
	fake.mu.Unlock()
	if beforeRelease != 0 {
		t.Fatalf("cleanup must still be pending while blocked, calls=%d", beforeRelease)
	}
	close(release)
	pb.WaitCleanup()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.deleteCalls) != 1 || fake.deleteCalls[0].ID != "tmp-1" {
		t.Fatalf("background cleanup calls = %+v", fake.deleteCalls)
	}
	if _, ok := fake.restored["tmp-1"]; ok {
		t.Fatal("temp file should be deleted asynchronously")
	}
}

func TestPlaybackPrewarmNextEpisode(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	res.TargetName = "某剧.S01E01.mkv"
	res.CASPath = "/媒体/某剧.S01E01.mkv.cas"
	res.CASName = "某剧.S01E01.mkv.cas"
	res.STRMPath = "媒体/某剧.S01E01.strm"
	res.Token = "ep1"
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	next := res
	next.CASID = "CAS-2"
	next.TargetName = "某剧.S01E02.mkv"
	next.CASPath = "/媒体/某剧.S01E02.mkv.cas"
	next.CASName = "某剧.S01E02.mkv.cas"
	next.STRMPath = "媒体/某剧.S01E02.strm"
	next.Token = "ep2"
	if err := st.SaveResource(next); err != nil {
		t.Fatal(err)
	}
	if _, err := pb.Play(context.Background(), "ep1"); err != nil {
		t.Fatalf("play ep1: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var prewarmed bool
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		restores := fake.restoreCalls
		fake.mu.Unlock()
		if restores >= 2 {
			prewarmed = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !prewarmed {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		t.Fatalf("next episode was not prewarmed, restores=%d", fake.restoreCalls)
	}
	// Prewarmed direct URL must be cached: playing ep2 does not restore again.
	before := fake.restoreCalls
	if _, err := pb.Play(context.Background(), "ep2"); err != nil {
		t.Fatalf("play ep2: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.restoreCalls != before {
		t.Fatalf("prewarmed ep2 should hit cache, restores %d -> %d", before, fake.restoreCalls)
	}
}

func TestPlaybackPrefetchMetadata(t *testing.T) {
	st, fake, pb, res, _ := playbackFixture(t)
	res.Size, res.MD5, res.SliceMD5, res.SliceMD5s = 0, "", "", nil
	res.SliceSize, res.EffectiveSlice, res.SliceSource = 0, 0, "pending"
	if err := st.SaveResource(res); err != nil {
		t.Fatal(err)
	}
	legacySize := int64(40) << 30
	fake.files[res.CASID] = legacyCAS(t, "a.mkv", legacySize, "aabb", "ccdd")
	if err := pb.PrefetchMetadata(context.Background(), res.Token); err != nil {
		t.Fatalf("prefetch metadata: %v", err)
	}
	if fake.readCalls[res.CASID] != 1 {
		t.Fatalf("prefetch reads = %d", fake.readCalls[res.CASID])
	}
	got, _ := st.ResourceByToken(res.Token)
	if got.MD5 != "AABB" || got.EffectiveSlice == 0 {
		t.Fatalf("prefetched resource = %+v", got)
	}
	// First play now skips the lazy .cas read.
	if _, err := pb.Play(context.Background(), res.Token); err != nil {
		t.Fatalf("play after prefetch: %v", err)
	}
	if fake.readCalls[res.CASID] != 1 {
		t.Fatalf("play re-read CAS metadata: %d", fake.readCalls[res.CASID])
	}
}

func TestFetchEmbySTRMFromURLsConcurrentBudget(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("http://host:9999/play/fasttok\n"))
	}))
	defer fast.Close()
	start := time.Now()
	out, err := fetchEmbySTRMFromURLs(context.Background(), "tok", []string{slow.URL + "/emby/Items/1/File", fast.URL + "/Items/1/File"}, 4096)
	if err != nil || out != "/play/fasttok" {
		t.Fatalf("concurrent fetch = %q err=%v", out, err)
	}
	if elapsed := time.Since(start); elapsed > 900*time.Millisecond {
		t.Fatalf("concurrent fetch waited for slow URL: %v", elapsed)
	}
}
