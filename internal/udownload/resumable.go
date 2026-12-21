package udownload

import (
	"context"
	"fmt"
	"io"
)

// maxResumeAttempts bounds how many times a resumed read re-opens the stream.
const maxResumeAttempts = 5

// ResumableReader reads a byte range sequentially and, if the underlying
// stream breaks mid-read, transparently re-fetches from where it left off
// (upstream stream.ResumableReader). This is the sequential-reader primitive
// that sits atop a FetchFunc for whole-stream consumers.
type ResumableReader struct {
	ctx   context.Context
	fetch FetchFunc
	off   int64 // absolute next byte to read
	end   int64 // absolute exclusive
	rc    io.ReadCloser
	err   error
}

// NewResumableReader opens [start, start+length) as a resumable stream.
func NewResumableReader(ctx context.Context, fetch FetchFunc, start, length int64) (*ResumableReader, error) {
	r := &ResumableReader{ctx: ctx, fetch: fetch, off: start, end: start + length}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *ResumableReader) open() error {
	rc, err := r.fetch(r.ctx, r.off, r.end-r.off)
	if err != nil {
		return err
	}
	r.rc = rc
	return nil
}

// Read fills p, resuming from r.off if the stream drops.
func (r *ResumableReader) Read(p []byte) (int, error) {
	for attempt := 0; ; attempt++ {
		if r.err != nil {
			return 0, r.err
		}
		if r.off >= r.end {
			return 0, io.EOF
		}
		n, err := r.rc.Read(p)
		if n > 0 {
			r.off += int64(n)
		}
		if err == nil || (err == io.EOF && r.off >= r.end) {
			return n, nil
		}
		if err == io.EOF {
			// stream ended early: resume from r.off
			err = io.ErrUnexpectedEOF
		}
		if r.ctx.Err() != nil {
			r.err = r.ctx.Err()
			return n, r.err
		}
		_ = r.rc.Close()
		if attempt >= maxResumeAttempts {
			r.err = fmt.Errorf("续读 %d 次后仍失败: %w", maxResumeAttempts, err)
			return n, r.err
		}
		if oerr := r.open(); oerr != nil {
			r.err = fmt.Errorf("续读失败: %w", oerr)
			return n, r.err
		}
	}
}

// Close releases the underlying stream.
func (r *ResumableReader) Close() error {
	if r.rc != nil {
		return r.rc.Close()
	}
	return nil
}
