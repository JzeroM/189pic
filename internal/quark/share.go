package quark

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ShareLink is the identity of a Quark share link.
type ShareLink struct {
	PwdID    string
	Passcode string
	PdirFID  string // optional subfolder fid from legacy share URLs
}

var (
	reShareID  = regexp.MustCompile(`/s/([A-Za-z0-9_]+)`)
	reSharePwd = regexp.MustCompile(`[?&]pwd=([A-Za-z0-9]+)`)
	reLegacyID = regexp.MustCompile(`/([A-Za-z0-9]{32})-?([^/?#]+)?`)
)

// ParseShareURL extracts the share id, optional passcode (from ?pwd=) and an
// optional subfolder fid from a Quark share URL. The passcode argument, when
// non-empty, overrides/extends the URL query.
func ParseShareURL(raw, passcode string) (ShareLink, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ShareLink{}, errors.New("分享链接不能为空")
	}
	// Modern Quark share URLs may include a web UI route fragment such as
	// #/list/share/<directory-id>. The fragment is not part of the share
	// identity and must not be mistaken for the legacy subfolder fid.
	if i := strings.Index(raw, "#"); i >= 0 {
		raw = strings.TrimSpace(raw[:i])
	}
	m := reShareID.FindStringSubmatch(raw)
	if m == nil {
		return ShareLink{}, errors.New("无法识别夸克分享链接（应形如 https://pan.quark.cn/s/xxxx）")
	}
	link := ShareLink{PwdID: m[1], Passcode: strings.TrimSpace(passcode)}
	if link.Passcode == "" {
		if pm := reSharePwd.FindStringSubmatch(raw); pm != nil {
			link.Passcode = pm[1]
		}
	}
	for _, lm := range reLegacyID.FindAllStringSubmatch(raw, -1) {
		link.PdirFID = lm[1]
	}
	return link, nil
}

// ShareEntry is one entry inside a Quark share.
type ShareEntry struct {
	FID       string
	Name      string
	Size      int64
	IsDir     bool
	Token     string
	UpdatedAt time.Time
}

// ShareToken exchanges a share id + passcode for stoken.
func (c *Client) ShareToken(ctx context.Context, pwdID, passcode string) (string, error) {
	var resp struct {
		Data struct {
			SToken string `json:"stoken"`
		} `json:"data"`
	}
	if _, err := c.requestBase(ctx, shareAPIBase, http.MethodPost, "/share/sharepage/token", nil, map[string]any{
		"pwd_id":   pwdID,
		"passcode": passcode,
	}, &resp); err != nil {
		return "", err
	}
	if resp.Data.SToken == "" {
		return "", errors.New("夸克未返回分享 stoken（链接可能已失效）")
	}
	return resp.Data.SToken, nil
}

// ListShare lists one directory inside a share (pdirFID "" means the root).
func (c *Client) ListShare(ctx context.Context, pwdID, stoken, pdirFID string) ([]ShareEntry, error) {
	if strings.TrimSpace(pdirFID) == "" {
		pdirFID = DriveRoot
	}
	out := make([]ShareEntry, 0, 32)
	for page := 1; page <= 1000; page++ {
		q := url.Values{}
		q.Set("pwd_id", pwdID)
		q.Set("stoken", stoken)
		q.Set("pdir_fid", pdirFID)
		q.Set("force", "0")
		q.Set("_page", strconv.Itoa(page))
		q.Set("_size", "50")
		q.Set("_fetch_banner", "0")
		q.Set("_fetch_share", "0")
		q.Set("_fetch_total", "1")
		q.Set("_sort", "file_type:asc,updated_at:desc")
		q.Set("ver", "2")
		q.Set("fetch_share_full_path", "0")
		var resp struct {
			Data struct {
				List []struct {
					FID       string `json:"fid"`
					FileName  string `json:"file_name"`
					Size      int64  `json:"size"`
					Dir       bool   `json:"dir"`
					Token     string `json:"share_fid_token"`
					UpdatedAt int64  `json:"updated_at"`
				} `json:"list"`
			} `json:"data"`
			Metadata struct {
				Total int `json:"_total"`
			} `json:"metadata"`
		}
		if _, err := c.requestBase(ctx, shareAPIBase, http.MethodGet, "/share/sharepage/detail", q, nil, &resp); err != nil {
			return nil, err
		}
		for _, it := range resp.Data.List {
			var mod time.Time
			if it.UpdatedAt > 0 {
				if it.UpdatedAt > 1<<40 {
					mod = time.UnixMilli(it.UpdatedAt)
				} else {
					mod = time.Unix(it.UpdatedAt, 0)
				}
			}
			out = append(out, ShareEntry{
				FID:       it.FID,
				Name:      html.UnescapeString(it.FileName),
				Size:      it.Size,
				IsDir:     it.Dir,
				Token:     it.Token,
				UpdatedAt: mod,
			})
		}
		if len(resp.Data.List) == 0 {
			break
		}
		if resp.Metadata.Total > 0 && len(out) >= resp.Metadata.Total {
			break
		}
		if len(resp.Data.List) < 50 {
			break
		}
	}
	return out, nil
}

