package shareweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func newTestShareServer(t *testing.T) (*Server, *store.Store, http.Handler, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hash, err := bcrypt.GenerateFromPassword([]byte("admin"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateConfig(func(c *store.Config) { c.AdminPasswordHash = string(hash) }); err != nil {
		t.Fatal(err)
	}
	logs, err := logx.New(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logs.Close)
	// Test fixture: workbench no longer auto-creates a default local account,
	// so tests that create share tasks provision one explicitly.
	if _, err := st.SaveCloudAccount(&store.CloudAccount{Provider: "local_quark", Name: "测试本地夸克", Cookie: "fixture-cookie"}); err != nil {
		t.Fatal(err)
	}
	srv := New(st, logs)
	// Never let share checks in tests hit the real Quark network. Individual
	// tests can override this with their own fake Quark server.
	fakeQuark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"status":401,"code":401,"message":"test fake quark"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(fakeQuark.Close)
	srv.Quark().SetTestBase(fakeQuark.URL)
	handler := srv.Handler()
	rec, _ := doJSONTest(t, handler, "POST", "/api/login", `{"password":"admin"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d", rec.Code)
	}
	var ck *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "q2s_session" {
			ck = c
		}
	}
	if ck == nil {
		t.Fatal("missing session cookie")
	}
	return srv, st, handler, ck
}

func waitShareIdle(t *testing.T, h http.Handler, ck *http.Cookie, id int64) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		req := httptest.NewRequest("GET", "/api/shares", nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var list []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		for _, tsk := range list {
			if int64(tsk["id"].(float64)) == id && tsk["running"] == false && tsk["lastCheckAt"].(float64) > 0 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("share task %d did not finish first check: %s", id, rec.Body.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func doJSONTest(t *testing.T, h http.Handler, method, path, body string, ck *http.Cookie) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if ck != nil {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestSettingsAndTMDBEndpoints(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	var imageHits int
	tmdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/tv":
			fmt.Fprint(w, `{"results":[{"id":66732,"name":"怪奇物语","original_name":"Stranger Things","first_air_date":"2016-07-15","overview":"overview","poster_path":"/poster.jpg","popularity":90,"vote_average":8.5}]}`)
		case r.URL.Path == "/search/movie":
			fmt.Fprint(w, `{"results":[{"id":100,"title":"某电影","original_title":"A Movie","release_date":"2020-01-01","poster_path":"/movie.jpg","popularity":10}]}`)
		case r.URL.Path == "/tv/66732":
			fmt.Fprint(w, `{"seasons":[{"season_number":1,"name":"第 1 季","episode_count":8,"air_date":"2016-07-15","poster_path":"/s1.jpg"},{"season_number":2,"name":"第 2 季","episode_count":9,"air_date":"2017-10-27"}]}`)
		case strings.HasPrefix(r.URL.Path, "/img/w342/"):
			imageHits++
			w.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(w, "FAKEIMAGE")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tmdb.Close)
	srv.SetTMDBBases(tmdb.URL, tmdb.URL+"/img")

	// No TMDB key yet -> explicit error.
	rec, body := doJSONTest(t, handler, "GET", "/api/tmdb/search?q=x", "", ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(body["error"]), "TMDB") {
		t.Fatalf("search without key = %d %v", rec.Code, body)
	}

	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{
		"tmdbApiKey":"key","metaProxy":"","transferUrl":"http://127.0.0.1:9","transferToken":"tok"
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d", rec.Code)
	}
	rec, body = doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if rec.Code != http.StatusOK || body["tmdbApiKey"] != "key" {
		t.Fatalf("settings = %d %v", rec.Code, body)
	}
	for _, legacy := range []string{"transferUrl", "transferToken", "quarkCookie"} {
		if _, ok := body[legacy]; ok {
			t.Fatalf("settings must not expose legacy field %q: %v", legacy, body)
		}
	}

	req, _ := http.NewRequest("GET", "/api/tmdb/search?q=%E6%80%AA%E5%A5%87%E7%89%A9%E8%AF%AD", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK {
		t.Fatalf("search = %d %s", r.Code, r.Body.String())
	}
	var results []map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("search results = %v", results)
	}
	foundTV, foundMovie := false, false
	for _, x := range results {
		if x["mediaType"] == "tv" && x["title"] == "怪奇物语" && strings.Contains(fmt.Sprint(x["posterUrl"]), "/api/tmdb/image") {
			foundTV = true
		}
		if x["mediaType"] == "movie" && x["title"] == "某电影" {
			foundMovie = true
		}
	}
	if !foundTV || !foundMovie {
		t.Fatalf("search results missing tv/movie: %v", results)
	}

	req, _ = http.NewRequest("GET", "/api/tmdb/tv/66732/seasons", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"episodeCount":8`) {
		t.Fatalf("seasons = %d %s", r.Code, r.Body.String())
	}

	req, _ = http.NewRequest("GET", "/api/tmdb/image?size=w342&path=%2Fposter.jpg", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || r.Body.String() != "FAKEIMAGE" || r.Header().Get("Content-Type") != "image/jpeg" || imageHits != 1 {
		t.Fatalf("image = %d %q hits=%d", r.Code, r.Body.String(), imageHits)
	}
	req, _ = http.NewRequest("GET", "/api/tmdb/image?size=w342&path=..%2Fbad", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusBadRequest {
		t.Fatalf("bad image path = %d", r.Code)
	}
}

func TestShareTaskAPICRUDAndTMDBFields(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	_ = srv
	for _, bad := range []string{
		`{"name":"x","shareUrl":"bad","savePath":"/a","extensions":"mp4","intervalMinutes":10}`,
		`{"name":"x","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/","extensions":"mp4","intervalMinutes":10}`,
		`{"name":"x","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":10,"renameTemplate":"{bad}"}`,
		`{"name":"x","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":10,"tmdbId":1,"tmdbMediaType":"bad"}`,
	} {
		rec, _ := doJSONTest(t, handler, "POST", "/api/shares", bad, ck)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s = %d", bad, rec.Code)
		}
	}
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"某剧追更","shareUrl":"https://pan.quark.cn/s/abc?pwd=1234",
		"savePath":"/追更/某剧","extensions":"mp4,mkv","intervalMinutes":30,"enabled":false,
		"renamePattern":"^(\\d+)","renameTemplate":"S01E${1}",
		"selectedItems":[
			{"fid":"D1","path":"/剧集/第一季","name":"第一季","isDir":true,"number":1},
			{"fid":"D0","path":"/剧集/特别篇","name":"特别篇","isDir":true,"number":0}
		],
		"tmdbId":66732,"tmdbMediaType":"tv","tmdbTitle":"怪奇物语","tmdbOriginalTitle":"Stranger Things",
		"tmdbYear":2016,"tmdbPosterPath":"/poster.jpg",
		"tmdbSeasons":[{"seasonNumber":0,"episodeCount":8},{"seasonNumber":1,"episodeCount":10}],
		"transferJobId":3
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %v", rec.Code, body)
	}
	id := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, id)

	req, _ := http.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	var list []map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || int64(list[0]["id"].(float64)) != id {
		t.Fatalf("list = %v", list)
	}
	task := list[0]
	if task["tmdbTitle"] != "怪奇物语" || task["tmdbTotalEpisodes"].(float64) != 18 || task["transferJobId"].(float64) != 3 {
		t.Fatalf("task tmdb fields = %v", task)
	}
	if len(task["selectedItems"].([]any)) != 2 || task["selectedItems"].([]any)[0].(map[string]any)["path"] != "/剧集/第一季" {
		t.Fatalf("selectedItems = %v", task["selectedItems"])
	}
	prog := task["progress"].(map[string]any)
	if prog["label"] != "已追更 0 / 18 集" || prog["complete"] != false {
		t.Fatalf("progress = %v", prog)
	}

	waitShareIdle(t, handler, ck, id)
	rec, _ = doJSONTest(t, handler, "PUT", "/api/shares/"+fmt.Sprint(id), `{
		"name":"改名","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/新","extensions":"mp4","intervalMinutes":15,"enabled":false,
		"tmdbId":66732,"tmdbMediaType":"tv","tmdbTitle":"怪奇物语","tmdbSeasons":[{"seasonNumber":2,"episodeCount":9}]
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d", rec.Code)
	}
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/complete", `{"complete":true}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %v", rec.Code, rec.Body.String())
	}
	waitShareIdle(t, handler, ck, id)
	req, _ = http.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	_ = json.Unmarshal(r.Body.Bytes(), &list)
	if list[0]["progress"].(map[string]any)["complete"] != true {
		t.Fatalf("manual complete progress = %v", list[0]["progress"])
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/reset", ``, ck)
	if rec.Code != http.StatusOK || body["cleared"].(float64) != 0 {
		t.Fatalf("reset = %d %v", rec.Code, body)
	}
	rec, _ = doJSONTest(t, handler, "DELETE", "/api/shares/"+fmt.Sprint(id), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
}

func TestBrowseShareAndDirEndpoints(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/token":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"stoken":"ST"}}`)
		case "/1/clouddrive/share/sharepage/detail":
			fid := r.URL.Query().Get("pdir_fid")
			if fid == "D1" {
				fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[{"fid":"F1","file_name":"E01.mp4","size":10,"dir":false,"share_fid_token":"T1"}]},"metadata":{"_total":1}}`)
			} else {
				fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[{"fid":"D1","file_name":"第一季","dir":true}]},"metadata":{"_total":1}}`)
			}
		case "/1/clouddrive/file/sort":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[{"fid":"D9","file_name":"已有目录","file":false}]}}`)
		case "/1/clouddrive/file":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"fid":"NEWDIR"}}`)
		case "/1/clouddrive/file/rename":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	// Configure the workbench default local Quark account (no legacy settings).
	accReq, _ := http.NewRequest("GET", "/api/accounts?scope=local", nil)
	accReq.AddCookie(ck)
	accRec := httptest.NewRecorder()
	handler.ServeHTTP(accRec, accReq)
	var localAccounts []map[string]any
	_ = json.Unmarshal(accRec.Body.Bytes(), &localAccounts)
	var defID int64
	for _, a := range localAccounts {
		if b, _ := a["isDefault"].(bool); b {
			defID = int64(a["id"].(float64))
		}
	}
	if defID == 0 {
		t.Fatalf("missing default local account: %s", accRec.Body.String())
	}
	recSettings, _ := doJSONTest(t, handler, "PUT", fmt.Sprintf("/api/accounts/%d?scope=local", defID), `{"cookie":"a=b"}`, ck)
	if recSettings.Code != http.StatusOK {
		t.Fatalf("save quark cookie = %d %s", recSettings.Code, recSettings.Body.String())
	}
	srv.Quark().SetTestBase(fake.URL)

	rec, body := doJSONTest(t, handler, "POST", "/api/shares/browse", `{"shareUrl":"https://pan.quark.cn/s/abc"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("browse share = %d %s", rec.Code, rec.Body.String())
	}
	_ = body
	rec, body = doJSONTest(t, handler, "POST", "/api/quark/mkdir", `{"parentPath":"/追更","name":"新目录"}`, ck)
	if rec.Code != http.StatusOK || body["fid"] != "NEWDIR" || body["path"] != "/追更/新目录" {
		t.Fatalf("mkdir = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/quark/rename-dir", `{"fid":"D9","parentPath":"/追更","oldName":"已有目录","newName":"改名目录"}`, ck)
	if rec.Code != http.StatusOK || body["path"] != "/追更/改名目录" {
		t.Fatalf("rename dir = %d %v", rec.Code, body)
	}
	rec, _ = doJSONTest(t, handler, "POST", "/api/quark/mkdir", `{"parentPath":"/追更","name":"a/b"}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mkdir invalid name = %d", rec.Code)
	}
	// Directory picker listing.
	req, _ := http.NewRequest("GET", "/api/browse?cloud=quark", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "已有目录") {
		t.Fatalf("browse = %d %s", r.Code, r.Body.String())
	}
}

func TestShareModuleUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"189pic 工作台",
		`data-view="jobs"`, `data-view="shares"`, `data-view="priority"`, `data-view="templates"`, `data-view="accounts"`, `data-view="nodes"`, `data-view="backup"`, `data-view="settings"`,
		"转存追更", `id="view-backup"`, `id="backupExportBtn"`, `id="backupImportFile"`, `id="backupImportBtn"`, `id="backupDavUrl"`, `id="backupDavUser"`, `id="backupDavPass"`, `id="backupDavDir"`, `id="backupDavBrowseBtn"`, `id="backupDavEnabled"`, `id="backupDavMode"`, `id="backupDavInterval"`, `id="backupDavCron"`, `id="backupDavRetention"`, `id="saveBackupDavBtn"`, `id="testBackupDavBtn"`, `id="syncBackupDavBtn"`, `id="backupDavStatus"`, `id="davDirModal"`, `id="davDirList"`, `id="davDirPick"`, `id="davMkdirBtn"`, `id="davNewDirName"`,
		`id="newQuarkJobBtn"`, `id="newBtJobBtn"`, `id="jobsList"`, `id="jobNodeFilter"`,
		`id="jobModal"`, `id="jobNode"`, `id="jobQuarkAccount"`, `id="jobTianyiAccount"`, `id="jobSource"`, `id="jobTarget"`, `id="jobExternalGate"`, `id="jobFileParallel"`, `id="jobIncludeRules"`,
		`id="quarkAccounts"`, `id="addQuarkAccountBtn"`, `id="accountModal"`, `id="confirmModal"`, `id="confirmOkBtn"`, `id="confirmCancelBtn"`,
		`id="nodesList"`, `id="addNodeBtn"`, `id="nodeModal"`, `id="remoteDirModal"`, `id="jobRunsModal"`,
		`id="sharePickerModal"`, `id="pickerList"`, `id="pickerSelectedList"`, `id="openSharePickerBtn"`, `id="pickerOnlyDirsBtn"`, `id="pickerConfirmBtn"`, `id="loadShareBtn"`, `id="tmdbSearchBtn"`, `id="tmdbSelected"`,
		`id="shareSavePath"`, `data-dirpick="shareSavePath"`, `id="dirModal"`, `id="shareQuarkAccount"`, `id="shareMaxUpdateDays"`, `id="shareMaxUpdateDays" type="number"`,
		`id="dirNewBtn"`, `id="dirRenameCurrentBtn"`, `id="shareViewList"`, `id="shareViewCard"`,
		`id="tmdbApiKey"`,
		`data-view="templates"`, `id="templateModal"`, `id="commonTags"`, `id="templatePreviewBox"`, `id="templatePreviewTaskName"`, `id="templatePreviewTmdbId"`, `class="syntax-help"`, "模板语法说明（简洁版）", "标题与 TMDB", "画质与片源", "音频与版本",
		`id="shareTemplateId"`, `id="shareArchiveBtn"`, `id="snapshotModal"`, `id="shareTempTags"`,
		`id="shareTriggerMode"`, `id="shareModeSeg"`, `id="shareIntervalField"`, `id="shareCronField"`, `id="shareCron"`, `id="shareCronErr"`, `id="shareIgnoreExtension"`, `id="shareIgnoreHint"`, `id="shareIgnoreYear"`, `id="globalCron"`, `id="saveGlobalCronBtn"`, `id="shareGlobalHint"`,
		`id="view-priority"`, `id="priorityQuality"`, `id="priorityExtensions"`, `id="prioritySaveBtn"`, `id="priorityResetBtn"`, `id="priorityTagModal"`,
		`id="view-nodes"`, `id="nodeTransferModal"`, `id="nodeTransferForm"`, `id="ntReadConcurrency"`, `id="ntStreamWindow"`, `id="ntMemBudgetMB"`, `id="ntMinFreeMemMB"`, `id="ntMaxConn"`, `id="ntFailCooldownMinutes"`, `id="ntDownLimitKbps"`, `id="ntUpLimitKbps"`,
		`id="jobModeSeg"`, `data-job-mode="cron"`, `id="jobCron" type="text" autocomplete="off"`, `id="jobCronField"`,
		`id="dirNameModal"`, `id="dirNameInput"`, `id="dirNameSubmitBtn"`, `id="washBytes"`, `id="saveWashBtn"`, `id="jobWashEnabled"`, `id="shareTitleSourceHint"`,
		"工作台本地夸克账号仅用于转存追更", "夸克网盘账号（工作台本地）", "+ 添加本地夸克账号", "用于转存追更读取分享、保存文件", "新建追更任务",
		"账号在该传输模块的「账号管理」中维护", "切换节点会重新读取该节点账号",
		`<div class="field span2 hidden" id="jobCronField">`, `id="confirmModal"`, `id="confirmOkBtn"`,
		"追更门控无需手动关联", "自动匹配所有节点上开启「外部追更门控」的传输任务",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("share index.html missing %q", want)
		}
	}
	if strings.Contains(string(html), ">分享转存<") || strings.Contains(string(html), "新建分享任务") || strings.Contains(string(html), "编辑分享任务") || strings.Contains(string(html), "删除分享任务") {
		t.Fatal("workbench UI still contains old 分享转存/分享任务 wording")
	}
	for _, unwanted := range []string{`data-view="rename"`, "批量重命名", `id="renamePath"`, `id="accountScope"`, `id="accountNodeSelect"`, `id="localQuarkAccounts"`, `id="nodeQuarkAccounts"`, `id="nodeTianyiAccounts"`, `id="tianyiAccounts"`, `id="addTianyiAccountBtn"`, `id="accountTarget"`, `id="tianyiLoginModal"`, `id="addLocalQuarkBtn"`, `id="addNodeQuarkBtn"`, `id="addNodeTianyiBtn"`, `id="legacy-node-box"`, `id="transferUrl"`, `id="transferToken"`, `id="saveTransferBtn"`, `id="testTransferBtn"`, "跟随全局 cron 定时", "旧版单节点连接", `id="shareTransferJob"`, "关联传输任务（跨 VPS 聚合"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("workbench index.html must not contain removed batch rename %q", unwanted)
		}
	}
	if strings.Index(string(html), "id=\"view-nodes\"") > strings.Index(string(html), "id=\"view-settings\"") {
		t.Fatal("view-nodes must appear before view-settings")
	}
	nodesPos := strings.Index(string(html), `id="nodesList"`)
	if nodesPos < strings.Index(string(html), `id="view-nodes"`) || nodesPos > strings.Index(string(html), `id="view-settings"`) {
		t.Fatal("nodesList must live in view-nodes, not settings")
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/api/shares/browse", "/api/shares", "/api/tmdb/search", "/api/tmdb/image",
		"/api/quark/mkdir", "/api/quark/rename-dir", "/api/transfer/jobs", "/api/transfer/browse",
		"/api/nodes", "/api/accounts", "/api/accounts?scope=local", "/api/accounts?scope=node",
		"loadNodes", "loadAccounts", "loadJobs", "renderJobs", "renderAccounts", "accountCardHtml", "openRemoteDir", "openJobModal", "uiConfirm",
		"renderShares", "renderTree", "openDirPicker", "progressHtml", "share-poster", "openSharePickerModal", "loadPickerChildren", "handleSelNumberChange",
		"/api/shares/gate-status", "shareRemoteFields", "正在传输", "share-transferring", "正在加载追更任务…", "state.shareReqSeq", "state.shareStatusSeq", "!state.shareLoading", "document.hidden",
		"loadNodes(); loadJobs(); loadAccounts(); loadShares(); loadSettings();",
		"/api/templates", "/api/rename/template/preview", "/api/media/recognize", "/api/snapshots",
		"data-tree-num", "COMMON_TAGS", "insertAtCursor", "updateTemplatePreview", "renderArchive",
		"scheduleLabel", "progressHtml(t, true)", "等待新集", "重置转存记录", "ignoreExtension", "shareIgnoreExtension",
		"shareGlobalHint", "saveGlobalCronBtn", "clearedRecords", "recreated",
		"/api/dedupe-priority", "loadPriority", "renderPriority", "priorityTagModal", "openDirNameModal", "dirNameModal", "jobWashEnabled", "saveWashBtn", "updateTitleSourceHint",
		"/transfer-settings", "openTransferSettingsModal", "jobModeSeg", "toggleJobMode", "data-job-mode",
		"/api/accounts?scope=local", "设为默认", "添加本地夸克账号", "/default?scope=local", "编辑本地夸克账号", "尚未添加工作台本地夸克账号",
		"templatePreviewTaskName", "FILE_QUEUE_TABS", "renderFileQueue", "renderQueueRow", "data-job-act=\"toggle-queue\"", "展开文件队列", "收起文件队列", "data-job-act=\"queue-tab\"",
		"queue-pager", "data-queue-page-size", "data-queue-page-input", "第 ${from}–${to} 条 / 共 ${total} 条", "每页", "下一页", "上一页",
		"QUEUE_PAGE_SIZES = [10, 20, 50, 100]", "q2s-queue-page-size", "state.queuePager", "queueJobKey", "nodeId + ':' + j.id",
		"qScrolls[q.dataset.qkey]", "window.scrollTo(0, pageY)", "historyFiles", "ensureLastItems", "/api/transfer/jobs/${job.id}/runs?nodeId=${job.nodeId}", "function fmtSpeed(bps)", "function phaseLabel(phase)", "function etaText(eta)",
		"CAS 生成 已生成 CAS", "progressBarHtml", "gateMatched", "t.casTotal", "t.casComplete", "relativeUpdateLabel", "今天更新", "天前更新",
		"linkInvalidBanner", "分享链接已失效", "编辑更换链接", "该追更任务已自动匹配门控任务", "确认完成并清理", "取消该追更任务所有尚未执行的清理任务", "普通传输任务的删源逻辑不受影响", "cleanupSummary",
		"DEFAULT_CRON", "let initCron = t ? (t.cron || '') : DEFAULT_CRON", "$('#jobCron').value = job ? (job.cron || '') : DEFAULT_CRON",
		"编辑追更任务", "backupExportBtn", "/api/backup/export", "/api/backup/import", "/api/backup/webdav", "backupFormPayload", "loadBackupState", "davDirModal", "loadDavDir", "/api/backup/webdav/list", "/api/backup/webdav/mkdir", "/api/backup/webdav/test", "/api/backup/webdav/sync", "导入并还原备份", "管理密码重新登录",
		"j.resumable", "data-job-act=\"resume\"", "data-job-act=\"fresh\"", "从头开始", "续传", "mode: 'resume'", "mode: 'fresh'", "已续传（已传分片不重传）", "cleared", "已从头开始",
		"modalStack", "syncModalStack", "topModal", "hideModal(e.target.id)", "const top = topModal()",
		"if (resultsEl) resultsEl.innerHTML = ''", "state.nameSuggested = ''", "d.pin", "d.entries.unshift(newEntry)",
		"TAG_GROUPS", "{video_format}", "{video_codec:upper}", "{audio_codec}", "{audio_channels}", "{edition}", "{customization}", "{tmdbid}", "{season_episode}", "{file_ext}", "{if:original_name~[CAS]}", "templatePreviewTmdbId",
		"data-job-act=\"file-retry\"", "data-job-act=\"file-abandon\"", "file-retry-btn", "file-abandon-btn", "确认重试", "确认放弃", "已放弃该文件", "abandoned", "已放弃", "重试文件", "确认放弃该文件", "后续扫描也会跳过它",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("share app.js missing %q", want)
		}
	}
	for _, unwanted := range []string{"/api/rename/preview", "/api/rename/apply", "renamePlan", "prompt(", "confirm(", "alert(", "openTianyiLogin", "shareCronPreset", "jobLiveSummary", "/api/transfer/test", "transferUrl", "transferToken", "shareTransferJob", "loadTransferJobs", "taskName: $('#templateName')"} {
		if strings.Contains(string(js), unwanted) {
			t.Fatalf("workbench app.js must not contain removed batch rename %q", unwanted)
		}
	}
}

