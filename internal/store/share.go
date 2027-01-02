package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SelectedItem is one checked directory/file in the share content tree.
type SelectedItem struct {
	FID    string `json:"fid"`
	Path   string `json:"path"`
	Name   string `json:"name"`
	IsDir  bool   `json:"isDir"`
	Number *int   `json:"number,omitempty"`
}

// TmdbSeason is one season snapshot of a selected TMDB TV show.
type TmdbSeason struct {
	SeasonNumber int    `json:"seasonNumber"`
	Name         string `json:"name,omitempty"`
	EpisodeCount int    `json:"episodeCount"`
	AirDate      string `json:"airDate,omitempty"`
	PosterPath   string `json:"posterPath,omitempty"`
}

// ReorgRule maps an original episode range to a new season/episode range.
// Episode numbers keep gaps: newEpisode = toStart + (oldEpisode - fromStart).
type ReorgRule struct {
	FromStart int `json:"fromStart"`
	FromEnd   int `json:"fromEnd"`
	ToSeason  int `json:"toSeason"`
	ToStart   int `json:"toStart"`
}

// ReorgConfig is the per-task season split/reorganize configuration.
type ReorgConfig struct {
	Enabled bool        `json:"enabled"`
	Rules   []ReorgRule `json:"rules"`
}

// ShareTask is one Quark share-link auto-save task.
type ShareTask struct {
	ID                int64          `json:"id"`
	Name              string         `json:"name"`
	ShareURL          string         `json:"shareUrl"`
	Passcode          string         `json:"passcode,omitempty"`
	SavePath          string         `json:"savePath"`
	Extensions        string         `json:"extensions"`
	IntervalMinutes   int            `json:"intervalMinutes"`
	TriggerMode       string         `json:"triggerMode"`
	Cron              string         `json:"cron,omitempty"`
	IgnoreExtension   bool           `json:"ignoreExtension"`
	IgnoreYear        bool           `json:"ignoreYear"`
	Enabled           bool           `json:"enabled"`
	RenamePattern     string         `json:"renamePattern,omitempty"`
	RenameTemplate    string         `json:"renameTemplate,omitempty"`
	SelectedItems     []SelectedItem `json:"selectedItems,omitempty"`
	TmdbID            int64          `json:"tmdbId"`
	TmdbMediaType     string         `json:"tmdbMediaType"`
	TmdbTitle         string         `json:"tmdbTitle"`
	TmdbOriginalTitle string         `json:"tmdbOriginalTitle"`
	TmdbYear          int            `json:"tmdbYear"`
	TmdbPosterPath    string         `json:"tmdbPosterPath"`
	TmdbSeason        int            `json:"tmdbSeason"`
	TmdbTotalEpisodes int            `json:"tmdbTotalEpisodes"`
	TmdbSeasons       []TmdbSeason   `json:"tmdbSeasons,omitempty"`
	TmdbRefreshedAt   int64          `json:"tmdbRefreshedAt"`
	TemplateID        int64          `json:"templateId"`
	QuarkAccountID    int64          `json:"quarkAccountId"`
	TransferJobID     int64          `json:"transferJobId"`
	TransferNodeID    int64          `json:"transferNodeId"`
	ManualComplete    bool           `json:"manualComplete"`
	ReopenPending     bool           `json:"reopenPending"`
	MaxUpdateDays     int            `json:"maxUpdateDays"`
	LastNewAt         int64          `json:"lastNewAt"`
	LinkInvalid       bool           `json:"linkInvalid"`
	LinkInvalidReason string         `json:"linkInvalidReason,omitempty"`
	LinkInvalidAt     int64          `json:"linkInvalidAt,omitempty"`
	LastCheckAt       int64          `json:"lastCheckAt"`
	LastStatus        string         `json:"lastStatus"`
	LastMessage       string         `json:"lastMessage"`
	ArchivedAt        int64          `json:"archivedAt,omitempty"`
	Reorg             ReorgConfig    `json:"reorg,omitempty"`
	CreatedAt         time.Time      `json:"createdAt"`
	UpdatedAt         time.Time      `json:"updatedAt"`
}

