package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func TestBrowseCacheLeaderCancelAndStaleFallback(t *testing.T) {
	srv := &Server{}
	var calls int32
	started := make(chan struct{})
	release := make(chan struct{})
	fn := func(ctx context.Context) ([]byte, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			close(started)
			<-release
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return []byte(`["stale"]`), nil
		}
		return nil, errors.New("upstream timeout")
	}
	ctx1, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		data, err := srv.cachedBrowseJSON(ctx1, "key", 20*time.Millisecond, false, fn)
		if err == nil && string(data) != `["stale"]` {
			err = fmt.Errorf("first data = %q", data)
		}
		first <- err
	}()
	<-started
	cancel() // leader's client went away

	var wg sync.WaitGroup
	wg.Add(1)
	var waiterData []byte
	var waiterErr error
	go func() {
		defer wg.Done()
		waiterData, waiterErr = srv.cachedBrowseJSON(context.Background(), "key", 20*time.Millisecond, false, fn)
	}()
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	if err := <-first; err != nil {
		t.Fatalf("canceled leader should still complete detached fetch: %v", err)
	}
	if waiterErr != nil || string(waiterData) != `["stale"]` {
		t.Fatalf("waiter data=%q err=%v", waiterData, waiterErr)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("singleflight calls = %d, want 1", n)
	}

	// Expired cache + upstream failure returns stale data instead of an error.
	time.Sleep(30 * time.Millisecond)
	data, err := srv.cachedBrowseJSON(context.Background(), "key", 20*time.Millisecond, false, fn)
	if err != nil || string(data) != `["stale"]` {
		t.Fatalf("stale fallback data=%q err=%v", data, err)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("calls after stale fetch = %d, want 2", n)
	}
}

func TestShareBrowseRefreshesStaleStoken(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	var tokenCalls, detailCalls int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/token":
			n := atomic.AddInt32(&tokenCalls, 1)
			fmt.Fprintf(w, `{"status":200,"code":0,"data":{"stoken":"T%d"}}`, n)
		case "/1/clouddrive/share/sharepage/detail":
			atomic.AddInt32(&detailCalls, 1)
			if r.URL.Query().Get("stoken") == "T1" {
				fmt.Fprint(w, `{"status":400,"code":41008,"message":"stoken失效"}`)
				return
			}
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"list":[{"fid":"F1","file_name":"E01.mkv","size":10,"dir":true}]},"metadata":{"_total":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(fake.URL)
	srv.qmu.Lock()
	srv.quark = q
	srv.qmu.Unlock()

	rec, _ := doJSONTest(t, handler, "POST", "/api/shares/browse", `{"shareUrl":"https://pan.quark.cn/s/abc"}`, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "E01.mkv") {
		t.Fatalf("share browse = %d %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&tokenCalls) != 2 || atomic.LoadInt32(&detailCalls) != 2 {
		t.Fatalf("expected token refresh retry: token=%d detail=%d", tokenCalls, detailCalls)
	}
	// Cached success avoids another upstream round-trip.
	rec, _ = doJSONTest(t, handler, "POST", "/api/shares/browse", `{"shareUrl":"https://pan.quark.cn/s/abc"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("cached share browse = %d", rec.Code)
	}
	if atomic.LoadInt32(&tokenCalls) != 2 || atomic.LoadInt32(&detailCalls) != 2 {
		t.Fatalf("cache should prevent extra calls: token=%d detail=%d", tokenCalls, detailCalls)
	}
}

func TestShareBrowseDefinitiveLinkErrorDoesNotRefreshToken(t *testing.T) {
	srv, _, handler, ck := newTestShareServer(t)
	var tokenCalls int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/token":
			atomic.AddInt32(&tokenCalls, 1)
			fmt.Fprint(w, `{"status":200,"code":0,"data":{"stoken":"T1"}}`)
		case "/1/clouddrive/share/sharepage/detail":
			fmt.Fprint(w, `{"status":400,"code":41008,"message":"分享链接已过期"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(fake.URL)
	srv.qmu.Lock()
	srv.quark = q
	srv.qmu.Unlock()
	rec, _ := doJSONTest(t, handler, "POST", "/api/shares/browse", `{"shareUrl":"https://pan.quark.cn/s/abc"}`, ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "过期") {
		t.Fatalf("definitive link error = %d %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&tokenCalls) != 1 {
		t.Fatalf("definitive link error must not refresh token: tokenCalls=%d", tokenCalls)
	}
}

func TestTransferBrowseUsesCacheAndForwardsFID(t *testing.T) {
	_, st, handler, ck := newTestShareServer(t)
	var mu sync.Mutex
	var calls []string
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.RawQuery)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "dir-" + r.URL.Query().Get("fid"), "id": "D1", "isDir": true}})
	}))
	t.Cleanup(nodeSrv.Close)
	nodeID, err := st.SaveTransferNode(&store.TransferNode{Name: "节点", URL: nodeSrv.URL, Token: "tok", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("/api/transfer/browse?nodeId=%d&cloud=quark&accountId=11&fid=D1", nodeID)
	rec, _ := doJSONTest(t, handler, "GET", url, ``, ck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dir-D1") {
		t.Fatalf("browse = %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSONTest(t, handler, "GET", url, ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("cached browse = %d", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || !strings.Contains(calls[0], "fid=D1") || strings.Contains(calls[0], "path=") {
		t.Fatalf("node browse calls = %v", calls)
	}
}
