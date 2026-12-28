package cloud189

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CASDataMissingError means the cloud has no matching entity data for the CAS
// hashes (likely harmonized/cleaned). It is deterministic and not retryable.
type CASDataMissingError struct {
	Detail string
}

func (e *CASDataMissingError) Error() string {
	if e.Detail != "" {
		return "天翼云端不存在可秒传的视频数据（资源可能已被和谐或清理）: " + e.Detail
	}
	return "天翼云端不存在可秒传的视频数据（资源可能已被和谐或清理）"
}

// IsCASDataMissing reports whether err is a deterministic missing-data error.
func IsCASDataMissing(err error) bool {
	if err == nil {
		return false
	}
	var target *CASDataMissingError
	if errors.As(err, &target) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"资源可能已被和谐", "not exist", "does not exist", "file not found", "文件不存在",
		"内容不存在", "fileDataExists",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// RestoreCASOptions describes a hash-only rapid restore of a CAS payload.
type RestoreCASOptions struct {
	ParentID  string
	Name      string
	Size      int64
	SliceSize int64
	MD5       string
	SliceMD5  string
	Overwrite bool
}

// RestoreCAS restores a file from a CAS payload without uploading any data.
// It follows the 189 flow used by OpenList-CAS:
//
//	initMultiUpload (fileName/fileSize/fileMd5/sliceSize/sliceMd5)
//	-> require fileDataExists == 1
//	-> commitMultiUploadFile
func (c *Client) RestoreCAS(ctx context.Context, opts RestoreCASOptions) (*Entry, error) {
	if strings.TrimSpace(opts.ParentID) == "" {
		return nil, fmt.Errorf("还原失败: 目标目录为空")
	}
	if strings.TrimSpace(opts.Name) == "" {
		return nil, fmt.Errorf("还原失败: 文件名为空")
	}
	if opts.Size < 0 || opts.SliceSize <= 0 {
		return nil, fmt.Errorf("还原失败: 文件大小或分片大小无效")
	}
	md5 := strings.ToUpper(strings.TrimSpace(opts.MD5))
	sliceMD5 := strings.ToUpper(strings.TrimSpace(opts.SliceMD5))
	if md5 == "" {
		return nil, fmt.Errorf("还原失败: 缺少文件 MD5")
	}
	if sliceMD5 == "" {
		sliceMD5 = md5
	}
	fileURL := c.uploadBase + "/person"
	params := Params{
		"parentFolderId": opts.ParentID,
		"fileName":       url.QueryEscape(opts.Name),
		"fileSize":       fmt.Sprint(opts.Size),
		"fileMd5":        md5,
		"sliceSize":      fmt.Sprint(opts.SliceSize),
		"sliceMd5":       sliceMD5,
		"lazyCheck":      "1",
	}
	var init initUploadResp
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/initMultiUpload", params, nil, &init); err != nil {
		return nil, fmt.Errorf("初始化 CAS 还原失败: %w", err)
	}
	if init.Data.UploadFileID == "" {
		return nil, fmt.Errorf("初始化 CAS 还原失败: 未返回 uploadFileId")
	}
	if init.Data.FileDataExists != 1 {
		return nil, &CASDataMissingError{Detail: "fileDataExists=0"}
	}
	opertype := "1"
	if opts.Overwrite {
		opertype = "3"
	}
	entry, err := c.commit(ctx, fileURL, Params{
		"uploadFileId": init.Data.UploadFileID,
		"isLog":        "0",
		"opertype":     opertype,
	})
	if err != nil {
		return nil, fmt.Errorf("提交 CAS 还原失败: %w", err)
	}
	return entry, nil
}

// GetDownloadURL returns the direct download URL for a 189 file ID, resolving
// intermediate redirects to the final CDN URL.
func (c *Client) GetDownloadURL(ctx context.Context, fileID string) (string, error) {
	if strings.TrimSpace(fileID) == "" {
		return "", fmt.Errorf("文件 ID 为空")
	}
	rawURL := c.apiBase + "/file/getFileDownloadUrl.action?" + url.Values{
		"fileId": {fileID},
		"dt":     {"3"},
		"flag":   {"1"},
	}.Encode()
	var resp struct {
		URL string `json:"fileDownloadUrl"`
	}
	if _, err := c.request(ctx, http.MethodGet, rawURL, nil, nil, &resp); err != nil {
		return "", fmt.Errorf("获取下载地址失败: %w", err)
	}
	u := strings.TrimSpace(html.UnescapeString(resp.URL))
	if u == "" {
		return "", fmt.Errorf("获取下载地址失败: 未返回 fileDownloadUrl")
	}
	if strings.HasPrefix(u, "//") {
		u = "https:" + u
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return "", fmt.Errorf("获取下载地址失败: 无效的地址协议")
	}
	if strings.HasPrefix(u, "http://") {
		u = "https://" + strings.TrimPrefix(u, "http://")
	}
	// Follow 189 intermediate redirects server-side so clients receive only
	// one final 302.
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: c.http.Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for hop := 0; hop < 4; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			break
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Range", "bytes=0-0")
		res, err := client.Do(req)
		if err != nil {
			break
		}
		loc := ""
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			loc = strings.TrimSpace(res.Header.Get("Location"))
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
		_ = res.Body.Close()
		if loc == "" {
			break
		}
		base, _ := url.Parse(u)
		next, perr := base.Parse(loc)
		if perr != nil {
			break
		}
		u = next.String()
		if strings.HasPrefix(u, "http://") {
			u = "https://" + strings.TrimPrefix(u, "http://")
		}
	}
	return u, nil
}

// ReadFile downloads a small remote file (for .cas metadata) into memory.
func (c *Client) ReadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 2 << 20
	}
	u, err := c.GetDownloadURL(ctx, fileID)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := (&http.Client{Timeout: 30 * time.Second, Transport: c.http.Transport}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("下载文件失败: HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("文件超过读取上限 %d 字节", maxBytes)
	}
	return data, nil
}
