// Package quark is a minimal Quark Drive (夸克网盘) client using the web API
// and a browser cookie.
package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/uhttp"
)

const (
	apiBase      = "https://drive.quark.cn/1/clouddrive"
	shareAPIBase = "https://drive-pc.quark.cn/1/clouddrive"
	referer      = "https://pan.quark.cn"
	userAgent    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) quark-cloud-drive/2.5.20 Chrome/100.0.4896.160 " +
		"Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch"
)

// newTransport delegates to the shared uhttp transport: HTTP/1.1 (no HTTP/2,
// the fix for "http2: timeout awaiting response headers"), SSRF-guarded dial,
// and sane timeouts so a wedged connection errors out instead of hanging.
func newTransport(responseHeaderTimeout time.Duration) *http.Transport {
	return uhttp.NewTransport(responseHeaderTimeout)
}

// DriveRoot is the Quark root folder id.
const DriveRoot = "0"

// Options configures the client.
type Options struct {
	Cookie string
	// OnCookie is called when the session cookie is refreshed.
	OnCookie func(string)
}

// Client is a Quark Drive API client.
type Client struct {
	mu     sync.Mutex
	cookie string
	http   *http.Client
	trans  *http.Transport

	onCookie func(string)
	testBase string
}

// New creates a client.
func New(opts Options) *Client {
	tr := newTransport(30 * time.Second)
	return &Client{
		cookie:   strings.TrimSpace(opts.Cookie),
		onCookie: opts.OnCookie,
		trans:    tr,
		http: &http.Client{
			Timeout:   0, // streaming bodies need no overall timeout
			Transport: tr,
		},
	}
}

// CloseIdleConnections drops pooled keep-alive connections. A stalled or
// aborted request can leave a half-dead HTTP/2 stream that makes every later
// request hang until the response-header timeout; dropping the pool forces the
// next attempt onto a fresh connection. Called before each transfer retry.
func (c *Client) CloseIdleConnections() {
	if c.trans != nil {
		c.trans.CloseIdleConnections()
	}
}

// SetTestBase rewrites all quark API calls to a local test server.
// Not used outside tests.
func (c *Client) SetTestBase(base string) {
	c.mu.Lock()
	c.testBase = base
	c.mu.Unlock()
	c.http.Transport = &testRewriteTransport{base: base, original: c.http.Transport}
}

// TestBase returns the test rewrite base, if SetTestBase was used.
func (c *Client) TestBase() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.testBase
}

type testRewriteTransport struct {
	base     string
	original http.RoundTripper
}

func (t *testRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(t.base)
	if err != nil {
		return nil, err
	}
	req.URL.Scheme = u.Scheme
	req.URL.Host = u.Host
	return t.original.RoundTrip(req)
}

// Cookie returns the current cookie string.
func (c *Client) Cookie() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cookie
}

// Entry is a file or folder in Quark.
type Entry struct {
	FID      string
	Name     string
	Size     int64
	IsDir    bool
	Category int
	Modified time.Time
}

