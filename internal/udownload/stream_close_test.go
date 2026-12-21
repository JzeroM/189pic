package udownload

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// inflightStore counts Get minus Put so a test can assert every buffer is
// returned before Download's reader Close returns (no buffer outlives Close).
type inflightStore struct {
	gets atomic.Int64
	puts atomic.Int64
}

func (s *inflightStore) Get(size int64) (Buffer, error) {
	s.gets.Add(1)
	return NewMemBlock(size), nil
}

func (s *inflightStore) Put(Buffer) { s.puts.Add(1) }

// blockingBody blocks in Read until release even after its context is
// cancelled, modelling a real HTTP transport that has not yet noticed the
// cancellation. The download worker is therefore still writing into its buffer
// when Close is invoked.
type blockingBody struct {
	payload []byte
	off     int
	release chan struct{}
}

func (b *blockingBody) Read(p []byte) (int, error) {
	<-b.release
	if b.off >= len(b.payload) {
		return 0, io.EOF
	}
	n := copy(p, b.payload[b.off:])
	b.off += n
	return n, nil
}

func (b *blockingBody) Close() error { return nil }

// TestDownloadCloseWaitsForWorkers is the regression test for the "program
// restart" SIGSEGV: the caller frees the mmap-backed buffer store right after
// the reader's Close, so Close MUST wait until the download workers have
// stopped touching their buffers.
func TestDownloadCloseWaitsForWorkers(t *testing.T) {
	payload := make([]byte, 3*1024)
	for i := range payload {
		payload[i] = byte(i)
	}
	store := &inflightStore{}
	release := make(chan struct{})
	started := make(chan struct{})
	var startOnce sync.Once

	fetch := func(_ context.Context, _, _ int64) (io.ReadCloser, error) {
		startOnce.Do(func() { close(started) })
		return &blockingBody{payload: payload, release: release}, nil
	}

	d := New(Config{Concurrency: 1, PartSize: 1024, Buffers: store, Fetch: fetch})
	rc, err := d.Download(context.Background(), 0, int64(len(payload)))
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch never started")
	}

	closed := make(chan struct{})
	go func() {
		_ = rc.Close()
		close(closed)
	}()

	// While the worker is still blocked inside Read, Close must not return.
	select {
	case <-closed:
		t.Fatal("Close returned before the download worker exited: buffer could be freed under it (SIGSEGV)")
	case <-time.After(400 * time.Millisecond):
	}

	close(release) // let the worker unwind

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the worker was released")
	}

	if gets, puts := store.gets.Load(), store.puts.Load(); gets != puts {
		t.Fatalf("buffers still checked out after Close: gets=%d puts=%d", gets, puts)
	}
}
