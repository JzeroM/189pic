package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

type nodeView struct {
	store.TransferNode
	UsageCount int `json:"usageCount"`
}

func (s *Server) nodeViewOf(n store.TransferNode) nodeView {
	c, _ := s.st.TransferNodeUsageCount(n.ID)
	return nodeView{TransferNode: n, UsageCount: c}
}

func cleanNodeURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.TransferNodes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]nodeView, 0, len(list))
	for _, n := range list {
		out = append(out, s.nodeViewOf(n))
	}
	writeJSON(w, out)
}

type nodeInput struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Token     string `json:"token"`
	Remark    string `json:"remark"`
	Enabled   *bool  `json:"enabled"`
	IsDefault bool   `json:"isDefault"`
}

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	var in nodeInput
	if !decodeJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "节点名称不能为空")
		return
	}
	url := cleanNodeURL(in.URL)
	if url == "" || (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://")) {
		writeErr(w, http.StatusBadRequest, "节点地址必须以 http:// 或 https:// 开头")
		return
	}
	if strings.TrimSpace(in.Token) == "" {
		writeErr(w, http.StatusBadRequest, "集成 Token 不能为空")
		return
	}
	en := true
	if in.Enabled != nil {
		en = *in.Enabled
	}
	list, _ := s.st.TransferNodes()
	n := store.TransferNode{
		Name: name, URL: url, Token: strings.TrimSpace(in.Token), Remark: strings.TrimSpace(in.Remark),
		Enabled: en, IsDefault: in.IsDefault || len(list) == 0,
	}
	id, err := s.st.SaveTransferNode(&n)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateCache()
	got, _ := s.st.TransferNode(id)
	// Push the workbench wash settings to the new node (best effort).
	_ = s.pushWashBytesToNodes(normalizeWashBytes(s.st.Config().WashBytes))
	writeJSON(w, map[string]any{"id": id, "node": s.nodeViewOf(*got)})
}

func (s *Server) updateNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	old, err := s.st.TransferNode(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "节点不存在")
		return
	}
	var in nodeInput
	if !decodeJSON(w, r, &in) {
		return
	}
	n := *old
	if name := strings.TrimSpace(in.Name); name != "" {
		n.Name = name
	}
	if url := cleanNodeURL(in.URL); url != "" {
		if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			writeErr(w, http.StatusBadRequest, "节点地址必须以 http:// 或 https:// 开头")
			return
		}
		n.URL = url
	}
	if strings.TrimSpace(in.Token) != "" {
		n.Token = strings.TrimSpace(in.Token)
	}
	if in.Remark != "" || in.Name != "" {
		n.Remark = strings.TrimSpace(in.Remark)
	}
	if in.Enabled != nil {
		n.Enabled = *in.Enabled
	}
	if in.IsDefault {
		n.IsDefault = true
	}
	if _, err := s.st.SaveTransferNode(&n); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateCache()
	s.invalidateBrowseCache("remote|" + strconv.FormatInt(id, 10) + "|")
	got, _ := s.st.TransferNode(id)
	writeJSON(w, map[string]any{"ok": true, "node": s.nodeViewOf(*got)})
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	old, err := s.st.TransferNode(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err := s.st.DeleteTransferNode(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidateGateCache()
	s.invalidateBrowseCache("remote|" + strconv.FormatInt(id, 10) + "|")
	if old.IsDefault {
		if rest, _ := s.st.TransferNodes(); len(rest) > 0 {
			rest[0].IsDefault = true
			_, _ = s.st.SaveTransferNode(&rest[0])
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) testNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	n, err := s.st.TransferNode(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "节点不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	status, raw, err := callNodeRaw(ctx, n, http.MethodGet, "/api/integration/v1/health", nil)
	now := time.Now().Unix()
	if err != nil {
		_ = s.st.UpdateTransferNodeState(id, "offline", now)
		writeErr(w, http.StatusBadRequest, "连接节点失败: "+err.Error())
		return
	}
	switch status {
	case http.StatusOK:
		_ = s.st.UpdateTransferNodeState(id, "online", now)
		writeJSON(w, map[string]any{"ok": true, "status": "online"})
	case http.StatusUnauthorized, http.StatusServiceUnavailable:
		_ = s.st.UpdateTransferNodeState(id, "unauthorized", now)
		writeErr(w, http.StatusBadRequest, "节点 Token 无效: "+strings.TrimSpace(string(raw)))
	default:
		_ = s.st.UpdateTransferNodeState(id, "error", now)
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("节点返回 HTTP %d: %s", status, strings.TrimSpace(string(raw))))
	}
}

func (s *Server) nodeTransferSettingsGet(w http.ResponseWriter, r *http.Request) {
	s.nodeTransferSettingsProxy(w, r, http.MethodGet)
}

func (s *Server) nodeTransferSettingsPut(w http.ResponseWriter, r *http.Request) {
	s.nodeTransferSettingsProxy(w, r, http.MethodPut)
}

func (s *Server) nodeTransferSettingsProxy(w http.ResponseWriter, r *http.Request, method string) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	n, err := s.st.TransferNode(id)
	if err != nil || n == nil {
		writeErr(w, http.StatusNotFound, "节点不存在")
		return
	}
	var body []byte
	if method == http.MethodPut {
		body = readBody(r)
		if len(body) == 0 {
			body = []byte("{}")
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	status, raw, err := callNodeRaw(ctx, n, method, "/api/integration/v1/settings/transfer", body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("连接传输节点「%s」失败: %v", n.Name, err))
		return
	}
	proxyNodeError(w, n, status, raw, nil)
}

// nodeForRequest resolves ?nodeId= or falls back to the default node.
func (s *Server) nodeForRequest(r *http.Request, explicit int64) (*store.TransferNode, error) {
	id := explicit
	if id <= 0 {
		id = parseInt64(r.URL.Query().Get("nodeId"))
	}
	if id > 0 {
		n, err := s.st.TransferNode(id)
		if err != nil || n == nil {
			return nil, errors.New("传输节点不存在")
		}
		if !n.Enabled {
			return nil, fmt.Errorf("传输节点「%s」已禁用", n.Name)
		}
		return n, nil
	}
	n, err := s.st.DefaultTransferNode()
	if err != nil || n == nil {
		return nil, errors.New("尚未配置传输节点，请到设置中添加 VPS 节点")
	}
	if !n.Enabled {
		return nil, fmt.Errorf("默认传输节点「%s」已禁用", n.Name)
	}
	return n, nil
}

func callNodeRaw(ctx context.Context, n *store.TransferNode, method, path string, body []byte) (int, []byte, error) {
	if n == nil {
		return 0, nil, errors.New("节点为空")
	}
	base := strings.TrimRight(strings.TrimSpace(n.URL), "/")
	if base == "" {
		return 0, nil, errors.New("节点地址为空")
	}
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(n.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(n.Token))
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, nil
}

func writeRawPass(w http.ResponseWriter, status int, raw []byte) {
	if status == 0 {
		status = http.StatusOK
	}
	ct := "application/json; charset=utf-8"
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func proxyNodeError(w http.ResponseWriter, n *store.TransferNode, status int, raw []byte, err error) {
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
		if json.Unmarshal(raw, &m) == nil && m["error"] != nil {
			writeErr(w, effStatus, fmt.Sprint(m["error"]))
			return
		}
		writeErr(w, effStatus, fmt.Sprintf("传输节点「%s」返回 HTTP %d", n.Name, status))
		return
	}
	writeRawPass(w, status, raw)
}

func queryInt64(r *http.Request, key string) int64 {
	id, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get(key)), 10, 64)
	return id
}
