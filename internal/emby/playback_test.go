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

func TestPlaybackManualDeleteCASAndSTRM(t *testing.T) {
	st, fake, pb, res, strmDir := playbackFixture(t)
	if err := writeSTRM(strmDir, res.STRMPath, "http://192.168.1.10:9999", res.Token); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(strmDir, filepath.FromSlash(res.STRMPath))
	if err := pb.ManualDeleteCAS(context.Background(), res.Token); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleteCalls) != 1 || fake.deleteCalls[0].ID != "CAS-1" || fake.deleteCalls[0].Name != "a.mkv.cas" {
		t.Fatalf("delete CAS calls = %+v", fake.deleteCalls)
	}
	got, _ := st.ResourceByToken(res.Token)
	if got.Status != "cas_deleted" {
		t.Fatalf("status after CAS delete = %q", got.Status)
	}
	if _, err := os.Stat(full); err != nil {
		t.Fatalf("manual CAS delete must keep STRM: %v", err)
	}
	if err := pb.ManualDeleteSTRM(res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("manual STRM delete failed: %v", err)
	}
	got, _ = st.ResourceByToken(res.Token)
	if !got.STRMManualDeleted || got.Status != "strm_manual_deleted" {
		t.Fatalf("resource after STRM delete = %+v", got)
	}

	// Blocked item manual CAS deletion must also mark its archive status.
	_, fake2, pb2, res2, _ := playbackFixture(t)
	fake2.restoreFn = func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
		return nil, &cloud189.CASDataMissingError{Detail: "fileDataExists=0"}
	}
	if _, err := pb2.Play(context.Background(), res2.Token); err == nil {
		t.Fatal("expected deterministic failure")
	}
	if err := pb2.ManualDeleteCAS(context.Background(), res2.Token); err != nil {
		t.Fatal(err)
	}
	b, _ := pb2.st.BlockedByToken(res2.Token)
	if b == nil || b.Status != "cas_deleted" {
		t.Fatalf("blocked after CAS delete = %+v", b)
	}
	got2, _ := pb2.st.ResourceByToken(res2.Token)
	if got2.Status != "cas_deleted" {
		t.Fatalf("resource after blocked CAS delete = %q", got2.Status)
	}
	if len(fake2.deleteCalls) != 1 || fake2.deleteCalls[0].ID != res2.CASID {
		t.Fatalf("blocked delete calls = %+v", fake2.deleteCalls)
	}
}
