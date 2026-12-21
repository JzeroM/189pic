package uhttp

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDoRange206: a correct 206 returns exactly the requested slice.
func TestDoRange206(t *testing.T) {
	payload := []byte("0123456789abcdefghij")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var s, e int64
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &s, &e)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[s : e+1])
	}))
	defer srv.Close()

	rc, err := DoRange(context.Background(), srv.Client(), srv.URL, nil, 5, 6)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "56789a" {
		t.Fatalf("got %q", got)
	}
}

// TestDoRange200Fallback: a server that ignores Range (returns the full body
// with 200) must still yield the correct slice (anti-corruption path).
func TestDoRange200Fallback(t *testing.T) {
	payload := []byte("0123456789abcdefghij")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK) // ignores Range, returns whole body
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	rc, err := DoRange(context.Background(), srv.Client(), srv.URL, nil, 5, 6)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "56789a" {
		t.Fatalf("200 fallback corrupt: got %q want 56789a", got)
	}
}

// TestDoRangeContentRangeMismatch: a 206 whose Content-Range start does not
// match the request must be rejected (never silently corrupt).
func TestDoRangeContentRangeMismatch(t *testing.T) {
	payload := []byte("0123456789abcdefghij")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-5/20") // wrong start (want 5)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[0:6])
	}))
	defer srv.Close()

	if _, err := DoRange(context.Background(), srv.Client(), srv.URL, nil, 5, 6); err == nil {
		t.Fatal("mismatched Content-Range must error, not corrupt")
	}
}

// TestDoRangeHTTPError: non-2xx/206 surfaces an error.
func TestDoRangeHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := DoRange(context.Background(), srv.Client(), srv.URL, nil, 0, 4); err == nil {
		t.Fatal("500 must error")
	}
}

func TestIsBlockedIP(t *testing.T) {
	if !IsBlockedIP(net.ParseIP("169.254.169.254")) {
		t.Fatal("metadata IP must be blocked")
	}
	if !IsBlockedIP(net.ParseIP("169.254.1.1")) {
		t.Fatal("link-local must be blocked")
	}
	if IsBlockedIP(net.ParseIP("1.2.3.4")) {
		t.Fatal("public IP must be allowed")
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public IP must be allowed")
	}
}

// TestTransportDisablesHTTP2: the transport must be HTTP/1.1 (the fix for the
// http2 timeout-under-throttle bug).
func TestTransportDisablesHTTP2(t *testing.T) {
	tr := NewTransport(30e9)
	if tr.ForceAttemptHTTP2 {
		t.Fatal("HTTP/2 must be disabled")
	}
	if tr.TLSNextProto == nil {
		t.Fatal("TLSNextProto must be non-nil (empty map disables HTTP/2)")
	}
	if tr.MaxIdleConnsPerHost < 8 {
		t.Fatalf("MaxIdleConnsPerHost too low: %d", tr.MaxIdleConnsPerHost)
	}
}

// TestGetRangedHttpReader: skips the offset then caps to length.
func TestGetRangedHttpReader(t *testing.T) {
	body := io.NopCloser(strings.NewReader("0123456789"))
	rc, err := GetRangedHttpReader(body, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "3456" {
		t.Fatalf("got %q", got)
	}
}
