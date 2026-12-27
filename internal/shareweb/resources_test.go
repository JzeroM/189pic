package shareweb

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func TestResourceSourcesAPIMaskingAndSearch(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	// QQ source secret must be masked in list and preserved when saving edits.
	rec, body := doJSONTest(t, handler, "POST", "/api/resource/sources", `{
		"name":"QQ资源","type":"qqchannel","enabled":true,"syncIntervalMinutes":15,
		"config":{"appId":"app1","appSecret":"sec1","guildIds":["G1"]}
	}`, ck)
	if rec.Code != http.StatusOK || body["id"] == nil {
		t.Fatalf("create qq source = %d %s", rec.Code, rec.Body.String())
	}
	qqID := int64(body["id"].(float64))
	rec, _ = doJSONTest(t, handler, "GET", "/api/resource/sources", ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), maskedSecret) || strings.Contains(rec.Body.String(), `"sec1"`) {
		t.Fatalf("masked source list = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/resource/sources/%d", qqID), `{
		"name":"QQ资源改名","type":"qqchannel","enabled":true,"syncIntervalMinutes":15,
		"config":{"appId":"app1","appSecret":"`+maskedSecret+`","guildIds":["G1"]}
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update qq source = %d %s", rec.Code, rec.Body.String())
	}
	src, err := st.ResourceSource(qqID)
	if err != nil || !strings.Contains(src.Config, `"sec1"`) || strings.Contains(src.Config, maskedSecret) {
		t.Fatalf("secret not preserved: %+v err=%v", src, err)
	}
	// Invalid source validation.
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/sources", `{"name":"x","type":"bad","config":{}}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad type = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/sources", `{"name":"","type":"rss","config":{}}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty name = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/sources", `{"name":"bad","type":"rss","config":[]}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad config = %d", rec.Code)
	}

	// Telegram sync + HTML live search aggregate through the API.
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/s/demo":
			_, _ = io.WriteString(w, `<div class="tgme_widget_message" data-post="demo/7"><div class="tgme_widget_message_text js-message_text">沙丘 2021 4K https://pan.quark.cn/s/tgapi1 提取码：abcd</div><time datetime="2026-01-02T03:04:05+00:00"></time></div>`)
		case "/search":
			_, _ = io.WriteString(w, `<html><body><article class="item"><a href="/s/detail1">沙丘 2021 1080p</a></article></body></html>`)
		case "/s/detail1":
			_, _ = io.WriteString(w, `<html><head><title>沙丘 2021 1080p</title></head><body>https://pan.quark.cn/s/webapi1?pwd=9k8m</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	rec, body = doJSONTest(t, handler, "POST", "/api/resource/sources", fmt.Sprintf(`{
		"name":"TG频道","type":"telegram","enabled":true,"syncIntervalMinutes":30,
		"config":{"channel":"demo","baseUrl":%q,"maxPages":1}
	}`, remote.URL), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create tg source = %d %s", rec.Code, rec.Body.String())
	}
	tgID := int64(body["id"].(float64))
	rec, body = doJSONTest(t, handler, "POST", "/api/resource/sources", fmt.Sprintf(`{
		"name":"资源站","type":"html","enabled":true,"syncIntervalMinutes":30,
		"config":{"searchUrl":%q,"itemRegex":"<article class=\"item\">.*?</article>","linkRegex":"href=\"([^\"]+)\"","followDetail":true}
	}`, remote.URL+"/search?q={query}"), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create html source = %d %s", rec.Code, rec.Body.String())
	}
	// Direct live search works without any prior sync/local index.
	rec, body = doJSONTest(t, handler, "POST", "/api/resource/search", `{"query":"沙丘 2021"}`, ck)
	if rec.Code != http.StatusOK || body["total"].(float64) != 2 {
		t.Fatalf("search api = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "tgapi1") || !strings.Contains(rec.Body.String(), "webapi1") || !strings.Contains(rec.Body.String(), `"media"`) {
		t.Fatalf("search result content = %s", rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/search", `{"query":"  "}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty query = %d", rec.Code)
	}
	// Delete source with purge removes indexed items.
	if rec, _ := doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/resource/sources/%d", tgID), ``, ck); rec.Code != http.StatusOK {
		t.Fatalf("delete source = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "DELETE", "/api/resource/sources/999999", ``, ck); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing source = %d", rec.Code)
	}
}

