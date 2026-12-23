package cas

import (
	"bytes"
	"testing"
)

// 断点续传的核心前提：在分片边界取快照、恢复后继续写入，最终摘要必须与
// 「从头一次算完」逐字节一致（文件 MD5、189 sliceMd5、每片摘要、base64）。
func TestHasherSnapshotRestore(t *testing.T) {
	const sliceSize = 1024
	// 4 整片 + 不满的尾片
	data := make([]byte, 4*sliceSize+333)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}

	// 参照：一次算完
	want := NewHasher(sliceSize)
	if _, err := want.Write(data); err != nil {
		t.Fatal(err)
	}
	wantH := want.Hashes()

	for _, cut := range []int{sliceSize, 2 * sliceSize, 3 * sliceSize, 4 * sliceSize} {
		h := NewHasher(sliceSize)
		if _, err := h.Write(data[:cut]); err != nil {
			t.Fatal(err)
		}
		snap := h.Snapshot()
		if snap == nil {
			t.Fatal("Snapshot returned nil")
		}
		if snap.Written != int64(cut) || snap.Done != cut/sliceSize {
			t.Fatalf("cut %d: snapshot written=%d done=%d", cut, snap.Written, snap.Done)
		}
		// 模拟持久化往返（Trim → JSON 语义：独立副本）
		trimmed := snap.Trim()

		h2 := NewHasher(sliceSize)
		if err := h2.Restore(trimmed); err != nil {
			t.Fatalf("cut %d: restore: %v", cut, err)
		}
		// 继续写剩下的
		if _, err := h2.Write(data[cut:]); err != nil {
			t.Fatal(err)
		}
		got := h2.Hashes()
		if got.MD5 != wantH.MD5 {
			t.Fatalf("cut %d: file md5 %s != %s", cut, got.MD5, wantH.MD5)
		}
		if got.SliceMD5 != wantH.SliceMD5 {
			t.Fatalf("cut %d: slice md5 %s != %s", cut, got.SliceMD5, wantH.SliceMD5)
		}
		if len(got.SliceMD5s) != len(wantH.SliceMD5s) || len(got.SliceB64s) != len(wantH.SliceB64s) {
			t.Fatalf("cut %d: slice counts %d/%d != %d/%d",
				cut, len(got.SliceMD5s), len(got.SliceB64s), len(wantH.SliceMD5s), len(wantH.SliceB64s))
		}
		for i := range wantH.SliceMD5s {
			if got.SliceMD5s[i] != wantH.SliceMD5s[i] {
				t.Fatalf("cut %d: slice %d digest %s != %s", cut, i+1, got.SliceMD5s[i], wantH.SliceMD5s[i])
			}
			if got.SliceB64s[i] != wantH.SliceB64s[i] {
				t.Fatalf("cut %d: slice %d b64 mismatch", cut, i+1)
			}
		}
	}
}

// 快照必须廉价：只记长度、不复制摘要列表（1999 片文件否则会滞留上百 MB）。
func TestHasherSnapshotIsCheap(t *testing.T) {
	const sliceSize = 64
	h := NewHasher(sliceSize)
	for i := 0; i < 200; i++ {
		if _, err := h.Write(bytes.Repeat([]byte{byte(i)}, sliceSize)); err != nil {
			t.Fatal(err)
		}
	}
	var s1 = h.Snapshot()
	if s1.Done != 200 {
		t.Fatalf("done = %d, want 200", s1.Done)
	}
	// 共享底层存储：快照后继续写，旧快照的 Done 保持不变
	if _, err := h.Write(bytes.Repeat([]byte{9}, sliceSize)); err != nil {
		t.Fatal(err)
	}
	if s1.Done != 200 {
		t.Fatalf("snapshot Done mutated by later writes: %d", s1.Done)
	}
	// Trim 之后是独立副本
	trimmed := s1.Trim()
	if len(trimmed.SliceMD5s) != 200 || len(trimmed.SliceB64s) != 200 {
		t.Fatalf("trim sizes = %d/%d, want 200/200", len(trimmed.SliceMD5s), len(trimmed.SliceB64s))
	}
}

// 末片不满时（常规 EOF）必须先 Finalize 再取快照；否则快照停在不完整分片
// 中间，恢复时必须明确拒绝而不是产生错误摘要。
func TestHasherSnapshotMidSliceRejected(t *testing.T) {
	const sliceSize = 100
	h := NewHasher(sliceSize)
	if _, err := h.Write(make([]byte, sliceSize+50)); err != nil { // 第一片满 + 第二片一半
		t.Fatal(err)
	}
	snap := h.Snapshot()
	if err := NewHasher(sliceSize).Restore(snap); err == nil {
		t.Fatal("restoring a mid-slice snapshot must fail")
	}
	// Finalize 把不满片计入摘要后，快照落在「全文件完成」边界上，可恢复
	h.Finalize()
	snap2 := h.Snapshot()
	if snap2.Done != 2 || snap2.Written != sliceSize+50 {
		t.Fatalf("after Finalize: done=%d written=%d, want 2/%d", snap2.Done, snap2.Written, sliceSize+50)
	}
	// 末片已计入摘要，恢复后不应再写数据：摘要应等于直接算完的结果
	h2 := NewHasher(sliceSize)
	if err := h2.Restore(snap2.Trim()); err != nil {
		t.Fatalf("restore after Finalize: %v", err)
	}
	got := h2.Hashes()
	want := NewHasher(sliceSize)
	if _, err := want.Write(make([]byte, sliceSize+50)); err != nil {
		t.Fatal(err)
	}
	if got.MD5 != want.Hashes().MD5 {
		t.Fatalf("md5 after Finalize-restore = %s, want %s", got.MD5, want.Hashes().MD5)
	}
}

// 摘要列表长度不一致的快照视为损坏。
func TestHasherSnapshotCorruptRejected(t *testing.T) {
	const sliceSize = 64
	h := NewHasher(sliceSize)
	if _, err := h.Write(make([]byte, sliceSize*2)); err != nil {
		t.Fatal(err)
	}
	snap := h.Snapshot().Trim()
	snap.SliceB64s = snap.SliceB64s[:1]
	if err := NewHasher(sliceSize).Restore(snap); err == nil {
		t.Fatal("mismatched digest list lengths must be rejected")
	}
}
