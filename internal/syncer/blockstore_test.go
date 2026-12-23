package syncer

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/JzeroM/189pic/internal/umem"
)

// TestBlockStoreMemoryThenDisk: with a budget of two buffers, the third must
// spill to a temp file (upstream hybrid_cache disk fallback) and every buffer
// must round-trip its bytes; Close removes the spill file.
func TestBlockStoreMemoryThenDisk(t *testing.T) {
	umem.SetMinFree(1) // isolate from real free-memory
	const sz = 1024
	dir := t.TempDir()
	s := newBlockStore(2*sz, dir) // budget: 2 buffers in RAM
	defer s.Close()

	var blocks []block
	for i := 0; i < 3; i++ {
		b, err := s.Get(sz)
		if err != nil {
			t.Fatalf("get %d: %v", i, err)
		}
		blocks = append(blocks, b)
	}
	if !s.Spilled() {
		t.Fatal("third buffer beyond budget should spill to disk")
	}

	// Write distinct content and read it back through the streaming reader.
	for i, b := range blocks {
		data := bytes.Repeat([]byte{byte('a' + i)}, sz)
		if _, err := b.WriteAt(data, 0); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	for i, b := range blocks {
		got, err := io.ReadAll(b.Reader())
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		want := bytes.Repeat([]byte{byte('a' + i)}, sz)
		if !bytes.Equal(got, want) {
			t.Fatalf("buffer %d round-trip mismatch", i)
		}
	}
}

// TestBlockStoreReusesSameSize: freed buffers are reused (FreeSectionReader
// semantics), so repeated same-size Gets do not keep allocating.
func TestBlockStoreReusesSameSize(t *testing.T) {
	umem.SetMinFree(1)
	dir := t.TempDir()
	s := newBlockStore(1<<20, dir)
	defer s.Close()

	b1, err := s.Get(512)
	if err != nil {
		t.Fatal(err)
	}
	s.Put(b1)
	b2, err := s.Get(512)
	if err != nil {
		t.Fatal(err)
	}
	if b2.Size() != 512 {
		t.Fatalf("size = %d", b2.Size())
	}
	s.Put(b2)
	if s.Spilled() {
		t.Fatal("small budget reuse must stay in memory")
	}
}

// TestBlockStoreCloseRemovesSpill: the temp file is deleted on Close so a
// transfer never leaves junk behind.
func TestBlockStoreCloseRemovesSpill(t *testing.T) {
	dir := t.TempDir()
	s := newBlockStore(1, dir) // force spill on first Get
	b, err := s.Get(64)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Spilled() {
		t.Fatal("expected spill with 1-byte budget")
	}
	s.Put(b)
	s.Close()
	if s.Spilled() {
		t.Fatal("spill should be cleared on Close")
	}
}

// TestSpillWhenLowRealMemory: even with a huge budget, a low real free-memory
// forces a disk spill (umem.GrowCheck / MemoryGrowCheck) — the OOM guard.
func TestSpillWhenLowRealMemory(t *testing.T) {
	old := umem.Available()
	_ = old
	umem.SetMinFree(1 << 62) // pretend RAM is exhausted
	defer umem.SetMinFree(1)

	dir := t.TempDir()
	s := newBlockStore(1<<30, dir) // huge budget, but RAM is "low"
	defer s.Close()
	b, err := s.Get(128 << 10) // > heapTierMax, so it must consult memory tier → spill
	if err != nil {
		t.Fatal(err)
	}
	if !s.Spilled() {
		t.Fatal("must spill to disk when real memory is low")
	}
	b.WriteAt([]byte("hello"), 0)
	got, _ := io.ReadAll(b.Reader())
	if string(got[:5]) != "hello" {
		t.Fatalf("disk block round-trip failed: %q", got)
	}
	s.Put(b)
}

// TestBlockStoreBudgetNotExceededConcurrently: the budget check + reservation
// must be atomic, otherwise many concurrent Gets all pass the check and blow
// past the memory budget together (peak RAM → OOM).
func TestBlockStoreBudgetNotExceededConcurrently(t *testing.T) {
	umem.SetMinFree(1)
	defer umem.SetMinFree(256 << 20)

	const sz = 10 << 20
	const budget = 3 * sz
	s := newBlockStore(budget, t.TempDir())
	defer s.Close()

	start := make(chan struct{})
	var wg sync.WaitGroup
	blocks := make([]block, 8)
	for i := range blocks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			b, err := s.Get(sz)
			if err != nil {
				t.Errorf("get %d: %v", i, err)
				return
			}
			blocks[i] = b
		}(i)
	}
	close(start)
	wg.Wait()

	if !s.Spilled() {
		t.Fatal("expected spill: only 3 of 8 buffers fit the budget")
	}
	s.mu.Lock()
	used := s.memUsed
	s.mu.Unlock()
	if used > budget {
		t.Fatalf("memUsed = %d exceeds budget %d (concurrent Gets overshot)", used, budget)
	}
}

// TestBlockStoreOnErrorRateLimited: 落盘写失败（磁盘满/只读）原本会被分块重
// 试和断点续传完全吞掉（表现为龟速）；现在按 30 秒限频上抛，一眼可见。
func TestBlockStoreOnErrorRateLimited(t *testing.T) {
	s := newBlockStore(1, t.TempDir()) // 预算 1 字节 → 一切缓冲都落盘
	var calls int32
	s.onError = func(err error) { atomic.AddInt32(&calls, 1) }
	blk, err := s.Get(4096)
	if err != nil {
		t.Fatal(err)
	}
	fb, ok := blk.(*fileBlock)
	if !ok {
		t.Fatalf("block type %T, want a disk-backed fileBlock", blk)
	}
	for i := 0; i < 5; i++ {
		_, _ = fb.WriteAt([]byte("x"), -5) // 负绝对偏移 → WriteAt 必错
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("onError called %d times, want 1 (30s rate limit)", got)
	}
	if _, err := fb.ReadAt(make([]byte, 4), -1); err == nil {
		t.Fatal("negative-offset ReadAt should fail")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("onError still %d after a failed ReadAt, want 1 (rate limited)", got)
	}
	s.Close()
}

// TestBlockStoreMkdirSpillDir: 溢出目录不存在时自动创建（DATA_DIR/spill 首次
// 使用前并不存在）。
func TestBlockStoreMkdirSpillDir(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "nested", "spill")
	s := newBlockStore(1, nested)
	blk, err := s.Get(4096)
	if err != nil {
		t.Fatalf("Get must create the spill dir on demand: %v", err)
	}
	if _, ok := blk.(*fileBlock); !ok {
		t.Fatalf("block type %T, want disk-backed fileBlock", blk)
	}
	if fi, err := os.Stat(nested); err != nil || !fi.IsDir() {
		t.Fatalf("spill dir not created: %v", err)
	}
	s.Close()
}
