package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// SourceCleanupTask tracks one gate-controlled Quark source cleanup target
// (one share task + node + job + season directory).
type SourceCleanupTask struct {
	ID               int64  `json:"id"`
	ShareTaskID      int64  `json:"shareTaskId"`
	NodeID           int64  `json:"nodeId"`
	JobID            int64  `json:"jobId"`
	JobName          string `json:"jobName"`
	Season           int    `json:"season"`
	SourcePath       string `json:"sourcePath"`
	ExpectedEpisodes int    `json:"expectedEpisodes"`
	Force            bool   `json:"force"`
	Status           string `json:"status"`
	DeletedFiles     int    `json:"deletedFiles"`
	DeletedDirs      int    `json:"deletedDirs"`
	Error            string `json:"error,omitempty"`
	Attempts         int    `json:"attempts"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt"`
}

func scanCleanupTasks(rows *sql.Rows) ([]SourceCleanupTask, error) {
	var out []SourceCleanupTask
	for rows.Next() {
		var t SourceCleanupTask
		var force int
		if err := rows.Scan(&t.ID, &t.ShareTaskID, &t.NodeID, &t.JobID, &t.JobName, &t.Season, &t.SourcePath,
			&t.ExpectedEpisodes, &force, &t.Status, &t.DeletedFiles, &t.DeletedDirs, &t.Error, &t.Attempts,
			&t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.Force = force == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// EnsureSourceCleanupTask creates a cleanup task if missing. When reset is
// true (manual force cleanup) or the previous task was cancelled, it resets
// the task to pending.
func (s *Store) EnsureSourceCleanupTask(t *SourceCleanupTask, reset bool) (int64, error) {
	now := time.Now().Unix()
	force := 0
	if t.Force {
		force = 1
	}
	if t.Status == "" {
		t.Status = "pending"
	}
	row := s.db.QueryRow(`SELECT id, status FROM source_cleanup_tasks
		WHERE share_task_id=? AND node_id=? AND job_id=? AND season=? AND source_path=?`,
		t.ShareTaskID, t.NodeID, t.JobID, t.Season, t.SourcePath)
	var id int64
	var status string
	err := row.Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		res, ierr := s.db.Exec(`INSERT INTO source_cleanup_tasks
			(share_task_id, node_id, job_id, job_name, season, source_path, expected_episodes, force, status, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			t.ShareTaskID, t.NodeID, t.JobID, t.JobName, t.Season, t.SourcePath, t.ExpectedEpisodes, force, t.Status, now, now)
		if ierr != nil {
			return 0, ierr
		}
		return res.LastInsertId()
	}
	if err != nil {
		return 0, err
	}
	if reset || status == "cancelled" {
		_, uerr := s.db.Exec(`UPDATE source_cleanup_tasks SET job_name=?, expected_episodes=?, force=?, status='pending',
			deleted_files=0, deleted_dirs=0, error='', updated_at=? WHERE id=?`,
			t.JobName, t.ExpectedEpisodes, force, now, id)
		if uerr != nil {
			return 0, uerr
		}
	}
	return id, nil
}

// SourceCleanupTasksForShare lists cleanup tasks of one share task.
func (s *Store) SourceCleanupTasksForShare(shareID int64) ([]SourceCleanupTask, error) {
	rows, err := s.db.Query(`SELECT id, share_task_id, node_id, job_id, job_name, season, source_path,
		expected_episodes, force, status, deleted_files, deleted_dirs, error, attempts, created_at, updated_at
		FROM source_cleanup_tasks WHERE share_task_id=? ORDER BY id`, shareID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCleanupTasks(rows)
}

// SourceCleanupTask returns one task by id.
func (s *Store) SourceCleanupTask(id int64) (*SourceCleanupTask, error) {
	rows, err := s.db.Query(`SELECT id, share_task_id, node_id, job_id, job_name, season, source_path,
		expected_episodes, force, status, deleted_files, deleted_dirs, error, attempts, created_at, updated_at
		FROM source_cleanup_tasks WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanCleanupTasks(rows)
	if err != nil || len(list) == 0 {
		if err == nil {
			err = sql.ErrNoRows
		}
		return nil, err
	}
	return &list[0], nil
}

// SourceCleanupTasksRetryable returns tasks that the background worker may
// try again: pending, blocked or failed (cancelled/success/running excluded).
func (s *Store) SourceCleanupTasksRetryable() ([]SourceCleanupTask, error) {
	rows, err := s.db.Query(`SELECT id, share_task_id, node_id, job_id, job_name, season, source_path,
		expected_episodes, force, status, deleted_files, deleted_dirs, error, attempts, created_at, updated_at
		FROM source_cleanup_tasks WHERE status IN ('pending','blocked','failed') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCleanupTasks(rows)
}

// SourceCleanupTasksAll lists all cleanup tasks (background reconciliation).
func (s *Store) SourceCleanupTasksAll() ([]SourceCleanupTask, error) {
	rows, err := s.db.Query(`SELECT id, share_task_id, node_id, job_id, job_name, season, source_path,
		expected_episodes, force, status, deleted_files, deleted_dirs, error, attempts, created_at, updated_at
		FROM source_cleanup_tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCleanupTasks(rows)
}

// UpdateSourceCleanupTaskResult records one execution result.
func (s *Store) UpdateSourceCleanupTaskResult(id int64, status string, deletedFiles, deletedDirs int, errMsg string, attempts int) error {
	_, err := s.db.Exec(`UPDATE source_cleanup_tasks SET status=?, deleted_files=?, deleted_dirs=?, error=?, attempts=?, updated_at=? WHERE id=?`,
		status, deletedFiles, deletedDirs, errMsg, attempts, time.Now().Unix(), id)
	return err
}

// MarkSourceCleanupTaskRunning marks a task as currently executing.
func (s *Store) MarkSourceCleanupTaskRunning(id int64) error {
	_, err := s.db.Exec(`UPDATE source_cleanup_tasks SET status='running', error='', updated_at=? WHERE id=?`, time.Now().Unix(), id)
	return err
}

// CancelSourceCleanupTasks cancels all not-yet-started cleanup tasks of a
// share task (pending/blocked/failed). Executed tasks are preserved.
func (s *Store) CancelSourceCleanupTasks(shareID int64) error {
	_, err := s.db.Exec(`UPDATE source_cleanup_tasks SET status='cancelled', updated_at=?
		WHERE share_task_id=? AND status IN ('pending','blocked','failed')`, time.Now().Unix(), shareID)
	return err
}

// CancelPendingSourceCleanupsForShare cancels every pending/blocked/failed task
// for a share task.
func (s *Store) CancelPendingSourceCleanupsForShare(shareID int64) error {
	return s.CancelSourceCleanupTasks(shareID)
}

// RecoverStaleSourceCleanupTasks resets interrupted running cleanup tasks back
// to pending so the cleanup loop can retry them. staleBefore <= 0 resets all
// running tasks (used on process startup).
func (s *Store) RecoverStaleSourceCleanupTasks(staleBefore int64, reason string) (int64, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "上次清理中断，已自动恢复重试"
	}
	now := time.Now().Unix()
	var res sql.Result
	var err error
	if staleBefore <= 0 {
		res, err = s.db.Exec(`UPDATE source_cleanup_tasks SET status='pending', error=?, updated_at=? WHERE status='running'`, reason, now)
	} else {
		res, err = s.db.Exec(`UPDATE source_cleanup_tasks SET status='pending', error=?, updated_at=? WHERE status='running' AND updated_at<=?`, reason, now, staleBefore)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
