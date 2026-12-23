package syncer

import (
	"context"
	"path"
	"sort"
	"strings"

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
// sub-directory with its depth (root excluded), deepest first.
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

// videoBlocked reports whether a folder still holds a configured video file.
// residue counts other files (subtitles etc.) removed together with the folder.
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

// cleanupSourceDirs removes fully-processed source folders bottom-up. The
// source root itself is never deleted. A folder is removed only after every
// video in it has a CAS (videos excluded by include rules stay untouched and
// keep the folder).
func (e *Engine) cleanupSourceDirs(ctx context.Context, st *runState, rootID string, led *dirLedger) {
	job := st.job
	exts := job.Exts
	if strings.TrimSpace(exts) == "" {
		exts = defaultVideoExts
	}
	includeRules := job.IncludeRules

	dirs, err := st.collectSourceDirs(ctx, rootID)
	if err != nil {
		e.logs.Warn(st.ar.RunID, "清理源文件夹：读取目录失败: %v", shortErr(err))
		return
	}
	if len(dirs) == 0 {
		return
	}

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

	blocked := map[string]bool{}
	for _, d := range dirs {
		if ctx.Err() != nil {
			return
		}
		entries, err := st.q.List(ctx, d.fid)
		if err != nil {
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
			ledgerEntries := led.snapshot()
			prefix := d.rel + "/"
			ledgerFiles := map[string]bool{}
			ledgerCAS := map[string]bool{}
			for _, le := range ledgerEntries {
				if strings.HasPrefix(le.rel, prefix) && !strings.Contains(strings.TrimPrefix(le.rel, prefix), "/") {
					ledgerFiles[le.name] = true
					if le.hasCAS {
						ledgerCAS[le.name] = true
					}
				}
			}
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
			if !allDone {
				blocked[d.rel] = true
				continue
			}
			// Remove remaining processed videos (except included-rule exclusions).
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
