package cloud189

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RootID is the personal-cloud root folder id.
const RootID = defaultFID

// List returns one page of entries in a folder.
func (c *Client) listPage(ctx context.Context, folderID string, page int) (*filesResp, error) {
	var resp filesResp
	u := c.apiBase + "/listFiles.action"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	q := req.URL.Query()
	q.Set("folderId", folderID)
	q.Set("fileType", "0")
	q.Set("mediaAttr", "0")
	q.Set("iconOption", "5")
	q.Set("pageNum", fmt.Sprint(page))
	q.Set("pageSize", "1000")
	q.Set("recursive", "0")
	q.Set("orderBy", "filename")
	q.Set("descending", "false")
	req.URL.RawQuery = q.Encode()
	if _, err := c.request(ctx, http.MethodGet, req.URL.String(), nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// List returns all entries of a folder.
func (c *Client) List(ctx context.Context, folderID string) ([]Entry, error) {
	out := make([]Entry, 0, 32) // never nil: JSON must be [] not null
	for page := 1; ; page++ {
		resp, err := retryNet(ctx, func() (*filesResp, error) {
			return c.listPage(ctx, folderID, page)
		})
		if err != nil {
			return nil, err
		}
		if resp.FileListAO.Count == 0 {
			break
		}
		for _, f := range resp.FileListAO.FolderList {
			out = append(out, Entry{
				ID:      string(f.ID),
				Name:    f.Name,
				IsDir:   true,
				ModTime: time.Time(f.LastOpTime),
			})
		}
		for _, f := range resp.FileListAO.FileList {
			out = append(out, Entry{
				ID:      string(f.ID),
				Name:    f.Name,
				Size:    f.Size,
				ModTime: time.Time(f.LastOpTime),
				MD5:     f.MD5,
			})
		}
		if len(resp.FileListAO.FolderList)+len(resp.FileListAO.FileList) < 1000 {
			break
		}
	}
	return out, nil
}

// isTransientNetErr reports whether an error looks like a recoverable failure
// (gateway timeout, connection reset, 5xx) worth retrying.
func isTransientNetErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{
		"gateway timeout", "timeout", "timed out", "connection reset",
		"connection refused", "eof", "502", "503", "504", "temporarily",
		"no such host",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// retryNet retries fn on transient network errors with a short backoff
// (0 / 2s / 6s). Business errors are returned immediately.
func retryNet[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt+1) * time.Second):
			}
		}
		v, err := fn()
		if err == nil {
			return v, nil
		}
		if !isTransientNetErr(err) {
			return zero, err
		}
		lastErr = err
	}
	return zero, lastErr
}

// Find returns the entry with the given name in a folder.
func (c *Client) Find(ctx context.Context, folderID, name string) (*Entry, error) {
	entries, err := c.List(ctx, folderID)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i], nil
		}
	}
	return nil, nil
}

// Mkdir creates a folder and returns its id.
func (c *Client) Mkdir(ctx context.Context, parentID, name string) (string, error) {
	// createFolder expects plain query parameters (not encrypted params).
	rawURL := c.apiBase + "/createFolder.action?" + url.Values{
		"folderName":     {name},
		"relativePath":   {""},
		"parentFolderId": {parentID},
	}.Encode()
	resp, err := retryNet(ctx, func() (Folder, error) {
		var f Folder
		_, err := c.request(ctx, http.MethodPost, rawURL, nil, nil, &f)
		return f, err
	})
	if err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", fmt.Errorf("创建文件夹失败: %s", name)
	}
	return string(resp.ID), nil
}

// ResolveDir resolves a slash separated path without creating anything.
// An empty path or "/" refers to the personal cloud root. It returns an error
// when any component is missing or is not a folder.
func (c *Client) ResolveDir(ctx context.Context, path string) (string, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	id := RootID
	if path == "" {
		return id, nil
	}
	for _, part := range strings.Split(path, "/") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		found, err := c.Find(ctx, id, part)
		if err != nil {
			return "", err
		}
		if found == nil {
			return "", fmt.Errorf("目录不存在: %s", part)
		}
		if !found.IsDir {
			return "", fmt.Errorf("%s 已存在且不是文件夹", part)
		}
		id = found.ID
	}
	return id, nil
}

// EnsureDir resolves a slash separated path, creating missing folders.
// An empty path or "/" refers to the personal cloud root.
func (c *Client) EnsureDir(ctx context.Context, path string) (string, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	id := RootID
	if path == "" {
		return id, nil
	}
	for _, part := range strings.Split(path, "/") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		found, err := c.Find(ctx, id, part)
		if err != nil {
			return "", err
		}
		if found != nil {
			if !found.IsDir {
				return "", fmt.Errorf("%s 已存在且不是文件夹", part)
			}
			id = found.ID
			continue
		}
		newID, err := c.Mkdir(ctx, id, part)
		if err != nil {
			return "", err
		}
		id = newID
	}
	return id, nil
}

// DeleteFile permanently deletes a file and clears the recycle bin entry.
func (c *Client) DeleteFile(ctx context.Context, id, name string) error {
	taskInfo, _ := json.Marshal([]map[string]any{{
		"fileId":   id,
		"fileName": name,
		"isFolder": 0,
	}})
	form := url.Values{
		"type":      {"DELETE"},
		"taskInfos": {string(taskInfo)},
	}
	var task batchTaskResp
	if _, err := c.request(ctx, http.MethodPost, c.apiBase+"/batch/createBatchTask.action", nil, form, &task); err != nil {
		return fmt.Errorf("删除文件失败: %w", err)
	}
	if task.TaskID == "" {
		return fmt.Errorf("删除文件失败: 未获取到任务 ID")
	}
	if err := c.waitBatchTask(ctx, "DELETE", task.TaskID, time.Second); err != nil {
		return fmt.Errorf("删除文件失败: %w", err)
	}
	// Free the quota: remove the recycle bin entry as well.
	clearForm := url.Values{
		"type":      {"CLEAR_RECYCLE"},
		"taskInfos": {string(taskInfo)},
	}
	var clearTask batchTaskResp
	if _, err := c.request(ctx, http.MethodPost, c.apiBase+"/batch/createBatchTask.action", nil, clearForm, &clearTask); err == nil && clearTask.TaskID != "" {
		_ = c.waitBatchTask(ctx, "CLEAR_RECYCLE", clearTask.TaskID, time.Second)
	}
	return nil
}

func (c *Client) waitBatchTask(ctx context.Context, taskType, taskID string, interval time.Duration) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		var state batchTaskState
		form := url.Values{"type": {taskType}, "taskId": {taskID}}
		if _, err := c.request(ctx, http.MethodPost, c.apiBase+"/batch/checkBatchTask.action", nil, form, &state); err != nil {
			return err
		}
		switch state.TaskStatus {
		case 2:
			return fmt.Errorf("任务存在文件冲突")
		case 3:
			continue
		case 4:
			return nil
		default:
			continue
		}
	}
}

// Capacity returns the personal cloud quota.
func (c *Client) Capacity(ctx context.Context) (*Capacity, error) {
	var resp Capacity
	if _, err := c.request(ctx, http.MethodGet, c.apiBase+"/portal/getUserSizeInfo.action", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// KeepAlive extends the session lifetime.
func (c *Client) KeepAlive(ctx context.Context) error {
	u := c.apiBase + "/keepUserSession.action"
	_, err := c.request(ctx, http.MethodGet, u, nil, nil, nil)
	return err
}
