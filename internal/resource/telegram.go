package resource

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

type telegramConfig struct {
	Channel  string            `json:"channel"`
	MaxPages int               `json:"maxPages,omitempty"`
	BaseURL  string            `json:"baseUrl,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
}

var (
	reTgMsgOpen      = regexp.MustCompile(`(?s)<div[^>]*\bdata-post="([^"]+)"[^>]*>`)
	reTgText         = regexp.MustCompile(`(?s)class="[^"]*tgme_widget_message_text[^"]*"[^>]*>(.*?)</div>`)
	reTgHref         = regexp.MustCompile(`(?i)href="([^"]+)"`)
	reTgTime         = regexp.MustCompile(`(?i)<time[^>]*datetime="([^"]+)"`)
	reTgPreviewTitle = regexp.MustCompile(`(?s)class="[^"]*tgme_widget_message_link_preview[^"]*"[^>]*>.*?class="[^"]*link_preview_title[^"]*"[^>]*>(.*?)</div>`)
	reTGChannel      = regexp.MustCompile(`^[A-Za-z0-9_]{2,64}$`)
	reTgImage        = regexp.MustCompile(`(?i)background-image:url\('([^']+)'\)|<img[^>]+src="([^"]+)"`)
	reTgTag          = regexp.MustCompile(`#([^\s#<>"'，。；、]+)`)
)

func (s *Service) fetchTelegram(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	var cfg telegramConfig
	if err := decodeConfig(src, &cfg); err != nil {
		return Result{}, err
	}
	channel := strings.TrimSpace(cfg.Channel)
	channel = strings.TrimPrefix(channel, "@")
	if strings.Contains(channel, "t.me/") {
		if i := strings.LastIndex(channel, "t.me/"); i >= 0 {
			channel = channel[i+5:]
		}
	}
	channel = strings.TrimRight(strings.TrimSpace(channel), "/")
	if !reTGChannel.MatchString(channel) {
		return Result{}, fmt.Errorf("Telegram 频道用户名无效（仅支持公开频道字母数字下划线）: %q", cfg.Channel)
	}
	client, err := newHTTPClient(s.proxyFor(TypeTelegram))
	if err != nil {
		return Result{}, err
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "https://t.me"
	}
	maxPages := cfg.MaxPages
	if maxPages <= 0 {
		maxPages = 2
	}
	if maxPages > 10 {
		maxPages = 10
	}
	headers := map[string]string{"Accept": "text/html,application/xhtml+xml"}
	for k, v := range cfg.Headers {
		headers[k] = v
	}
	out := make([]store.ResourceItem, 0, 32)
	seenMsg := map[string]bool{}
	before := int64(0)
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	query := strings.TrimSpace(opts.Query)
	for page := 0; page < maxPages; page++ {
		u := base + "/s/" + url.PathEscape(channel)
		params := url.Values{}
		if query != "" {
			params.Set("q", query)
		}
		if before > 0 {
			params.Set("before", strconv.FormatInt(before, 10))
		}
		if encoded := params.Encode(); encoded != "" {
			u += "?" + encoded
		}
		raw, status, err := s.doRequest(ctx, client, "GET", u, headers, nil)
		if err != nil {
			return Result{}, fmt.Errorf("抓取 Telegram 频道失败: %w", err)
		}
		if status < 200 || status >= 300 {
			return Result{}, fmt.Errorf("抓取 Telegram 频道失败: %v", responseError(status, raw))
		}
		msgs, minID := parseTelegramPage(string(raw), channel, now)
		if len(msgs) == 0 {
			break
		}
		added := 0
		for _, msg := range msgs {
			if msg.Post == "" || seenMsg[msg.Post] {
				continue
			}
			seenMsg[msg.Post] = true
			added++
			links := ExtractShareLinks(msg.Content)
			if len(links) == 0 {
				continue
			}
			title := msg.Title
			if title == "" {
				title = channel
			}
			for _, link := range links {
				out = append(out, store.ResourceItem{
					SourceID: src.ID, ExternalID: "tg:" + msg.Post,
					Title: title, Snippet: SnippetFromText(msg.Content),
					PageURL: msg.PageURL, ShareURL: link.ShareURL,
					ShareID: link.ShareID, Passcode: link.Passcode,
					PublishedAt: msg.PublishedAt, Tags: msg.Tags, Images: msg.Images,
				})
			}
			if opts.Limit > 0 && len(out) >= opts.Limit {
				return Result{Items: out[:opts.Limit]}, nil
			}
		}
		if added == 0 || minID <= 0 || minID == before {
			break
		}
		before = minID
	}
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return Result{Items: out}, nil
}

