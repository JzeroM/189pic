package emby

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type playbackInfoCtxKey struct{}

// embyPlaybackInfoItemID detects Emby/Jellyfin PlaybackInfo request paths:
//
//	/Items/{id}/PlaybackInfo
//	/emby/Items/{id}/PlaybackInfo
//	/Users/{uid}/Items/{id}/PlaybackInfo
//	/Videos/{id}/PlaybackInfo, /Audio/{id}/PlaybackInfo
func embyPlaybackInfoItemID(p string) (string, bool) {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) > 0 && strings.EqualFold(segs[0], "emby") {
		segs = segs[1:]
	}
	if len(segs) < 3 || !strings.EqualFold(segs[len(segs)-1], "PlaybackInfo") {
		return "", false
	}
	for i := 0; i+2 < len(segs); i++ {
		head := strings.ToLower(segs[i])
		if head == "items" || head == "videos" || head == "audio" {
			if i+3 == len(segs) {
				id := strings.TrimSpace(segs[i+1])
				if id != "" {
					return id, true
				}
			}
		}
	}
	return "", false
}

// playbackInfoSourceEligible reports whether a MediaSource is a direct
// play/stream candidate. Transcode/HLS requests must stay untouched so Emby
// keeps control of the transcode pipeline.
func playbackInfoSourceEligible(ms map[string]any) bool {
	if ms == nil {
		return false
	}
	if v, ok := ms["TranscodingUrl"].(string); ok && strings.TrimSpace(v) != "" {
		return false
	}
	switch reasons := ms["TranscodeReasons"].(type) {
	case string:
		if strings.TrimSpace(reasons) != "" {
			return false
		}
	case []any:
		if len(reasons) > 0 {
			return false
		}
	}
	dp, _ := ms["SupportsDirectPlay"].(bool)
	ds, _ := ms["SupportsDirectStream"].(bool)
	return dp || ds
}

// rewritePlaybackInfoResponse replaces direct-play MediaSource URLs with our
// stable /play/{token} endpoint so the player skips the Emby stream redirect
// lookup. Any parse error or ineligible response is forwarded byte-for-byte.
func (cp *ClientProxy) rewritePlaybackInfoResponse(res *http.Response, itemID string) {
	started := time.Now()
	if res == nil || res.Request == nil || res.Body == nil {
		return
	}
	enc := strings.ToLower(strings.TrimSpace(res.Header.Get("Content-Encoding")))
	if enc != "" && enc != "gzip" {
		return
	}
	orig, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	_ = res.Body.Close()
	restore := func() {
		res.Body = io.NopCloser(bytes.NewReader(orig))
		res.ContentLength = int64(len(orig))
		if res.Header != nil {
			res.Header.Set("Content-Length", strconv.Itoa(len(orig)))
		}
	}
	if err != nil {
		restore()
		return
	}
	body := orig
	if enc == "gzip" {
		zr, zerr := gzip.NewReader(bytes.NewReader(orig))
		if zerr != nil {
			restore()
			return
		}
		body, err = io.ReadAll(io.LimitReader(zr, 32<<20))
		_ = zr.Close()
		if err != nil {
			restore()
			return
		}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload map[string]any
	if derr := dec.Decode(&payload); derr != nil {
		restore()
		return
	}
	rawSources, _ := payload["MediaSources"].([]any)
	if len(rawSources) == 0 {
		restore()
		return
	}
	cfg := cp.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.PlayBaseURL), "/")
	if u, uerr := NormalizeBaseURL(cfg.PlayBaseURL); uerr == nil && u != "" {
		base = strings.TrimRight(u, "/")
	}
	if base == "" {
		restore()
		return
	}

	token, tokenSource, matchedBy := cp.playbackInfoToken(res.Request, itemID, rawSources, cfg)
	if token == "" {
		restore()
		return
	}
	cp.cacheItemToken(itemID, token)
	playURL := base + "/play/" + url.PathEscape(token)

	changed := false
	for _, raw := range rawSources {
		ms, ok := raw.(map[string]any)
		if !ok || !playbackInfoSourceEligible(ms) {
			continue
		}
		ms["Path"] = playURL
		ms["DirectStreamUrl"] = playURL
		ms["SupportsDirectPlay"] = false
		ms["SupportsDirectStream"] = true
		ms["IsRemote"] = false
		ms["Protocol"] = "File"
		changed = true
	}
	if !changed {
		restore()
		return
	}
	out, merr := json.Marshal(payload)
	if merr != nil {
		restore()
		return
	}
	res.Body = io.NopCloser(bytes.NewReader(out))
	res.ContentLength = int64(len(out))
	res.Header.Set("Content-Length", strconv.Itoa(len(out)))
	res.Header.Del("Content-Encoding")
	res.Header.Del("Etag")
	cp.addPlayLog(PlayLogEntry{
		Time: time.Now().Unix(), Method: res.Request.Method, Host: res.Request.Host,
		Path: res.Request.URL.Path, Query: redactPlayQuery(res.Request.URL.RawQuery),
		ItemID: itemID, Kind: "playbackinfo", Event: "playbackinfo_rewrite", Status: http.StatusOK,
		TokenSource: tokenSource, MatchedBy: matchedBy,
		DurationMS: time.Since(started).Milliseconds(),
	})
}

func (cp *ClientProxy) playbackInfoToken(req *http.Request, itemID string, rawSources []any, cfg Config) (token, tokenSource, matchedBy string) {
	if t := cp.cachedItemToken(itemID); t != "" {
		return t, "cache", "cache"
	}
	for _, raw := range rawSources {
		ms, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		p, _ := ms["Path"].(string)
		if p == "" {
			continue
		}
		if t := playTokenFromLocation(p); t != "" {
			return t, "play-url", "play-url"
		}
		if res, err := cp.st.ResolveResourceByEmbyPathInDirs(p, cfg.STRMDir, cfg.OrganizedDir, cfg.EmbyPathMap); err == nil && res != nil {
			return res.Token, "path", "path"
		}
	}
	ctx := req.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	t, info, err := cp.resolvePlaybackToken(ctx, req, itemID)
	if err != nil || t == "" {
		return "", "", ""
	}
	return t, info.TokenSource, info.MatchedBy
}
