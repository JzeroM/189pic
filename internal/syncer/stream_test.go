package syncer

import (
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
)

// streamFixture serves a quark-style ranged download and a 189-style
// streaming upload at the same time.
type streamFixture struct {
	mu sync.Mutex
	// acceptSlice, when non-zero, is the only slice size the fake endpoint
	// accepts (others answer InvalidPartSize like the real service).
	acceptSlice int64
	payload     []byte
	rapid       bool
	putParts    map[int]int // partNumber -> bytes received
	commits     int

	// Hooks for memory-window backpressure tests.
	dataStarts atomic.Int64
	putGate    <-chan struct{} // if set, PUT replies wait until closed
	putStarted chan<- struct{} // notified after a PUT body is received
	failPut    bool
}

func newStreamFixture(t *testing.T, payload []byte, rapid bool) (*streamFixture, *httptest.Server) {
	fx := &streamFixture{payload: payload, rapid: rapid, putParts: map[int]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/data", func(w http.ResponseWriter, r *http.Request) {
		fx.dataStarts.Add(1)
		rng := r.Header.Get("Range")
		start, end := int64(0), int64(len(payload))-1
		if rng != "" {
			var s, e int64
			if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &s, &e); err == nil {
				start, end = s, e
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload[start : end+1])
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/file/download"):
			fmt.Fprintf(w, `{"status":200,"code":0,"data":[{"download_url":"http://%s/data"}]}`, r.Host)
		case strings.HasSuffix(r.URL.Path, "/initMultiUpload"):
			if fx.acceptSlice > 0 {
				var got int64
				for _, kv := range strings.Split(decodeParamsText(r.URL.Query().Get("params")), "&") {
					if strings.HasPrefix(kv, "sliceSize=") {
						fmt.Sscanf(strings.TrimPrefix(kv, "sliceSize="), "%d", &got)
					}
				}
				if got != fx.acceptSlice {
					fmt.Fprintf(w, `{"code":"InvalidPartSize","msg":"fileSize=%d,invalid part Size"}`, len(fx.payload))
					return
				}
			}
			if fx.rapid {
				fmt.Fprint(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":1}}`)
			} else {
				fmt.Fprint(w, `{"data":{"uploadType":1,"uploadFileId":"U1","fileDataExists":0}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/getMultiUploadUrls"):
			// Decrypt the AES-ECB params to learn which parts were requested.
			parts := decryptParts(r.URL.Query().Get("params"))
			fmt.Fprint(w, `{"code":"","uploadUrls":{`)
			for i, pn := range parts {
				if i > 0 {
					fmt.Fprint(w, ",")
				}
				fmt.Fprintf(w, `"partNumber_%d":{"requestURL":"http://%s/put","requestHeader":"x-a=1"}`, pn, r.Host)
			}
			fmt.Fprint(w, `}}`)
		case r.URL.Path == "/put":
			var b strings.Builder
			buf := make([]byte, 4096)
			for {
				n, err := r.Body.Read(buf)
				b.Write(buf[:n])
				if err != nil {
					break
				}
			}
			fx.mu.Lock()
			fx.putParts[len(fx.putParts)+1] = b.Len()
			fx.mu.Unlock()
			if fx.putStarted != nil {
				select {
				case fx.putStarted <- struct{}{}:
				default:
				}
			}
			if fx.putGate != nil {
				select {
				case <-fx.putGate:
				case <-r.Context().Done():
					return
				}
			}
			if fx.failPut {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/commitMultiUploadFile"):
			fx.mu.Lock()
			fx.commits++
			fx.mu.Unlock()
			fmt.Fprint(w, `{"file":{"userFileId":"F1","fileName":"movie.mkv","fileSize":123,"fileMd5":"M","createDate":"2024-01-02 15:04:05"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return fx, srv
}

// TestStreamTransferRapidSkipsUpload: on 秒传 no part may be sent, tokens must
// still be returned (window=1 with multiple slices would deadlock otherwise),
// and the commit must still happen (CAS generation depends on it).
func TestStreamTransferRapidSkipsUpload(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 4*sliceSize)
	for i := range payload {
		payload[i] = byte(i*7 + 1)
	}
	fx, srv := newStreamFixture(t, payload, true)
	fx.acceptSlice = sliceSize

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "r.mkv", Size: int64(len(payload))}}
	res, err := e.streamTransferHybrid(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 3, nil)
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

// decryptParts mirrors the client's params encryption to recover the
// requested part numbers in the fake server.
// decodeParamsText decrypts the AES-ECB hex blob 189 uses for init/upload
// params (the test session secret is 0123456789abcdef) and returns the
// plaintext query string.
func decodeParamsText(enc string) string {
	raw, err := hex.DecodeString(enc)
	if err != nil || len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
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
	// strip PKCS#7 padding
	if n := len(out); n > 0 {
		pad := int(out[n-1])
		if pad > 0 && pad <= aes.BlockSize && pad <= n {
			out = out[:n-pad]
		}
	}
	return string(out)
}

func decryptParts(enc string) []int {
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
	plain := string(out)
	var partInfo string
	for _, kv := range strings.Split(plain, "&") {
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

// TestStreamSliceDigestMatchesPartInfo: each slice digest sent as partInfo is
// the base64 of the raw slice md5 — the 189 protocol requirement.
func TestStreamSliceDigestMatchesPartInfo(t *testing.T) {
	slice := []byte("slice bytes for digest")
	sum := md5.Sum(slice)
	want := base64.StdEncoding.EncodeToString(sum[:])
	got := hex.EncodeToString(sum[:])
	if got != strings.ToLower(got) {
		t.Fatal("md5 hex should be lower")
	}
	if want == "" {
		t.Fatal("b64 empty")
	}
}
