package syncer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
)

func TestReadConcurrencyConfig(t *testing.T) {
	t.Setenv("Q2T_READ_CONCURRENCY", "")
	if got := readConcurrency(0); got != 3 {
		t.Fatalf("default read concurrency = %d, want 3", got)
	}
	if got := readConcurrency(1); got != 1 {
		t.Fatalf("preferred = %d", got)
	}
	t.Setenv("Q2T_READ_CONCURRENCY", "99")
	if got := readConcurrency(0); got != 16 {
		t.Fatalf("clamp = %d", got)
	}
	t.Setenv("Q2T_READ_CONCURRENCY", "5")
	if got := readConcurrency(2); got != 5 {
		t.Fatal("env must beat preferred")
	}
}

func TestUploadFetchBatchConfig(t *testing.T) {
	t.Setenv("Q2T_UPLOAD_FETCH_BATCH", "")
	if got := uploadFetchBatch(); got != 2 {
		t.Fatalf("default batch = %d, want 2 (small batch = upload starts early)", got)
	}
	t.Setenv("Q2T_UPLOAD_FETCH_BATCH", "8")
	if got := uploadFetchBatch(); got != 8 {
		t.Fatalf("batch = %d", got)
	}
	t.Setenv("Q2T_UPLOAD_FETCH_BATCH", "999")
	if got := uploadFetchBatch(); got != 16 {
		t.Fatalf("clamp = %d", got)
	}
}

// TestHybridMatchesSequentialHash: the hybrid channel must produce exactly the
// same digests as a sequential hash (and therefore the same CAS payload).
func TestHybridMatchesSequentialHash(t *testing.T) {
	payload := make([]byte, 3*1024*1024+777)
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}
	const sliceSize = int64(1024 * 1024)

	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "hybrid"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "h.mkv", Size: int64(len(payload))}}

	res, err := e.streamTransferHybrid(context.Background(), ar, q, c, f, "-11", sliceSize, 3, 3, nil)
	if err != nil {
		t.Fatalf("hybrid: %v", err)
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
	if ar.Snapshot().Channel == "" {
		t.Fatal("channel should be reported in the snapshot")
	}
}

