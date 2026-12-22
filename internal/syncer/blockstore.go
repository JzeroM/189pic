package syncer

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"

	"github.com/JzeroM/189pic/internal/umem"
)

// block is one slice's storage. It is memory-backed while the memory budget
// allows and transparently spills to a temp file once the budget is exceeded,
// mirroring upstream OpenList's hybrid_cache (memory first, disk on overflow).
// Callers only ever see a stream (Reader), so hashing and upload work the same
// whether the bytes live in RAM or on disk — and never copy a whole slice into
// the heap just to hash/ship it.
type block interface {
	Size() int64
	WriteAt(p []byte, off int64) (int, error)
	ReadAt(p []byte, off int64) (int, error)
	// Reader returns a fresh reader positioned at 0, for hashing then upload.
	Reader() io.ReadSeeker
}

// memBlock is a mmap/heap-backed slice buffer (guarded on unix via umem).
type memBlock struct {
	buf  []byte
	free func()
}

func (b *memBlock) Size() int64 { return int64(len(b.buf)) }

func (b *memBlock) WriteAt(p []byte, off int64) (int, error) {
	return copy(b.buf[off:], p), nil
}

func (b *memBlock) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(b.buf)) {
		return 0, io.EOF
	}
	return copy(p, b.buf[off:]), nil
}

func (b *memBlock) Reader() io.ReadSeeker { return bytes.NewReader(b.buf) }

// fileBlock is a region of a shared spill file (the disk fallback).
type fileBlock struct {
	f      *os.File
	off, n int64
}

func (b *fileBlock) Size() int64 { return b.n }

func (b *fileBlock) WriteAt(p []byte, off int64) (int, error) {
	return b.f.WriteAt(p, b.off+off)
}

func (b *fileBlock) ReadAt(p []byte, off int64) (int, error) {
	return b.f.ReadAt(p, b.off+off)
}

func (b *fileBlock) Reader() io.ReadSeeker {
	return io.NewSectionReader(b.f, b.off, b.n)
}

// blockStore hands out slice buffers, keeping them in memory up to a byte
// budget and spilling the rest to a single temp file (upstream hybrid_cache
// strategy). Freed buffers are reused (like FreeSectionReader), so the number
// of distinct allocations settles at the peak in-flight count and RAM stays
// capped at the budget no matter how deep the pipeline is.
type blockStore struct {
	mu        sync.Mutex
	free      []block
	frees     []func() // mmap free funcs, called on Close
	memBudget int64
	memUsed   int64
	spill     *os.File
	spillOff  int64
	tmpDir    string
}

// newBlockStore creates a store with a memory budget (bytes) and a directory
// for the spill file. A non-positive budget falls back to defaultMemBudget.
func newBlockStore(memBudget int64, tmpDir string) *blockStore {
	if memBudget <= 0 {
		memBudget = defaultMemBudget
	}
	return &blockStore{memBudget: memBudget, tmpDir: tmpDir}
}

// heapTierMax: buffers at or below this use the Go heap (upstream BufferStore
// tier for small data); larger ones use mmap (GuardedMemory), and anything over
// budget spills to disk (FileStore).
const heapTierMax = 64 << 10

// Get returns a buffer of exactly size bytes, reusing a freed block when one of
// the same size is available, else allocating from the tiered store.
func (s *blockStore) Get(size int64) (block, error) {
	s.mu.Lock()
	for i, b := range s.free {
		if b.Size() == size {
			s.free = append(s.free[:i], s.free[i+1:]...)
			s.mu.Unlock()
			return b, nil
		}
	}
	// Reserve budget atomically while still holding the lock: otherwise several
	// concurrent Gets all pass the check and overshoot the budget together.
	reserved := false
	if s.memUsed+size <= s.memBudget {
		s.memUsed += size
		reserved = true
	}
	s.mu.Unlock()

	if reserved {
		if size <= heapTierMax {
			return &memBlock{buf: make([]byte, size)}, nil // no mmap free func
		}
		buf, freeFn, err := umem.Alloc(size)
		if err == nil {
			s.mu.Lock()
			s.frees = append(s.frees, freeFn)
			s.mu.Unlock()
			return &memBlock{buf: buf, free: freeFn}, nil
		}
		// Allocation failed: release the reservation before spilling to disk.
		s.mu.Lock()
		s.memUsed -= size
		s.mu.Unlock()
		if !errors.Is(err, umem.ErrNotEnoughMemory) {
			return nil, err
		}
		// ErrNotEnoughMemory → spill below (adaptive memory).
	}

	// Overflow → disk (hybrid_cache strategy 3: initFileCache fallback).
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spill == nil {
		f, err := os.CreateTemp(s.tmpDir, "q2t-spill-*.bin")
		if err != nil {
			return nil, err
		}
		s.spill = f
	}
	off := s.spillOff
	s.spillOff += size
	return &fileBlock{f: s.spill, off: off, n: size}, nil
}

// Put returns a buffer to the reuse pool.
func (s *blockStore) Put(b block) {
	if b == nil {
		return
	}
	s.mu.Lock()
	s.free = append(s.free, b)
	s.mu.Unlock()
}

// Spilled reports whether the store has spilled any buffer to disk (for tests
// and diagnostics).
func (s *blockStore) Spilled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spill != nil
}

// Close removes the spill file (if any) and releases mmap regions. Buffers
// become invalid afterwards.
func (s *blockStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.free = nil
	for _, f := range s.frees {
		if f != nil {
			f()
		}
	}
	s.frees = nil
	if s.spill != nil {
		name := s.spill.Name()
		_ = s.spill.Close()
		_ = os.Remove(name)
		s.spill = nil
	}
}
