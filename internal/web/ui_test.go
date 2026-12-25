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

// TestTransferRunUIRemoved pins that run records and live/recent run lists
// moved to the workbench; the transfer module only keeps capacity/stats/speed
// test on its overview page.
func TestTransferRunUIRemoved(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{`data-view="runs"`, `id="view-runs"`, `id="runsList"`, `id="runModal"`, `id="activeList"`, `id="recentRuns"`, "任务监控"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("transfer index.html must not contain run UI %q", unwanted)
		}
	}
	for _, want := range []string{`id="quarkCard"`, `id="tianyiCard"`, `id="statFiles"`, `id="statBytes"`, `id="statRuns"`, `id="speedTestBtn"`, `id="uptime"`} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer index.html missing overview item %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"const modalStack = []", "syncModalStack", "topModal"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"function renderFiles", "function renderActive", "function renderRecentRuns", "function openRun", "function refreshRun", "function appendLogs", "/api/runs", "/api/logs", "runTimer", "runModal"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js must not contain removed run UI %q", unwanted)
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
		`data-view="backup"`, `id="view-backup"`, `id="backupExportBtn"`, `id="backupImportFile"`, `id="backupDavUrl"`, `id="backupDavEnabled"`, `id="davDirModal"`,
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
	for _, want := range []string{"工作台"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer index.html missing %q", want)
		}
	}
	for _, unwanted := range []string{`data-view="jobs"`, `id="view-jobs"`, `id="jobsList"`, "任务监控"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("transfer index.html must not contain job monitor %q", unwanted)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"$('#jobFileParallel')", "openJobModal", "loadJobs", "renderJobs", "expandedJobs", "FILE_QUEUE_TABS", "renderFileQueue", "renderQueueRow", "data-action=\"toggle-queue\"", "data-action=\"queue-tab\""} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js must not reference removed job monitor/editor %q", unwanted)
		}
	}
}

// TestFileQueueUI pins that the task monitor and its file queue were removed
// from the transfer module and migrated to the workbench.
func TestFileQueueUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"toggle-queue", "queue-tab", "FILE_QUEUE_TABS", "renderFileQueue", "ensureLastItems", "defaultQueueTab", "当前任务监控", "任务监控"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js must not contain removed queue code %q", unwanted)
		}
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{".job-queue", ".queue-tabs", ".queue-tab", ".file-stop-btn", ".file-resume-btn"} {
		if strings.Contains(string(css), unwanted) {
			t.Fatalf("transfer style.css must not retain queue-only style %q", unwanted)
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
	// Job editing fields moved to the workbench; transfer monitor was removed.
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(html), "jobIncludeRules") {
		t.Fatal("transfer index.html must not contain job editing fields")
	}
}

// TestTransferNoRunRemnants pins that no run-modal/log-only styling or hooks
// remain in the transfer UI script.
func TestTransferNoRunRemnants(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"renderRunItems", "appendLogs", "loadRuns", "runFilter", "recentRuns", "activeList", "speedBadge", "phaseLabel"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("transfer app.js still references removed run UI %q", unwanted)
		}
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

// TestFileQueueMobileUI pins that transfer-side queue DOM hooks are gone;
// the workbench owns the migrated queue and pagination UI.
func TestFileQueueMobileUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "data-qid=") || strings.Contains(string(js), "qScrolls") {
		t.Fatal("transfer app.js must not keep job queue scroll hooks")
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
	for _, want := range []string{"/api/integration/token"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	if strings.Contains(string(js), "externalProgress") {
		t.Fatal("transfer app.js must not render removed job monitor external progress")
	}
	if strings.Contains(string(js), "/api/shares") || strings.Contains(string(js), "/api/rename/preview") {
		t.Fatal("transfer UI must not embed the standalone share module")
	}
}

func TestBackupRestoreUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"备份还原", `data-view="backup"`, `id="backupExportBtn"`, `id="backupImportBtn"`, `id="backupDavBrowseBtn"`,
		`id="backupDavEnabled"`, `id="backupDavMode"`, `id="backupDavDir"`, `id="backupDavRetention"`,
		`id="saveBackupDavBtn"`, `id="testBackupDavBtn"`, `id="syncBackupDavBtn"`, `id="backupDavStatus"`,
		`id="davDirModal"`, `id="davDirList"`, `id="davDirPick"`, `id="davMkdirBtn"`, "备份内含账号 Cookie、Token、密码哈希与 WebDAV 密码",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("transfer index.html missing backup UI %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/api/backup/export", "/api/backup/import", "/api/backup/webdav", "backupFormPayload", "loadBackupState",
		"/api/backup/webdav/test", "/api/backup/webdav/list", "/api/backup/webdav/mkdir", "/api/backup/webdav/sync",
		"loadDavDir", "renderDavDir", "导入并还原备份", "管理密码重新登录",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("transfer app.js missing backup logic %q", want)
		}
	}
}
