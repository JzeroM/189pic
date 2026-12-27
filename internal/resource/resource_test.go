package resource

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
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
  <div class="tgme_widget_message_text js-message_text" dir="auto">沙丘 2021 4K #科幻 夸克：<a href="https://pan.quark.cn/s/abc123?pwd=9k8m">https://pan.quark.cn/s/abc123?pwd=9k8m</a></div>
  <div class="tgme_widget_message_photo" style="background-image:url('https://cdn.example.com/poster.jpg')"></div>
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
	it := res.Items[0]
	if it.ShareID != "abc123" || it.Passcode != "9k8m" || it.ExternalID != "tg:testchan/101" {
		t.Fatalf("item0 = %+v", it)
	}
	if len(it.Tags) != 1 || it.Tags[0] != "科幻" || len(it.Images) != 1 || it.Images[0] != "https://cdn.example.com/poster.jpg" {
		t.Fatalf("item0 tags/images = %+v", it)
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

func TestTelegramProxyScope(t *testing.T) {
	proxyHits := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		_, _ = io.WriteString(w, `<div class="tgme_widget_message" data-post="demo/1"><div class="tgme_widget_message_text js-message_text">沙丘 https://pan.quark.cn/s/proxied</div></div>`)
	}))
	defer proxy.Close()
	svc := New(nil)
	svc.SetProxyResolver(func(sourceType string) string { return proxy.URL })
	tgCfg, _ := json.Marshal(map[string]any{"channel": "demo", "baseUrl": "http://t.me", "maxPages": 1})
	tgRes, err := svc.FetchSource(context.Background(), store.ResourceSource{ID: 1, Type: TypeTelegram, Config: string(tgCfg)}, FetchOptions{Query: "沙丘"})
	if err != nil || len(tgRes.Items) != 1 || proxyHits == 0 {
		t.Fatalf("tg proxy fetch = %+v hits=%d err=%v", tgRes.Items, proxyHits, err)
	}
}

func TestServiceSearchRelevanceIncludeExcludeCacheAndPartialFailure(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = io.WriteString(w, `
<div class="tgme_widget_message" data-post="demo/1"><div class="tgme_widget_message_text js-message_text">大红灯笼高高挂 1991 1080p 原盘 https://pan.quark.cn/s/hit1</div><time datetime="2026-01-02T03:04:05+00:00"></time></div>
<div class="tgme_widget_message" data-post="demo/2"><div class="tgme_widget_message_text js-message_text">无关电影 2020 预告 https://pan.quark.cn/s/miss1</div><time datetime="2026-01-03T03:04:05+00:00"></time></div>
<div class="tgme_widget_message" data-post="demo/3"><div class="tgme_widget_message_text js-message_text">大红灯笼高高挂 预告片 https://pan.quark.cn/s/trailer1</div><time datetime="2026-01-03T03:04:05+00:00"></time></div>`)
	}))
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tgCfg, _ := json.Marshal(map[string]any{"channel": "demo", "baseUrl": srv.URL, "maxPages": 1})
	tgID, _ := st.SaveResourceSource(&store.ResourceSource{Name: "TG", Type: TypeTelegram, Config: string(tgCfg), Enabled: true})
	badCfg, _ := json.Marshal(map[string]any{"channel": "bad", "baseUrl": "http://127.0.0.1:1", "maxPages": 1})
	_, _ = st.SaveResourceSource(&store.ResourceSource{Name: "坏频道", Type: TypeTelegram, Config: string(badCfg), Enabled: true})
	svc := New(st)
	res, err := svc.Search(context.Background(), SearchRequest{Query: "大红灯笼高高挂 1991"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ShareID != "hit1" || len(res.Errors) == 0 {
		t.Fatalf("search res items=%+v errors=%v", res.Items, res.Errors)
	}
	before := atomic.LoadInt32(&calls)
	res2, err := svc.Search(context.Background(), SearchRequest{Query: "大红灯笼高高挂 1991"})
	if err != nil || len(res2.Items) != 1 || atomic.LoadInt32(&calls) != before {
		t.Fatalf("cache miss: calls=%d before=%d res=%+v err=%v", calls, before, res2, err)
	}
	_, _ = svc.Search(context.Background(), SearchRequest{Query: "大红灯笼高高挂 1991", Refresh: true})
	if atomic.LoadInt32(&calls) <= before {
		t.Fatal("refresh must bypass cache")
	}
	res3, _ := svc.Search(context.Background(), SearchRequest{Query: "大红灯笼高高挂", SourceIDs: []int64{tgID}, Exclude: []string{"预告"}})
	if len(res3.Items) != 1 || res3.Items[0].ShareID != "hit1" {
		t.Fatalf("exclude filter res=%+v", res3.Items)
	}
	res4, _ := svc.Search(context.Background(), SearchRequest{Query: "大红灯笼高高挂", Include: []string{"不存在关键词"}})
	if len(res4.Items) != 0 {
		t.Fatalf("include filter res=%+v", res4.Items)
	}
}
