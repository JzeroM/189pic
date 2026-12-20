package quark

import (
	"net/http"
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

func TestRootConstant(t *testing.T) {
	if DriveRoot != "0" {
		t.Fatalf("DriveRoot = %q", DriveRoot)
	}
}
