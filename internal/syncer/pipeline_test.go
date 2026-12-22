package syncer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
)

func newPipelineFixture(t *testing.T, payload []byte, sliceSize int64, rapid bool) (*streamFixture, *Engine, *ActiveRun, *quark.Client, *cloud189.Client, sourceFile) {
	t.Helper()
	fx, srv := newStreamFixture(t, payload, rapid)
	fx.acceptSlice = sliceSize
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "movie.mkv", Size: int64(len(payload))}}
	return fx, e, ar, q, c, f
}

// TestOrderedMatchesSequentialHash: the ordered pipeline must produce exactly
// the same digests as a plain sequential hash (and therefore the same CAS).
func TestOrderedMatchesSequentialHash(t *testing.T) {
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 3*sliceSize+777) // 3 slices + tail
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)

	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 3, 3, nil, nil)
	if err != nil {
		t.Fatalf("ordered: %v", err)
	}
	h := cas.NewHasher(sliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	want := h.Hashes()
	if res.Hashes.MD5 != want.MD5 || res.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatalf("digest mismatch: %s/%s vs %s/%s",
			res.Hashes.MD5, res.Hashes.SliceMD5, want.MD5, want.SliceMD5)
	}
	if len(res.Hashes.SliceMD5s) != len(want.SliceMD5s) {
		t.Fatalf("slice count %d != %d", len(res.Hashes.SliceMD5s), len(want.SliceMD5s))
	}

	fx.mu.Lock()
	total, parts, commits := 0, len(fx.putParts), fx.commits
	for _, n := range fx.putParts {
		total += n
	}
	fx.mu.Unlock()
	if total != len(payload) || commits != 1 {
		t.Fatalf("uploaded %d bytes in %d parts, commits=%d, want %d bytes", total, parts, commits, len(payload))
	}
}

// TestPipelineWindowBackpressure: the prefetch window caps how many slices are
// downloaded-but-not-uploaded. With window=2 and blocked PUTs, only two slice
// fetches may start; releasing the PUTs lets the rest flow through.
func TestPipelineWindowBackpressure(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "2")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 8*sliceSize)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	fx.putGate = gate
	fx.putStarted = started

	done := make(chan error, 1)
	go func() {
		// readN=1 → one chunk per slice, so dataStarts counts slices directly
		// (window backpressure is about in-flight slices, not chunks).
		_, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 1, nil, nil)
		done <- err
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for PUT %d", i+1)
		}
	}
	time.Sleep(250 * time.Millisecond)
	if got := fx.dataStarts.Load(); got > 2 {
		t.Fatalf("window=2 but %d slice downloads started while uploads blocked", got)
	}
	select {
	case <-started:
		t.Fatal("a third PUT started while both window slots were held")
	default:
	}

	close(gate)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("transfer: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("transfer did not finish after releasing PUTs")
	}

	fx.mu.Lock()
	total, parts := 0, len(fx.putParts)
	for _, n := range fx.putParts {
		total += n
	}
	fx.mu.Unlock()
	if parts != 8 || total != len(payload) {
		t.Fatalf("parts=%d bytes=%d, want 8/%d", parts, total, len(payload))
	}
}

// TestPipelineUploadErrorReleases: a failed PUT tears the transfer down with a
// clear error and does not hang or leak buffers.
func TestPipelineUploadErrorReleases(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 2*sliceSize)
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)
	fx.failPut = true

	done := make(chan error, 1)
	go func() {
		_, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 3, nil, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "上传分片") {
			t.Fatalf("err = %v, want upload failure", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("transfer hung after PUT failure")
	}
}

// TestPipelineSpillsToDiskUnderTinyBudget: with a memory budget smaller than a
// slice, buffers live on the spill file yet hashing/upload still produce the
// exact sequential digests — proving the disk fallback is byte-transparent.
func TestPipelineSpillsToDiskUnderTinyBudget(t *testing.T) {
	t.Setenv("Q2T_MEM_BUDGET_MB", "1") // 1 MiB < 2 MiB slice → spill
	t.Setenv("Q2T_TEMP_DIR", t.TempDir())
	const sliceSize = int64(2 * 1024 * 1024)
	payload := make([]byte, 4*sliceSize)
	for i := range payload {
		payload[i] = byte(i*17 + 3)
	}
	_, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)

	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 2, nil, nil)
	if err != nil {
		t.Fatalf("spilled transfer: %v", err)
	}
	h := cas.NewHasher(sliceSize)
	h.Write(payload)
	want := h.Hashes()
	if res.Hashes.MD5 != want.MD5 || res.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatalf("disk-spill digest mismatch: %s/%s vs %s/%s",
			res.Hashes.MD5, res.Hashes.SliceMD5, want.MD5, want.SliceMD5)
	}
}

// TestStreamTransferRapidSkipsUpload: on 秒传 no part is sent but the commit
// still happens (CAS generation depends on it).
func TestStreamTransferRapidSkipsUpload(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 4*sliceSize)
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, true)

	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 3, nil, nil)
	if err != nil {
		t.Fatalf("rapid stream: %v", err)
	}
	if !res.Rapid {
		t.Fatal("expected rapid")
	}
	fx.mu.Lock()
	puts, commits := len(fx.putParts), fx.commits
	fx.mu.Unlock()
	if puts != 0 {
		t.Fatalf("rapid must not upload parts, got %d", puts)
	}
	if commits != 1 {
		t.Fatalf("rapid must still commit, commits=%d", commits)
	}
}

// TestStallGuardToleratesUploadBackpressure: with a slow upload link the
// downloader legitimately pauses once the prefetch window is full (healthy
// backpressure). The stall guard must treat upload progress as liveness and NOT
// abort/restart the transfer — the old "download-only Touch" misfired here,
// causing a restart loop and (with mmap buffers) a program crash.
func TestStallGuardToleratesUploadBackpressure(t *testing.T) {
	t.Setenv("Q2T_STALL_TIMEOUT", "2")
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 4*sliceSize)
	for i := range payload {
		payload[i] = byte(i*7 + 1)
	}
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)
	// Each 64 KiB part takes ~3.2 s (> the 2 s stall timeout) to upload, so
	// without upload-aware liveness the guard would fire mid-part.
	fx.putBodyDelay = 200 * time.Millisecond

	done := make(chan error, 1)
	go func() {
		_, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, nil, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("transfer aborted on healthy backpressure (stall guard misfired): %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("transfer timed out")
	}
	fx.mu.Lock()
	parts := len(fx.putParts)
	fx.mu.Unlock()
	if parts != 4 {
		t.Fatalf("uploaded parts = %d, want 4", parts)
	}
}
