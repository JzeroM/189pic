package syncer

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/quark"
)

// srcDir is one source folder discovered under the job's source root (the root
// itself is never a candidate for deletion).
type srcDir struct {
	fid   string
	rel   string // "" for the root
	name  string
	depth int
}

// collectSourceDirs walks the source tree below rootID and returns every
// sub-directory with its depth (root excluded).
func (st *runState) collectSourceDirs(ctx context.Context, rootID string) ([]srcDir, error) {
	var out []srcDir
	var walk func(fid, rel string, depth int) error
	walk = func(fid, rel string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := st.q.List(ctx, fid)
		if err != nil {
			return err
		}
		for _, en := range entries {
			if !en.IsDir {
				continue
			}
			childRel := path.Join(rel, en.Name)
			out = append(out, srcDir{fid: en.FID, rel: childRel, name: en.Name, depth: depth + 1})
			if err := walk(en.FID, childRel, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(rootID, "", 0); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].depth != out[j].depth {
			return out[i].depth > out[j].depth // deepest first
		}
		return out[i].rel > out[j].rel
	})
	return out, nil
}

// videoBlocked reports whether a folder still holds a video that must be kept:
// any configured video file. residue counts other files (subtitles etc.) that
// would be removed together with the folder.
func videoBlocked(entries []quark.Entry, exts string) (blocked bool, residue int) {
	for _, en := range entries {
		if en.IsDir {
			continue
		}
		if en.Size > 0 && !isIgnorable(en.Name) && isVideoName(en.Name, exts) {
			return true, 0
		}
		residue++
	}
	return false, residue
}

// season holds the ledger entries of one TV season within one folder.
type season struct {
	title   string
	season  int
	year    int
	eps     map[int]bool // episodes that have a CAS
	missing map[int]bool // episodes whose source vanished (deleted externally)
	maxEp   int
	samples []string
}

// groupSeasons groups the given videos by (parsed title, season, year).
func groupSeasons(entries []ledgerEntry, sourcePath string) map[string]*season {
	out := map[string]*season{}
	for _, e := range entries {
		p := meta.ParsePath(sourcePath, e.rel)
		if p.Episode <= 0 {
			continue
		}
		key := strings.ToLower(p.Title) + "|" + itoaSmall(p.Season) + "|" + itoaSmall(p.Year)
		s := out[key]
		if s == nil {
			s = &season{title: p.Title, season: p.Season, year: p.Year, eps: map[int]bool{}, missing: map[int]bool{}}
			out[key] = s
		}
		if e.hasCAS {
			s.eps[p.Episode] = true
		}
		if e.vanished {
			s.missing[p.Episode] = true
		}
		if p.Episode > s.maxEp {
			s.maxEp = p.Episode
		}
		if len(s.samples) < 3 {
			s.samples = append(s.samples, e.name)
		}
	}
	return out
}

// seasonState describes whether a season is complete (safe to delete).
type seasonState struct {
	title    string
	season   int
	year     int
	total    int  // total episodes reported by metadata (0 = unknown)
	haveCAS  int  // episodes with a CAS
	maxEp    int  // highest episode number present
	complete bool // final episode present + CAS generated
	finalEp  int
	reason   string
}

// checkSeason decides whether a season may be deleted. When gating is off it
// is always complete. Metadata is consulted (TMDB first when configured,
// Douban fallback); a failed lookup or unknown episode total keeps the season
// (safe default).
func (e *Engine) checkSeason(ctx context.Context, s *season, gating bool) seasonState {
	st := seasonState{title: s.title, season: s.season, year: s.year, haveCAS: len(s.eps), maxEp: s.maxEp}
	if !gating {
		st.complete = true
		st.reason = "门控已关闭"
		return st
	}
	if e.metaID == nil {
		st.complete = true
		st.reason = "未配置元数据识别"
		return st
	}
	info, err := e.metaID.Identify(ctx, s.title, s.season, s.year)
	if err != nil {
		st.reason = fmt.Sprintf("识别失败（%v），保留", shortErr(err))
		return st
	}
	if info.Kind == meta.KindMovie {
		// A TV-looking file that metadata calls a movie: there is no season
		// to wait for, so it may be removed once its CAS exists.
		st.complete = true
		st.reason = fmt.Sprintf("%s 识别为电影", info.Title)
		return st
	}
	total := info.TotalEpisodes
	if total <= 0 {
		st.reason = fmt.Sprintf("%s S%02d：总集数未知，保留", info.Title, s.season)
		return st
	}
	st.total = total
	st.finalEp = total
	_, has := s.eps[total]
	// An episode whose Quark source was deleted externally is resolved for
	// cleanup: it neither has a CAS nor can it block deleting the season.
	if !has && s.missing[total] {
		has = true
	}
	st.complete = has
	if !st.complete {
		label := info.Title
		if s.year > 0 {
			label = fmt.Sprintf("%s (%d)", info.Title, s.year)
		}
		st.reason = fmt.Sprintf("%s S%02d：已 %d/%d 集，等待 E%02d", label, s.season, len(s.eps), total, total)
	}
	return st
}

