package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/meta"
)

// metaCache persists meta.Info lookups so repeated titles never re-query the
// providers.
type metaCache struct{ s *Store }

// MetaCache returns a persistent meta.Cache backed by the settings database.
func (s *Store) MetaCache() meta.Cache { return metaCache{s} }

func (c metaCache) Get(key string) (meta.Info, bool) {
	var kind, title, provider, aliasesRaw string
	var total int64
	var updated int64
	err := c.s.db.QueryRow(`SELECT kind, title, total_episodes, provider, updated_at, aliases
		FROM meta_cache WHERE key = ?`, key).Scan(&kind, &title, &total, &provider, &updated, &aliasesRaw)
	if err != nil {
		return meta.Info{}, false
	}
	if time.Since(time.Unix(updated, 0)) > 7*24*time.Hour {
		return meta.Info{}, false
	}
	info := meta.Info{Kind: meta.Kind(kind), Title: title, TotalEpisodes: int(total), Provider: provider}
	if strings.TrimSpace(aliasesRaw) != "" {
		_ = json.Unmarshal([]byte(aliasesRaw), &info.Aliases)
	}
	return info, true
}

func (c metaCache) Put(key string, info meta.Info) {
	aliases := ""
	if len(info.Aliases) > 0 {
		if raw, err := json.Marshal(info.Aliases); err == nil {
			aliases = string(raw)
		}
	}
	_, _ = c.s.db.Exec(`INSERT INTO meta_cache(key, kind, title, total_episodes, provider, updated_at, aliases)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, title=excluded.title,
			total_episodes=excluded.total_episodes, provider=excluded.provider, updated_at=excluded.updated_at,
			aliases=excluded.aliases`,
		key, string(info.Kind), info.Title, info.TotalEpisodes, info.Provider, time.Now().Unix(), aliases)
}

// ErrNoRows re-exports sql.ErrNoRows so callers do not import database/sql.
var ErrNoRows = sql.ErrNoRows

var errNoJob = errors.New("job not found")
