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

// TestPerJobFileParallelUI pins that the transfer module web UI is read-only:
// task creation/editing moved to the workbench, so job form fields are gone.
func TestPerJobFileParallelUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"jobFileParallel", `id="addJobBtn"`, `id="jobModal"`, "新建任务"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("transfer index.html must not contain job creation UI %q", unwanted)
		}
	}
	for _, want := range []string{"任务监控", "只读", "工作台"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "$('#jobFileParallel')") || strings.Contains(string(js), "openJobModal") {
		t.Fatal("transfer app.js must not reference the removed job editor")
	}
}

// TestFileQueueUI pins the read-only expandable per-job file queue: status
// tabs with counts remain, while stop/resume/run/edit/delete actions moved to
// the workbench and must not be present here.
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
		"ensureLastItems",
		"defaultQueueTab",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"data-action=\"stop-file\"", "data-action=\"resume-file\"", "data-action=\"run\"", "data-action=\"stop\"", "data-action=\"edit\"", "data-action=\"delete\"", "/api/jobs/${id}/run"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js must not contain job control action %q", unwanted)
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

func TestTransferSettingsRemovedNetworkAndWashConfig(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"quarkCookie", "tianyiUsername", "tianyiPassword", "saveWashBtn", "washEnabled", "washBytes", "qrLoginBtn", "loginTianyiBtn", "qrModal"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("transfer index.html must not contain legacy setting %q", unwanted)
		}
	}
	for _, moved := range []string{"跨设备转存接口", "独立部署的转存模块", "本页不再配置网盘凭证", "maxConn", "minFreeMemMB", "memBudgetMB", "readConcurrency", "streamWindow", "downLimitKbps", "upLimitKbps", "failCooldownMinutes", "saveGeneralBtn"} {
		if strings.Contains(string(html), moved) {
			t.Fatalf("transfer index.html must not contain moved setting/copy %q", moved)
		}
	}
	for _, want := range []string{
		"控制台接口", "工作台（控制台）通过该 Token 连接本传输模块", "管理本传输模块使用的夸克和天翼账号",
		"用于本节点传输任务的源目录浏览、下载和源文件清理；支持添加多个账号。",
		"用于本节点传输任务的上传、CAS 生成和目标目录浏览；每个账号独立登录，支持添加多个账号。",
		"Cookie 不会回显", "登录态仅保存在本传输模块", "添加后使用天翼云盘 App 扫码登录", "请使用天翼云盘 App 扫码登录",
		`id="tianyiQRRefreshBtn"`, `id="tianyiQRBox"`, `id="accountTianyiHint"`,
		"账号管理", `id="addQuarkAccountBtn"`, `id="addTianyiAccountBtn"`, `id="quarkAccounts"`, `id="tianyiAccounts"`, `id="accountModal"`, `id="tianyiLoginModal"`, `id="confirmModal"`,
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"/api/quark/test", "/api/tianyi/login", "/api/tianyi/qr/", "saveQuarkBtn", "loginTianyiBtn", "saveWashBtn", "saveGeneralBtn", "confirm(", "prompt(", "alert(", "accountUsername", "accountPassword", "tianyiCaptcha", "tianyiLoginUsername", "tianyiLoginPassword"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js must not contain legacy call %q", unwanted)
		}
	}
	for _, want := range []string{"loadAccounts", "renderAccounts", "openAccountModal", "openTianyiLogin", "uiConfirm", "/api/accounts/${id}/default", "设为默认", "添加夸克账号", "添加天翼账号", "还没有夸克账号", "还没有天翼账号"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("transfer app.js missing %q", want)
		}
	}
}

func TestIncludeRulesUI(t *testing.T) {
	// Job editing fields moved to the workbench; the transfer monitor still
	// displays the include rules of existing jobs.
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(html), "jobIncludeRules") {
		t.Fatal("transfer index.html must not contain job editing fields")
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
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
func TestTransferSettingsPageOnlyKeepsNodeLocalItems(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"控制台接口", "integrationToken", "修改管理密码", "changePwdBtn"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer settings page missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"streamWindow", "memBudgetMB", "maxConn", "readConcurrency", "saveGeneralBtn"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js still references moved setting %q", unwanted)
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
	for _, want := range []string{`id="integrationToken"`, `id="generateIntegrationTokenBtn"`, "外部追更"} {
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
	for _, want := range []string{"/api/integration/token", "externalProgress"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	if strings.Contains(string(js), "/api/shares") || strings.Contains(string(js), "/api/rename/preview") {
		t.Fatal("transfer UI must not embed the standalone share module")
	}
}

func TestRetryStateUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"retrying: '等待重试'", "f.status === 'retrying'", "statuses: ['running', 'paused', 'retrying']"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("retry state UI missing %q", want)
		}
	}
}
