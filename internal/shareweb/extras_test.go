package shareweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestWorkbenchTransferExtrasProxy(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	f := &fakeNode{name: "vps1", goodTok: "tok1", jobs: []map[string]any{{"id": 1, "name": "任务1"}}}
	srv := f.server(t)
	nid := addNodeAPI(t, handler, ck, "节点1", srv.URL, "tok1")

	// Reset records proxy.
	rec, _ := doJSONTest(t, handler, "POST", fmt.Sprintf("/api/transfer/jobs/1/forget?nodeId=%d", nid), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("forget proxy = %d %s", rec.Code, rec.Body.String())
	}
	// Logs proxy.
	rec, body := doJSONTest(t, handler, "GET", fmt.Sprintf("/api/transfer/jobs/1/logs?nodeId=%d&runId=5&since=0", nid), ``, ck)
	if rec.Code != http.StatusOK || body["last"].(float64) != 1 || !strings.Contains(rec.Body.String(), "测试日志") {
		t.Fatalf("logs proxy = %d %s", rec.Code, rec.Body.String())
	}
	// Snapshot aggregate across nodes carries nodeId/nodeName.
	rec, _ = doJSONTest(t, handler, "GET", "/api/transfer/snapshots", ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodeName":"节点1"`) || !strings.Contains(rec.Body.String(), `"jobName":"快照任务"`) {
		t.Fatalf("snapshots aggregate = %d %s", rec.Code, rec.Body.String())
	}
	var snaps []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &snaps)
	if len(snaps) != 1 || int64(snaps[0]["nodeId"].(float64)) != nid {
		t.Fatalf("snapshots = %v", snaps)
	}
	rec, _ = doJSONTest(t, handler, "GET", fmt.Sprintf("/api/transfer/snapshots?nodeId=%d", nid), ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodeName":"节点1"`) {
		t.Fatalf("snapshots by node = %d %s", rec.Code, rec.Body.String())
	}
	// Detail and delete by node.
	rec, _ = doJSONTest(t, handler, "GET", fmt.Sprintf("/api/transfer/snapshots/9?nodeId=%d", nid), ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sourcePath":"/a"`) {
		t.Fatalf("snapshot detail = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "DELETE", fmt.Sprintf("/api/transfer/snapshots/9?nodeId=%d", nid), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := doJSONTest(t, handler, "GET", "/api/transfer/snapshots/9", ``, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("snapshot detail without node = %d", rec.Code)
	}
	f.mu.Lock()
	calls := strings.Join(f.calls, "\n")
	f.mu.Unlock()
	if !strings.Contains(calls, "POST /api/integration/v1/jobs/1/forget") || !strings.Contains(calls, "GET /api/integration/v1/logs?") || !strings.Contains(calls, "DELETE /api/integration/v1/snapshots/9") {
		t.Fatalf("node calls = %s", calls)
	}
}