// ShareSaved records one file saved from a share.
type ShareSaved struct {
	TaskID    int64
	SrcFID    string
	SrcPath   string
	DstPath   string
	FileName  string
	SavedName string
	Size      int64
	Season    int
	Episode   int
	SavedAt   int64
}

// ShareTasks returns all share tasks ordered by id.
func (s *Store) ShareTasks() ([]ShareTask, error) {
	rows, err := s.db.Query(`SELECT id, name, share_url, passcode, save_path, extensions, interval_minutes,
		trigger_mode, cron, ignore_extension, ignore_year, enabled, rename_pattern, rename_template, selected_items,
		tmdb_id, tmdb_media_type, tmdb_title, tmdb_original_title, tmdb_year, tmdb_poster_path,
		tmdb_season, tmdb_total_episodes, tmdb_seasons, tmdb_refreshed_at, template_id, quark_account_id, transfer_job_id, transfer_node_id, manual_complete, reopen_pending,
		max_update_days, last_new_at, link_invalid, link_invalid_reason, link_invalid_at,
		last_check_at, last_status, last_message, created_at, updated_at, archived_at, reorg_json
		FROM share_tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ShareTask, 0, 8)
	for rows.Next() {
		var t ShareTask
		var enabled, ignoreExt, ignoreYear, manual, reopen, invalid int
		var selRaw, seasonsRaw, reorgRaw string
		var created, updated, archived int64
		if err := rows.Scan(&t.ID, &t.Name, &t.ShareURL, &t.Passcode, &t.SavePath, &t.Extensions, &t.IntervalMinutes,
			&t.TriggerMode, &t.Cron, &ignoreExt, &ignoreYear, &enabled, &t.RenamePattern, &t.RenameTemplate, &selRaw,
			&t.TmdbID, &t.TmdbMediaType, &t.TmdbTitle, &t.TmdbOriginalTitle, &t.TmdbYear, &t.TmdbPosterPath,
			&t.TmdbSeason, &t.TmdbTotalEpisodes, &seasonsRaw, &t.TmdbRefreshedAt, &t.TemplateID, &t.QuarkAccountID, &t.TransferJobID, &t.TransferNodeID, &manual, &reopen,
			&t.MaxUpdateDays, &t.LastNewAt, &invalid, &t.LinkInvalidReason, &t.LinkInvalidAt,
			&t.LastCheckAt, &t.LastStatus, &t.LastMessage, &created, &updated, &archived, &reorgRaw); err != nil {
			return nil, err
		}
		if t.TriggerMode == "" {
			t.TriggerMode = "interval"
		}
		t.IgnoreExtension = ignoreExt == 1
		t.IgnoreYear = ignoreYear == 1
		t.Enabled = enabled == 1
		t.ManualComplete = manual == 1
		t.ReopenPending = reopen == 1
		t.LinkInvalid = invalid == 1
		if t.MaxUpdateDays < 1 {
			t.MaxUpdateDays = 7
		}
		if selRaw != "" {
			_ = json.Unmarshal([]byte(selRaw), &t.SelectedItems)
		}
		if seasonsRaw != "" {
			_ = json.Unmarshal([]byte(seasonsRaw), &t.TmdbSeasons)
		}
		if strings.TrimSpace(reorgRaw) != "" {
			_ = json.Unmarshal([]byte(reorgRaw), &t.Reorg)
		}
		t.CreatedAt = time.Unix(created, 0)
		t.UpdatedAt = time.Unix(updated, 0)
		t.ArchivedAt = archived
		out = append(out, t)
	}
	return out, rows.Err()
}

// ShareTask returns one share task.
func (s *Store) ShareTask(id int64) (*ShareTask, error) {
	tasks, err := s.ShareTasks()
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		if tasks[i].ID == id {
			return &tasks[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// SaveShareTask inserts or updates a share task (config + metadata snapshot).
func (s *Store) SaveShareTask(t *ShareTask) (int64, error) {
	now := time.Now().Unix()
	enabled, ignoreExt, ignoreYear, manual, reopen := 0, 0, 0, 0, 0
	if t.Enabled {
		enabled = 1
	}
	if t.IgnoreExtension {
		ignoreExt = 1
	}
	if t.IgnoreYear {
		ignoreYear = 1
	}
	if t.ManualComplete {
		manual = 1
	}
	if t.ReopenPending {
		reopen = 1
	}
	if t.TriggerMode == "" {
		t.TriggerMode = "interval"
	}
	if t.IntervalMinutes < 1 {
		t.IntervalMinutes = 30
	}
	if t.MaxUpdateDays < 1 {
		t.MaxUpdateDays = 7
	}
	if t.MaxUpdateDays > 365 {
		t.MaxUpdateDays = 365
	}
	invalid := 0
	if t.LinkInvalid {
		invalid = 1
	}
	if t.LastNewAt == 0 && t.ID == 0 {
		t.LastNewAt = now
	}
	t.Cron = strings.TrimSpace(t.Cron)
	sel := ""
	if len(t.SelectedItems) > 0 {
		raw, err := json.Marshal(t.SelectedItems)
		if err != nil {
			return 0, err
		}
		sel = string(raw)
	}
	seasons := ""
	if len(t.TmdbSeasons) > 0 {
		if raw, err := json.Marshal(t.TmdbSeasons); err == nil {
			seasons = string(raw)
		}
	}
	reorgRaw := ""
	if t.Reorg.Enabled || len(t.Reorg.Rules) > 0 {
		if raw, err := json.Marshal(t.Reorg); err == nil {
			reorgRaw = string(raw)
		}
	}
	if t.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO share_tasks
			(name, share_url, passcode, save_path, extensions, interval_minutes, trigger_mode, cron, ignore_extension, ignore_year, enabled,
			 rename_pattern, rename_template, selected_items,
			 tmdb_id, tmdb_media_type, tmdb_title, tmdb_original_title, tmdb_year, tmdb_poster_path,
			 tmdb_season, tmdb_total_episodes, tmdb_seasons, tmdb_refreshed_at, template_id, quark_account_id, transfer_job_id, transfer_node_id, manual_complete, reopen_pending,
			 max_update_days, last_new_at, link_invalid, link_invalid_reason, link_invalid_at,
			 created_at, updated_at, reorg_json)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.Name, t.ShareURL, t.Passcode, t.SavePath, t.Extensions, t.IntervalMinutes, t.TriggerMode, t.Cron, ignoreExt, ignoreYear, enabled,
			t.RenamePattern, t.RenameTemplate, sel,
			t.TmdbID, t.TmdbMediaType, t.TmdbTitle, t.TmdbOriginalTitle, t.TmdbYear, t.TmdbPosterPath,
			t.TmdbSeason, t.TmdbTotalEpisodes, seasons, t.TmdbRefreshedAt, t.TemplateID, t.QuarkAccountID, t.TransferJobID, t.TransferNodeID, manual, reopen,
			t.MaxUpdateDays, t.LastNewAt, invalid, t.LinkInvalidReason, t.LinkInvalidAt,
			now, now, reorgRaw)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET name=?, share_url=?, passcode=?, save_path=?, extensions=?,
		interval_minutes=?, trigger_mode=?, cron=?, ignore_extension=?, ignore_year=?, enabled=?, rename_pattern=?, rename_template=?, selected_items=?,
		tmdb_id=?, tmdb_media_type=?, tmdb_title=?, tmdb_original_title=?, tmdb_year=?, tmdb_poster_path=?,
		tmdb_season=?, tmdb_total_episodes=?, tmdb_seasons=?, tmdb_refreshed_at=?, template_id=?, quark_account_id=?, transfer_job_id=?, transfer_node_id=?, manual_complete=?, reopen_pending=?,
		max_update_days=?, last_new_at=?, link_invalid=?, link_invalid_reason=?, link_invalid_at=?, reorg_json=?, updated_at=? WHERE id=?`,
		t.Name, t.ShareURL, t.Passcode, t.SavePath, t.Extensions, t.IntervalMinutes, t.TriggerMode, t.Cron, ignoreExt, ignoreYear, enabled,
		t.RenamePattern, t.RenameTemplate, sel,
		t.TmdbID, t.TmdbMediaType, t.TmdbTitle, t.TmdbOriginalTitle, t.TmdbYear, t.TmdbPosterPath,
		t.TmdbSeason, t.TmdbTotalEpisodes, seasons, t.TmdbRefreshedAt, t.TemplateID, t.QuarkAccountID, t.TransferJobID, t.TransferNodeID, manual, reopen,
		t.MaxUpdateDays, t.LastNewAt, invalid, t.LinkInvalidReason, t.LinkInvalidAt, reorgRaw, now, t.ID)
	return t.ID, err
}

