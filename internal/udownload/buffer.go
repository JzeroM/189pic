package udownload

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
)

// ErrClosedPipe is returned when a PipeBuffer is used after Close.
var ErrClosedPipe = errors.New("pipe closed")

// Block is an addressable byte buffer (memory or disk-backed), the unit the
// Downloader writes chunk bytes into. Mirrors pkg/buffer.Block.
type Block interface {
	io.ReaderAt
	io.WriterAt
	Size() int64
}

// memBlock is a heap Block.
type memBlock struct{ buf []byte }

// NewMemBlock allocates a heap Buffer of n bytes.
func NewMemBlock(n int64) Buffer { return &memBlock{buf: make([]byte, n)} }

func (b *memBlock) Size() int64 { return int64(len(b.buf)) }

func (b *memBlock) Reader() io.ReadSeeker { return bytes.NewReader(b.buf) }

func (b *memBlock) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(b.buf)) {
		return 0, io.EOF
	}
	n := copy(p, b.buf[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b *memBlock) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off > int64(len(b.buf)) {
		return 0, io.ErrShortWrite
	}
	n := copy(b.buf[off:], p)
	if n < len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

// PipeBuffer is a single Block with one concurrent reader and one writer; the
// writer feeds data and wakes the reader (upstream pkg/buffer.PipeBuffer). It
// supports Reset to reuse the block for another chunk.
type PipeBuffer struct {
	limit int // expected size
	ctx   context.Context
	offR  int
	offW  int
	rw    sync.Mutex
	ioWg  sync.WaitGroup
	block Block

	readSignal  chan struct{}
	readPending bool
}

// NewPipePipe creates a PipeBuffer over block (1 reader + 1 writer).
func NewPipeBuffer(ctx context.Context, block Block) *PipeBuffer {
	return &PipeBuffer{
		ctx:        ctx,
		limit:      int(block.Size()),
		readSignal: make(chan struct{}, 1),
		block:      block,
	}
}

// Read fills p with data written so far, blocking until more arrives.
func (br *PipeBuffer) Read(p []byte) (int, error) {
	if err := br.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if br.offR >= br.limit {
		return 0, io.EOF
	}
	for {
		br.rw.Lock()
		if br.block == nil {
			br.rw.Unlock()
			return 0, ErrClosedPipe
		}
		if br.offW == br.offR {
			br.readPending = true
			br.rw.Unlock()
			select {
			case <-br.ctx.Done():
				return 0, br.ctx.Err()
			case _, ok := <-br.readSignal:
				if !ok {
					return 0, ErrClosedPipe
				}
				continue
			}
		}
		break
	}
	canRead := br.offW - br.offR
	if canRead < 0 {
		br.rw.Unlock()
		return 0, io.ErrUnexpectedEOF
	}
	off := br.offR
	block := br.block
	br.ioWg.Add(1)
	defer br.ioWg.Done()
	br.rw.Unlock()

	n, err := block.ReadAt(p[:min(len(p), canRead)], int64(off))

	br.rw.Lock()
	br.offR += n
	br.rw.Unlock()

	if n < len(p) && br.offR >= br.limit {
		return n, io.EOF
	}
	return n, err
}

// Write appends data to the block and wakes a pending reader.
func (br *PipeBuffer) Write(p []byte) (int, error) {
	if err := br.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	br.rw.Lock()
	if br.block == nil {
		br.rw.Unlock()
		return 0, ErrClosedPipe
	}
	canWrite := br.limit - br.offW
	if canWrite <= 0 {
		br.rw.Unlock()
		return 0, io.ErrShortWrite
	}
	off := br.offW
	block := br.block
	br.ioWg.Add(1)
	defer br.ioWg.Done()
	br.rw.Unlock()

	n, err := block.WriteAt(p[:min(canWrite, len(p))], int64(off))

	br.rw.Lock()
	br.offW += n
	if br.readPending {
		br.readPending = false
		select {
		case br.readSignal <- struct{}{}:
		default:
		}
	}
	br.rw.Unlock()

	if n < len(p) && err == nil {
		return n, io.ErrShortWrite
	}
	return n, err
}

// Reset rewinds the pipe to reuse the block for another chunk of `limit` bytes.
func (br *PipeBuffer) Reset(limit int) error {
	br.ioWg.Wait()
	br.rw.Lock()
	defer br.rw.Unlock()
	if br.block == nil {
		return ErrClosedPipe
	}
	if int64(limit) > br.block.Size() {
		return io.ErrShortWrite
	}
	br.limit = limit
	br.offR = 0
	br.offW = 0
	return nil
}

// Close shuts the pipe; readers/writers see ErrClosedPipe afterwards.
func (br *PipeBuffer) Close() error {
	br.rw.Lock()
	if br.block != nil {
		br.block = nil
		br.readPending = false
		close(br.readSignal)
	}
	br.rw.Unlock()
	br.ioWg.Wait()
	return nil
}
