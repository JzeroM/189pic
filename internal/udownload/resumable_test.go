package udownload

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

// shortReader yields its data then a fixed error (a broken stream).
type shortReader struct {
	data []byte
	err  error
	pos  int
}

func (s *shortReader) Read(p []byte) (int, error) {
	if s.pos >= len(s.data) {
		return 0, s.err
	}
	n := copy(p, s.data[s.pos:])
	s.pos += n
	return n, nil
}

// TestResumableReaderResumes: a stream that breaks mid-range is re-opened from
// where it stopped, and the caller still sees the full bytes.
func TestResumableReaderResumes(t *testing.T) {
	payload := []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	fetches := 0
	fetch := func(_ context.Context, start, length int64) (io.ReadCloser, error) {
		fetches++
		data := payload[start : start+length]
		if fetches == 1 {
			// break after half on the first open
			return io.NopCloser(&shortReader{data: data[:len(data)/2], err: io.ErrUnexpectedEOF}), nil
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}

	r, err := NewResumableReader(context.Background(), fetch, 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q want %q", got, payload)
	}
	if fetches < 2 {
		t.Fatalf("expected a resume (>=2 opens), got %d", fetches)
	}
}

// TestResumableReaderClean: an unbroken stream reads through without resume.
func TestResumableReaderClean(t *testing.T) {
	payload := []byte(strings.Repeat("z", 100))
	fetches := 0
	fetch := func(_ context.Context, start, length int64) (io.ReadCloser, error) {
		fetches++
		return io.NopCloser(bytes.NewReader(payload[start : start+length])), nil
	}
	r, err := NewResumableReader(context.Background(), fetch, 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, _ := io.ReadAll(r)
	if !bytes.Equal(got, payload) {
		t.Fatal("clean read mismatch")
	}
	if fetches != 1 {
		t.Fatalf("clean read should open once, got %d", fetches)
	}
}
