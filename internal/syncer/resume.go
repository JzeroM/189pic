package syncer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// partialSource remembers everything needed to finish a download later.
type partialSource struct {
	JobID    int64  `json:"jobId"`
	FID      string `json:"fid"`
	ParentID string `json:"parentId"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MTimeMs  int64  `json:"mtimeMs"`
	RelDir   string `json:"relDir"`
	SrcPath  string `json:"srcPath"`
}

// resumeState tracks which byte ranges of a partially downloaded temp file
// are already complete, so a retry or a restarted process continues instead
// of downloading the whole file again.
//
// The state lives in a small JSON manifest next to the temp file. Ranges are
// stored explicitly: if the download part size changes between runs, ranges
// that no longer match a planned part are simply re-fetched.
type resumeState struct {
	mu     sync.Mutex
	path   string        // manifest file path
	Size   int64         `json:"size"`
	Done   [][2]int64    `json:"done"` // completed [start, end] inclusive ranges
	Source partialSource `json:"source"`
}

// resumeManifest returns the manifest path for a temp file.
func resumeManifest(tmpPath string) string { return tmpPath + ".parts.json" }

// loadResume reads the manifest for tmpPath. It returns nil when there is no
// usable state (missing manifest, size mismatch or unreadable file).
func loadResume(tmpPath string, size int64) *resumeState {
	if size <= 0 {
		return nil
	}
	st, err := os.Stat(tmpPath)
	if err != nil || st.Size() != size {
		return nil
	}
	raw, err := os.ReadFile(resumeManifest(tmpPath))
	if err != nil {
		return nil
	}
	var rs resumeState
	if err := json.Unmarshal(raw, &rs); err != nil {
		return nil
	}
	if rs.Size != size {
		return nil
	}
	rs.path = resumeManifest(tmpPath)
	return &rs
}

// newResume creates fresh state for a download, remembering the source file
// so the partial can be finished by a later run (续传).
func newResume(tmpPath string, size int64, source partialSource) *resumeState {
	rs := &resumeState{path: resumeManifest(tmpPath), Size: size, Source: source}
	_ = rs.mark(0, -1) // persist the manifest immediately (zero-length range)
	return rs
}

// covers reports whether [start, end] is fully contained in a completed range.
func (r *resumeState) covers(start, end int64) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.Done {
		if d[0] <= start && end <= d[1] {
			return true
		}
	}
	return false
}

// mark records [start, end] as complete and persists the manifest.
func (r *resumeState) mark(start, end int64) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if end >= start {
		r.Done = append(r.Done, [2]int64{start, end})
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(r.path, raw, 0o644)
}

// completedBytes sums the completed ranges (overlaps are possible but rare
// and only make the reported progress slightly conservative).
func (r *resumeState) completedBytes() int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for _, d := range r.Done {
		n += d[1] - d[0] + 1
	}
	return n
}

// removeResume deletes the manifest of a finished download.
func removeResume(tmpPath string) {
	_ = os.Remove(resumeManifest(tmpPath))
}

// discardPartial deletes both the temp file and its manifest, e.g. when the
// source file changed while a partial download was lying around.
func discardPartial(tmpPath string) {
	_ = os.Remove(tmpPath)
	removeResume(tmpPath)
}

// PartialSummary describes the resumable downloads of a job.
type PartialSummary struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// Partial is one resumable download of a job.
type Partial struct {
	TmpPath   string
	Source    partialSource
	DoneBytes int64
	Total     int64
}

// listPartials finds the resumable downloads of a job. Temp files are named
// "dl-j<jobID>-..." so they can be attributed, resumed and cleaned per job.
func (e *Engine) listPartials(jobID int64) []Partial {
	dir := e.tempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prefix := partialPrefix(jobID)
	var out []Partial
	for _, en := range entries {
		name := en.Name()
		if en.IsDir() || !strings.HasPrefix(name, prefix) || strings.HasSuffix(name, ".parts.json") {
			continue
		}
		tmpPath := filepath.Join(dir, name)
		raw, err := os.ReadFile(resumeManifest(tmpPath))
		if err != nil {
			continue
		}
		var rs resumeState
		if err := json.Unmarshal(raw, &rs); err != nil {
			continue
		}
		st, err := os.Stat(tmpPath)
		if err != nil || st.Size() != rs.Size {
			continue
		}
		out = append(out, Partial{
			TmpPath:   tmpPath,
			Source:    rs.Source,
			DoneBytes: rs.completedBytes(),
			Total:     rs.Size,
		})
	}
	return out
}

// PartialSummary returns how much resumable data a job has.
func (e *Engine) PartialSummary(jobID int64) PartialSummary {
	var sum PartialSummary
	for _, p := range e.listPartials(jobID) {
		sum.Files++
		sum.Bytes += p.DoneBytes
	}
	return sum
}

// DeletePartials removes every resumable download of a job (used when the
// job is deleted: after this the job can no longer be resumed).
func (e *Engine) DeletePartials(jobID int64) {
	dir := e.tempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := partialPrefix(jobID)
	for _, en := range entries {
		name := en.Name()
		if en.IsDir() || !strings.HasPrefix(name, prefix) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func partialPrefix(jobID int64) string {
	return fmt.Sprintf("dl-j%d-", jobID)
}
