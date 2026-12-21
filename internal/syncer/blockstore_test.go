package syncer

import (
	"bytes"
	"io"
	"sync"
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
