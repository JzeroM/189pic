package emby

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type OrganizeRecord struct {
	Token             string `json:"token"`
	AccountID         int64  `json:"accountId"`
	RootID            int64  `json:"rootId"`
	CASID             string `json:"casId"`
	CASPath           string `json:"casPath"`
	SourceRel         string `json:"sourceRel"`
	SourceName        string `json:"sourceName"`
	MediaType         string `json:"mediaType"` // movie / tv
	Title             string `json:"title"`
	OriginalTitle     string `json:"originalTitle"`
	Year              int    `json:"year"`
	Season            int    `json:"season"`
	Episode           int    `json:"episode"`
	TMDBID            int64  `json:"tmdbId"`
	TMDBType          string `json:"tmdbType"`
	TMDBTitle         string `json:"tmdbTitle"`
	TMDBOriginalTitle string `json:"tmdbOriginalTitle"`
	TMDBYear          int    `json:"tmdbYear"`
	TMDBGenres        string `json:"tmdbGenres"`
	TMDBGenreIDs      string `json:"tmdbGenreIds"`
	TMDBCountries     string `json:"tmdbCountries"`
	TMDBLanguage      string `json:"tmdbLanguage"`
	PosterPath        string `json:"posterPath"`
	MatchSource       string `json:"matchSource"` // embedded / auto / manual / ""
	ManualOverride    bool   `json:"manualOverride"`
	Category          string `json:"category"`
	TargetDir         string `json:"targetDir"`
	TargetName        string `json:"targetName"`
	TargetRel         string `json:"targetRel"`
	Status            string `json:"status"`
	Error             string `json:"error"`
	RetryCount        int    `json:"retryCount"`
	NextRetryAt       int64  `json:"nextRetryAt"`
	SourceDev         int64  `json:"sourceDev"`
	SourceIno         int64  `json:"sourceIno"`
	TargetDev         int64  `json:"targetDev"`
	TargetIno         int64  `json:"targetIno"`
	RulesVersion      int64  `json:"rulesVersion"`
	CreatedAt         int64  `json:"createdAt"`
	UpdatedAt         int64  `json:"updatedAt"`
	OrganizedAt       int64  `json:"organizedAt"`
}

type OrganizeQueueItem struct {
	Token       string
	Reason      string
	NextRetryAt int64
}

type OrganizeListQuery struct {
	Page     int
	PageSize int
	Q        string
	Path     string
	Scope    string
	Category string
	Status   string
	Sort     string
	Order    string
}

type OrganizeListResult struct {
	Items    []OrganizeRecord
	Total    int
	Page     int
	PageSize int
}

