package resource

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

func TestExtractShareLinks(t *testing.T) {
	text := `沙丘 2021 4K
夸克：https://pan.quark.cn/s/abc123?pwd=9k8m
备用 pan.quark.cn/s/def456 提取码：1234
重复 https://pan.quark.cn/s/abc123`
	links := ExtractShareLinks(text)
	if len(links) != 2 {
		t.Fatalf("links = %+v", links)
	}
	if links[0].ShareID != "abc123" || links[0].ShareURL != "https://pan.quark.cn/s/abc123" || links[0].Passcode != "9k8m" {
		t.Fatalf("link0 = %+v", links[0])
	}
	if links[1].ShareID != "def456" || links[1].Passcode != "1234" {
		t.Fatalf("link1 = %+v", links[1])
	}
	link, ok := ParseShareLink("https://pan.quark.cn/s/xyz?pwd=abcd", "")
	if !ok || link.ShareID != "xyz" || link.Passcode != "abcd" {
		t.Fatalf("ParseShareLink = %+v ok=%v", link, ok)
	}
	if _, ok := ParseShareLink("https://example.com/s/xyz", ""); ok {
		t.Fatal("non-quark link must not parse")
	}
}

func TestFetchTelegramPublicChannel(t *testing.T) {
	const page = `<!doctype html><html><body>
<div class="tgme_widget_message_wrap">
<div class="tgme_widget_message text_not_supported_wrap js-widget_message" data-post="testchan/101" data-view="message">
  <div class="tgme_widget_message_text js-message_text" dir="auto">沙丘 2021 4K 夸克：<a href="https://pan.quark.cn/s/abc123?pwd=9k8m">https://pan.quark.cn/s/abc123?pwd=9k8m</a></div>
  <div class="tgme_widget_message_footer"><time datetime="2026-01-02T03:04:05+00:00"></time></div>
</div></div>
<div class="tgme_widget_message_wrap">
<div class="tgme_widget_message" data-post="testchan/100">
  <div class="tgme_widget_message_text js-message_text" dir="auto">怪奇物语 S01 1080p
备用 <a href="https://pan.quark.cn/s/def456">点击</a>
提取码：4321</div>
  <time datetime="2026-01-01T10:00:00+00:00"></time>
</div></div>
</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/s/testchan" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	defer srv.Close()
	svc := New(nil)
	cfg, _ := json.Marshal(map[string]any{"channel": "@testchan", "baseUrl": srv.URL, "maxPages": 1})
	src := store.ResourceSource{ID: 1, Name: "TG测试", Type: TypeTelegram, Config: string(cfg)}
	res, err := svc.FetchSource(context.Background(), src, FetchOptions{Now: time.Unix(1700000000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("tg items = %+v", res.Items)
	}
	if res.Items[0].ShareID != "abc123" || res.Items[0].Passcode != "9k8m" || res.Items[0].ExternalID != "tg:testchan/101" {
		t.Fatalf("item0 = %+v", res.Items[0])
	}
	if res.Items[0].PublishedAt == 0 || res.Items[0].Title == "" {
		t.Fatalf("item0 metadata = %+v", res.Items[0])
	}
	if res.Items[1].ShareID != "def456" || res.Items[1].Passcode != "4321" {
		t.Fatalf("item1 = %+v", res.Items[1])
	}
}

func TestFetchTelegramDirectSearchQuery(t *testing.T) {
	var gotPath, gotQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQ = r.URL.Path, r.URL.Query().Get("q")
		_, _ = io.WriteString(w, `<div class="tgme_widget_message" data-post="jnjy_5/15990">
<div class="tgme_widget_message_text js-message_text">【原盘】 大红灯笼高高挂 (1991) 1080P REMUX 链接：<a href="https://pan.quark.cn/s/dfb06155a08d">https://pan.quark.cn/s/dfb06155a08d</a></div>
<time datetime="2026-01-02T03:04:05+00:00"></time></div>`)
	}))
	defer srv.Close()
	svc := New(nil)
	cfg, _ := json.Marshal(map[string]any{"channel": "jnjy_5", "baseUrl": srv.URL, "maxPages": 1})
	src := store.ResourceSource{ID: 1, Name: "TG", Type: TypeTelegram, Config: string(cfg)}
	res, err := svc.FetchSource(context.Background(), src, FetchOptions{Query: "大红灯笼高高挂", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/s/jnjy_5" || gotQ != "大红灯笼高高挂" {
		t.Fatalf("request = %s q=%q", gotPath, gotQ)
	}
	if len(res.Items) != 1 || res.Items[0].ShareID != "dfb06155a08d" || res.Items[0].ExternalID != "tg:jnjy_5/15990" {
		t.Fatalf("search items = %+v", res.Items)
	}
	if !strings.Contains(res.Items[0].Title, "大红灯笼高高挂") {
		t.Fatalf("title = %q", res.Items[0].Title)
	}
}

func TestTelegramProxyScopeAndWebsiteDirect(t *testing.T) {
	proxyHits := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		_, _ = io.WriteString(w, `<div class="tgme_widget_message" data-post="demo/1"><div class="tgme_widget_message_text js-message_text">沙丘 https://pan.quark.cn/s/proxied</div></div>`)
	}))
	defer proxy.Close()
	directHits := 0
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits++
		_, _ = io.WriteString(w, `<html><body>沙丘 https://pan.quark.cn/s/direct1</body></html>`)
	}))
	defer direct.Close()
	svc := New(nil)
	svc.SetProxyResolver(func(sourceType string) string { return proxy.URL })
	tgCfg, _ := json.Marshal(map[string]any{"channel": "demo", "baseUrl": "http://t.me", "maxPages": 1})
	tgRes, err := svc.FetchSource(context.Background(), store.ResourceSource{ID: 1, Type: TypeTelegram, Config: string(tgCfg)}, FetchOptions{Query: "沙丘"})
	if err != nil || len(tgRes.Items) != 1 || proxyHits == 0 {
		t.Fatalf("tg proxy fetch = %+v hits=%d err=%v", tgRes.Items, proxyHits, err)
	}
	before := proxyHits
	htmlCfg, _ := json.Marshal(map[string]any{"searchUrl": direct.URL + "/search?q={query}"})
	htmlRes, err := svc.FetchSource(context.Background(), store.ResourceSource{ID: 2, Type: TypeHTML, Config: string(htmlCfg)}, FetchOptions{Query: "沙丘"})
	if err != nil || len(htmlRes.Items) != 1 || directHits == 0 || proxyHits != before {
		t.Fatalf("website must stay direct: items=%+v direct=%d proxy=%d err=%v", htmlRes.Items, directHits, proxyHits, err)
	}
}

