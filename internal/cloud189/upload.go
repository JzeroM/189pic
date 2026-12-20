package cloud189

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// UploadOptions describes a multipart upload.
type UploadOptions struct {
	ParentID  string
	Name      string
	Size      int64
	SliceSize int64
	MD5       string // whole file md5, any case
	SliceMD5  string // 189 slice md5, any case
	// SliceB64s contains base64(raw md5) of every slice, in order.
	SliceB64s []string
	Source    io.ReaderAt
	Threads   int
	Overwrite bool
	Progress  func(doneBytes int64)
}

type uploadURLEntry struct {
	partNumber int
	requestURL string
	headers    map[string]string
}

// Upload creates a file through the 189 multipart upload API.
func (c *Client) Upload(ctx context.Context, opts UploadOptions) (*Entry, error) {
	entry, _, err := c.UploadEx(ctx, opts)
	return entry, err
}

// UploadEx is Upload plus the rapid flag: rapid is true when the upload hit
// 秒传 (the cloud already had the identical content and no data moved).
func (c *Client) UploadEx(ctx context.Context, opts UploadOptions) (*Entry, bool, error) {
	if opts.Threads < 1 {
		opts.Threads = 3
	}
	if opts.Threads > 8 {
		opts.Threads = 8
	}
	fileURL := c.uploadBase + "/person"
	params := Params{
		"parentFolderId": opts.ParentID,
		"fileName":       url.QueryEscape(opts.Name),
		"fileSize":       fmt.Sprint(opts.Size),
		"sliceSize":      fmt.Sprint(opts.SliceSize),
		"lazyCheck":      "1",
	}
	var init initUploadResp
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/initMultiUpload", params, nil, &init); err != nil {
		return nil, false, fmt.Errorf("初始化上传失败: %w", err)
	}
	if init.Data.UploadFileID == "" {
		return nil, false, fmt.Errorf("初始化上传失败: 未返回 uploadFileId")
	}

	partCount := 0
	if opts.Size > 0 {
		partCount = int((opts.Size + opts.SliceSize - 1) / opts.SliceSize)
	}
	rapid := init.Data.FileDataExists == 1
	if rapid && opts.Progress != nil {
		opts.Progress(opts.Size)
	}

	if !rapid {
		if partCount > 0 {
			if err := c.uploadWithProgress(ctx, fileURL, init.Data.UploadFileID, opts, partCount); err != nil {
				return nil, false, err
			}
		}
	}

	opertype := "1"
	if opts.Overwrite {
		opertype = "3"
	}
	commitParams := Params{
		"uploadFileId": init.Data.UploadFileID,
		"fileMd5":      strings.ToUpper(opts.MD5),
		"sliceMd5":     strings.ToUpper(opts.SliceMD5),
		"lazyCheck":    "1",
		"isLog":        "0",
		"opertype":     opertype,
	}
	entry, err := c.commit(ctx, fileURL, commitParams)
	if err != nil && rapid {
		// Rapid upload matched but commit failed: upload the real data and retry.
		rapid = false
		if partCount > 0 {
			if uerr := c.uploadWithProgress(ctx, fileURL, init.Data.UploadFileID, opts, partCount); uerr != nil {
				return nil, false, uerr
			}
			entry, err = c.commit(ctx, fileURL, commitParams)
		}
	}
	if err != nil {
		return nil, false, fmt.Errorf("提交上传失败: %w", err)
	}
	return entry, rapid, nil
}

func (c *Client) commit(ctx context.Context, fileURL string, params Params) (*Entry, error) {
	var resp commitUploadResp
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/commitMultiUploadFile", params, nil, &resp); err != nil {
		return nil, err
	}
	return &Entry{
		ID:      string(resp.File.UserFileID),
		Name:    resp.File.FileName,
		Size:    resp.File.FileSize,
		MD5:     resp.File.FileMD5,
		ModTime: time.Time(resp.File.CreateDate),
	}, nil
}

// uploadWithProgress uploads all parts while reporting byte-level progress
// (combined across the parallel part connections).
func (c *Client) uploadWithProgress(ctx context.Context, fileURL, uploadFileID string, opts UploadOptions, partCount int) error {
	var uploaded atomic.Int64
	stop := make(chan struct{})
	if opts.Progress != nil {
		go func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					opts.Progress(uploaded.Load())
				}
			}
		}()
	}
	err := c.uploadParts(ctx, fileURL, uploadFileID, opts, partCount, &uploaded)
	close(stop)
	if err != nil {
		return err
	}
	if opts.Progress != nil {
		opts.Progress(uploaded.Load())
	}
	return nil
}

