package cloud189

import (
	"context"
	"crypto/aes"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func decryptParamsMap(enc string) map[string]string {
	out := map[string]string{}
	raw, err := hex.DecodeString(strings.TrimSpace(enc))
	if err != nil || len(raw) == 0 {
		return out
	}
	block, err := aes.NewCipher([]byte("0123456789abcdef"))
	if err != nil {
		return out
	}
	dec := make([]byte, len(raw))
	for off := 0; off < len(raw); off += aes.BlockSize {
		block.Decrypt(dec[off:off+aes.BlockSize], raw[off:off+aes.BlockSize])
	}
	// strip PKCS7 padding
	if n := len(dec); n > 0 {
		pad := int(dec[n-1])
		if pad > 0 && pad <= aes.BlockSize && pad <= n {
			dec = dec[:n-pad]
		}
	}
	for _, kv := range strings.Split(string(dec), "&") {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 {
			out[parts[0]] = parts[1]
		}
	}
	return out
}

func TestRestoreCASProtocol(t *testing.T) {
	var mu sync.Mutex
	var initParams, commitParams map[string]string
	missing := false
	mux := http.NewServeMux()
	mux.HandleFunc("/person/initMultiUpload", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		initParams = decryptParamsMap(r.URL.Query().Get("params"))
		m := missing
		_, hasLazyCheck := initParams["lazyCheck"]
		mu.Unlock()
		exists := 1
		if m || hasLazyCheck {
			exists = 0
		}
		fmt.Fprintf(w, `{"data":{"uploadType":1,"uploadFileId":"U-CAS","fileDataExists":%d}}`, exists)
	})
	mux.HandleFunc("/person/commitMultiUploadFile", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		commitParams = decryptParamsMap(r.URL.Query().Get("params"))
		mu.Unlock()
		fmt.Fprint(w, `{"file":{"userFileId":"F-CAS","fileName":"tmp.mkv","fileSize":123,"fileMd5":"M","createDate":"2024-01-02 15:04:05"}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := New(Options{})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	c.token = &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}

	entry, err := c.RestoreCAS(context.Background(), RestoreCASOptions{
		ParentID: "TMP", Name: "tmp file.mkv", Size: 10478655095, SliceSize: 52428800,
		MD5: "aabbcc", SliceMD5: "ddeeff", Overwrite: true,
	})
	if err != nil {
		t.Fatalf("RestoreCAS: %v", err)
	}
	if entry == nil || entry.ID != "F-CAS" {
		t.Fatalf("entry = %+v", entry)
	}
	mu.Lock()
	if _, hasLazyCheck := initParams["lazyCheck"]; hasLazyCheck {
		mu.Unlock()
		t.Fatalf("CAS restore init must not send lazyCheck: %v", initParams)
	}
	if initParams["parentFolderId"] != "TMP" || initParams["fileMd5"] != "AABBCC" || initParams["sliceMd5"] != "DDEEFF" ||
		initParams["sliceSize"] != "52428800" || initParams["fileSize"] != "10478655095" || initParams["fileName"] == "" {
		mu.Unlock()
		t.Fatalf("init params = %v", initParams)
	}
	if commitParams["uploadFileId"] != "U-CAS" || commitParams["opertype"] != "3" || commitParams["isLog"] != "0" {
		mu.Unlock()
		t.Fatalf("commit params = %v", commitParams)
	}
	mu.Unlock()

	// fileDataExists=0 returns deterministic missing-data error.
	mu.Lock()
	missing = true
	mu.Unlock()
	if _, err := c.RestoreCAS(context.Background(), RestoreCASOptions{ParentID: "TMP", Name: "x.mkv", Size: 1, SliceSize: 1024, MD5: "AA", SliceMD5: "BB"}); !IsCASDataMissing(err) {
		t.Fatalf("missing data err = %v", err)
	}
	// Generic path/file errors must not be classified as harmonized payloads.
	if IsCASDataMissing(fmt.Errorf("初始化 CAS 还原失败: 文件不存在")) || IsCASDataMissing(fmt.Errorf("not exist")) {
		t.Fatal("generic path errors must not be treated as harmonized CAS data")
	}
	if !IsCASDataMissing(fmt.Errorf("资源已被和谐")) || !IsCASDataMissing(&CASDataMissingError{Detail: "fileDataExists=0"}) {
		t.Fatal("explicit harmonized errors must still be classified as missing")
	}
}

func TestGetDownloadURLFollowsRedirectsAndReadFile(t *testing.T) {
	var gotRange string
	mux := http.NewServeMux()
	mux.HandleFunc("/getFileDownloadUrl.action", func(w http.ResponseWriter, r *http.Request) {
		// The API returns an http URL that must be upgraded to https before probing.
		fmt.Fprintf(w, `{"fileDownloadUrl":"http://%s/start?id=1&amp;x=2"}`, r.Host)
	})
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/final")
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			gotRange = r.Header.Get("Range")
			_, _ = io.WriteString(w, "X")
			return
		}
		_, _ = io.WriteString(w, `{"name":"a.mkv"}`)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	c := New(Options{})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	c.http.Transport = srv.Client().Transport
	c.token = &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}
	u, err := c.GetDownloadURL(context.Background(), "F1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(u, "/final") || !strings.HasPrefix(u, "https://") {
		t.Fatalf("download url = %q", u)
	}
	if gotRange == "" {
		t.Fatal("redirect probe should be bounded with Range")
	}
	// ReadFile must return the small CAS body.
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/getFileDownloadUrl.action", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"fileDownloadUrl":"http://%s/file"}`, r.Host)
	})
	mux2.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	srv2 := httptest.NewTLSServer(mux2)
	t.Cleanup(srv2.Close)
	c2 := New(Options{})
	c2.SetTestBase(srv2.URL, srv2.URL, srv2.URL, srv2.URL)
	c2.http.Transport = srv2.Client().Transport
	c2.token = &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}
	data, err := c2.ReadFile(context.Background(), "F2", 1024)
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("ReadFile = %q err=%v", data, err)
	}
}
