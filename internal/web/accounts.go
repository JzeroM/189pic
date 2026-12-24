package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

type accountView struct {
	ID          int64  `json:"id"`
	Provider    string `json:"provider"`
	Name        string `json:"name"`
	Remark      string `json:"remark"`
	Username    string `json:"username,omitempty"`
	Status      string `json:"status"`
	LastError   string `json:"lastError,omitempty"`
	LastCheckAt int64  `json:"lastCheckAt"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
	UsageCount  int    `json:"usageCount"`
	HasCookie   bool   `json:"hasCookie"`
	HasPassword bool   `json:"hasPassword"`
	HasToken    bool   `json:"hasToken"`
	LoggedIn    bool   `json:"loggedIn"`
}

func maskUsername(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 4 {
		return s
	}
	if len(s) >= 7 {
		return s[:3] + "****" + s[len(s)-4:]
	}
	return s[:2] + "****" + s[len(s)-2:]
}

func accountViewOf(st *store.Store, a store.CloudAccount) accountView {
	usage, _ := st.CloudAccountUsageCount(a.ID)
	v := accountView{
		ID: a.ID, Provider: a.Provider, Name: a.Name, Remark: a.Remark,
		Username: maskUsername(a.Username), Status: a.Status, LastError: a.LastError,
		LastCheckAt: a.LastCheckAt, CreatedAt: a.CreatedAt.Unix(), UpdatedAt: a.UpdatedAt.Unix(),
		UsageCount: usage, HasCookie: strings.TrimSpace(a.Cookie) != "",
		HasPassword: strings.TrimSpace(a.Password) != "", HasToken: a.Token != nil,
	}
	if a.Provider == "tianyi" {
		v.LoggedIn = a.Token != nil && strings.TrimSpace(a.Token.SessionKey) != "" && a.Status != "error"
		if v.LoggedIn && v.Status == "" {
			v.Status = "logged_in"
		}
	} else {
		v.LoggedIn = strings.TrimSpace(a.Cookie) != ""
	}
	return v
}

func (s *Server) integrationAccounts(w http.ResponseWriter, r *http.Request) {
	provider := strings.TrimSpace(r.URL.Query().Get("provider"))
	list, err := s.st.CloudAccounts(provider)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]accountView, 0, len(list))
	for _, a := range list {
		if a.Provider != "quark" && a.Provider != "tianyi" {
			continue
		}
		out = append(out, accountViewOf(s.st, a))
	}
	writeJSON(w, out)
}

type accountInput struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Remark   string `json:"remark"`
	Cookie   string `json:"cookie"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func normalizeAccountProvider(p string) (string, error) {
	p = strings.ToLower(strings.TrimSpace(p))
	if p != "quark" && p != "tianyi" {
		return "", errors.New("账号类型仅支持 quark / tianyi")
	}
	return p, nil
}

func (s *Server) integrationCreateAccount(w http.ResponseWriter, r *http.Request) {
	var in accountInput
	if !decodeJSON(w, r, &in) {
		return
	}
	provider, err := normalizeAccountProvider(in.Provider)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "账号名称不能为空")
		return
	}
	a := store.CloudAccount{Provider: provider, Name: name, Remark: strings.TrimSpace(in.Remark)}
	switch provider {
	case "quark":
		a.Cookie = strings.TrimSpace(in.Cookie)
		if a.Cookie == "" {
			writeErr(w, http.StatusBadRequest, "夸克 Cookie 不能为空")
			return
		}
	case "tianyi":
		a.Username = strings.TrimSpace(in.Username)
		a.Password = in.Password
		if a.Username == "" {
			writeErr(w, http.StatusBadRequest, "天翼账号不能为空")
			return
		}
		a.Status = "logged_out"
	}
	id, err := s.st.SaveCloudAccount(&a)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.CloudAccount(id)
	writeJSON(w, map[string]any{"id": id, "account": accountViewOf(s.st, *got)})
}