// DeleteShareTask deletes only the share task configuration. Saved-file
// records and cleanup logs are retained for auditing/recovery.
func (s *Store) DeleteShareTask(id int64) error {
	_, err := s.db.Exec(`DELETE FROM share_tasks WHERE id=?`, id)
	return err
}

// ArchiveShareTask hides a gate-cleaned follow task from the active list while
// keeping its configuration, snapshots and cleanup logs for the archive view.
func (s *Store) ArchiveShareTask(id int64) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`UPDATE share_tasks SET archived_at=?, enabled=0, updated_at=? WHERE id=? AND archived_at=0`, now, now, id)
	return err
}

// SetShareTaskResult records the outcome of a check run.
func (s *Store) SetShareTaskResult(id int64, status, message string, checkAt int64) error {
	if checkAt == 0 {
		checkAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET last_check_at=?, last_status=?, last_message=?, updated_at=? WHERE id=?`,
		checkAt, status, message, checkAt, id)
	return err
}

// SetShareTaskTransientMessage records a transient check failure without
// overwriting the last known-good status.
func (s *Store) SetShareTaskTransientMessage(id int64, message string, checkAt int64) error {
	if checkAt == 0 {
		checkAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET last_check_at=?, last_message=?, updated_at=? WHERE id=?`,
		checkAt, message, checkAt, id)
	return err
}

