package backup

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
)

// WebDAVEntry describes one remote collection or file.
type WebDAVEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
}

// WebDAVClient is a small WebDAV client covering MKCOL, PROPFIND, PUT, MOVE
// and DELETE over Basic Auth.
type WebDAVClient struct {
	BaseURL  *url.URL
	Username string
	Password string
	HTTP     *http.Client
}

// NewWebDAVClient validates the base URL and returns a client.
func NewWebDAVClient(rawURL, username, password string) (*WebDAVClient, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("WebDAV 地址不能为空")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("WebDAV 地址必须是 http:// 或 https:// 开头的有效地址")
	}
	return &WebDAVClient{
		BaseURL:  u,
		Username: username,
		Password: password,
		HTTP:     &http.Client{},
	}, nil
}

// NormalizeRemoteDir normalizes a directory path relative to the WebDAV base
// URL. Empty means root "/".
func NormalizeRemoteDir(dir string) string {
	dir = strings.TrimSpace(strings.ReplaceAll(dir, "\\", "/"))
	if dir == "" {
		return "/"
	}
	if !strings.HasPrefix(dir, "/") {
		dir = "/" + dir
	}
	clean := path.Clean(dir)
	if clean == "." {
		return "/"
	}
	return clean
}

func encodePathSegments(p string) string {
	if p == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		out = append(out, url.PathEscape(part))
	}
	if len(out) == 0 {
		return ""
	}
	return "/" + strings.Join(out, "/")
}

// urlFor returns the URL for a remote dir/file relative to the base URL.
func (c *WebDAVClient) urlFor(remotePath string) string {
	basePath := strings.TrimRight(c.BaseURL.Path, "/")
	escaped := encodePathSegments(remotePath)
	u := *c.BaseURL
	u.Path = basePath + escaped
	u.RawPath = ""
	// Preserve base path percent-encoding nuances by letting URL re-encode Path.
	return u.String()
}

// dirURL returns the collection URL with a trailing slash.
func (c *WebDAVClient) dirURL(remotePath string) string {
	u := c.urlFor(remotePath)
	if !strings.HasSuffix(u, "/") {
		u += "/"
	}
	return u
}

func (c *WebDAVClient) newReq(ctx context.Context, method, target string, body io.Reader, size int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if c.Username != "" || c.Password != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	req.Header.Set("User-Agent", "189pic-backup/1")
	return req, nil
}

func (c *WebDAVClient) do(ctx context.Context, method, target string, body io.Reader, size int64, headers map[string]string) (*http.Response, []byte, error) {
	req, err := c.newReq(ctx, method, target, body, size)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp, raw, nil
}

func statusError(op string, resp *http.Response, raw []byte) error {
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg != "" {
		return fmt.Errorf("WebDAV %s 失败: HTTP %d %s", op, resp.StatusCode, msg)
	}
	return fmt.Errorf("WebDAV %s 失败: HTTP %d", op, resp.StatusCode)
}

// EnsureDir creates every segment of remoteDir when missing.
func (c *WebDAVClient) EnsureDir(ctx context.Context, remoteDir string) error {
	dir := NormalizeRemoteDir(remoteDir)
	if dir == "/" {
		return nil
	}
	segments := strings.Split(strings.Trim(dir, "/"), "/")
	cur := ""
	for _, seg := range segments {
		cur += "/" + seg
		resp, raw, err := c.do(ctx, "MKCOL", c.dirURL(cur), nil, -1, nil)
		if err != nil {
			return err
		}
		switch resp.StatusCode {
		case http.StatusCreated, http.StatusOK, http.StatusNoContent:
		case http.StatusMethodNotAllowed:
			// Already exists on most servers.
		default:
			return statusError("创建目录 "+cur, resp, raw)
		}
	}
	return nil
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string `xml:"href"`
	Propstat []struct {
		Prop struct {
			ResourceType struct {
				Collection *struct{} `xml:"collection"`
			} `xml:"resourcetype"`
		} `xml:"prop"`
	} `xml:"propstat"`
}

func (r davResponse) isDir() bool {
	for _, ps := range r.Propstat {
		if ps.Prop.ResourceType.Collection != nil {
			return true
		}
	}
	return false
}

