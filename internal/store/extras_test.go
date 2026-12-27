package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenameTemplateEnabledToggle(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnsureBuiltinTemplates(); err != nil {
		t.Fatal(err)
	}
	list, err := st.RenameTemplates()
	if err != nil || len(list) == 0 {
		t.Fatalf("builtin templates = %d err=%v", len(list), err)
	}
	for _, tp := range list {
		if tp.Enabled {
			t.Fatalf("builtin template %q must default unchecked", tp.Name)
		}
	}
	builtinID := list[0].ID
	if err := st.SetRenameTemplateEnabled(builtinID, true); err != nil {
		t.Fatalf("enable builtin: %v", err)
	}
	got, _ := st.RenameTemplate(builtinID)
	if got == nil || !got.Enabled {
		t.Fatalf("builtin after enable = %+v", got)
	}
	if err := st.SetRenameTemplateEnabled(builtinID, false); err != nil {
		t.Fatalf("disable builtin: %v", err)
	}
	// Builtin content is still protected.
	got.Name = "hacked"
	if _, err := st.SaveRenameTemplate(got); err == nil {
		t.Fatal("builtin content update must fail")
	}
	// Custom template defaults unchecked; editing content preserves toggle state.
	id, err := st.SaveRenameTemplate(&RenameTemplate{Name: "自定义", Template: "{title}.{ext}"})
	if err != nil {
		t.Fatal(err)
	}
	custom, _ := st.RenameTemplate(id)
	if custom == nil || custom.Enabled {
		t.Fatalf("custom default enabled = %+v", custom)
	}
	if err := st.SetRenameTemplateEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	custom.Name = "自定义改名"
	if _, err := st.SaveRenameTemplate(custom); err != nil {
		t.Fatal(err)
	}
	custom2, _ := st.RenameTemplate(id)
	if !custom2.Enabled || custom2.Name != "自定义改名" {
		t.Fatalf("custom after edit = %+v", custom2)
	}
	if err := st.SetRenameTemplateEnabled(99999, true); err == nil {
		t.Fatal("unknown template toggle must fail")
	}
}

