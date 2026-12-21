package udownload

import "io"

// Buffer is a chunk buffer handed out by a BufferStore. It mirrors upstream
// OpenList's hybrid_cache Block: addressable, reusable, memory-first with disk
// spill. The Downloader writes chunk bytes into it and reads them back through
// Reader — it never allocates raw []byte for a chunk (that was the OOM cause).
type Buffer interface {
	io.ReaderAt
	WriteAt(p []byte, off int64) (int, error)
	Size() int64
	// Reader returns a fresh reader positioned at 0 (io.ReadSeeker).
	Reader() io.ReadSeeker
}

// BufferStore hands out reusable chunk buffers (upstream hcache.HybridCache):
// memory-first with disk spill, so the Downloader's buffers obey a memory
// budget instead of unbounded heap. A nil store means "use plain heap blocks"
// (for lightweight callers/tests).
type BufferStore interface {
	Get(size int64) (Buffer, error)
	Put(b Buffer)
}

// heapBufferStore is the default BufferStore for callers without a budget:
// plain heap blocks (upstream BufferStore tier).
type heapBufferStore struct{}

func (heapBufferStore) Get(size int64) (Buffer, error) { return NewMemBlock(size), nil }
func (heapBufferStore) Put(Buffer)                     {}

func defaultBufferStore() BufferStore { return heapBufferStore{} }
