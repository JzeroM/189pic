package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
)

type PlaybackError struct {
	Status int
	Code   string
	Msg    string
}

func (e *PlaybackError) Error() string { return e.Msg }

func playErr(status int, code, msg string) *PlaybackError {
	return &PlaybackError{Status: status, Code: code, Msg: msg}
}

type urlCacheEntry struct {
	url     string
	expires time.Time
}

type playFlight struct {
	done chan struct{}
	url  string
	err  error
}

type tempDirEntry struct {
	path string
	id   string
}

type PlaybackService struct {
	st       *Store
	cloudFor func(int64) (Cloud, error)

	mu      sync.Mutex
	cache   map[string]urlCacheEntry
	flights map[string]*playFlight
	tempDir map[int64]tempDirEntry
	tempMu  sync.Mutex
}

func NewPlaybackService(st *Store, cloudFor func(int64) (Cloud, error)) *PlaybackService {
	return &PlaybackService{st: st, cloudFor: cloudFor, cache: map[string]urlCacheEntry{}, flights: map[string]*playFlight{}, tempDir: map[int64]tempDirEntry{}}
}

func (p *PlaybackService) clearURL(token string) {
	p.mu.Lock()
	delete(p.cache, token)
	p.mu.Unlock()
}

func (p *PlaybackService) Play(ctx context.Context, token string) (string, error) {
	return p.play(ctx, token, false)
}

func (p *PlaybackService) play(ctx context.Context, token string, ignoreBlocked bool) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", playErr(http.StatusNotFound, "not_found", "无效的播放地址")
	}
	res, err := p.st.ResourceByToken(token)
	if err != nil {
		return "", playErr(http.StatusInternalServerError, "db", err.Error())
	}
	if res == nil {
		return "", playErr(http.StatusNotFound, "not_found", "资源不存在")
	}
	if !ignoreBlocked {
		if b, _ := p.st.BlockedByToken(token); b != nil && b.Status == "active" {
			return "", playErr(http.StatusGone, "harmonized", "资源已被网盘和谐或云端实体数据不存在，无法还原。")
		}
	}
	if res.Status == "cas_missing" || res.Status == "cas_deleted" {
		return "", playErr(http.StatusGone, "missing", "CAS 文件不存在或已手动删除")
	}
	if res.Status == "invalid" || res.EffectiveSlice <= 0 {
		return "", playErr(http.StatusGone, "invalid_cas", "CAS 元数据无效，无法还原")
	}
	p.mu.Lock()
	if !ignoreBlocked {
		if e, ok := p.cache[token]; ok && time.Now().Before(e.expires) {
			u := e.url
			p.mu.Unlock()
			return u, nil
		}
	}
	if f := p.flights[token]; f != nil {
		p.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return "", playErr(http.StatusServiceUnavailable, "timeout", "等待课件还原超时")
		}
		if f.err != nil {
			return "", f.err
		}
		return f.url, nil
	}
	flight := &playFlight{done: make(chan struct{})}
	p.flights[token] = flight
	p.mu.Unlock()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	u, perr := p.resolve(fetchCtx, res, ignoreBlocked)
	cancel()

	p.mu.Lock()
	if perr == nil {
		p.cache[token] = urlCacheEntry{url: u, expires: time.Now().Add(90 * time.Second)}
	}
	flight.url, flight.err = u, perr
	delete(p.flights, token)
	close(flight.done)
	p.mu.Unlock()
	if perr != nil {
		return "", perr
	}
	return u, nil
}

func isUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	if cloud189.IsCASDataMissing(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{"已和谐", "和谐", "违规", "内容不可用", "资源不存在", "文件不存在", "content unavailable", "forbidden content"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func isTransientPlaybackErr(err error) bool {
	if err == nil {
		return false
	}
	if cloud189.IsTransientError(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{"风控", "429", "too many requests", "rate limit", "请求频繁", "请求过于频繁", "操作频繁"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func (p *PlaybackService) ensureTempDir(ctx context.Context, c Cloud, accountID int64, dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "/" {
		return "", fmt.Errorf("天翼临时目录未配置")
	}
	p.tempMu.Lock()
	defer p.tempMu.Unlock()
	p.mu.Lock()
	if e := p.tempDir[accountID]; e.id != "" && e.path == dir {
		p.mu.Unlock()
		return e.id, nil
	}
	p.mu.Unlock()
	id, err := c.ResolveDir(ctx, dir)
	if err != nil {
		id, err = c.EnsureDir(ctx, dir)
		if err != nil {
			return "", err
		}
	}
	p.mu.Lock()
	p.tempDir[accountID] = tempDirEntry{path: dir, id: id}
	p.mu.Unlock()
	return id, nil
}

func (p *PlaybackService) clearTempDir(accountID int64) {
	p.mu.Lock()
	delete(p.tempDir, accountID)
	p.mu.Unlock()
}

func (p *PlaybackService) resolve(ctx context.Context, res *Resource, ignoreBlocked bool) (string, error) {
	if !ignoreBlocked {
		if b, _ := p.st.BlockedByToken(res.Token); b != nil && b.Status == "active" {
			return "", playErr(http.StatusGone, "harmonized", "资源已被网盘和谐或云端实体数据不存在，无法还原。")
		}
	}
	cfg := p.st.Config()
	c, err := p.cloudFor(res.AccountID)
	if err != nil {
		return "", playErr(http.StatusBadGateway, "account", err.Error())
	}
	tmpID, err := p.ensureTempDir(ctx, c, res.AccountID, cfg.TempDir)
	if err != nil {
		return "", playErr(http.StatusBadGateway, "tempdir", "准备天翼临时目录失败: "+err.Error())
	}
	tmpName := tempRestoreName(res.TargetName, res.Token, time.Now())
	entry, err := c.RestoreCAS(ctx, cloud189.RestoreCASOptions{
		ParentID:  tmpID,
		Name:      tmpName,
		Size:      res.Size,
		SliceSize: res.EffectiveSlice,
		MD5:       res.MD5,
		SliceMD5:  res.SliceMD5,
		Overwrite: false,
	})
	if err != nil {
		if isUnavailableErr(err) {
			_ = p.st.RecordBlocked(res, err.Error())
			p.clearURL(res.Token)
			return "", playErr(http.StatusGone, "harmonized", "资源已被网盘和谐或云端实体数据不存在，无法还原。")
		}
		if isTransientPlaybackErr(err) {
			return "", playErr(http.StatusServiceUnavailable, "upstream", "天翼接口暂时不可用: "+err.Error())
		}
		p.clearTempDir(res.AccountID)
		return "", playErr(http.StatusBadGateway, "restore", "还原视频失败: "+err.Error())
	}
	if entry == nil || entry.ID == "" {
		return "", playErr(http.StatusBadGateway, "restore", "还原视频失败: 未返回文件 ID")
	}
	cleanup := func() {
		// Delete strictly by the temporary fileId returned from this restore;
		// never guess by filename and never touch user CAS files.
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = c.DeleteFile(cctx, entry.ID, tmpName)
	}
	rawURL, err := c.GetDownloadURL(ctx, entry.ID)
	if err != nil {
		cleanup()
		if isTransientPlaybackErr(err) {
			return "", playErr(http.StatusServiceUnavailable, "upstream", "获取天翼直链暂时失败: "+err.Error())
		}
		return "", playErr(http.StatusBadGateway, "direct_url", "获取天翼直链失败: "+err.Error())
	}
	u, _, verr := ValidateDirectURL(rawURL, cfg.TianyiExtraHosts, cfg.StrictDirectHost)
	if verr != nil {
		cleanup()
		return "", playErr(http.StatusBadGateway, "direct_url", verr.Error())
	}
	cleanup()
	return u, nil
}

// RecheckBlocked retries a harmonized item once. On success the archive entry
// is removed; on a deterministic failure Play records it again, and on a
// transient failure the item simply stays unarchived so a later play retries.
func (p *PlaybackService) RecheckBlocked(ctx context.Context, token string) error {
	res, err := p.st.ResourceByToken(token)
	if err != nil {
		return err
	}
	if res == nil {
		return fmt.Errorf("资源不存在")
	}
	p.clearURL(token)
	if _, err := p.play(ctx, token, true); err != nil {
		return err
	}
	return p.st.DeleteBlocked(token)
}

// ManualDeleteCAS deletes only the Tianyi .cas file; STRM and directories are
// intentionally left untouched.
func (p *PlaybackService) ManualDeleteCAS(ctx context.Context, token string) error {
	var accountID int64
	var casID, casPath, casName, strmPath string
	if res, _ := p.st.ResourceByToken(token); res != nil {
		accountID, casID, casPath, casName, strmPath = res.AccountID, res.CASID, res.CASPath, res.CASName, res.STRMPath
	}
	if b, _ := p.st.BlockedByToken(token); b != nil && casID == "" {
		accountID, casID, casPath, strmPath = b.AccountID, b.CASID, b.CASPath, b.STRMPath
	}
	_ = strmPath
	if casID == "" {
		return fmt.Errorf("资源不存在")
	}
	if casName == "" {
		casName = filepath.Base(casPath)
	}
	c, err := p.cloudFor(accountID)
	if err != nil {
		return err
	}
	if err := c.DeleteFile(ctx, casID, casName); err != nil && !cloud189.IsCASDataMissing(err) {
		return fmt.Errorf("删除天翼 CAS 失败: %w", err)
	}
	_ = p.st.UpdateResourceStatus(accountID, casID, "cas_deleted")
	_ = p.st.MarkBlockedByCAS(accountID, casID)
	p.clearURL(token)
	return nil
}

// ManualDeleteSTRM deletes only the local generated .strm file. When the
// resource still exists it is marked manual-deleted so scans won't recreate it.
func (p *PlaybackService) ManualDeleteSTRM(token string) error {
	cfg := p.st.Config()
	var rel string
	var res *Resource
	if r, _ := p.st.ResourceByToken(token); r != nil {
		res = r
		rel = r.STRMPath
	}
	if rel == "" {
		if b, _ := p.st.BlockedByToken(token); b != nil {
			rel = b.STRMPath
		}
	}
	if rel == "" {
		return fmt.Errorf("STRM 路径不存在")
	}
	full, err := safeJoinUnder(cfg.STRMDir, rel)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除 STRM 失败: %w", err)
	}
	if res != nil {
		_ = p.st.MarkResourceSTRMManualDeleted(token, true)
	}
	return nil
}

func writeRedirect(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set("Location", target)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", "0")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusFound)
}

func writePlaybackError(w http.ResponseWriter, err error) {
	var pe *PlaybackError
	if errors.As(err, &pe) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(pe.Status)
		_, _ = w.Write([]byte(pe.Msg))
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}

// ServePlayback handles /play/{token} on either 9999 or 6666.
func (p *PlaybackService) ServePlayback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/play/")
	token = strings.Trim(token, "/")
	if strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}
	u, err := p.Play(r.Context(), token)
	if err != nil {
		writePlaybackError(w, err)
		return
	}
	writeRedirect(w, r, u)
}

// --- Emby item path lookup (for 6666 stream interception) ---

func (p *PlaybackService) lookupEmbyItemPath(ctx context.Context, cfg Config, itemID, clientToken string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" {
		return "", fmt.Errorf("未配置 Emby 后端地址")
	}
	var tokens []string
	addToken := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		for _, old := range tokens {
			if old == t {
				return
			}
		}
		tokens = append(tokens, t)
	}
	// Prefer the client token, then fall back to the configured API key.
	addToken(clientToken)
	addToken(cfg.EmbyAPIKey)
	if len(tokens) == 0 {
		return "", fmt.Errorf("缺少 Emby 访问 Token")
	}
	paths := []string{base + "/emby/Items/" + url.PathEscape(itemID) + "?Fields=Path,MediaSources"}
	if strings.HasSuffix(base, "/emby") {
		paths = []string{base + "/Items/" + url.PathEscape(itemID) + "?Fields=Path,MediaSources"}
	} else {
		paths = append(paths, base+"/Items/"+url.PathEscape(itemID)+"?Fields=Path,MediaSources")
	}
	client := &http.Client{Timeout: 6 * time.Second}
	var lastErr error
	for _, token := range tokens {
		for _, u := range paths {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				lastErr = err
				continue
			}
			req.Header.Set("X-Emby-Token", token)
			res, err := client.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK {
				lastErr = fmt.Errorf("Emby Items API HTTP %d", res.StatusCode)
				if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
					break // token rejected: try the fallback token
				}
				continue
			}
			var info struct {
				Path         string `json:"Path"`
				MediaSources []struct {
					Path string `json:"Path"`
				} `json:"MediaSources"`
			}
			if err := json.Unmarshal(body, &info); err != nil {
				lastErr = err
				continue
			}
			if strings.TrimSpace(info.Path) != "" {
				return info.Path, nil
			}
			for _, ms := range info.MediaSources {
				if strings.TrimSpace(ms.Path) != "" {
					return ms.Path, nil
				}
			}
			lastErr = fmt.Errorf("Emby 媒体项没有 Path")
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("无法获取 Emby 媒体项路径")
	}
	return "", lastErr
}
