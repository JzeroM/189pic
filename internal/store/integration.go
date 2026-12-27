package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ExternalProgress is a follow-progress report pushed by the standalone share
// module through /api/integration/v1/progress.
type ExternalProgress struct {
	ExternalID    string  `json:"externalId"`
	JobID         int64   `json:"jobId"`
	SourcePath    string  `json:"sourcePath"`
	Name          string  `json:"name"`
	TmdbID        int64   `json:"tmdbId"`
	MediaType     string  `json:"mediaType"`
	Season        int     `json:"season"`
	TotalEpisodes int     `json:"totalEpisodes"`
	SavedEpisodes int     `json:"savedEpisodes"`
	Status        string  `json:"status"` // following / complete / paused
	Percent       float64 `json:"percent"`
	UpdatedAt     int64   `json:"updatedAt"`
}

// UpsertExternalProgress stores a progress report.
func (s *Store) UpsertExternalProgress(p ExternalProgress) error {
	if p.UpdatedAt == 0 {
		p.UpdatedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`INSERT INTO external_progress
		(external_id, job_id, source_path, name, tmdb_id, media_type, season, total_episodes, saved_episodes, status, percent, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(external_id) DO UPDATE SET
			job_id=excluded.job_id, source_path=excluded.source_path, name=excluded.name,
			tmdb_id=excluded.tmdb_id, media_type=excluded.media_type, season=excluded.season,
			total_episodes=excluded.total_episodes, saved_episodes=excluded.saved_episodes,
			status=excluded.status, percent=excluded.percent, updated_at=excluded.updated_at`,
		p.ExternalID, p.JobID, p.SourcePath, p.Name, p.TmdbID, p.MediaType, p.Season,
		p.TotalEpisodes, p.SavedEpisodes, p.Status, p.Percent, p.UpdatedAt)
	return err
}

// DeleteExternalProgress removes one report and returns it (if it existed).
func (s *Store) DeleteExternalProgress(externalID string) (*ExternalProgress, error) {
	list, err := s.ExternalProgressList()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ExternalID == externalID {
			p := list[i]
			if _, err := s.db.Exec(`DELETE FROM external_progress WHERE external_id=?`, externalID); err != nil {
				return nil, err
			}
			return &p, nil
		}
	}
	return nil, nil
}

// ExternalProgressList returns all stored progress reports.
func (s *Store) ExternalProgressList() ([]ExternalProgress, error) {
	rows, err := s.db.Query(`SELECT external_id, job_id, source_path, name, tmdb_id, media_type, season,
		total_episodes, saved_episodes, status, percent, updated_at FROM external_progress ORDER BY updated_at DESC, external_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExternalProgress, 0, 8)
	for rows.Next() {
		var p ExternalProgress
		if err := rows.Scan(&p.ExternalID, &p.JobID, &p.SourcePath, &p.Name, &p.TmdbID, &p.MediaType, &p.Season,
			&p.TotalEpisodes, &p.SavedEpisodes, &p.Status, &p.Percent, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ExternalProgressForJob returns reports linked to one job.
func (s *Store) ExternalProgressForJob(jobID int64) ([]ExternalProgress, error) {
	all, err := s.ExternalProgressList()
	if err != nil {
		return nil, err
	}
	out := make([]ExternalProgress, 0, 2)
	for _, p := range all {
		if p.JobID == jobID {
			out = append(out, p)
		}
	}
	return out, nil
}

// IsDone reports whether a source file (same size+mtime) already completed CAS.
func (s *Store) IsDone(jobID int64, srcPath string, size, srcUpdated int64) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM done WHERE job_id=? AND src_path=? AND size=? AND src_updated=? LIMIT 1`,
		jobID, srcPath, size, srcUpdated).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// DoneUnder returns all completion records of a job under a directory prefix.
func (s *Store) DoneUnder(jobID int64, dirPath string) ([]Done, error) {
	prefix := "/" + strings.Trim(strings.TrimSpace(dirPath), "/")
	rows, err := s.db.Query(`SELECT src_path, target_path, size, src_updated, cas_name FROM done
		WHERE job_id=? AND src_path LIKE ? ORDER BY src_path`, jobID, prefix+"/%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Done, 0, 8)
	for rows.Next() {
		var d Done
		if err := rows.Scan(&d.SrcPath, &d.TargetPath, &d.Size, &d.SrcUpdated, &d.CASName); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountDoneUnder counts distinct CAS-completed source paths of a job under a
// directory prefix (used for gate progress after source files were cleaned).
func (s *Store) CountDoneUnder(jobID int64, dirPath string) (int, error) {
	prefix := "/" + strings.Trim(strings.TrimSpace(dirPath), "/")
	var n int
	err := s.db.QueryRow(`SELECT COUNT(DISTINCT src_path) FROM done WHERE job_id=? AND src_path LIKE ?`,
		jobID, prefix+"/%").Scan(&n)
	return n, err
}
