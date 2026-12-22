// Package meta identifies media files (movie vs TV, season episode totals)
// via Douban (preferred) and TMDB (fallback) so source cleanup can wait for a
// season's final episode before deleting anything.
package meta

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// Kind classifies a media file.
type Kind string

const (
	KindMovie Kind = "movie"
	KindTV    Kind = "tv"
)

// Info is the identification result for one title/season.
type Info struct {
	Kind Kind
	// Title is the canonical title matched at the provider.
	Title string
	// Season the result refers to.
	Season int
	// TotalEpisodes is the season's episode count (TV only, 0 = unknown).
	TotalEpisodes int
	// Provider that answered ("douban" / "tmdb").
	Provider string
}

// Cache stores identification results so repeated titles never re-query.
type Cache interface {
	Get(key string) (Info, bool)
	Put(key string, info Info)
}

// cacheTTL is how long a cached identification stays valid.
const cacheTTL = 7 * 24 * time.Hour

type cacheEntry struct {
	info Info
	at   time.Time
}

// MemCache is an in-process Cache (fallback when no persistent cache is set).
type MemCache struct {
	mu sync.Mutex
	m  map[string]cacheEntry
}

func NewMemCache() *MemCache { return &MemCache{m: map[string]cacheEntry{}} }

func (c *MemCache) Get(key string) (Info, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || time.Since(e.at) > cacheTTL {
		return Info{}, false
	}
	return e.info, true
}

func (c *MemCache) Put(key string, info Info) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = cacheEntry{info: info, at: time.Now()}
}

// Options configures an Identifier.
type Options struct {
	// DoubanCookie is an optional cookie string to reduce Douban rate limits.
	DoubanCookie string
	// TMDBAPIKey is optional (v3 key or v4 bearer token); TMDB is only tried
	// when set.
	TMDBAPIKey string
	// ProxyURL is an optional proxy for TMDB requests
	// (http://[user:pass@]host:port, https://…, socks5://…). Douban runs direct.
	ProxyURL string
	// Cache stores results; nil → in-process memory cache.
	Cache Cache
}

// Identifier classifies titles and resolves season episode totals.
// Douban is queried first (no API key needed), TMDB as fallback.
type Identifier struct {
	cache  Cache
	douban *DoubanClient
	tmdb   *TMDBClient
}

func NewIdentifier(opts Options) *Identifier {
	cache := opts.Cache
	if cache == nil {
		cache = NewMemCache()
	}
	id := &Identifier{cache: cache}
	id.douban = NewDoubanClient(opts.DoubanCookie)
	if strings.TrimSpace(opts.TMDBAPIKey) != "" {
		id.tmdb = NewTMDBClient(opts.TMDBAPIKey, opts.ProxyURL)
	}
	return id
}

// ErrUnknown is returned when no provider can classify the title.
var ErrUnknown = errors.New("元数据识别失败")

// Identify classifies title/season. Provider order: Douban → TMDB.
// Results are cached per (title, season).
func (id *Identifier) Identify(ctx context.Context, title string, season int) (Info, error) {
	key := strings.ToLower(strings.TrimSpace(title))
	cacheKey := key + "|" + itoa(season)
	if info, ok := id.cache.Get(cacheKey); ok {
		return info, nil
	}

	var lastErr error
	if id.douban != nil {
		info, err := id.douban.Identify(ctx, title, season)
		if err == nil {
			id.cache.Put(cacheKey, info)
			return info, nil
		}
		lastErr = err
	}
	if id.tmdb != nil {
		info, err := id.tmdb.Identify(ctx, title, season)
		if err == nil {
			id.cache.Put(cacheKey, info)
			return info, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return Info{}, lastErr
	}
	return Info{}, ErrUnknown
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
