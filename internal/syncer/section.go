package syncer

import (
	"io"
)

// blockWriter lets io.CopyN fill a block sequentially (WriteAt at a moving
// offset), so a slice can be pulled straight from the whole-file stream into a
// reusable block without an extra full-slice heap copy.
type blockWriter struct {
	blk block
	off int64
}

func (w *blockWriter) Write(p []byte) (int, error) {
	n, err := w.blk.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

// streamSectionReader slices a whole-file sequential stream into reusable
// blocks, one slice at a time — upstream stream.StreamSectionReader (sequential
// GetSection + FreeSectionReader block reuse). Reads are strictly in order; the
// block is returned to the store via Put after hashing/upload.
type streamSectionReader struct {
	stream io.Reader
	store  *blockStore
}

// newStreamSectionReader wraps a whole-file stream for ordered slicing.
func newStreamSectionReader(stream io.Reader, store *blockStore) *streamSectionReader {
	return &streamSectionReader{stream: stream, store: store}
}

// Next returns a block filled with the next `size` bytes of the stream. The
// caller must store.Put(block) when done (mirrors FreeSectionReader).
func (s *streamSectionReader) Next(size int64) (block, error) {
	blk, err := s.store.Get(size)
	if err != nil {
		return nil, err
	}
	w := &blockWriter{blk: blk}
	if _, err := io.CopyN(w, s.stream, size); err != nil {
		s.store.Put(blk)
		return nil, err
	}
	return blk, nil
}
