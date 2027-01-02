package store

import "testing"

func TestShareTaskAndSavedRecords(t *testing.T) {
	s := newTestStore(t)
	id, err := s.SaveShareTask(&ShareTask{
		Name: "追更", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/追更",
		Extensions: "mp4,mkv", IntervalMinutes: 0, Enabled: true,
		RenamePattern: `^(\d+)`, RenameTemplate: `S01E${1}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.ShareTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if !task.Enabled || task.IntervalMinutes != 30 || task.RenameTemplate != `S01E${1}` {
		t.Fatalf("task = %+v", task)
	}
	if err := s.SetShareTaskResult(id, "partial", "新增 1，失败 1", 0); err != nil {
		t.Fatal(err)
	}
	task, _ = s.ShareTask(id)
	if task.LastStatus != "partial" || task.LastCheckAt == 0 || task.LastMessage == "" {
		t.Fatalf("result = %+v", task)
	}
	if ok, _ := s.ShareSavedExists(id, "F1"); ok {
		t.Fatal("unexpected saved hit")
	}
	rec := ShareSaved{TaskID: id, SrcFID: "F1", SrcPath: "/E01.mp4", DstPath: "/追更/S01E01.mp4", FileName: "E01.mp4", SavedName: "S01E01.mp4", Size: 10}
	if err := s.AddShareSaved(rec); err != nil {
		t.Fatal(err)
	}
	if err := s.AddShareSaved(rec); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.ShareSavedCount(id); n != 1 {
		t.Fatalf("saved count = %d, want 1 (idempotent)", n)
	}
	if ok, _ := s.ShareSavedExists(id, "F1"); !ok {
		t.Fatal("saved record missing")
	}
	if err := s.ClearShareSaved(id); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.ShareSavedCount(id); n != 0 {
		t.Fatalf("cleared count = %d", n)
	}
	if err := s.AddShareSaved(rec); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteShareTask(id); err != nil {
		t.Fatal(err)
	}
	var left int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM share_saved WHERE task_id=?`, id).Scan(&left)
	if left != 1 {
		t.Fatalf("saved records must be retained after deleting config: %d", left)
	}
	if _, err := s.ShareTask(id); err == nil {
		t.Fatal("deleted task still readable")
	}
}

func TestShareTaskReorgPersistence(t *testing.T) {
	s := newTestStore(t)
	cfg := ReorgConfig{Enabled: true, Rules: []ReorgRule{
		{FromStart: 1, FromEnd: 12, ToSeason: 1, ToStart: 1},
		{FromStart: 13, FromEnd: 25, ToSeason: 2, ToStart: 1},
		{FromStart: 30, FromEnd: 32, ToSeason: 0, ToStart: 1},
	}}
	id, err := s.SaveShareTask(&ShareTask{
		Name: "拆分剧", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/追更",
		Extensions: "mp4", IntervalMinutes: 30, Enabled: true, Reorg: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.ShareTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if !task.Reorg.Enabled || len(task.Reorg.Rules) != 3 || task.Reorg.Rules[1].ToSeason != 2 || task.Reorg.Rules[2].ToSeason != 0 {
		t.Fatalf("reorg not persisted: %+v", task.Reorg)
	}
	// Update toggles enabled off but keeps rules.
	cfg.Enabled = false
	task.Reorg = cfg
	if _, err := s.SaveShareTask(task); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ShareTask(id)
	if got.Reorg.Enabled || len(got.Reorg.Rules) != 3 {
		t.Fatalf("reorg update = %+v", got.Reorg)
	}
}
