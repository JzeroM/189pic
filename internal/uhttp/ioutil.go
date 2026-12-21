package uhttp

import (
	"io"
)

// bufSize is the copy buffer used by CopyWithBuffer, mirroring upstream
// pkg/utils io helpers.
const bufSize = 32 * 1024

// CopyWithBuffer copies src→dst through a pooled 32 KiB buffer.
func CopyWithBuffer(dst io.Writer, src io.Reader) (int64, error) {
	return io.CopyBuffer(dst, src, make([]byte, bufSize))
}

// CopyWithBufferN copies at most n bytes.
func CopyWithBufferN(dst io.Writer, src io.Reader, n int64) (int64, error) {
	return io.CopyBuffer(dst, io.LimitReader(src, n), make([]byte, bufSize))
}

// readCloser decorates a Reader with a custom Close func (upstream
// utils.NewReadCloser).
type readCloser struct {
	io.Reader
	closeFn func() error
}

func (r *readCloser) Close() error {
	if r.closeFn != nil {
		return r.closeFn()
	}
	return nil
}

// NewReadCloser wraps r with the given close function.
func NewReadCloser(r io.Reader, closeFn func() error) io.ReadCloser {
	return &readCloser{Reader: r, closeFn: closeFn}
}

// limitedReadCloser reads at most n bytes then EOF, and closes the underlying
// reader (upstream readers.NewLimitedReadCloser).
type limitedReadCloser struct {
	rc io.ReadCloser
	r  io.Reader
}

func (l *limitedReadCloser) Read(p []byte) (int, error) { return l.r.Read(p) }

func (l *limitedReadCloser) Close() error {
	if l.rc != nil {
		return l.rc.Close()
	}
	return nil
}

// NewLimitedReadCloser caps rc to n bytes.
func NewLimitedReadCloser(rc io.ReadCloser, n int64) io.ReadCloser {
	return &limitedReadCloser{rc: rc, r: io.LimitReader(rc, n)}
}

// GetRangedHttpReader is upstream net.GetRangedHttpReader: when a server
// ignores Range and returns the whole body (HTTP 200), skip `offset` bytes then
// cap to `length` so the caller still gets the correct slice. This is what
// prevents silent corruption on non-range-supporting endpoints.
func GetRangedHttpReader(rc io.ReadCloser, offset, length int64) (io.ReadCloser, error) {
	if offset > 0 {
		if _, err := CopyWithBufferN(io.Discard, rc, offset); err != nil {
			_ = rc.Close()
			return nil, err
		}
	}
	return NewLimitedReadCloser(rc, length), nil
}
