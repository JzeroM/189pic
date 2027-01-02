package emby

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/media"
)

// --- next episode prewarm -------------------------------------------------

// maybePrewarmNext schedules background direct-link resolution for the next
// episode in the same cloud directory. It never blocks playback and never
// recurses into another prewarm.
func (p *PlaybackService) maybePrewarmNext(res *Resource) {
	if p == nil || res == nil {
		return
	}
	nextToken := p.nextEpisodeToken(res)
	if nextToken == "" {
		return
	}
	now := time.Now()
	p.prewarmMu.Lock()
	if p.prewarmed == nil {
		p.prewarmed = map[string]time.Time{}
	}
	if last, ok := p.prewarmed[nextToken]; ok && now.Sub(last) < 10*time.Minute {
		p.prewarmMu.Unlock()
		return
	}
	// Bound the marker map so long-running processes cannot grow it forever.
	if len(p.prewarmed) > 4096 {
		for k, t := range p.prewarmed {
			if now.Sub(t) > 10*time.Minute {
				delete(p.prewarmed, k)
			}
		}
	}
	p.prewarmed[nextToken] = now
	p.prewarmMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		// allowPrewarm=false prevents chaining into the whole season.
		_, _, _ = p.play(ctx, nextToken, false, false)
	}()
}

// nextEpisodeToken returns the token of episode N+1 next to res, or "".
func (p *PlaybackService) nextEpisodeToken(res *Resource) string {
	if res == nil || strings.TrimSpace(res.ParentDirID) == "" {
		return ""
	}
	cur := media.Recognize(res.TargetName, res.RelPath, "", "")
	curEp := cur.Episode
	if cur.EpisodeEnd > curEp {
		curEp = cur.EpisodeEnd
	}
	if curEp <= 0 {
		return ""
	}
	siblings, err := p.st.ResourcesUnderDir(res.AccountID, res.ParentDirID)
	if err != nil || len(siblings) == 0 {
		return ""
	}
	wantEp := curEp + 1
	for i := range siblings {
		cand := &siblings[i]
		if cand.Token == res.Token || cand.Status != "active" {
			continue
		}
		info := media.Recognize(cand.TargetName, cand.RelPath, "", "")
		if info.Episode != wantEp {
			continue
		}
		if cur.Season > 0 && info.Season > 0 && cur.Season != info.Season {
			continue
		}
		if cur.Title != "" && info.Title != "" && cur.Title != info.Title {
			continue
		}
		return cand.Token
	}
	return ""
}

// --- CAS metadata prefetch ------------------------------------------------

// PrefetchMetadata eagerly reads and parses the small .cas file so the first
// playback does not pay for that network round trip. It is safe to call for
// resources that already have metadata (it is a no-op).
func (p *PlaybackService) PrefetchMetadata(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	res, err := p.st.ResourceByToken(token)
	if err != nil {
		return err
	}
	if res == nil || res.Status != "active" {
		return nil
	}
	if strings.TrimSpace(res.MD5) != "" && res.EffectiveSlice > 0 {
		return nil
	}
	c, err := p.cloudFor(res.AccountID)
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return p.ensureMetadata(pctx, c, res)
}

// --- cached concurrent Emby user id lookup --------------------------------

const embyUserIDCacheTTL = 30 * time.Minute

// cachedEmbyUserID resolves the first Emby user id using cached results and
// concurrent short-budget probes instead of serial 2s timeouts.
func (p *PlaybackService) cachedEmbyUserID(ctx context.Context, base, token string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	token = strings.TrimSpace(token)
	if base == "" || token == "" {
		return ""
	}
	key := base + "\x00" + token
	now := time.Now()
	p.embyUserMu.Lock()
	if p.embyUserIDs != nil {
		if e, ok := p.embyUserIDs[key]; ok && now.Before(e.expires) {
			id := e.id
			p.embyUserMu.Unlock()
			return id
		}
	}
	p.embyUserMu.Unlock()

	id := probeEmbyUserIDConcurrent(ctx, base, token)
	if id != "" {
		p.embyUserMu.Lock()
		if p.embyUserIDs == nil {
			p.embyUserIDs = map[string]embyUserIDEntry{}
		}
		if len(p.embyUserIDs) > 1024 {
			for k, e := range p.embyUserIDs {
				if now.After(e.expires) {
					delete(p.embyUserIDs, k)
				}
			}
		}
		p.embyUserIDs[key] = embyUserIDEntry{id: id, expires: now.Add(embyUserIDCacheTTL)}
		p.embyUserMu.Unlock()
	}
	return id
}

func probeEmbyUserIDConcurrent(ctx context.Context, base, token string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	type result struct{ id string }
	ch := make(chan result, 4)
	var wg sync.WaitGroup
	for _, rel := range []string{"/Users", "/Users/Public"} {
		for _, u := range []string{base + rel, base + "/emby" + rel} {
			wg.Add(1)
			go func(u string) {
				defer wg.Done()
				req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
				if err != nil {
					return
				}
				req.Header.Set("X-Emby-Token", token)
				res, err := client.Do(req)
				if err != nil {
					return
				}
				body, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
				_ = res.Body.Close()
				if res.StatusCode != http.StatusOK {
					return
				}
				var users []struct {
					ID string `json:"Id"`
				}
				if json.Unmarshal(body, &users) != nil {
					return
				}
				for _, u := range users {
					if id := strings.TrimSpace(u.ID); id != "" {
						ch <- result{id: id}
						return
					}
				}
			}(u)
		}
	}
	go func() {
		wg.Wait()
		close(ch)
	}()
	for r := range ch {
		if r.id != "" {
			cancel()
			return r.id
		}
	}
	return ""
}

