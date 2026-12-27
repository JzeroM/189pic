package cloud189

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTianyiRefreshSessionRetriesTransient(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/getSessionForPC.action" {
			http.NotFound(w, r)
			return
		}
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"res_code":"503","res_message":"系统繁忙，请稍后重试"}`)
			return
		}
		if r.URL.Query().Get("accessToken") != "ACCESS" {
			t.Errorf("accessToken = %q", r.URL.Query().Get("accessToken"))
		}
		fmt.Fprint(w, `{"res_code":0,"sessionKey":"NEW-SESSION","sessionSecret":"0123456789abcdef","loginName":"tester"}`)
	}))
	defer srv.Close()
	var saved []Token
	var mu sync.Mutex
	c := New(Options{Token: &Token{SessionKey: "OLD", SessionSecret: "oldsecret", AccessToken: "ACCESS", RefreshToken: "REFRESH"}, OnToken: func(tok Token) {
		mu.Lock()
		saved = append(saved, tok)
		mu.Unlock()
	}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	if err := c.RecoverSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := c.Token(); got.SessionKey != "NEW-SESSION" || got.AccessToken != "ACCESS" || got.RefreshToken != "REFRESH" {
		t.Fatalf("token = %+v", got)
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(saved) == 0 || saved[len(saved)-1].SessionKey != "NEW-SESSION" {
		t.Fatalf("persisted tokens = %+v", saved)
	}
}

func TestTianyiRefreshTokenRotationRetriesAndPersists(t *testing.T) {
	var refreshCalls int32
	var sessionCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/getSessionForPC.action":
			atomic.AddInt32(&sessionCalls, 1)
			tok := r.URL.Query().Get("accessToken")
			if tok == "OLD-ACCESS" {
				fmt.Fprint(w, `{"res_code":"UserInvalidOpenToken","res_message":"token invalid"}`)
				return
			}
			if tok != "NEW-ACCESS" {
				t.Errorf("accessToken = %q", tok)
			}
			fmt.Fprint(w, `{"res_code":0,"sessionKey":"NEW-SESSION","sessionSecret":"0123456789abcdef","loginName":"tester"}`)
		case "/api/oauth2/refreshToken.do":
			if atomic.AddInt32(&refreshCalls, 1) < 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"res_code":"503","res_message":"系统繁忙，请稍后重试"}`)
				return
			}
			_ = r.ParseForm()
			if r.Form.Get("refreshToken") != "OLD-REFRESH" {
				t.Errorf("refreshToken = %q", r.Form.Get("refreshToken"))
			}
			fmt.Fprint(w, `{"res_code":0,"accessToken":"NEW-ACCESS","refreshToken":"NEW-REFRESH"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var saved []Token
	var mu sync.Mutex
	c := New(Options{Token: &Token{SessionKey: "OLD", SessionSecret: "oldsecret", AccessToken: "OLD-ACCESS", RefreshToken: "OLD-REFRESH"}, OnToken: func(tok Token) {
		mu.Lock()
		saved = append(saved, tok)
		mu.Unlock()
	}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	if err := c.RecoverSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := c.Token()
	if got.AccessToken != "NEW-ACCESS" || got.RefreshToken != "NEW-REFRESH" || got.SessionKey != "NEW-SESSION" {
		t.Fatalf("token = %+v", got)
	}
	if atomic.LoadInt32(&refreshCalls) != 2 || atomic.LoadInt32(&sessionCalls) < 2 {
		t.Fatalf("refresh=%d session=%d", refreshCalls, sessionCalls)
	}
	mu.Lock()
	defer mu.Unlock()
	last := saved[len(saved)-1]
	if last.AccessToken != "NEW-ACCESS" || last.RefreshToken != "NEW-REFRESH" {
		t.Fatalf("persisted = %+v", last)
	}
}

func TestTianyiRefreshTokenPersistentTransientKeepsTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/getSessionForPC.action":
			fmt.Fprint(w, `{"res_code":"UserInvalidOpenToken","res_message":"token invalid"}`)
		case "/api/oauth2/refreshToken.do":
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"res_code":"503","res_message":"系统繁忙，请稍后重试"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(Options{Token: &Token{SessionKey: "OLD", SessionSecret: "s", AccessToken: "OLD-A", RefreshToken: "OLD-R"}, Username: "u", Password: "p"})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	err := c.RecoverSession(context.Background())
	if err == nil || !IsTransientError(err) || strings.Contains(err.Error(), "验证码") {
		t.Fatalf("err = %v", err)
	}
	got := c.Token()
	if got == nil || got.RefreshToken != "OLD-R" || got.AccessToken != "OLD-A" {
		t.Fatalf("transient failure must keep old tokens: %+v", got)
	}
}
