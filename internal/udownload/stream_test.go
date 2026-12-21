package udownload

import (
	"bytes"
	"context"
	"io"
	"testing"
)

// TestDownloadStreamAssembles: many chunks fetched out of order still come out
// of the reader as the exact source bytes, in order.
func TestDownloadStreamAssembles(t *testing.T) {
	payload := make([]byte, 50*1024)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	d := New(Config{
		Concurrency: 3,
		PartSize:    1024, // 50 chunks → heavy out-of-order assembly
		Fetch:       fetchFrom(payload, nil, 0),
	})
	rc, err := d.Download(context.Background(), 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("stream assembly corrupted: %d bytes, mismatch", len(got))
	}
}

// TestDownloadStreamSingleChunk: a small range degenerates to one chunk.
func TestDownloadStreamSingleChunk(t *testing.T) {
	payload := []byte("tiny")
	d := New(Config{Concurrency: 4, PartSize: 1024, Fetch: fetchFrom(payload, nil, 0)})
	rc, err := d.Download(context.Background(), 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q", got)
	}
}

// TestDownloadStreamError: a permanent fetch failure surfaces through the
// reader instead of hanging.
func TestDownloadStreamError(t *testing.T) {
	payload := make([]byte, 8*1024)
	d := New(Config{Concurrency: 2, PartSize: 1024, Fetch: fetchFrom(payload, nil, 404)})
	rc, err := d.Download(context.Background(), 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, rerr := io.ReadAll(rc); rerr == nil {
		t.Fatal("expected the stream to surface the fetch error")
	}
}

// TestDownloadStreamRetriesTransient: transient failures are retried per chunk
// and the stream still completes with correct bytes.
func TestDownloadStreamRetriesTransient(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuv")
	failFirst := int64(3)
	d := New(Config{Concurrency: 1, PartSize: 8, Fetch: fetchFrom(payload, &failFirst, 0)})
	rc, err := d.Download(context.Background(), 0, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("stream should retry through transient errors: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q", got)
	}
}