// StartBackgroundOptimizations runs low-priority maintenance that keeps the
// first playback fast: pending .cas metadata prefetch and Emby MediaInfo
// preprobe for recent items.
func (s *Service) StartBackgroundOptimizations(ctx context.Context) {
	go func() {
		first := time.NewTimer(15 * time.Second)
		defer first.Stop()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		round := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-first.C:
			case <-ticker.C:
			}
			s.prefetchPendingMetadata(ctx, 10)
			round++
			if round%4 == 1 {
				s.preprobeRecentEmbyItems(ctx)
			}
		}
	}()
}

func (s *Service) prefetchPendingMetadata(ctx context.Context, limit int) {
	if s.playback == nil {
		return
	}
	list, err := s.st.PendingMetadataResources(limit)
	if err != nil || len(list) == 0 {
		return
	}
	for i := range list {
		if ctx.Err() != nil {
			return
		}
		_ = s.playback.PrefetchMetadata(ctx, list[i].Token)
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// --- MediaInfo preprobe ---------------------------------------------------

// preprobeRecentEmbyItems asks Emby to prepare MediaInfo for recently created
// items by issuing a non-playback PlaybackInfo request. This runs in the
// background and is strictly bounded so it cannot slow ingestion or playback.
func (s *Service) preprobeRecentEmbyItems(ctx context.Context) {
	cfg := s.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	apiKey := strings.TrimSpace(cfg.EmbyAPIKey)
	if base == "" || apiKey == "" {
		return
	}
	client := &http.Client{Timeout: 8 * time.Second}
	items, err := fetchRecentEmbyItems(ctx, client, base, apiKey, 20)
	if err != nil || len(items) == 0 {
		return
	}
	probed := 0
	for _, it := range items {
		if probed >= 5 {
			break
		}
		if it.ID == "" || it.Path == "" {
			continue
		}
		if s.preprobeSeen(it.ID) {
			continue
		}
		res, rerr := s.st.ResolveResourceByEmbyPathInDirs(it.Path, cfg.STRMDir, cfg.OrganizedDir, cfg.EmbyPathMap)
		if rerr != nil || res == nil {
			continue
		}
		s.markPreprobeSeen(it.ID)
		probed++
		pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		probePlaybackInfoNoPlay(pctx, client, base, apiKey, it.ID)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

type recentEmbyItem struct {
	ID   string `json:"Id"`
	Path string `json:"Path"`
}

func fetchRecentEmbyItems(ctx context.Context, client *http.Client, base, apiKey string, limit int) ([]recentEmbyItem, error) {
	q := url.Values{
		"Recursive":        {"true"},
		"IncludeItemTypes": {"Movie,Episode"},
		"SortBy":           {"DateCreated"},
		"SortOrder":        {"Descending"},
		"Limit":            {strconv.Itoa(limit)},
		"Fields":           {"Path"},
	}
	var lastErr error
	for _, root := range []string{base, base + "/emby"} {
		u := root + "/Items?" + q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("X-Emby-Token", apiKey)
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			lastErr = io.ErrUnexpectedEOF
			continue
		}
		var payload struct {
			Items []recentEmbyItem `json:"Items"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			lastErr = err
			continue
		}
		return payload.Items, nil
	}
	return nil, lastErr
}

func probePlaybackInfoNoPlay(ctx context.Context, client *http.Client, base, apiKey, itemID string) {
	body := strings.NewReader(`{"AutoOpenLiveStream":false,"IsPlayback":false,"EnableTranscoding":false}`)
	for _, root := range []string{base, base + "/emby"} {
		u := root + "/Items/" + url.PathEscape(itemID) + "/PlaybackInfo"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, body)
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Emby-Token", apiKey)
		res, err := client.Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusNoContent {
			return
		}
		body = strings.NewReader(`{"AutoOpenLiveStream":false,"IsPlayback":false,"EnableTranscoding":false}`)
	}
}

// Preprobe dedupe memory (bounded).
var preprobeSeen struct {
	sync.Mutex
	ids map[string]time.Time
}

func (s *Service) preprobeSeen(id string) bool {
	preprobeSeen.Lock()
	defer preprobeSeen.Unlock()
	if preprobeSeen.ids == nil {
		preprobeSeen.ids = map[string]time.Time{}
	}
	t, ok := preprobeSeen.ids[id]
	if !ok {
		return false
	}
	return time.Since(t) < time.Hour
}

func (s *Service) markPreprobeSeen(id string) {
	preprobeSeen.Lock()
	defer preprobeSeen.Unlock()
	if preprobeSeen.ids == nil {
		preprobeSeen.ids = map[string]time.Time{}
	}
	if len(preprobeSeen.ids) > 2048 {
		now := time.Now()
		for k, t := range preprobeSeen.ids {
			if now.Sub(t) > time.Hour {
				delete(preprobeSeen.ids, k)
			}
		}
	}
	preprobeSeen.ids[id] = time.Now()
}
