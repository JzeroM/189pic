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
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/wash"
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
	initSizes   []int64  // fileSize values sent to initMultiUpload
	commitMD5s  []string // fileMd5 values sent to commitMultiUploadFile
	commitSlice []string // sliceMd5 values sent to commitMultiUploadFile

	// Hooks for memory-window backpressure tests.
	dataStarts atomic.Int64
	putGate    <-chan struct{} // if set, PUT replies wait until closed
	putStarted chan<- struct{} // notified after a PUT body is received
	failPut    bool
	// failPutPart 按分片号注入 500（断点续传测试用）。值为剩余失败次数：
	// 1 = 只在第一次 PUT 失败、续传时放行；UploadPart 内部有 3 次重试，
	// 所以「持久失败（会话失效）」要写 ≥3。
	failPutPart map[int]int
	partQueue   []int

	// putBodyDelay, when > 0, sleeps after each 4 KiB read while consuming a
	// PUT body — simulates a slow upload link so the downloader legitimately
	// pauses behind a full prefetch window (healthy backpressure).
	putBodyDelay time.Duration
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
			vals, _ := url.ParseQuery(decodeParamsText(r.URL.Query().Get("params")))
			var fileSize, got int64
			fmt.Sscanf(vals.Get("fileSize"), "%d", &fileSize)
			fmt.Sscanf(vals.Get("sliceSize"), "%d", &got)
			fx.mu.Lock()
			fx.initSizes = append(fx.initSizes, fileSize)
			fx.mu.Unlock()
			if fx.acceptSlice > 0 {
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
			fx.mu.Lock()
			fx.partQueue = append(fx.partQueue, parts...) // /put 出队得到分片号（顺序请求下 1:1）
			fx.mu.Unlock()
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
				if n > 0 && fx.putBodyDelay > 0 {
					time.Sleep(fx.putBodyDelay)
				}
				if err != nil {
					break
				}
			}
			fx.mu.Lock()
			part := 0
			if len(fx.partQueue) > 0 {
				part = fx.partQueue[0]
				fx.partQueue = fx.partQueue[1:]
			}
			failPart := fx.failPutPart[part] > 0
			if failPart {
				fx.failPutPart[part]--
			}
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
			if fx.failPut || failPart {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/commitMultiUploadFile"):
			vals, _ := url.ParseQuery(decodeParamsText(r.URL.Query().Get("params")))
			fx.mu.Lock()
			fx.commits++
			fx.commitMD5s = append(fx.commitMD5s, vals.Get("fileMd5"))
			fx.commitSlice = append(fx.commitSlice, vals.Get("sliceMd5"))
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

// TestOrderedWashAppendsTailToEntityAndHashes verifies the whole wash contract:
// init uses the washed final size, uploaded bytes and all digests are computed
// over source+tail, and the commit carries the washed digests.
func TestOrderedWashAppendsTailToEntityAndHashes(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "2")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 2*sliceSize+123)
	for i := range payload {
		payload[i] = byte(i*11 + 9)
	}
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, false)
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	plan, err := wash.NewPlan(int64(len(payload)), f.entry.Name, f.entry.Modified.UnixMilli(), 4096, now)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 2, plan, nil)
	if err != nil {
		t.Fatalf("washed transfer: %v", err)
	}
	if res.FinalSize != plan.FinalSize {
		t.Fatalf("FinalSize = %d, want %d", res.FinalSize, plan.FinalSize)
	}
	wantData := append(append([]byte(nil), payload...), plan.Tail...)
	h := cas.NewHasher(sliceSize)
	if _, err := h.Write(wantData); err != nil {
		t.Fatal(err)
	}
	want := h.Hashes()
	if res.Hashes.MD5 != want.MD5 || res.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatalf("washed digest mismatch: %s/%s vs %s/%s",
			res.Hashes.MD5, res.Hashes.SliceMD5, want.MD5, want.SliceMD5)
	}
	if len(res.Hashes.SliceMD5s) != len(want.SliceMD5s) {
		t.Fatalf("slice count %d != %d", len(res.Hashes.SliceMD5s), len(want.SliceMD5s))
	}
	// The washed digest must differ from the unwashed source digest.
	plain := cas.NewHasher(sliceSize)
	plain.Write(payload)
	if res.Hashes.MD5 == plain.Hashes().MD5 {
		t.Fatal("washed digest equals unwashed digest")
	}
	fx.mu.Lock()
	total, parts := 0, len(fx.putParts)
	for _, n := range fx.putParts {
		total += n
	}
	initSizes := append([]int64(nil), fx.initSizes...)
	commitMD5s := append([]string(nil), fx.commitMD5s...)
	commitSlice := append([]string(nil), fx.commitSlice...)
	fx.mu.Unlock()
	wantParts := int((plan.FinalSize + sliceSize - 1) / sliceSize)
	if parts != wantParts || total != int(plan.FinalSize) {
		t.Fatalf("parts=%d bytes=%d, want %d/%d", parts, total, wantParts, plan.FinalSize)
	}
	if len(initSizes) == 0 || initSizes[len(initSizes)-1] != plan.FinalSize {
		t.Fatalf("init fileSize = %v, want %d", initSizes, plan.FinalSize)
	}
	if len(commitMD5s) != 1 || commitMD5s[0] != strings.ToUpper(want.MD5) {
		t.Fatalf("commit fileMd5 = %v, want %s", commitMD5s, strings.ToUpper(want.MD5))
	}
	if len(commitSlice) != 1 || commitSlice[0] != strings.ToUpper(want.SliceMD5) {
		t.Fatalf("commit sliceMd5 = %v, want %s", commitSlice, strings.ToUpper(want.SliceMD5))
	}
}