// List returns direct children of remoteDir.
func (c *WebDAVClient) List(ctx context.Context, remoteDir string) ([]WebDAVEntry, error) {
	dir := NormalizeRemoteDir(remoteDir)
	body := `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/></d:prop></d:propfind>`
	resp, raw, err := c.do(ctx, "PROPFIND", c.dirURL(dir), strings.NewReader(body), int64(len(body)), map[string]string{
		"Depth":        "1",
		"Content-Type": "application/xml; charset=utf-8",
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, statusError("列目录", resp, raw)
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, fmt.Errorf("解析 WebDAV 目录失败: %w", err)
	}
	basePath := strings.TrimRight(c.BaseURL.Path, "/")
	reqPath := path.Join(basePath, dir)
	reqPath = strings.TrimRight(reqPath, "/")
	if reqPath == "" {
		reqPath = "/"
	}
	seen := map[string]bool{}
	out := make([]WebDAVEntry, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		href := strings.TrimSpace(r.Href)
		if href == "" {
			continue
		}
		hu, err := url.Parse(href)
		if err != nil {
			continue
		}
		rawPath, err := url.PathUnescape(hu.Path)
		if err != nil {
			rawPath = hu.Path
		}
		clean := strings.TrimRight(rawPath, "/")
		if clean == "" {
			clean = "/"
		}
		if clean == reqPath {
			continue
		}
		var rel string
		if strings.HasPrefix(clean, basePath+"/") {
			rel = strings.TrimPrefix(clean, basePath)
		} else if strings.HasPrefix(clean, reqPath+"/") {
			rel = path.Join(dir, strings.TrimPrefix(clean, reqPath+"/"))
		} else {
			name := path.Base(clean)
			rel = path.Join(dir, name)
		}
		if rel == "/" || rel == dir || seen[rel] {
			continue
		}
		// Only direct children.
		if path.Dir(strings.TrimSuffix(rel, "/")) != dir {
			continue
		}
		seen[rel] = true
		name := path.Base(rel)
		if name == "." || name == "/" || name == "" {
			continue
		}
		out = append(out, WebDAVEntry{Name: name, Path: rel, IsDir: r.isDir()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// Mkdir creates one subdirectory under parent.
func (c *WebDAVClient) Mkdir(ctx context.Context, parent, name string) (string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Trim(name, "/")
	if name == "" {
		return "", errors.New("目录名不能为空")
	}
	if strings.Contains(name, "/") {
		return "", errors.New("一次只能创建一级目录")
	}
	if name == "." || name == ".." {
		return "", errors.New("目录名非法")
	}
	target := path.Join(NormalizeRemoteDir(parent), name)
	resp, raw, err := c.do(ctx, "MKCOL", c.dirURL(target), nil, -1, nil)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusMethodNotAllowed {
		return "", statusError("创建目录", resp, raw)
	}
	return target, nil
}

// Test checks authentication and access to the base/directory.
func (c *WebDAVClient) Test(ctx context.Context, remoteDir string) error {
	_, err := c.List(ctx, remoteDir)
	return err
}

// Put uploads a local file to remoteDir/filename, trying temp upload + MOVE
// first and falling back to a direct PUT for servers without MOVE support.
func (c *WebDAVClient) Put(ctx context.Context, remoteDir, filename, localPath string) error {
	dir := NormalizeRemoteDir(remoteDir)
	if err := c.EnsureDir(ctx, dir); err != nil {
		return err
	}
	if strings.Contains(filename, "/") || filename == "" || filename == "." || filename == ".." {
		return errors.New("非法文件名")
	}
	finalPath := path.Join(dir, filename)
	tmpName := "." + filename + ".tmp"
	tmpPath := path.Join(dir, tmpName)
	if err := c.putFile(ctx, tmpPath, localPath); err != nil {
		return err
	}
	resp, raw, err := c.do(ctx, "MOVE", c.urlFor(tmpPath), nil, -1, map[string]string{
		"Destination": c.urlFor(finalPath),
		"Overwrite":   "T",
	})
	if err == nil && (resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK) {
		return nil
	}
	// Clean up the temp object and fall back to direct PUT.
	_, _, _ = c.do(ctx, "DELETE", c.urlFor(tmpPath), nil, -1, nil)
	_ = raw
	return c.putFile(ctx, finalPath, localPath)
}

func (c *WebDAVClient) putFile(ctx context.Context, remotePath, localPath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	resp, raw, err := c.do(ctx, "PUT", c.urlFor(remotePath), f, info.Size(), map[string]string{
		"Content-Type": "application/zip",
	})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return statusError("上传", resp, raw)
	}
	return nil
}

// Delete removes a remote object; 404 is treated as success.
func (c *WebDAVClient) Delete(ctx context.Context, remotePath string) error {
	resp, raw, err := c.do(ctx, "DELETE", c.urlFor(remotePath), nil, -1, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return statusError("删除", resp, raw)
	}
	return nil
}

// Prune keeps the newest retention files matching prefix in remoteDir.
func (c *WebDAVClient) Prune(ctx context.Context, remoteDir, prefix string, retention int) ([]string, error) {
	if retention <= 0 {
		return nil, nil
	}
	entries, err := c.List(ctx, remoteDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir || !strings.HasPrefix(e.Name, prefix) || !strings.HasSuffix(strings.ToLower(e.Name), ".zip") {
			continue
		}
		names = append(names, e.Name)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if len(names) <= retention {
		return nil, nil
	}
	var deleted []string
	for _, name := range names[retention:] {
		if err := c.Delete(ctx, path.Join(NormalizeRemoteDir(remoteDir), name)); err != nil {
			return deleted, err
		}
		deleted = append(deleted, name)
	}
	return deleted, nil
}