type telegramMessage struct {
	Post        string
	Title       string
	Content     string
	PageURL     string
	PublishedAt int64
	Tags        []string
	Images      []string
}

func parseTelegramPage(page, channel string, now time.Time) ([]telegramMessage, int64) {
	locs := reTgMsgOpen.FindAllStringSubmatchIndex(page, -1)
	if len(locs) == 0 {
		return nil, 0
	}
	out := make([]telegramMessage, 0, len(locs))
	var minID int64
	for i, loc := range locs {
		start := loc[0]
		end := len(page)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		block := page[start:end]
		post := strings.TrimSpace(string(page[loc[2]:loc[3]]))
		if post == "" {
			continue
		}
		msg := telegramMessage{Post: post, PageURL: "https://t.me/" + post}
		if slash := strings.LastIndex(post, "/"); slash >= 0 {
			if id, err := strconv.ParseInt(post[slash+1:], 10, 64); err == nil {
				if minID == 0 || id < minID {
					minID = id
				}
			}
		}
		textRaw := ""
		if m := reTgText.FindStringSubmatch(block); len(m) > 1 {
			textRaw = m[1]
		}
		textPlain := StripHTML(textRaw)
		previewTitle := ""
		if m := reTgPreviewTitle.FindStringSubmatch(block); len(m) > 1 {
			previewTitle = StripHTML(m[1])
		}
		if textPlain != "" {
			msg.Title = TitleFromText(textPlain, previewTitle)
			if msg.Title == "" {
				msg.Title = previewTitle
			}
		} else {
			msg.Title = previewTitle
		}
		if msg.Title == "" {
			msg.Title = channel
		}
		// Include all hrefs so links hidden behind anchor text are still found.
		hrefs := make([]string, 0, 4)
		for _, hm := range reTgHref.FindAllStringSubmatch(block, -1) {
			if len(hm) > 1 {
				hrefs = append(hrefs, html.UnescapeString(hm[1]))
			}
		}
		msg.Content = strings.TrimSpace(StripHTML(block) + " " + strings.Join(hrefs, " "))
		if msg.Content == "" {
			msg.Content = strings.Join(hrefs, " ")
		}
		if m := reTgTime.FindStringSubmatch(block); len(m) > 1 {
			if t, err := time.Parse(time.RFC3339, html.UnescapeString(m[1])); err == nil {
				msg.PublishedAt = t.Unix()
			}
		}
		if msg.PublishedAt == 0 {
			msg.PublishedAt = now.Unix()
		}
		tagSeen := map[string]bool{}
		for _, tm := range reTgTag.FindAllStringSubmatch(textPlain, -1) {
			if len(tm) > 1 && !tagSeen[tm[1]] {
				tagSeen[tm[1]] = true
				msg.Tags = append(msg.Tags, tm[1])
			}
		}
		imgSeen := map[string]bool{}
		for _, im := range reTgImage.FindAllStringSubmatch(block, -1) {
			u := ""
			if len(im) > 1 && im[1] != "" {
				u = html.UnescapeString(im[1])
			} else if len(im) > 2 && im[2] != "" {
				u = html.UnescapeString(im[2])
			}
			if strings.HasPrefix(u, "http") && !imgSeen[u] {
				imgSeen[u] = true
				msg.Images = append(msg.Images, u)
			}
		}
		out = append(out, msg)
	}
	return out, minID
}
