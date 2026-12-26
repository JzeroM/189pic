package shareweb

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	rec, body = doJSONTest(t, handler, "POST", fmt.Sprintf("/api/resource/sources/%d/sync", tgID), ``, ck)
	if rec.Code != http.StatusOK || body["status"] != "success" || body["inserted"].(float64) != 1 {
		t.Fatalf("sync tg = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/resource/sources", fmt.Sprintf(`{
		"name":"资源站","type":"html","enabled":true,"syncIntervalMinutes":30,
		"config":{"searchUrl":%q,"itemRegex":"<article class=\"item\">.*?</article>","linkRegex":"href=\"([^\"]+)\"","followDetail":true}
	}`, remote.URL+"/search?q={query}"), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create html source = %d %s", rec.Code, rec.Body.String())
	}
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
		`id="resourceSourceConfig"`, `id="resourceSourceSaveBtn"`, "资源搜索", "来源管理",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("workbench index missing %q", want)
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
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("workbench app.js missing %q", want)
		}
	}
}
