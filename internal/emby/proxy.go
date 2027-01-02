package emby

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

type itemTokenEntry struct {
	token   string
	expires time.Time
}

type itemFlight struct {
	done  chan struct{}
	token string
	info  playbackResolveInfo
	err   error
}

type playbackResolveInfo struct {
	TokenSource string   `json:"tokenSource,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	MatchedPath string   `json:"matchedPath,omitempty"`
	MatchedBy   string   `json:"matchedBy,omitempty"`
	ItemPath    string   `json:"itemPath,omitempty"`
	ProbeURL    string   `json:"probeUrl,omitempty"`
}

type PlayLogEntry struct {
	ID           int64             `json:"id"`
	Time         int64             `json:"time"`
	Method       string            `json:"method"`
	Host         string            `json:"host"`
	Path         string            `json:"path"`
	Query        string            `json:"query,omitempty"`
	ItemID       string            `json:"itemId,omitempty"`
	Kind         string            `json:"kind,omitempty"`
	Event        string            `json:"event"`
	Status       int               `json:"status,omitempty"`
	TokenSource  string            `json:"tokenSource,omitempty"`
	EmbyPath     string            `json:"embyPath,omitempty"`
	MatchedBy    string            `json:"matchedBy,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	LocationHost string            `json:"locationHost,omitempty"`
	Strict       bool              `json:"strict,omitempty"`
	Paths        []string          `json:"paths,omitempty"`
	DurationMS   int64             `json:"durationMs,omitempty"`
	ResolveMS    int64             `json:"resolveMs,omitempty"`
	PlayMS       int64             `json:"playMs,omitempty"`
	Stages       *PlayStageTimings `json:"stages,omitempty"`
}

// ClientProxy serves port 6666: local /play handling, Emby playback
// interception -> 302, and streaming reverse proxy to Emby 8096 for
// everything else (including WebSocket upgrades via httputil.ReverseProxy).
type ClientProxy struct {
	st       *Store
	playback *PlaybackService

	mu          sync.Mutex
	backend     string
	proxy       *httputil.ReverseProxy
	itemTTL     map[string]itemTokenEntry
	itemFlights map[string]*itemFlight

	logMu     sync.Mutex
	playLogs  []PlayLogEntry
	logNextID int64
}

func NewClientProxy(st *Store, playback *PlaybackService) *ClientProxy {
	return &ClientProxy{st: st, playback: playback, itemTTL: map[string]itemTokenEntry{}, itemFlights: map[string]*itemFlight{}}
}

func (cp *ClientProxy) ensureProxy() (*httputil.ReverseProxy, error) {
	cfg := cp.st.Config()
	backend := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if backend == "" {
		return nil, errors.New("未配置 Emby 后端地址")
	}
	cp.mu.Lock()
	if cp.proxy != nil && cp.backend == backend {
		p := cp.proxy
		cp.mu.Unlock()
		return p, nil
	}
	cp.mu.Unlock()
	target, err := url.Parse(backend)
	if err != nil || target.Host == "" {
		return nil, errors.New("Emby 后端地址无效")
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1
	// Dedicated connection pool for high-concurrency streaming/WebSocket traffic.
	rp.Transport = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		fwdHost := firstForwardedValue(req.Header.Get("X-Forwarded-Host"))
		if fwdHost == "" {
			fwdHost = req.Host
		}
		req.Header.Set("X-Forwarded-Host", fwdHost)
		fwdProto := strings.ToLower(firstForwardedValue(req.Header.Get("X-Forwarded-Proto")))
		if fwdProto != "https" && fwdProto != "http" {
			if req.TLS != nil {
				fwdProto = "https"
			} else {
				fwdProto = "http"
			}
		}
		req.Header.Set("X-Forwarded-Proto", fwdProto)
	}
	rp.ModifyResponse = func(res *http.Response) error {
		if itemID, _ := res.Request.Context().Value(playbackInfoCtxKey{}).(string); itemID != "" && res.StatusCode == http.StatusOK {
			cp.rewritePlaybackInfoResponse(res, itemID)
			return nil
		}
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			if loc := res.Header.Get("Location"); loc != "" {
				if token := playTokenFromLocation(loc); token != "" {
					direct, err := cp.playback.Play(res.Request.Context(), token)
					if err != nil {
						return err
					}
					res.StatusCode = http.StatusFound
					res.Header.Set("Location", direct)
					res.Header.Set("Cache-Control", "no-store")
					res.Header.Set("Content-Length", "0")
					res.Header.Del("Content-Type")
					if res.Body != nil {
						_ = res.Body.Close()
					}
					res.Body = io.NopCloser(strings.NewReader(""))
					res.ContentLength = 0
				}
			}
		}
		return nil
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		var pe *PlaybackError
		if errors.As(err, &pe) {
			writePlaybackError(w, pe)
			return
		}
		http.Error(w, "Emby 后端不可用: "+err.Error(), http.StatusBadGateway)
	}
	cp.mu.Lock()
	cp.proxy = rp
	cp.backend = backend
	cp.mu.Unlock()
	return rp, nil
}

