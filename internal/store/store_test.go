package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/JzeroM/189pic/internal/meta"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestConfigRoundTrip(t *testing.T) {
	st := newTestStore(t)
	if cfg := st.Config(); cfg.AdminPasswordHash != "" {
		t.Fatalf("unexpected initial config: %+v", cfg)
	}
	if err := st.UpdateConfig(func(c *Config) {
		c.AdminPasswordHash = "hash"
		c.QuarkCookie = "__puus=abc"
		c.StreamWindow = 8
		c.ReadConcurrency = 4
		c.FileParallel = 3
	}); err != nil {
		t.Fatal(err)
	}
	cfg := st.Config()
	if cfg.QuarkCookie != "__puus=abc" {
		t.Fatalf("config not persisted: %+v", cfg)
	}
	if cfg.StreamWindow != 8 || cfg.ReadConcurrency != 4 || cfg.FileParallel != 3 {
		t.Fatalf("tuning config not persisted: %+v", cfg)
	}
}

func TestWashConfigDefaultsAndRoundTrip(t *testing.T) {
	st := newTestStore(t)
	cfg := st.Config()
	if cfg.WashEnabled || cfg.WashBytes != 4096 {
		t.Fatalf("wash defaults: enabled=%v bytes=%d", cfg.WashEnabled, cfg.WashBytes)
	}
	if err := st.UpdateConfig(func(c *Config) {
		c.WashEnabled = true
		c.WashBytes = 8192
	}); err != nil {
		t.Fatal(err)
	}
	got := st.Config()
	if !got.WashEnabled || got.WashBytes != 8192 {
		t.Fatalf("wash not persisted: %+v", got)
	}
	// Out-of-range values reload as the default length.
	if err := st.UpdateConfig(func(c *Config) { c.WashBytes = 3 }); err != nil {
		t.Fatal(err)
	}
	if err := st.loadConfig(); err != nil {
		t.Fatal(err)
	}
	if st.Config().WashBytes != 4096 {
		t.Fatalf("invalid wash bytes not normalised: %d", st.Config().WashBytes)
	}
}

