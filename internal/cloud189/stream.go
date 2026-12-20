package cloud189

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// UploadSession is a streaming multipart upload: parts may be supplied as
// soon as their per-slice digest is known, without buffering the whole file.
type UploadSession struct {
	c            *Client
	fileURL      string
	uploadFileID string
	size         int64
	sliceSize    int64

	// Rapid reports that the cloud already has the file data (秒传): the
	// caller may skip sending parts entirely and just commit.
	Rapid bool
}

// BeginUpload opens a streaming upload session (initMultiUpload).
func (c *Client) BeginUpload(ctx context.Context, parentID, name string, size, sliceSize int64) (*UploadSession, error) {
	fileURL := c.uploadBase + "/person"
	params := Params{
		"parentFolderId": parentID,
		"fileName":       url.QueryEscape(name),
		"fileSize":       fmt.Sprint(size),
		"sliceSize":      fmt.Sprint(sliceSize),
		"lazyCheck":      "1",
	}
	var init initUploadResp
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/initMultiUpload", params, nil, &init); err != nil {
		return nil, fmt.Errorf("初始化上传失败: %w", err)
	}
	if init.Data.UploadFileID == "" {
		return nil, fmt.Errorf("初始化上传失败: 未返回 uploadFileId")
	}
	return &UploadSession{
		c:            c,
		fileURL:      fileURL,
		uploadFileID: init.Data.UploadFileID,
		size:         size,
		sliceSize:    sliceSize,
		Rapid:        init.Data.FileDataExists == 1,
	}, nil
}

// UploadPart sends one slice. partNumber is 1-based; partB64 is the
// base64(raw slice md5) used by the 189 partInfo parameter.
func (s *UploadSession) UploadPart(ctx context.Context, partNumber int, partB64 string, r io.Reader, length int64) error {
	partInfo := fmt.Sprintf("%d-%s", partNumber, partB64)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		u, err := s.c.getUploadURLEntry(ctx, s.fileURL, s.uploadFileID, partInfo)
		if err != nil {
			lastErr = err
			continue
		}
		if seeker, ok := r.(io.Seeker); ok {
			_, _ = seeker.Seek(0, io.SeekStart) // retry re-sends the same slice
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.requestURL, r)
		if err != nil {
			return err
		}
		req.ContentLength = length
		q := req.URL.Query()
		for k, v := range clientSuffix() {
			q.Set(k, v[0])
		}
		req.URL.RawQuery = q.Encode()
		for k, v := range u.headers {
			req.Header.Set(k, v)
		}
		resp, err := s.c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		var erron RespErr
		if json.Unmarshal(body, &erron) != nil {
			_ = xml.Unmarshal(body, &erron)
		}
		if erron.HasError() {
			lastErr = &erron
		} else {
			lastErr = fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, string(body))
		}
	}
	return lastErr
}

// Commit finishes the upload with the final digests and returns the file.
func (s *UploadSession) Commit(ctx context.Context, md5Hex, sliceMD5 string, overwrite bool) (*Entry, error) {
	opertype := "1"
	if overwrite {
		opertype = "3"
	}
	params := Params{
		"uploadFileId": s.uploadFileID,
		"fileMd5":      strings.ToUpper(md5Hex),
		"sliceMd5":     strings.ToUpper(sliceMD5),
		"lazyCheck":    "1",
		"isLog":        "0",
		"opertype":     opertype,
	}
	entry, err := s.c.commit(ctx, s.fileURL, params)
	if err != nil {
		return nil, fmt.Errorf("提交上传失败: %w", err)
	}
	return entry, nil
}
