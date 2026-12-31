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
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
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
	st        *Store
	cloudFor  func(int64) (Cloud, error)
	organizer *Organizer

	mu         sync.Mutex
	cache      map[string]urlCacheEntry
	flights    map[string]*playFlight
	tempDir    map[int64]tempDirEntry
	tempMu     sync.Mutex
	restoreSem chan struct{}
}

func NewPlaybackService(st *Store, cloudFor func(int64) (Cloud, error)) *PlaybackService {
	return &PlaybackService{st: st, cloudFor: cloudFor, cache: map[string]urlCacheEntry{}, flights: map[string]*playFlight{}, tempDir: map[int64]tempDirEntry{}, restoreSem: make(chan struct{}, 16)}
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
	if res.Status == "invalid" {
		return "", playErr(http.StatusGone, "invalid_cas", "CAS 元数据无效，无法还原")
	}
	cacheTTL := time.Duration(p.st.Config().DirectURLCacheSec) * time.Second
	if cacheTTL < 0 {
		cacheTTL = 0
	}
	p.mu.Lock()
	if !ignoreBlocked && cacheTTL > 0 {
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
	if perr == nil && cacheTTL > 0 {
		// Keep the cache bounded so high-concurrency traffic cannot grow it forever.
		if len(p.cache) > 2048 {
			now := time.Now()
			for k, v := range p.cache {
				if now.After(v.expires) {
					delete(p.cache, k)
				}
			}
			if len(p.cache) > 2048 {
				p.cache = map[string]urlCacheEntry{}
			}
		}
		p.cache[token] = urlCacheEntry{url: u, expires: time.Now().Add(cacheTTL)}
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

// isRestoreUnavailableErr avoids archiving resources for unrelated API errors
// that merely mention a missing path/file. Only explicit harmonized/missing
// payload results from the rapid-restore protocol archive a resource.
func isRestoreUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	if cloud189.IsCASDataMissing(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{"已和谐", "和谐", "违规", "内容不可用", "content unavailable", "forbidden content"} {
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

// ensureMetadata lazily loads the small .cas file on first playback, parses it
// with legacy/new CAS rules and persists the metadata. Scanning never reads it.
func (p *PlaybackService) ensureMetadata(ctx context.Context, c Cloud, res *Resource) error {
	if strings.TrimSpace(res.MD5) != "" && res.EffectiveSlice > 0 {
		return nil
	}
	if strings.TrimSpace(res.CASID) == "" {
		return playErr(http.StatusGone, "invalid_cas", "CAS 文件信息缺失，无法还原")
	}
	data, err := c.ReadFile(ctx, res.CASID, 2<<20)
	if err != nil {
		if isUnavailableErr(err) {
			return playErr(http.StatusGone, "missing", "读取 CAS 元数据失败: "+err.Error())
		}
		if isTransientPlaybackErr(err) {
			return playErr(http.StatusServiceUnavailable, "upstream", "读取 CAS 元数据暂时失败: "+err.Error())
		}
		return playErr(http.StatusBadGateway, "cas_read", "读取 CAS 元数据失败: "+err.Error())
	}
	info, derr := cas.Decode(data)
	var effective int64
	var source string
	if derr == nil {
		effective, source, derr = NormalizeCASInfo(info)
	}
	if derr != nil {
		res.Status = "invalid"
		res.UpdatedAt = time.Now().Unix()
		_ = p.st.SaveResource(*res)
		p.st.EnqueueOrganize(res.Token, "invalid_cas")
		return playErr(http.StatusGone, "invalid_cas", "CAS 文件内容无效: "+derr.Error())
	}
	res.Size = info.Size
	res.MD5 = info.MD5
	res.SliceMD5 = info.SliceMD5
	res.SliceMD5s = info.SliceMD5s
	res.SliceSize = info.SliceSize
	res.EffectiveSlice = effective
	res.SliceSource = source
	res.UpdatedAt = time.Now().Unix()
	if err := p.st.SaveResource(*res); err != nil {
		return playErr(http.StatusInternalServerError, "db", "保存 CAS 元数据失败: "+err.Error())
	}
	return nil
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
	// Bound concurrent cloud restores so high traffic degrades with 503 instead
	// of overwhelming Tianyi or memory.
	select {
	case p.restoreSem <- struct{}{}:
		defer func() { <-p.restoreSem }()
	case <-ctx.Done():
		return "", playErr(http.StatusServiceUnavailable, "busy", "课件还原队列繁忙，请稍后重试")
	}
	if err := p.ensureMetadata(ctx, c, res); err != nil {
		return "", err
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
		if isRestoreUnavailableErr(err) {
			_ = p.st.RecordBlocked(res, err.Error())
			p.st.EnqueueOrganize(res.Token, "blocked")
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
	if err := p.st.DeleteBlocked(token); err != nil {
		return err
	}
	p.st.EnqueueOrganize(token, "recheck_ok")
	if p.organizer != nil {
		p.organizer.Trigger()
	}
	return nil
}

// DeleteSTRM removes the original STRM, its STRM folder chain (when empty),
// the resource/STRM row, organize record/queue and organized hardlink. CAS
// data and the CAS-keyed manual TMDB override remain so the next scan treats
// the CAS as new, rebuilds the STRM and re-organizes with the manual match.
func (p *PlaybackService) DeleteSTRM(token string) error {
	token = strings.TrimSpace(token)
	res, err := p.st.ResourceByToken(token)
	if err != nil {
		return err
	}
	if res == nil {
		return fmt.Errorf("资源不存在")
	}
	if strings.TrimSpace(res.STRMPath) == "" {
		return fmt.Errorf("STRM 路径不存在")
	}
	cfg := p.st.Config()
	full, err := safeJoinUnder(cfg.STRMDir, res.STRMPath)
	if err != nil {
		return err
	}
	// Preserve legacy token-only manual match in the stable CAS identity table
	// before removing the resource row.
	if ov, _ := p.st.ResourceOverride(token); ov != nil {
		if ov.AccountID == 0 {
			ov.AccountID = res.AccountID
		}
		if ov.CASID == "" {
			ov.CASID = res.CASID
		}
		if err := p.st.SaveResourceOverride(*ov); err != nil {
			return fmt.Errorf("保存手动 TMDB 匹配失败: %w", err)
		}
	}
	org := p.organizer
	if org == nil {
		org = NewOrganizer(p.st, nil)
	}
	if err := org.DetachForSTRMDelete(token); err != nil {
		return fmt.Errorf("清理整理硬链接失败: %w", err)
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除 STRM 失败: %w", err)
	}
	cleanupEmptyDirs(cfg.STRMDir, filepath.Dir(full))
	if err := p.st.DeleteResourceForSTRM(token); err != nil {
		return fmt.Errorf("清理资源记录失败: %w", err)
	}
	p.clearURL(token)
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
	paths, _, err := p.lookupEmbyItemPaths(ctx, cfg, itemID, clientToken)
	if len(paths) > 0 {
		return paths[0], nil
	}
	return "", err
}

// lookupEmbyItemPaths returns all candidate item paths (Item.Path plus
// MediaSources[].Path) and the token source that succeeded.
//
// Emby 4.9+ removed the unauthenticated GET /Items/{Id} route; the canonical
// way to fetch a single item is GET /Users/{UserId}/Items/{Id}. We resolve a
// user id from /Users (admin token) or /Users/Public, then query that route,
// and finally fall back to the legacy /Items/{Id} and /Items?Ids= list routes.
func (p *PlaybackService) lookupEmbyItemPaths(ctx context.Context, cfg Config, itemID, clientToken string) ([]string, string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" {
		return nil, "", fmt.Errorf("未配置 Emby 后端地址")
	}
	type tokenEntry struct{ token, source string }
	var tokens []tokenEntry
	addToken := func(t, source string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		for _, old := range tokens {
			if old.token == t {
				return
			}
		}
		tokens = append(tokens, tokenEntry{token: t, source: source})
	}
	// Prefer the client token, then fall back to the configured API key.
	addToken(clientToken, "client-token")
	addToken(cfg.EmbyAPIKey, "api-key")
	if len(tokens) == 0 {
		return nil, "", fmt.Errorf("缺少 Emby 访问 Token")
	}
	// Short per-request timeout: this runs on the playback hot path and must
	// not stall startup when Emby is slow to answer or a route is missing.
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for _, te := range tokens {
		// Token groups stay ordered (client token first, API key as fallback),
		// while every candidate URL inside a group is probed concurrently so a
		// batch of 404s costs one timeout instead of one per URL.
		uid := p.lookupEmbyUserID(ctx, base, te.token)
		urls := embyItemDetailURLs(base, itemID, uid)
		results := make(chan itemProbeResult, len(urls))
		for _, u := range urls {
			go func(u string) { results <- probeEmbyItemDetail(ctx, client, u, te.token) }(u)
		}
		for range urls {
			r := <-results
			if len(r.paths) > 0 {
				return r.paths, te.source, nil
			}
			lastErr = r.err
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("无法获取 Emby 媒体项路径")
	}
	return nil, "", lastErr
}

// itemProbeResult is the outcome of one item-detail URL probe.
type itemProbeResult struct {
	paths []string
	err   error
}

// probeEmbyItemDetail fetches one item-detail URL and extracts all candidate
// paths (Item.Path plus MediaSources[].Path, including list results).
func probeEmbyItemDetail(ctx context.Context, client *http.Client, u, token string) itemProbeResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return itemProbeResult{err: err}
	}
	req.Header.Set("X-Emby-Token", token)
	res, err := client.Do(req)
	if err != nil {
		return itemProbeResult{err: err}
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return itemProbeResult{err: fmt.Errorf("Emby Items API HTTP %d", res.StatusCode)}
	}
	var info struct {
		Path  string `json:"Path"`
		Items []struct {
			Path         string `json:"Path"`
			MediaSources []struct {
				Path string `json:"Path"`
			} `json:"MediaSources"`
		} `json:"Items"`
		MediaSources []struct {
			Path string `json:"Path"`
		} `json:"MediaSources"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return itemProbeResult{err: err}
	}
	seen := map[string]bool{}
	out := []string{}
	addPath := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	addPath(info.Path)
	for _, ms := range info.MediaSources {
		addPath(ms.Path)
	}
	for _, it := range info.Items {
		addPath(it.Path)
		for _, ms := range it.MediaSources {
			addPath(ms.Path)
		}
	}
	if len(out) == 0 {
		return itemProbeResult{err: fmt.Errorf("Emby 媒体项没有 Path")}
	}
	return itemProbeResult{paths: out}
}

// embyItemDetailURLs returns candidate item-detail URLs for a base URL. Emby
// serves the same routes both with and without a leading /emby prefix, so both
// forms are emitted. When a user id is known, /Users/{UserId}/Items/{Id} (the
// Emby 4.9+ canonical route) is tried first.
func embyItemDetailURLs(base, itemID, userID string) []string {
	id := url.PathEscape(itemID)
	var rels []string
	if userID != "" {
		rels = append(rels, "/Users/"+url.PathEscape(userID)+"/Items/"+id+"?Fields=Path,MediaSources")
	}
	rels = append(rels,
		"/Items/"+id+"?Fields=Path,MediaSources",
		"/Items?Ids="+id+"&Fields=Path,MediaSources",
	)
	var out []string
	seen := map[string]bool{}
	for _, rel := range rels {
		for _, u := range []string{base + rel, base + "/emby" + rel} {
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

// lookupEmbyUserID resolves a user id (Guid) usable for /Users/{UserId}/Items
// lookups. Admin tokens can enumerate /Users; public logins are available via
// /Users/Public. Returns "" when no user can be resolved.
func (p *PlaybackService) lookupEmbyUserID(ctx context.Context, base, token string) string {
	if base == "" || token == "" {
		return ""
	}
	client := &http.Client{Timeout: 2 * time.Second}
	rels := []string{"/Users", "/Users/Public"}
	for _, rel := range rels {
		for _, u := range []string{base + rel, base + "/emby" + rel} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				continue
			}
			req.Header.Set("X-Emby-Token", token)
			res, err := client.Do(req)
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK {
				continue
			}
			var users []struct {
				ID   string `json:"Id"`
				Name string `json:"Name"`
			}
			if json.Unmarshal(body, &users) != nil {
				continue
			}
			for _, u := range users {
				if u.ID != "" {
					return u.ID
				}
			}
		}
	}
	return ""
}

// embyItemProbePaths returns candidate URLs to read an item's raw content
// (STRM text) when the items API does not expose a path.
func embyItemProbePaths(base, itemID string) []string {
	id := url.PathEscape(itemID)
	// /Items/{Id}/File returns the original file content (the STRM text) and
	// works on Emby 4.9+ where GET /Items/{Id} is gone; /Videos/{Id}/stream and
	// /original.strm cover older Emby and Jellyfin-style playback routes.
	rels := []string{
		"/Items/" + id + "/File",
		"/Videos/" + id + "/original.strm",
		"/Videos/" + id + "/stream",
	}
	var out []string
	seen := map[string]bool{}
	for _, rel := range rels {
		for _, u := range []string{base + rel, base + "/emby" + rel} {
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

// embyItemFileURLs returns the item file endpoints that serve the raw file
// content (the STRM text). Unlike embyItemProbePaths they never touch the
// /Videos streaming endpoints, so a fast-path probe cannot be counted as a
// backend stream fetch.
func embyItemFileURLs(base, itemID string) []string {
	id := url.PathEscape(itemID)
	return []string{base + "/Items/" + id + "/File", base + "/emby/Items/" + id + "/File"}
}

// fetchEmbySTRMFile reads the item's STRM text from the item file endpoints
// only. It is the fast path on the playback hot path: one cheap request that
// works on Emby 4.9+ without resolving user ids or probing item detail routes.
func (p *PlaybackService) fetchEmbySTRMFile(ctx context.Context, cfg Config, itemID, clientToken string, maxBytes int64) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" {
		return "", fmt.Errorf("未配置 Emby 后端地址")
	}
	return fetchEmbySTRMFromURLs(ctx, embyProbeToken(cfg, clientToken), embyItemFileURLs(base, itemID), maxBytes)
}

// fetchEmbyItemFileContent reads a small slice of the item's raw content and
// extracts the /play/{token} URL written inside our STRM files. Emby may either
// return the STRM text directly (200) or 302 to the URL inside it; both are
// handled without following the redirect chain to the CDN.
func (p *PlaybackService) fetchEmbyItemFileContent(ctx context.Context, cfg Config, itemID, clientToken string, maxBytes int64) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" {
		return "", fmt.Errorf("未配置 Emby 后端地址")
	}
	return fetchEmbySTRMFromURLs(ctx, embyProbeToken(cfg, clientToken), embyItemProbePaths(base, itemID), maxBytes)
}

func embyProbeToken(cfg Config, clientToken string) string {
	if token := strings.TrimSpace(clientToken); token != "" {
		return token
	}
	return strings.TrimSpace(cfg.EmbyAPIKey)
}

// fetchEmbySTRMFromURLs probes the given URLs for the STRM text and extracts
// the embedded /play/{token} URL. Short timeouts keep the playback hot path
// snappy even when a route is missing on the target Emby version.
func fetchEmbySTRMFromURLs(ctx context.Context, token string, urls []string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 8 << 10
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	tried, errs := []string{}, []string{}
	for _, u := range urls {
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			continue
		}
		if token != "" {
			req.Header.Set("X-Emby-Token", token)
		}
		req.Header.Set("Range", "bytes=0-8191")
		res, err := client.Do(req)
		if err != nil {
			cancel()
			errs = append(errs, u+": "+err.Error())
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxBytes))
		_ = res.Body.Close()
		cancel()
		tried = append(tried, fmt.Sprintf("%s -> HTTP %d", u, res.StatusCode))
		if loc := playTokenFromLocation(res.Header.Get("Location")); loc != "" {
			return "/play/" + loc, nil
		}
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
			continue
		}
		if loc := playTokenFromLocation(strings.TrimSpace(string(body))); loc != "" {
			return "/play/" + loc, nil
		}
	}
	if len(errs) > 0 {
		return "", fmt.Errorf("Emby 内容探测失败: %s", strings.Join(append(tried, errs...), "; "))
	}
	return "", fmt.Errorf("Emby 内容中未找到 /play/ 地址: %s", strings.Join(tried, "; "))
}

// DeleteBlockedResource deletes the cloud CAS, original STRM, organized
// hardlink and all local DB records for a resource on the harmony page.
func (p *PlaybackService) DeleteBlockedResource(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("资源不存在")
	}
	res, _ := p.st.ResourceByToken(token)
	blocked, _ := p.st.BlockedByToken(token)
	if res == nil && blocked == nil {
		return fmt.Errorf("资源不存在")
	}
	var accountID int64
	var casID, casName, casPath, strmPath string
	if res != nil {
		accountID, casID, casName, casPath, strmPath = res.AccountID, res.CASID, res.CASName, res.CASPath, res.STRMPath
	} else {
		accountID, casID, casPath, strmPath = blocked.AccountID, blocked.CASID, blocked.CASPath, blocked.STRMPath
	}
	if casName == "" {
		casName = path.Base(casPath)
	}
	if casID != "" {
		c, err := p.cloudFor(accountID)
		if err != nil {
			return err
		}
		if err := c.DeleteFile(ctx, casID, casName); err != nil {
			low := strings.ToLower(err.Error())
			if !cloud189.IsCASDataMissing(err) && !strings.Contains(low, "not found") && !strings.Contains(low, "不存在") {
				return fmt.Errorf("删除天翼 CAS 失败: %w", err)
			}
		}
	}
	cfg := p.st.Config()
	if strings.TrimSpace(strmPath) != "" {
		full, err := safeJoinUnder(cfg.STRMDir, strmPath)
		if err != nil {
			return fmt.Errorf("STRM 路径无效: %w", err)
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除本地 STRM 失败: %w", err)
		}
	}
	org := p.organizer
	if org == nil {
		org = NewOrganizer(p.st, nil)
	}
	if err := org.RemoveAndDeleteResource(token); err != nil {
		return fmt.Errorf("清理整理记录失败: %w", err)
	}
	p.clearURL(token)
	return nil
}