func TestTemplateCommunityAndPreview(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	req, _ := http.NewRequest("GET", "/api/templates", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "电视剧标准名") || !strings.Contains(r.Body.String(), "综艺标准名") || !strings.Contains(r.Body.String(), "电影归档（TMDB+规格）") || !strings.Contains(r.Body.String(), "剧集归档（TMDB+规格）") || !strings.Contains(r.Body.String(), "动漫归档") {
		t.Fatalf("builtin templates = %d %s", r.Code, r.Body.String())
	}
	var builtin []map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &builtin)
	if len(builtin) < 4 {
		t.Fatalf("builtin count = %d", len(builtin))
	}
	// Builtin cannot be edited or deleted.
	rec, _ := doJSONTest(t, handler, "PUT", "/api/templates/"+fmt.Sprint(int64(builtin[0]["id"].(float64))), `{"name":"x","template":"{title}","mediaType":"tv"}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("edit builtin = %d", rec.Code)
	}
	// Invalid template rejected.
	rec, _ = doJSONTest(t, handler, "POST", "/api/templates", `{"name":"bad","template":"{unknown}","mediaType":"tv"}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad template = %d", rec.Code)
	}
	// Create custom with new tokens/conditionals.
	rec, body := doJSONTest(t, handler, "POST", "/api/templates", `{
		"name":"我的剧集","description":"desc","mediaType":"tv","pattern":"",
		"template":"{title}.S{season:02}E{episode:02}{if:year}.{year}{/if}.{ext}"
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create template = %d %v", rec.Code, body)
	}
	tid := int64(body["id"].(float64))
	// Copy builtin.
	rec, body = doJSONTest(t, handler, "POST", "/api/templates/"+fmt.Sprint(int64(builtin[0]["id"].(float64)))+"/copy", ``, ck)
	if rec.Code != http.StatusOK || body["id"] == nil {
		t.Fatalf("copy template = %d %v", rec.Code, body)
	}
	// Preview endpoint.
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}.S{season:02}E{episode:02}{if:year}.{year}{/if}.{ext}",
		"sampleName":"怪奇物语.S01E08.1080p.mkv","samplePath":"怪奇物语/Season 01/怪奇物语.S01E08.1080p.mkv"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "怪奇物语.S01E08.mkv" {
		t.Fatalf("preview = %d %v", rec.Code, body)
	}
	media := body["media"].(map[string]any)
	if media["mediaType"] != "tv" || media["title"] != "怪奇物语" || media["season"].(float64) != 1 || media["episode"].(float64) != 8 {
		t.Fatalf("recognized media = %v", media)
	}
	// Bare numeric episode (both 08 and 8) after title, without template name override.
	for _, sample := range []string{"怪奇物语.08.1080p.mkv", "怪奇物语.8.1080p.mkv"} {
		rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
			"template":"{title}.S01E{episode:02}.{ext}",
			"sampleName":"`+sample+`","samplePath":"怪奇物语/Season 01/`+sample+`"
		}`, ck)
		if rec.Code != http.StatusOK || body["output"] != "怪奇物语.S01E08.mkv" {
			t.Fatalf("bare preview %s = %d %v", sample, rec.Code, body)
		}
		media = body["media"].(map[string]any)
		if media["title"] != "怪奇物语" || media["episode"].(float64) != 8 || media["season"].(float64) != 1 {
			t.Fatalf("bare media %s = %v", sample, media)
		}
	}
	// Leading bare episode followed by underscore-separated metadata
	// ("04_4K_HDR.mp4") must keep episode 4 regardless of the template.
	for _, tc := range []struct{ tmpl, want string }{
		{"{title}.S01E{episode:02}.{ext}", "怪奇物语.S01E04.mp4"},
		{"{title}.S01E{episode}.{ext}", "怪奇物语.S01E4.mp4"},
		{"{title}.{season_episode}.{ext}", "怪奇物语.S01E04.mp4"},
	} {
		bodyBytes, _ := json.Marshal(map[string]any{
			"template":   tc.tmpl,
			"sampleName": "04_4K_HDR.mp4",
			"samplePath": "怪奇物语/04_4K_HDR.mp4",
			"taskName":   "怪奇物语",
		})
		rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", string(bodyBytes), ck)
		if rec.Code != http.StatusOK || body["output"] != tc.want {
			t.Fatalf("underscore metadata preview %s = %d %v", tc.tmpl, rec.Code, body)
		}
		media = body["media"].(map[string]any)
		if media["mediaType"] != "tv" || media["title"] != "怪奇物语" || media["season"].(float64) != 1 || media["episode"].(float64) != 4 {
			t.Fatalf("underscore metadata media = %v", media)
		}
	}
	// Leading bare episode: title falls back to folder path, or explicit preview task name.
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}.S01E{episode:02}.{ext}",
		"sampleName":"08.1080p.mkv","samplePath":"怪奇物语/Season 01/08.1080p.mkv"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "怪奇物语.S01E08.mkv" {
		t.Fatalf("leading bare folder preview = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}.S01E{episode:02}.{ext}",
		"sampleName":"08.1080p.mkv","samplePath":"","taskName":"预览任务名"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "预览任务名.S01E08.mkv" {
		t.Fatalf("leading bare task preview = %d %v", rec.Code, body)
	}
	// New syntax: path template, TMDB ID, tech tags and contains condition.
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if} · {resolution} · {video_codec:upper}{if:original_name~[CAS]} [CAS]{/if}{file_ext}",
		"sampleName":"Dune.2021.2160p.WEB-DL.x265-GROUP.mkv","samplePath":"Dune/Dune.2021.2160p.WEB-DL.x265-GROUP.mkv",
		"tmdbId":438631,"taskName":"沙丘"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "沙丘 (2021) {tmdb=438631}/沙丘 (2021) · 2160p · X265.mkv" {
		t.Fatalf("path preview = %d %v", rec.Code, body)
	}
	rec, body = doJSONTest(t, handler, "POST", "/api/rename/template/preview", `{
		"template":"{title}{if:original_name~[CAS]} [CAS]{/if}{file_ext}",
		"sampleName":"Dune.[CAS].mkv","taskName":"沙丘"
	}`, ck)
	if rec.Code != http.StatusOK || body["output"] != "沙丘 [CAS].mkv" {
		t.Fatalf("cas preview = %d %v", rec.Code, body)
	}
	// Export/import.
	rec, body = doJSONTest(t, handler, "GET", "/api/templates/export", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d", rec.Code)
	}
	rec, _ = doJSONTest(t, handler, "POST", "/api/templates/import", `{"templates":[{"name":"导入模板","mediaType":"anime","template":"{title}.{episode:02}.{ext}"}]}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d", rec.Code)
	}
	// Delete custom clears task references (tested via store indirectly).
	rec, _ = doJSONTest(t, handler, "DELETE", "/api/templates/"+fmt.Sprint(tid), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete template = %d", rec.Code)
	}
	// Media recognize endpoint.
	rec, body = doJSONTest(t, handler, "POST", "/api/media/recognize", `{"name":"奔跑吧.20240105.第1期.1080p.mp4","relPath":"奔跑吧/奔跑吧.20240105.第1期.1080p.mp4"}`, ck)
	if rec.Code != http.StatusOK || body["mediaType"] != "variety" || body["date"] != "2024-01-05" {
		t.Fatalf("recognize = %d %v", rec.Code, body)
	}
}

func TestShareNumberingValidation(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	// Duplicate global numbers across different branches rejected.
	rec, _ := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"重复编号","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/x","extensions":"mp4","intervalMinutes":30,
		"selectedItems":[
			{"fid":"D1","path":"/A","name":"A","isDir":true,"number":1},
			{"fid":"D2","path":"/B/C","name":"C","isDir":true,"number":1}
		]
	}`, ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "重复") {
		t.Fatalf("duplicate number = %d %s", rec.Code, rec.Body.String())
	}
	// Negative / file numbering rejected.
	for _, body := range []string{
		`{"name":"x","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,"selectedItems":[{"fid":"D","path":"/A","isDir":true,"number":-1}]}`,
		`{"name":"x","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,"selectedItems":[{"fid":"F","path":"/a.mp4","isDir":false,"number":1}]}`,
	} {
		rec, _ := doJSONTest(t, handler, "POST", "/api/shares", body, ck)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid number payload = %d", rec.Code)
		}
	}
	// Cross-directory unique numbers accepted and persisted.
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"多季编号","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/x","extensions":"mp4","intervalMinutes":30,
		"selectedItems":[
			{"fid":"D1","path":"/A/第一季","name":"第一季","isDir":true,"number":1},
			{"fid":"D2","path":"/B/特别篇","name":"特别篇","isDir":true,"number":0}
		]
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid numbers = %d %v", rec.Code, body)
	}
}

