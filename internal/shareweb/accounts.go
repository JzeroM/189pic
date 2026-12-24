package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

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
	Scope       string `json:"scope"`
	NodeID      int64  `json:"nodeId,omitempty"`
	NodeName    string `json:"nodeName,omitempty"`
}

func maskAccountUsername(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 4 {
		return s
	}
	if len(s) >= 7 {
		return s[:3] + "****" + s[len(s)-4:]
	}
	return s[:2] + "****" + s[len(s)-2:]
}

func (s *Server) localAccountView(a store.CloudAccount) accountView {
	usage, _ := s.st.CloudAccountUsageCount(a.ID)
	return accountView{
		ID: a.ID, Provider: a.Provider, Name: a.Name, Remark: a.Remark,
		Username: maskAccountUsername(a.Username), Status: a.Status, LastError: a.LastError,
		LastCheckAt: a.LastCheckAt, CreatedAt: a.CreatedAt.Unix(), UpdatedAt: a.UpdatedAt.Unix(),
		UsageCount: usage, HasCookie: strings.TrimSpace(a.Cookie) != "",
		LoggedIn: strings.TrimSpace(a.Cookie) != "", Scope: "local",
	}
}

func (s *Server) accountScopeRequest(r *http.Request) (string, int64, error) {
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := parseInt64(r.URL.Query().Get("nodeId"))
	if scope == "" {
		if nodeID > 0 {
			scope = "node"
		} else {
			scope = "local"
		}
	}
	if scope != "local" && scope != "node" {
		return "", 0, errors.New("scope 仅支持 local / node")
	}
	if scope == "node" {
		n, err := s.nodeForRequest(r, nodeID)
		if err != nil {
			return "", 0, err
		}
		return scope, n.ID, nil
	}
	return scope, 0, nil
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := parseInt64(r.URL.Query().Get("nodeId"))
	if scope == "" && nodeID == 0 {
		s.listAllAccounts(w, r)
		return
	}
	if scope == "" && nodeID > 0 {
		scope = "node"
	}
	if scope == "node" {
		s.proxyAccounts(w, r, nodeID, http.MethodGet, "/api/integration/v1/accounts"+accountProviderQuery(r), nil)
		return
	}
	list, err := s.st.CloudAccounts("local_quark")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]accountView, 0, len(list))
	for _, a := range list {
		out = append(out, s.localAccountView(a))
	}
	writeJSON(w, out)
}

func (s *Server) listAllAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.CloudAccounts("local_quark")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]accountView, 0, len(list)+8)
	for _, a := range list {
		out = append(out, s.localAccountView(a))
	}
	nodes, _ := s.st.TransferNodes()
	type nodeResult struct {
		idx   int
		accts []accountView
		node  store.TransferNode
	}
	results := make([]nodeResult, len(nodes))
	var wg sync.WaitGroup
	for i := range nodes {
		if !nodes[i].Enabled {
			continue
		}
		wg.Add(1)
		go func(idx int, n store.TransferNode) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			status, raw, err := callNodeRaw(ctx, &n, http.MethodGet, "/api/integration/v1/accounts", nil)
			if err != nil || status != http.StatusOK {
				return
			}
			var accts []accountView
			if json.Unmarshal(raw, &accts) != nil {
				return
			}
			for j := range accts {
				accts[j].Scope = "node"
				accts[j].NodeID = n.ID
				accts[j].NodeName = n.Name
			}
			results[idx] = nodeResult{idx: idx, accts: accts, node: n}
		}(i, nodes[i])
	}
	wg.Wait()
	for _, res := range results {
		out = append(out, res.accts...)
	}
	writeJSON(w, out)
}

