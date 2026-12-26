package resource

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

type qqConfig struct {
	AppID      string   `json:"appId"`
	AppSecret  string   `json:"appSecret"`
	TokenURL   string   `json:"tokenUrl,omitempty"`
	APIBase    string   `json:"apiBase,omitempty"`
	GuildIDs   []string `json:"guildIds,omitempty"`
	ChannelIDs []string `json:"channelIds,omitempty"`
	Limit      int      `json:"limit,omitempty"`
}

func (s *Service) fetchQQToken(ctx context.Context, cfg qqConfig, proxy string) (string, error) {
	appID := strings.TrimSpace(cfg.AppID)
	secret := strings.TrimSpace(cfg.AppSecret)
	if appID == "" || secret == "" {
		return "", fmt.Errorf("QQ频道来源缺少 appId 或 appSecret")
	}
	client, err := newHTTPClient(proxy)
	if err != nil {
		return "", err
	}
	tokenURL := strings.TrimSpace(cfg.TokenURL)
	if tokenURL == "" {
		tokenURL = "https://bots.qq.com/app/getAppAccessToken"
	}
	body, _ := json.Marshal(map[string]any{"appId": appID, "clientSecret": secret})
	raw, status, err := s.doRequest(ctx, client, "POST", tokenURL, map[string]string{"Content-Type": "application/json"}, body)
	if err != nil {
		return "", fmt.Errorf("获取 QQ 机器人 Token 失败: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("获取 QQ 机器人 Token 失败: %v", responseError(status, raw))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("QQ Token 响应解析失败: %w", err)
	}
	token := firstJSONString(out, "access_token", "accessToken", "token")
	if token == "" {
		return "", fmt.Errorf("QQ Token 响应缺少 access_token")
	}
	return token, nil
}

func (s *Service) fetchQQChannel(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	var cfg qqConfig
	if err := decodeConfig(src, &cfg); err != nil {
		return Result{}, err
	}
	client, err := newHTTPClient("")
	if err != nil {
		return Result{}, err
	}
	token, err := s.fetchQQToken(ctx, cfg, "")
	if err != nil {
		return Result{}, err
	}
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if apiBase == "" {
		apiBase = "https://api.sgroup.qq.com"
	}
	headers := map[string]string{"Authorization": "QQBot " + token, "Content-Type": "application/json"}
	channelIDs := make([]string, 0, len(cfg.ChannelIDs)+4)
	seenCh := map[string]bool{}
	addChannel := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seenCh[id] {
			seenCh[id] = true
			channelIDs = append(channelIDs, id)
		}
	}
	for _, id := range cfg.ChannelIDs {
		addChannel(id)
	}
	for _, gid := range cfg.GuildIDs {
		gid = strings.TrimSpace(gid)
		if gid == "" {
			continue
		}
		raw, status, err := s.doRequest(ctx, client, "GET", apiBase+"/guilds/"+url.PathEscape(gid)+"/channels", headers, nil)
		if err != nil {
			return Result{}, fmt.Errorf("获取 QQ 频道子频道失败: %w", err)
		}
		if status < 200 || status >= 300 {
			return Result{}, fmt.Errorf("获取 QQ 频道子频道失败: %v", responseError(status, raw))
		}
		var arr []map[string]any
		if err := json.Unmarshal(raw, &arr); err != nil {
			var wrap map[string]any
			if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
				return Result{}, fmt.Errorf("QQ 子频道响应解析失败: %w", err)
			}
			for _, e := range listFromJSONMap(wrap) {
				if m, ok := e.(map[string]any); ok {
					arr = append(arr, m)
				}
			}
		}
		for _, ch := range arr {
			addChannel(firstJSONString(ch, "id", "channel_id", "channelId"))
		}
	}
	if len(channelIDs) == 0 {
		return Result{}, fmt.Errorf("QQ频道来源缺少 guildIds 或 channelIds")
	}
	limit := cfg.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	out := make([]store.ResourceItem, 0, 32)
	maxResults := opts.Limit
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 200
	}
	for _, chID := range channelIDs {
		if len(out) >= maxResults {
			break
		}
		msgURL := apiBase + "/channels/" + url.PathEscape(chID) + "/messages?limit=" + strconv.Itoa(limit)
		raw, status, err := s.doRequest(ctx, client, "GET", msgURL, headers, nil)
		if err != nil {
			return Result{}, fmt.Errorf("获取 QQ 子频道消息失败: %w", err)
		}
		if status < 200 || status >= 300 {
			return Result{}, fmt.Errorf("获取 QQ 子频道消息失败: %v", responseError(status, raw))
		}
		msgs := parseQQMessages(raw)
		for idx, msg := range msgs {
			if len(out) >= maxResults {
				break
			}
			content := firstJSONString(msg, "content", "text", "message")
			var extras []string
			if atts, ok := msg["attachments"].([]any); ok {
				for _, a := range atts {
					if am, ok := a.(map[string]any); ok {
						if u := firstJSONString(am, "url", "filename", "name"); u != "" {
							extras = append(extras, u)
						}
					}
				}
			}
			// Some QQ message payloads carry a direct share URL field.
			if u := firstJSONString(msg, "share_url", "shareUrl", "url"); u != "" {
				extras = append(extras, u)
			}
			allText := strings.TrimSpace(content + " " + strings.Join(extras, " "))
			links := ExtractShareLinks(allText)
			if len(links) == 0 {
				continue
			}
			msgID := firstJSONString(msg, "id", "message_id", "messageId")
			if msgID == "" {
				msgID = fmt.Sprintf("%d", idx)
			}
			ts := parseTimeValue(firstJSONString(msg, "timestamp", "time", "created_at"))
			if ts == 0 {
				ts = now.Unix()
			}
			title := TitleFromText(content, src.Name)
			if strings.TrimSpace(opts.Query) != "" && !matchQuery(content+" "+allText, opts.Query) {
				continue
			}
			for _, lk := range links {
				out = append(out, store.ResourceItem{
					SourceID: src.ID, ExternalID: "qq:" + chID + ":" + msgID,
					Title: title, Snippet: SnippetFromText(allText),
					PageURL: "", ShareURL: lk.ShareURL, ShareID: lk.ShareID,
					Passcode: lk.Passcode, PublishedAt: ts,
				})
			}
		}
	}
	return Result{Items: out}, nil
}

func listFromJSONMap(m map[string]any) []any {
	for _, k := range []string{"items", "messages", "data", "list", "records"} {
		if arr, ok := m[k].([]any); ok {
			return arr
		}
	}
	return nil
}

func parseQQMessages(raw []byte) []map[string]any {
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	var wrap map[string]any
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil
	}
	out := make([]map[string]any, 0)
	for _, e := range listFromJSONMap(wrap) {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
