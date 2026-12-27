package resource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/store"
)

// Service coordinates source configuration, sync and aggregated search.
type Service struct {
	st *store.Store
	mu sync.Mutex
	// syncing prevents overlapping syncs for the same source.
	syncing map[int64]bool
	stopCh  chan struct{}
	// proxyForType returns the proxy URL for a source type (empty = direct).
	proxyForType func(sourceType string) string
	searchMu     sync.Mutex
	searchCache  map[string]searchCacheEntry
}

type searchCacheEntry struct {
	expires time.Time
	result  SearchResult
}

// SetProxyResolver configures which source types use the global proxy.
func (s *Service) SetProxyResolver(fn func(sourceType string) string) {
	s.mu.Lock()
	s.proxyForType = fn
	s.mu.Unlock()
}

func (s *Service) proxyFor(sourceType string) string {
	s.mu.Lock()
	fn := s.proxyForType
	s.mu.Unlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn(sourceType))
}

// New creates a resource service bound to a store.
func New(st *store.Store) *Service {
	return &Service{st: st, syncing: map[int64]bool{}, stopCh: make(chan struct{}), searchCache: map[string]searchCacheEntry{}}
}

// StartScheduler starts a lightweight background sync loop for enabled
// sources. It never blocks startup.
func (s *Service) StartScheduler() {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
				s.syncDueSources()
			}
		}
	}()
}

// Close stops the background scheduler.
func (s *Service) Close() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *Service) syncDueSources() {
	sources, err := s.st.ResourceSources()
	if err != nil {
		return
	}
	now := time.Now().Unix()
	for _, src := range sources {
		if !src.Enabled {
			continue
		}
		interval := src.SyncIntervalMinutes
		if interval <= 0 {
			interval = 30
		}
		if src.LastSyncAt > 0 && now-src.LastSyncAt < int64(interval)*60 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		_, _ = s.SyncSource(ctx, src.ID)
		cancel()
	}
}

// FetchSource executes a provider fetch without persisting results.
func (s *Service) FetchSource(ctx context.Context, src store.ResourceSource, opts FetchOptions) (Result, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	if src.Type != TypeTelegram {
		return Result{}, fmt.Errorf("仅支持 Telegram 资源来源")
	}
	return s.fetchTelegram(ctx, src, opts)
}

// TestSource checks connectivity/configuration for a source.
func (s *Service) TestSource(ctx context.Context, src store.ResourceSource) error {
	if _, err := s.FetchSource(ctx, src, FetchOptions{Query: "测试", Limit: 1}); err != nil {
		return err
	}
	return nil
}

// SyncSource fetches a source and persists discovered items.
func (s *Service) SyncSource(ctx context.Context, id int64) (SyncOutcome, error) {
	out := SyncOutcome{SourceID: id}
	src, err := s.st.ResourceSource(id)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	if s.syncing[id] {
		s.mu.Unlock()
		return out, errors.New("该来源正在同步中")
	}
	s.syncing[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.syncing, id)
		s.mu.Unlock()
	}()
	res, err := s.FetchSource(ctx, *src, FetchOptions{Query: "", Limit: 200})
	out.SyncedAt = time.Now().Unix()
	if err != nil {
		out.Status = "failed"
		out.Error = err.Error()
		_ = s.st.UpdateResourceSourceSync(id, out.Status, out.Error)
		return out, err
	}
	inserted, err := s.st.UpsertResourceItems(res.Items)
	if err != nil {
		out.Status = "failed"
		out.Error = err.Error()
		_ = s.st.UpdateResourceSourceSync(id, out.Status, out.Error)
		return out, err
	}
	out.Fetched = len(res.Items)
	out.Inserted = inserted
	out.Status = "success"
	_ = s.st.UpdateResourceSourceSync(id, out.Status, "")
	return out, nil
}