// SetShareTaskManualComplete updates the manual-complete flag.
func (s *Store) SetShareTaskManualComplete(id int64, complete bool) error {
	v := 0
	if complete {
		v = 1
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET manual_complete=?, updated_at=? WHERE id=?`, v, time.Now().Unix(), id)
	return err
}

// UpdateShareTaskTMDB refreshes the cached TMDB snapshot.
func (s *Store) UpdateShareTaskTMDB(id int64, title, original string, year int, poster string, season, total int) error {
	_, err := s.db.Exec(`UPDATE share_tasks SET tmdb_title=?, tmdb_original_title=?, tmdb_year=?, tmdb_poster_path=?,
		tmdb_season=?, tmdb_total_episodes=?, tmdb_refreshed_at=?, updated_at=? WHERE id=?`,
		title, original, year, poster, season, total, time.Now().Unix(), time.Now().Unix(), id)
	return err
}

// ShareSavedCount returns how many files of a task were saved so far.
func (s *Store) ShareSavedCount(taskID int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM share_saved WHERE task_id=?`, taskID).Scan(&n)
	return n, err
}

// ShareSavedList returns all saved records of a task.
func (s *Store) ShareSavedList(taskID int64) ([]ShareSaved, error) {
	rows, err := s.db.Query(`SELECT task_id, src_fid, src_path, dst_path, file_name, saved_name, size, season, episode, saved_at
		FROM share_saved WHERE task_id=? ORDER BY saved_at, src_fid`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ShareSaved, 0, 16)
	for rows.Next() {
		var r ShareSaved
		if err := rows.Scan(&r.TaskID, &r.SrcFID, &r.SrcPath, &r.DstPath, &r.FileName, &r.SavedName, &r.Size, &r.Season, &r.Episode, &r.SavedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ShareSavedExists reports whether a share file fid was already saved.
func (s *Store) ShareSavedExists(taskID int64, srcFID string) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM share_saved WHERE task_id=? AND src_fid=?`, taskID, srcFID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// AddShareSaved records a saved file (idempotent on task+src_fid).
func (s *Store) AddShareSaved(rec ShareSaved) error {
	if rec.SavedAt == 0 {
		rec.SavedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`INSERT INTO share_saved(task_id, src_fid, src_path, dst_path, file_name, saved_name, size, season, episode, saved_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_id, src_fid) DO UPDATE SET
			src_path=excluded.src_path, dst_path=excluded.dst_path, file_name=excluded.file_name,
			saved_name=excluded.saved_name, size=excluded.size, season=excluded.season, episode=excluded.episode, saved_at=excluded.saved_at`,
		rec.TaskID, rec.SrcFID, rec.SrcPath, rec.DstPath, rec.FileName, rec.SavedName, rec.Size, rec.Season, rec.Episode, rec.SavedAt)
	return err
}

// ClearShareSaved forgets a task's saved-file records.
func (s *Store) ClearShareSaved(taskID int64) error {
	_, err := s.db.Exec(`DELETE FROM share_saved WHERE task_id=?`, taskID)
	return err
}

// SetShareTaskLinkInvalid records or clears link-invalid state.
func (s *Store) SetShareTaskLinkInvalid(id int64, invalid bool, reason string, at int64) error {
	v := 0
	if invalid {
		v = 1
	}
	if invalid && at == 0 {
		at = time.Now().Unix()
	}
	if !invalid {
		reason = ""
		at = 0
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET link_invalid=?, link_invalid_reason=?, link_invalid_at=?, updated_at=? WHERE id=?`,
		v, reason, at, time.Now().Unix(), id)
	return err
}

// SetShareTaskLastNewAt records when new files/episodes were last saved.
func (s *Store) SetShareTaskLastNewAt(id int64, at int64) error {
	if at == 0 {
		at = time.Now().Unix()
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET last_new_at=?, updated_at=? WHERE id=?`, at, time.Now().Unix(), id)
	return err
}

// SetShareTaskReopenPending updates the awaiting-new-episode flag.
func (s *Store) SetShareTaskReopenPending(id int64, pending bool) error {
	v := 0
	if pending {
		v = 1
	}
	_, err := s.db.Exec(`UPDATE share_tasks SET reopen_pending=?, updated_at=? WHERE id=?`, v, time.Now().Unix(), id)
	return err
}

// ResetShareTaskState clears manual-complete/reopen-pending flags together with saved progress.
func (s *Store) ResetShareTaskState(id int64) error {
	_, err := s.db.Exec(`UPDATE share_tasks SET manual_complete=0, reopen_pending=0, updated_at=? WHERE id=?`, time.Now().Unix(), id)
	return err
}

// DeleteShareSavedRecords removes specific saved-file records (used when
// their target files were manually deleted from Quark).
func (s *Store) DeleteShareSavedRecords(taskID int64, srcFIDs []string) error {
	if len(srcFIDs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, fid := range srcFIDs {
		if _, err := tx.Exec(`DELETE FROM share_saved WHERE task_id=? AND src_fid=?`, taskID, fid); err != nil {
			return err
		}
	}
	return tx.Commit()
}
