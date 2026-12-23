package syncer

import (
	"os"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/wash"
)

func testCheckpoint() *transferCheckpoint {
	h := cas.NewHasher(1024)
	if _, err := h.Write(make([]byte, 2048)); err != nil {
		panic(err)
	}
	plan, err := wash.NewPlan(2048, "movie.mkv", 1, 1024, time.Unix(1700000000, 0))
	if err != nil {
		panic(err)
	}
	return &transferCheckpoint{
		SrcPath:        "/s/movie.mkv",
		Size:           2048,
		SrcMtime:       1700000000000,
		UploadFileID:   "UF1",
		SliceSize:      1024,
		WashPlan:       plan,
		Accepted:       2,
		Hasher:         h.Snapshot(),
		SessionCreated: time.Now().Unix(),
	}
}

// 检查点往返：所有字段（含洗码计划的二进制尾、哈希中间态）都能原样还原。
func TestCheckpointRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := checkpointKey("/s/movie.mkv", 2048, 1700000000000)
	cp := testCheckpoint()
	if err := saveCheckpoint(dir, key, cp); err != nil {
		t.Fatal(err)
	}
	got, err := loadCheckpoint(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("checkpoint not found after save")
	}
	if got.UploadFileID != cp.UploadFileID || got.Accepted != cp.Accepted || got.SliceSize != cp.SliceSize {
		t.Fatalf("scalar fields: %+v", got)
	}
	if got.WashPlan == nil || got.WashPlan.FinalSize != cp.WashPlan.FinalSize ||
		string(got.WashPlan.Tail) != string(cp.WashPlan.Tail) {
		t.Fatal("wash plan did not survive the round trip")
	}
	if got.Hasher == nil || len(got.Hasher.FileMD5State) == 0 {
		t.Fatal("hasher snapshot missing")
	}
	if got.Updated == 0 {
		t.Fatal("Updated must be stamped on save")
	}
	// 恢复后的快照必须可用于继续计算
	h := cas.NewHasher(got.SliceSize)
	if err := h.Restore(got.Hasher); err != nil {
		t.Fatalf("restore from persisted checkpoint: %v", err)
	}
}

// 源文件变化（大小/修改时间）→ 键变化 → 旧检查点不会被误用。
func TestCheckpointKeyChangesWithSource(t *testing.T) {
	a := checkpointKey("/s/movie.mkv", 2048, 1700000000000)
	b := checkpointKey("/s/movie.mkv", 2049, 1700000000000)
	c := checkpointKey("/s/movie.mkv", 2048, 1700000000001)
	d := checkpointKey("/s/other.mkv", 2048, 1700000000000)
	if a == b || a == c || a == d {
		t.Fatal("checkpoint key must depend on path, size and mtime")
	}
	if len(a) != 40 {
		t.Fatalf("key length %d, want 40 hex chars", len(a))
	}
}

// 不存在的检查点返回 (nil, nil)；删除是幂等的。
func TestCheckpointMissingAndRemove(t *testing.T) {
	dir := t.TempDir()
	key := checkpointKey("/s/none.mkv", 1, 1)
	cp, err := loadCheckpoint(dir, key)
	if err != nil || cp != nil {
		t.Fatalf("missing checkpoint = %+v, %v", cp, err)
	}
	removeCheckpoint(dir, key) // 不应 panic
	if err := saveCheckpoint(dir, key, testCheckpoint()); err != nil {
		t.Fatal(err)
	}
	removeCheckpoint(dir, key)
	if cp, _ := loadCheckpoint(dir, key); cp != nil {
		t.Fatal("checkpoint still present after remove")
	}
}

// 过期清理：超过 maxAge 的旧检查点被移除，新鲜的保留。
func TestCleanupCheckpoints(t *testing.T) {
	dir := t.TempDir()
	oldKey := checkpointKey("/s/old.mkv", 1, 1)
	newKey := checkpointKey("/s/new.mkv", 1, 1)
	for _, k := range []string{oldKey, newKey} {
		if err := saveCheckpoint(dir, k, testCheckpoint()); err != nil {
			t.Fatal(err)
		}
	}
	// 把旧检查点的 mtime 拨回 8 天前
	old := checkpointPath(dir, oldKey)
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := touchFile(old, past); err != nil {
		t.Fatal(err)
	}
	cleanupCheckpoints(dir, checkpointMaxAge)
	if cp, _ := loadCheckpoint(dir, oldKey); cp != nil {
		t.Fatal("stale checkpoint must be removed")
	}
	if cp, _ := loadCheckpoint(dir, newKey); cp == nil {
		t.Fatal("fresh checkpoint must be kept")
	}
}

// 空目录下的清理不应出错（首次启动）。
func TestCleanupCheckpointsEmptyDir(t *testing.T) {
	cleanupCheckpoints(t.TempDir(), checkpointMaxAge)
	cleanupCheckpoints("", checkpointMaxAge)
}

// touchFile 设置文件的修改时间（模拟陈旧检查点）。
func touchFile(path string, t time.Time) error {
	return os.Chtimes(path, t, t)
}
