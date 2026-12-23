package store

import (
	"database/sql"
	"errors"
	"time"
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
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RenameTemplates returns all templates (built-ins first).
func (s *Store) RenameTemplates() ([]RenameTemplate, error) {
	rows, err := s.db.Query(`SELECT id, name, description, media_type, pattern, template, builtin, created_at, updated_at
		FROM rename_templates ORDER BY builtin DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RenameTemplate, 0, 8)
	for rows.Next() {
		var t RenameTemplate
		var builtin int
		var created, updated int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.MediaType, &t.Pattern, &t.Template, &builtin, &created, &updated); err != nil {
			return nil, err
		}
		t.Builtin = builtin == 1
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

// SaveRenameTemplate inserts or updates a custom template.
func (s *Store) SaveRenameTemplate(t *RenameTemplate) (int64, error) {
	now := time.Now().Unix()
	if t.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO rename_templates(name, description, media_type, pattern, template, builtin, created_at, updated_at)
			VALUES(?,?,?,?,?,0,?,?)`,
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

// EnsureBuiltinTemplates seeds the built-in template community entries once.
func (s *Store) EnsureBuiltinTemplates() error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rename_templates WHERE builtin=1`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	defaults := []RenameTemplate{
		{Name: "电视剧标准名", Description: "剧名.SxxExx.年份.扩展名；多集自动合并", MediaType: "tv",
			Template: `{title}.S{season:02}E{episode:02}{if:episode_end}-E{episode_end:02}{/if}{if:year}.{year}{/if}.{ext}`},
		{Name: "电影标准名", Description: "片名.年份.扩展名", MediaType: "movie",
			Template: `{title}{if:year}.{year}{/if}{if:part}.part{part:02}{/if}.{ext}`},
		{Name: "综艺标准名", Description: "节目名.日期.Exx.扩展名", MediaType: "variety",
			Template: `{title}.{date}{if:episode}.E{episode:02}{/if}.{ext}`},
		{Name: "动漫标准名", Description: "番名.SxxExx.扩展名", MediaType: "anime",
			Template: `{title}.S{season:02}E{episode:02}{if:year}.{year}{/if}.{ext}`},
	}
	now := time.Now().Unix()
	for _, t := range defaults {
		if _, err := s.db.Exec(`INSERT INTO rename_templates(name, description, media_type, pattern, template, builtin, created_at, updated_at)
			VALUES(?,?,?,?,?,1,?,?)`, t.Name, t.Description, t.MediaType, t.Pattern, t.Template, now, now); err != nil {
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
