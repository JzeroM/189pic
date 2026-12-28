package cloud189

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	mrand "math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
)

const (
	accountType = "02"
	appID       = "8025431004"
	clientType  = "10020"
	version     = "6.2"

	defaultWebURL    = "https://cloud.189.cn"
	defaultAuthURL   = "https://open.e.189.cn"
	defaultAPIURL    = "https://api.cloud.189.cn"
	defaultUploadURL = "https://upload.cloud.189.cn"

	returnURL  = "https://m.cloud.189.cn/zhuanti/2020/loginErrorPc/index.html"
	clientPC   = "TELEPC"
	channelID  = "web_cloud.189.cn"
	userAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	defaultFID = "-11"
)

// Token is the persisted login state.
type Token struct {
	LoginName     string `json:"loginName"`
	SessionKey    string `json:"sessionKey"`
	SessionSecret string `json:"sessionSecret"`
	AccessToken   string `json:"accessToken"`
	RefreshToken  string `json:"refreshToken"`
}

// CaptchaRequired is returned by Login when 189 asks for a verification code.
type CaptchaRequired struct {
	Image   string
	Message string
}

func (e *CaptchaRequired) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "189 account requires an image verification code"
}

// Options configures a client.
type Options struct {
	Username string
	Password string
	Token    *Token
	// OnToken is called whenever the login state changes (e.g. token refresh).
	OnToken func(Token)
}

// Client talks to the 189 personal cloud API.
type Client struct {
	username string
	password string

	mu    sync.Mutex
	http  *http.Client
	token *Token

	// Base URLs are fields so tests can point them at a local server.
	webBase    string
	authBase   string
	apiBase    string
	uploadBase string

	// sessionMu serialises token/session refresh so concurrent requests never
	// race and overwrite a freshly refreshed token.
	sessionMu sync.Mutex

	// loginMu serialises all interactive login flows (password + QR).
	loginMu      sync.Mutex
	loginAttempt *passwordAttempt
	qrLogin      *qrLoginParam

	onToken func(Token)
}

// passwordAttempt keeps the login-page parameters between the captcha prompt
// and the follow-up submit. Reusing them is required: lt/reqId/captchaToken are
// bound to the captcha image, recreating them invalidates the code the user saw.
type passwordAttempt struct {
	base         *baseLoginParam
	encUser      string
	encPass      string
	captchaImage string
}

// qrLoginParam is the state of an in-progress QR code login.
type qrLoginParam struct {
	base       *baseLoginParam
	uuid       string
	encodeUUID string
	encryUUID  string
}

// QRLoginState is a poll result of the QR login flow.
type QRLoginState struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Account string `json:"account,omitempty"`
}

// New creates a client. Call Init before use.
func New(opts Options) *Client {
	jar, _ := cookiejar.New(nil)
	c := &Client{
		username:   opts.Username,
		password:   opts.Password,
		webBase:    defaultWebURL,
		authBase:   defaultAuthURL,
		apiBase:    defaultAPIURL,
		uploadBase: defaultUploadURL,
		onToken:    opts.OnToken,
		http: &http.Client{
			Jar:     jar,
			Timeout: 0, // large uploads/downloads need no global timeout
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				ForceAttemptHTTP2:     false,                                                  // HTTP/1.1 per request (upstream NewHttpClient); h2 multiplexing shares one congestion window and throttles concurrent PUTs
				TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{}, // hard-disable h2 even for https
				MaxIdleConns:          64,
				MaxIdleConnsPerHost:   32, // one idle conn per concurrent part PUT so uploads truly parallelise
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 120 * time.Second, // large part PUTs may take a while to ack
				ExpectContinueTimeout: 2 * time.Second,
			},
		},
	}
	if opts.Token != nil && opts.Token.SessionKey != "" {
		t := *opts.Token
		c.token = &t
	}
	return c
}

