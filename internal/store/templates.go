package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/JzeroM/189pic/internal/rename"
)

// RenameTemplate is a template-community entry (built-in or custom).
type RenameTemplate struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	MediaType   string    `json:"mediaType"`
	Pattern     string    `json:"pattern"`
	Template    string    `json:"template"`
	Builtin     bool      `json:"builtin"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RenameTemplates returns all templates (built-ins first).
func (s *Store) RenameTemplates() ([]RenameTemplate, error) {
	rows, err := s.db.Query(`SELECT id, name, description, media_type, pattern, template, builtin, enabled, created_at, updated_at
		FROM rename_templates ORDER BY builtin DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RenameTemplate, 0, 8)
	for rows.Next() {
		var t RenameTemplate
		var builtin, enabled int
		var created, updated int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.MediaType, &t.Pattern, &t.Template, &builtin, &enabled, &created, &updated); err != nil {
			return nil, err
		}
		t.Builtin = builtin == 1
		t.Enabled = enabled == 1
		t.CreatedAt = time.Unix(created, 0)
		t.UpdatedAt = time.Unix(updated, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RenameTemplate returns one template.
func (s *Store) RenameTemplate(id int64) (*RenameTemplate, error) {
	list, err := s.RenameTemplates()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// SaveRenameTemplate inserts or updates a custom template. New templates are
// unchecked by default; edits preserve the existing enabled toggle.
func (s *Store) SaveRenameTemplate(t *RenameTemplate) (int64, error) {
	now := time.Now().Unix()
	if t.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO rename_templates(name, description, media_type, pattern, template, builtin, enabled, created_at, updated_at)
			VALUES(?,?,?,?,?,0,0,?,?)`,
			t.Name, t.Description, t.MediaType, t.Pattern, t.Template, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	res, err := s.db.Exec(`UPDATE rename_templates SET name=?, description=?, media_type=?, pattern=?, template=?, updated_at=?
		WHERE id=? AND builtin=0`, t.Name, t.Description, t.MediaType, t.Pattern, t.Template, now, t.ID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, errors.New("模板不存在或为内置模板（不可修改）")
	}
	return t.ID, nil
}

// SetRenameTemplateEnabled toggles whether a template is selectable for new
// tasks. Built-in and custom templates can both be toggled.
func (s *Store) SetRenameTemplateEnabled(id int64, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	res, err := s.db.Exec(`UPDATE rename_templates SET enabled=?, updated_at=? WHERE id=?`, v, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("模板不存在")
	}
	return nil
}

// DeleteRenameTemplate removes a custom template and clears task references.
func (s *Store) DeleteRenameTemplate(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var builtin int
	err = tx.QueryRow(`SELECT builtin FROM rename_templates WHERE id=?`, id).Scan(&builtin)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("模板不存在")
	}
	if err != nil {
		return err
	}
	if builtin == 1 {
		return errors.New("内置模板不可删除，可复制后修改")
	}
	if _, err := tx.Exec(`UPDATE share_tasks SET template_id=0 WHERE template_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM rename_templates WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RenameTemplateTaskCount counts tasks referencing a template.
func (s *Store) RenameTemplateTaskCount(id int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM share_tasks WHERE template_id=?`, id).Scan(&n)
	return n, err
}

// EnsureBuiltinTemplates seeds built-in template community entries. It is
// idempotent by name so existing databases receive newly added built-ins
// without overwriting custom templates or duplicating old ones.
func (s *Store) EnsureBuiltinTemplates() error {
	defaults := []RenameTemplate{
		{Name: "电视剧标准名", Description: "剧名.SxxExx.年份.扩展名；只输出首集。示例：怪奇物语.S01E08.2016.mkv", MediaType: "tv",
			Template: `{title}.S{season:02}E{episode:02}{if:year}.{year}{/if}.{ext}`},
		{Name: "电影标准名", Description: "片名.年份.Part.扩展名。示例：流浪地球2.2023.part02.mkv", MediaType: "movie",
			Template: `{title}{if:year}.{year}{/if}{if:part}.part{part:02}{/if}.{ext}`},
		{Name: "综艺标准名", Description: "节目名.日期.Exx.扩展名。示例：奔跑吧.2024-01-05.E01.mp4", MediaType: "variety",
			Template: `{title}.{date}{if:episode}.E{episode:02}{/if}.{ext}`},
		{Name: "动漫标准名", Description: "番名.SxxExx.年份.扩展名。示例：某番.S01E08.2024.mkv", MediaType: "anime",
			Template: `{title}.S{season:02}E{episode:02}{if:year}.{year}{/if}.{ext}`},
		{Name: "电影归档（TMDB+规格）", Description: "文件名带 TMDB ID、平台/版本/画质/编码/音频/发布组；可选 TMDB，不创建目录。示例：沙丘.2021.{tmdb=438631}.HMAX.2160p.X265.DDP5.1.Atmos.GROUP.mkv", MediaType: "movie",
			Template: `{title}{if:year}.{year}{/if}{if:tmdbid}.{tmdb={tmdbid}}{/if}{if:platform}.{platform}{/if}{if:edition}.{edition}{/if}{if:video_format}.{video_format}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:audio_tag}.{audio_tag}{/if}{if:customization}.{customization}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
		{Name: "电影标准规格", Description: "不创建目录，文件名带画质/平台/片源/编码/HDR/音频/发布组。示例：沙丘.2021.2160p.HMAX.WEB-DL.X265.HDR10+.DDP5.1.Atmos.GROUP.mkv", MediaType: "movie",
			Template: `{title}{if:year}.{year}{/if}{if:video_format}.{video_format}{/if}{if:platform}.{platform}{/if}{if:source}.{source}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:hdr}.{hdr}{/if}{if:audio_tag}.{audio_tag}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
		{Name: "剧集归档（TMDB+规格）", Description: "文件名带 TMDB ID、季集、平台/版本/画质/编码/音频/发布组；可选 TMDB，不创建目录。示例：怪奇物语.2016.{tmdb=66732}.S01E08.HMAX.1080p.X265.DDP5.1.Atmos.mkv", MediaType: "tv",
			Template: `{title}{if:year}.{year}{/if}{if:tmdbid}.{tmdb={tmdbid}}{/if}.S{season:02}E{episode:02}{if:platform}.{platform}{/if}{if:edition}.{edition}{/if}{if:video_format}.{video_format}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:audio_tag}.{audio_tag}{/if}{if:customization}.{customization}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
		{Name: "剧集标准规格", Description: "文件名带季集/画质/平台/片源/编码/HDR/音频/发布组，不创建目录。示例：怪奇物语.2016.S01E08.1080p.HMAX.WEB-DL.X265.DV.DDP5.1.Atmos.GROUP.mkv", MediaType: "tv",
			Template: `{title}{if:year}.{year}{/if}.S{season:02}E{episode:02}{if:video_format}.{video_format}{/if}{if:platform}.{platform}{/if}{if:source}.{source}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:hdr}.{hdr}{/if}{if:audio_tag}.{audio_tag}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
		{Name: "动漫归档", Description: "文件名带 TMDB ID、季集/平台/画质/编码/音频/发布组；可选 TMDB，不创建目录。示例：某番.2024.{tmdb=12345}.S01E08.1080p.HEVC.DDP5.1.Atmos.GROUP.mkv", MediaType: "anime",
			Template: `{title}{if:year}.{year}{/if}{if:tmdbid}.{tmdb={tmdbid}}{/if}.S{season:02}E{episode:02}{if:platform}.{platform}{/if}{if:video_format}.{video_format}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:audio_tag}.{audio_tag}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
		{Name: "综艺归档", Description: "文件名带日期/期数/平台/画质/音频/发布组，不创建目录。示例：奔跑吧.2024-01-05.E01.1080p.HMAX.DDP5.1.Atmos.GROUP.mp4", MediaType: "variety",
			Template: `{title}{if:date}.{date}{/if}{if:episode}.E{episode:02}{/if}{if:video_format}.{video_format}{/if}{if:platform}.{platform}{/if}{if:audio_tag}.{audio_tag}{/if}{if:release_group}.{release_group}{/if}{file_ext}`},
	}
	for _, t := range defaults {
		if err := (rename.Rule{Pattern: t.Pattern, Template: t.Template}).Validate(); err != nil {
			return fmt.Errorf("内置模板 %q 无效: %w", t.Name, err)
		}
	}
	existing := map[string]RenameTemplate{}
	rows, err := s.db.Query(`SELECT id, name, description, media_type, pattern, template, enabled FROM rename_templates WHERE builtin=1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var t RenameTemplate
		var enabled int
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.MediaType, &t.Pattern, &t.Template, &enabled); err != nil {
			rows.Close()
			return err
		}
		t.Enabled = enabled == 1
		existing[t.Name] = t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, t := range defaults {
		if old, ok := existing[t.Name]; ok {
			// Built-in templates cannot be edited by users; repair their content
			// from the current defaults while preserving the enabled toggle.
			if old.Description != t.Description || old.MediaType != t.MediaType || old.Pattern != t.Pattern || old.Template != t.Template {
				if _, err := s.db.Exec(`UPDATE rename_templates SET description=?, media_type=?, pattern=?, template=?, updated_at=? WHERE id=?`,
					t.Description, t.MediaType, t.Pattern, t.Template, now, old.ID); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := s.db.Exec(`INSERT INTO rename_templates(name, description, media_type, pattern, template, builtin, enabled, created_at, updated_at)
			VALUES(?,?,?,?,?,1,0,?,?)`, t.Name, t.Description, t.MediaType, t.Pattern, t.Template, now, now); err != nil {
			return err
		}
	}
	return nil
}

// FollowSnapshot is an immutable completed-follow archive snapshot.
type FollowSnapshot struct {
	ID             int64  `json:"id"`
	TaskID         int64  `json:"taskId"`
	TaskName       string `json:"taskName"`
	CompletedAt    int64  `json:"completedAt"`
	CompletionType string `json:"completionType"`
	SnapshotJSON   string `json:"snapshot"`
}

// AddFollowSnapshot stores a completion snapshot.
func (s *Store) AddFollowSnapshot(taskID int64, taskName, completionType, snapshotJSON string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO follow_snapshots(task_id, task_name, completed_at, completion_type, snapshot_json)
		VALUES(?,?,?,?,?)`, taskID, taskName, time.Now().Unix(), completionType, snapshotJSON)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FollowSnapshots lists archive snapshots newest first.
func (s *Store) FollowSnapshots() ([]FollowSnapshot, error) {
	rows, err := s.db.Query(`SELECT id, task_id, task_name, completed_at, completion_type, snapshot_json
		FROM follow_snapshots ORDER BY completed_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]FollowSnapshot, 0, 8)
	for rows.Next() {
		var f FollowSnapshot
		if err := rows.Scan(&f.ID, &f.TaskID, &f.TaskName, &f.CompletedAt, &f.CompletionType, &f.SnapshotJSON); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FollowSnapshot returns one snapshot.
func (s *Store) FollowSnapshot(id int64) (*FollowSnapshot, error) {
	var f FollowSnapshot
	err := s.db.QueryRow(`SELECT id, task_id, task_name, completed_at, completion_type, snapshot_json
		FROM follow_snapshots WHERE id=?`, id).Scan(&f.ID, &f.TaskID, &f.TaskName, &f.CompletedAt, &f.CompletionType, &f.SnapshotJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// DeleteFollowSnapshot removes one archive snapshot.
func (s *Store) DeleteFollowSnapshot(id int64) error {
	_, err := s.db.Exec(`DELETE FROM follow_snapshots WHERE id=?`, id)
	return err
}

// LatestFollowSnapshot returns the newest snapshot for a follow task.
func (s *Store) LatestFollowSnapshot(taskID int64) (*FollowSnapshot, error) {
	var f FollowSnapshot
	err := s.db.QueryRow(`SELECT id, task_id, task_name, completed_at, completion_type, snapshot_json
		FROM follow_snapshots WHERE task_id=? ORDER BY id DESC LIMIT 1`, taskID).Scan(
		&f.ID, &f.TaskID, &f.TaskName, &f.CompletedAt, &f.CompletionType, &f.SnapshotJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// UpdateFollowSnapshotJSON updates the snapshot payload in place (used to add
// final gate cleanup results to the task's existing archive snapshot).
func (s *Store) UpdateFollowSnapshotJSON(id int64, snapshotJSON string) error {
	_, err := s.db.Exec(`UPDATE follow_snapshots SET snapshot_json=? WHERE id=?`, snapshotJSON, id)
	return err
}
