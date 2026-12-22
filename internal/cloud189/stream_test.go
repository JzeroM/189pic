package cloud189

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

// TestUploadPartStallAborts: a wedged part PUT must be aborted by the stall
// watchdog and retried instead of hanging the streaming pipeline forever.
func TestUploadPartStallAborts(t *testing.T) {
	oldStall, oldBase := uploadStallTimeout, partBaseTimeout
	uploadStallTimeout, partBaseTimeout = 500*time.Millisecond, 2*time.Second
	defer func() { uploadStallTimeout, partBaseTimeout = oldStall, oldBase }()

	var mu sync.Mutex
	puts := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/person/getMultiUploadUrls", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"code":"","uploadUrls":{"partNumber_1":{"requestURL":"http://%s/put","requestHeader":"x=1"}}}`, r.Host)
	})
	mux.HandleFunc("/put", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		puts++
		mu.Unlock()
		// Accept the headers, then never read the body: the connection
		// wedges exactly like a stalled CDN node.
		select {
		case <-r.Context().Done():
		case <-time.After(15 * time.Second):
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{Token: &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	s := &UploadSession{c: c, fileURL: srv.URL + "/person", uploadFileID: "U1"}

	data := bytes.Repeat([]byte("x"), 1024*1024)
	start := time.Now()
	err := s.UploadPart(context.Background(), 1, "AQ==", bytes.NewReader(data), int64(len(data)))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("wedged upload must fail")
	}
	if !strings.Contains(err.Error(), "停滞") && !strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("err = %v, want stall/timeout", err)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("abort took %s", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if puts < 2 {
		t.Fatalf("puts=%d, want retries after the stall", puts)
	}
}

// TestFetchPartURLsBatch: several parts are requested in ONE API call.
func TestFetchPartURLsBatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/person/getMultiUploadUrls", func(w http.ResponseWriter, r *http.Request) {
		parts := decryptParams(r.URL.Query().Get("params"))
		fmt.Fprint(w, `{"code":"","uploadUrls":{`)
		for i, pn := range parts {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `"partNumber_%d":{"requestURL":"http://%s/put","requestHeader":"x=1"}`, pn, r.Host)
		}
		fmt.Fprint(w, `}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{Token: &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	s := &UploadSession{c: c, fileURL: srv.URL + "/person", uploadFileID: "U1"}

	urls, err := s.FetchPartURLs(context.Background(), []string{"1-AAA", "2-BBB", "3-CCC"})
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 3 {
		t.Fatalf("urls = %d", len(urls))
	}
	// Sorted by part number.
	if urls[0].PartNumber != 1 || urls[2].PartNumber != 3 {
		t.Fatalf("order: %+v", urls)
	}
}

// decryptParams recovers the partInfo list from the encrypted params query.
func decryptParams(enc string) []int {
	enc = strings.TrimSpace(enc)
	if enc == "" {
		return []int{1}
	}
	raw, err := hex.DecodeString(enc)
	if err != nil || len(raw) == 0 {
		return []int{1}
	}
	block, err := aes.NewCipher([]byte("0123456789abcdef"))
	if err != nil {
		return []int{1}
	}
	out := make([]byte, len(raw))
	for off := 0; off < len(raw); off += aes.BlockSize {
		block.Decrypt(out[off:off+aes.BlockSize], raw[off:off+aes.BlockSize])
	}
	var partInfo string
	for _, kv := range strings.Split(string(out), "&") {
		if strings.HasPrefix(kv, "partInfo=") {
			partInfo = strings.TrimPrefix(kv, "partInfo=")
		}
	}
	var nums []int
	for _, p := range strings.Split(partInfo, ",") {
		var n int
		if _, err := fmt.Sscanf(p, "%d-", &n); err == nil {
			nums = append(nums, n)
		}
	}
	if len(nums) == 0 {
		return []int{1}
	}
	return nums
}

// TestBeginUploadUsesFormulaSliceSize: per the reference formula
// (189upload_1.py part_size) a 19.53 GiB file uses 50 MiB, sent in exactly one
// initMultiUpload call — no candidate probing.
func TestBeginUploadUsesFormulaSliceSize(t *testing.T) {
	var mu sync.Mutex
	var tried []int64
	mux := http.NewServeMux()
	mux.HandleFunc("/person/initMultiUpload", func(w http.ResponseWriter, r *http.Request) {
		slice := int64(0)
		for _, kv := range strings.Split(decodeParamsAll(r.URL.Query().Get("params")), "&") {
			if strings.HasPrefix(kv, "sliceSize=") {
				fmt.Sscanf(strings.TrimPrefix(kv, "sliceSize="), "%d", &slice)
			}
		}
		mu.Lock()
		tried = append(tried, slice)
		mu.Unlock()
		fmt.Fprint(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":0}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{Token: &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	const size = int64(20970205348) // 19.53 GiB, the real-world case
	const want = int64(50 * 1024 * 1024)
	sess, sent, err := c.BeginUploadWithSize(context.Background(), "-11", "big.mkv", size, cas.SliceSize(size))
	if err != nil {
		t.Fatalf("BeginUploadWithSize: %v", err)
	}
	if sent != want || sess.SliceSize != want {
		t.Fatalf("sliceSize sent = %d, session = %d, want %d", sent, sess.SliceSize, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tried) != 1 || tried[0] != want {
		t.Fatalf("initMultiUpload calls = %v, want exactly one with %d", tried, want)
	}
}

// TestBeginUploadSurfacesInvalidPartSize: the formula value is tried once and
// a server-side InvalidPartSize surfaces as-is (no silent re-probing).
func TestBeginUploadSurfacesInvalidPartSize(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/person/initMultiUpload", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		fmt.Fprint(w, `{"code":"InvalidPartSize","msg":"fileSize=20970205348,invalid part Size"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{Token: &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	const size = int64(20970205348)
	_, _, err := c.BeginUploadWithSize(context.Background(), "-11", "big.mkv", size, cas.SliceSize(size))
	if err == nil || !IsInvalidPartSize(err) {
		t.Fatalf("err = %v, want InvalidPartSize", err)
	}
	var ip *InvalidPartSizeError
	if !errors.As(err, &ip) || ip.SliceSize != 50*1024*1024 {
		t.Fatalf("typed error = %+v, want SliceSize 52428800", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("initMultiUpload calls = %d, want exactly 1 (no probing)", calls)
	}
}

// TestIsInvalidPartSize: detection used by upload error handling.
func TestIsInvalidPartSize(t *testing.T) {
	if !IsInvalidPartSize(fmt.Errorf("x: code: InvalidPartSize, msg: invalid part Size")) {
		t.Fatal("string form not detected")
	}
	if !IsInvalidPartSize(&InvalidPartSizeError{SliceSize: 52428800, Err: fmt.Errorf("boom")}) {
		t.Fatal("typed form not detected")
	}
	if IsInvalidPartSize(fmt.Errorf("network down")) {
		t.Fatal("unrelated error misdetected")
	}
}

func decodeParamsAll(enc string) string {
	raw, err := hex.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return ""
	}
	block, err := aes.NewCipher([]byte("0123456789abcdef"))
	if err != nil {
		return ""
	}
	out := make([]byte, len(raw))
	for off := 0; off < len(raw); off += aes.BlockSize {
		block.Decrypt(out[off:off+aes.BlockSize], raw[off:off+aes.BlockSize])
	}
	return string(out)
}
