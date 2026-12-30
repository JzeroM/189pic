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
	err   error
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
		req.Header.Set("X-Forwarded-Host", req.Host)
		if req.TLS != nil {
			req.Header.Set("X-Forwarded-Proto", "https")
		} else {
			req.Header.Set("X-Forwarded-Proto", "http")
		}
	}
	rp.ModifyResponse = func(res *http.Response) error {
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

func playTokenFromLocation(loc string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(u.Path, "/play/") {
		token := strings.Trim(strings.TrimPrefix(u.Path, "/play/"), "/")
		if token != "" && !strings.Contains(token, "/") {
			return token
		}
	}
	return ""
}

// isEmbyPlaybackPath detects common Emby stream/download endpoints and returns
// the Emby item ID. It intentionally leaves PlaybackInfo/transcode negotiation
// to the Emby backend; only final stream/download requests are redirected.
func embyPlaybackItemID(p string) (string, bool) {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) > 0 && strings.EqualFold(segs[0], "emby") {
		segs = segs[1:]
	}
	if len(segs) < 3 {
		return "", false
	}
	head := strings.ToLower(segs[0])
	id := segs[1]
	switch head {
	case "videos", "audio":
		tail := strings.ToLower(strings.Join(segs[2:], "/"))
		if strings.Contains(tail, "stream") || strings.Contains(tail, "original") || strings.Contains(tail, "download") {
			return id, true
		}
	case "items":
		tail := strings.ToLower(strings.Join(segs[2:], "/"))
		if strings.Contains(tail, "download") || strings.Contains(tail, "stream") {
			return id, true
		}
	}
	return "", false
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

func (cp *ClientProxy) resolvePlaybackToken(ctx context.Context, r *http.Request, itemID string) (string, error) {
	if token := cp.cachedItemToken(itemID); token != "" {
		return token, nil
	}
	cp.mu.Lock()
	if f := cp.itemFlights[itemID]; f != nil {
		cp.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return f.token, f.err
	}
	flight := &itemFlight{done: make(chan struct{})}
	cp.itemFlights[itemID] = flight
	cp.mu.Unlock()
	cfg := cp.st.Config()
	path, err := cp.playback.lookupEmbyItemPath(ctx, cfg, itemID, clientEmbyToken(r))
	token := ""
	if err == nil {
		res, rerr := cp.st.ResolveResourceByEmbyPathInDirs(path, cfg.STRMDir, cfg.OrganizedDir, cfg.EmbyPathMap)
		if rerr != nil || res == nil {
			err = errors.New("未匹配到 CAS 资源")
		} else {
			token = res.Token
			cp.cacheItemToken(itemID, token)
		}
	}
	cp.mu.Lock()
	flight.token, flight.err = token, err
	delete(cp.itemFlights, itemID)
	close(flight.done)
	cp.mu.Unlock()
	return token, err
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
	if itemID, ok := embyPlaybackItemID(r.URL.Path); ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		token, err := cp.resolvePlaybackToken(r.Context(), r, itemID)
		if err == nil && token != "" {
			u, perr := cp.playback.Play(r.Context(), token)
			if perr != nil {
				writePlaybackError(w, perr)
				return
			}
			writeRedirect(w, r, u)
			return
		}
		// Unmatched/unknown item falls through to the Emby backend so normal
		// non-CAS media and transcode flows are unaffected.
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
