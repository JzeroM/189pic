package udownload

import (
	"context"
	"io"
	"testing"
)

// TestPipeBufferRoundTrip: written bytes come back through Read, and Reset
// reuses the block for the next chunk.
func TestPipeBufferRoundTrip(t *testing.T) {
	blk := NewMemBlock(64)
	pb := NewPipeBuffer(context.Background(), blk)

	go func() {
		pb.Write([]byte("hello world"))
	}()
	buf := make([]byte, 64)
	n, err := io.ReadFull(readerOf(pb, 11), buf[:11])
	if err != nil && err != io.ErrUnexpectedEOF {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "hello world" {
		t.Fatalf("got %q", buf[:n])
	}

	// Reset and reuse for a second chunk.
	if err := pb.Reset(5); err != nil {
		t.Fatal(err)
	}
	go func() { pb.Write([]byte("again")) }()
	m, _ := io.ReadFull(readerOf(pb, 5), buf[:5])
	if string(buf[:m]) != "again" {
		t.Fatalf("after reset got %q", buf[:m])
	}
	pb.Close()
}

// readerOf adapts a PipeBuffer to an io.Reader that stops after n bytes (so
// ReadFull terminates instead of blocking for more).
func readerOf(pb *PipeBuffer, n int) io.Reader {
	return &limitReader{pb: pb, left: n}
}

type limitReader struct {
	pb   *PipeBuffer
	left int
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, io.EOF
	}
	if len(p) > l.left {
		p = p[:l.left]
	}
	n, err := l.pb.Read(p)
	l.left -= n
	return n, err
}