func accountProviderQuery(r *http.Request) string {
	p := strings.TrimSpace(r.URL.Query().Get("provider"))
	if p == "" {
		return ""
	}
	return "?provider=" + p
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	raw := readBody(r)
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := queryInt64(r, "nodeId")
	if nodeID <= 0 {
		nodeID = extractNodeID(raw)
	}
	if scope == "" {
		if nodeID > 0 {
			scope = "node"
		} else {
			// Peek JSON to support {"scope":"node","nodeId":...}
			var probe struct {
				Scope  string `json:"scope"`
				NodeID int64  `json:"nodeId"`
			}
			_ = json.Unmarshal(raw, &probe)
			if probe.Scope != "" {
				scope = strings.ToLower(probe.Scope)
			}
			if nodeID <= 0 {
				nodeID = probe.NodeID
			}
		}
	}
	if scope == "node" {
		n, err := s.nodeForRequest(r, nodeID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.proxyToNode(w, r, n.ID, http.MethodPost, "/api/integration/v1/accounts", raw)
		return
	}
	var in struct {
		Name    string `json:"name"`
		Remark  string `json:"remark"`
		Cookie  string `json:"cookie"`
		Enabled *bool  `json:"enabled"`
	}
	if json.Unmarshal(raw, &in) != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "账号名称不能为空")
		return
	}
	a := store.CloudAccount{Provider: "local_quark", Name: name, Remark: strings.TrimSpace(in.Remark), Cookie: strings.TrimSpace(in.Cookie)}
	id, err := s.st.SaveCloudAccount(&a)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.st.CloudAccount(id)
	writeJSON(w, map[string]any{"id": id, "account": s.localAccountView(*got)})
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	raw := readBody(r)
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := queryInt64(r, "nodeId")
	if nodeID <= 0 {
		nodeID = extractNodeID(raw)
	}
	if scope == "" && nodeID > 0 {
		scope = "node"
	}
	if scope == "node" {
		n, err := s.nodeForRequest(r, nodeID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.proxyToNode(w, r, n.ID, http.MethodPut, fmt.Sprintf("/api/integration/v1/accounts/%d", id), raw)
		return
	}
	old, err := s.st.CloudAccount(id)
	if err != nil || old.Provider != "local_quark" {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	var in struct {
		Name   string `json:"name"`
		Remark string `json:"remark"`
		Cookie string `json:"cookie"`
	}
	if json.Unmarshal(raw, &in) != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	a := *old
	if name := strings.TrimSpace(in.Name); name != "" {
		a.Name = name
	}
	if in.Remark != "" || in.Name != "" {
		a.Remark = strings.TrimSpace(in.Remark)
	}
	if c := strings.TrimSpace(in.Cookie); c != "" {
		a.Cookie = c
		a.Status = ""
		a.LastError = ""
	}
	if _, err := s.st.SaveCloudAccount(&a); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if old.Cookie != a.Cookie && id == s.localDefaultID {
		_ = s.st.UpdateConfig(func(c *store.Config) { c.QuarkCookie = a.Cookie })
	}
	s.invalidateQuarkAccount(id)
	got, _ := s.st.CloudAccount(id)
	writeJSON(w, map[string]any{"ok": true, "account": s.localAccountView(*got)})
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := queryInt64(r, "nodeId")
	if scope == "" && nodeID > 0 {
		scope = "node"
	}
	if scope == "node" {
		n, err := s.nodeForRequest(r, nodeID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.proxyToNode(w, r, n.ID, http.MethodDelete, fmt.Sprintf("/api/integration/v1/accounts/%d", id), nil)
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil || a.Provider != "local_quark" {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	if n, _ := s.st.CloudAccountUsageCount(id); n > 0 {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("账号仍被 %d 个分享任务引用，请先修改关联任务", n))
		return
	}
	if err := s.st.DeleteCloudAccount(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if id == s.localDefaultID {
		_ = s.st.UpdateConfig(func(c *store.Config) { c.QuarkCookie = "" })
	}
	s.invalidateQuarkAccount(id)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) testAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	nodeID := queryInt64(r, "nodeId")
	if scope == "" && nodeID > 0 {
		scope = "node"
	}
	if scope == "node" {
		n, err := s.nodeForRequest(r, nodeID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.proxyToNode(w, r, n.ID, http.MethodPost, fmt.Sprintf("/api/integration/v1/accounts/%d/test", id), []byte(`{}`))
		return
	}
	a, err := s.st.CloudAccount(id)
	if err != nil || a.Provider != "local_quark" {
		writeErr(w, http.StatusNotFound, "账号不存在")
		return
	}
	q := s.QuarkFor(id)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		writeErr(w, http.StatusBadRequest, "夸克账号未配置 Cookie")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	entries, err := q.List(ctx, quark.DriveRoot)
	if err != nil {
		_ = s.st.UpdateCloudAccountState(id, "error", err.Error(), 0)
		writeErr(w, http.StatusBadRequest, "夸克 Cookie 无效: "+err.Error())
		return
	}
	_ = s.st.UpdateCloudAccountState(id, "ok", "", 0)
	writeJSON(w, map[string]any{"ok": true, "entries": len(entries)})
}

func (s *Server) proxyAccounts(w http.ResponseWriter, r *http.Request, nodeID int64, method, path string, body []byte) {
	n, err := s.nodeForRequest(r, nodeID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	status, raw, err := callNodeRaw(ctx, n, method, path, body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("连接传输节点「%s」失败: %v", n.Name, err))
		return
	}
	if status >= 400 {
		effStatus := status
		if status == http.StatusUnauthorized || status == http.StatusServiceUnavailable {
			effStatus = http.StatusBadGateway
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			// Keep captcha payload/status details for the UI.
			if m["captcha"] != nil {
				writeRespJSON(w, effStatus, m)
				return
			}
			if m["error"] != nil {
				writeErr(w, effStatus, fmt.Sprint(m["error"]))
				return
			}
		}
		writeErr(w, effStatus, fmt.Sprintf("传输节点「%s」返回 HTTP %d", n.Name, status))
		return
	}
	// Mark returned node-scoped accounts with scope for UI clarity.
	var arr []map[string]any
	if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
		for _, m := range arr {
			m["scope"] = "node"
		}
		if b, err := json.Marshal(arr); err == nil {
			writeRawPass(w, status, b)
			return
		}
	}
	writeRawPass(w, status, raw)
}

func (s *Server) accountTianyiLogin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	raw := readBody(r)
	nodeID := queryInt64(r, "nodeId")
	if nodeID <= 0 {
		nodeID = extractNodeID(raw)
	}
	s.proxyAccounts(w, r, nodeID, http.MethodPost, fmt.Sprintf("/api/integration/v1/accounts/%d/tianyi/login", id), raw)
}

func (s *Server) accountTianyiQRStart(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	raw := readBody(r)
	nodeID := queryInt64(r, "nodeId")
	if nodeID <= 0 {
		nodeID = extractNodeID(raw)
	}
	s.proxyAccounts(w, r, nodeID, http.MethodPost, fmt.Sprintf("/api/integration/v1/accounts/%d/tianyi/qr/start", id), raw)
}

func (s *Server) accountTianyiQRPoll(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	raw := readBody(r)
	nodeID := queryInt64(r, "nodeId")
	if nodeID <= 0 {
		nodeID = extractNodeID(raw)
	}
	s.proxyAccounts(w, r, nodeID, http.MethodPost, fmt.Sprintf("/api/integration/v1/accounts/%d/tianyi/qr/poll", id), raw)
}

func writeRespJSON(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	writeRawPass(w, status, b)
}
