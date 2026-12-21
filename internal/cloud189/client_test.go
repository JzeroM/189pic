package cloud189

import (
	"crypto/aes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestEncryptParamsMultiBlock(t *testing.T) {
	secret := "0123456789abcdefSECRET"
	params := Params{
		"uploadFileId": "abc",
		"fileMd5":      "AABBCCDD",
		"sliceMd5":     "11223344",
		"lazyCheck":    "1",
		"isLog":        "0",
		"opertype":     "3",
	}
	got := encryptParams(params, secret)
	if got != strings.ToUpper(got) {
		t.Fatalf("params should be upper-case hex: %s", got)
	}

	// Independent implementation of AES-128-ECB with PKCS#7 padding.
	plain := "fileMd5=AABBCCDD&isLog=0&lazyCheck=1&opertype=3&sliceMd5=11223344&uploadFileId=abc"
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := []byte(plain + strings.Repeat(string(rune(pad)), pad))
	block, err := aes.NewCipher([]byte(secret[:16]))
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, len(padded))
	for off := 0; off < len(padded); off += aes.BlockSize {
		block.Encrypt(want[off:off+aes.BlockSize], padded[off:off+aes.BlockSize])
	}
	if got != strings.ToUpper(hex.EncodeToString(want)) {
		t.Fatalf("encryptParams mismatch:\n got %s\nwant %s", got, strings.ToUpper(hex.EncodeToString(want)))
	}
	if len(got) != 2*len(padded) {
		t.Fatalf("only one block was encrypted: %d chars", len(got))
	}
}

func TestSign(t *testing.T) {
	secret := "secret-key"
	key := "session-key"
	raw := "https://api.cloud.189.cn/listFiles.action?folderId=-11"
	data := "SessionKey=session-key&Operate=GET&RequestURI=/listFiles.action&Date=Mon, 01 Jan 2024 00:00:00 GMT&params=ABC"
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(data))
	want := strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
	if got := sign(secret, key, http.MethodGet, raw, "Mon, 01 Jan 2024 00:00:00 GMT", "ABC"); got != want {
		t.Fatalf("sign = %s, want %s", got, want)
	}
}

func TestRespErr(t *testing.T) {
	var e RespErr
	if err := json.Unmarshal([]byte(`{"res_code":0,"res_message":""}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.HasError() {
		t.Fatal("zero res_code reported as error")
	}
	if err := json.Unmarshal([]byte(`{"res_code":"InvalidSessionKey","res_message":"boom"}`), &e); err != nil {
		t.Fatal(err)
	}
	if !e.HasError() || !strings.Contains(e.Error(), "InvalidSessionKey") {
		t.Fatalf("string res_code not detected: %+v", e)
	}
	var e2 RespErr
	if err := json.Unmarshal([]byte(`{"code":"InvalidPartSize","message":"invalid part Size"}`), &e2); err != nil {
		t.Fatal(err)
	}
	if !e2.HasError() || !strings.Contains(e2.Error(), "InvalidPartSize") {
		t.Fatalf("code error not detected: %+v", e2)
	}
}

func TestParseHTTPHeader(t *testing.T) {
	h := parseHTTPHeader("Content-Type=application/octet-stream&x-oss-date=abc")
	if h["Content-Type"] != "application/octet-stream" || h["x-oss-date"] != "abc" {
		t.Fatalf("headers = %+v", h)
	}
}

func TestClientSuffix(t *testing.T) {
	q := clientSuffix()
	for _, key := range []string{"clientType", "version", "channelId", "rand"} {
		if q.Get(key) == "" {
			t.Fatalf("missing %s", key)
		}
	}
	if q.Get("clientType") != "TELEPC" || q.Get("channelId") != "web_cloud.189.cn" {
		t.Fatalf("unexpected suffix: %v", q)
	}
}

// TestTransportDisablesHTTP2 ensures the upload client uses HTTP/1.1 with a
// pool large enough for concurrent part PUTs (upstream NewHttpClient behaviour).
// HTTP/2 multiplexes every PUT over one TCP connection, sharing a single
// congestion window and throttling aggregate upload throughput.
func TestTransportDisablesHTTP2(t *testing.T) {
	c := New(Options{})
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", c.http.Transport)
	}
	if tr.ForceAttemptHTTP2 {
		t.Fatal("ForceAttemptHTTP2 must be false (HTTP/1.1 per request)")
	}
	if tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatalf("TLSNextProto must be an empty non-nil map to hard-disable h2, got %v", tr.TLSNextProto)
	}
	if tr.MaxIdleConnsPerHost < 16 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want >= 16 for parallel part PUTs", tr.MaxIdleConnsPerHost)
	}
}
