package quark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestParseShareURL(t *testing.T) {
	link, err := ParseShareURL("https://pan.quark.cn/s/abc123XYZ?pwd=9k8m", "")
	if err != nil {
		t.Fatal(err)
	}
	if link.PwdID != "abc123XYZ" || link.Passcode != "9k8m" {
		t.Fatalf("link = %+v", link)
	}
	link, err = ParseShareURL("pan.quark.cn/s/abc123XYZ", "1234")
	if err != nil || link.PwdID != "abc123XYZ" || link.Passcode != "1234" {
		t.Fatalf("link = %+v %v", link, err)
	}
	if _, err := ParseShareURL("https://example.com/not-share", ""); err == nil {
		t.Fatal("invalid URL must error")
	}
	// Modern hash directory routes are web UI state, not a legacy subfolder fid.
	base, err := ParseShareURL("https://pan.quark.cn/s/d4cc9c17e94d#/list/share", "")
	if err != nil {
		t.Fatal(err)
	}
	withDir, err := ParseShareURL("https://pan.quark.cn/s/d4cc9c17e94d#/list/share/8a3e848cd0ef41d289335f54b4cc3093", "")
	if err != nil {
		t.Fatal(err)
	}
	if base.PwdID != "d4cc9c17e94d" || withDir.PwdID != "d4cc9c17e94d" || base.PdirFID != "" || withDir.PdirFID != "" {
		t.Fatalf("hash route mismatch: base=%+v withDir=%+v", base, withDir)
	}
	// Legacy path-style subfolder fid outside the fragment remains supported.
	legacy, err := ParseShareURL("https://pan.quark.cn/s/abc/8a3e848cd0ef41d289335f54b4cc3093", "")
	if err != nil || legacy.PdirFID != "8a3e848cd0ef41d289335f54b4cc3093" {
		t.Fatalf("legacy fid = %+v err=%v", legacy, err)
	}
}

func newShareTestClient(t *testing.T, mux *http.ServeMux) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := New(Options{Cookie: "a=b"})
	c.SetTestBase(srv.URL)
	return c, srv
}