// SetTestBase overrides the API base URLs so tests can point the client at a
// local fake server. Not used outside tests.
func (c *Client) SetTestBase(web, auth, api, upload string) {
	c.webBase = web
	c.authBase = auth
	c.apiBase = api
	c.uploadBase = upload
}

// LoggedIn reports whether a token is present.
func (c *Client) LoggedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token != nil && c.token.SessionKey != ""
}

// Token returns a copy of the current token.
func (c *Client) Token() *Token {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == nil {
		return nil
	}
	t := *c.token
	return &t
}

func (c *Client) setToken(t *Token) {
	c.mu.Lock()
	c.token = t
	cb := c.onToken
	c.mu.Unlock()
	if cb != nil && t != nil {
		cb(*t)
	}
}

// Init restores a saved session or performs a password login.
func (c *Client) Init(ctx context.Context) error {
	if c.LoggedIn() {
		if err := c.refreshSession(ctx); err == nil {
			return nil
		} else if IsTransientError(err) {
			// Keep the saved session on transient network failures; a later
			// request/keepAlive will recover without forcing a new login.
			return err
		}
	}
	return c.Login(ctx, "")
}

// Login performs the password login flow. An empty captcha is fine when the
// account does not require one; otherwise a *CaptchaRequired is returned.
//
// The login-page parameters are kept between calls so the captcha the user is
// looking at remains valid for the follow-up submit.
func (c *Client) Login(ctx context.Context, captcha string) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()

	fresh := c.loginAttempt == nil
	att, err := c.ensureLoginAttempt(ctx)
	if err != nil {
		return err
	}
	need, err := c.needCaptcha(ctx, att)
	if err != nil {
		c.loginAttempt = nil
		return err
	}
	if need && (fresh || strings.TrimSpace(captcha) == "") {
		if att.captchaImage == "" {
			img, ierr := c.fetchCaptcha(ctx, att.base)
			if ierr != nil {
				c.loginAttempt = nil
				return fmt.Errorf("账号需要验证码，且获取验证码失败: %w", ierr)
			}
			att.captchaImage = img
		}
		return &CaptchaRequired{Image: att.captchaImage}
	}

	var login loginResp
	err = c.authRequest(ctx, http.MethodPost, c.authBase+"/api/logbox/oauth2/loginSubmit.do",
		url.Values{
			"appKey":       {appID},
			"accountType":  {accountType},
			"userName":     {att.encUser},
			"password":     {att.encPass},
			"validateCode": {strings.TrimSpace(captcha)},
			"captchaToken": {att.base.CaptchaToken},
			"returnUrl":    {returnURL},
			"dynamicCheck": {"FALSE"},
			"clientType":   {clientType},
			"cb_SaveName":  {"1"},
			"isOauth2":     {"false"},
			"state":        {""},
			"paramId":      {att.base.ParamID},
		},
		map[string]string{"REQID": att.base.ReqID, "lt": att.base.Lt},
		&login)
	if err != nil {
		c.loginAttempt = nil
		return fmt.Errorf("登录请求失败: %w", err)
	}
	if login.ToURL == "" {
		msg := strings.TrimSpace(login.Msg)
		if msg == "" {
			msg = "登录失败：账号或密码错误，或验证码已过期"
		}
		if isCaptchaError(msg) {
			// The server demands (or rejected) a captcha at submit time.
			// Drop the used attempt and show a fresh image + input to the user.
			c.loginAttempt = nil
			fresh, ferr := c.ensureLoginAttempt(ctx)
			if ferr == nil {
				if img, ierr := c.fetchCaptcha(ctx, fresh.base); ierr == nil {
					fresh.captchaImage = img
					return &CaptchaRequired{Image: img, Message: msg + "，请重新输入验证码"}
				}
			}
		}
		c.loginAttempt = nil
		return errors.New(msg)
	}
	c.loginAttempt = nil
	return c.getSessionForPC(ctx, login.ToURL)
}

