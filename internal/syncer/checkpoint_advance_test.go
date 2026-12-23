package syncer

import (
	"testing"

	"github.com/JzeroM/189pic/internal/cas"
)

// 连续推进回归：每接受一片就更新 cpState.Hasher 并保存，检查点必须记录
// 不断增长的前缀（曾被 Trim 覆盖导致进度永远停在第一片）。
func TestCheckpointPrefixAdvances(t *testing.T) {
	dir := t.TempDir()
	const sliceSize = 1024
	key := checkpointKey("/s/big.mkv", 6*sliceSize, 1)
	h := cas.NewHasher(sliceSize)
	cp := &transferCheckpoint{
		SrcPath:      "/s/big.mkv",
		Size:         6 * sliceSize,
		SrcMtime:     1,
		UploadFileID: "UF9",
		SliceSize:    sliceSize,
	}
	for part := 1; part <= 6; part++ {
		if _, err := h.Write(make([]byte, sliceSize)); err != nil {
			t.Fatal(err)
		}
		cp.Accepted = int64(part)
		cp.Hasher = h.Snapshot()
		if err := saveCheckpoint(dir, key, cp); err != nil {
			t.Fatalf("part %d save: %v", part, err)
		}
		got, err := loadCheckpoint(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		if got.Accepted != int64(part) {
			t.Fatalf("part %d: persisted accepted = %d", part, got.Accepted)
		}
		if got.Hasher == nil || got.Hasher.Done != part {
			t.Fatalf("part %d: persisted digest count = %v", part, got.Hasher)
		}
		if got.Hasher.Written != int64(part)*sliceSize {
			t.Fatalf("part %d: persisted written = %d", part, got.Hasher.Written)
		}
	}
	// 恢复后摘要必须与直算一致
	got, _ := loadCheckpoint(dir, key)
	h2 := cas.NewHasher(sliceSize)
	if err := h2.Restore(got.Hasher); err != nil {
		t.Fatal(err)
	}
	want := cas.NewHasher(sliceSize)
	if _, err := want.Write(make([]byte, 6*sliceSize)); err != nil {
		t.Fatal(err)
	}
	if h2.Hashes().MD5 != want.Hashes().MD5 {
		t.Fatal("restored hasher digest mismatch")
	}
	if h2.Hashes().SliceMD5 != want.Hashes().SliceMD5 {
		t.Fatal("restored slice digest mismatch")
	}
}
