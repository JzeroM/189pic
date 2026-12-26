package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// TransferSnapshot is an immutable transfer run snapshot. Snapshots live on
// the transfer node and survive task deletion.
type TransferSnapshot struct {
	ID           int64     `json:"id"`
	JobID        int64     `json:"jobId"`
	JobName      string    `json:"jobName"`
	Trigger      string    `json:"trigger"`
	Status       string    `json:"status"`
	StartedAt    int64     `json:"startedAt"`
	FinishedAt   int64     `json:"finishedAt"`
	Total        int       `json:"total"`
	OK           int       `json:"ok"`
	Skipped      int       `json:"skipped"`
	Failed       int       `json:"failed"`
	Bytes        int64     `json:"bytes"`
	Error        string    `json:"error,omitempty"`
	SnapshotJSON string    `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
}

// TransferSnapshotData is the full JSON payload stored inside a snapshot.
type TransferSnapshotData struct {
	Task  Job       `json:"task"`
	Run   Run       `json:"run"`
	Files []RunItem `json:"files"`
}

// SaveTransferSnapshot stores a snapshot row.
func (s *Store) SaveTransferSnapshot(snap *TransferSnapshot) (int64, error) {
	if snap == nil {
		return 0, errors.New("快照不能为空")
	}
	if snap.SnapshotJSON == "" {
		snap.SnapshotJSON = "{}"
	}
	if snap.CreatedAt.IsZero() {
		snap.CreatedAt = time.Now()
	}
	res, err := s.db.Exec(`INSERT INTO transfer_snapshots
		(job_id, job_name, trigger, status, started_at, finished_at, total, ok, skipped, failed, bytes, error, snapshot_json, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		snap.JobID, snap.JobName, snap.Trigger, snap.Status, snap.StartedAt, snap.FinishedAt,
		snap.Total, snap.OK, snap.Skipped, snap.Failed, snap.Bytes, snap.Error, snap.SnapshotJSON, snap.CreatedAt.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// TransferSnapshots returns snapshot summaries newest first.
func (s *Store) TransferSnapshots() ([]TransferSnapshot, error) {
	rows, err := s.db.Query(`SELECT id, job_id, job_name, trigger, status, started_at, finished_at,
		total, ok, skipped, failed, bytes, error, created_at FROM transfer_snapshots ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TransferSnapshot, 0, 32)
	for rows.Next() {
		var snap TransferSnapshot
		var created int64
		if err := rows.Scan(&snap.ID, &snap.JobID, &snap.JobName, &snap.Trigger, &snap.Status,
			&snap.StartedAt, &snap.FinishedAt, &snap.Total, &snap.OK, &snap.Skipped, &snap.Failed,
			&snap.Bytes, &snap.Error, &created); err != nil {
			return nil, err
		}
		snap.CreatedAt = time.Unix(created, 0)
		out = append(out, snap)
	}
	return out, rows.Err()
}

// TransferSnapshot returns one snapshot including its raw JSON payload.
func (s *Store) TransferSnapshot(id int64) (*TransferSnapshot, error) {
	var snap TransferSnapshot
	var created int64
	err := s.db.QueryRow(`SELECT id, job_id, job_name, trigger, status, started_at, finished_at,
		total, ok, skipped, failed, bytes, error, snapshot_json, created_at
		FROM transfer_snapshots WHERE id=?`, id).Scan(
		&snap.ID, &snap.JobID, &snap.JobName, &snap.Trigger, &snap.Status,
		&snap.StartedAt, &snap.FinishedAt, &snap.Total, &snap.OK, &snap.Skipped, &snap.Failed,
		&snap.Bytes, &snap.Error, &snap.SnapshotJSON, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	snap.CreatedAt = time.Unix(created, 0)
	return &snap, nil
}

// DeleteTransferSnapshot removes one snapshot only.
func (s *Store) DeleteTransferSnapshot(id int64) error {
	res, err := s.db.Exec(`DELETE FROM transfer_snapshots WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteTransferSnapshots removes multiple snapshots by id and returns the
// number of deleted rows. Missing ids are ignored.
func (s *Store) DeleteTransferSnapshots(ids []int64) (int64, error) {
	seen := make(map[int64]bool, len(ids))
	clean := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return 0, nil
	}
	var total int64
	const chunkSize = 400
	for start := 0; start < len(clean); start += chunkSize {
		end := start + chunkSize
		if end > len(clean) {
			end = len(clean)
		}
		chunk := clean[start:end]
		args := make([]any, len(chunk))
		marks := make([]string, len(chunk))
		for i, id := range chunk {
			args[i] = id
			marks[i] = "?"
		}
		res, err := s.db.Exec(`DELETE FROM transfer_snapshots WHERE id IN (`+strings.Join(marks, ",")+`)`, args...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}
