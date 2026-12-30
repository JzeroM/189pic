package store

import (
	"strings"
	"testing"
	"time"
)

func TestRecoverStaleSourceCleanupTasks(t *testing.T) {
	st := newTestStore(t)
	shareID, err := st.SaveShareTask(&ShareTask{Name: "追更", ShareURL: "https://pan.quark.cn/s/x", SavePath: "/cas/show", IntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.EnsureSourceCleanupTask(&SourceCleanupTask{
		ShareTaskID: shareID, NodeID: 1, JobID: 2, JobName: "j", Season: 1, SourcePath: "/cas/show", ExpectedEpisodes: 2,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSourceCleanupTaskRunning(id); err != nil {
		t.Fatal(err)
	}
	// Startup recovery resets every running row back to pending with a reason.
	n, err := st.RecoverStaleSourceCleanupTasks(0, "")
	if err != nil || n != 1 {
		t.Fatalf("startup recover n=%d err=%v", n, err)
	}
	task, _ := st.SourceCleanupTask(id)
	if task == nil || task.Status != "pending" || !strings.Contains(task.Error, "恢复重试") || task.Attempts != 0 {
		t.Fatalf("recovered task = %+v", task)
	}
	// A recent running task is not treated as stale.
	if err := st.MarkSourceCleanupTaskRunning(id); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.RecoverStaleSourceCleanupTasks(time.Now().Unix()-60, "stale"); n != 0 {
		t.Fatalf("fresh running task should not be recovered: %d", n)
	}
	// A running task older than the lease threshold is recovered.
	if _, err := st.db.Exec(`UPDATE source_cleanup_tasks SET updated_at=? WHERE id=?`, time.Now().Unix()-120, id); err != nil {
		t.Fatal(err)
	}
	n, err = st.RecoverStaleSourceCleanupTasks(time.Now().Unix()-60, "超时恢复")
	if err != nil || n != 1 {
		t.Fatalf("stale recover n=%d err=%v", n, err)
	}
	task, _ = st.SourceCleanupTask(id)
	if task == nil || task.Status != "pending" || task.Error != "超时恢复" {
		t.Fatalf("stale task = %+v", task)
	}
}

func TestArchiveShareTaskPersistsHiddenState(t *testing.T) {
	st := newTestStore(t)
	id, err := st.SaveShareTask(&ShareTask{Name: "追更", ShareURL: "https://pan.quark.cn/s/x", SavePath: "/cas/show", IntervalMinutes: 30, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveShareTask(id); err != nil {
		t.Fatal(err)
	}
	task, err := st.ShareTask(id)
	if err != nil || task == nil || task.ArchivedAt == 0 || task.Enabled {
		t.Fatalf("archived task = %+v err=%v", task, err)
	}
	// Re-archiving is idempotent and keeps the first timestamp.
	first := task.ArchivedAt
	time.Sleep(10 * time.Millisecond)
	if err := st.ArchiveShareTask(id); err != nil {
		t.Fatal(err)
	}
	task, _ = st.ShareTask(id)
	if task == nil || task.ArchivedAt != first {
		t.Fatalf("archive timestamp changed: %+v", task)
	}
}