func TestTemplateEnabledAPIAndTaskValidation(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, _ := doJSONTest(t, handler, "GET", "/api/templates", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("templates = %d", rec.Code)
	}
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) == 0 {
		t.Fatal("no builtin templates")
	}
	for _, tp := range list {
		if tp["enabled"] != false {
			t.Fatalf("template %v must default unchecked", tp["name"])
		}
	}
	disabledID := int64(list[0]["id"].(float64))
	enabledID := int64(list[1]["id"].(float64))
	rec, body := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/templates/%d/enabled", enabledID), `{"enabled":true}`, ck)
	if rec.Code != http.StatusOK || body["enabled"] != true {
		t.Fatalf("enable = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/templates/%d/enabled", disabledID), `{"enabled":false}`, ck)
	if rec.Code != http.StatusOK || body["enabled"] != false {
		t.Fatalf("disable = %d %v", rec.Code, body)
	}
	if rec, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/templates/%d/enabled", disabledID), `{}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled = %d", rec.Code)
	}
	if rec, _ := doJSONTest(t, handler, "PUT", "/api/templates/999999/enabled", `{"enabled":true}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing template = %d", rec.Code)
	}
	// Disabled template cannot be selected for a new task.
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares", fmt.Sprintf(`{
		"name":"禁用模板任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4",
		"intervalMinutes":30,"enabled":false,"templateId":%d
	}`, disabledID), ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "模板已停用") {
		t.Fatalf("create with disabled template = %d %s", rec.Code, rec.Body.String())
	}
	// Enabled template works.
	rec, body = doJSONTest(t, handler, "POST", "/api/shares", fmt.Sprintf(`{
		"name":"启用模板任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4",
		"intervalMinutes":30,"enabled":false,"templateId":%d
	}`, enabledID), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create with enabled template = %d %s", rec.Code, rec.Body.String())
	}
	shareID := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, shareID)
	// Default max update days is 10 when omitted.
	rec, _ = doJSONTest(t, handler, "GET", "/api/shares", ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"maxUpdateDays":10`) {
		t.Fatalf("default maxUpdateDays should be 10: %d %s", rec.Code, rec.Body.String())
	}
	// Disable the template later; editing the existing task may keep it.
	if rec, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/templates/%d/enabled", enabledID), `{"enabled":false}`, ck); rec.Code != http.StatusOK {
		t.Fatalf("disable enabled template = %d", rec.Code)
	}
	rec, _ = doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/shares/%d", shareID), fmt.Sprintf(`{
		"name":"启用模板任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4",
		"intervalMinutes":30,"enabled":false,"templateId":%d
	}`, enabledID), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("edit keeping disabled template = %d %s", rec.Code, rec.Body.String())
	}
	// Switching to another disabled template is rejected.
	if rec, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/shares/%d", shareID), fmt.Sprintf(`{
		"name":"启用模板任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4",
		"intervalMinutes":30,"enabled":false,"templateId":%d
	}`, disabledID), ck); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "模板已停用") {
		t.Fatalf("edit switching to disabled template = %d %s", rec.Code, rec.Body.String())
	}
	// Re-enable builtin works and custom delete/copy unaffected.
	if rec, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/templates/%d/enabled", enabledID), `{"enabled":true}`, ck); rec.Code != http.StatusOK {
		t.Fatalf("re-enable = %d", rec.Code)
	}
}

func TestNewWorkbenchUIExtras(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-view="snapshots"`, `id="view-snapshots"`, `id="snapshotNodeFilter"`, `id="snapshotsList"`,
		`id="snapshotSelectAll"`, `id="snapshotBatchDeleteBtn"`, "批量删除", "全选",
		`id="transferSnapshotModal"`, `id="transferSnapshotBody"`, `id="transferSnapshotExportBtn"`, `id="transferSnapshotDeleteBtn"`,
		`id="jobRunsList"`, `id="jobRunsDetail"`, `id="jobRunsModal"`,
		"localStorage.getItem('q2s-theme')", "prefers-color-scheme: dark", `id="themeToggle"`,
		`id="shareMaxUpdateDays" type="number" min="1" max="365" value="10"`, "最大更新时长（天，默认 10）",
		"集数范围（自定义模板可用）", "包含 / 不包含条件（自定义模板可用）", "{platform}", "{audio_tag}", "平台（如 HMAX", "完整音频",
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
		"总下载", "总上传", "liveSpeedBadges", "a.downSpeed", "a.upSpeed",
		"skipExistingCas", "cleanupDirs", "externalProgress", "forget", "重置记录",
		"可续传", "resumable", "state.queueTab[key] = 'running'",
		"jobRunsList", "jobRunsDetail", "jobRunLogs", "/api/transfer/jobs/${ctx.jobId}/logs", "fetchJobRunLogs", "setInterval",
		"loadSnapshots", "renderSnapshots", "openTransferSnapshot", "deleteTransferSnapshot", "/api/transfer/snapshots", "删除传输快照", "仅删除该历史快照", "uiConfirm",
		"snapshotSelected", "snapshotKey", "syncSnapshotSelectionUI", "data-snap-select", "/api/transfer/snapshots/batch-delete", "snapshotBatchDeleteConfirm", "deleteSnapshotsBatch", "批量删除",
		"data-template-enabled", "在新建追更任务中可选", "/enabled", "enabled === true", "（已停用）",
		"currentTheme", "applyTheme", "syncThemeToggle", "localStorage.setItem('q2s-theme'", "prefers-color-scheme: dark", "#themeToggle",
		"maxUpdateDays: Math.max(1, Math.floor(Number($('#shareMaxUpdateDays').value)) || 10)",
		"{if:episode_end}-E{episode_end:02}{/if}", "{if:original_name!~[CAS]}...{/if}",
		"{ label: '平台', token: '{platform}'", "{ label: '完整音频', token: '{audio_tag}'", "流媒体平台", "DDP5.1.Atmos",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("workbench app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"jobCronPreset", "cronPreset", "shareCronPreset", "jobLiveSummary", "job-live-summary", "template-disabled"} {
		if strings.Contains(string(html), unwanted) || strings.Contains(string(js), unwanted) {
			t.Fatalf("workbench must not contain removed %q", unwanted)
		}
	}
	if strings.Contains(string(js), "q2t-theme") || strings.Contains(string(html), "q2t-theme") {
		t.Fatal("workbench must use q2s-theme, not transfer q2t-theme")
	}
}