func TestTransferSnapshotsCRUDAndSurviveJobDelete(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	jobID, err := st.SaveJob(&Job{Name: "快照任务", SourcePath: "/src", TargetPath: "/dst", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	snapID, err := st.SaveTransferSnapshot(&TransferSnapshot{
		JobID: jobID, JobName: "快照任务", Trigger: "manual", Status: "success",
		StartedAt: 100, FinishedAt: 160, Total: 2, OK: 2, Bytes: 2048,
		SnapshotJSON: `{"task":{"name":"快照任务"},"run":{"status":"success"},"files":[]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := st.TransferSnapshots()
	if err != nil || len(list) != 1 || list[0].ID != snapID || list[0].Status != "success" || list[0].SnapshotJSON != "" {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	full, err := st.TransferSnapshot(snapID)
	if err != nil || full.SnapshotJSON == "" || full.OK != 2 {
		t.Fatalf("detail = %+v err=%v", full, err)
	}
	// Deleting the job must preserve existing snapshots.
	if err := st.DeleteJob(jobID); err != nil {
		t.Fatal(err)
	}
	list, _ = st.TransferSnapshots()
	if len(list) != 1 || list[0].JobID != jobID {
		t.Fatalf("snapshot after job delete = %+v", list)
	}
	// Deleting a job with no snapshot must not synthesize an empty snapshot.
	job2, _ := st.SaveJob(&Job{Name: "无快照任务", SourcePath: "/src2", TargetPath: "/dst2", Enabled: true})
	if err := st.DeleteJob(job2); err != nil {
		t.Fatal(err)
	}
	list, _ = st.TransferSnapshots()
	if len(list) != 1 {
		t.Fatalf("deleting job without snapshots must not create one: %+v", list)
	}
	if err := st.DeleteTransferSnapshot(snapID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransferSnapshot(snapID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted snapshot err = %v", err)
	}
	if err := st.DeleteTransferSnapshot(snapID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing snapshot err = %v", err)
	}
}

func TestRunHasResumableItems(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	jobID, _ := st.SaveJob(&Job{Name: "j", SourcePath: "/s", TargetPath: "/t"})
	runID, _ := st.CreateRun(jobID, "manual")
	id, _ := st.AddRunItem(runID, "a.mkv", "/s/a.mkv", "/t/a.mkv.cas", 100)
	if ok, err := st.RunHasResumableItems(runID); err != nil || ok {
		t.Fatalf("fresh run resumable = %v err=%v", ok, err)
	}
	if err := st.UpdateRunItem(id, "resumable", 42, "任务已停止（可续传）", true); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RunHasResumableItems(runID); err != nil || !ok {
		t.Fatalf("resumable run = %v err=%v", ok, err)
	}
}

func TestBuiltinTemplateRepairAndOneTimeDisableMigration(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Simulate an old database: invalid builtin content, enabled=1, no marker.
	if _, err := st.db.Exec(`INSERT INTO rename_templates(name, description, media_type, pattern, template, builtin, enabled, created_at, updated_at)
		VALUES('电影标准规格','old','movie','','{title}.{video_format}',1,1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DELETE FROM settings WHERE k='template_enabled_default_v1'`); err != nil {
		t.Fatal(err)
	}
	if err := st.migrateTemplateEnabledDefault(); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureBuiltinTemplates(); err != nil {
		t.Fatal(err)
	}
	list, _ := st.RenameTemplates()
	for _, tp := range list {
		if tp.Enabled {
			t.Fatalf("template %q should be migrated unchecked", tp.Name)
		}
		if tp.Name == "电影标准规格" && !strings.Contains(tp.Template, "{if:hdr}") {
			t.Fatalf("builtin template was not repaired: %q", tp.Template)
		}
	}
	// Enabled choice is preserved across idempotent seeding.
	var id int64
	if err := st.db.QueryRow(`SELECT id FROM rename_templates WHERE name='电影标准规格'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRenameTemplateEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureBuiltinTemplates(); err != nil {
		t.Fatal(err)
	}
	got, _ := st.RenameTemplate(id)
	if got == nil || !got.Enabled {
		t.Fatal("re-seeding must preserve enabled toggle")
	}
}

func TestDeleteTransferSnapshotsBatch(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ids := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		id, err := st.SaveTransferSnapshot(&TransferSnapshot{
			JobID: 1, JobName: "任务", Trigger: "manual", Status: "success",
			StartedAt: 100, FinishedAt: 200, Total: 1, OK: 1,
			SnapshotJSON: `{}`,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if n, err := st.DeleteTransferSnapshots([]int64{ids[0], ids[1], ids[0], 999999}); err != nil || n != 2 {
		t.Fatalf("batch delete = %d err=%v", n, err)
	}
	list, err := st.TransferSnapshots()
	if err != nil || len(list) != 1 || list[0].ID != ids[2] {
		t.Fatalf("snapshots after batch delete = %+v err=%v", list, err)
	}
	if n, err := st.DeleteTransferSnapshots(nil); err != nil || n != 0 {
		t.Fatalf("empty batch delete = %d err=%v", n, err)
	}
}

func TestResourceSourcesAndItemsStore(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.SaveResourceSource(&ResourceSource{Name: "TG", Type: "telegram", Config: `{"channel":"demo"}`, Enabled: true, SyncIntervalMinutes: 15})
	if err != nil || id == 0 {
		t.Fatalf("save resource source = %d err=%v", id, err)
	}
	inserted, err := st.UpsertResourceItems([]ResourceItem{
		{SourceID: id, ExternalID: "tg:1", Title: "沙丘 2021 4K", Snippet: "夸克", ShareURL: "https://pan.quark.cn/s/abc", ShareID: "abc", Passcode: "1234", PublishedAt: 100},
		{SourceID: id, ExternalID: "tg:1", Title: "沙丘 2021 4K", Snippet: "夸克", ShareURL: "https://pan.quark.cn/s/abc", ShareID: "abc", Passcode: "1234", PublishedAt: 100},
	})
	if err != nil || inserted != 1 {
		t.Fatalf("upsert items inserted=%d err=%v", inserted, err)
	}
	counts, err := st.ResourceItemCounts()
	if err != nil || counts[id] != 1 {
		t.Fatalf("item counts = %v err=%v", counts, err)
	}
	items, err := st.SearchResourceItems([]int64{id}, []string{"沙丘", "2021"}, 10)
	if err != nil || len(items) != 1 || items[0].ShareID != "abc" || items[0].SourceName != "TG" {
		t.Fatalf("search items = %+v err=%v", items, err)
	}
	if err := st.UpdateResourceSourceSync(id, "success", ""); err != nil {
		t.Fatal(err)
	}
	src, err := st.ResourceSource(id)
	if err != nil || src.LastSyncAt == 0 || src.LastStatus != "success" {
		t.Fatalf("source sync state = %+v err=%v", src, err)
	}
	if err := st.DeleteResourceSource(id, true); err != nil {
		t.Fatal(err)
	}
	counts, _ = st.ResourceItemCounts()
	if counts[id] != 0 {
		t.Fatalf("items not purged: %v", counts)
	}
	if err := st.DeleteResourceSource(id, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing source err=%v", err)
	}
}

func TestProxyConfigLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT OR REPLACE INTO settings(k, v) VALUES('config', ?)`, `{"metaProxy":"http://127.0.0.1:7890"}`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Config()
	if cfg.Proxy.URL != "http://127.0.0.1:7890" || !cfg.Proxy.UseForTMDB || cfg.Proxy.UseForTelegram || cfg.MetaProxy != "" {
		t.Fatalf("migrated proxy = %+v metaProxy=%q", cfg.Proxy, cfg.MetaProxy)
	}
}

func TestShareTaskIgnoreYearPersistence(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.SaveShareTask(&ShareTask{
		Name: "追更", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/a", Extensions: "mp4",
		IntervalMinutes: 30, Enabled: true, IgnoreYear: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.ShareTask(id)
	if err != nil || !got.IgnoreYear {
		t.Fatalf("saved ignoreYear = %+v err=%v", got, err)
	}
	got.IgnoreYear = false
	if _, err := st.SaveShareTask(got); err != nil {
		t.Fatal(err)
	}
	got, _ = st.ShareTask(id)
	if got.IgnoreYear {
		t.Fatalf("updated ignoreYear = %+v", got)
	}
}