// TestHybridUploadStartsEarly: with slow reads, the first slice must reach the
// upload side as soon as it is complete — not after a large batch threshold.
func TestHybridUploadStartsEarly(t *testing.T) {
	const sliceSize = 256 * 1024
	payload := make([]byte, 4*sliceSize)
	for i := range payload {
		payload[i] = byte(i)
	}

	var (
		mu         sync.Mutex
		firstPutAt time.Time
		putBytes   int64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/file/download"):
			fmt.Fprintf(w, `{"status":200,"code":0,"data":[{"download_url":"http://%s/data"}]}`, r.Host)
		case r.URL.Path == "/data":
			// Serve slowly: ~40 KiB per 100ms per connection.
			rng := r.Header.Get("Range")
			var s, e int64
			if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &s, &e); err != nil {
				s, e = 0, int64(len(payload))-1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			const chunk = 16 * 1024
			for off := s; off <= e; off += chunk {
				end := off + chunk
				if end > e+1 {
					end = e + 1
				}
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				time.Sleep(20 * time.Millisecond)
			}
		case strings.HasSuffix(r.URL.Path, "/initMultiUpload"):
			var got int64
			for _, kv := range strings.Split(decodeParamsText(r.URL.Query().Get("params")), "&") {
				if strings.HasPrefix(kv, "sliceSize=") {
					fmt.Sscanf(strings.TrimPrefix(kv, "sliceSize="), "%d", &got)
				}
			}
			if got != sliceSize {
				fmt.Fprint(w, `{"code":"InvalidPartSize","msg":"invalid part Size"}`)
				return
			}
			fmt.Fprint(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":0}}`)
		case strings.HasSuffix(r.URL.Path, "/getMultiUploadUrls"):
			parts := decryptParts(r.URL.Query().Get("params"))
			fmt.Fprint(w, `{"code":"","uploadUrls":{`)
			for i, pn := range parts {
				if i > 0 {
					fmt.Fprint(w, ",")
				}
				fmt.Fprintf(w, `"partNumber_%d":{"requestURL":"http://%s/put","requestHeader":"x=1"}`, pn, r.Host)
			}
			fmt.Fprint(w, `}}`)
		case r.URL.Path == "/put":
			n := int64(0)
			buf := make([]byte, 4096)
			for {
				k, err := r.Body.Read(buf)
				n += int64(k)
				if err != nil {
					break
				}
			}
			mu.Lock()
			if firstPutAt.IsZero() {
				firstPutAt = time.Now()
			}
			putBytes += n
			mu.Unlock()
		case strings.HasSuffix(r.URL.Path, "/commitMultiUploadFile"):
			fmt.Fprint(w, `{"file":{"userFileId":"F1","fileName":"h.mkv","fileSize":1048576,"fileMd5":"M","createDate":"2024-01-02 15:04:05"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "h.mkv", Size: int64(len(payload))}}

	begin := time.Now()
	res, err := e.streamTransferHybrid(context.Background(), &ActiveRun{JobName: "h"}, q, c, f, "-11", sliceSize, 2, 2, nil)
	if err != nil {
		t.Fatalf("hybrid: %v", err)
	}
	total := time.Since(begin)

	mu.Lock()
	first := firstPutAt
	up := putBytes
	mu.Unlock()

	if up != int64(len(payload)) {
		t.Fatalf("uploaded %d bytes, want %d", up, len(payload))
	}
	if first.IsZero() {
		t.Fatal("no put observed")
	}
	// With 4 slow slices, the first upload must start well before the whole
	// file finished downloading/uploading.
	if first.Sub(begin) > total*3/4 {
		t.Fatalf("upload started at %s of %s — batching is stalling the pipeline",
			first.Sub(begin), total)
	}
	if res.Hashes.MD5 == "" {
		t.Fatal("missing hash")
	}
}

// TestHybridWindowBackpressure: the memory window must cap how many slices
// are downloaded-but-not-yet-uploaded. With window=2 and blocked PUTs, only
// two slice fetches may start; releasing the PUTs lets the rest flow through.
func TestHybridWindowBackpressure(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "2")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 8*sliceSize) // 8 slices
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	fx.putGate = gate
	fx.putStarted = started

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "b.mkv", Size: int64(len(payload))}}

	type result struct {
		res *streamResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := e.streamTransferHybrid(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 3, nil)
		done <- result{res, err}
	}()

	// Wait until two PUTs are blocked holding both window tokens.
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for PUT %d to start", i+1)
		}
	}
	// A third fetch would exceed the window since neither PUT has finished.
	time.Sleep(250 * time.Millisecond)
	if got := fx.dataStarts.Load(); got > 2 {
		t.Fatalf("window=2 but %d slice downloads started while uploads were blocked", got)
	}
	select {
	case <-started:
		t.Fatal("a third PUT started while both window slots were held")
	default:
	}

	close(gate)
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("transfer: %v", r.err)
		}
		if r.res == nil || r.res.UploadedID == "" {
			t.Fatal("missing upload result")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not finish after releasing PUTs")
	}

	fx.mu.Lock()
	total, parts, commits := 0, len(fx.putParts), fx.commits
	for _, n := range fx.putParts {
		total += n
	}
	fx.mu.Unlock()
	if parts != 8 || total != len(payload) || commits != 1 {
		t.Fatalf("parts=%d bytes=%d commits=%d, want 8/%d/1", parts, total, commits, len(payload))
	}
	if got := fx.dataStarts.Load(); got != 8 {
		t.Fatalf("slice downloads = %d, want 8", got)
	}
}

// TestHybridWindowReleasedOnUploadError: a failed PUT must tear the transfer
// down promptly (window=1 would otherwise leak its only token).
func TestHybridWindowReleasedOnUploadError(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(32 * 1024)
	payload := make([]byte, 4*sliceSize)
	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	fx.failPut = true

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "e.mkv", Size: int64(len(payload))}}

	done := make(chan error, 1)
	go func() {
		_, err := e.streamTransferHybrid(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 3, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "上传分片") {
			t.Fatalf("err = %v, want upload failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transfer hung after PUT failure")
	}
}