func TestFetchHTMLWithDetailAndQueryTemplate(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			gotQuery = r.URL.Query().Get("q")
			_, _ = io.WriteString(w, `<html><body><article class="item"><h2>沙丘 2021</h2><a href="/detail/1">详情</a></article></body></html>`)
		case "/detail/1":
			_, _ = io.WriteString(w, `<html><head><title>沙丘 2021 4K</title></head><body><p>夸克 https://pan.quark.cn/s/html1 提取码：abcd</p></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc := New(nil)
	cfg, _ := json.Marshal(map[string]any{
		"searchUrl": srv.URL + "/search?q={query}", "itemRegex": `<article class="item">.*?</article>`,
		"titleRegex": `<h2>(.*?)</h2>`, "linkRegex": `href="([^"]+)"`, "followDetail": true,
	})
	src := store.ResourceSource{ID: 2, Name: "站点", Type: TypeHTML, Config: string(cfg)}
	res, err := svc.FetchSource(context.Background(), src, FetchOptions{Query: "沙丘 2021", Now: time.Unix(1700000000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "沙丘 2021" {
		t.Fatalf("query = %q", gotQuery)
	}
	if len(res.Items) != 1 || res.Items[0].ShareID != "html1" || res.Items[0].Passcode != "abcd" || !strings.Contains(res.Items[0].Title, "沙丘") {
		t.Fatalf("html items = %+v", res.Items)
	}
}

func TestFetchRSSAndJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed.xml":
			_, _ = io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>资源</title><item><title>沙丘 2021</title><link>https://example.com/post/1</link><description><![CDATA[<p>夸克 https://pan.quark.cn/s/rss1?pwd=abcd</p>]]></description><pubDate>Fri, 02 Jan 2026 03:04:05 +0000</pubDate></item></channel></rss>`)
		case "/api":
			if r.URL.Query().Get("q") != "怪奇物语" {
				t.Errorf("json query = %q", r.URL.Query().Get("q"))
			}
			_, _ = io.WriteString(w, `{"data":{"list":[{"title":"怪奇物语 S01 1080p","content":"夸克 https://pan.quark.cn/s/json1 提取码：9k8m","url":"/page/1","publishedAt":1700000000}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc := New(nil)
	rssCfg, _ := json.Marshal(map[string]any{"url": srv.URL + "/feed.xml"})
	rssRes, err := svc.FetchSource(context.Background(), store.ResourceSource{ID: 3, Name: "RSS", Type: TypeRSS, Config: string(rssCfg)}, FetchOptions{Query: "沙丘"})
	if err != nil || len(rssRes.Items) != 1 || rssRes.Items[0].ShareID != "rss1" || rssRes.Items[0].Passcode != "abcd" {
		t.Fatalf("rss = %+v err=%v", rssRes.Items, err)
	}
	jsonCfg, _ := json.Marshal(map[string]any{
		"searchUrl": srv.URL + "/api?q={query}", "itemPath": "data.list",
		"titlePath": "title", "contentPath": "content", "urlPath": "url", "timePath": "publishedAt",
	})
	jsonRes, err := svc.FetchSource(context.Background(), store.ResourceSource{ID: 4, Name: "API", Type: TypeJSON, Config: string(jsonCfg)}, FetchOptions{Query: "怪奇物语"})
	if err != nil || len(jsonRes.Items) != 1 || jsonRes.Items[0].ShareID != "json1" || jsonRes.Items[0].Passcode != "9k8m" || jsonRes.Items[0].PublishedAt != 1700000000 {
		t.Fatalf("json = %+v err=%v", jsonRes.Items, err)
	}
}

func TestFetchQQChannelOfficialBot(t *testing.T) {
	var tokenAuth, msgAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["appId"] != "app1" || body["clientSecret"] != "sec1" {
				t.Errorf("token body = %v", body)
			}
			_, _ = io.WriteString(w, `{"access_token":"tok123","expires_in":"7200"}`)
		case "/guilds/G1/channels":
			tokenAuth = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, `[{"id":"C1","name":"资源"},{"id":"C2","name":"备用"}]`)
		case "/channels/C1/messages":
			msgAuth = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, `[{"id":"m1","content":"沙丘 2021 4K https://pan.quark.cn/s/qq1 提取码：abcd","timestamp":"2026-01-02T03:04:05+00:00"}]`)
		case "/channels/C2/messages":
			_, _ = io.WriteString(w, `{"items":[{"id":"m2","content":"怪奇物语 https://pan.quark.cn/s/qq2","timestamp":"1767323045"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc := New(nil)
	cfg, _ := json.Marshal(map[string]any{
		"appId": "app1", "appSecret": "sec1",
		"tokenUrl": srv.URL + "/token", "apiBase": srv.URL, "guildIds": []string{"G1"},
	})
	src := store.ResourceSource{ID: 5, Name: "QQ频道", Type: TypeQQChannel, Config: string(cfg)}
	res, err := svc.FetchSource(context.Background(), src, FetchOptions{Now: time.Unix(1700000000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if tokenAuth != "QQBot tok123" || msgAuth != "QQBot tok123" {
		t.Fatalf("auth = %q / %q", tokenAuth, msgAuth)
	}
	if len(res.Items) != 2 {
		t.Fatalf("qq items = %+v", res.Items)
	}
	if res.Items[0].ShareID != "qq1" || res.Items[0].Passcode != "abcd" || res.Items[0].ExternalID != "qq:C1:m1" {
		t.Fatalf("qq item0 = %+v", res.Items[0])
	}
	if res.Items[1].ShareID != "qq2" || res.Items[1].ExternalID != "qq:C2:m2" {
		t.Fatalf("qq item1 = %+v", res.Items[1])
	}
	filtered, err := svc.FetchSource(context.Background(), src, FetchOptions{Query: "沙丘", Now: time.Unix(1700000000, 0)})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].ShareID != "qq1" {
		t.Fatalf("qq filtered = %+v err=%v", filtered.Items, err)
	}
}

func TestServiceSyncSearchDedupeAndPartialFailure(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/s/demo":
			_, _ = io.WriteString(w, `<div class="tgme_widget_message" data-post="demo/1"><div class="tgme_widget_message_text js-message_text">沙丘 2021 https://pan.quark.cn/s/dup1</div><time datetime="2026-01-02T03:04:05+00:00"></time></div>`)
		case "/api":
			_, _ = io.WriteString(w, `{"items":[{"title":"沙丘 2021 4K","content":"https://pan.quark.cn/s/dup1","url":"https://example.com/p1"},{"title":"沙丘 2021 1080p","content":"https://pan.quark.cn/s/json2","url":"https://example.com/p2"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tgCfg, _ := json.Marshal(map[string]any{"channel": "demo", "baseUrl": srv.URL, "maxPages": 1})
	tgID, err := st.SaveResourceSource(&store.ResourceSource{Name: "TG", Type: TypeTelegram, Config: string(tgCfg), Enabled: true, SyncIntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	jsonCfg, _ := json.Marshal(map[string]any{"searchUrl": srv.URL + "/api?q={query}", "followDetail": false})
	if _, err := st.SaveResourceSource(&store.ResourceSource{Name: "API", Type: TypeJSON, Config: string(jsonCfg), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveResourceSource(&store.ResourceSource{Name: "坏来源", Type: TypeHTML, Config: `{"url":"http://127.0.0.1:1/bad"}`, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	// Search directly without sync/local index.
	res, err := svc.Search(context.Background(), SearchRequest{Query: "沙丘 2021"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("search items = %+v", res.Items)
	}
	var dup *Item
	for i := range res.Items {
		if res.Items[i].ShareID == "dup1" {
			dup = &res.Items[i]
		}
	}
	if dup == nil || len(dup.Sources) != 2 {
		t.Fatalf("dedupe merged item = %+v", dup)
	}
	if len(res.Errors) == 0 {
		t.Fatalf("partial failure error missing: stats=%+v", res.Stats)
	}
	// Source filter restricts results.
	res2, err := svc.Search(context.Background(), SearchRequest{Query: "沙丘", SourceIDs: []int64{tgID}})
	if err != nil || len(res2.Items) != 1 || res2.Items[0].ShareID != "dup1" {
		t.Fatalf("filtered search = %+v err=%v", res2.Items, err)
	}
}
