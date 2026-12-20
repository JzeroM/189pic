package quark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestMergeCookies(t *testing.T) {
	var saved string
	c := New(Options{
		Cookie:   "__puus=old; other=1",
		OnCookie: func(s string) { saved = s },
	})
	c.mergeCookies([]*http.Cookie{
		{Name: "__puus", Value: "new"},
		{Name: "__pus", Value: "extra"},
	})
	if got := c.Cookie(); got != "__puus=new; other=1; __pus=extra" {
		t.Fatalf("cookie = %q", got)
	}
	if saved != c.Cookie() {
		t.Fatalf("callback cookie = %q", saved)
	}
	// No change -> no callback.
	saved = ""
	c.mergeCookies([]*http.Cookie{{Name: "__puus", Value: "new"}})
	if saved != "" {
		t.Fatalf("unexpected callback: %q", saved)
	}
}

func TestMergeCookiesEmpty(t *testing.T) {
	c := New(Options{Cookie: "a=b"})
	c.mergeCookies(nil)
	if c.Cookie() != "a=b" {
		t.Fatalf("cookie changed: %q", c.Cookie())
	}
}

// TestListEmptyNeverNull: an empty folder must yield a non-nil slice so the
// JSON is "[]" instead of "null" (null crashed the frontend directory picker).
func TestListEmptyNeverNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/file/sort") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"status":200,"code":0,"message":"","data":{"list":[]},"metadata":{"_total":0}}`)
	}))
	t.Cleanup(srv.Close)

	c := New(Options{Cookie: "a=b"})
	// Point the client at the fake by intercepting the base URL via transport.
	c.http.Transport = rewriteTransport{base: srv.URL, original: c.http.Transport}
	entries, err := c.List(context.Background(), "EMPTY")
	if err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if entries == nil || len(entries) != 0 {
		t.Fatalf("entries = %#v, want non-nil empty", entries)
	}
	raw, _ := json.Marshal(entries)
	if string(raw) != "[]" {
		t.Fatalf("JSON = %s, want []", raw)
	}
}

// rewriteTransport rewrites absolute quark URLs to a local test server.
type rewriteTransport struct {
	base     string
	original http.RoundTripper
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(r.base)
	req.URL.Scheme = u.Scheme
	req.URL.Host = u.Host
	return r.original.RoundTrip(req)
}

func TestRootConstant(t *testing.T) {
	if DriveRoot != "0" {
		t.Fatalf("DriveRoot = %q", DriveRoot)
	}
}
