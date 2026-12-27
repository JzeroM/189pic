package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ResourceSource is one configured resource discovery source (Telegram
// channel, website/RSS/JSON search endpoint, or QQ channel bot).
type ResourceSource struct {
	ID                  int64     `json:"id"`
	Name                string    `json:"name"`
	Type                string    `json:"type"`
	Enabled             bool      `json:"enabled"`
	Config              string    `json:"-"`
	SyncIntervalMinutes int       `json:"syncIntervalMinutes"`
	LastSyncAt          int64     `json:"lastSyncAt"`
	LastStatus          string    `json:"lastStatus"`
	LastError           string    `json:"lastError"`
	CreatedAt           time.Time `json:"createdAt"`
	UpdatedAt           time.Time `json:"updatedAt"`
}

// ResourceItem is one indexed Quark share link discovered from a source.
type ResourceItem struct {
	ID           int64    `json:"id"`
	SourceID     int64    `json:"sourceId"`
	SourceName   string   `json:"sourceName,omitempty"`
	SourceType   string   `json:"sourceType,omitempty"`
	ExternalID   string   `json:"externalId,omitempty"`
	Title        string   `json:"title"`
	Snippet      string   `json:"snippet,omitempty"`
	PageURL      string   `json:"pageUrl,omitempty"`
	ShareURL     string   `json:"shareUrl"`
	ShareID      string   `json:"shareId"`
	Passcode     string   `json:"passcode,omitempty"`
	PublishedAt  int64    `json:"publishedAt"`
	DiscoveredAt int64    `json:"discoveredAt,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Images       []string `json:"images,omitempty"`
}

// ResourceSources returns all configured resource sources.
func (s *Store) ResourceSources() ([]ResourceSource, error) {
	rows, err := s.db.Query(`SELECT id, name, type, enabled, config, sync_interval_minutes,
		last_sync_at, last_status, last_error, created_at, updated_at
		FROM resource_sources ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ResourceSource, 0, 16)
	for rows.Next() {
		var src ResourceSource
		var enabled int
		var created, updated int64
		if err := rows.Scan(&src.ID, &src.Name, &src.Type, &enabled, &src.Config,
			&src.SyncIntervalMinutes, &src.LastSyncAt, &src.LastStatus, &src.LastError,
			&created, &updated); err != nil {
			return nil, err
		}
		src.Enabled = enabled == 1
		src.CreatedAt = time.Unix(created, 0)
		src.UpdatedAt = time.Unix(updated, 0)
		out = append(out, src)
	}
	return out, rows.Err()
}

// ResourceSource returns one source or sql.ErrNoRows.
func (s *Store) ResourceSource(id int64) (*ResourceSource, error) {
	var src ResourceSource
	var enabled int
	var created, updated int64
	err := s.db.QueryRow(`SELECT id, name, type, enabled, config, sync_interval_minutes,
		last_sync_at, last_status, last_error, created_at, updated_at
		FROM resource_sources WHERE id=?`, id).Scan(&src.ID, &src.Name, &src.Type, &enabled,
		&src.Config, &src.SyncIntervalMinutes, &src.LastSyncAt, &src.LastStatus, &src.LastError,
		&created, &updated)
	if err != nil {
		return nil, err
	}
	src.Enabled = enabled == 1
	src.CreatedAt = time.Unix(created, 0)
	src.UpdatedAt = time.Unix(updated, 0)
	return &src, nil
}

