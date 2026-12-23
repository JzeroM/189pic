// Package meta identifies media files (movie vs TV, season episode totals)
// via TMDB (preferred when configured) and Douban (always available, also
// supplies alternate titles for a TMDB retry) so source cleanup can wait for
// a season's final episode before deleting anything.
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
	// Aliases are alternate titles (English/original/aka) offered by the
	// answering provider; used to retry TMDB after a Douban fallback.
	Aliases []string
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
// When TMDB is configured it is queried first (using Douban aliases for a
// retry if needed); Douban is the fallback and the sole provider otherwise.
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

type identifyFunc func(ctx context.Context, title string, season, year int) (Info, error)

func providerCacheKey(provider, title string, season, year int) string {
	return provider + "|" + normalizeTitle(title) + "|" + itoa(season) + "|" + itoa(year)
}

// cachedIdentify serves one provider from its own cache namespace. Provider
// results are cached separately so a Douban fallback never hides a later
// TMDB hit for the same title/season/year.
func (id *Identifier) cachedIdentify(ctx context.Context, provider string, fn identifyFunc, title string, season, year int) (Info, error) {
	key := providerCacheKey(provider, title, season, year)
	if info, ok := id.cache.Get(key); ok {
		return info, nil
	}
	info, err := fn(ctx, title, season, year)
	if err != nil {
		return Info{}, err
	}
	if season > 0 && info.Kind == KindTV && info.TotalEpisodes <= 0 {
		return Info{}, errors.New(provider + " 未给出集数")
	}
	id.cache.Put(key, info)
	return info, nil
}

// Identify classifies title/season/year and resolves the episode total.
//
// With TMDB configured: TMDB first; on miss/title mismatch/no episode count,
// ask Douban and retry TMDB with every alias Douban supplies; if TMDB still
// misses, fall back to Douban's episode count. Without TMDB, Douban is the
// only provider.
func (id *Identifier) Identify(ctx context.Context, title string, season, year int) (Info, error) {
	var lastErr error
	if id.tmdb != nil {
		info, err := id.cachedIdentify(ctx, "tmdb", id.tmdb.Identify, title, season, year)
		if err == nil {
			return info, nil
		}
		lastErr = err

		if id.douban != nil {
			dinfo, dErr := id.cachedIdentify(ctx, "douban", id.douban.Identify, title, season, year)
			if dErr == nil {
				seen := map[string]bool{normalizeTitle(title): true}
				for _, alias := range dinfo.Aliases {
					key := normalizeTitle(alias)
					if key == "" || seen[key] {
						continue
					}
					seen[key] = true
					tinfo, aErr := id.cachedIdentify(ctx, "tmdb", id.tmdb.Identify, alias, season, year)
					if aErr == nil {
						return tinfo, nil
					}
					lastErr = aErr
				}
				return dinfo, nil
			}
			lastErr = dErr
		}
		if lastErr != nil {
			return Info{}, lastErr
		}
		return Info{}, ErrUnknown
	}

	if id.douban != nil {
		info, err := id.cachedIdentify(ctx, "douban", id.douban.Identify, title, season, year)
		if err == nil {
			return info, nil
		}
		return Info{}, err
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
