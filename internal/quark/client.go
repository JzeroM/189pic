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
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	apiBase   = "https://drive.quark.cn/1/clouddrive"
	referer   = "https://pan.quark.cn"
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) quark-cloud-drive/2.5.20 Chrome/100.0.4896.160 " +
		"Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch"
)

// newTransport builds an HTTP transport with sane timeouts so a wedged
// connection errors out instead of hanging a sync run forever.
func newTransport(responseHeaderTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: 2 * time.Second,
	}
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
	c.http.Transport = &testRewriteTransport{base: base, original: c.http.Transport}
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
	u := apiBase + path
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
		return nil, fmt.Errorf("夸克接口错误: %s", msg)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("夸克 http %d: %.200s", resp.StatusCode, string(data))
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
	c.mu.Lock()
	defer c.mu.Unlock()
	pairs := map[string]string{}
	order := []string{}
	for _, part := range strings.Split(c.cookie, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && k != "" {
			if _, exists := pairs[k]; !exists {
				order = append(order, k)
			}
			pairs[k] = v
		}
	}
	changed := false
	for _, ck := range cookies {
		if ck.Name == "" {
			continue
		}
		if _, exists := pairs[ck.Name]; !exists {
			order = append(order, ck.Name)
		}
		if pairs[ck.Name] != ck.Value {
			pairs[ck.Name] = ck.Value
			changed = true
		}
	}
	if !changed {
		return
	}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		parts = append(parts, k+"="+pairs[k])
	}
	c.cookie = strings.Join(parts, "; ")
	if c.onCookie != nil {
		c.onCookie(c.cookie)
	}
}

type sortResp struct {
	Data struct {
		List []struct {
			FID        string `json:"fid"`
			FileName   string `json:"file_name"`
			Size       int64  `json:"size"`
			File       bool   `json:"file"`
			Category   int    `json:"category"`
			UpdatedAt  int64  `json:"updated_at"`
			LCreatedAt int64  `json:"l_created_at"`
		} `json:"list"`
	} `json:"data"`
}

// List returns all entries of a folder.
func (c *Client) List(ctx context.Context, fid string) ([]Entry, error) {
	out := make([]Entry, 0, 32) // never nil: JSON must be [] not null
	for page := 1; ; page++ {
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
			return nil, err
		}
		for _, f := range resp.Data.List {
			out = append(out, Entry{
				FID:      f.FID,
				Name:     html.UnescapeString(f.FileName),
				Size:     f.Size,
				IsDir:    !f.File,
				Category: f.Category,
				Modified: time.UnixMilli(f.UpdatedAt),
			})
		}
		if len(resp.Data.List) < 100 {
			break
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
	for i := 0; i < 60; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		q := url.Values{}
		q.Set("task_id", taskID)
		q.Set("retry_index", strconv.Itoa(i))
		var resp struct {
			Data struct {
				Status int `json:"status"`
			} `json:"data"`
		}
		if _, err := c.request(ctx, http.MethodGet, "/task", q, nil, &resp); err != nil {
			return err
		}
		if resp.Data.Status == 2 {
			return nil
		}
	}
	return nil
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

// OpenRange opens the inclusive byte range [start, end] of the download.
func (c *Client) OpenRange(ctx context.Context, info DownloadInfo, start, end int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range info.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("分段下载失败: HTTP %d %.200s", resp.StatusCode, string(body))
	}
	return resp.Body, nil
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