func TestResourceSearchUIStatic(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-view="resources"`, `id="view-resources"`, `id="resourceQuery"`, `id="resourceSourceFilter"`,
		`id="resourceSearchBtn"`, `id="resourceSourcesBtn"`, `id="resourceSourceModal"`, `id="resourceSourceList"`,
		`id="resTgChannel"`, `id="resHtmlSearchUrl"`, `id="resRssUrl"`, `id="resJsonSearchUrl"`, `id="resQqAppId"`,
		`id="resourceSourceSaveBtn"`, "资源搜索", "来源管理",
		`id="proxyProto"`, `id="proxyHost"`, `id="proxyUseTMDB"`, `id="proxyUseTelegram"`, `id="saveProxyBtn"`,
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("workbench index missing %q", want)
		}
	}
	for _, unwanted := range []string{`id="resourceSourceConfig"`, `id="resourceSourceInterval"`, "metaProxyProto", "metaProxyHost"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("workbench index must not contain %q", unwanted)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"loadResourceSources", "renderResourceSources", "runResourceSearch", "renderResourceSearch",
		"/api/resource/sources", "/api/resource/search", "data-resource-act", "data-resource-src-act",
		"resourceSourceModal", "openShareModal(null, { name: it.title", "copyToClipboard", "RESOURCE_SOURCE_HINTS",
		"buildResourceSourceConfig", "validateResourceSource", "splitResourceList", "proxyUseTMDB", "proxyUseTelegram", "saveProxyBtn",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("workbench app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"resourceSourceConfig", "resourceSourceInterval", "data-resource-src-act=\"sync\"", "先同步 Telegram/QQ"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("workbench app.js must not contain %q", unwanted)
		}
	}
}

func TestResourceProxySettingsAndScope(t *testing.T) {
	srv, st, handler, ck := newTestShareServer(t)
	// Default proxy settings returned.
	rec, body := doJSONTest(t, handler, "GET", "/api/settings", ``, ck)
	if rec.Code != http.StatusOK || body["proxy"] == nil {
		t.Fatalf("settings proxy = %d %s", rec.Code, rec.Body.String())
	}
	// Save global proxy with TMDB and Telegram scopes.
	rec, body = doJSONTest(t, handler, "PUT", "/api/settings", `{"proxy":{"url":"http://127.0.0.1:7890","useForTMDB":true,"useForTelegram":true}}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save proxy = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "GET", "/api/settings", ``, ck)
	pm, _ := body["proxy"].(map[string]any)
	if pm["url"] != "http://127.0.0.1:7890" || pm["useForTMDB"] != true || pm["useForTelegram"] != true {
		t.Fatalf("proxy settings = %v", pm)
	}
	if srv.resourceProxyFor("telegram") != "http://127.0.0.1:7890" {
		t.Fatalf("telegram proxy = %q", srv.resourceProxyFor("telegram"))
	}
	for _, typ := range []string{"html", "rss", "json", "qqchannel"} {
		if got := srv.resourceProxyFor(typ); got != "" {
			t.Fatalf("%s must stay direct, got proxy %q", typ, got)
		}
	}
	if err := st.UpdateConfig(func(c *store.Config) { c.TMDBAPIKey = "key" }); err != nil {
		t.Fatal(err)
	}
	if got := srv.tmdb(); got == nil || got.ProxyURL() != "http://127.0.0.1:7890" {
		t.Fatalf("tmdb proxy = %+v", got)
	}
	// Unchecking scopes makes both direct but keeps URL.
	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{"proxy":{"url":"http://127.0.0.1:7890","useForTMDB":false,"useForTelegram":false}}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save proxy scopes = %d", rec.Code)
	}
	if srv.resourceProxyFor("telegram") != "" {
		t.Fatal("telegram proxy should be off")
	}
	if got := srv.tmdb(); got == nil || got.ProxyURL() != "" {
		t.Fatalf("tmdb proxy should be off: %+v", got)
	}
	// Invalid proxy format/scheme rejected.
	if rec, _ := doJSONTest(t, handler, "PUT", "/api/settings", `{"proxy":{"url":"ftp://127.0.0.1:21"}}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad proxy scheme = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "PUT", "/api/settings", `{"proxy":{"url":"not a url"}}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad proxy url = %d", rec.Code)
	}
	// Legacy metaProxy PUT still migrates to global proxy + TMDB scope.
	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{"metaProxy":"http://127.0.0.1:8888"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy metaProxy = %d %s", rec.Code, rec.Body.String())
	}
	cfg := st.Config()
	if cfg.Proxy.URL != "http://127.0.0.1:8888" || !cfg.Proxy.UseForTMDB || cfg.Proxy.UseForTelegram || cfg.MetaProxy != "" {
		t.Fatalf("legacy proxy config = %+v metaProxy=%q", cfg.Proxy, cfg.MetaProxy)
	}
	// Backend source validation returns friendly errors for required fields.
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/sources", `{"name":"x","type":"html","config":{}}`, ck); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "搜索地址") {
		t.Fatalf("html required validation = %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "POST", "/api/resource/sources", `{"name":"x","type":"qqchannel","config":{"appId":"a"}}`, ck); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "AppSecret") {
		t.Fatalf("qq required validation = %d %s", rec.Code, rec.Body.String())
	}
}

