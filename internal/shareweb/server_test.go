package shareweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
	srv := New(st, logs)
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
		"quarkCookie":"a=b","tmdbApiKey":"key","metaProxy":"","transferUrl":"http://127.0.0.1:9","transferToken":"tok"
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings = %d", rec.Code)
	}
	// Reset quark test base after ReloadQuark created a fresh client later if needed.
	rec, body = doJSONTest(t, handler, "GET", "/api/settings", "", ck)
	if rec.Code != http.StatusOK || body["tmdbApiKey"] != "key" || body["transferToken"] != "tok" {
		t.Fatalf("settings = %d %v", rec.Code, body)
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
		"selectedItems":[{"fid":"D1","path":"/剧集/第一季","name":"第一季","isDir":true}],
		"tmdbId":66732,"tmdbMediaType":"tv","tmdbTitle":"怪奇物语","tmdbOriginalTitle":"Stranger Things",
		"tmdbYear":2016,"tmdbPosterPath":"/poster.jpg","tmdbSeason":1,"tmdbTotalEpisodes":8,
		"transferJobId":3
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %v", rec.Code, body)
	}
	id := int64(body["id"].(float64))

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
	if task["tmdbTitle"] != "怪奇物语" || task["tmdbTotalEpisodes"].(float64) != 8 || task["transferJobId"].(float64) != 3 {
		t.Fatalf("task tmdb fields = %v", task)
	}
	if len(task["selectedItems"].([]any)) != 1 || task["selectedItems"].([]any)[0].(map[string]any)["path"] != "/剧集/第一季" {
		t.Fatalf("selectedItems = %v", task["selectedItems"])
	}
	prog := task["progress"].(map[string]any)
	if prog["label"] != "已追更 0 / 8 集" || prog["complete"] != false {
		t.Fatalf("progress = %v", prog)
	}

	rec, _ = doJSONTest(t, handler, "PUT", "/api/shares/"+fmt.Sprint(id), `{
		"name":"改名","shareUrl":"https://pan.quark.cn/s/abc","savePath":"/追更/新","extensions":"mp4","intervalMinutes":15,"enabled":false,
		"tmdbId":66732,"tmdbMediaType":"tv","tmdbTitle":"怪奇物语","tmdbSeason":2,"tmdbTotalEpisodes":9
	}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d", rec.Code)
	}
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/"+fmt.Sprint(id)+"/complete", `{"complete":true}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %v", rec.Code, rec.Body.String())
	}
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
	recSettings, _ := doJSONTest(t, handler, "PUT", "/api/settings", `{"quarkCookie":"a=b"}`, ck)
	if recSettings.Code != http.StatusOK {
		t.Fatalf("save quark cookie = %d", recSettings.Code)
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
		`data-view="shares"`, `data-view="rename"`, `data-view="settings"`,
		`id="shareTree"`, `id="loadShareBtn"`, `id="tmdbSearchBtn"`, `id="tmdbSelected"`,
		`id="shareSavePath"`, `data-dirpick="shareSavePath"`, `id="dirModal"`,
		`id="dirNewBtn"`, `id="dirRenameCurrentBtn"`, `id="shareViewList"`, `id="shareViewCard"`,
		`id="transferUrl"`, `id="tmdbApiKey"`,
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("share index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/api/shares/browse", "/api/shares", "/api/tmdb/search", "/api/tmdb/image",
		"/api/quark/mkdir", "/api/quark/rename-dir", "/api/transfer/jobs",
		"renderShares", "renderTree", "openDirPicker", "progressHtml", "share-poster",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("share app.js missing %q", want)
		}
	}
}