func TestFollowSnapshotArchiveAPI(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"快照任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/x","extensions":"mp4","intervalMinutes":30,"enabled":false,
		"selectedItems":[{"fid":"D1","path":"/正片","name":"正片","isDir":true,"number":1}],
		"tmdbId":66732,"tmdbMediaType":"tv","tmdbTitle":"怪奇物语","tmdbYear":2016,"tmdbPosterPath":"/p.jpg",
		"tmdbSeasons":[{"seasonNumber":1,"episodeCount":8}]
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %v", rec.Code, body)
	}
	id := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, id)
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/complete", `{"complete":true}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	req, _ := http.NewRequest("GET", "/api/snapshots", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "快照任务") {
		t.Fatalf("snapshots = %d %s", r.Code, r.Body.String())
	}
	var snaps []map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &snaps)
	if len(snaps) != 1 || snaps[0]["completionType"] != "manual" {
		t.Fatalf("snapshots = %v", snaps)
	}
	snapID := int64(snaps[0]["id"].(float64))
	// Delete the share task; snapshot must remain.
	waitShareIdle(t, handler, ck, id)
	rec, _ = doJSONTest(t, handler, "DELETE", "/api/shares/"+fmt.Sprint(id), ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete share = %d", rec.Code)
	}
	req, _ = http.NewRequest("GET", "/api/snapshots/"+fmt.Sprint(snapID), nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"number":1`) || !strings.Contains(r.Body.String(), "怪奇物语") {
		t.Fatalf("snapshot after delete = %d %s", r.Code, r.Body.String())
	}
	req, _ = http.NewRequest("DELETE", "/api/snapshots/"+fmt.Sprint(snapID), nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK {
		t.Fatalf("delete snapshot = %d", r.Code)
	}
}

func TestCronDefaultAndPresetUpdated(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	cron := "0 1,4,7,10,13,16,19,20,21,22,23 * * *"
	for _, want := range []string{
		`id="shareCron"`, `id="jobCron"`, "placeholder=\"" + cron + "\"",
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index missing %q", want)
		}
	}
	for _, unwanted := range []string{"0 */6 * * *", "0 0 3 * * *"} {
		if strings.Contains(string(html), unwanted) {
			t.Fatalf("index must not keep old cron example %q", unwanted)
		}
	}
	serverJS, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"DEFAULT_CRON = '" + cron + "'",
		"let initCron = t ? (t.cron || '') : DEFAULT_CRON",
		"$('#jobCron').value = job ? (job.cron || '') : DEFAULT_CRON",
	} {
		if !strings.Contains(string(serverJS), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

func TestShareMobileCSS(t *testing.T) {
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".modal-card.extra-wide", "@media (max-width: 600px)", "100dvh", "font-size: 16px", ".progress.season.following", ".progress.season.complete", "min-height: 44px", ".picker-row", ".picker-side", "grid-template-columns:64px 30px 32px", ".progress.season.big",
		".job-queue", ".queue-tabs", ".queue-tab", ".queue-pager", ".queue-page-input", "max-height: 420px; overflow-y: auto;", ".job-queue { max-height: 60vh; }", ".file-row-meta { white-space: normal; overflow: visible; text-overflow: clip; line-height: 1.5; }", ".link-invalid-warning", ".badge.link_invalid",
		".share-transferring", "align-self: start; justify-self: start", "grid-column: 1 / -1", "flex-wrap: nowrap; overflow-x: auto", ".share-transferring { color: #e67e22"} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("share style.css missing %q", want)
		}
	}
}

func TestShareScheduleAndIgnoreExtensionAPI(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	// invalid cron rejected
	rec, _ := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"cron坏","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"triggerMode":"cron","cron":"not cron","enabled":false
	}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad cron = %d", rec.Code)
	}
	// valid cron, ignoreExtension omitted => default true; disabled => no immediate run
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"定时任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"triggerMode":"cron","cron":"0 */6 * * *","enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create cron = %d %v", rec.Code, body)
	}
	id := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, id)
	req, _ := http.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	var list []map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &list)
	if list[0]["triggerMode"] != "cron" || list[0]["cron"] != "0 */6 * * *" || list[0]["ignoreExtension"] != true {
		t.Fatalf("task = %v", list[0])
	}
	if list[0]["lastCheckAt"].(float64) == 0 {
		t.Fatalf("new task should auto-run first check: %v", list[0])
	}
	// explicit false accepted
	rec, _ = doJSONTest(t, handler, "PUT", "/api/shares/"+fmt.Sprint(id), `{
		"name":"定时任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"triggerMode":"interval","ignoreExtension":false,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d", rec.Code)
	}
	// create enabled triggers immediate check (will fail with no quark cookie but records status)
	rec, body = doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"首次运行","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"enabled":true
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create enabled = %d %v", rec.Code, body)
	}
	newID := int64(body["id"].(float64))
	deadline := time.Now().Add(3 * time.Second)
	for {
		req, _ = http.NewRequest("GET", "/api/shares", nil)
		req.AddCookie(ck)
		r = httptest.NewRecorder()
		handler.ServeHTTP(r, req)
		_ = json.Unmarshal(r.Body.Bytes(), &list)
		for _, tsk := range list {
			if int64(tsk["id"].(float64)) == newID && tsk["lastCheckAt"].(float64) > 0 {
				goto done
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("new enabled task did not auto-run immediately")
		}
		time.Sleep(20 * time.Millisecond)
	}
done:
}

