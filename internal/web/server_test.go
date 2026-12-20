package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCleanPath(t *testing.T) {
	cases := map[string]string{
		"":               "/",
		"/":              "/",
		"电影":             "/电影",
		"/影视/电影/":        "/影视/电影",
		`\影视\电影\`:        "/影视/电影",
		"  /a//b/../c  ": "/a/b/../c",
	}
	for in, want := range cases {
		if got := cleanPath(in); got != want {
			t.Errorf("cleanPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionRoundTrip(t *testing.T) {
	s := &Server{secret: []byte("test-secret")}
	rec := httptest.NewRecorder()
	s.setSession(rec)
	resp := rec.Result()
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d", len(cookies))
	}
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(cookies[0])
	if !s.validSession(req) {
		t.Fatal("valid session rejected")
	}

	// Tampered signature must fail.
	parts := strings.Split(cookies[0].Value, ".")
	req2 := httptest.NewRequest("GET", "/api/me", nil)
	req2.AddCookie(&http.Cookie{Name: "q2t_session", Value: parts[0] + "." + strings.Repeat("0", len(parts[1]))})
	if s.validSession(req2) {
		t.Fatal("tampered session accepted")
	}
}