func (s *Server) integrationUpdateAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	old, err := s.st.CloudAccount(id)
	if err != nil || (old.Provider != "quark" && old.Provider != "tianyi") {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	var in accountInput
	if !decodeJSON(w, r, &in) {
		return
	}
	a := *old
	if name := strings.TrimSpace(in.Name); name != "" {
		a.Name = name
	}
	if in.Remark != "" || in.Name != "" {
		a.Remark = strings.TrimSpace(in.Remark)
	}
	if old.Provider == "quark" {
		if strings.TrimSpace(in.Cookie) != "" {
			a.Cookie = strings.TrimSpace(in.Cookie)
			a.Status = ""
			a.LastError = ""
		}
	} else {
		changed := false
		if strings.TrimSpace(in.Username) != "" {
			a.Username = strings.TrimSpace(in.Username)
			a.Token = nil
			a.Status = "logged_out"
			changed = true
		}
		if in.Password != "" {
			a.Password = in.Password
			a.Token = nil
			a.Status = "logged_out"
			changed = true
		}
		if changed {
			_ = s.st.ClearCloudAccountTianyiToken(id)
		}
	}
	if _, err := s.st.SaveCloudAccount(&a); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if old.Provider == "tianyi" && a.Status == "logged_out" && a.Token == nil {
		_ = s.st.ClearCloudAccountTianyiToken(id)
	}
	s.engine.InvalidateAccountClients(id)
	got, _ := s.st.CloudAccount(id)
	writeJSON(w, map[string]any{"ok": true, "account": accountViewOf(s.st, *got)})
}

func (s *Server) integrationDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil || (a.Provider != "quark" && a.Provider != "tianyi") {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	if n, _ := s.st.CloudAccountUsageCount(id); n > 0 {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("账号仍被 %d 个任务引用，请先修改关联任务", n))
		return
	}
	if err := s.st.DeleteCloudAccount(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.engine.InvalidateAccountClients(id)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) integrationTestAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	switch a.Provider {
	case "quark":
		q := s.engine.QuarkForAccount(id)
		if q == nil || strings.TrimSpace(q.Cookie()) == "" {
			writeErr(w, http.StatusBadRequest, "夸克账号未配置 Cookie")
			return
		}
		entries, err := q.List(ctx, quark.DriveRoot)
		if err != nil {
			_ = s.st.UpdateCloudAccountState(id, "error", err.Error(), 0)
			writeErr(w, http.StatusBadRequest, "夸克 Cookie 无效: "+err.Error())
			return
		}
		cap, _ := q.Capacity(ctx)
		_ = s.st.UpdateCloudAccountState(id, "ok", "", 0)
		resp := map[string]any{"ok": true, "entries": len(entries)}
		if cap != nil {
			resp["total"] = cap.Total
			resp["used"] = cap.Used
		}
		writeJSON(w, resp)
	case "tianyi":
		c := s.engine.TianyiForAccount(id)
		if c == nil || !c.LoggedIn() {
			writeErr(w, http.StatusBadRequest, "天翼账号尚未登录")
			return
		}
		if err := c.KeepAlive(ctx); err != nil {
			_ = s.st.UpdateCloudAccountState(id, "error", err.Error(), 0)
			writeErr(w, http.StatusBadRequest, "天翼会话无效: "+err.Error())
			return
		}
		_ = s.st.UpdateCloudAccountState(id, "logged_in", "", 0)
		writeJSON(w, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusBadRequest, "不支持的账号类型")
	}
}