func TestReopenPendingAndResetRecordSemantics(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"重新追更","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,"enabled":false,
		"tmdbId":1,"tmdbMediaType":"tv","tmdbTitle":"剧","tmdbSeasons":[{"seasonNumber":1,"episodeCount":1}]
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	id := int64(body["id"].(float64))
	// complete manually -> snapshot and complete
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/complete", `{"complete":true}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d", rec.Code)
	}
	listShares := func() map[string]any {
		req, _ := http.NewRequest("GET", "/api/shares", nil)
		req.AddCookie(ck)
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, req)
		var list []map[string]any
		_ = json.Unmarshal(r.Body.Bytes(), &list)
		return list[0]
	}
	tsk := listShares()
	if tsk["progress"].(map[string]any)["complete"] != true || tsk["reopenPending"] != false {
		t.Fatalf("after complete = %v", tsk)
	}
	// reopen -> pending, yellow waiting, not complete
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/complete", `{"complete":false}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen = %d", rec.Code)
	}
	tsk = listShares()
	prog := tsk["progress"].(map[string]any)
	if tsk["reopenPending"] != true || prog["complete"] != false || !strings.Contains(fmt.Sprint(prog["label"]), "等待新集") {
		t.Fatalf("after reopen = %v", tsk)
	}
	// wait for the immediate check triggered by reopen to finish
	deadline := time.Now().Add(3 * time.Second)
	for listShares()["running"] == true {
		if time.Now().After(deadline) {
			t.Fatal("reopen check did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	tsk = listShares()
	if tsk["reopenPending"] != true || tsk["progress"].(map[string]any)["complete"] != false {
		t.Fatalf("after reopen check = %v", tsk)
	}
	// reset clears records + manual/reopen state, but archive snapshot stays
	rec, body = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/reset", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset = %d", rec.Code)
	}
	tsk = listShares()
	if tsk["reopenPending"] != false || tsk["manualComplete"] != false || tsk["progress"].(map[string]any)["complete"] != false {
		t.Fatalf("after reset = %v", tsk)
	}
	req, _ := http.NewRequest("GET", "/api/snapshots", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	var snaps []any
	_ = json.Unmarshal(r.Body.Bytes(), &snaps)
	if len(snaps) != 1 {
		t.Fatalf("snapshots after reset = %d, want 1", len(snaps))
	}
}

func TestGlobalCronSettingAndTaskModes(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	// invalid cron rejected
	rec, _ := doJSONTest(t, handler, "PUT", "/api/settings", `{"globalCron":"bad cron"}`, ck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad global cron = %d", rec.Code)
	}
	// Quartz '?' normalized and saved
	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{"globalCron":"0 0 3 * * ?"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save global cron = %d %s", rec.Code, rec.Body.String())
	}
	rec, body := doJSONTest(t, handler, "GET", "/api/settings", ``, ck)
	if rec.Code != http.StatusOK || body["globalCron"] != "0 0 3 * * *" {
		t.Fatalf("settings globalCron = %v", body["globalCron"])
	}
	// New/updated tasks no longer accept global mode (global cron is fallback only).
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"全局任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"triggerMode":"global","enabled":false
	}`, ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "interval / cron") {
		t.Fatalf("create global task = %d %s", rec.Code, rec.Body.String())
	}
	// Task own cron with '?' accepted and normalized.
	rec, body = doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"问号cron","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"triggerMode":"cron","cron":"0 0 3 * * ?","enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create cron task = %d %s", rec.Code, rec.Body.String())
	}
	reqList, _ := http.NewRequest("GET", "/api/shares", nil)
	reqList.AddCookie(ck)
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, reqList)
	var shareList []map[string]any
	_ = json.Unmarshal(recList.Body.Bytes(), &shareList)
	if len(shareList) != 1 || shareList[0]["triggerMode"] != "cron" || shareList[0]["cron"] != "0 0 3 * * *" {
		t.Fatalf("cron task = %v", shareList)
	}
	// Clearing global cron allowed
	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{"globalCron":""}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear global cron = %d", rec.Code)
	}
}

func TestShareIgnoreYearAPI(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", `{
		"name":"忽略年份任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,
		"ignoreYear":true,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create ignoreYear = %d %s", rec.Code, rec.Body.String())
	}
	id := int64(body["id"].(float64))
	waitShareIdle(t, handler, ck, id)
	rec, body = doJSONTest(t, handler, "GET", "/api/shares", ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignoreYear":true`) {
		t.Fatalf("list ignoreYear = %d %s", rec.Code, rec.Body.String())
	}
	// Editing with ignoreYear omitted defaults false.
	rec, _ = doJSONTest(t, handler, "PUT", "/api/shares/"+fmt.Sprint(id), `{
		"name":"忽略年份任务","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/a","extensions":"mp4","intervalMinutes":30,"enabled":false
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update ignoreYear = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSONTest(t, handler, "GET", "/api/shares", ``, ck)
	if strings.Contains(fmt.Sprint(body), `"ignoreYear":true`) {
		t.Fatalf("ignoreYear should default false: %s", rec.Body.String())
	}
}

func TestShareReorgConfigAPIAndUI(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	base := `"name":"拆分剧","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/剧","extensions":"mp4","intervalMinutes":30,"enabled":false`
	for _, bad := range []string{
		`{` + base + `,"reorg":{"enabled":true,"rules":[]}}`,
		`{` + base + `,"reorg":{"enabled":true,"rules":[{"fromStart":1,"fromEnd":12,"toSeason":1,"toStart":1},{"fromStart":10,"fromEnd":20,"toSeason":2,"toStart":1}]}}`,
		`{` + base + `,"reorg":{"enabled":true,"rules":[{"fromStart":1,"fromEnd":5,"toSeason":-1,"toStart":1}]}}`,
		`{` + base + `,"reorg":{"enabled":true,"rules":[{"fromStart":1,"fromEnd":5,"toSeason":2,"toStart":1},{"fromStart":10,"fromEnd":14,"toSeason":2,"toStart":4}]}}`,
	} {
		rec, _ := doJSONTest(t, handler, "POST", "/api/shares", bad, ck)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid reorg accepted: %s -> %d %s", bad, rec.Code, rec.Body.String())
		}
	}
	valid := `{` + base + `,"reorg":{"enabled":true,"rules":[{"fromStart":1,"fromEnd":12,"toSeason":1,"toStart":1},{"fromStart":13,"fromEnd":25,"toSeason":2,"toStart":1},{"fromStart":30,"fromEnd":32,"toSeason":0,"toStart":1}]}}`
	rec, body := doJSONTest(t, handler, "POST", "/api/shares", valid, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create reorg task = %d %v", rec.Code, body)
	}
	req, _ := http.NewRequest("GET", "/api/shares", nil)
	req.AddCookie(ck)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	if r.Code != http.StatusOK {
		t.Fatalf("list shares = %d %s", r.Code, r.Body.String())
	}
	raw := r.Body.String()
	for _, want := range []string{`"reorg":{"enabled":true`, `"fromStart":1`, `"fromEnd":25`, `"toSeason":0`, `"toStart":1`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("share list missing %q: %s", want, raw)
		}
	}
	// Static UI exposes the split/reorg section.
	req, _ = http.NewRequest("GET", "/", nil)
	req.AddCookie(ck)
	r = httptest.NewRecorder()
	handler.ServeHTTP(r, req)
	ui := r.Body.String()
	for _, want := range []string{"shareReorgEnabled", "shareReorgRules", "shareReorgAddBtn", "拆分重组"} {
		if !strings.Contains(ui, want) {
			t.Fatalf("UI missing %q", want)
		}
	}
}

func TestSettingsTmdbBaseOverrides(t *testing.T) {
	_, _, handler, ck := newTestShareServer(t)
	var apiHits, imageHits int
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/3/search/tv":
			apiHits++
			fmt.Fprint(w, `{"results":[{"id":66732,"name":"怪奇物语","original_name":"Stranger Things","first_air_date":"2016-07-15","poster_path":"/poster.jpg","popularity":90}]}`)
		case r.URL.Path == "/3/search/movie":
			apiHits++
			fmt.Fprint(w, `{"results":[]}`)
		case strings.HasPrefix(r.URL.Path, "/img/t/p/w342/"):
			imageHits++
			w.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(w, "FAKEIMAGE")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)

	// Persist both override addresses through settings.
	save := fmt.Sprintf(`{"tmdbApiKey":"key","tmdbApiBase":%q,"tmdbImageBase":%q}`, fake.URL+"/3", fake.URL+"/img/t/p")
	rec, _ := doJSONTest(t, handler, "PUT", "/api/settings", save, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d %s", rec.Code, rec.Body.String())
	}
	_, body := doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if body["tmdbApiBase"] != fake.URL+"/3" || body["tmdbImageBase"] != fake.URL+"/img/t/p" {
		t.Fatalf("settings tmdb bases = %v", body)
	}

	// Search must use the configured API base override.
	rec, body = doJSONTest(t, handler, "GET", "/api/tmdb/search?q="+strings.TrimSpace("怪奇物语"), "", ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("search via api base = %d %s", rec.Code, rec.Body.String())
	}
	if apiHits == 0 {
		t.Fatal("search did not go through the configured TMDB API base")
	}

	// Image proxy must use the configured image base override.
	req, _ := http.NewRequest("GET", "/api/tmdb/image?size=w342&path=/poster.jpg", nil)
	req.AddCookie(ck)
	imgRec := httptest.NewRecorder()
	handler.ServeHTTP(imgRec, req)
	if imgRec.Code != http.StatusOK || imgRec.Body.String() != "FAKEIMAGE" {
		t.Fatalf("image via image base = %d %q", imgRec.Code, imgRec.Body.String())
	}
	if imageHits == 0 {
		t.Fatal("image did not go through the configured TMDB image base")
	}

	// Invalid override addresses are rejected without touching config.
	for _, bad := range []string{"not-a-url", "ftp://x/3", "://bad"} {
		for _, key := range []string{"tmdbApiBase", "tmdbImageBase"} {
			rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", fmt.Sprintf(`{%q:%q}`, key, bad), ck)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s=%q should be rejected: %d %s", key, bad, rec.Code, rec.Body.String())
			}
		}
	}
	_, body = doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if body["tmdbApiBase"] != fake.URL+"/3" || body["tmdbImageBase"] != fake.URL+"/img/t/p" {
		t.Fatalf("invalid input must not change config: %v", body)
	}

	// Clearing the overrides falls back to the official hosts.
	rec, _ = doJSONTest(t, handler, "PUT", "/api/settings", `{"tmdbApiBase":"","tmdbImageBase":""}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear bases = %d %s", rec.Code, rec.Body.String())
	}
	_, body = doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if body["tmdbApiBase"] != "" || body["tmdbImageBase"] != "" {
		t.Fatalf("cleared tmdb bases = %v", body)
	}

	// Workbench UI exposes both override inputs.
	html, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tmdbApiBase", "tmdbImageBase"} {
		if !strings.Contains(string(html), `id="`+id+`"`) {
			t.Fatalf("ui missing input %q", id)
		}
	}
	js, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tmdbApiBase", "tmdbImageBase", "tmdbSettingsBody"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}