// SaveResourceSource inserts or updates a source.
func (s *Store) SaveResourceSource(src *ResourceSource) (int64, error) {
	if src == nil {
		return 0, errors.New("来源不能为空")
	}
	if strings.TrimSpace(src.Name) == "" {
		return 0, errors.New("来源名称不能为空")
	}
	if strings.TrimSpace(src.Type) == "" {
		return 0, errors.New("来源类型不能为空")
	}
	if strings.TrimSpace(src.Config) == "" {
		src.Config = "{}"
	}
	if src.SyncIntervalMinutes <= 0 {
		src.SyncIntervalMinutes = 30
	}
	now := time.Now()
	enabled := 0
	if src.Enabled {
		enabled = 1
	}
	if src.ID > 0 {
		res, err := s.db.Exec(`UPDATE resource_sources SET name=?, type=?, enabled=?, config=?,
			sync_interval_minutes=?, updated_at=? WHERE id=?`,
			src.Name, src.Type, enabled, src.Config, src.SyncIntervalMinutes, now.Unix(), src.ID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, sql.ErrNoRows
		}
		return src.ID, nil
	}
	res, err := s.db.Exec(`INSERT INTO resource_sources(name, type, enabled, config,
		sync_interval_minutes, created_at, updated_at) VALUES(?,?,?,?,?,?,?)`,
		src.Name, src.Type, enabled, src.Config, src.SyncIntervalMinutes, now.Unix(), now.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	src.ID = id
	return id, nil
}

// DeleteResourceSource deletes a source and optionally its indexed items.
func (s *Store) DeleteResourceSource(id int64, purgeItems bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if purgeItems {
		if _, err := tx.Exec(`DELETE FROM resource_items WHERE source_id=?`, id); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`DELETE FROM resource_sources WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// UpdateResourceSourceSync records a sync result.
func (s *Store) UpdateResourceSourceSync(id int64, status, errMsg string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`UPDATE resource_sources SET last_sync_at=?, last_status=?, last_error=?, updated_at=? WHERE id=?`,
		now, status, errMsg, now, id)
	return err
}

// UpsertResourceItems inserts discovered items, ignoring duplicates. It returns
// the number of newly inserted rows.
func (s *Store) UpsertResourceItems(items []ResourceItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO resource_items
		(source_id, external_id, title, snippet, page_url, share_url, share_id, passcode, published_at, discovered_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	inserted := 0
	for _, it := range items {
		if it.SourceID <= 0 || it.ShareURL == "" || it.ShareID == "" {
			continue
		}
		disc := it.DiscoveredAt
		if disc == 0 {
			disc = now
		}
		res, err := stmt.Exec(it.SourceID, it.ExternalID, it.Title, it.Snippet, it.PageURL,
			it.ShareURL, it.ShareID, it.Passcode, it.PublishedAt, disc)
		if err != nil {
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

// SearchResourceItems searches indexed items by source filter and query tokens.
func (s *Store) SearchResourceItems(sourceIDs []int64, tokens []string, limit int) ([]ResourceItem, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	var b strings.Builder
	b.WriteString(`SELECT i.id, i.source_id, COALESCE(s.name,''), COALESCE(s.type,''),
		i.external_id, i.title, i.snippet, i.page_url, i.share_url, i.share_id,
		i.passcode, i.published_at, i.discovered_at
		FROM resource_items i LEFT JOIN resource_sources s ON s.id=i.source_id WHERE 1=1`)
	args := make([]any, 0, len(tokens)*3+len(sourceIDs)+1)
	for _, tok := range tokens {
		tok = strings.ToLower(strings.TrimSpace(tok))
		if tok == "" {
			continue
		}
		b.WriteString(` AND (LOWER(i.title) LIKE ? OR LOWER(i.snippet) LIKE ? OR LOWER(i.page_url) LIKE ?)`)
		like := "%" + tok + "%"
		args = append(args, like, like, like)
	}
	if len(sourceIDs) > 0 {
		b.WriteString(` AND i.source_id IN (`)
		for idx, id := range sourceIDs {
			if idx > 0 {
				b.WriteString(",")
			}
			b.WriteString("?")
			args = append(args, id)
		}
		b.WriteString(`)`)
	}
	b.WriteString(` ORDER BY i.published_at DESC, i.id DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := s.db.Query(b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ResourceItem, 0, 32)
	for rows.Next() {
		var it ResourceItem
		if err := rows.Scan(&it.ID, &it.SourceID, &it.SourceName, &it.SourceType,
			&it.ExternalID, &it.Title, &it.Snippet, &it.PageURL, &it.ShareURL,
			&it.ShareID, &it.Passcode, &it.PublishedAt, &it.DiscoveredAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ResourceItemCounts returns indexed item counts keyed by source ID.
func (s *Store) ResourceItemCounts() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT source_id, COUNT(*) FROM resource_items GROUP BY source_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
