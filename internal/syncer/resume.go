package syncer

import (
	"encoding/json"
	"os"
	"sync"
)

// resumeState tracks which byte ranges of a partially downloaded temp file
// are already complete, so a retry or a restarted process continues instead
// of downloading the whole file again.
//
// The state lives in a small JSON manifest next to the temp file. Ranges are
// stored explicitly: if the download part size changes between runs, ranges
// that no longer match a planned part are simply re-fetched.
type resumeState struct {
	mu   sync.Mutex
	path string     // manifest file path
	Size int64      `json:"size"`
	Done [][2]int64 `json:"done"` // completed [start, end] inclusive ranges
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

// newResume creates fresh state for a download.
func newResume(tmpPath string, size int64) *resumeState {
	return &resumeState{path: resumeManifest(tmpPath), Size: size}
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
	r.Done = append(r.Done, [2]int64{start, end})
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