func (c *Client) uploadParts(ctx context.Context, fileURL, uploadFileID string, opts UploadOptions, partCount int, uploaded *atomic.Int64) error {
	if len(opts.SliceB64s) != partCount {
		return fmt.Errorf("分片摘要数量不匹配: %d != %d", len(opts.SliceB64s), partCount)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var firstErr error
	var errOnce sync.Once
	jobs := make(chan int)
	var wg sync.WaitGroup

	workers := opts.Threads
	if workers > partCount {
		workers = partCount
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for part := range jobs {
				if ctx.Err() != nil {
					return
				}
				offset := int64(part-1) * opts.SliceSize
				length := opts.SliceSize
				if offset+length > opts.Size {
					length = opts.Size - offset
				}
				partInfo := fmt.Sprintf("%d-%s", part, opts.SliceB64s[part-1])
				if err := c.uploadPart(ctx, fileURL, uploadFileID, partInfo, offset, length, opts.Source, uploaded); err != nil {
					errOnce.Do(func() { firstErr = fmt.Errorf("上传分片 %d/%d 失败: %w", part, partCount, err) })
					cancel()
					return
				}
			}
		}()
	}
	for part := 1; part <= partCount; part++ {
		select {
		case <-ctx.Done():
			part = partCount + 1
		case jobs <- part:
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func (c *Client) uploadPart(ctx context.Context, fileURL, uploadFileID, partInfo string, offset, length int64, source io.ReaderAt, uploaded *atomic.Int64) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		u, err := c.getUploadURLEntry(ctx, fileURL, uploadFileID, partInfo)
		if err != nil {
			lastErr = err
			continue
		}
		section := io.NewSectionReader(source, offset, length)
		body := io.Reader(section)
		if uploaded != nil {
			body = &countingReader{r: section, counter: uploaded}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.requestURL, body)
		if err != nil {
			return err
		}
		req.ContentLength = length // signed PUTs need an exact length
		q := req.URL.Query()
		for k, v := range clientSuffix() {
			q.Set(k, v[0])
		}
		req.URL.RawQuery = q.Encode()
		for k, v := range u.headers {
			req.Header.Set(k, v)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		var erron RespErr
		if json.Unmarshal(respBody, &erron) != nil {
			_ = xml.Unmarshal(respBody, &erron)
		}
		if erron.HasError() {
			lastErr = &erron
		} else {
			lastErr = fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, string(respBody))
		}
	}
	return lastErr
}

// countingReader adds successfully read bytes to a shared counter so upload
// progress can be reported byte by byte instead of per part.
type countingReader struct {
	r       io.Reader
	counter *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.counter.Add(int64(n))
	}
	return n, err
}

func (c *Client) getUploadURLEntry(ctx context.Context, fileURL, uploadFileID, partInfo string) (*uploadURLEntry, error) {
	var resp uploadURLsResp
	params := Params{
		"uploadFileId": uploadFileID,
		"partInfo":     partInfo,
	}
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/getMultiUploadUrls", params, nil, &resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 {
		return nil, fmt.Errorf("未获取到分片上传地址")
	}
	keys := make([]string, 0, len(resp.Data))
	for k := range resp.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	key := keys[0]
	partNumber, _ := strconv.Atoi(strings.TrimPrefix(key, "partNumber_"))
	raw := resp.Data[key]
	return &uploadURLEntry{
		partNumber: partNumber,
		requestURL: raw.RequestURL,
		headers:    parseHTTPHeader(raw.RequestHeader),
	}, nil
}

func parseHTTPHeader(s string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(s, "&") {
		k, v, ok := strings.Cut(pair, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

// UploadBytes is a helper for small in-memory payloads such as .cas files.
func UploadBytes(ctx context.Context, c *Client, parentID, name string, data []byte, md5Hex, sliceMD5Hex string, sliceB64 string, threads int) (*Entry, error) {
	sliceSize := int64(10 * 1024 * 1024)
	return c.Upload(ctx, UploadOptions{
		ParentID:  parentID,
		Name:      name,
		Size:      int64(len(data)),
		SliceSize: sliceSize,
		MD5:       md5Hex,
		SliceMD5:  sliceMD5Hex,
		SliceB64s: []string{sliceB64},
		Source:    strings.NewReader(string(data)),
		Threads:   threads,
		Overwrite: true,
	})
}

// MimeByName returns a best-effort content type for a file name.
func MimeByName(name string) string {
	if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}