func TestJobCRUD(t *testing.T) {
	st := newTestStore(t)
	job := &Job{
		Name:            "电影",
		Enabled:         true,
		SourcePath:      "/影视/电影",
		TargetPath:      "/归档",
		Exts:            "mp4,mkv",
		TriggerMode:     "interval",
		Cron:            "0 */6 * * *",
		IntervalMinutes: 30,
		DeleteSource:    true,
		SkipExistingCAS: true,
		Threads:         4,
	}
	id, err := st.SaveJob(job)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != job.Name || !got.DeleteSource || !got.SkipExistingCAS || got.Threads != 4 {
		t.Fatalf("job mismatch: %+v", got)
	}
	if got.TriggerMode != "interval" || got.IntervalMinutes != 30 {
		t.Fatalf("trigger fields mismatch: %+v", got)
	}
	got.Name = "改名"
	got.SkipExistingCAS = false
	if _, err := st.SaveJob(got); err != nil {
		t.Fatal(err)
	}
	updated, _ := st.Job(id)
	if updated.Name != "改名" || updated.SkipExistingCAS {
		t.Fatalf("update failed: %+v", updated)
	}
	updated.TriggerMode = "cron"
	updated.IntervalMinutes = 0
	if _, err := st.SaveJob(updated); err != nil {
		t.Fatal(err)
	}
	after, _ := st.Job(id)
	if after.TriggerMode != "cron" || after.IntervalMinutes != 0 {
		t.Fatalf("trigger update failed: %+v", after)
	}
	// Zero-value trigger mode is normalised to cron for legacy rows.
	legacy := &Job{Name: "legacy", SourcePath: "/a", TargetPath: "/b", Threads: 3}
	legacyID, err := st.SaveJob(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyGot, _ := st.Job(legacyID)
	if legacyGot.TriggerMode != "cron" {
		t.Fatalf("legacy default mode = %q", legacyGot.TriggerMode)
	}
	if err := st.DeleteJob(id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Job(id); err == nil {
		t.Fatal("job should be deleted")
	}
}

func TestJobFileParallelDefaultsAndRoundTrip(t *testing.T) {
	st := newTestStore(t)

	// Zero/negative values normalise to the per-job default of 4.
	id, err := st.SaveJob(&Job{Name: "默认", SourcePath: "/a", TargetPath: "/b", Threads: 3})
	if err != nil {
		t.Fatal(err)
	}
	if j, err := st.Job(id); err != nil || j.FileParallel != 4 {
		t.Fatalf("default fileParallel = %d err=%v, want 4", j.FileParallel, err)
	}
	if j, err := st.Job(id); err != nil || j.FileParallel != 4 {
		t.Fatalf("default fileParallel = %d err=%v, want 4", j.FileParallel, err)
	}

	// A custom value round-trips unchanged (no upper cap).
	id2, err := st.SaveJob(&Job{Name: "自定义", SourcePath: "/a", TargetPath: "/b", Threads: 3, FileParallel: 12})
	if err != nil {
		t.Fatal(err)
	}
	if j, err := st.Job(id2); err != nil || j.FileParallel != 12 {
		t.Fatalf("custom fileParallel = %d err=%v, want 12", j.FileParallel, err)
	}

	// A legacy row (no explicit file_parallel) migrates to the default 4.
	if _, err := st.db.Exec(`INSERT INTO jobs(name, enabled, source_path, target_path, exts, include_rules,
		trigger_mode, cron, interval_minutes, delete_source, skip_existing_cas, cleanup_dirs, paused, threads, created_at, updated_at)
		VALUES('旧任务',1,'/a','/b','','','cron','0 * * * *',0,1,1,1,0,3,0,0)`); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.Jobs()
	if err != nil {
		t.Fatal(err)
	}
	var legacy *Job
	for i := range jobs {
		if jobs[i].Name == "旧任务" {
			legacy = &jobs[i]
		}
	}
	if legacy == nil || legacy.FileParallel != 4 {
		t.Fatalf("legacy migrated fileParallel = %+v, want 4", legacy)
	}
}

func TestDoneTracking(t *testing.T) {
	st := newTestStore(t)
	job := &Job{Name: "j", SourcePath: "/a", TargetPath: "/b", Threads: 3}
	id, _ := st.SaveJob(job)

	if d, err := st.FindDone(id, "/a/x.mp4", "/b/x.mp4.cas", 100, 123); err != nil || d != nil {
		t.Fatalf("unexpected done: %+v err=%v", d, err)
	}
	if err := st.MarkDone(id, "/a/x.mp4", "/b/x.mp4.cas", 100, 123, "x.mp4.cas"); err != nil {
		t.Fatal(err)
	}
	d, err := st.FindDone(id, "/a/x.mp4", "/b/x.mp4.cas", 100, 123)
	if err != nil || d == nil {
		t.Fatalf("done not found: %+v err=%v", d, err)
	}
	if d.CASName != "x.mp4.cas" {
		t.Fatalf("cas name = %q", d.CASName)
	}
	// A changed mtime means a new version: no done hit.
	if d, _ := st.FindDone(id, "/a/x.mp4", "/b/x.mp4.cas", 100, 124); d != nil {
		t.Fatal("changed mtime should not hit done")
	}
	if err := st.ClearDone(id); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.FindDone(id, "/a/x.mp4", "/b/x.mp4.cas", 100, 123); d != nil {
		t.Fatal("clear done failed")
	}
}

func TestRunsAndItems(t *testing.T) {
	st := newTestStore(t)
	job := &Job{Name: "run job", SourcePath: "/a", TargetPath: "/b", Threads: 3}
	jobID, _ := st.SaveJob(job)
	runID, err := st.CreateRun(jobID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	itemID, err := st.AddRunItem(runID, "x.mp4", "/a/x.mp4", "/b/x.mp4.cas", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRunItemEx(itemID, "success", 100, "", true, true); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRun(runID, 1, 1, 0, 0, 1024); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(runID, "success", 1, 1, 0, 0, 1024, ""); err != nil {
		t.Fatal(err)
	}
	run, err := st.Run(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "success" || run.OK != 1 || run.JobName != "run job" || run.FinishedAt == nil {
		t.Fatalf("run mismatch: %+v", run)
	}
	items, err := st.RunItems(runID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items: %v err=%v", items, err)
	}
	if items[0].Status != "success" || items[0].Progress != 100 || items[0].FinishedAt == nil {
		t.Fatalf("item mismatch: %+v", items[0])
	}
	if !items[0].Rapid {
		t.Fatalf("rapid flag not persisted: %+v", items[0])
	}
	runs, err := st.Runs(jobID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %v err=%v", runs, err)
	}
	if err := st.DeleteJob(jobID); err != nil {
		t.Fatal(err)
	}
	if items, _ := st.RunItems(runID); len(items) != 0 {
		t.Fatal("run items should be deleted with job")
	}
}

func TestEmptyListsAreNotNull(t *testing.T) {
	st := newTestStore(t)
	runs, err := st.Runs(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if runs == nil {
		t.Fatal("Runs must be non-nil so JSON is [] not null")
	}
	items, err := st.RunItems(12345)
	if err != nil {
		t.Fatal(err)
	}
	if items == nil {
		t.Fatal("RunItems must be non-nil so JSON is [] not null")
	}
}

func TestFailRunningRuns(t *testing.T) {
	st := newTestStore(t)
	jobID, _ := st.SaveJob(&Job{Name: "x", SourcePath: "/a", TargetPath: "/b", Threads: 3})
	runID, _ := st.CreateRun(jobID, "manual")
	if err := st.FailRunningRuns(); err != nil {
		t.Fatal(err)
	}
	run, _ := st.Run(runID)
	if run.Status != "failed" || run.Error == "" {
		t.Fatalf("run not failed: %+v", run)
	}
}

func TestJobCleanupDirsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.SaveJob(&Job{Name: "j", SourcePath: "/s", TargetPath: "/t", TriggerMode: "interval", DeleteSource: true, CleanupDirs: true})
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	if !j.CleanupDirs || !j.DeleteSource {
		t.Fatalf("cleanup_dirs not persisted: %+v", j)
	}
	j.CleanupDirs = false
	if _, err := s.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	j2, _ := s.Job(id)
	if j2.CleanupDirs {
		t.Fatal("cleanup_dirs=false not persisted")
	}
}

func TestMetaGatingDefaultsOn(t *testing.T) {
	s := newTestStore(t)
	if !s.Config().MetaGating {
		t.Fatal("metadata gating must default to on")
	}
	_ = s.UpdateConfig(func(c *Config) { c.MetaGating = false })
	if s.Config().MetaGating {
		t.Fatal("MetaGating should persist false")
	}
}

func TestMetaCacheRoundTrip(t *testing.T) {
	s := newTestStore(t)
	c := s.MetaCache()
	if _, ok := c.Get("x|1"); ok {
		t.Fatal("unexpected cache hit")
	}
	c.Put("x|1", meta.Info{
		Kind: meta.KindTV, Title: "x", TotalEpisodes: 8, Provider: "douban",
		Aliases: []string{"Stranger Things", "怪奇物语"},
	})
	got, ok := c.Get("x|1")
	if !ok || got.TotalEpisodes != 8 || got.Kind != meta.KindTV {
		t.Fatalf("cache round trip: %+v %v", got, ok)
	}
	if len(got.Aliases) != 2 || got.Aliases[0] != "Stranger Things" || got.Aliases[1] != "怪奇物语" {
		t.Fatalf("cache aliases = %v", got.Aliases)
	}
}

func TestJobIncludeRulesRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.SaveJob(&Job{
		Name: "包含规则", SourcePath: "/s", TargetPath: "/t",
		TriggerMode: "interval", IncludeRules: "libitv;4K",
	})
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	if j.IncludeRules != "libitv;4K" {
		t.Fatalf("include_rules = %q, want libitv;4K", j.IncludeRules)
	}
	j.IncludeRules = "libitv"
	if _, err := s.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	updated, _ := s.Job(id)
	if updated.IncludeRules != "libitv" {
		t.Fatalf("updated include_rules = %q", updated.IncludeRules)
	}
	// Clearing the field persists as empty (no filtering).
	updated.IncludeRules = ""
	if _, err := s.SaveJob(updated); err != nil {
		t.Fatal(err)
	}
	cleared, _ := s.Job(id)
	if cleared.IncludeRules != "" {
		t.Fatalf("cleared include_rules = %q", cleared.IncludeRules)
	}
}

func TestLegacyDBMigratesIncludeRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  source_path TEXT NOT NULL,
  target_path TEXT NOT NULL,
  exts TEXT NOT NULL DEFAULT '',
  trigger_mode TEXT NOT NULL DEFAULT 'cron',
  cron TEXT NOT NULL DEFAULT '',
  interval_minutes INTEGER NOT NULL DEFAULT 0,
  delete_source INTEGER NOT NULL DEFAULT 1,
  skip_existing_cas INTEGER NOT NULL DEFAULT 1,
  cleanup_dirs INTEGER NOT NULL DEFAULT 1,
  paused INTEGER NOT NULL DEFAULT 0,
  threads INTEGER NOT NULL DEFAULT 3,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
INSERT INTO jobs(name, source_path, target_path, exts, created_at, updated_at)
VALUES('旧任务', '/a', '/b', 'mkv', 1, 1);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer st.Close()
	jobs, err := st.Jobs()
	if err != nil {
		t.Fatalf("list legacy jobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Name != "旧任务" || jobs[0].IncludeRules != "" {
		t.Fatalf("legacy job migration = %+v", jobs)
	}
}

func TestLegacyMetaCacheMigratesAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-cache.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE meta_cache (
  key TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  total_episodes INTEGER NOT NULL DEFAULT 0,
  provider TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);
INSERT INTO meta_cache(key, kind, title, total_episodes, provider, updated_at)
VALUES('old|1', 'tv', '旧缓存', 8, 'douban', strftime('%s','now'));`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer st.Close()
	c := st.MetaCache()
	got, ok := c.Get("old|1")
	if !ok || got.TotalEpisodes != 8 || len(got.Aliases) != 0 {
		t.Fatalf("legacy cache row = %+v %v", got, ok)
	}
	c.Put("new|1", meta.Info{Kind: meta.KindTV, Title: "新缓存", TotalEpisodes: 9, Provider: "douban", Aliases: []string{"Alias"}})
	got, ok = c.Get("new|1")
	if !ok || len(got.Aliases) != 1 || got.Aliases[0] != "Alias" {
		t.Fatalf("aliases after migration = %+v %v", got, ok)
	}
}
