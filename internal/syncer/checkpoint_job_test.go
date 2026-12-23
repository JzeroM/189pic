package syncer

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/wash"
)

// newCheckpointTestEngine builds an engine backed by a temp data dir and a
// real (temp) SQLite store so job lookups work.
func newCheckpointTestEngine(t *testing.T) (*Engine, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dataDir := filepath.Join(dir, "data")
	e := &Engine{logs: mustLogs(t), st: st, dataDir: dataDir, active: map[int64]*ActiveRun{}}
	return e, st, dataDir
}

// 保存一个属于给定源路径的检查点（不依赖真实传输）。
func writeTestCheckpoint(t *testing.T, dataDir, src string, size, mtime int64) string {
	t.Helper()
	key := checkpointKey(src, size, mtime)
	cp := testCheckpoint()
	cp.SrcPath = src
	cp.Size = size
	cp.SrcMtime = mtime
	if err := saveCheckpoint(dataDir, key, cp); err != nil {
		t.Fatal(err)
	}
	return key
}

// HasCheckpoints 只认「本任务源目录下」的检查点。
func TestHasCheckpointsScopedToJob(t *testing.T) {
	e, st, dataDir := newCheckpointTestEngine(t)
	id, err := st.SaveJob(&store.Job{Name: "j", SourcePath: "/夸克/剧集", TargetPath: "/189/x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if e.HasCheckpoints(id) {
		t.Fatal("no checkpoints yet")
	}
	writeTestCheckpoint(t, dataDir, "/夸克/剧集/S01/E01.mkv", 1024, 1)
	if !e.HasCheckpoints(id) {
		t.Fatal("checkpoint inside the job source must be detected")
	}
	// 另一任务的检查点不应影响本任务
	id2, err := st.SaveJob(&store.Job{Name: "j2", SourcePath: "/夸克/其它", TargetPath: "/189/y", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if e.HasCheckpoints(id2) {
		t.Fatal("checkpoint of another job must not count")
	}
	// 前缀相同的兄弟目录也不能误判
	writeTestCheckpoint(t, dataDir, "/夸克/剧集2/S01/E01.mkv", 1024, 1)
	if !e.HasCheckpoints(id) || e.HasCheckpoints(id2) {
		t.Fatal("path prefix must be directory-scoped")
	}
}

// ClearCheckpoints 只清本任务的检查点，其他任务不受影响。
func TestClearCheckpointsScopedToJob(t *testing.T) {
	e, st, dataDir := newCheckpointTestEngine(t)
	id, err := st.SaveJob(&store.Job{Name: "j", SourcePath: "/夸克/A", TargetPath: "/189/x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.SaveJob(&store.Job{Name: "other", SourcePath: "/夸克/B", TargetPath: "/189/y", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		writeTestCheckpoint(t, dataDir, "/夸克/A/E01.mkv", 1024, 1),
		writeTestCheckpoint(t, dataDir, "/夸克/A/S01/E02.mkv", 2048, 2),
	}
	keepKey := writeTestCheckpoint(t, dataDir, "/夸克/B/E03.mkv", 4096, 3)

	removed, err := e.ClearCheckpoints(id)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	for _, k := range keys {
		if cp, _ := loadCheckpoint(dataDir, k); cp != nil {
			t.Fatalf("checkpoint %s must be gone", k)
		}
	}
	if cp, _ := loadCheckpoint(dataDir, keepKey); cp == nil {
		t.Fatal("another job's checkpoint must be kept")
	}
	if e.HasCheckpoints(id) {
		t.Fatal("job must have no checkpoints left")
	}
	if !e.HasCheckpoints(other) {
		t.Fatal("other job must still be resumable")
	}
}

// 没有数据目录 / 目录不存在时不应报错。
func TestClearCheckpointsNoDataDir(t *testing.T) {
	e, st, _ := newCheckpointTestEngine(t)
	id, err := st.SaveJob(&store.Job{Name: "j", SourcePath: "/夸克/A", TargetPath: "/189/x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	e.dataDir = ""
	if n, err := e.ClearCheckpoints(id); err != nil || n != 0 {
		t.Fatalf("empty dataDir: %d %v", n, err)
	}
	e.dataDir = filepath.Join(t.TempDir(), "missing")
	if n, err := e.ClearCheckpoints(id); err != nil || n != 0 {
		t.Fatalf("missing dir: %d %v", n, err)
	}
	if e.HasCheckpoints(id) {
		t.Fatal("no checkpoints expected")
	}
	if _, err := e.ClearCheckpoints(9999); err == nil {
		t.Fatal("unknown job must error")
	}
}

// 续传起始进度：按已接受分片换算到 1..95 区间，与实时进度同一套口径。
func TestSeedResumeProgress(t *testing.T) {
	ar := &ActiveRun{files: map[string]*FileProgress{}}
	ar.initFiles(testQueueFiles("", "a.mkv", "b.mkv"), 4)
	const slice = 20 << 20
	final := int64(1000) * slice
	ar.seedResumeProgress("a.mkv", 500, slice, final) // 一半
	snap := ar.Snapshot()
	// 与 updateFile 同一口径：1 + done*94/(2*final) = 1 + 500*94/2000 = 24
	if snap.Files[0].Progress != 24 {
		t.Fatalf("seeded progress = %d, want 24", snap.Files[0].Progress)
	}
	if snap.Files[0].Status != "queued" {
		t.Fatalf("seeding must not change status: %s", snap.Files[0].Status)
	}
	// 极值：0 片 → 1%；全部接受也停在 95 以下（该口径下满片约 48%，
	// 真正的 100% 由 Commit 之后的 finishFile 给出）。
	ar.seedResumeProgress("b.mkv", 0, slice, final)
	ar.seedResumeProgress("a.mkv", 1000, slice, final)
	snap = ar.Snapshot()
	if snap.Files[1].Progress != 1 {
		t.Fatalf("0 parts progress = %d, want 1", snap.Files[1].Progress)
	}
	if snap.Files[0].Progress != 48 {
		t.Fatalf("all parts progress = %d, want 48", snap.Files[0].Progress)
	}
}

// checkpointFinalSize 优先用洗码后的最终大小。
func TestCheckpointFinalSize(t *testing.T) {
	if got := checkpointFinalSize(nil); got != 0 {
		t.Fatalf("nil = %d", got)
	}
	cp := &transferCheckpoint{Size: 100}
	if got := checkpointFinalSize(cp); got != 100 {
		t.Fatalf("no wash = %d", got)
	}
	cp.WashPlan = testWashPlan(t, 100)
	if got := checkpointFinalSize(cp); got != cp.WashPlan.FinalSize {
		t.Fatalf("wash = %d, want %d", got, cp.WashPlan.FinalSize)
	}
}

func testWashPlan(t *testing.T, srcSize int64) *wash.Plan {
	t.Helper()
	p, err := wash.NewPlan(srcSize, "x.mkv", 1, 4096, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