func TestAllBuiltinTemplatesValidateAndCopiedPreview(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, _ := doJSONTest(t, handler, "GET", "/api/templates", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("templates = %d", rec.Code)
	}
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) < 10 {
		t.Fatalf("builtin templates = %d", len(list))
	}
	for _, tp := range list {
		rawTmpl := fmt.Sprint(tp["template"])
		tmpl := strings.ReplaceAll(rawTmpl, "{/if}", "")
		if strings.Contains(tmpl, "/") {
			t.Fatalf("builtin template %v must not create directories: %s", tp["name"], tmpl)
		}
		if strings.Contains(rawTmpl, "·") || strings.Contains(rawTmpl, " - ") || strings.Contains(rawTmpl, "-{release_group}") || strings.Contains(rawTmpl, "{title} (") {
			t.Fatalf("builtin template %v must use dot separators uniformly: %s", tp["name"], rawTmpl)
		}
		for _, banned := range []string{"{episode_end}", "{season_episode}", "original_name~", "[CAS]"} {
			if strings.Contains(rawTmpl, banned) {
				t.Fatalf("builtin template %v must not contain %q: %s", tp["name"], banned, rawTmpl)
			}
		}
	}
	sample := map[string]any{
		"sampleName": "Dune.2021.2160p.WEB-DL.x265.10bit.HDR10+.DTS-HD.MA.7.1-GROUP.mkv",
		"samplePath": "Dune/Dune.2021.2160p.WEB-DL.x265.10bit.HDR10+.DTS-HD.MA.7.1-GROUP.mkv",
		"tmdbId":     438631, "taskName": "沙丘",
	}
	for _, tp := range list {
		sample["template"] = tp["template"]
		// Preview endpoint reads JSON body; build it explicitly to keep map values.
		raw, _ := json.Marshal(sample)
		rec, body := doJSONTest(t, handler, "POST", "/api/rename/template/preview", string(raw), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("builtin %v preview failed: %d %v", tp["name"], rec.Code, body)
		}
		out := fmt.Sprint(body["output"])
		if strings.Contains(out, "..") || strings.HasPrefix(out, ".") || strings.Contains(out, " - ") || strings.Contains(out, "·") {
			t.Fatalf("builtin %v preview has non-dot/extra separators: %q", tp["name"], out)
		}
	}
	// Copy a builtin using {video_format} and preview the copy.
	var targetID int64
	var targetName string
	for _, tp := range list {
		if strings.Contains(tp["template"].(string), "{video_format}") {
			targetID = int64(tp["id"].(float64))
			targetName = tp["name"].(string)
			break
		}
	}
	if targetID == 0 {
		t.Fatal("no builtin with video_format found")
	}
	rec, body := doJSONTest(t, handler, "POST", fmt.Sprintf("/api/templates/%d/copy", targetID), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("copy builtin %s = %d %v", targetName, rec.Code, body)
	}
	copyID := int64(body["id"].(float64))
	rec, _ = doJSONTest(t, handler, "GET", "/api/templates", ``, ck)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	var copied map[string]any
	for _, tp := range list {
		if int64(tp["id"].(float64)) == copyID {
			copied = tp
		}
	}
	if copied == nil {
		t.Fatal("copied template missing")
	}
	sample["template"] = copied["template"]
	raw, _ := json.Marshal(sample)
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", string(raw), ck)
	if rec.Code != http.StatusOK || !strings.Contains(fmt.Sprint(body["output"]), "2160p") || strings.Contains(fmt.Sprint(body["output"]), "/") {
		t.Fatalf("copied preview = %d %v", rec.Code, body)
	}
}