func TestShareTokenAndListShare(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/share/sharepage/token", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["pwd_id"] != "abc" || body["passcode"] != "1234" {
			t.Errorf("token body = %v", body)
		}
		fmt.Fprint(w, `{"status":200,"code":0,"message":"","data":{"stoken":"ST"}}`)
	})
	mux.HandleFunc("/1/clouddrive/share/sharepage/detail", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pwd_id") != "abc" || r.URL.Query().Get("stoken") != "ST" {
			t.Errorf("detail query = %s", r.URL.RawQuery)
		}
		switch r.URL.Query().Get("pdir_fid") {
		case "0":
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[
				{"fid":"D1","file_name":"剧集 & 花絮","dir":true,"share_fid_token":"T1"},
				{"fid":"F1","file_name":"E01.mp4","size":10,"dir":false,"share_fid_token":"T2","updated_at":1700000000000}
			]},"metadata":{"_total":2}}`)
		default:
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[]},"metadata":{"_total":0}}`)
		}
	})
	c, _ := newShareTestClient(t, mux)
	st, err := c.ShareToken(context.Background(), "abc", "1234")
	if err != nil || st != "ST" {
		t.Fatalf("token = %q %v", st, err)
	}
	entries, err := c.ListShare(context.Background(), "abc", "ST", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || !entries[0].IsDir || entries[0].Name != "剧集 & 花絮" || entries[1].Token != "T2" || entries[1].IsDir || entries[1].UpdatedAt.IsZero() {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestSaveShareAndRename(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/share/sharepage/save", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			FIDList      []string `json:"fid_list"`
			FIDTokenList []string `json:"fid_token_list"`
			ToPdirFID    string   `json:"to_pdir_fid"`
			PwdID        string   `json:"pwd_id"`
			Stoken       string   `json:"stoken"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.FIDList) != 2 || body.FIDList[0] != "F1" || body.FIDTokenList[0] != "T1" || body.ToPdirFID != "DEST" || body.PwdID != "abc" || body.Stoken != "ST" {
			t.Errorf("save body = %+v", body)
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"task_id":"TASK"}}`)
	})
	mux.HandleFunc("/1/clouddrive/task", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("task_id") != "TASK" {
			t.Errorf("task query = %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"status":2,"save_as":{"save_as_top_fids":["NEW1","NEW2"]}}}`)
	})
	mux.HandleFunc("/1/clouddrive/file/rename", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["fid"] != "NEW1" || body["file_name"] != "新名字.mp4" {
			t.Errorf("rename body = %v", body)
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{}}`)
	})
	c, _ := newShareTestClient(t, mux)
	fids, err := c.SaveShare(context.Background(), "abc", "ST", "DEST", []string{"F1", "F2"}, []string{"T1", "T2"})
	if err != nil || len(fids) != 2 || fids[0] != "NEW1" {
		t.Fatalf("save = %v %v", fids, err)
	}
	if err := c.Rename(context.Background(), "NEW1", "新名字.mp4"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rename(context.Background(), "NEW1", "../bad"); err == nil {
		t.Fatal("path separator must be rejected")
	}
}

func TestEnsureDirCreatesMissingSegments(t *testing.T) {
	var created []string
	mux := http.NewServeMux()
	mux.HandleFunc("/1/clouddrive/file/sort", func(w http.ResponseWriter, r *http.Request) {
		fid := r.URL.Query().Get("pdir_fid")
		if fid == "0" {
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[]}}`)
			return
		}
		if fid == "D1" {
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[
				{"fid":"D2","file_name":"剧集","file":false}
			]}}`)
			return
		}
		fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[]}}`)
	})
	mux.HandleFunc("/1/clouddrive/file", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			PdirFID  string `json:"pdir_fid"`
			FileName string `json:"file_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		created = append(created, body.PdirFID+":"+body.FileName)
		fid := "D1"
		if body.PdirFID == "D1" {
			fid = "D2"
		} else if body.PdirFID == "D2" {
			fid = "D3"
		}
		fmt.Fprintf(w, `{"status":200,"code":0,"data":{"fid":%q}}`, fid)
	})
	c, _ := newShareTestClient(t, mux)
	fid, err := c.EnsureDir(context.Background(), "/新目录/剧集/Season 01")
	if err != nil {
		t.Fatal(err)
	}
	if fid != "D3" || len(created) != 2 || created[0] != "0:新目录" || created[1] != "D2:Season 01" {
		t.Fatalf("fid=%q created=%v", fid, created)
	}
	if strings.Contains(fid, "/") {
		t.Fatal("fid must be a bare id")
	}
}

func TestListReadRetryAndSessionCookiePersistence(t *testing.T) {
	var calls int32
	var gotCookie string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotCookie = r.Header.Get("Cookie")
		mu.Unlock()
		n := atomic.AddInt32(&calls, 1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":503,"message":"系统繁忙，请稍后重试"}`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "new-puus"})
		_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[{"fid":"F1","file_name":"a.mkv","size":10,"file":true}]},"metadata":{"_total":1}}`))
	}))
	defer srv.Close()
	var saved []string
	c := New(Options{Cookie: "foo=keep; __puus=old-puus", OnCookie: func(v string) { saved = append(saved, v) }})
	c.SetTestBase(srv.URL)
	entries, err := c.List(context.Background(), DriveRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("List entries=%v err=%v", entries, err)
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("retry calls = %d, want 3", calls)
	}
	if !strings.Contains(c.Cookie(), "foo=keep") || !strings.Contains(c.Cookie(), "__puus=new-puus") {
		t.Fatalf("updated cookie = %q", c.Cookie())
	}
	if len(saved) == 0 || saved[len(saved)-1] != c.Cookie() {
		t.Fatalf("persisted callback = %v, want %q", saved, c.Cookie())
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(gotCookie, "__puus=") {
		t.Fatalf("request cookie = %q", gotCookie)
	}
}
