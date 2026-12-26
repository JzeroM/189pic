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
}

// New creates a resource service bound to a store.
func New(st *store.Store) *Service {
	return &Service{st: st, syncing: map[int64]bool{}, stopCh: make(chan struct{})}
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
	switch src.Type {
	case TypeTelegram:
		return s.fetchTelegram(ctx, src, opts)
	case TypeHTML:
		return s.fetchHTML(ctx, src, opts)
	case TypeRSS:
		return s.fetchRSS(ctx, src, opts)
	case TypeJSON:
		return s.fetchJSON(ctx, src, opts)
	case TypeQQChannel:
		return s.fetchQQChannel(ctx, src, opts)
	default:
		return Result{}, fmt.Errorf("不支持的资源来源类型: %s", src.Type)
	}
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

// Search aggregates local indexed items and live website searches.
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
	typeSet := map[string]bool{}
	for _, t := range req.Types {
		typeSet[strings.ToLower(strings.TrimSpace(t))] = true
	}
	idSet := map[int64]bool{}
	for _, id := range req.SourceIDs {
		idSet[id] = true
	}
	selected := make([]store.ResourceSource, 0, len(sources))
	for _, src := range sources {
		if !src.Enabled {
			continue
		}
		if len(idSet) > 0 && !idSet[src.ID] {
			continue
		}
		if len(typeSet) > 0 && !typeSet[src.Type] {
			continue
		}
		selected = append(selected, src)
	}
	if len(selected) == 0 {
		return SearchResult{Items: []Item{}, Stats: []SourceStat{}}, nil
	}
	tokens := TokenizeQuery(query)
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
			switch src.Type {
			case TypeTelegram, TypeQQChannel:
				items, err := s.searchIndexed(src.ID, tokens, limit)
				if err != nil {
					outcomes[idx].err = err.Error()
					return
				}
				outcomes[idx].items = items
				outcomes[idx].count = len(items)
			case TypeHTML, TypeRSS, TypeJSON:
				res, err := s.FetchSource(subCtx, src, FetchOptions{Query: query, Limit: limit, Now: time.Now()})
				if err != nil {
					// Fallback to cached local index when live query fails.
					items, _ := s.searchIndexed(src.ID, tokens, limit)
					if len(items) > 0 {
						outcomes[idx].items = items
						outcomes[idx].count = len(items)
						outcomes[idx].err = err.Error()
						return
					}
					outcomes[idx].err = err.Error()
					return
				}
				if _, err := s.st.UpsertResourceItems(res.Items); err != nil {
					outcomes[idx].err = err.Error()
				}
				outcomes[idx].items = res.Items
				outcomes[idx].count = len(res.Items)
			default:
				outcomes[idx].err = "不支持的来源类型"
			}
		}()
	}
	wg.Wait()

	stats := make([]SourceStat, 0, len(selected))
	errs := make([]string, 0)
	allRaw := make([]store.ResourceItem, 0)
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
			if it.SourceType == "" {
				it.SourceType = src.Type
			}
			allRaw = append(allRaw, it)
		}
	}

	// Merge duplicate share IDs across sources.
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
		if it.ResourceItem.SourceName != "" {
			ref := SourceRef{SourceID: raw.SourceID, SourceName: raw.SourceName, SourceType: raw.SourceType}
			if !entry.sources[raw.SourceID] {
				entry.sources[raw.SourceID] = true
				entry.item.Sources = append(entry.item.Sources, ref)
			}
		}
		if score > entry.score || (score == entry.score && raw.PublishedAt > entry.item.PublishedAt) {
			entry.score = score
			// Keep merged source list while replacing metadata.
			srcs := entry.item.Sources
			entry.item = it
			entry.item.Sources = srcs
		}
	}
	items := make([]Item, 0, len(order))
	for _, id := range order {
		entry := merged[id]
		items = append(items, entry.item)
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
	return SearchResult{Items: items, Stats: stats, Errors: errs, Total: len(items)}, nil
}

func (s *Service) searchIndexed(sourceID int64, tokens []string, limit int) ([]store.ResourceItem, error) {
	items, err := s.st.SearchResourceItems([]int64{sourceID}, tokens, limit)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 || len(tokens) <= 1 {
		return items, nil
	}
	// Fuzzy fallback: allow partial token matches when AND search is empty.
	seen := map[int64]bool{}
	out := make([]store.ResourceItem, 0)
	for _, tok := range tokens {
		part, err := s.st.SearchResourceItems([]int64{sourceID}, []string{tok}, limit)
		if err != nil {
			return nil, err
		}
		for _, it := range part {
			if !seen[it.ID] {
				seen[it.ID] = true
				out = append(out, it)
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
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
