package cloud189

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

// sliceSizeCandidates returns the order in which slice sizes are probed.
//
// Q2T_SLICE_SIZE_MB (comma separated MiB values) pins the ladder, which lets
// an operator align exactly with the official client's value.
func sliceSizeCandidates(size, preferred int64) []int64 {
	out := []int64{}
	seen := map[int64]bool{}
	if v := os.Getenv("Q2T_SLICE_SIZE_MB"); v != "" {
		for _, part := range strings.Split(v, ",") {
			var mb int64
			if _, err := fmt.Sscan(strings.TrimSpace(part), &mb); err == nil && mb > 0 {
				c := mb * 1024 * 1024
				if (size+c-1)/c <= cas.MaxPartsLarge && !seen[c] {
					seen[c] = true
					out = append(out, c)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// Probe order (operator decision): 20 MiB first because it keeps the
	// 19.5 GiB class of files at 1000 legal parts, then the formula value,
	// then larger multiples — all bounded by the 1999-part ceiling.
	for _, c := range cas.SliceSizeCandidates(size) {
		if c > 0 && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if preferred > 0 && !seen[preferred] {
		out = append(out, preferred)
	}
	if len(out) == 0 {
		out = []int64{preferred}
	}
	return out
}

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
	// SliceSize is the slice size the endpoint actually accepted.
	SliceSize int64
}

// ID returns the server-side upload session id (断点续传检查点用)。
func (s *UploadSession) ID() string { return s.uploadFileID }

// SliceSizeIs reports the slice size the endpoint actually accepted.
func (s *UploadSession) SliceSizeIs() int64 { return s.sliceSize }

// InvalidPartSizeError means the endpoint rejected the requested slice size.
type InvalidPartSizeError struct {
	SliceSize int64
	Err       error
}

func (e *InvalidPartSizeError) Error() string {
	return fmt.Sprintf("分片大小 %d MiB 被服务端拒绝（InvalidPartSize）: %v", e.SliceSize/(1024*1024), e.Err)
}

func (e *InvalidPartSizeError) Unwrap() error { return e.Err }

// IsInvalidPartSize reports whether err is the endpoint's InvalidPartSize.
func IsInvalidPartSize(err error) bool {
	var ip *InvalidPartSizeError
	if errors.As(err, &ip) {
		return true
	}
	return err != nil && strings.Contains(strings.ToValidUTF8(err.Error(), ""), "InvalidPartSize")
}

// BeginUpload opens a streaming upload session (initMultiUpload).
//
// sliceSize is tried first; when the endpoint answers InvalidPartSize the
// candidate list from cas.SliceSizeCandidates is probed upwards, because 189
// rejects some slice sizes that look legal by part-count alone. The accepted
// value is stored in the session (Session.SliceSize).
func (c *Client) BeginUpload(ctx context.Context, parentID, name string, size, sliceSize int64) (*UploadSession, error) {
	s, _, err := c.beginUpload(ctx, parentID, name, size, sliceSize)
	return s, err
}

// BeginUploadWithSize is BeginUpload returning the slice size actually
// accepted by the endpoint.
func (c *Client) BeginUploadWithSize(ctx context.Context, parentID, name string, size, sliceSize int64) (*UploadSession, int64, error) {
	return c.beginUpload(ctx, parentID, name, size, sliceSize)
}

// RestoreUploadSession rebuilds a session from a previous initMultiUpload
// （断点续传）: no init call — the server tracks accepted parts per
// uploadFileID, so missing parts are re-PUT with their digests and Commit
// finalizes as usual. If the session has expired server-side the resumed
// part PUTs fail and the caller falls back to a fresh full transfer.
func (c *Client) RestoreUploadSession(uploadFileID string, size, sliceSize int64) *UploadSession {
	return &UploadSession{
		c:            c,
		fileURL:      c.uploadBase + "/person",
		uploadFileID: uploadFileID,
		size:         size,
		sliceSize:    sliceSize,
		SliceSize:    sliceSize,
	}
}

func (c *Client) beginUpload(ctx context.Context, parentID, name string, size, sliceSize int64) (*UploadSession, int64, error) {
	fileURL := c.uploadBase + "/person"
	candidates := sliceSizeCandidates(size, sliceSize)
	var lastErr error
	for _, cand := range candidates {
		reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		params := Params{
			"parentFolderId": parentID,
			"fileName":       url.QueryEscape(name),
			"fileSize":       fmt.Sprint(size),
			"sliceSize":      fmt.Sprint(cand),
			"lazyCheck":      "1",
		}
		var init initUploadResp
		_, err := c.request(reqCtx, http.MethodGet, fileURL+"/initMultiUpload", params, nil, &init)
		cancel()
		if err != nil {
			if IsInvalidPartSize(err) {
				lastErr = &InvalidPartSizeError{SliceSize: cand, Err: err}
				continue // try the next candidate
			}
			return nil, 0, fmt.Errorf("初始化上传失败: %w", err)
		}
		if init.Data.UploadFileID == "" {
			return nil, 0, fmt.Errorf("初始化上传失败: 未返回 uploadFileId")
		}
		return &UploadSession{
			c:            c,
			fileURL:      fileURL,
			uploadFileID: init.Data.UploadFileID,
			size:         size,
			sliceSize:    cand,
			Rapid:        init.Data.FileDataExists == 1,
			SliceSize:    cand,
		}, cand, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("初始化上传失败")
	}
	return nil, 0, fmt.Errorf("初始化上传失败: %w", lastErr)
}

// Upload watchdog knobs (variables so tests can shrink them).
var (
	uploadStallTimeout = 60 * time.Second
	partBaseTimeout    = 5 * time.Minute
)

// partTimeout bounds one slice PUT: at least partBaseTimeout and enough time
// to sustain 10 KiB/s. Combined with the stall watchdog this means a wedged
// connection dies quickly while a slow-but-moving one still finishes.
func partTimeout(length int64) time.Duration {
	return partBaseTimeout + time.Duration(length/(10*1024))*time.Second
}

// UploadPart sends one slice. partNumber is 1-based; partB64 is the
// base64(raw slice md5) used by the 189 partInfo parameter.
//
// The request body reader should be an io.Seeker so retries re-send the same
// bytes. Each attempt is bounded by a stall watchdog (no data moved for a
// while) and an overall deadline, so a wedged connection can never hang the
// pipeline forever.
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
		urls, err := s.c.getUploadURLEntries(ctx, s.fileURL, s.uploadFileID, []string{partInfo})
		if err != nil {
			lastErr = err
			continue
		}
		if seeker, ok := r.(io.Seeker); ok {
			_, _ = seeker.Seek(0, io.SeekStart)
		}
		if err := s.sendPart(ctx, urls[0].requestURL, urls[0].headers, r, length); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func (s *UploadSession) sendPart(ctx context.Context, rawURL string, headers map[string]string, r io.Reader, length int64) error {
	aCtx, cancel := context.WithTimeout(ctx, partTimeout(length))
	defer cancel()

	// Stall watchdog: abort when the body stops moving. This is the upload
	// side of the download-side stall guard; without it a wedged PUT wedges
	// the whole streaming pipeline (its memory token is never released).
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	watched := &activityReader{r: r, last: &lastActivity}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := uploadStallTimeout / 4
		if tick > 10*time.Second {
			tick = 10 * time.Second
		}
		if tick < 50*time.Millisecond {
			tick = 50 * time.Millisecond
		}
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-aCtx.Done():
				return
			case <-ticker.C:
				if time.Since(time.Unix(0, lastActivity.Load())) > uploadStallTimeout {
					cancel()
					return
				}
			}
		}
	}()

	req, err := http.NewRequestWithContext(aCtx, http.MethodPut, rawURL, watched)
	if err != nil {
		return err
	}
	req.ContentLength = length
	q := req.URL.Query()
	for k, v := range clientSuffix() {
		q.Set(k, v[0])
	}
	req.URL.RawQuery = q.Encode()
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.c.http.Do(req)
	if err != nil {
		if aCtx.Err() != nil && ctx.Err() == nil {
			return fmt.Errorf("上传停滞或超时，已中止本次分片: %w", err)
		}
		return err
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
		return &erron
	}
	return fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, string(body))
}