func TestBrowseCacheSingleflightAndRefresh(t *testing.T) {
	srv := &Server{}
	var calls int32
	fn := func(ctx context.Context) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(20 * time.Millisecond)
		return []byte(`["ok"]`), nil
	}
	// Concurrent identical calls coalesce to one upstream request.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := srv.cachedBrowseJSON(context.Background(), "own|1|fid=0", time.Minute, false, fn)
			if err != nil || string(data) != `["ok"]` {
				t.Errorf("cached data=%q err=%v", data, err)
			}
		}()
	}
	wg.Wait()
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("singleflight calls = %d", n)
	}
	// Hit TTL cache.
	if _, err := srv.cachedBrowseJSON(context.Background(), "own|1|fid=0", time.Minute, false, fn); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("ttl cache calls = %d", n)
	}
	// Force refresh bypasses cache.
	if _, err := srv.cachedBrowseJSON(context.Background(), "own|1|fid=0", time.Minute, true, fn); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("refresh calls = %d", n)
	}
	srv.invalidateBrowseCache("own|1|")
	if _, err := srv.cachedBrowseJSON(context.Background(), "own|1|fid=0", time.Minute, false, fn); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&calls); n != 3 {
		t.Fatalf("invalidate calls = %d", n)
	}
}

func TestQuarkAccountTransientStatusAndRetry(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/accounts?scope=local", `{"name":"临时测试账号","cookie":"a=b"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create account = %d %s", rec.Code, rec.Body.String())
	}
	accID := int64(body["account"].(map[string]any)["id"].(float64))
	var calls int32
	alwaysFail := int32(0)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if atomic.LoadInt32(&alwaysFail) == 1 || n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"status":503,"message":"系统繁忙，请稍后重试"}`)
			return
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[],"total":0},"metadata":{"_total":0}}`)
	}))
	defer fake.Close()
	fq := quark.New(quark.Options{Cookie: "a=b"})
	fq.SetTestBase(fake.URL)
	srv.qmu.Lock()
	srv.qclients[accID] = fq
	srv.qmu.Unlock()
	// Transient failures retry and eventually succeed.
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/accounts/%d/test?scope=local", accID), `{}`, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("retry test = %d %s", rec.Code, rec.Body.String())
	}
	acc, _ := srv.st.CloudAccount(accID)
	if acc.Status != "ok" || acc.LastError != "" {
		t.Fatalf("after success = %+v", acc)
	}
	// Persistent transient failure keeps previous ok status and never claims Cookie invalid.
	atomic.StoreInt32(&alwaysFail, 1)
	rec, _ = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/accounts/%d/test?scope=local", accID), `{}`, ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "连接暂时异常") || strings.Contains(rec.Body.String(), "Cookie 无效") {
		t.Fatalf("transient failure = %d %s", rec.Code, rec.Body.String())
	}
	acc, _ = srv.st.CloudAccount(accID)
	if acc.Status != "ok" || !strings.Contains(acc.LastError, "暂时异常") {
		t.Fatalf("transient preserved status = %+v", acc)
	}
}