func (s *Server) integrationTianyiLogin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil || a.Provider != "tianyi" {
		writeErr(w, http.StatusNotFound, "天翼账号不存在")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Captcha  string `json:"captcha"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Username) == "" {
		req.Username = a.Username
	}
	if req.Password == "" {
		req.Password = a.Password
	}
	if req.Username == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "请输入天翼账号和密码")
		return
	}
	s.acctMu.Lock()
	pa := s.pwdAuths[id]
	if pa == nil || pa.username != req.Username || pa.password != req.Password {
		client := cloud189.New(cloud189.Options{
			Username: req.Username, Password: req.Password,
			OnToken: func(t cloud189.Token) {
				_ = s.st.SetCloudAccountTianyiToken(id, t)
				_ = s.st.UpdateCloudAccountState(id, "logged_in", "", 0)
			},
		})
		pa = &passwordAuth{client: client, username: req.Username, password: req.Password}
		s.pwdAuths[id] = pa
	}
	client := pa.client
	s.acctMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := client.Login(ctx, strings.TrimSpace(req.Captcha)); err != nil {
		var capErr *cloud189.CaptchaRequired
		if errors.As(err, &capErr) {
			_ = s.st.UpdateCloudAccountState(id, "need_captcha", "请输入验证码", 0)
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{
				"error": "请输入验证码", "captcha": capErr.Image,
			})
			return
		}
		s.acctMu.Lock()
		delete(s.pwdAuths, id)
		s.acctMu.Unlock()
		_ = s.st.UpdateCloudAccountState(id, "error", err.Error(), 0)
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.acctMu.Lock()
	delete(s.pwdAuths, id)
	s.acctMu.Unlock()
	a.Username = req.Username
	a.Password = req.Password
	if tok := client.Token(); tok != nil {
		a.Token = tok
	}
	a.Status = "logged_in"
	a.LastError = ""
	_, _ = s.st.SaveCloudAccount(a)
	s.engine.SetTianyiAccountClient(id, client)
	name := req.Username
	if tok := client.Token(); tok != nil && tok.LoginName != "" {
		name = tok.LoginName
	}
	writeJSON(w, map[string]any{"ok": true, "account": name})
}

func (s *Server) integrationTianyiQRStart(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil || a.Provider != "tianyi" {
		writeErr(w, http.StatusNotFound, "天翼账号不存在")
		return
	}
	client := cloud189.New(cloud189.Options{
		Username: a.Username, Password: a.Password, Token: a.Token,
		OnToken: func(t cloud189.Token) {
			_ = s.st.SetCloudAccountTianyiToken(id, t)
			_ = s.st.UpdateCloudAccountState(id, "logged_in", "", 0)
		},
	})
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	image, err := client.StartQRLogin(ctx)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.acctMu.Lock()
	s.qrAuths[id] = client
	s.acctMu.Unlock()
	writeJSON(w, map[string]any{"image": image})
}

func (s *Server) integrationTianyiQRPoll(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.acctMu.Lock()
	client := s.qrAuths[id]
	s.acctMu.Unlock()
	if client == nil {
		writeErr(w, http.StatusBadRequest, "二维码已失效，请重新获取")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	state, err := client.PollQRLogin(ctx)
	if err != nil {
		s.acctMu.Lock()
		delete(s.qrAuths, id)
		s.acctMu.Unlock()
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"status": state.Status, "message": state.Message, "error": err.Error(),
		})
		return
	}
	switch state.Status {
	case "success":
		a, _ := s.st.CloudAccount(id)
		if a != nil {
			if state.Account != "" {
				a.Username = state.Account
			}
			if tok := client.Token(); tok != nil {
				a.Token = tok
			}
			a.Status = "logged_in"
			a.LastError = ""
			_, _ = s.st.SaveCloudAccount(a)
		}
		s.acctMu.Lock()
		delete(s.qrAuths, id)
		s.acctMu.Unlock()
		s.engine.SetTianyiAccountClient(id, client)
	case "expired":
		s.acctMu.Lock()
		delete(s.qrAuths, id)
		s.acctMu.Unlock()
		_ = s.st.UpdateCloudAccountState(id, "logged_out", "二维码已过期", 0)
	}
	writeJSON(w, state)
}

// Keep encoding/json imported for compatibility with older Go vet checks.
var _ = json.Valid

// syncLegacyDefaultAccounts mirrors legacy VPS settings (single Quark cookie /
// single Tianyi login) into the default account rows so jobs migrated to
// account ids keep working when settings are changed from the old UI/API.
func (s *Server) syncLegacyDefaultAccounts(syncQuark, syncTianyi bool) error {
	cfg := s.st.Config()
	if syncQuark && strings.TrimSpace(cfg.QuarkCookie) != "" {
		list, _ := s.st.CloudAccounts("quark")
		if len(list) > 0 {
			_ = s.st.SetCloudAccountQuarkCookie(list[0].ID, cfg.QuarkCookie)
		} else {
			_, _ = s.st.SaveCloudAccount(&store.CloudAccount{Provider: "quark", Name: "默认夸克账号", Remark: "从旧配置迁移", Cookie: cfg.QuarkCookie})
		}
	}
	if syncTianyi {
		list, _ := s.st.CloudAccounts("tianyi")
		if len(list) > 0 {
			a := list[0]
			if cfg.TianyiToken == nil {
				_ = s.st.ClearCloudAccountTianyiToken(a.ID)
			}
			a.Username = cfg.TianyiUsername
			a.Password = cfg.TianyiPassword
			a.Token = cfg.TianyiToken
			a.Status = ""
			if cfg.TianyiToken != nil {
				a.Status = "logged_in"
			}
			_, _ = s.st.SaveCloudAccount(&a)
		} else if strings.TrimSpace(cfg.TianyiUsername) != "" {
			st := "logged_out"
			if cfg.TianyiToken != nil {
				st = "logged_in"
			}
			_, _ = s.st.SaveCloudAccount(&store.CloudAccount{Provider: "tianyi", Name: "默认天翼账号", Remark: "从旧配置迁移", Username: cfg.TianyiUsername, Password: cfg.TianyiPassword, Token: cfg.TianyiToken, Status: st})
		}
	}
	return nil
}