func firstForwardedValue(v string) string {
	if i := strings.Index(v, ","); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

func playTokenFromLocation(loc string) string {
	u, err := url.Parse(strings.TrimSpace(loc))
	if err != nil {
		// Bare "http://host/play/<token>" content lines may fail strict parsing only on odd whitespace; retry trimmed line.
		lines := strings.Split(strings.TrimSpace(loc), "\n")
		if len(lines) == 0 {
			return ""
		}
		u, err = url.Parse(strings.TrimSpace(lines[0]))
		if err != nil {
			return ""
		}
	}
	if strings.HasPrefix(u.Path, "/play/") {
		token := strings.Trim(strings.TrimPrefix(u.Path, "/play/"), "/")
		if token != "" && !strings.Contains(token, "/") {
			return token
		}
	}
	return ""
}

func isEmbyHLSTranscodeTail(tail string) bool {
	low := strings.ToLower(tail)
	if strings.Contains(low, ".m3u8") || strings.Contains(low, "/hls") || strings.HasPrefix(low, "hls") ||
		strings.Contains(low, "/live") || strings.HasPrefix(low, "live") ||
		strings.Contains(low, "prog_index") || strings.Contains(low, "master") {
		return true
	}
	return false
}

// embyPlaybackRequest detects Emby stream/transcode endpoints and classifies
// them as stream (redirectable) or hls (transcode, blockable in strict mode).
func embyPlaybackRequest(p string) (string, string, bool) {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) > 0 && strings.EqualFold(segs[0], "emby") {
		segs = segs[1:]
	}
	if len(segs) < 3 {
		return "", "", false
	}
	head := strings.ToLower(segs[0])
	id := segs[1]
	tail := strings.ToLower(strings.Join(segs[2:], "/"))
	switch head {
	case "videos", "audio", "items":
		if isEmbyHLSTranscodeTail(tail) {
			return id, "hls", true
		}
		if strings.Contains(tail, "stream") || strings.Contains(tail, "original") || strings.Contains(tail, "download") {
			return id, "stream", true
		}
	}
	return "", "", false
}

// embyPlaybackItemID detects common Emby stream/download endpoints and returns
// the Emby item ID.
func embyPlaybackItemID(p string) (string, bool) {
	id, _, ok := embyPlaybackRequest(p)
	return id, ok
}

func tokenFromEmbyAuthorization(v string) string {
	low := strings.ToLower(v)
	i := strings.Index(low, "token=")
	if i < 0 {
		return ""
	}
	rest := strings.TrimSpace(v[i+6:])
	if strings.HasPrefix(rest, "\"") {
		rest = rest[1:]
		if j := strings.Index(rest, "\""); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
		return strings.TrimSpace(rest)
	}
	if j := strings.IndexAny(rest, ", "); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}

func clientEmbyToken(r *http.Request) string {
	for _, k := range []string{"X-Emby-Token", "X-MediaBrowser-Token"} {
		if v := strings.TrimSpace(r.Header.Get(k)); v != "" {
			return v
		}
	}
	for _, k := range []string{"X-Emby-Authorization", "Authorization"} {
		if v := strings.TrimSpace(r.Header.Get(k)); v != "" {
			if tok := tokenFromEmbyAuthorization(v); tok != "" {
				return tok
			}
		}
	}
	if q := strings.TrimSpace(r.URL.Query().Get("api_key")); q != "" {
		return q
	}
	return ""
}

func (cp *ClientProxy) cachedItemToken(itemID string) string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if e, ok := cp.itemTTL[itemID]; ok && time.Now().Before(e.expires) {
		return e.token
	}
	return ""
}

func (cp *ClientProxy) cacheItemToken(itemID, token string) {
	cp.mu.Lock()
	if len(cp.itemTTL) > 2048 {
		now := time.Now()
		for k, v := range cp.itemTTL {
			if now.After(v.expires) {
				delete(cp.itemTTL, k)
			}
		}
		if len(cp.itemTTL) > 4096 {
			cp.itemTTL = map[string]itemTokenEntry{}
		}
	}
	cp.itemTTL[itemID] = itemTokenEntry{token: token, expires: time.Now().Add(10 * time.Minute)}
	cp.mu.Unlock()
}

