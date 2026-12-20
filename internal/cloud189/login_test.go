package cloud189

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake189 struct {
	mu            sync.Mutex
	loginPages    int
	loginSubmits  int
	qrPolls       int
	lastReqID     string
	lastLt        string
	lastToken     string
	lastParamID   string
	lastValidate  string
	qrExpiredNext bool

	needCaptchaReply string // body of needcaptcha.do, "1" = need captcha
	sessionXML       bool   // getSessionForPC answers XML instead of JSON
	submitCaptchaMsg string // loginSubmit error message demanding a captcha
}

func newFake189(t *testing.T) (*httptest.Server, *fake189) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(der)
	state := &fake189{needCaptchaReply: "1"}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/portal/unifyLoginForPC.action", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		state.loginPages++
		state.mu.Unlock()
		fmt.Fprint(w, `<html><body>
<script>var lt = "LT-123"; var paramId = "PID-456"; var reqId = "REQ-789";</script>
<input type='hidden' name='captchaToken' value='CAP-TOKEN'/>
</body></html>`)
	})
	mux.HandleFunc("/api/logbox/config/encryptConf.do", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": 0,
			"data":   map[string]string{"pre": "PRE_", "pubKey": pub},
		})
	})
	mux.HandleFunc("/api/logbox/oauth2/needcaptcha.do", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		state.lastReqID = r.Header.Get("REQID")
		reply := state.needCaptchaReply
		state.mu.Unlock()
		fmt.Fprint(w, reply)
	})
	mux.HandleFunc("/api/logbox/oauth2/picCaptcha.do", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("PNGDATA", 20)))
	})
	mux.HandleFunc("/api/logbox/oauth2/loginSubmit.do", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		state.mu.Lock()
		state.loginSubmits++
		state.lastLt = r.Header.Get("lt")
		state.lastReqID = r.Header.Get("REQID")
		state.lastParamID = r.Form.Get("paramId")
		state.lastToken = r.Form.Get("captchaToken")
		state.lastValidate = r.Form.Get("validateCode")
		state.mu.Unlock()
		state.mu.Lock()
		demand := state.submitCaptchaMsg
		state.mu.Unlock()
		if demand != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"msg": demand, "result": 1})
			return
		}
		if r.Form.Get("validateCode") != "1234" {
			_ = json.NewEncoder(w).Encode(map[string]any{"msg": "验证码错误", "result": 1})
			return
		}
		if r.Form.Get("paramId") != "PID-456" || r.Form.Get("captchaToken") != "CAP-TOKEN" {
			_ = json.NewEncoder(w).Encode(map[string]any{"msg": "登录参数不匹配", "result": 1})
			return
		}
		decrypt := func(v string) string {
			raw, derr := hex.DecodeString(strings.TrimPrefix(v, "PRE_"))
			if derr != nil {
				return ""
			}
			out, derr := rsa.DecryptPKCS1v15(rand.Reader, key, raw)
			if derr != nil {
				return ""
			}
			return string(out)
		}
		if decrypt(r.Form.Get("userName")) != "alice" {
			_ = json.NewEncoder(w).Encode(map[string]any{"msg": "用户名未正确加密或为空", "result": 1})
			return
		}
		if decrypt(r.Form.Get("password")) != "secret" {
			_ = json.NewEncoder(w).Encode(map[string]any{"msg": "密码未正确加密或为空", "result": 1})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"toUrl": "https://open.e.189.cn/fake-redirect"})
	})
	mux.HandleFunc("/getSessionForPC.action", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("redirectURL") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"res_code": "InvalidRedirect"})
			return
		}
		state.mu.Lock()
		asXML := state.sessionXML
		state.mu.Unlock()
		if asXML {
			w.Header().Set("Content-Type", "application/xml;charset=utf-8")
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<userSession><loginName>tester</loginName><sessionKey>SESSION-KEY</sessionKey>
<sessionSecret>0123456789abcdef</sessionSecret><accessToken>ACCESS</accessToken>
<refreshToken>REFRESH</refreshToken></userSession>`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"res_code":      0,
			"loginName":     "tester",
			"sessionKey":    "SESSION-KEY",
			"sessionSecret": "0123456789abcdef",
			"accessToken":   "ACCESS",
			"refreshToken":  "REFRESH",
		})
	})
	mux.HandleFunc("/api/logbox/oauth2/getUUID.do", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"uuid": "QR-UUID", "encodeuuid": "ENCODED", "encryuuid": "ENCRYPTED",
		})
	})
	mux.HandleFunc("/api/logbox/oauth2/qrcodeLoginState.do", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		state.mu.Lock()
		state.qrPolls++
		n := state.qrPolls
		expired := state.qrExpiredNext
		state.mu.Unlock()
		if r.Form.Get("uuid") != "QR-UUID" || r.Form.Get("encryuuid") != "ENCRYPTED" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": -1, "msg": "bad qr params"})
			return
		}
		if expired {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": -11001, "msg": "expired"})
			return
		}
		switch n {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": -106})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": -11002})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 0, "redirectUrl": "https://api.cloud.189.cn/qr-redirect",
			})
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, state
}

func newTestClient(t *testing.T) (*Client, *fake189) {
	t.Helper()
	srv, state := newFake189(t)
	var got Token
	c := New(Options{
		Username: "alice", Password: "secret",
		OnToken: func(tok Token) { got = tok },
	})
	c.webBase = srv.URL
	c.authBase = srv.URL
	c.apiBase = srv.URL
	c.uploadBase = srv.URL
	t.Cleanup(func() {
		if got.SessionKey != "" && got.SessionKey != "SESSION-KEY" {
			t.Errorf("unexpected token: %+v", got)
		}
	})
	return c, state
}

// TestCaptchaLoginSessionReuse is the regression test for the login bug: the
// captcha image, lt, reqId and captchaToken must stay on the same login page
// across the two requests.
func TestCaptchaLoginSessionReuse(t *testing.T) {
	c, state := newTestClient(t)
	ctx := context.Background()

	err := c.Login(ctx, "")
	var capErr *CaptchaRequired
	if !asCaptcha(err, &capErr) {
		t.Fatalf("first login should require captcha, got %v", err)
	}
	if !strings.HasPrefix(capErr.Image, "data:image/png;base64,") {
		t.Fatalf("captcha image = %.40q", capErr.Image)
	}
	state.mu.Lock()
	pages := state.loginPages
	state.mu.Unlock()
	if pages != 1 {
		t.Fatalf("login page fetched %d times, want 1", pages)
	}

	if err := c.Login(ctx, "1234"); err != nil {
		t.Fatalf("second login failed: %v", err)
	}
	if !c.LoggedIn() {
		t.Fatal("client should be logged in")
	}
	if tok := c.Token(); tok.LoginName != "tester" || tok.SessionKey != "SESSION-KEY" {
		t.Fatalf("token = %+v", tok)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.loginPages != 1 {
		t.Fatalf("login page was recreated during captcha flow (%d)", state.loginPages)
	}
	if state.lastLt != "LT-123" || state.lastReqID != "REQ-789" ||
		state.lastParamID != "PID-456" || state.lastToken != "CAP-TOKEN" {
		t.Fatalf("login params not reused: lt=%q req=%q param=%q token=%q",
			state.lastLt, state.lastReqID, state.lastParamID, state.lastToken)
	}
}

func TestWrongCaptchaStartsFreshSession(t *testing.T) {
	c, state := newTestClient(t)
	ctx := context.Background()
	if err := c.Login(ctx, ""); err == nil {
		t.Fatal("expected captcha")
	}
	if err := c.Login(ctx, "0000"); err == nil || !strings.Contains(err.Error(), "验证码") {
		t.Fatalf("wrong captcha error = %v", err)
	}
	// After a failed submit the next attempt must fetch a fresh login page so a
	// new captcha image is bound to new parameters.
	if err := c.Login(ctx, ""); err == nil {
		t.Fatal("expected captcha after reset")
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.loginPages != 2 {
		t.Fatalf("login pages = %d, want 2", state.loginPages)
	}
}

func TestQRLoginFlow(t *testing.T) {
	c, state := newTestClient(t)
	ctx := context.Background()
	img, err := c.StartQRLogin(ctx)
	if err != nil {
		t.Fatalf("start qr: %v", err)
	}
	if !strings.HasPrefix(img, "data:image/png;base64,") {
		t.Fatalf("qr image prefix: %.40q", img)
	}

	first, err := c.PollQRLogin(ctx)
	if err != nil || first.Status != "waiting" {
		t.Fatalf("poll 1 = %+v err=%v", first, err)
	}
	second, err := c.PollQRLogin(ctx)
	if err != nil || second.Status != "scanned" {
		t.Fatalf("poll 2 = %+v err=%v", second, err)
	}
	third, err := c.PollQRLogin(ctx)
	if err != nil || third.Status != "success" {
		t.Fatalf("poll 3 = %+v err=%v", third, err)
	}
	if third.Account != "tester" || !c.LoggedIn() {
		t.Fatalf("qr login account=%q loggedIn=%v", third.Account, c.LoggedIn())
	}

	// A second start replaces the previous QR state.
	if _, err := c.StartQRLogin(ctx); err != nil {
		t.Fatalf("restart qr: %v", err)
	}
	state.mu.Lock()
	state.qrExpiredNext = true
	state.mu.Unlock()
	expired, err := c.PollQRLogin(ctx)
	if err != nil || expired.Status != "expired" {
		t.Fatalf("expired poll = %+v err=%v", expired, err)
	}
	if c.qrLogin != nil {
		t.Fatal("qr state should be cleared after expiry")
	}
}

// TestSessionXMLParsing covers the real 189 behaviour: getSessionForPC.action
// answers with application/xml, which broke QR login after the phone confirmed.
func TestSessionXMLParsing(t *testing.T) {
	c, state := newTestClient(t)
	state.sessionXML = true
	ctx := context.Background()
	if err := c.Login(ctx, ""); err == nil {
		t.Fatal("expected captcha")
	}
	if err := c.Login(ctx, "1234"); err != nil {
		t.Fatalf("login with XML session failed: %v", err)
	}
	if tok := c.Token(); tok.SessionKey != "SESSION-KEY" || tok.LoginName != "tester" ||
		tok.AccessToken != "ACCESS" || tok.RefreshToken != "REFRESH" {
		t.Fatalf("token from XML = %+v", tok)
	}
}

// TestQRLoginXMLSession: same XML parsing through the QR flow.
func TestQRLoginXMLSession(t *testing.T) {
	c, state := newTestClient(t)
	state.sessionXML = true
	ctx := context.Background()
	if _, err := c.StartQRLogin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PollQRLogin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PollQRLogin(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := c.PollQRLogin(ctx)
	if err != nil || st.Status != "success" {
		t.Fatalf("qr xml login = %+v err=%v", st, err)
	}
	if !c.LoggedIn() {
		t.Fatal("not logged in after QR XML session")
	}
}

// TestCaptchaDemandedAtSubmit covers servers that only ask for the captcha at
// loginSubmit time: the user must get an image and an input, not a dead end.
func TestCaptchaDemandedAtSubmit(t *testing.T) {
	c, state := newTestClient(t)
	state.needCaptchaReply = "0"
	state.submitCaptchaMsg = "请输入图形验证码"
	ctx := context.Background()

	err := c.Login(ctx, "")
	var capErr *CaptchaRequired
	if !asCaptcha(err, &capErr) {
		t.Fatalf("submit-time captcha demand should return CaptchaRequired, got %v", err)
	}
	if capErr.Image == "" || !strings.Contains(capErr.Message, "验证码") {
		t.Fatalf("captcha hint = %q image=%d bytes", capErr.Message, len(capErr.Image))
	}

	// After the user types the code shown in that image the login succeeds.
	state.mu.Lock()
	state.submitCaptchaMsg = ""
	state.mu.Unlock()
	if err := c.Login(ctx, "1234"); err != nil {
		t.Fatalf("second submit failed: %v", err)
	}
}

func TestIsCaptchaError(t *testing.T) {
	for _, msg := range []string{"验证码错误", "请输入图形验证码", "captcha required", "ValidateCode error"} {
		if !isCaptchaError(msg) {
			t.Errorf("isCaptchaError(%q) = false", msg)
		}
	}
	for _, msg := range []string{"账户名或密码错误", "network timeout"} {
		if isCaptchaError(msg) {
			t.Errorf("isCaptchaError(%q) = true", msg)
		}
	}
}

func TestFormatDate(t *testing.T) {
	got := formatDate(time.Date(2024, 1, 2, 15, 4, 5, 123*int(time.Millisecond), time.Local))
	if got != "2024-01-0215:04:05.123" {
		t.Fatalf("formatDate = %q", got)
	}
}

func asCaptcha(err error, target **CaptchaRequired) bool {
	if err == nil {
		return false
	}
	if ce, ok := err.(*CaptchaRequired); ok {
		*target = ce
		return true
	}
	return false
}
