package syncer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

// GateProgress reports how many matching source videos under a gate target
// directory already have CAS completion records.
type GateProgress struct {
	JobID      int64  `json:"jobId"`
	SourcePath string `json:"sourcePath"`
	Exists     bool   `json:"exists"`
	Videos     int    `json:"videos"`
	CASDone    int    `json:"casDone"`
	CASMissing int    `json:"casMissing"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
}

// SeasonCleanupResult is returned by the gate cleanup endpoint.
type SeasonCleanupResult struct {
	OK            bool   `json:"ok"`
	Blocked       bool   `json:"blocked,omitempty"`
	Error         string `json:"error,omitempty"`
	DeletedFiles  int    `json:"deletedFiles"`
	DeletedDirs   int    `json:"deletedDirs"`
	Videos        int    `json:"videos"`
	CASDone       int    `json:"casDone"`
	SourcePath    string `json:"sourcePath"`
	ExpectedCount int    `json:"expectedEpisodes"`
}

func cleanAbsPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	return "/" + strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
}

func pathWithin(child, root string) bool {
	return child == root || strings.HasPrefix(child, root+"/")
}

func (e *Engine) validateGateTarget(job *store.Job, sourcePath string) (string, string, error) {
	if job == nil {
		return "", "", errors.New("任务不存在")
	}
	if !job.ExternalGate || !job.DeleteSource {
		return "", "", errors.New("任务未开启外部追更门控或完成后删除源文件")
	}
	clean := cleanAbsPath(sourcePath)
	root := cleanAbsPath(job.SourcePath)
	if !pathWithin(clean, root) {
		return "", "", fmt.Errorf("追更源目录 %s 不在任务源目录 %s 内", clean, root)
	}
	return clean, root, nil
}

func (e *Engine) quarkForGateJob(job *store.Job) (*quark.Client, error) {
	q, err := e.QuarkForJob(job)
	if err != nil {
		return nil, err
	}
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		return nil, errors.New("未配置夸克 Cookie")
	}
	return q, nil
}

// scanGateVideos recursively counts matching videos and how many have a done
// (CAS) record for this job.
func (e *Engine) scanGateVideos(ctx context.Context, job *store.Job, q *quark.Client, rootFID, relBase string) (videos int, casDone int, err error) {
	exts := job.Exts
	if strings.TrimSpace(exts) == "" {
		exts = defaultVideoExts
	}
	var walk func(fid, rel string) error
	walk = func(fid, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			return err
		}
		for _, en := range entries {
			if en.IsDir {
				if err := walk(en.FID, path.Join(rel, en.Name)); err != nil {
					return err
				}
				continue
			}
			if en.Size <= 0 || isIgnorable(en.Name) || !isVideoName(en.Name, exts) || !MatchInclude(en.Name, job.IncludeRules) {
				continue
			}
			videos++
			srcPath := cleanAbsPath(path.Join(job.SourcePath, rel, en.Name))
			done, derr := e.st.IsDone(job.ID, srcPath, en.Size, en.Modified.UnixMilli())
			if derr != nil {
				return derr
			}
			if done {
				casDone++
			}
		}
		return nil
	}
	if err := walk(rootFID, relBase); err != nil {
		return 0, 0, err
	}
	return videos, casDone, nil
}

// GateProgress inspects one target directory for a gate job.
func (e *Engine) GateProgress(ctx context.Context, jobID int64, sourcePath string) (GateProgress, error) {
	out := GateProgress{JobID: jobID, SourcePath: cleanAbsPath(sourcePath)}
	job, err := e.st.Job(jobID)
	if err != nil {
		return out, errors.New("任务不存在")
	}
	clean, root, err := e.validateGateTarget(job, sourcePath)
	if err != nil {
		return out, err
	}
	out.SourcePath = clean
	q, err := e.quarkForGateJob(job)
	if err != nil {
		return out, err
	}
	fid, err := q.ResolvePath(ctx, clean)
	if err != nil {
		out.Exists = false
		out.Reason = "目录不存在或已清理"
		if n, cerr := e.st.CountDoneUnder(job.ID, clean); cerr == nil {
			out.CASDone = n
			out.Videos = n
		}
		return out, nil
	}
	out.Exists = true
	relBase := strings.TrimPrefix(strings.TrimPrefix(clean, root), "/")
	videos, casDone, err := e.scanGateVideos(ctx, job, q, fid, relBase)
	if err != nil {
		return out, err
	}
	out.Videos, out.CASDone = videos, casDone
	out.CASMissing = videos - casDone
	if out.CASMissing < 0 {
		out.CASMissing = 0
	}
	out.Ready = videos > 0 && casDone == videos
	return out, nil
}

// CleanupSeasonSource safely cleans one gate target directory. When force is
// false and expectedEpisodes > 0, it strictly requires the matching source
// video count to equal expectedEpisodes and all of them to have CAS records;
// otherwise nothing is deleted. Empty season/ancestor directories are removed
// bottom-up but the job source root is never deleted.
func (e *Engine) CleanupSeasonSource(ctx context.Context, jobID int64, sourcePath string, expectedEpisodes int, force bool) (SeasonCleanupResult, error) {
	out := SeasonCleanupResult{SourcePath: cleanAbsPath(sourcePath), ExpectedCount: expectedEpisodes}
	job, err := e.st.Job(jobID)
	if err != nil {
		out.Error = "任务不存在"
		return out, err
	}
	clean, root, err := e.validateGateTarget(job, sourcePath)
	if err != nil {
		out.Error = err.Error()
		return out, err
	}
	out.SourcePath = clean
	q, err := e.quarkForGateJob(job)
	if err != nil {
		out.Error = err.Error()
		return out, err
	}
	targetFID, err := q.ResolvePath(ctx, clean)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			out.OK = true
			return out, nil
		}
		out.Error = "源目录不可用: " + err.Error()
		return out, err
	}
	exts := job.Exts
	if strings.TrimSpace(exts) == "" {
		exts = defaultVideoExts
	}
	relBase := strings.TrimPrefix(strings.TrimPrefix(clean, root), "/")

	type fileTarget struct {
		fid  string
		name string
	}
	var files []fileTarget
	doneFiles := map[string]bool{}
	var scan func(fid, rel string) error
	scan = func(fid, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			return err
		}
		for _, en := range entries {
			if en.IsDir {
				if err := scan(en.FID, path.Join(rel, en.Name)); err != nil {
					return err
				}
				continue
			}
			if en.Size <= 0 || isIgnorable(en.Name) || !isVideoName(en.Name, exts) || !MatchInclude(en.Name, job.IncludeRules) {
				continue
			}
			files = append(files, fileTarget{fid: en.FID, name: en.Name})
			srcPath := cleanAbsPath(path.Join(job.SourcePath, rel, en.Name))
			done, derr := e.st.IsDone(job.ID, srcPath, en.Size, en.Modified.UnixMilli())
			if derr != nil {
				return derr
			}
			if done {
				doneFiles[en.FID] = true
			}
		}
		return nil
	}
	if err := scan(targetFID, relBase); err != nil {
		out.Error = "扫描源目录失败: " + shortErr(err)
		return out, err
	}
	out.Videos = len(files)
	out.CASDone = len(doneFiles)
	if !force && expectedEpisodes > 0 {
		if out.Videos != expectedEpisodes || out.CASDone != out.Videos {
			out.Blocked = true
			out.Error = fmt.Sprintf("门控校验未通过：已完成 CAS %d / 总集数 %d（源视频 %d 个）", out.CASDone, expectedEpisodes, out.Videos)
			return out, nil
		}
	}
	var firstErr error
	for _, f := range files {
		if !doneFiles[f.fid] {
			continue
		}
		if err := q.Delete(ctx, f.fid); err != nil {
			e.logs.Warn(0, "门控清理：删除源文件失败 %s: %v", f.name, shortErr(err))
			if firstErr == nil {
				firstErr = fmt.Errorf("删除源文件失败 %s: %v", f.name, err)
			}
			continue
		}
		out.DeletedFiles++
		e.logs.Info(0, "门控清理：已删除夸克源文件：%s", f.name)
	}
	if firstErr != nil {
		out.Error = firstErr.Error()
		return out, firstErr
	}

	// Bottom-up directory pruning. A directory can be deleted only when it
	// contains no remaining child directories and no remaining video files;
	// subtitles/residue are removed with it. The job source root is protected.
	rootClean := cleanAbsPath(root)
	var prune func(fid, dirPath string) (bool, error)
	prune = func(fid, dirPath string) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			return false, nil
		}
		for _, en := range entries {
			if !en.IsDir {
				continue
			}
			childPath := path.Join(dirPath, en.Name)
			if _, err := prune(en.FID, childPath); err != nil {
				return false, err
			}
		}
		entries, err = q.List(ctx, fid)
		if err != nil {
			return false, nil
		}
		if hasChildDir(entries) || hasVideo(entries, exts) {
			return false, nil
		}
		if dirPath == rootClean {
			return false, nil
		}
		if err := q.Delete(ctx, fid); err != nil {
			e.logs.Warn(0, "门控清理：删除源目录失败 %s: %v", dirPath, shortErr(err))
			return false, nil
		}
		out.DeletedDirs++
		residue := countFiles(entries)
		if residue > 0 {
			e.logs.Info(0, "门控清理：已删除源目录 %s（含 %d 个其他文件）", dirPath, residue)
		} else {
			e.logs.Info(0, "门控清理：已删除源目录 %s", dirPath)
		}
		return true, nil
	}
	removed, err := prune(targetFID, clean)
	if err != nil {
		out.Error = err.Error()
		return out, err
	}
	if removed && clean != rootClean {
		// Climb empty ancestors up to (but excluding) the job source root.
		cur := path.Dir(clean)
		for cur != "." && cur != "/" && pathWithin(cur, rootClean) && cur != rootClean {
			pfid, perr := q.ResolvePath(ctx, cur)
			if perr != nil {
				break
			}
			entries, lerr := q.List(ctx, pfid)
			if lerr != nil || hasChildDir(entries) || hasVideo(entries, exts) {
				break
			}
			if derr := q.Delete(ctx, pfid); derr != nil {
				e.logs.Warn(0, "门控清理：删除空父目录失败 %s: %v", cur, shortErr(derr))
				break
			}
			out.DeletedDirs++
			e.logs.Info(0, "门控清理：已删除源目录 %s", cur)
			cur = path.Dir(cur)
		}
	}
	out.OK = true
	return out, nil
}
