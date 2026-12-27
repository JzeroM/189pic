package share

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func normalizeTargetPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	return "/" + strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(p, "/")), "/")
}

// reconcileTargetSaved folds videos that already exist under the task's save
// directory into share_saved. Older tasks (or files saved before records were
// kept) would otherwise skip those files during a check without ever counting
// them in follow progress. It is best-effort: transient listing failures keep
// the existing records untouched.
func (m *Manager) reconcileTargetSaved(ctx context.Context, t *store.ShareTask, q *quark.Client) {
	if t == nil || q == nil || strings.TrimSpace(t.SavePath) == "" {
		return
	}
	rootFID, err := q.ResolvePath(ctx, t.SavePath)
	if err != nil {
		return
	}
	saved, err := m.st.ShareSavedList(t.ID)
	if err != nil {
		return
	}
	byPath := make(map[string]store.ShareSaved, len(saved))
	for _, r := range saved {
		byPath[normalizeTargetPath(r.DstPath)] = r
	}
	now := time.Now().Unix()
	visited := map[string]bool{rootFID: true}
	var walk func(fid, relDir string, depth int)
	walk = func(fid, relDir string, depth int) {
		if depth > 8 {
			return
		}
		entries, lerr := q.List(ctx, fid)
		if lerr != nil {
			m.logs.Warn(0, "追更任务「%s」对账目标目录失败 %s: %v", t.Name, relDir, lerr)
			return
		}
		for _, en := range entries {
			if en.IsDir {
				if visited[en.FID] {
					continue
				}
				visited[en.FID] = true
				walk(en.FID, path.Join(relDir, en.Name), depth+1)
				continue
			}
			if strings.HasSuffix(strings.ToLower(en.Name), ".cas") || !matchExtensions(en.Name, t.Extensions) {
				continue
			}
			relPath := path.Join(relDir, en.Name)
			dstPath := normalizeTargetPath(path.Join(t.SavePath, relPath))
			info := media.Recognize(en.Name, relPath, "", t.Name)
			if rec, ok := byPath[dstPath]; ok {
				// Backfill season/episode for older records when the target
				// filename carries clearer metadata.
				changed := false
				if info.Season > 0 && rec.Season == 0 {
					rec.Season = info.Season
					changed = true
				}
				if info.Episode > 0 && rec.Episode == 0 {
					rec.Episode = info.Episode
					changed = true
				}
				if changed {
					_ = m.st.AddShareSaved(rec)
					byPath[dstPath] = rec
				}
				continue
			}
			// After an explicit reset, do not immediately pull old target
			// files back into progress; only newer files count again.
			if t.ProgressResetAt > 0 {
				if en.Modified.IsZero() || en.Modified.Unix() <= t.ProgressResetAt {
					continue
				}
			}
			savedAt := now
			if !en.Modified.IsZero() && en.Modified.Unix() > 0 {
				savedAt = en.Modified.Unix()
			}
			rec := store.ShareSaved{
				TaskID:    t.ID,
				SrcFID:    "target:" + strings.TrimPrefix(relPath, "/"),
				SrcPath:   dstPath,
				DstPath:   dstPath,
				FileName:  en.Name,
				SavedName: en.Name,
				Size:      en.Size,
				Season:    info.Season,
				Episode:   info.Episode,
				SavedAt:   savedAt,
			}
			if aerr := m.st.AddShareSaved(rec); aerr == nil {
				byPath[dstPath] = rec
			}
		}
	}
	walk(rootFID, "", 0)
}
