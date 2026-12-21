package syncer

import "github.com/JzeroM/189pic/internal/udownload"

// bufferStoreAdapter makes blockStore satisfy udownload.BufferStore so the
// Downloader's chunk buffers share the same memory-first + disk-spill pool as
// the section blocks. This is the fix for the v0.3.0 OOM: chunk buffers no
// longer use raw make([]byte) but come from the budgeted blockStore.
type bufferStoreAdapter struct{ s *blockStore }

func (a bufferStoreAdapter) Get(size int64) (udownload.Buffer, error) {
	b, err := a.s.Get(size)
	if err != nil {
		return nil, err
	}
	return b, nil // block satisfies udownload.Buffer (ReadAt/WriteAt/Size/Reader)
}

func (a bufferStoreAdapter) Put(b udownload.Buffer) {
	if bb, ok := b.(block); ok {
		a.s.Put(bb)
	}
}