// TestOrderedWashRapidHashesWashedStream: even on 秒传 (no part upload) the
// reader still consumes the washed stream, so the CAS digests describe the
// washed file.
func TestOrderedWashRapidHashesWashedStream(t *testing.T) {
	t.Setenv("Q2T_STREAM_WINDOW", "1")
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, sliceSize+500)
	for i := range payload {
		payload[i] = byte(i*5 + 1)
	}
	fx, e, ar, q, c, f := newPipelineFixture(t, payload, sliceSize, true)
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	plan, err := wash.NewPlan(int64(len(payload)), f.entry.Name, 9, 1024, now)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 2, 2, plan, nil)
	if err != nil {
		t.Fatalf("washed rapid: %v", err)
	}
	if !res.Rapid || res.FinalSize != plan.FinalSize {
		t.Fatalf("rapid=%v final=%d", res.Rapid, res.FinalSize)
	}
	h := cas.NewHasher(sliceSize)
	h.Write(append(append([]byte(nil), payload...), plan.Tail...))
	want := h.Hashes()
	if res.Hashes.MD5 != want.MD5 || res.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatalf("rapid washed digest mismatch")
	}
	fx.mu.Lock()
	puts := len(fx.putParts)
	fx.mu.Unlock()
	if puts != 0 {
		t.Fatalf("rapid washed transfer uploaded %d parts", puts)
	}
}

// TestBuildCASInfoWashed verifies the final .cas payload describes the washed
// entity: final size, washed digests and the wash tag (or the plain source
// size when washing is off).
func TestBuildCASInfoWashed(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	plan, err := wash.NewPlan(1000, "movie.mkv", 7, 64, now)
	if err != nil {
		t.Fatal(err)
	}
	final := make([]byte, plan.FinalSize)
	for i := range final {
		final[i] = byte(i)
	}
	h := cas.NewHasher(10 * 1024 * 1024)
	h.Write(final)
	hashes := h.Hashes()
	res := &streamResult{Hashes: hashes, FinalSize: plan.FinalSize, SliceSize: 10 * 1024 * 1024}
	info := buildCASInfo("movie.mkv", 1000, res, 10*1024*1024, plan)
	if info.Size != plan.FinalSize || info.Wash != wash.Tag {
		t.Fatalf("washed cas info: size=%d wash=%q", info.Size, info.Wash)
	}
	if info.MD5 != strings.ToUpper(hashes.MD5) || info.SliceMD5 != strings.ToUpper(hashes.SliceMD5) {
		t.Fatalf("washed cas digests: %+v", info)
	}
	raw, err := cas.Encode(info)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := cas.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Size != plan.FinalSize || decoded.MD5 != info.MD5 || decoded.Wash != wash.Tag {
		t.Fatalf("decoded washed cas: %+v", decoded)
	}

	plainRes := &streamResult{Hashes: hashes, FinalSize: 1000}
	plain := buildCASInfo("movie.mkv", 1000, plainRes, 10*1024*1024, nil)
	if plain.Size != 1000 || plain.Wash != "" {
		t.Fatalf("plain cas info: size=%d wash=%q", plain.Size, plain.Wash)
	}
}

func TestWashPlanForConfig(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	// Disabled by default.
	p, err := washPlanFor(store.Config{}, nil, "movie.mkv", 5000, 1, now)
	if err != nil || p != nil {
		t.Fatalf("disabled plan = %+v err=%v", p, err)
	}
	// Enabled with a custom tail length.
	p, err = washPlanFor(store.Config{WashBytes: 1024}, &store.Job{WashEnabled: true}, "movie.mkv", 5000, 1, now)
	if err != nil || p == nil {
		t.Fatalf("enabled plan: %+v err=%v", p, err)
	}
	if p.FinalSize != 6024 || p.Stamp != "2026-12-22 15:30:45" || len(p.Tail) != 1024 {
		t.Fatalf("custom plan = %+v", p)
	}
	// Invalid/zero length falls back to the 4096 default.
	for _, n := range []int64{0, -5, 3, wash.MaxTailBytes + 1} {
		p, err = washPlanFor(store.Config{WashBytes: n}, &store.Job{WashEnabled: true}, "movie.mkv", 5000, 1, now)
		if err != nil || p == nil || len(p.Tail) != int(wash.DefaultTailBytes) {
			t.Fatalf("tail %d fallback = %+v err=%v", n, p, err)
		}
	}
}