// PartURL is a signed per-slice upload URL.
type PartURL struct {
	PartNumber int
	URL        string
	Headers    map[string]string
}

// FetchPartURLs returns signed URLs for several parts in ONE API request.
func (s *UploadSession) FetchPartURLs(ctx context.Context, partInfos []string) ([]PartURL, error) {
	entries, err := s.c.getUploadURLEntries(ctx, s.fileURL, s.uploadFileID, partInfos)
	if err != nil {
		return nil, err
	}
	out := make([]PartURL, 0, len(entries))
	for _, e := range entries {
		out = append(out, PartURL{PartNumber: e.partNumber, URL: e.requestURL, Headers: e.headers})
	}
	return out, nil
}

// SendPart PUTs one slice to a previously fetched signed URL.
func (s *UploadSession) SendPart(ctx context.Context, pu PartURL, r io.Reader, length int64) error {
	return s.sendPart(ctx, pu.URL, pu.Headers, r, length)
}

// activityReader tracks body activity for the stall watchdog.
type activityReader struct {
	r    io.Reader
	last *atomic.Int64
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// Commit finishes the upload with the final digests and returns the file.
func (s *UploadSession) Commit(ctx context.Context, md5Hex, sliceMD5 string, overwrite bool) (*Entry, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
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
	entry, err := s.c.commit(cctx, s.fileURL, params)
	if err != nil {
		return nil, fmt.Errorf("提交上传失败: %w", err)
	}
	return entry, nil
}

// getUploadURLEntries fetches upload URLs for several parts in ONE request
// (the 189 API accepts comma-joined partInfo). Batched lookups remove one
// round trip per slice, which dominates latency at high part rates.
func (c *Client) getUploadURLEntries(ctx context.Context, fileURL, uploadFileID string, partInfos []string) ([]uploadURLEntry, error) {
	if len(partInfos) == 0 {
		return nil, errors.New("no partInfo")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var resp uploadURLsResp
	params := Params{
		"uploadFileId": uploadFileID,
		"partInfo":     strings.Join(partInfos, ","),
	}
	if _, err := c.request(ctx, http.MethodGet, fileURL+"/getMultiUploadUrls", params, nil, &resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 {
		return nil, fmt.Errorf("未获取到分片上传地址")
	}
	out := make([]uploadURLEntry, 0, len(resp.Data))
	for key, raw := range resp.Data {
		partNumber, _ := parsePartKey(key)
		out = append(out, uploadURLEntry{
			partNumber: partNumber,
			requestURL: raw.RequestURL,
			headers:    parseHTTPHeader(raw.RequestHeader),
		})
	}
	sortUploadEntries(out)
	return out, nil
}

func parsePartKey(key string) (int, error) {
	var n int
	_, err := fmt.Sscanf(key, "partNumber_%d", &n)
	return n, err
}

func sortUploadEntries(entries []uploadURLEntry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].partNumber < entries[j-1].partNumber; j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

// getUploadURLEntry is the single-part convenience wrapper.
func (c *Client) getUploadURLEntry(ctx context.Context, fileURL, uploadFileID, partInfo string) (*uploadURLEntry, error) {
	entries, err := c.getUploadURLEntries(ctx, fileURL, uploadFileID, []string{partInfo})
	if err != nil {
		return nil, err
	}
	return &entries[0], nil
}