// SaveShare saves selected files from a share into toPdirFID and waits for the
// async task. It returns the newly created top-level fids in input order.
func (c *Client) SaveShare(ctx context.Context, pwdID, stoken, toPdirFID string, fids, fidTokens []string) ([]string, error) {
	if len(fids) == 0 {
		return nil, nil
	}
	if len(fids) != len(fidTokens) {
		return nil, errors.New("转存追更参数不匹配")
	}
	if strings.TrimSpace(toPdirFID) == "" {
		toPdirFID = DriveRoot
	}
	var resp struct {
		Data struct {
			TaskID string `json:"task_id"`
		} `json:"data"`
	}
	body := map[string]any{
		"fid_list":       fids,
		"fid_token_list": fidTokens,
		"to_pdir_fid":    toPdirFID,
		"pwd_id":         pwdID,
		"stoken":         stoken,
		"pdir_fid":       DriveRoot,
		"scene":          "link",
	}
	q := url.Values{}
	q.Set("app", "clouddrive")
	q.Set("uc_param_str", "")
	q.Set("__t", strconv.FormatFloat(float64(time.Now().UnixNano())/1e9, 'f', 3, 64))
	q.Set("__dt", "120000")
	if _, err := c.requestBase(ctx, shareAPIBase, http.MethodPost, "/share/sharepage/save", q, body, &resp); err != nil {
		return nil, err
	}
	if resp.Data.TaskID == "" {
		return nil, errors.New("夸克未返回转存任务 id")
	}
	return c.waitTaskResult(ctx, resp.Data.TaskID)
}

// EnsureDir resolves a slash-separated Quark folder path, creating missing
// segments one by one, and returns the final folder fid.
func (c *Client) EnsureDir(ctx context.Context, dirPath string) (string, error) {
	clean := strings.Trim(strings.TrimSpace(dirPath), "/")
	if clean == "" {
		return DriveRoot, nil
	}
	cur := DriveRoot
	for _, seg := range strings.Split(clean, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		entries, err := c.List(ctx, cur)
		if err != nil {
			return "", err
		}
		found := false
		for _, e := range entries {
			if !e.IsDir && e.Name == seg {
				return "", fmt.Errorf("夸克路径已存在同名文件: %s", seg)
			}
			if e.IsDir && e.Name == seg {
				cur = e.FID
				found = true
				break
			}
		}
		if found {
			continue
		}
		var resp struct {
			Data struct {
				FID string `json:"fid"`
			} `json:"data"`
		}
		if _, err := c.request(ctx, http.MethodPost, "/file", nil, map[string]any{
			"pdir_fid":      cur,
			"file_name":     seg,
			"dir_path":      "",
			"dir_init_lock": false,
		}, &resp); err != nil {
			return "", err
		}
		if resp.Data.FID == "" {
			return "", fmt.Errorf("创建夸克目录失败: %s", seg)
		}
		cur = resp.Data.FID
	}
	return cur, nil
}

// Rename renames a Quark file or folder by fid.
func (c *Client) Rename(ctx context.Context, fid, newName string) error {
	newName = strings.TrimSpace(newName)
	if fid == "" || newName == "" {
		return errors.New("重命名参数缺失")
	}
	if strings.ContainsAny(newName, "/\\") || newName == "." || newName == ".." {
		return fmt.Errorf("非法文件名: %s", newName)
	}
	_, err := c.request(ctx, http.MethodPost, "/file/rename", nil, map[string]any{
		"fid":       fid,
		"file_name": newName,
	}, nil)
	return err
}

// CleanQuarkPath normalizes a slash-separated Quark folder path.
func CleanQuarkPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return "/" + strings.TrimPrefix(path.Clean("/"+strings.Trim(p, "/")), "/")
}
