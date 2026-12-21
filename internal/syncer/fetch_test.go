package syncer

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/JzeroM/189pic/internal/quark"
)

// rangeServer serves payload over HTTP range requests, failing the first
// `failFirst` requests to exercise per-chunk retry.
func rangeServer(t *testing.T, payload []byte, failFirst *int64) *httptest.Server {
	var calls atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/data", func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if failFirst != nil && n <= *failFirst {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		rng := r.Header.Get("Range")
		var s, e int64 = 0, int64(len(payload)) - 1
		if rng != "" {
			fmt.Sscanf(rng, "bytes=%d-%d", &s, &e)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[s : e+1])
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestFetchSliceIntoChunked: a slice is split into chunks written at the right
// offsets of the block, and the result equals the source bytes.
func TestFetchSliceIntoChunked(t *testing.T) {
	old := dlPartSize
	dlPartSize = 8 // two 8-byte chunks for a 16-byte slice
	defer func() { dlPartSize = old }()

	payload := []byte("0123456789abcdef")
	srv := rangeServer(t, payload, nil)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	info := quark.DownloadInfo{URL: srv.URL + "/data"}

	blk := &memBlock{buf: make([]byte, len(payload))}
	if err := fetchSliceInto(context.Background(), q, info, 0, blk, 2, nil, nil); err != nil {
		t.Fatalf("fetchSliceInto: %v", err)
	}
	got, _ := blkReadAll(t, blk)
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}
}

// TestFetchSliceIntoRetriesTransient: transient 503s are retried (via the
// Downloader) until the slice fills correctly.
func TestFetchSliceIntoRetriesTransient(t *testing.T) {
	payload := []byte("0123456789abcdef")
	failFirst := int64(2)
	srv := rangeServer(t, payload, &failFirst)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	info := quark.DownloadInfo{URL: srv.URL + "/data"}

	blk := &memBlock{buf: make([]byte, len(payload))}
	if err := fetchSliceInto(context.Background(), q, info, 0, blk, 1, nil, nil); err != nil {
		t.Fatalf("fetchSliceInto should retry through transient errors: %v", err)
	}
	got, _ := blkReadAll(t, blk)
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}
}

func blkReadAll(t *testing.T, b block) ([]byte, error) {
	t.Helper()
	out := make([]byte, b.Size())
	if _, err := b.Reader().Read(out); err != nil {
		return nil, err
	}
	return out, nil
}