type apiResp struct {
	Status  int    `json:"status"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any, out any) ([]byte, error) {
	return c.requestBase(ctx, apiBase, method, path, query, body, out)
}

func (c *Client) requestBase(ctx context.Context, base, method, path string, query url.Values, body any, out any) ([]byte, error) {
	attempts := 1
	if isSafeReadRequest(method, path) {
		attempts = len(RetryBackoffs) + 1
	}
	var data []byte
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		data, err = c.requestBaseOnce(ctx, base, method, path, query, body, out)
		if err == nil {
			return data, nil
		}
		if attempt == attempts-1 || !IsTransientError(err) {
			return nil, err
		}
		if !sleepRetry(ctx, attempt) {
			return nil, ctx.Err()
		}
	}
	return data, err
}

func (c *Client) requestBaseOnce(ctx context.Context, base, method, path string, query url.Values, body any, out any) ([]byte, error) {
	u := base + path
	if query == nil {
		query = url.Values{}
	}
	query.Set("pr", "ucpro")
	query.Set("fr", "pc")
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u+"?"+query.Encode(), rdr)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	req.Header.Set("Cookie", c.cookie)
	c.mu.Unlock()
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Referer", referer)
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	c.mergeCookies(resp.Cookies())
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var apiErr apiResp
	_ = json.Unmarshal(data, &apiErr)
	if apiErr.Status >= 400 || apiErr.Code != 0 {
		msg := apiErr.Message
		if msg == "" {
			msg = fmt.Sprintf("http %d", resp.StatusCode)
		}
		return nil, &APIError{HTTPStatus: resp.StatusCode, Status: apiErr.Status, Code: apiErr.Code, Message: msg}
	}
	if resp.StatusCode >= 400 {
		return nil, &APIError{HTTPStatus: resp.StatusCode, Raw: fmt.Sprintf("夸克 http %d: %.200s", resp.StatusCode, string(data))}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func (c *Client) mergeCookies(cookies []*http.Cookie) {
	if len(cookies) == 0 {
		return
	}
	// Upstream OpenList keeps Quark's login stable by absorbing the refreshed
	// session cookies (__puus, and __pus for some endpoints) from every
	// response and persisting them immediately. Only those session keys are
	// updated; unrelated cookies are preserved untouched.
	c.mu.Lock()
	pairs := map[string]string{}
	order := []string{}
	keys := map[string]string{}
	for _, part := range strings.Split(c.cookie, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && k != "" {
			if _, exists := pairs[k]; !exists {
				order = append(order, k)
			}
			pairs[k] = v
			keys[strings.ToLower(k)] = k
		}
	}
	changed := false
	for _, ck := range cookies {
		if ck.Name == "" {
			continue
		}
		low := strings.ToLower(ck.Name)
		if low != "__puus" && low != "__pus" {
			continue
		}
		name := ck.Name
		if existing, ok := keys[low]; ok {
			name = existing
		} else {
			keys[low] = name
			order = append(order, name)
		}
		if pairs[name] != ck.Value {
			pairs[name] = ck.Value
			changed = true
		}
	}
	if !changed {
		c.mu.Unlock()
		return
	}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		parts = append(parts, k+"="+pairs[k])
	}
	c.cookie = strings.Join(parts, "; ")
	updated := c.cookie
	cb := c.onCookie
	c.mu.Unlock()
	if cb != nil {
		cb(updated)
	}
}

type sortItem struct {
	FID        string `json:"fid"`
	FileName   string `json:"file_name"`
	Size       int64  `json:"size"`
	File       bool   `json:"file"`
	Category   int    `json:"category"`
	UpdatedAt  int64  `json:"updated_at"`
	LCreatedAt int64  `json:"l_created_at"`
}

type sortResp struct {
	Data struct {
		List []sortItem `json:"list"`
	} `json:"data"`
	Metadata struct {
		Total int `json:"_total"`
	} `json:"metadata"`
}

func (c *Client) fetchSortPage(ctx context.Context, fid string, page int) ([]sortItem, int, error) {
	q := url.Values{}
	q.Set("pdir_fid", fid)
	q.Set("_size", "100")
	q.Set("_page", strconv.Itoa(page))
	q.Set("_fetch_total", "1")
	q.Set("fetch_all_file", "1")
	q.Set("fetch_risk_file_name", "1")
	q.Set("_sort", "file_type:asc,file_name:asc")
	var resp sortResp
	if _, err := c.request(ctx, http.MethodGet, "/file/sort", q, nil, &resp); err != nil {
		return nil, 0, err
	}
	return resp.Data.List, resp.Metadata.Total, nil
}

func sortItemsToEntries(items []sortItem) []Entry {
	out := make([]Entry, 0, len(items))
	for _, f := range items {
		out = append(out, Entry{
			FID:      f.FID,
			Name:     html.UnescapeString(f.FileName),
			Size:     f.Size,
			IsDir:    !f.File,
			Category: f.Category,
			Modified: time.UnixMilli(f.UpdatedAt),
		})
	}
	return out
}

// List returns all entries of a folder. Large folders use bounded concurrent
// page fetches once the API reports a total; failures are retried by the
// safe-read retry layer.
func (c *Client) List(ctx context.Context, fid string) ([]Entry, error) {
	first, total, err := c.fetchSortPage(ctx, fid, 1)
	if err != nil {
		return nil, err
	}
	out := sortItemsToEntries(first)
	if total > 100 {
		pages := (total + 99) / 100
		if pages > 500 {
			pages = 500
		}
		if pages > 1 {
			results := make([][]sortItem, pages-1)
			errs := make([]error, pages-1)
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for p := 2; p <= pages; p++ {
				p := p
				wg.Add(1)
				go func() {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						errs[p-2] = ctx.Err()
						return
					}
					items, _, err := c.fetchSortPage(ctx, fid, p)
					if err != nil {
						errs[p-2] = err
						return
					}
					results[p-2] = items
				}()
			}
			wg.Wait()
			for _, err := range errs {
				if err != nil {
					return nil, err
				}
			}
			for _, items := range results {
				out = append(out, sortItemsToEntries(items)...)
			}
			return out, nil
		}
	}
	// Fallback for servers that don't report total: sequential until short page.
	if total == 0 && len(first) >= 100 {
		for page := 2; ; page++ {
			items, _, err := c.fetchSortPage(ctx, fid, page)
			if err != nil {
				return nil, err
			}
			out = append(out, sortItemsToEntries(items)...)
			if len(items) < 100 {
				break
			}
		}
	}
	return out, nil
}

// ResolvePath walks a slash separated path from the root and returns its fid.
func (c *Client) ResolvePath(ctx context.Context, path string) (string, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	id := DriveRoot
	if path == "" {
		return id, nil
	}
	for _, part := range strings.Split(path, "/") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		entries, err := c.List(ctx, id)
		if err != nil {
			return "", err
		}
		found := false
		for _, e := range entries {
			if e.IsDir && e.Name == part {
				id = e.FID
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("夸克目录不存在: %s", part)
		}
	}
	return id, nil
}

type downResp struct {
	Data []struct {
		DownloadURL string `json:"download_url"`
	} `json:"data"`
}

// DownloadLink returns a direct download URL and the headers required to use it.
func (c *Client) DownloadLink(ctx context.Context, fid string) (string, http.Header, error) {
	var resp downResp
	if _, err := c.request(ctx, http.MethodPost, "/file/download", nil, map[string]any{
		"fids": []string{fid},
	}, &resp); err != nil {
		return "", nil, err
	}
	if len(resp.Data) == 0 || resp.Data[0].DownloadURL == "" {
		return "", nil, fmt.Errorf("未获取到夸克下载地址")
	}
	h := http.Header{}
	h.Set("Cookie", c.Cookie())
	h.Set("Referer", referer)
	h.Set("User-Agent", userAgent)
	return resp.Data[0].DownloadURL, h, nil
}

type deleteResp struct {
	Data struct {
		TaskID string `json:"task_id"`
	} `json:"data"`
}

// Delete moves files to the recycle bin and then purges them, freeing quota.
func (c *Client) Delete(ctx context.Context, fids ...string) error {
	var resp deleteResp
	if _, err := c.request(ctx, http.MethodPost, "/file/delete", nil, map[string]any{
		"action_type":  2,
		"filelist":     fids,
		"exclude_fids": []string{},
	}, &resp); err != nil {
		return err
	}
	if resp.Data.TaskID != "" {
		_ = c.waitTask(ctx, resp.Data.TaskID)
	}
	return c.purgeRecycle(ctx, fids...)
}

func (c *Client) waitTask(ctx context.Context, taskID string) error {
	_, err := c.waitTaskResultBase(ctx, apiBase, taskID)
	return err
}

type taskResp struct {
	Data struct {
		Status    int    `json:"status"`
		TaskTitle string `json:"task_title"`
		SaveAs    struct {
			SaveAsTopFIDs []string `json:"save_as_top_fids"`
		} `json:"save_as"`
	} `json:"data"`
}

// waitTaskResult polls /task on the share API host until status 2 and returns
// the saved top-level fids produced by a share save task.
func (c *Client) waitTaskResult(ctx context.Context, taskID string) ([]string, error) {
	return c.waitTaskResultBase(ctx, shareAPIBase, taskID)
}

func (c *Client) waitTaskResultBase(ctx context.Context, base, taskID string) ([]string, error) {
	for i := 0; i < 120; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := url.Values{}
		q.Set("task_id", taskID)
		q.Set("retry_index", strconv.Itoa(i))
		var resp taskResp
		if _, err := c.requestBase(ctx, base, http.MethodGet, "/task", q, nil, &resp); err != nil {
			return nil, err
		}
		if resp.Data.Status == 2 {
			return resp.Data.SaveAs.SaveAsTopFIDs, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("夸克任务超时: %s", taskID)
}

func (c *Client) purgeRecycle(ctx context.Context, fids ...string) error {
	wanted := map[string]bool{}
	for _, fid := range fids {
		wanted[fid] = true
	}
	var records []string
	for page := 1; page <= 10; page++ {
		var list struct {
			Data struct {
				List []struct {
					RecordID string `json:"record_id"`
					FID      string `json:"fid"`
				} `json:"list"`
			} `json:"data"`
		}
		q := url.Values{}
		q.Set("_page", strconv.Itoa(page))
		q.Set("_size", "100")
		if _, err := c.request(ctx, http.MethodGet, "/file/recycle/list", q, nil, &list); err != nil {
			return err
		}
		if len(list.Data.List) == 0 {
			break
		}
		for _, item := range list.Data.List {
			if wanted[item.FID] && item.RecordID != "" {
				records = append(records, item.RecordID)
			}
		}
		if len(records) >= len(wanted) {
			break
		}
	}
	if len(records) == 0 {
		return nil
	}
	_, err := c.request(ctx, http.MethodPost, "/file/recycle/remove", nil, map[string]any{
		"select_mode": 2,
		"record_list": records,
	}, nil)
	return err
}

// Capacity describes Quark disk usage.
type Capacity struct {
	Total int64 `json:"total_capacity"`
	Used  int64 `json:"use_capacity"`
}

// Capacity returns the account quota.
func (c *Client) Capacity(ctx context.Context) (*Capacity, error) {
	q := url.Values{}
	q.Set("fetch_subscribe", "false")
	q.Set("fetch_identity", "false")
	q.Set("_ch", "home")
	var resp struct {
		Data Capacity `json:"data"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/member", q, nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

type DownloadInfo struct {
	URL    string
	Header http.Header
}

// SupportsRange reports whether the CDN honours HTTP range requests.
func (c *Client) SupportsRange(ctx context.Context, info DownloadInfo) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return false
	}
	for k, vs := range info.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return resp.StatusCode == http.StatusPartialContent
}

// OpenRange opens the inclusive byte range [start, end] of the download,
// delegating to uhttp.DoRange (Range validation + 200-fallback + HTTP/1.1).
func (c *Client) OpenRange(ctx context.Context, info DownloadInfo, start, end int64) (io.ReadCloser, error) {
	return uhttp.DoRange(ctx, c.http, info.URL, info.Header, start, end-start+1)
}

// FetchRange returns a reader over [start, start+length), the FetchFunc shape
// the Downloader needs. Same validated path as OpenRange.
func (c *Client) FetchRange(ctx context.Context, info DownloadInfo, start, length int64) (io.ReadCloser, error) {
	return uhttp.DoRange(ctx, c.http, info.URL, info.Header, start, length)
}

// SupportsRange reports whether the CDN honours HTTP range requests.
func (c *Client) OpenDownload(ctx context.Context, info DownloadInfo, offset int64) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return nil, 0, err
	}
	for k, vs := range info.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, 0, fmt.Errorf("夸克下载失败: HTTP %d %.200s", resp.StatusCode, string(body))
	}
	return resp.Body, resp.ContentLength, nil
}
