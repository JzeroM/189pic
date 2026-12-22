package syncer

import (
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/JzeroM/189pic/internal/store"
)

// dirLedger records, per run, every video found under the source root and
// whether its CAS has been generated. It is what the metadata gating and the
// bottom-up folder cleanup consult: a folder may only go once every video in
// it (and below) has a CAS, and a TV season's source files may only go once
// the season's final episode has one.
type dirLedger struct {
	mu sync.RWMutex
	// entries is keyed by the video's path relative to the source root
	// (e.g. "怪奇物语/Season01/怪奇物语.S01E01.mkv").
	entries map[string]ledgerEntry
	// videoExts are the extensions that count as videos ("mkv,mp4,…").
	videoExts string
	// completed marks files whose CAS existed at scan time.
	completed map[string]bool
}

type ledgerEntry struct {
	rel      string // path relative to the source root
	name     string
	size     int64
	parentID string
	hasCAS   bool
	// vanished marks a video whose Quark source was deleted externally while
	// this run was transferring it. It is resolved for cleanup purposes (it
	// must not hold a folder or season open) but has no CAS.
	vanished bool
	// season/episode parsed from the file name (episode 0 = not a series).
	season, episode int
}

func newDirLedger(videoExts string) *dirLedger {
	led := &dirLedger{
		entries:   map[string]ledgerEntry{},
		videoExts: videoExts,
		completed: map[string]bool{},
	}
	return led
}

// add registers a video found during the scan.
func (l *dirLedger) add(rel, name string, size int64, parentID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries[rel] = ledgerEntry{rel: rel, name: name, size: size, parentID: parentID}
}

// markCAS records that a video's CAS was generated (or already existed).
func (l *dirLedger) markCAS(rel string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[rel]
	if !ok {
		return
	}
	e.hasCAS = true
	l.entries[rel] = e
}

// markVanished records that a video disappeared from the Quark source while
// the run was in flight. Cleanup treats it as resolved (no CAS needed) so it
// never blocks source folder deletion.
func (l *dirLedger) markVanished(rel string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[rel]
	if !ok {
		return
	}
	e.vanished = true
	l.entries[rel] = e
}

// snapshot returns a copy of all entries.
func (l *dirLedger) snapshot() []ledgerEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]ledgerEntry, 0, len(l.entries))
	for _, e := range l.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out
}

// pendingIn returns videos under dir (rel prefix) that still have no CAS.
func (l *dirLedger) pendingIn(dirRel string) []ledgerEntry {
	prefix := ""
	if dirRel != "" {
		prefix = dirRel + "/"
	}
	var out []ledgerEntry
	for _, e := range l.snapshot() {
		if !strings.HasPrefix(e.rel, prefix) {
			continue
		}
		if !e.hasCAS {
			out = append(out, e)
		}
	}
	return out
}

// moviesDone reports whether a file looks like a plain movie (no episode
// number) and already has its CAS, so it may be deleted unconditionally.
func (l *dirLedger) movieDone(rel string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	e, ok := l.entries[rel]
	return ok && e.hasCAS && e.episode == 0
}

// dirName returns the directory path of a relative file path.
func dirOf(rel string) string {
	d := path.Dir(rel)
	if d == "." {
		return ""
	}
	return d
}

// ledgerFromScan builds the ledger from the files discovered by scan().
func ledgerFromScan(files []sourceFile, videoExts string, st *store.Store) *dirLedger {
	l := newDirLedger(videoExts)
	for _, f := range files {
		rel := path.Join(f.relDir, f.entry.Name)
		l.add(rel, f.entry.Name, f.entry.Size, f.parentID)
	}
	return l
}

// isVideoName reports whether name carries one of the configured video
// extensions.
func isVideoName(name, exts string) bool {
	return allowedExt(name, exts)
}