// cleanupSourceDirs removes fully-processed source folders bottom-up and
// applies the metadata gate to TV seasons inside them. The source root itself
// is never deleted.
func (e *Engine) cleanupSourceDirs(ctx context.Context, st *runState, rootID string, led *dirLedger) {
	job := st.job
	exts := job.Exts
	if strings.TrimSpace(exts) == "" {
		exts = defaultVideoExts
	}
	includeRules := job.IncludeRules
	gating := job.DeleteSource
	if e.st != nil {
		gating = gating && e.st.Config().MetaGating
	}

	dirs, err := st.collectSourceDirs(ctx, rootID)
	if err != nil {
		e.logs.Warn(st.ar.RunID, "清理源文件夹：读取目录失败: %v", shortErr(err))
		return
	}
	if len(dirs) == 0 {
		return
	}

	// Folders already processed in this run: movies whose CAS just finished and
	// were deleted immediately, and folders created implicitly around files.
	// A folder that no longer exists on disk counts as empty.
	processed := map[string]bool{"": false}
	for _, le := range led.snapshot() {
		if le.hasCAS {
			processed[dirOf(le.rel)] = false
		}
	}
	for _, d := range dirs {
		if _, ok := processed[d.rel]; !ok {
			processed[d.rel] = false
		}
	}

	// Seasons that are not yet complete block their folder (and its parents).
	blocked := map[string]bool{}
	// Track which entries each dir holds so a blocked parent is propagated.
	for _, d := range dirs {
		if ctx.Err() != nil {
			return
		}
		entries, err := st.q.List(ctx, d.fid)
		if err != nil {
			// The folder disappeared (deleted, or removed with its parent):
			// nothing left to do for it.
			if processed[d.rel] || strings.Contains(err.Error(), "不存在") {
				continue
			}
			e.logs.Warn(st.ar.RunID, "清理源文件夹：%s 读取失败: %v", d.rel, shortErr(err))
			blocked[d.rel] = true
			continue
		}
		hasSub := false
		for _, en := range entries {
			if en.IsDir {
				hasSub = true
				child := path.Join(d.rel, en.Name)
				if blocked[child] || processed[child] {
					blocked[d.rel] = true
				}
			}
		}
		if blocked[d.rel] {
			continue
		}
		videos, residue := videoBlocked(entries, exts)
		if videos {
			// Wait for the videos' seasons (or the videos themselves).
			ledgerEntries := led.snapshot()
			var here []ledgerEntry
			prefix := d.rel + "/"
			ledgerFiles := map[string]bool{}
			ledgerCAS := map[string]bool{}
			for _, le := range ledgerEntries {
				if strings.HasPrefix(le.rel, prefix) && !strings.Contains(strings.TrimPrefix(le.rel, prefix), "/") {
					here = append(here, le)
					ledgerFiles[le.name] = true
					if le.hasCAS {
						ledgerCAS[le.name] = true
					}
				}
			}
			// Videos present on disk but absent from the ledger are unknown:
			// they still have no CAS, so the folder must wait. Videos excluded
			// by the include rules are intentionally never transferred or
			// deleted; they keep this folder (and its parents) on the source.
			allDone := true
			hasExcluded := false
			for _, en := range entries {
				if en.IsDir || isIgnorable(en.Name) || !isVideoName(en.Name, exts) {
					continue
				}
				if !MatchInclude(en.Name, includeRules) {
					hasExcluded = true
					continue
				}
				if !ledgerFiles[en.Name] || !ledgerCAS[en.Name] {
					allDone = false
					e.logs.Info(st.ar.RunID, "源目录保留：%s 未生成 cas", en.Name)
				}
			}
			serials := groupSeasons(here, job.SourcePath)
			allSeasonsDone := true
			for _, s := range serials {
				state := e.checkSeason(ctx, s, gating)
				if !state.complete {
					allSeasonsDone = false
					e.logs.Info(st.ar.RunID, "源目录保留：%s", state.reason)
				}
			}
			if !allSeasonsDone || !allDone {
				blocked[d.rel] = true
				continue
			}
			// Season complete (or only movies left): remove remaining videos,
			// except those excluded by the include rules (they stay untouched).
			for _, en := range entries {
				if en.IsDir || isIgnorable(en.Name) || !isVideoName(en.Name, exts) ||
					!MatchInclude(en.Name, includeRules) {
					continue
				}
				if err := st.q.Delete(ctx, en.FID); err != nil {
					e.logs.Warn(st.ar.RunID, "删除源视频失败 %s: %v", en.Name, shortErr(err))
					blocked[d.rel] = true
				} else {
					e.logs.Info(st.ar.RunID, "已删除夸克源文件：%s", en.Name)
				}
			}
			if blocked[d.rel] {
				continue
			}
			// Re-check: only delete when nothing but residue is left.
			left, err := st.q.List(ctx, d.fid)
			if err != nil || hasChildDir(left) {
				blocked[d.rel] = true
				continue
			}
			if hasVideo(left, exts) {
				if hasExcluded {
					e.logs.Info(st.ar.RunID, "源目录保留（含未匹配包含规则的视频）：%s", d.rel)
				}
				blocked[d.rel] = true
				continue
			}
			residue = countFiles(left)
		}
		if hasSub {
			continue
		}
		// Safe to delete this folder (residue files go with it).
		if err := st.q.Delete(ctx, d.fid); err != nil {
			e.logs.Warn(st.ar.RunID, "删除源目录失败 %s: %v", d.rel, shortErr(err))
			blocked[d.rel] = true
			continue
		}
		processed[d.rel] = true
		if residue > 0 {
			e.logs.Info(st.ar.RunID, "已删除源目录 %s（含 %d 个其他文件）", d.rel, residue)
		} else {
			e.logs.Info(st.ar.RunID, "已删除源目录 %s", d.rel)
		}
	}
}

func hasChildDir(entries []quark.Entry) bool {
	for _, en := range entries {
		if en.IsDir {
			return true
		}
	}
	return false
}

func hasVideo(entries []quark.Entry, exts string) bool {
	for _, en := range entries {
		if !en.IsDir && en.Size > 0 && !isIgnorable(en.Name) && isVideoName(en.Name, exts) {
			return true
		}
	}
	return false
}

func countFiles(entries []quark.Entry) int {
	n := 0
	for _, en := range entries {
		if !en.IsDir && !isIgnorable(en.Name) {
			n++
		}
	}
	return n
}

func itoaSmall(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
