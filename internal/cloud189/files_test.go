package cloud189

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestResolveDir: directories must already exist (an empty directory is
// fine); missing components fail with 目录不存在 and nothing is created.
func TestResolveDir(t *testing.T) {
	folders := map[string]map[string]string{ // parent id -> child name: id
		"-11": {"影视": "F1", "归档": "F2"},
		"F1":  {"电影": "F3"},
		// F3 是空目录：存在但没有子项
	}
	files := map[string]bool{"F1": true} // F1 里有一个文件 x.bin
	mux := http.NewServeMux()
	mux.HandleFunc("/listFiles.action", func(w http.ResponseWriter, r *http.Request) {
		parent := r.URL.Query().Get("folderId")
		var resp filesResp
		for name, id := range folders[parent] {
			resp.FileListAO.FolderList = append(resp.FileListAO.FolderList, Folder{ID: String(id), Name: name})
		}
		if files[parent] {
			resp.FileListAO.FileList = append(resp.FileListAO.FileList, File{ID: "X", Name: "x.bin", Size: 1})
		}
		resp.FileListAO.Count = len(resp.FileListAO.FolderList) + len(resp.FileListAO.FileList)
		_ = json.NewEncoder(w).Encode(resp)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(Options{})
	c.webBase = srv.URL
	c.authBase = srv.URL
	c.apiBase = srv.URL
	c.uploadBase = srv.URL
	c.token = &Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}
	ctx := context.Background()

	// Root, nested and EMPTY directories resolve fine.
	for path, want := range map[string]string{"": RootID, "/": RootID, "/影视": "F1", "/影视/电影": "F3"} {
		got, err := c.ResolveDir(ctx, path)
		if err != nil || got != want {
			t.Fatalf("ResolveDir(%q) = %q err=%v, want %q", path, got, err, want)
		}
	}

	// Missing directories fail loudly and nothing is created.
	if _, err := c.ResolveDir(ctx, "/不存在"); err == nil {
		t.Fatal("missing dir must fail")
	} else if err.Error() != "目录不存在: 不存在" {
		t.Fatalf("err = %q", err)
	}
	if _, err := c.ResolveDir(ctx, "/影视/不存在/深层"); err == nil {
		t.Fatal("missing nested dir must fail")
	}
	// A file is not a folder.
	if _, err := c.ResolveDir(ctx, "/影视/x.bin"); err == nil {
		t.Fatal("a file must not resolve as a directory")
	}

	// Empty folder: List must return a non-nil empty slice so JSON is "[]"
	// (a nil slice serialises to null and breaks the frontend picker).
	entries, err := c.List(ctx, "F3")
	if err != nil {
		t.Fatalf("list empty dir: %v", err)
	}
	if entries == nil || len(entries) != 0 {
		t.Fatalf("empty dir entries = %#v, want non-nil empty", entries)
	}
	raw, _ := json.Marshal(entries)
	if string(raw) != "[]" {
		t.Fatalf("empty dir JSON = %s, want []", raw)
	}
}

// TestRetryNetRetriesTransient: gateway timeouts are retried; business errors
// are surfaced immediately.
func TestRetryNetRetriesTransient(t *testing.T) {
	calls := 0
	got, err := retryNet(context.Background(), func() (string, error) {
		calls++
		if calls < 3 {
			return "", fmt.Errorf("error: Gateway Timeout, message: ")
		}
		return "ok", nil
	})
	if err != nil || got != "ok" || calls != 3 {
		t.Fatalf("got=%q err=%v calls=%d", got, err, calls)
	}

	calls = 0
	_, err = retryNet(context.Background(), func() (string, error) {
		calls++
		return "", fmt.Errorf("目录不存在: 影视")
	})
	if err == nil || calls != 1 {
		t.Fatalf("business error should not retry: calls=%d err=%v", calls, err)
	}
}

func TestIsTransientNetErr(t *testing.T) {
	for _, msg := range []string{"Gateway Timeout", "connection reset by peer", "http 503", "i/o timeout"} {
		if !isTransientNetErr(fmt.Errorf("%s", msg)) {
			t.Errorf("%q should be transient", msg)
		}
	}
	for _, msg := range []string{"目录不存在", "InvalidPartSize"} {
		if isTransientNetErr(fmt.Errorf("%s", msg)) {
			t.Errorf("%q must not be transient", msg)
		}
	}
}