func (s *Store) migrateOrganize() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS organize_records (
  token TEXT PRIMARY KEY,
  account_id INTEGER NOT NULL DEFAULT 0,
  root_id INTEGER NOT NULL DEFAULT 0,
  cas_id TEXT NOT NULL DEFAULT '',
  cas_path TEXT NOT NULL DEFAULT '',
  source_rel TEXT NOT NULL DEFAULT '',
  source_name TEXT NOT NULL DEFAULT '',
  media_type TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  original_title TEXT NOT NULL DEFAULT '',
  year INTEGER NOT NULL DEFAULT 0,
  season INTEGER NOT NULL DEFAULT 0,
  episode INTEGER NOT NULL DEFAULT 0,
  tmdb_id INTEGER NOT NULL DEFAULT 0,
  tmdb_type TEXT NOT NULL DEFAULT '',
  tmdb_title TEXT NOT NULL DEFAULT '',
  tmdb_original_title TEXT NOT NULL DEFAULT '',
  tmdb_year INTEGER NOT NULL DEFAULT 0,
  tmdb_genres TEXT NOT NULL DEFAULT '',
  tmdb_genre_ids TEXT NOT NULL DEFAULT '',
  tmdb_countries TEXT NOT NULL DEFAULT '',
  tmdb_language TEXT NOT NULL DEFAULT '',
  poster_path TEXT NOT NULL DEFAULT '',
  match_source TEXT NOT NULL DEFAULT '',
  manual_override INTEGER NOT NULL DEFAULT 0,
  category TEXT NOT NULL DEFAULT '',
  target_dir TEXT NOT NULL DEFAULT '',
  target_name TEXT NOT NULL DEFAULT '',
  target_rel TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'waiting',
  error TEXT NOT NULL DEFAULT '',
  retry_count INTEGER NOT NULL DEFAULT 0,
  next_retry_at INTEGER NOT NULL DEFAULT 0,
  source_dev INTEGER NOT NULL DEFAULT 0,
  source_ino INTEGER NOT NULL DEFAULT 0,
  target_dev INTEGER NOT NULL DEFAULT 0,
  target_ino INTEGER NOT NULL DEFAULT 0,
  rules_version INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  organized_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS organize_queue (
  token TEXT PRIMARY KEY,
  reason TEXT NOT NULL DEFAULT '',
  next_retry_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS tmdb_cache (
  cache_key TEXT PRIMARY KEY,
  payload TEXT NOT NULL,
  expires_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_organize_records_status ON organize_records(status);
CREATE INDEX IF NOT EXISTS idx_organize_records_category ON organize_records(category);
CREATE INDEX IF NOT EXISTS idx_organize_records_updated ON organize_records(updated_at);
CREATE INDEX IF NOT EXISTS idx_organize_records_target ON organize_records(target_rel);
CREATE INDEX IF NOT EXISTS idx_organize_queue_next ON organize_queue(next_retry_at);
`)
	return err
}

const organizeRecordCols = `token,account_id,root_id,cas_id,cas_path,source_rel,source_name,media_type,title,original_title,year,season,episode,
tmdb_id,tmdb_type,tmdb_title,tmdb_original_title,tmdb_year,tmdb_genres,tmdb_genre_ids,tmdb_countries,tmdb_language,poster_path,
match_source,manual_override,category,target_dir,target_name,target_rel,status,error,retry_count,next_retry_at,
source_dev,source_ino,target_dev,target_ino,rules_version,created_at,updated_at,organized_at`

func scanOrganizeRecord(row interface{ Scan(...any) error }) (OrganizeRecord, error) {
	var r OrganizeRecord
	var manual int
	err := row.Scan(&r.Token, &r.AccountID, &r.RootID, &r.CASID, &r.CASPath, &r.SourceRel, &r.SourceName,
		&r.MediaType, &r.Title, &r.OriginalTitle, &r.Year, &r.Season, &r.Episode,
		&r.TMDBID, &r.TMDBType, &r.TMDBTitle, &r.TMDBOriginalTitle, &r.TMDBYear, &r.TMDBGenres, &r.TMDBGenreIDs,
		&r.TMDBCountries, &r.TMDBLanguage, &r.PosterPath,
		&r.MatchSource, &manual, &r.Category, &r.TargetDir, &r.TargetName, &r.TargetRel, &r.Status, &r.Error,
		&r.RetryCount, &r.NextRetryAt, &r.SourceDev, &r.SourceIno, &r.TargetDev, &r.TargetIno,
		&r.RulesVersion, &r.CreatedAt, &r.UpdatedAt, &r.OrganizedAt)
	r.ManualOverride = manual == 1
	return r, err
}

func (s *Store) OrganizeRecordByToken(token string) (*OrganizeRecord, error) {
	row := s.db.QueryRow(`SELECT `+organizeRecordCols+` FROM organize_records WHERE token=?`, token)
	r, err := scanOrganizeRecord(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) SaveOrganizeRecord(r OrganizeRecord) error {
	now := time.Now().Unix()
	if r.CreatedAt == 0 {
		r.CreatedAt = now
	}
	if r.UpdatedAt == 0 {
		r.UpdatedAt = now
	}
	manual := 0
	if r.ManualOverride {
		manual = 1
	}
	_, err := s.db.Exec(`INSERT INTO organize_records(`+organizeRecordCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token) DO UPDATE SET account_id=excluded.account_id,root_id=excluded.root_id,cas_id=excluded.cas_id,cas_path=excluded.cas_path,
		source_rel=excluded.source_rel,source_name=excluded.source_name,media_type=excluded.media_type,title=excluded.title,
		original_title=excluded.original_title,year=excluded.year,season=excluded.season,episode=excluded.episode,
		tmdb_id=excluded.tmdb_id,tmdb_type=excluded.tmdb_type,tmdb_title=excluded.tmdb_title,tmdb_original_title=excluded.tmdb_original_title,
		tmdb_year=excluded.tmdb_year,tmdb_genres=excluded.tmdb_genres,tmdb_genre_ids=excluded.tmdb_genre_ids,tmdb_countries=excluded.tmdb_countries,
		tmdb_language=excluded.tmdb_language,poster_path=excluded.poster_path,match_source=excluded.match_source,manual_override=excluded.manual_override,
		category=excluded.category,target_dir=excluded.target_dir,target_name=excluded.target_name,target_rel=excluded.target_rel,
		status=excluded.status,error=excluded.error,retry_count=excluded.retry_count,next_retry_at=excluded.next_retry_at,
		source_dev=excluded.source_dev,source_ino=excluded.source_ino,target_dev=excluded.target_dev,target_ino=excluded.target_ino,
		rules_version=excluded.rules_version,updated_at=excluded.updated_at,organized_at=excluded.organized_at`,
		r.Token, r.AccountID, r.RootID, r.CASID, r.CASPath, r.SourceRel, r.SourceName, r.MediaType, r.Title, r.OriginalTitle,
		r.Year, r.Season, r.Episode, r.TMDBID, r.TMDBType, r.TMDBTitle, r.TMDBOriginalTitle, r.TMDBYear, r.TMDBGenres, r.TMDBGenreIDs,
		r.TMDBCountries, r.TMDBLanguage, r.PosterPath, r.MatchSource, manual, r.Category, r.TargetDir, r.TargetName, r.TargetRel,
		r.Status, r.Error, r.RetryCount, r.NextRetryAt, r.SourceDev, r.SourceIno, r.TargetDev, r.TargetIno, r.RulesVersion,
		r.CreatedAt, r.UpdatedAt, r.OrganizedAt)
	return err
}

func (s *Store) DeleteOrganizeRecord(token string) error {
	_, err := s.db.Exec(`DELETE FROM organize_records WHERE token=?`, token)
	return err
}

// DeleteResourceAndBlocked removes the resource and archive rows in one transaction.
func (s *Store) DeleteResourceAndBlocked(token string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM blocked WHERE token=?`, token); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM resources WHERE token=?`, token); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM organize_records WHERE token=?`, token); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM organize_queue WHERE token=?`, token); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) EnqueueOrganize(token, reason string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	now := time.Now().Unix()
	// Ensure a placeholder record exists for visibility before the worker runs.
	_, _ = s.db.Exec(`INSERT INTO organize_records(token,account_id,root_id,cas_id,cas_path,source_rel,source_name,status,created_at,updated_at)
		SELECT token,account_id,root_id,cas_id,cas_path,COALESCE(NULLIF(rel_path,''),cas_name),cas_name,'waiting',?,?
		FROM resources WHERE token=? ON CONFLICT(token) DO NOTHING`, now, now, token)
	_, _ = s.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at) VALUES(?,?,0,?,?)
		ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, token, reason, now, now)
}