// ensureLoginAttempt creates (or reuses) the login page state.
func (c *Client) ensureLoginAttempt(ctx context.Context) (*passwordAttempt, error) {
	if c.loginAttempt != nil {
		return c.loginAttempt, nil
	}
	base, err := c.initBaseParams(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取登录参数失败: %w", err)
	}
	var conf encryptConfResp
	if err := c.authRequest(ctx, http.MethodPost, c.authBase+"/api/logbox/config/encryptConf.do",
		url.Values{"appId": {appID}}, nil, &conf); err != nil {
		return nil, fmt.Errorf("获取加密配置失败: %w", err)
	}
	pubKey := "-----BEGIN PUBLIC KEY-----\n" + conf.Data.PubKey + "\n-----END PUBLIC KEY-----"
	encUser, err := rsaEncrypt(pubKey, c.username)
	if err != nil {
		return nil, fmt.Errorf("加密账号失败: %w", err)
	}
	encPass, err := rsaEncrypt(pubKey, c.password)
	if err != nil {
		return nil, fmt.Errorf("加密密码失败: %w", err)
	}
	c.loginAttempt = &passwordAttempt{
		base:    base,
		encUser: conf.Data.Pre + encUser,
		encPass: conf.Data.Pre + encPass,
	}
	return c.loginAttempt, nil
}

