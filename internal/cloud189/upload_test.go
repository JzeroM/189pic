package cloud189

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/JzeroM/189pic/internal/cas"
)

// fakeUploadServer simulates the 189 multipart upload endpoints.
type fakeUploadServer struct {
	mu          sync.Mutex
	puts        int
	putLengths  []int64
	putBytes    int64
	progress    []int64
	commitCalls int
	rapid       bool
}

func newUploadFixture(t *testing.T) (*Client, *fakeUploadServer, string) {
	t.Helper()
	fake := &fakeUploadServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/person/initMultiUpload", func(w http.ResponseWriter, r *http.Request) {
		exists := 0
		if fake.rapid {
			exists = 1
		}
		fmt.Fprintf(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":%d}}`, exists)
	})
	mux.HandleFunc("/person/getMultiUploadUrls", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":"","uploadUrls":{"partNumber_1":{"requestURL":"`+serverURL(r)+`/put","requestHeader":"x-a=1"}}}`)
	})
	mux.HandleFunc("/put", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fake.mu.Lock()
		fake.puts++
		fake.putBytes += n
		fake.putLengths = append(fake.putLengths, r.ContentLength)
		fake.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/person/commitMultiUploadFile", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.commitCalls++
		fake.mu.Unlock()
		fmt.Fprint(w, `{"file":{"userFileId":"F1","fileName":"t.bin","fileSize":196608,"fileMd5":"M","createDate":"2024-01-02 15:04:05"}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{})
	c.webBase = srv.URL
	c.authBase = srv.URL
	c.apiBase = srv.URL
	c.uploadBase = srv.URL
	c.token = &Token{SessionKey: "S", SessionSecret: "0123456789abcdef", AccessToken: "A", RefreshToken: "R"}
	return c, fake, srv.URL
}

func serverURL(r *http.Request) string {
	return "http://" + r.Host
}

// TestUploadProgressBytes: progress is reported byte level, monotonic, and
// ends at the full size; parts carry an exact Content-Length.
func TestUploadProgressBytes(t *testing.T) {
	c, fake, _ := newUploadFixture(t)
	payload := make([]byte, 3*64*1024)
	for i := range payload {
		payload[i] = byte(i)
	}

	var mu sync.Mutex
	var progress []int64
	entry, err := c.Upload(context.Background(), UploadOptions{
		ParentID:  "-11",
		Name:      "t.bin",
		Size:      int64(len(payload)),
		SliceSize: 64 * 1024,
		MD5:       "AA",
		SliceMD5:  "BB",
		SliceB64s: []string{"AQ==", "Ag==", "Aw=="},
		Source:    bytes.NewReader(payload),
		Threads:   2,
		Overwrite: true,
		Progress: func(done int64) {
			mu.Lock()
			progress = append(progress, done)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if entry == nil || entry.ID != "F1" || entry.Name != "t.bin" {
		t.Fatalf("entry = %+v", entry)
	}

	fake.mu.Lock()
	puts, lens, sent, commits := fake.puts, append([]int64(nil), fake.putLengths...), fake.putBytes, fake.commitCalls
	fake.mu.Unlock()
	if puts != 3 || sent != int64(len(payload)) {
		t.Fatalf("puts=%d bytes=%d", puts, sent)
	}
	for i, l := range lens {
		if l != 64*1024 {
			t.Fatalf("put %d ContentLength=%d, want 65536", i, l)
		}
	}
	if commits != 1 {
		t.Fatalf("commits=%d", commits)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(progress) == 0 {
		t.Fatal("no progress reported")
	}
	for i := 1; i < len(progress); i++ {
		if progress[i] < progress[i-1] {
			t.Fatalf("progress not monotonic: %v", progress)
		}
	}
	if last := progress[len(progress)-1]; last != int64(len(payload)) {
		t.Fatalf("final progress = %d, want %d", last, len(payload))
	}
}

// TestUploadSingleSliceSmallFile: the .cas file itself is tiny (one slice);
// its upload must succeed with the digest list produced by cas.Hasher —
// this is the regression test for "生成 CAS 失败: 分片摘要数量不匹配: 0 != 1".
func TestUploadSingleSliceSmallFile(t *testing.T) {
	c, fake, _ := newUploadFixture(t)
	payload := []byte("base64(JSON cas payload) very small")
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	hashes := h.Hashes()

	entry, err := c.Upload(context.Background(), UploadOptions{
		ParentID:  "-11",
		Name:      "x.mkv.cas",
		Size:      int64(len(payload)),
		SliceSize: cas.DefaultSliceSize,
		MD5:       hashes.MD5,
		SliceMD5:  hashes.SliceMD5,
		SliceB64s: hashes.SliceB64s,
		Source:    bytes.NewReader(payload),
		Threads:   1,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("small-file upload failed: %v", err)
	}
	if entry == nil {
		t.Fatal("no entry")
	}
	fake.mu.Lock()
	puts, sent := fake.puts, fake.putBytes
	fake.mu.Unlock()
	if puts != 1 || sent != int64(len(payload)) {
		t.Fatalf("puts=%d bytes=%d", puts, sent)
	}
}

// TestUploadRapidProgress: a rapid (秒传) hit reports full progress without
// sending any part.
func TestUploadRapidProgress(t *testing.T) {
	c, fake, _ := newUploadFixture(t)
	fake.rapid = true
	var mu sync.Mutex
	var progress []int64
	_, err := c.Upload(context.Background(), UploadOptions{
		ParentID:  "-11",
		Name:      "t.bin",
		Size:      196608,
		SliceSize: 64 * 1024,
		MD5:       "AA",
		SliceMD5:  "BB",
		SliceB64s: []string{"AQ==", "Ag==", "Aw=="},
		Source:    bytes.NewReader(make([]byte, 196608)),
		Threads:   2,
		Progress: func(done int64) {
			mu.Lock()
			progress = append(progress, done)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	puts := fake.puts
	fake.mu.Unlock()
	if puts != 0 {
		t.Fatalf("rapid upload sent %d parts", puts)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(progress) == 0 || progress[len(progress)-1] != 196608 {
		t.Fatalf("progress = %v, want final 196608", progress)
	}
}
