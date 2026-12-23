package web

import (
	"strings"
	"testing"
)

// TestMobileResponsiveUI pins the mobile-browser adaptation: the viewport meta
// and the responsive breakpoints must stay present so the console stays usable
// on phones.
func TestMobileResponsiveUI(t *testing.T) {
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"@media (max-width: 900px)",
		"@media (max-width: 560px)",
		"grid-template-columns: 1fr",
	} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing mobile rule %q", want)
		}
	}

	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), "name=\"viewport\"") {
		t.Fatal("index.html missing viewport meta for mobile")
	}
}

// TestParallelFilesProgressUI pins the per-file live progress rendering:
// the overview "running now" card and the run-detail modal still render every
// file inline, while the running job card must not — the expandable file queue
// replaced that inline list.
func TestParallelFilesProgressUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"function renderFiles(files)",
		"renderFiles(live.files)",
		"renderFiles(a.files)",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	if strings.Contains(string(js), "renderFiles(j.live.files)") {
		t.Fatal("running job card must not inline renderFiles(j.live.files); use the file queue")
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".file-rows", ".file-row", ".progress.thin", ".file-row-meta"} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing %q", want)
		}
	}
}

// TestThemeUI pins the light/dark theme: the no-flash head script, the toggle
// button, the localStorage key and the system-preference fallback.
func TestThemeUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"localStorage.getItem('q2t-theme')",
		"prefers-color-scheme: dark",
		"setAttribute('data-theme'",
		"id=\"themeToggle\"",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"localStorage.setItem('q2t-theme'",
		"window.matchMedia('(prefers-color-scheme: dark)')",
		"currentTheme()",
		"#themeToggle",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), `[data-theme="dark"]`) {
		t.Fatal("style.css missing dark theme overrides")
	}
}

// TestPerJobFileParallelUI pins the per-job parallel-file field (removed from
// the global settings form) and its payload normalisation.
func TestPerJobFileParallelUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"jobFileParallel", "并行文件数", "min=\"1\"", "默认 4"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "$('#fileParallel')") {
		t.Fatal("app.js must not reference the removed global #fileParallel input")
	}
	for _, want := range []string{
		"$('#jobFileParallel').value = job && job.fileParallel ? job.fileParallel : 4",
		"fileParallel: Math.max(1, Math.floor(Number($('#jobFileParallel').value)) || 4)",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

// TestFileQueueUI pins the expandable per-job file queue: status tabs with
// counts, the single-file stop button and the empty-state message.
func TestFileQueueUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"data-action=\"toggle-queue\"",
		"展开文件队列",
		"收起文件队列",
		"data-action=\"queue-tab\"",
		"进行中",
		"等待中",
		"暂无该状态文件",
		"data-action=\"stop-file\"",
		"停止中…",
		"`/api/jobs/${id}/files/stop`",
		"data-action=\"resume-file\"",
		"`/api/jobs/${id}/files/resume`",
		"data-action=\"resume\"",
		"data-action=\"fresh\"",
		"从头开始",
		"ensureLastItems",
		"defaultQueueTab",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".job-queue", ".queue-tabs", ".queue-tab", ".file-stop-btn", ".file-resume-btn", ".badge.paused"} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing %q", want)
		}
	}
}

func TestWashSettingsUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"washEnabled", "washBytes", "saveWashBtn", "洗码（改文件指纹防秒传）", "首次启用洗码或修改尾巴长度后"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"washEnabled: $('#washEnabled').checked", "washBytes: Number($('#washBytes').value) || 4096"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

func TestIncludeRulesUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"jobIncludeRules",
		"文件名包含规则",
		"英文分号 ; 分隔",
		"区分大小写",
		"不匹配的视频不传输、不生成 CAS、不删除夸克源",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"$('#jobIncludeRules').value = job ? (job.includeRules || '') : ''",
		"includeRules: $('#jobIncludeRules').value",
		"j.includeRules ? `<span>🔎 包含：${esc(j.includeRules)}</span>` : ''",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

// TestFilePhaseLabelsUI pins the extra file phases: preparation, link fetch
// and retry back-off each get a label, and a running file that stops updating
// shows the per-file stall badge next to its speeds.
func TestFilePhaseLabelsUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"prepare: '🔍 准备中'",
		"link: '🔗 获取直链'",
		"retry: '⏳ 退避重试'",
		"⚠ 停滞·重试中",
		"f.stalled",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	// Both renderers must honour the flag: the overview card rows and the
	// expandable file queue.
	if strings.Count(string(js), "f.stalled") < 2 {
		t.Fatal("both renderFiles and renderQueueRow must render the stall badge")
	}
}

// TestMaxConnSettingUI: the connection budget keeps its customisation entry
// (env > web setting > default 64) and the placeholder documents the new
// default instead of the old 16 that the per-job parallel count outgrew.
func TestMaxConnSettingUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), `id="maxConn"`) {
		t.Fatal("index.html must keep the 最大并发连接 input")
	}
	if !strings.Contains(string(html), "默认 64") {
		t.Fatal("index.html maxConn placeholder must document the default 64")
	}
	if strings.Contains(string(html), "默认 16") {
		t.Fatal("index.html still documents the stale default 16")
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"maxConn: Number($('#maxConn').value) || 0", "$('#maxConn').value = s.maxConn || ''"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

// TestFileQueueMobileUI pins the phone adaptation of the file queue (phones
// could not use it: the meta line truncated the queue hint / retry reasons,
// long names squeezed to a few characters, and 100+ rows made the card
// endless) plus the scroll-preservation against the 4s full re-render.
func TestFileQueueMobileUI(t *testing.T) {
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		// 队列限高内滚（桌面 420px / 手机 60vh）
		"max-height: 420px; overflow-y: auto;",
		".job-queue { max-height: 60vh; }",
		// 文件名拿满整行再省略
		".file-row-head .file-name { font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; min-width: 0; }",
		// 手机端：提示/失败原因换行可见（单行省略会截掉关键信息）
		".file-row-meta { white-space: normal; overflow: visible; text-overflow: clip; line-height: 1.5; }",
		".file-row-head { flex-wrap: wrap; row-gap: 4px; }",
	} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing %q", want)
		}
	}

	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		// 队列容器带任务标识 + 重渲染时保存/恢复滚动位置
		`<div class="job-queue" data-qid="${job.id}">`,
		"qScrolls[q.dataset.qid]",
		"window.scrollTo(0, pageY)",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

// TestTransferIntegrationUI pins the transfer-side external gate UI: the
// integration token card replaces the removed TMDB/Douban settings card.
func TestTransferIntegrationUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="integrationToken"`, `id="generateIntegrationTokenBtn"`, `id="jobExternalGate"`, "外部追更"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	if strings.Contains(string(html), "metaGating") || strings.Contains(string(html), "tmdbApiKey") || strings.Contains(string(html), "doubanCookie") {
		t.Fatal("transfer UI must not contain old TMDB/Douban metadata gating controls")
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/api/integration/token", "externalGate: $('#jobExternalGate').checked", "externalProgress"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	if strings.Contains(string(js), "/api/shares") || strings.Contains(string(js), "/api/rename/preview") {
		t.Fatal("transfer UI must not embed the standalone share module")
	}
}