// isCaptchaError reports whether a login error message asks for / complains
// about the image verification code.
func isCaptchaError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, kw := range []string{"验证码", "captcha", "validatecode", "validate code", "vcode"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func (c *Client) needCaptcha(ctx context.Context, att *passwordAttempt) (bool, error) {
	resp, err := c.authRaw(ctx, http.MethodPost, c.authBase+"/api/logbox/oauth2/needcaptcha.do",
		url.Values{"appKey": {appID}, "accountType": {accountType}, "userName": {att.encUser}},
		map[string]string{"REQID": att.base.ReqID})
	if err != nil {
		return false, fmt.Errorf("验证码检测失败: %w", err)
	}
	return strings.TrimSpace(string(resp)) != "0", nil
}

// getSessionForPC exchanges a login redirect URL for an API session.
func (c *Client) getSessionForPC(ctx context.Context, redirectURL string) error {
	var token appSessionResp
	reqURL := c.apiBase + "/getSessionForPC.action?" + clientSuffix().Encode() + "&redirectURL=" + url.QueryEscape(redirectURL)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
	req.Header.Set("X-Request-ID", randomID())
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", c.webBase)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("获取会话失败: %w", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var erron RespErr
	_ = decodeAny(body, &erron)
	if erron.HasError() {
		return &erron
	}
	if err := decodeAny(body, &token); err != nil {
		return fmt.Errorf("解析会话失败: %w (body: %.200s)", err, string(body))
	}
	if token.SessionKey == "" {
		return fmt.Errorf("登录失败: %s", token.ResMessage)
	}
	c.setToken(&Token{
		LoginName:     token.LoginName,
		SessionKey:    token.SessionKey,
		SessionSecret: token.SessionSecret,
		AccessToken:   token.AccessToken,
		RefreshToken:  token.RefreshToken,
	})
	return nil
}

// StartQRLogin begins a QR code login and returns a PNG data URL.
func (c *Client) StartQRLogin(ctx context.Context) (string, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()

	base, err := c.initBaseParams(ctx)
	if err != nil {
		return "", fmt.Errorf("获取登录参数失败: %w", err)
	}
	var resp QRLoginParam
	if err := c.authRequest(ctx, http.MethodPost, c.authBase+"/api/logbox/oauth2/getUUID.do",
		url.Values{"appId": {appID}}, nil, &resp); err != nil {
		return "", fmt.Errorf("获取二维码失败: %w", err)
	}
	if resp.UUID == "" {
		return "", fmt.Errorf("获取二维码失败：未返回 uuid")
	}
	png, err := qrcode.Encode(resp.UUID, qrcode.Medium, 320)
	if err != nil {
		return "", fmt.Errorf("生成二维码图片失败: %w", err)
	}
	c.qrLogin = &qrLoginParam{
		base:       base,
		uuid:       resp.UUID,
		encodeUUID: resp.EncodeUUID,
		encryUUID:  resp.EncryUUID,
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// PollQRLogin checks the state of the current QR login.
func (c *Client) PollQRLogin(ctx context.Context) (QRLoginState, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.qrLogin == nil {
		return QRLoginState{Status: "expired", Message: "二维码已失效，请刷新"}, nil
	}
	q := c.qrLogin
	now := time.Now()
	var state struct {
		Status      int    `json:"status"`
		RedirectURL string `json:"redirectUrl"`
		Msg         string `json:"msg"`
	}
	err := c.authRequest(ctx, http.MethodPost, c.authBase+"/api/logbox/oauth2/qrcodeLoginState.do",
		url.Values{
			"appId":      {appID},
			"clientType": {clientType},
			"returnUrl":  {returnURL},
			"paramId":    {q.base.ParamID},
			"uuid":       {q.uuid},
			"encryuuid":  {q.encryUUID},
			"date":       {formatDate(now)},
			"timeStamp":  {fmt.Sprint(now.UTC().UnixNano() / 1e6)},
		},
		map[string]string{"Referer": c.authBase, "Reqid": q.base.ReqID, "lt": q.base.Lt},
		&state)
	if err != nil {
		return QRLoginState{Status: "error", Message: err.Error()}, err
	}
	switch state.Status {
	case 0:
		if err := c.getSessionForPC(ctx, state.RedirectURL); err != nil {
			return QRLoginState{Status: "error", Message: err.Error()}, err
		}
		account := ""
		if tok := c.Token(); tok != nil {
			account = tok.LoginName
		}
		c.qrLogin = nil
		return QRLoginState{Status: "success", Message: "登录成功", Account: account}, nil
	case -106:
		return QRLoginState{Status: "waiting", Message: "等待扫码"}, nil
	case -11002:
		return QRLoginState{Status: "scanned", Message: "已扫码，请在手机上确认"}, nil
	case -11001:
		c.qrLogin = nil
		return QRLoginState{Status: "expired", Message: "二维码已过期，请刷新"}, nil
	default:
		c.qrLogin = nil
		msg := state.Msg
		if msg == "" {
			msg = fmt.Sprintf("扫码登录失败（状态码 %d）", state.Status)
		}
		return QRLoginState{Status: "error", Message: msg}, errors.New(msg)
	}
}

func formatDate(t time.Time) string {
	return t.Format("2006-01-0215:04:05.000")
}

func (c *Client) initBaseParams(ctx context.Context) (*baseLoginParam, error) {
	jar, _ := cookiejar.New(nil)
	c.http.Jar = jar
	u := c.webBase + "/api/portal/unifyLoginForPC.action?" + url.Values{
		"appId":      {appID},
		"clientType": {clientType},
		"returnURL":  {returnURL},
		"timeStamp":  {fmt.Sprint(time.Now().UnixMilli())},
	}.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	extract := func(re string) string {
		m := regexp.MustCompile(re).FindStringSubmatch(text)
		if len(m) < 2 {
			return ""
		}
		return m[1]
	}
	p := &baseLoginParam{
		CaptchaToken: extract(`'captchaToken' value='(.+?)'`),
		Lt:           extract(`lt = "(.+?)"`),
		ParamID:      extract(`paramId = "(.+?)"`),
		ReqID:        extract(`reqId = "(.+?)"`),
	}
	if p.Lt == "" || p.ReqID == "" {
		return nil, fmt.Errorf("无法解析登录页面参数")
	}
	return p, nil
}

func (c *Client) fetchCaptcha(ctx context.Context, base *baseLoginParam) (string, error) {
	u := c.authBase + "/api/logbox/oauth2/picCaptcha.do?" + url.Values{
		"token": {base.CaptchaToken},
		"REQID": {base.ReqID},
		"rnd":   {fmt.Sprint(time.Now().UnixMilli())},
	}.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	img, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if len(img) < 20 {
		return "", fmt.Errorf("验证码图片为空")
	}
	return "data:image/png;base64," + base64Encode(img), nil
}

func (c *Client) authRaw(ctx context.Context, method, rawURL string, form url.Values, headers map[string]string) ([]byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", c.webBase)
	req.Header.Set("Accept", "application/json;charset=UTF-8")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (c *Client) authRequest(ctx context.Context, method, rawURL string, form url.Values, headers map[string]string, out any) error {
	data, err := c.authRaw(ctx, method, rawURL, form, headers)
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// refreshSession renews the short-lived sessionKey using the access token.
// Safe read-only retries (3 retries, short backoff) are used for transient
// network/5xx failures; an invalid/expired access token transparently rotates
// through refreshToken. Tokens are never cleared on transient errors.
func (c *Client) refreshSession(ctx context.Context) error {
	return c.refreshSessionDepth(ctx, 0)
}

var errInvalidOpenToken = errors.New("UserInvalidOpenToken")

func (c *Client) refreshSessionDepth(ctx context.Context, depth int) error {
	tok := c.Token()
	if tok == nil {
		return errors.New("no access token")
	}
	if tok.AccessToken == "" && tok.RefreshToken != "" {
		return c.refreshTokenDepth(ctx, depth)
	}
	if tok.AccessToken == "" {
		return errors.New("no access token")
	}
	var lastErr error
	for attempt := 0; attempt <= len(tianyiRetryBackoffs); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = c.refreshSessionOnce(ctx, tok)
		if lastErr == nil {
			return nil
		}
		if errors.Is(lastErr, errInvalidOpenToken) || strings.Contains(strings.ToLower(lastErr.Error()), "userinvalidopentoken") {
			if depth >= 2 {
				return lastErr
			}
			return c.refreshTokenDepth(ctx, depth+1)
		}
		if !IsTransientError(lastErr) || attempt == len(tianyiRetryBackoffs) {
			return lastErr
		}
		if !sleepTianyiRetry(ctx, attempt) {
			return ctx.Err()
		}
	}
	return lastErr
}

func (c *Client) refreshSessionOnce(ctx context.Context, tok *Token) error {
	u := c.apiBase + "/getSessionForPC.action?" + clientSuffix().Encode() + "&appId=" + appID + "&accessToken=" + url.QueryEscape(tok.AccessToken)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("X-Request-ID", randomID())
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", c.webBase)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var erron RespErr
	_ = decodeAny(body, &erron)
	if erron.HasError() {
		if fmt.Sprint(erron.ResCode) == "UserInvalidOpenToken" || strings.Contains(string(body), "UserInvalidOpenToken") {
			return errInvalidOpenToken
		}
		return &erron
	}
	var session userSessionResp
	if err := decodeAny(body, &session); err != nil {
		return fmt.Errorf("解析会话失败: %w (body: %.200s)", err, string(body))
	}
	if session.SessionKey == "" {
		return fmt.Errorf("刷新会话失败: %s", session.ResMessage)
	}
	updated := *tok
	updated.SessionKey = session.SessionKey
	updated.SessionSecret = session.SessionSecret
	updated.LoginName = session.LoginName
	c.setToken(&updated)
	return nil
}

func (c *Client) refreshToken(ctx context.Context) error {
	return c.refreshTokenDepth(ctx, 0)
}

func (c *Client) refreshTokenDepth(ctx context.Context, depth int) error {
	tok := c.Token()
	if tok == nil || tok.RefreshToken == "" {
		return errors.New("refresh token is empty")
	}
	var lastErr error
	for attempt := 0; attempt <= len(tianyiRetryBackoffs); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		data, err := c.authRaw(ctx, http.MethodPost, c.authBase+"/api/oauth2/refreshToken.do",
			url.Values{
				"clientId":     {appID},
				"refreshToken": {tok.RefreshToken},
				"grantType":    {"refresh_token"},
				"format":       {"json"},
			}, nil)
		if err != nil {
			lastErr = err
			if IsTransientError(err) && attempt < len(tianyiRetryBackoffs) {
				if !sleepTianyiRetry(ctx, attempt) {
					return ctx.Err()
				}
				continue
			}
			return err
		}
		var erron RespErr
		_ = decodeAny(data, &erron)
		if erron.HasError() {
			lastErr = &erron
			if IsTransientError(lastErr) && attempt < len(tianyiRetryBackoffs) {
				if !sleepTianyiRetry(ctx, attempt) {
					return ctx.Err()
				}
				continue
			}
			return lastErr
		}
		var token appSessionResp
		if err := decodeAny(data, &token); err != nil {
			return err
		}
		if token.AccessToken == "" {
			return fmt.Errorf("刷新 token 失败")
		}
		updated := *tok
		updated.AccessToken = token.AccessToken
		if token.RefreshToken != "" {
			updated.RefreshToken = token.RefreshToken
		}
		c.setToken(&updated)
		return c.refreshSessionDepth(ctx, depth)
	}
	return lastErr
}

// ensureSession refreshes the session once; callers retry on auth errors.
// Transient failures keep the current token/session untouched and never
// trigger a fresh interactive login.
func (c *Client) ensureSession(ctx context.Context) error {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	err := c.refreshSession(ctx)
	if err == nil {
		return nil
	}
	if IsTransientError(err) {
		return err
	}
	if c.username == "" || c.password == "" {
		return errors.New("天翼登录已失效，请重新登录")
	}
	return c.Login(ctx, "")
}

// RecoverSession attempts to refresh the current session/token chain.
func (c *Client) RecoverSession(ctx context.Context) error {
	return c.ensureSession(ctx)
}

// TokenError marks errors that can be fixed by logging in again.
type TokenError struct{ Err error }

func (e *TokenError) Error() string {
	return "天翼登录已失效，请重新登录: " + e.Err.Error()
}
func (e *TokenError) Unwrap() error { return e.Err }

// request performs a signed API call. params are AES encrypted and signed;
// form is sent as a regular form body.
func (c *Client) request(ctx context.Context, method, rawURL string, params Params, form url.Values, out any) ([]byte, error) {
	return c.requestRetry(ctx, method, rawURL, params, form, out, true)
}

func (c *Client) requestRetry(ctx context.Context, method, rawURL string, params Params, form url.Values, out any, allowRefresh bool) ([]byte, error) {
	tok := c.Token()
	if tok == nil || tok.SessionKey == "" {
		return nil, &TokenError{Err: errors.New("not logged in")}
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	q := req.URL.Query()
	for k, v := range clientSuffix() {
		q.Set(k, v[0])
	}
	paramsData := encryptParams(params, tok.SessionSecret)
	if paramsData != "" {
		q.Set("params", paramsData)
	}
	req.URL.RawQuery = q.Encode()
	date := time.Now().UTC().Format(http.TimeFormat)
	req.Header.Set("Date", date)
	req.Header.Set("SessionKey", tok.SessionKey)
	req.Header.Set("X-Request-ID", randomID())
	req.Header.Set("Signature", sign(tok.SessionSecret, tok.SessionKey, method, rawURL, date, paramsData))
	req.Header.Set("Accept", "application/json;charset=UTF-8")
	req.Header.Set("Referer", c.webBase)
	req.Header.Set("User-Agent", userAgent)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	var data []byte
	var doErr error
	attempts := 1
	if strings.EqualFold(method, http.MethodGet) {
		attempts = len(tianyiRetryBackoffs) + 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			// Re-sign with fresh date/request-id for each retry.
			date = time.Now().UTC().Format(http.TimeFormat)
			req.Header.Set("Date", date)
			req.Header.Set("X-Request-ID", randomID())
			req.Header.Set("Signature", sign(tok.SessionSecret, tok.SessionKey, method, rawURL, date, paramsData))
			if form != nil {
				req.Body = io.NopCloser(strings.NewReader(form.Encode()))
			}
		}
		resp, err := c.http.Do(req)
		if err != nil {
			doErr = err
			if attempt < attempts-1 && IsTransientError(err) && sleepTianyiRetry(ctx, attempt) {
				continue
			}
			return nil, err
		}
		func() {
			defer resp.Body.Close()
			data, doErr = io.ReadAll(resp.Body)
		}()
		if doErr != nil {
			if attempt < attempts-1 && IsTransientError(doErr) && sleepTianyiRetry(ctx, attempt) {
				continue
			}
			return nil, doErr
		}
		var erronCheck RespErr
		if json.Unmarshal(data, &erronCheck) != nil {
			_ = xml.Unmarshal(data, &erronCheck)
		}
		if erronCheck.HasError() && IsTransientError(&erronCheck) && attempt < attempts-1 {
			if sleepTianyiRetry(ctx, attempt) {
				continue
			}
			return nil, ctx.Err()
		}
		break
	}
	if strings.Contains(string(data), "InvalidSessionKey") || strings.Contains(string(data), "userSessionBO is null") {
		if allowRefresh {
			if err := c.ensureSession(ctx); err != nil {
				return nil, &TokenError{Err: err}
			}
			return c.requestRetry(ctx, method, rawURL, params, form, out, false)
		}
		return nil, &TokenError{Err: errors.New("session expired")}
	}
	var erron RespErr
	if json.Unmarshal(data, &erron) != nil {
		_ = xml.Unmarshal(data, &erron)
	}
	if erron.HasError() {
		return nil, &erron
	}
	if out != nil {
		if err := decodeAny(data, out); err != nil {
			return nil, fmt.Errorf("解析响应失败: %w (body: %.300s)", err, string(data))
		}
	}
	return data, nil
}

func clientSuffix() url.Values {
	v := url.Values{}
	v.Set("clientType", clientPC)
	v.Set("version", version)
	v.Set("channelId", channelID)
	v.Set("rand", fmt.Sprintf("%d_%d", mrand.Int63n(1e5), mrand.Int63n(1e10)))
	return v
}

func sign(sessionSecret, sessionKey, method, rawURL, date, params string) string {
	u, _ := url.Parse(rawURL)
	uri := ""
	if u != nil {
		uri = u.Path
	}
	data := fmt.Sprintf("SessionKey=%s&Operate=%s&RequestURI=%s&Date=%s", sessionKey, method, uri, date)
	if params != "" {
		data += "&params=" + params
	}
	mac := hmac.New(sha1.New, []byte(sessionSecret))
	mac.Write([]byte(data))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

func encryptParams(params Params, sessionSecret string) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	key := sessionSecret
	if len(key) > 16 {
		key = key[:16]
	}
	plain := pkcs7Pad([]byte(b.String()), aes.BlockSize)
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return ""
	}
	enc := make([]byte, len(plain))
	for off := 0; off < len(plain); off += aes.BlockSize {
		block.Encrypt(enc[off:off+aes.BlockSize], plain[off:off+aes.BlockSize])
	}
	return strings.ToUpper(hex.EncodeToString(enc))
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padding := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(padding)}, padding)...)
}

func rsaEncrypt(publicKey, data string) (string, error) {
	block, _ := pem.Decode([]byte(publicKey))
	if block == nil {
		return "", errors.New("invalid public key")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", err
	}
	pub, ok := key.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("not an rsa public key")
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(data))
	if err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(enc)), nil
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func base64Encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
