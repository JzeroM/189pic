package cloud189

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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
