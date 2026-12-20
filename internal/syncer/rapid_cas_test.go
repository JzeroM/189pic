package syncer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
)

// TestRapidUploadStillGeneratesCAS: when the video upload hits 秒传, the CAS
// file must still be generated and uploaded afterwards — 秒传 only shortcuts
// the data transfer, never the metadata. (Regression: a failed run once left
// "有实体无 CAS" confusion; this pins the sequence.)
func TestRapidUploadStillGeneratesCAS(t *testing.T) {
	var mu sync.Mutex
	var commits int
	var inits int

	mux := http.NewServeMux()
	mux.HandleFunc("/person/initMultiUpload", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inits++
		mu.Unlock()
		// Every upload hits 秒传 in this test.
		fmt.Fprint(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":1}}`)
	})
	mux.HandleFunc("/person/commitMultiUploadFile", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		commits++
		n := commits
		mu.Unlock()
		fmt.Fprintf(w, `{"file":{"userFileId":"F%d","fileName":"x.mkv","fileSize":1234,"fileMd5":"M","createDate":"2024-01-02 15:04:05"}}`, n)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := cloud189.New(cloud189.Options{
		Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"},
	})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	// Step 1: the video upload, rapid on.
	payload := make([]byte, 4096)
	h := cas.NewHasher(cas.DefaultSliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	hashes := h.Hashes()
	entry, rapid, err := c.UploadEx(context.Background(), cloud189.UploadOptions{
		ParentID:  "-11",
		Name:      "x.mkv",
		Size:      int64(len(payload)),
		SliceSize: cas.DefaultSliceSize,
		MD5:       hashes.MD5,
		SliceMD5:  hashes.SliceMD5,
		SliceB64s: hashes.SliceB64s,
		Source:    strings.NewReader(string(payload)),
		Threads:   1,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("video upload: %v", err)
	}
	if !rapid {
		t.Fatal("expected rapid hit")
	}
	if entry == nil || entry.ID == "" {
		t.Fatal("no entry from rapid upload")
	}

	// Step 2: the CAS upload must run regardless of the rapid hit.
	info := &cas.Info{
		Name:      "x.mkv",
		Size:      int64(len(payload)),
		MD5:       strings.ToUpper(hashes.MD5),
		SliceMD5:  strings.ToUpper(hashes.SliceMD5),
		SliceMD5s: hashes.SliceMD5s,
		SliceSize: cas.DefaultSliceSize,
	}
	e := &Engine{}
	casEntry, err := e.uploadCAS(context.Background(), c, "-11", "x.mkv", info)
	if err != nil {
		t.Fatalf("CAS must be generated after a rapid upload, got: %v", err)
	}
	if casEntry == nil {
		t.Fatal("no CAS entry")
	}

	mu.Lock()
	defer mu.Unlock()
	if inits != 2 || commits != 2 {
		t.Fatalf("inits=%d commits=%d, want 2/2 (video + cas)", inits, commits)
	}
}
