package shareweb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/resource"
	"github.com/JzeroM/189pic/internal/store"
)

const maskedSecret = "••••••"

func isSensitiveKey(k string) bool {
	k = strings.ToLower(k)
	return strings.Contains(k, "secret") || strings.Contains(k, "password") ||
		strings.Contains(k, "cookie") || strings.Contains(k, "token") ||
		strings.Contains(k, "authorization")
}

func maskAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveKey(k) {
				if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
					out[k] = maskedSecret
				} else {
					out[k] = val
				}
				continue
			}
			out[k] = maskAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = maskAny(val)
		}
		return out
	default:
		return v
	}
}

func restoreMaskedAny(oldV, newV any) any {
	oldMap, oldOK := oldV.(map[string]any)
	newMap, newOK := newV.(map[string]any)
	if !oldOK || !newOK {
		return newV
	}
	out := make(map[string]any, len(newMap))
	for k, nv := range newMap {
		ov := oldMap[k]
		if isSensitiveKey(k) {
			if s, ok := nv.(string); ok && (s == "" || s == maskedSecret) {
				if oldS, ok2 := ov.(string); ok2 && oldS != "" {
					out[k] = oldS
					continue
				}
				if s == maskedSecret {
					out[k] = ""
					continue
				}
			}
		}
		if _, isMap := nv.(map[string]any); isMap {
			out[k] = restoreMaskedAny(ov, nv)
			continue
		}
		out[k] = nv
	}
	return out
}

func parseConfigObject(raw json.RawMessage) (map[string]any, error) {
	out := map[string]any{}
	if len(strings.TrimSpace(string(raw))) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("配置必须是 JSON 对象")
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

func resourceSourceView(src store.ResourceSource, count int) resource.SourceView {
	view := resource.SourceView{ResourceSource: src, Items: count}
	cfg := map[string]any{}
	if strings.TrimSpace(src.Config) != "" {
		if err := json.Unmarshal([]byte(src.Config), &cfg); err == nil {
			view.Config = maskAny(cfg).(map[string]any)
		}
	}
	if view.Config == nil {
		view.Config = map[string]any{}
	}
	return view
}

func validateResourceSourceConfig(typ string, cfg map[string]any) error {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := cfg[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	switch typ {
	case resource.TypeTelegram:
		if str("channel") == "" {
			return errors.New("请填写 Telegram 频道用户名或链接")
		}
	case resource.TypeHTML:
		if str("searchUrl", "url") == "" {
			return errors.New("请填写资源网站搜索地址")
		}
	case resource.TypeRSS:
		if str("url", "searchUrl") == "" {
			return errors.New("请填写 Feed 地址或搜索地址模板")
		}
	case resource.TypeJSON:
		if str("searchUrl", "url") == "" {
			return errors.New("请填写 JSON 接口请求地址")
		}
	case resource.TypeQQChannel:
		if str("appId") == "" {
			return errors.New("请填写 QQ 机器人 AppID")
		}
		if str("appSecret") == "" {
			return errors.New("请填写 QQ 机器人 AppSecret")
		}
	}
	return nil
}

func (s *Server) resourceSourceInput(r *http.Request, id int64) (*store.ResourceSource, error) {
	var in struct {
		Name                string          `json:"name"`
		Type                string          `json:"type"`
		Enabled             bool            `json:"enabled"`
		SyncIntervalMinutes int             `json:"syncIntervalMinutes"`
		Config              json.RawMessage `json:"config"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		return nil, errors.New("请求格式错误")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errors.New("来源名称不能为空")
	}
	typ := strings.ToLower(strings.TrimSpace(in.Type))
	switch typ {
	case resource.TypeTelegram, resource.TypeHTML, resource.TypeRSS, resource.TypeJSON, resource.TypeQQChannel:
	default:
		return nil, fmt.Errorf("不支持的来源类型: %s", in.Type)
	}
	cfgObj, err := parseConfigObject(in.Config)
	if err != nil {
		return nil, err
	}
	if id > 0 {
		old, err := s.st.ResourceSource(id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, sql.ErrNoRows
			}
			return nil, err
		}
		oldCfg := map[string]any{}
		_ = json.Unmarshal([]byte(old.Config), &oldCfg)
		cfgObj = restoreMaskedAny(oldCfg, cfgObj).(map[string]any)
	}
	if err := validateResourceSourceConfig(typ, cfgObj); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(cfgObj)
	if err != nil {
		return nil, err
	}
	interval := in.SyncIntervalMinutes
	if interval <= 0 {
		interval = 30
	}
	if interval > 7*24*60 {
		interval = 7 * 24 * 60
	}
	return &store.ResourceSource{
		ID: id, Name: name, Type: typ, Enabled: in.Enabled,
		Config: string(raw), SyncIntervalMinutes: interval,
	}, nil
}

func (s *Server) listResourceSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.st.ResourceSources()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	counts, _ := s.st.ResourceItemCounts()
	out := make([]resource.SourceView, 0, len(sources))
	for _, src := range sources {
		out = append(out, resourceSourceView(src, counts[src.ID]))
	}
	writeJSON(w, out)
}

func (s *Server) createResourceSource(w http.ResponseWriter, r *http.Request) {
	src, err := s.resourceSourceInput(r, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.st.SaveResourceSource(src)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	view := resourceSourceView(*src, 0)
	writeJSON(w, map[string]any{"ok": true, "id": id, "source": view})
}

func (s *Server) updateResourceSource(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	src, err := s.resourceSourceInput(r, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "来源不存在")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.st.SaveResourceSource(src); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "来源不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	view := resourceSourceView(*src, 0)
	writeJSON(w, map[string]any{"ok": true, "source": view})
}

func (s *Server) deleteResourceSource(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	purge := r.URL.Query().Get("purge") != "0"
	if err := s.st.DeleteResourceSource(id, purge); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "来源不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) testResourceSource(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	src, err := s.st.ResourceSource(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "来源不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if err := s.resource.TestSource(ctx, *src); err != nil {
		writeErr(w, http.StatusBadRequest, "连接测试失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "message": "连接测试成功"})
}

func (s *Server) syncResourceSource(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	outcome, err := s.resource.SyncSource(ctx, id)
	if err != nil && errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "来源不存在")
		return
	}
	writeJSON(w, outcome)
}

func (s *Server) searchResources(w http.ResponseWriter, r *http.Request) {
	var req resource.SearchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.resource.Search(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, res)
}
