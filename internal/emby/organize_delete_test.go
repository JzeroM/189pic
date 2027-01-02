package emby

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOrganizeSingleDeleteCascadeKeepsCAS(t *testing.T) {
	f := newAdminFixture(t)
	_ = f.st.SaveConfig(func(c *Config) { c.OrganizeEnabled = true })
	res := addOrganizeResource(t, f.st, f.accID, f.rootID, "tokDel", "Dune.2021.mkv.cas", "Dune.2021.mkv", "媒体/Dune.2021.strm")
	// Manual override persists token + CAS identity overrides.
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokDel/manual-match", f.cookie, map[string]any{
		"tmdbId": 0, "mediaType": "movie", "title": "Dune", "year": 2021,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("manual match = %d %q", rec.Code, rec.Body.String())
	}
	f.svc.Organizer().ProcessOnce(context.Background())
	got, _ := f.st.OrganizeRecordByToken("tokDel")
	if got == nil || got.Status != "organized" || got.TargetRel == "" {
		t.Fatalf("organized record = %+v", got)
	}
	cfg := f.st.Config()
	hardlink := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(got.TargetRel))
	strmFile := filepath.Join(cfg.STRMDir, filepath.FromSlash(res.STRMPath))
	if _, err := os.Stat(hardlink); err != nil {
		t.Fatalf("hardlink missing before delete: %v", err)
	}
	if _, err := os.Stat(strmFile); err != nil {
		t.Fatalf("strm missing before delete: %v", err)
	}
	_ = f.st.RecordBlocked(&res, "test")
	f.st.EnqueueTMDBEnrich("tokDel", time.Now().Unix()+300)
	f.svc.Playback().mu.Lock()
	f.svc.Playback().cache["tokDel"] = urlCacheEntry{url: "cached", expires: time.Now().Add(time.Hour)}
	f.svc.Playback().mu.Unlock()

	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/tokDel/delete", f.cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
		t.Fatalf("delete record = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(hardlink); !os.IsNotExist(err) {
		t.Fatalf("hardlink still exists: %v", err)
	}
	if _, err := os.Stat(strmFile); !os.IsNotExist(err) {
		t.Fatalf("strm still exists: %v", err)
	}
	if r, _ := f.st.ResourceByToken("tokDel"); r != nil {
		t.Fatalf("resource still exists: %+v", r)
	}
	if r, _ := f.st.OrganizeRecordByToken("tokDel"); r != nil {
		t.Fatalf("organize record still exists: %+v", r)
	}
	if b, _ := f.st.BlockedByToken("tokDel"); b != nil {
		t.Fatalf("blocked row still exists: %+v", b)
	}
	if ov, _ := f.st.ResourceOverride("tokDel"); ov != nil {
		t.Fatalf("token override still exists: %+v", ov)
	}
	if ov, _ := f.st.ResourceIdentityOverride(res.AccountID, res.CASID); ov != nil {
		t.Fatalf("identity override still exists: %+v", ov)
	}
	var queued int
	_ = f.st.db.QueryRow(`SELECT COUNT(*) FROM organize_queue WHERE token='tokDel'`).Scan(&queued)
	if queued != 0 {
		t.Fatalf("queue rows still exist: %d", queued)
	}
	f.svc.Playback().mu.Lock()
	_, cached := f.svc.Playback().cache["tokDel"]
	f.svc.Playback().mu.Unlock()
	if cached {
		t.Fatal("playback direct URL cache not cleared")
	}
	f.fake.mu.Lock()
	deletes := len(f.fake.deleteCalls)
	f.fake.mu.Unlock()
	if deletes != 0 {
		t.Fatalf("cloud CAS deletion must not be called: %+v", f.fake.deleteCalls)
	}
	// Missing token returns a clear error.
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/records/nope/delete", f.cookie, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing delete = %d %q", rec.Code, rec.Body.String())
	}
}

func TestOrganizeBatchDeleteTokensSelectAllAndInodeProtection(t *testing.T) {
	f := newAdminFixture(t)
	_ = f.st.SaveConfig(func(c *Config) { c.OrganizeEnabled = true })
	tokens := []string{}
	for _, n := range []string{"01", "02", "03"} {
		tok := "tokBD" + n
		addOrganizeResource(t, f.st, f.accID, f.rootID, tok, n+"_4K_HDR.mp4.cas",
			"某剧 (2024)/Season 01/"+n+"_4K_HDR.mp4", "媒体/某剧 (2024)/Season 01/"+n+"_4K_HDR.strm")
		tokens = append(tokens, tok)
	}
	f.svc.Organizer().ProcessOnce(context.Background())
	cfg := f.st.Config()
	// Corrupt the hardlink of tokBD03 with an external file; deletion must refuse.
	rec3, _ := f.st.OrganizeRecordByToken("tokBD03")
	goodTarget := filepath.Join(cfg.OrganizedDir, filepath.FromSlash(rec3.TargetRel))
	if err := os.Remove(goodTarget); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goodTarget, []byte("external"), 0o644); err != nil {
		t.Fatal(err)
	}
	// tokens delete: 2 succeed, 1 fails due inode mismatch.
	rec := adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-delete", f.cookie, map[string]any{
		"tokens": tokens,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":2`) || !strings.Contains(rec.Body.String(), `"failed":1`) {
		t.Fatalf("batch tokens = %d %q", rec.Code, rec.Body.String())
	}
	if data, err := os.ReadFile(goodTarget); err != nil || string(data) != "external" {
		t.Fatalf("external replacement must be preserved: %q err=%v", data, err)
	}
	if r, _ := f.st.OrganizeRecordByToken("tokBD03"); r == nil {
		t.Fatal("failed item record should remain")
	}
	if r, _ := f.st.ResourceByToken("tokBD03"); r == nil {
		t.Fatal("failed item resource should remain")
	}
	if r, _ := f.st.ResourceByToken("tokBD01"); r != nil {
		t.Fatalf("deleted resource still exists: %+v", r)
	}
	if r, _ := f.st.ResourceByToken("tokBD02"); r != nil {
		t.Fatalf("deleted resource still exists: %+v", r)
	}
	// selectAll with query matches remaining 某剧 record.
	// Remove the externally modified target so the remaining deletion succeeds.
	_ = os.Remove(goodTarget)
	rec = adminJSON(t, f.handler, http.MethodPost, "/api/organize/batch-delete", f.cookie, map[string]any{
		"selectAll": true, "q": "某剧",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
		t.Fatalf("batch selectAll = %d %q", rec.Code, rec.Body.String())
	}
	if r, _ := f.st.OrganizeRecordByToken("tokBD03"); r != nil {
		t.Fatalf("selectAll delete left record: %+v", r)
	}
	// No cloud CAS deletion at any point.
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	if len(f.fake.deleteCalls) != 0 {
		t.Fatalf("cloud CAS delete calls = %+v", f.fake.deleteCalls)
	}
}