func TestBuiltinSingleEpisodeAndCustomRangeCAS(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, _ := doJSONTest(t, handler, "GET", "/api/templates", ``, ck)
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	byName := map[string]map[string]any{}
	for _, tp := range list {
		byName[fmt.Sprint(tp["name"])] = tp
	}
	// Builtin TV template outputs only the first episode even for a range file.
	rec, body := doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"`+fmt.Sprint(byName["电视剧标准名"]["template"])+`",
		"sampleName":"Show.S01E01-02.1080p.mkv","samplePath":"Show/Season 01/Show.S01E01-02.1080p.mkv"
	}`, ck)
	if rec.Code != http.StatusOK || fmt.Sprint(body["output"]) != "Show.S01E01.mkv" {
		t.Fatalf("builtin TV range preview = %d %v", rec.Code, body)
	}
	// Builtin spec template outputs single episode, DV HDR and Chinese release group.
	sample := "Harry.Potter.S01E01-02.2160p.HMAX.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-年糕.mkv"
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"`+fmt.Sprint(byName["剧集标准规格"]["template"])+`",
		"sampleName":"`+sample+`","samplePath":"Harry.Potter/Season 01/`+sample+`"
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("builtin spec preview = %d %v", rec.Code, body)
	}
	out := fmt.Sprint(body["output"])
	if out != "Harry.Potter.S01E01.2160p.HMAX.WEB-DL.H.265.DV.DDP5.1.Atmos.年糕.mkv" {
		t.Fatalf("builtin spec output = %q", out)
	}
	// Custom templates still support episode range and contains-CAS syntax.
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title} - S{season:02}E{episode:02}{if:episode_end}-E{episode_end:02}{/if}{if:original_name~[CAS]} [CAS]{/if}{file_ext}",
		"sampleName":"Harry.Potter.S01E01-02.2160p.[CAS].mkv"
	}`, ck)
	if rec.Code != http.StatusOK || fmt.Sprint(body["output"]) != "Harry.Potter - S01E01-E02 [CAS].mkv" {
		t.Fatalf("custom range/CAS preview = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title} - {season_episode}{file_ext}",
		"sampleName":"Harry.Potter.S01E01-02.2160p.mkv"
	}`, ck)
	if rec.Code != http.StatusOK || fmt.Sprint(body["output"]) != "Harry.Potter - S01E01-E02.mkv" {
		t.Fatalf("custom season_episode preview = %d %v", rec.Code, body)
	}
}

func TestTemplatePreviewTMDBYearPriority(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}{if:year} ({year}){/if}{file_ext}",
		"sampleName":"Dune.2020.1080p.mkv","samplePath":"Dune/Dune.2020.1080p.mkv",
		"taskName":"沙丘","tmdbId":438631,"tmdbYear":2021
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "沙丘 (2021).mkv" {
		t.Fatalf("preview TMDB year priority = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}{if:year} ({year}){/if}{file_ext}",
		"sampleName":"Dune.2020.1080p.mkv","samplePath":"Dune/Dune.2020.1080p.mkv",
		"taskName":"沙丘"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "沙丘 (2020).mkv" {
		t.Fatalf("preview parsed year fallback = %d %v", rec.Code, body)
	}
}

func TestWorkbenchTransferSnapshotBatchDeleteProxy(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	f1 := &fakeNode{name: "vps1", goodTok: "tok1"}
	f2 := &fakeNode{name: "vps2", goodTok: "tok2"}
	s1, s2 := f1.server(t), f2.server(t)
	n1 := addNodeAPI(t, handler, ck, "节点1", s1.URL, "tok1")
	n2 := addNodeAPI(t, handler, ck, "节点2", s2.URL, "tok2")
	body := fmt.Sprintf(`{"items":[{"nodeId":%d,"id":9},{"nodeId":%d,"id":10},{"nodeId":%d,"id":9},{"nodeId":%d,"id":9}]}`, n1, n1, n1, n2)
	rec, out := doJSONTest(t, handler, "POST", "/api/transfer/snapshots/batch-delete", body, ck)
	if rec.Code != http.StatusOK || out["ok"] != true || out["deleted"].(float64) != 3 {
		t.Fatalf("batch proxy = %d %s", rec.Code, rec.Body.String())
	}
	results, _ := out["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("batch results = %v", out["results"])
	}
	f1.mu.Lock()
	calls1 := strings.Join(f1.calls, "\n")
	bodies1 := strings.Join(f1.bodies, "\n")
	f1.mu.Unlock()
	if !strings.Contains(calls1, "POST /api/integration/v1/snapshots/batch-delete") || !strings.Contains(bodies1, `"ids":[9,10]`) {
		t.Fatalf("node1 calls=%s bodies=%s", calls1, bodies1)
	}
	// Partial failure when one node is offline.
	f2.mu.Lock()
	f2.offline = true
	f2.mu.Unlock()
	body = fmt.Sprintf(`{"items":[{"nodeId":%d,"id":11},{"nodeId":%d,"id":12}]}`, n1, n2)
	rec, out = doJSONTest(t, handler, "POST", "/api/transfer/snapshots/batch-delete", body, ck)
	if rec.Code != http.StatusOK || out["deleted"].(float64) != 1 {
		t.Fatalf("partial batch proxy = %d %s", rec.Code, rec.Body.String())
	}
	foundErr := false
	for _, r := range out["results"].([]any) {
		m := r.(map[string]any)
		if int64(m["nodeId"].(float64)) == n2 && m["error"] != nil && m["error"] != "" {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("offline node error missing: %v", out["results"])
	}
	if rec, _ := doJSONTest(t, handler, "POST", "/api/transfer/snapshots/batch-delete", `{"items":[]}`, ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty batch proxy = %d", rec.Code)
	}
}

func TestSharePageCompactListAndBackToTopUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="backToTopBtn"`, `title="回到顶部"`, "0=持续监控，有新资源才运行", `id="shareIgnoreYear"`, "忽略年份", "父目录和子目录独立勾选", "未勾选的子目录及其文件不会保存"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"share-list-table", "share-list-actions", "share-list-sub", "share-list-task",
		"backToTopBtn", "syncBackToTop", "window.scrollTo({ top: 0, behavior: 'smooth' })",
		"持续监控", "share-ellipsis", "ignoreYear", "shareIgnoreYear", "忽略年份",
		"请求超时，请重试", "timeoutMs: 25000", "BROWSE_TIMEOUT_MS = 30000", "pickerRootRetry", "dirRetryBtn", "连接异常", "unreachable",
		"DEFAULT_CRON = '0 1,4,7,10,13,16,19,20,21,22,23 * * *'", "apiWithRetry", "browseRetryable", "data-picker-retry", "data-remote-retry", "data-remote-id", "fidByPath",
		"直接保存到目标目录，不保留父路径和所选目录名", "pickerRootRetry", "dirRetryBtn", "连接异常", "unreachable",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"<th>封面</th>", "不间断监控", "isAncestorSel", "随父目录选中"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("app.js must not contain %q", unwanted)
		}
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#sharesList .share-card", ".share-list-table", ".back-to-top", "max-width: 1600px",
		"grid-template-columns: repeat(4, minmax(0, 1fr))", "object-fit: contain", "aspect-ratio: 2 / 3", "@media (max-width: 1280px)", "@media (max-width: 900px)",
		".share-transferring", "align-self: start", "grid-column: 1 / -1", "flex-wrap: nowrap"} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing %q", want)
		}
	}
}
