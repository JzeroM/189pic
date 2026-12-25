package store

import (
	"time"
)

// IgnoredFile records a per-job abandoned source file (path+size+mtime
// fingerprint) that future scans should skip until the source changes.
type IgnoredFile struct {
	JobID      int64  `json:"jobId"`
	SrcPath    string `json:"sourcePath"`
	SrcFID     string `json:"sourceFid,omitempty"`
	Size       int64  `json:"size"`
	SrcUpdated int64  `json:"srcUpdated"`
	Reason     string `json:"reason,omitempty"`
	CreatedAt  int64  `json:"createdAt"`
}

// AddIgnoredFile persists an abandoned file fingerprint for a job.
func (s *Store) AddIgnoredFile(f IgnoredFile) error {
	now := f.CreatedAt
	if now == 0 {
		now = time.Now().Unix()
	}
	_, err := s.db.Exec(`INSERT INTO ignored_files(job_id, src_path, src_fid, size, src_updated, reason, created_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(job_id, src_path) DO UPDATE SET
			src_fid=excluded.src_fid, size=excluded.size, src_updated=excluded.src_updated,
			reason=excluded.reason, created_at=excluded.created_at`,
		f.JobID, f.SrcPath, f.SrcFID, f.Size, f.SrcUpdated, f.Reason, now)
	return err
}

// IgnoredFiles returns abandoned file fingerprints for a job keyed by source path.
func (s *Store) IgnoredFiles(jobID int64) (map[string]IgnoredFile, error) {
	rows, err := s.db.Query(`SELECT job_id, src_path, src_fid, size, src_updated, reason, created_at
		FROM ignored_files WHERE job_id=?`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]IgnoredFile{}
	for rows.Next() {
		var f IgnoredFile
		if err := rows.Scan(&f.JobID, &f.SrcPath, &f.SrcFID, &f.Size, &f.SrcUpdated, &f.Reason, &f.CreatedAt); err != nil {
			return nil, err
		}
		out[f.SrcPath] = f
	}
	return out, rows.Err()
}

// ClearIgnoredFiles removes all abandoned-file records for a job.
func (s *Store) ClearIgnoredFiles(jobID int64) error {
	_, err := s.db.Exec(`DELETE FROM ignored_files WHERE job_id=?`, jobID)
	return err
}