// Search concurrently queries enabled Telegram channels directly (no prior
// sync/local index required), applies PanSou-style keyword relevance and
// include/exclude filters, dedupes by share ID and caches results briefly.
func (s *Service) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return SearchResult{}, errors.New("请输入资源名称")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 300 {
		limit = 300
	}
	sources, err := s.st.ResourceSources()
	if err != nil {
		return SearchResult{}, err
	}
	idSet := map[int64]bool{}
	for _, id := range req.SourceIDs {
		idSet[id] = true
	}
	selected := make([]store.ResourceSource, 0, len(sources))
	for _, src := range sources {
		if !src.Enabled || src.Type != TypeTelegram {
			continue
		}
		if len(idSet) > 0 && !idSet[src.ID] {
			continue
		}
		selected = append(selected, src)
	}
	if len(selected) == 0 {
		return SearchResult{Items: []Item{}, Stats: []SourceStat{}}, nil
	}
	cacheKey := s.searchCacheKey(req, selected)
	if !req.Refresh {
		s.searchMu.Lock()
		if e, ok := s.searchCache[cacheKey]; ok && time.Now().Before(e.expires) {
			res := e.result
			s.searchMu.Unlock()
			return res, nil
		}
		s.searchMu.Unlock()
	}
	type sourceOutcome struct {
		items []store.ResourceItem
		count int
		err   string
	}
	outcomes := make([]sourceOutcome, len(selected))
	var wg sync.WaitGroup
	for idx := range selected {
		idx := idx
		src := selected[idx]
		wg.Add(1)
		go func() {
			defer wg.Done()
			subCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			res, err := s.FetchSource(subCtx, src, FetchOptions{Query: query, Limit: limit * 2, Now: time.Now()})
			if err != nil {
				outcomes[idx].err = err.Error()
				return
			}
			outcomes[idx].items = res.Items
			outcomes[idx].count = len(res.Items)
		}()
	}
	wg.Wait()
	stats := make([]SourceStat, 0, len(selected))
	errs := make([]string, 0)
	allRaw := make([]store.ResourceItem, 0)
	include := cleanKeywords(req.Include)
	exclude := cleanKeywords(req.Exclude)
	for idx, src := range selected {
		oc := outcomes[idx]
		st := SourceStat{SourceID: src.ID, SourceName: src.Name, SourceType: src.Type, Count: oc.count, Error: oc.err}
		stats = append(stats, st)
		if oc.err != "" {
			errs = append(errs, fmt.Sprintf("%s: %s", src.Name, oc.err))
		}
		for i := range oc.items {
			it := oc.items[i]
			it.SourceID = src.ID
			if it.SourceName == "" {
				it.SourceName = src.Name
			}
			it.SourceType = TypeTelegram
			if !itemRelevant(it, query, include, exclude) {
				continue
			}
			allRaw = append(allRaw, it)
		}
	}
	type mergedEntry struct {
		item    Item
		score   int
		sources map[int64]bool
	}
	merged := map[string]*mergedEntry{}
	order := make([]string, 0)
	for _, raw := range allRaw {
		if raw.ShareID == "" || raw.ShareURL == "" {
			continue
		}
		it := Item{ResourceItem: raw}
		mediaInfo := media.Recognize(raw.Title, "", "", "")
		it.Media = &mediaInfo
		score := ScoreItem(it, query)
		entry, ok := merged[raw.ShareID]
		if !ok {
			entry = &mergedEntry{item: it, score: score, sources: map[int64]bool{}}
			merged[raw.ShareID] = entry
			order = append(order, raw.ShareID)
		}
		ref := SourceRef{SourceID: raw.SourceID, SourceName: raw.SourceName, SourceType: raw.SourceType}
		if !entry.sources[raw.SourceID] {
			entry.sources[raw.SourceID] = true
			entry.item.Sources = append(entry.item.Sources, ref)
		}
		if score > entry.score || (score == entry.score && raw.PublishedAt > entry.item.PublishedAt) {
			entry.score = score
			srcs := entry.item.Sources
			entry.item = it
			entry.item.Sources = srcs
		}
	}
	items := make([]Item, 0, len(order))
	for _, id := range order {
		items = append(items, merged[id].item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		si, sj := ScoreItem(items[i], query), ScoreItem(items[j], query)
		if si != sj {
			return si > sj
		}
		if items[i].PublishedAt != items[j].PublishedAt {
			return items[i].PublishedAt > items[j].PublishedAt
		}
		return items[i].ID > items[j].ID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	res := SearchResult{Items: items, Stats: stats, Errors: errs, Total: len(items)}
	s.searchMu.Lock()
	if len(s.searchCache) > 128 {
		s.searchCache = map[string]searchCacheEntry{}
	}
	s.searchCache[cacheKey] = searchCacheEntry{expires: time.Now().Add(60 * time.Second), result: res}
	s.searchMu.Unlock()
	return res, nil
}

func cleanKeywords(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, k := range in {
		for _, part := range strings.FieldsFunc(k, func(r rune) bool { return r == ',' || r == ';' || r == '，' || r == '；' }) {
			part = strings.ToLower(strings.TrimSpace(part))
			if part != "" && !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

func ItemText(it store.ResourceItem) string {
	return strings.ToLower(strings.TrimSpace(it.Title + " " + it.Snippet + " " + strings.Join(it.Tags, " ")))
}

// itemRelevant implements strict keyword matching plus optional include/exclude
// filters so unrelated channel search hits are not returned.
func itemRelevant(it store.ResourceItem, query string, include, exclude []string) bool {
	text := ItemText(it)
	tokens := TokenizeQuery(query)
	if len(tokens) == 0 {
		return false
	}
	title := strings.ToLower(it.Title)
	if len(tokens) == 1 {
		if !strings.Contains(text, tokens[0]) {
			return false
		}
	} else {
		matched := 0
		for _, tok := range tokens {
			if strings.Contains(text, tok) {
				matched++
			}
		}
		// Require all query tokens; at least one must appear in the title or
		// the exact query must appear in the combined text.
		if matched < len(tokens) {
			return false
		}
		if !strings.Contains(title, tokens[0]) && !strings.Contains(text, strings.ToLower(query)) {
			return false
		}
	}
	if len(include) > 0 {
		found := false
		for _, kw := range include {
			if strings.Contains(text, kw) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, kw := range exclude {
		if kw != "" && strings.Contains(text, kw) {
			return false
		}
	}
	return true
}

func (s *Service) searchCacheKey(req SearchRequest, sources []store.ResourceSource) string {
	ids := make([]int64, 0, len(sources))
	for _, src := range sources {
		ids = append(ids, src.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parts := []string{strings.ToLower(strings.TrimSpace(req.Query)), fmt.Sprint(ids), strings.Join(cleanKeywords(req.Include), ","), strings.Join(cleanKeywords(req.Exclude), ","), fmt.Sprint(req.Limit)}
	return strings.Join(parts, "|")
}

// decodeConfig unmarshals a source config JSON.
func decodeConfig(src store.ResourceSource, out any) error {
	raw := strings.TrimSpace(src.Config)
	if raw == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("来源配置格式错误: %w", err)
	}
	return nil
}