func (s *Store) EnqueueOrganizeTokens(tokens []string, reason string) {
	for _, t := range tokens {
		s.EnqueueOrganize(t, reason)
	}
}

func (s *Store) EnqueueAllOrganize(reason string) {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`INSERT INTO organize_records(token,account_id,root_id,cas_id,cas_path,source_rel,source_name,status,created_at,updated_at)
		SELECT token,account_id,root_id,cas_id,cas_path,COALESCE(NULLIF(rel_path,''),cas_name),cas_name,'waiting',?,?
		FROM resources ON CONFLICT(token) DO NOTHING`, now, now)
	_, _ = s.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at)
		SELECT token,?,0,?,? FROM resources WHERE status NOT IN ('cas_deleted')
		ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, reason, now, now)
	// Also enqueue records whose resource row is gone so the worker cleans links.
	_, _ = s.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at)
		SELECT o.token,?,0,?,? FROM organize_records o LEFT JOIN resources r ON r.token=o.token WHERE r.token IS NULL
		ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, reason, now, now)
}

func (s *Store) DueOrganizeQueue(now int64, limit int) ([]OrganizeQueueItem, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT token,reason,next_retry_at FROM organize_queue WHERE next_retry_at<=? ORDER BY next_retry_at,created_at LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrganizeQueueItem{}
	for rows.Next() {
		var it OrganizeQueueItem
		if err := rows.Scan(&it.Token, &it.Reason, &it.NextRetryAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) NextOrganizeQueueAt() (int64, error) {
	var v sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(next_retry_at) FROM organize_queue`).Scan(&v); err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return v.Int64, nil
}

func (s *Store) SetOrganizeQueueRetry(token string, nextAt int64) {
	_, _ = s.db.Exec(`UPDATE organize_queue SET next_retry_at=?, updated_at=? WHERE token=?`, nextAt, time.Now().Unix(), token)
}

func (s *Store) DeleteOrganizeQueue(token string) {
	_, _ = s.db.Exec(`DELETE FROM organize_queue WHERE token=?`, token)
}

func (s *Store) PendingOrganizeCount() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM organize_queue`).Scan(&n)
	return n
}

func (s *Store) TMDBGet(key string) ([]byte, bool) {
	var payload string
	var exp int64
	err := s.db.QueryRow(`SELECT payload,expires_at FROM tmdb_cache WHERE cache_key=?`, key).Scan(&payload, &exp)
	if err != nil {
		return nil, false
	}
	if exp > 0 && time.Now().Unix() > exp {
		return nil, false
	}
	return []byte(payload), true
}

func (s *Store) TMDBPut(key string, data []byte, ttl time.Duration) {
	now := time.Now().Unix()
	var exp int64
	if ttl > 0 {
		exp = time.Now().Add(ttl).Unix()
	}
	_, _ = s.db.Exec(`INSERT INTO tmdb_cache(cache_key,payload,expires_at,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(cache_key) DO UPDATE SET payload=excluded.payload,expires_at=excluded.expires_at,updated_at=excluded.updated_at`,
		key, string(data), exp, now)
}

func (s *Store) TMDBCachePrune() {
	_, _ = s.db.Exec(`DELETE FROM tmdb_cache WHERE expires_at>0 AND expires_at<?`, time.Now().Unix())
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func buildOrganizeFilter(q OrganizeListQuery) (string, []any) {
	conds := []string{"1=1"}
	args := []any{}
	scope := strings.ToLower(strings.TrimSpace(q.Scope))
	qtext := strings.TrimSpace(q.Q)
	if qtext != "" {
		terms := strings.Fields(qtext)
		for _, term := range terms {
			pat := "%" + escapeLike(term) + "%"
			var fields []string
			switch scope {
			case "source":
				fields = []string{"source_rel", "source_name", "cas_path"}
			case "target":
				fields = []string{"target_rel", "target_dir", "target_name"}
			case "name":
				fields = []string{"source_name", "target_name", "title", "tmdb_title", "tmdb_original_title"}
			default:
				fields = []string{"source_rel", "source_name", "cas_path", "target_rel", "target_dir", "target_name", "title", "tmdb_title", "tmdb_original_title", "category"}
			}
			parts := make([]string, 0, len(fields))
			for _, f := range fields {
				parts = append(parts, f+` LIKE ? ESCAPE '\'`)
				args = append(args, pat)
			}
			conds = append(conds, "("+strings.Join(parts, " OR ")+")")
		}
	}
	if p := strings.TrimSpace(q.Path); p != "" {
		p = strings.ReplaceAll(p, "\\", "/")
		pat := "%" + escapeLike(p) + "%"
		var fields []string
		switch scope {
		case "source":
			fields = []string{"source_rel", "cas_path"}
		case "target":
			fields = []string{"target_rel", "target_dir", "target_name"}
		case "name":
			fields = []string{"source_name", "target_name"}
		default:
			fields = []string{"source_rel", "cas_path", "target_rel", "target_dir", "target_name"}
		}
		parts := make([]string, 0, len(fields))
		for _, f := range fields {
			parts = append(parts, f+` LIKE ? ESCAPE '\'`)
			args = append(args, pat)
		}
		conds = append(conds, "("+strings.Join(parts, " OR ")+")")
	}
	if c := strings.TrimSpace(q.Category); c != "" {
		conds = append(conds, "category=?")
		args = append(args, c)
	}
	if st := strings.TrimSpace(q.Status); st != "" {
		conds = append(conds, "status=?")
		args = append(args, st)
	}
	return strings.Join(conds, " AND "), args
}

func organizeSortExpr(sortField string) string {
	switch sortField {
	case "source_path":
		return "source_rel"
	case "target_path":
		return "target_rel"
	case "category":
		return "category"
	case "title":
		return "COALESCE(NULLIF(tmdb_title,''), title)"
	case "media_type":
		return "media_type"
	case "year":
		return "CASE WHEN tmdb_year>0 THEN tmdb_year ELSE year END"
	case "season_episode":
		return "COALESCE(NULLIF(tmdb_title,''), title), season, episode"
	case "tmdb_id":
		return "tmdb_id"
	case "match_mode":
		return "manual_override"
	case "status":
		return "status"
	case "organized_at":
		return "organized_at"
	case "created_at":
		return "created_at"
	default:
		return "updated_at"
	}
}

func (s *Store) OrganizeRecordsPage(q OrganizeListQuery) (*OrganizeListResult, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = 50
	}
	if q.PageSize > 200 {
		q.PageSize = 200
	}
	where, args := buildOrganizeFilter(q)
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM organize_records WHERE `+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	sortField := strings.ToLower(strings.TrimSpace(q.Sort))
	sortExpr := organizeSortExpr(sortField)
	order := "DESC"
	if strings.EqualFold(strings.TrimSpace(q.Order), "asc") {
		order = "ASC"
	}
	// Stable tie breaker so pagination never skips/duplicates equal values.
	var orderBy string
	if sortField == "season_episode" {
		orderBy = `COALESCE(NULLIF(tmdb_title,''), title) COLLATE NOCASE ` + order + `, season ` + order + `, episode ` + order + `, token ASC`
	} else {
		orderBy = sortExpr + ` COLLATE NOCASE ` + order + `, token ASC`
	}
	queryArgs := append(append([]any{}, args...), q.PageSize, (q.Page-1)*q.PageSize)
	rows, err := s.db.Query(`SELECT `+organizeRecordCols+` FROM organize_records WHERE `+where+` ORDER BY `+orderBy+` LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []OrganizeRecord{}
	for rows.Next() {
		r, err := scanOrganizeRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &OrganizeListResult{Items: items, Total: total, Page: q.Page, PageSize: q.PageSize}, nil
}

// EnqueueMatchingOrganize enqueues all records matching the same filters as the list.
func (s *Store) EnqueueMatchingOrganize(q OrganizeListQuery, reason string) (int, error) {
	where, args := buildOrganizeFilter(q)
	rows, err := s.db.Query(`SELECT token FROM organize_records WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	tokens := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return 0, err
		}
		tokens = append(tokens, t)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, t := range tokens {
		if _, err := tx.Exec(`INSERT INTO organize_records(token,account_id,root_id,cas_id,cas_path,source_rel,source_name,status,created_at,updated_at)
			SELECT token,account_id,root_id,cas_id,cas_path,COALESCE(NULLIF(rel_path,''),cas_name),cas_name,'waiting',?,?
			FROM resources WHERE token=? ON CONFLICT(token) DO NOTHING`, now, now, t); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at) VALUES(?,?,0,?,?)
			ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, t, reason, now, now); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(tokens), nil
}

func (s *Store) OrganizeSummary() map[string]any {
	out := map[string]any{"pending": s.PendingOrganizeCount()}
	rows, err := s.db.Query(`SELECT status,COUNT(*) FROM organize_records GROUP BY status`)
	if err == nil {
		defer rows.Close()
		counts := map[string]int{}
		for rows.Next() {
			var st string
			var n int
			if rows.Scan(&st, &n) == nil {
				counts[st] = n
			}
		}
		out["counts"] = counts
	}
	return out
}

func encodeTMDBGenres(names []string) string { return strings.Join(names, ",") }

func encodeJSONList(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var errNotConfigured = errors.New("未配置")

func (s *Store) RequeueOrganizeByStatus(statuses []string, reason string) int {
	if len(statuses) == 0 {
		return 0
	}
	now := time.Now().Unix()
	placeholders := strings.TrimRight(strings.Repeat("?,", len(statuses)), ",")
	args := []any{reason, now, now}
	for _, st := range statuses {
		args = append(args, st)
	}
	res, err := s.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at)
		SELECT token,?,0,?,? FROM organize_records WHERE status IN (`+placeholders+`)
		ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, args...)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

func (s *Store) ResetOrganizeTarget(token string) error {
	_, err := s.db.Exec(`UPDATE organize_records SET target_dir='',target_name='',target_rel='',target_dev=0,target_ino=0 WHERE token=?`, token)
	return err
}

// EnqueueUnorganized creates/queues organize records for resources that have
// never been seen by the organizer (e.g. existing DB upgraded from v0.10.x).
func (s *Store) EnqueueUnorganized(reason string) int {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`INSERT INTO organize_records(token,account_id,root_id,cas_id,cas_path,source_rel,source_name,status,created_at,updated_at)
		SELECT r.token,r.account_id,r.root_id,r.cas_id,r.cas_path,COALESCE(NULLIF(r.rel_path,''),r.cas_name),r.cas_name,'waiting',?,?
		FROM resources r LEFT JOIN organize_records o ON o.token=r.token WHERE o.token IS NULL`, now, now)
	res, err := s.db.Exec(`INSERT INTO organize_queue(token,reason,next_retry_at,created_at,updated_at)
		SELECT token,?,0,?,? FROM organize_records WHERE status='waiting'
		ON CONFLICT(token) DO UPDATE SET reason=excluded.reason,next_retry_at=0,updated_at=excluded.updated_at`, reason, now, now)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}