const maxPlayLogs = 500

func (cp *ClientProxy) addPlayLog(entry PlayLogEntry) {
	if entry.Time == 0 {
		entry.Time = time.Now().Unix()
	}
	cp.logMu.Lock()
	cp.logNextID++
	entry.ID = cp.logNextID
	cp.playLogs = append(cp.playLogs, entry)
	if len(cp.playLogs) > maxPlayLogs {
		cp.playLogs = append([]PlayLogEntry(nil), cp.playLogs[len(cp.playLogs)-maxPlayLogs:]...)
	}
	cp.logMu.Unlock()
}

// PlayLogs returns log entries with ID greater than afterID (oldest first).
func (cp *ClientProxy) PlayLogs(afterID int64, limit int) []PlayLogEntry {
	if limit <= 0 || limit > maxPlayLogs {
		limit = 200
	}
	cp.logMu.Lock()
	defer cp.logMu.Unlock()
	out := make([]PlayLogEntry, 0, limit)
	for _, e := range cp.playLogs {
		if e.ID > afterID {
			out = append(out, e)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (cp *ClientProxy) ClearPlayLogs() {
	cp.logMu.Lock()
	cp.playLogs = nil
	cp.logMu.Unlock()
}

func redactPlayQuery(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	vals, err := url.ParseQuery(raw)
	if err != nil {
		return raw
	}
	for k := range vals {
		low := strings.ToLower(k)
		if strings.Contains(low, "token") || strings.Contains(low, "api_key") || strings.Contains(low, "apikey") || strings.Contains(low, "password") {
			vals.Set(k, "***")
		}
	}
	return vals.Encode()
}

func playbackErrorStatus(err error) int {
	var pe *PlaybackError
	if errors.As(err, &pe) {
		return pe.Status
	}
	return http.StatusBadGateway
}

func writeStrictBlock(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte("189pic: " + msg))
}

func (cp *ClientProxy) resolvePlaybackToken(ctx context.Context, r *http.Request, itemID string) (string, playbackResolveInfo, error) {
	info := playbackResolveInfo{}
	if token := cp.cachedItemToken(itemID); token != "" {
		info.MatchedBy = "cache"
		return token, info, nil
	}
	cp.mu.Lock()
	if f := cp.itemFlights[itemID]; f != nil {
		cp.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return "", info, ctx.Err()
		}
		return f.token, f.info, f.err
	}
	flight := &itemFlight{done: make(chan struct{})}
	cp.itemFlights[itemID] = flight
	cp.mu.Unlock()
	cfg := cp.st.Config()
	clientToken := clientEmbyToken(r)
	var paths []string
	var tokenSource string
	var err error
	// Fast path: our STRM files embed a /play/{token} URL, so reading the item
	// file content directly resolves playback without any item-detail lookup
	// (which 404s on Emby 4.9+ and used to cost several serial requests).
	if itemPath, pverr := cp.playback.fetchEmbySTRMFile(ctx, cfg, itemID, clientToken, 8<<10); pverr == nil {
		info.ItemPath = "strm-content"
		info.ProbeURL = itemPath
		paths = []string{itemPath}
		tokenSource = "strm-content"
	} else {
		paths, tokenSource, err = cp.playback.lookupEmbyItemPaths(ctx, cfg, itemID, clientToken)
		if err != nil || len(paths) == 0 {
			// Some Emby deployments do not expose GET /Items/{id}; fall back to
			// the item's STRM content via the broader probe routes.
			if itemPath, pverr := cp.playback.fetchEmbyItemFileContent(ctx, cfg, itemID, clientToken, 8<<10); pverr == nil {
				info.ItemPath = "strm-content"
				info.ProbeURL = itemPath
				paths = []string{itemPath}
				err = nil
			}
		}
	}
	info.TokenSource = tokenSource
	info.Paths = paths
	token := ""
	if err == nil {
		for _, path := range paths {
			if t := playTokenFromLocation(path); t != "" {
				token = t
				info.MatchedBy = "play-url"
				info.MatchedPath = path
				break
			}
			res, rerr := cp.st.ResolveResourceByEmbyPathInDirs(path, cfg.STRMDir, cfg.OrganizedDir, cfg.EmbyPathMap)
			if rerr == nil && res != nil {
				token = res.Token
				info.MatchedBy = "path"
				info.MatchedPath = path
				break
			}
		}
		if token == "" {
			err = errors.New("未匹配到 CAS 资源")
		} else {
			cp.cacheItemToken(itemID, token)
		}
	}
	cp.mu.Lock()
	flight.token, flight.info, flight.err = token, info, err
	delete(cp.itemFlights, itemID)
	close(flight.done)
	cp.mu.Unlock()
	return token, info, err
}

func (cp *ClientProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"service":"189pic-emby-client"}`))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/play/") {
		cp.playback.ServePlayback(w, r)
		return
	}
	cfg := cp.st.Config()
	strict := cfg.EmbyStrictStream
	if itemID, ok := embyPlaybackInfoItemID(r.URL.Path); ok && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		r = r.WithContext(context.WithValue(r.Context(), playbackInfoCtxKey{}, itemID))
	}
	if itemID, kind, ok := embyPlaybackRequest(r.URL.Path); ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		started := time.Now()
		entry := PlayLogEntry{
			Time: time.Now().Unix(), Method: r.Method, Host: r.Host, Path: r.URL.Path,
			Query: redactPlayQuery(r.URL.RawQuery), ItemID: itemID, Kind: kind, Strict: strict,
		}
		if kind == "hls" {
			if strict {
				writeStrictBlock(w, "检测到转码/HLS 播放请求，已禁止回退 Emby 流式代理，请在 Emby/播放器中切换为直接播放")
				entry.Event = "hls_blocked"
				entry.Status = http.StatusBadGateway
				entry.Reason = "转码/HLS 播放请求，严格模式已阻止回退 Emby"
				cp.addPlayLog(entry)
				return
			}
			entry.Event = "hls_proxy"
			entry.Reason = "严格模式已关闭，转码/HLS 请求回退 Emby 代理"
			cp.addPlayLog(entry)
		} else {
			t0 := time.Now()
			token, info, err := cp.resolvePlaybackToken(r.Context(), r, itemID)
			entry.ResolveMS = time.Since(t0).Milliseconds()
			entry.TokenSource = info.TokenSource
			entry.MatchedBy = info.MatchedBy
			entry.Paths = info.Paths
			entry.EmbyPath = strings.Join(info.Paths, " | ")
			if info.ItemPath != "" {
				entry.Reason = "Emby 详情接口无 Path，已从媒体内容读取 " + info.ItemPath
			}
			if err == nil && token != "" {
				t1 := time.Now()
				u, timings, perr := cp.playback.PlayDetailed(r.Context(), token)
				entry.PlayMS = time.Since(t1).Milliseconds()
				entry.Stages = timings
				entry.DurationMS = time.Since(started).Milliseconds()
				if perr != nil {
					writePlaybackError(w, perr)
					entry.Event = "play_error"
					entry.Status = playbackErrorStatus(perr)
					entry.Reason = perr.Error()
					cp.addPlayLog(entry)
					return
				}
				writeRedirect(w, r, u)
				entry.Event = "redirect"
				entry.Status = http.StatusFound
				if pu, uerr := url.Parse(u); uerr == nil {
					entry.LocationHost = pu.Host
				}
				cp.addPlayLog(entry)
				return
			}
			entry.DurationMS = time.Since(started).Milliseconds()
			reason := "未匹配到 CAS 资源"
			if err != nil {
				reason = err.Error()
			}
			entry.Reason = reason
			if strict {
				writeStrictBlock(w, reason+"，已禁止回退 Emby 流式代理")
				entry.Event = "fallback_blocked"
				entry.Status = http.StatusBadGateway
				cp.addPlayLog(entry)
				return
			}
			entry.Event = "proxy_fallback"
			entry.Reason = reason + "；严格模式关闭，回退 Emby 代理"
			cp.addPlayLog(entry)
			// Fall through to Emby reverse proxy when strict mode is disabled.
		}
	}
	rp, err := cp.ensureProxy()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	rp.ServeHTTP(w, r)
}

// TestEmbyConnection performs an optional /System/Info check.
func TestEmbyConnection(ctx context.Context, cfg Config) (map[string]any, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" {
		return nil, errors.New("未配置 Emby 后端地址")
	}
	paths := []string{base + "/System/Info", base + "/emby/System/Info"}
	if strings.HasSuffix(base, "/emby") {
		paths = []string{base + "/System/Info", strings.TrimSuffix(base, "/emby") + "/System/Info"}
	}
	client := &http.Client{Timeout: 8 * time.Second}
	var lastErr error
	for _, u := range paths {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if key := strings.TrimSpace(cfg.EmbyAPIKey); key != "" {
			req.Header.Set("X-Emby-Token", key)
		}
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			lastErr = errors.New("Emby 返回 HTTP " + res.Status)
			continue
		}
		var out map[string]any
		if json.Unmarshal(body, &out) == nil {
			return out, nil
		}
		return map[string]any{"ok": true}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("Emby 连接失败")
	}
	return nil, lastErr
}
