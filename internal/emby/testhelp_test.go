package emby

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
)

type fakeDeleteCall struct {
	ID   string
	Name string
}

type fakeCloud struct {
	mu sync.Mutex

	entries map[string][]cloud189.Entry
	files   map[string][]byte
	dirIDs  map[string]string

	listCalls  map[string]int
	readCalls  map[string]int
	listErr    func(folderID string, call int) error
	readErr    map[string]error
	resolveErr map[string]error

	restoreCalls int
	restoreOpts  []cloud189.RestoreCASOptions
	restoreFn    func(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error)
	restored     map[string]string // temp id -> temp name
	nextTmp      int

	downloadURL     string
	downloadErr     error
	downloadFn      func(fileID string) (string, error)
	downloadFileIDs []string

	deleteCalls []fakeDeleteCall
	deletedIDs  map[string]bool
	deleteFn    func(ctx context.Context, id, name string) error

	resolveCalls []string
	ensureCalls  []string
}

func newFakeCloud() *fakeCloud {
	return &fakeCloud{
		entries:     map[string][]cloud189.Entry{},
		files:       map[string][]byte{},
		dirIDs:      map[string]string{},
		listCalls:   map[string]int{},
		readCalls:   map[string]int{},
		readErr:     map[string]error{},
		resolveErr:  map[string]error{},
		restored:    map[string]string{},
		deletedIDs:  map[string]bool{},
		downloadURL: "http://ctyun.cn/video/direct?id=1&token=abc",
	}
}

func (f *fakeCloud) setEntries(folderID string, entries ...cloud189.Entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[folderID] = append([]cloud189.Entry(nil), entries...)
}

func (f *fakeCloud) removeEntry(folderID, entryID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.entries[folderID]
	out := list[:0]
	for _, e := range list {
		if e.ID != entryID {
			out = append(out, e)
		}
	}
	f.entries[folderID] = out
}

func (f *fakeCloud) List(ctx context.Context, folderID string) ([]cloud189.Entry, error) {
	f.mu.Lock()
	f.listCalls[folderID]++
	call := f.listCalls[folderID]
	fn := f.listErr
	entries := append([]cloud189.Entry(nil), f.entries[folderID]...)
	f.mu.Unlock()
	if fn != nil {
		if err := fn(folderID, call); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (f *fakeCloud) ResolveDir(ctx context.Context, p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveCalls = append(f.resolveCalls, p)
	if err := f.resolveErr[p]; err != nil {
		return "", err
	}
	if id, ok := f.dirIDs[p]; ok {
		return id, nil
	}
	return "", fmt.Errorf("目录不存在: %s", p)
}

func (f *fakeCloud) EnsureDir(ctx context.Context, p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureCalls = append(f.ensureCalls, p)
	if id, ok := f.dirIDs[p]; ok {
		return id, nil
	}
	id := fmt.Sprintf("DIR-%d", len(f.ensureCalls))
	f.dirIDs[p] = id
	return id, nil
}

func (f *fakeCloud) RestoreCAS(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error) {
	f.mu.Lock()
	f.restoreCalls++
	f.restoreOpts = append(f.restoreOpts, opts)
	fn := f.restoreFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextTmp++
	id := fmt.Sprintf("tmp-%d", f.nextTmp)
	f.restored[id] = opts.Name
	return &cloud189.Entry{ID: id, Name: opts.Name, Size: opts.Size}, nil
}

func (f *fakeCloud) GetDownloadURL(ctx context.Context, fileID string) (string, error) {
	f.mu.Lock()
	f.downloadFileIDs = append(f.downloadFileIDs, fileID)
	fn := f.downloadFn
	raw, err := f.downloadURL, f.downloadErr
	f.mu.Unlock()
	if fn != nil {
		return fn(fileID)
	}
	return raw, err
}

func (f *fakeCloud) ReadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, error) {
	f.mu.Lock()
	f.readCalls[fileID]++
	err := f.readErr[fileID]
	data := append([]byte(nil), f.files[fileID]...)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("文件不存在: %s", fileID)
	}
	return data, nil
}

func (f *fakeCloud) DeleteFile(ctx context.Context, id, name string) error {
	f.mu.Lock()
	fn := f.deleteFn
	f.mu.Unlock()
	if fn != nil {
		if err := fn(ctx, id, name); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, fakeDeleteCall{ID: id, Name: name})
	f.deletedIDs[id] = true
	delete(f.restored, id)
	return nil
}

func newTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	strmDir := filepath.Join(t.TempDir(), "strm")
	st, err := Open(dataDir, strmDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	organizedDir := filepath.Join(t.TempDir(), "organized")
	if err := st.SaveConfig(func(c *Config) {
		c.RequestIntervalMS = 0
		c.ScanIntervalMin = 60
		c.PlayBaseURL = "http://192.168.1.10:9999"
		c.TempDir = "/189pic_emby_temp"
		c.OrganizedDir = organizedDir
		c.OrganizeEnabled = true
		c.TMDBAPIKey = ""
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	return st, dataDir, strmDir
}

func addScanRoot(t *testing.T, st *Store) (int64, int64) {
	t.Helper()
	accID, err := st.SaveAccount(&Account{Name: "测试账号", Token: &cloud189.Token{SessionKey: "S", SessionSecret: "secret"}})
	if err != nil {
		t.Fatalf("SaveAccount: %v", err)
	}
	rootID, err := st.SaveRoot(&Root{AccountID: accID, Name: "媒体", RemotePath: "/媒体", LocalSubdir: "媒体", Enabled: true})
	if err != nil {
		t.Fatalf("SaveRoot: %v", err)
	}
	return accID, rootID
}

func casMetaEntry(id, name string, mod int64) cloud189.Entry {
	return cloud189.Entry{ID: id, Name: name, Size: 123, ModTime: time.Unix(mod, 0)}
}

func dirEntry(id, name string) cloud189.Entry {
	return cloud189.Entry{ID: id, Name: name, IsDir: true}
}

func encodeCAS(t *testing.T, info *cas.Info) []byte {
	t.Helper()
	b, err := cas.Encode(info)
	if err != nil {
		t.Fatalf("cas.Encode: %v", err)
	}
	return b
}

func legacyCAS(t *testing.T, name string, size int64, md5, sliceMD5 string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"name":        name,
		"size":        size,
		"md5":         md5,
		"sliceMd5":    sliceMD5,
		"create_time": "1700000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	return []byte(base64.StdEncoding.EncodeToString(raw))
}
