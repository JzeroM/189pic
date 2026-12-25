package syncer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/JzeroM/189pic/internal/store"
)

// cleanupExternalForJob is deprecated: gate cleanup is now driven by the
// workbench through CleanupSeasonSource (per-season strict CAS validation).
// Kept as a no-op for compatibility with older callers/tests.
func (e *Engine) cleanupExternalForJob(ctx context.Context, job *store.Job) {
	_ = ctx
	_ = job
}

// CleanupExternalSource is the integration entry point: when a share task
// reports complete, clean CAS-completed source files under sourcePath for the
// linked job. Only processed videos and empty folders are removed; the job
// source root is never deleted.
func (e *Engine) CleanupExternalSource(ctx context.Context, jobID int64, sourcePath string) (int, int, error) {
	job, err := e.st.Job(jobID)
	if err != nil {
		return 0, 0, errors.New("任务不存在")
	}
	if !job.ExternalGate || !job.DeleteSource {
		return 0, 0, nil
	}
	return e.cleanupExternalSource(ctx, job, sourcePath)
}

func (e *Engine) cleanupExternalSource(ctx context.Context, job *store.Job, sourcePath string) (int, int, error) {
	q, qerr := e.QuarkForJob(job)
	if qerr != nil {
		return 0, 0, qerr
	}
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		return 0, 0, errors.New("未配置夸克 Cookie")
	}
	cleanSource := "/" + strings.Trim(strings.TrimSpace(sourcePath), "/")
	jobRoot := "/" + strings.Trim(strings.TrimSpace(job.SourcePath), "/")
	if cleanSource != jobRoot && !strings.HasPrefix(cleanSource, jobRoot+"/") {
		return 0, 0, fmt.Errorf("追更源目录 %s 不在任务源目录 %s 内", cleanSource, jobRoot)
	}
	relBase := strings.TrimPrefix(strings.TrimPrefix(cleanSource, jobRoot), "/")
	rootFID, err := q.ResolvePath(ctx, cleanSource)
	if err != nil {
		return 0, 0, fmt.Errorf("源目录不可用: %w", err)
	}
	exts := job.Exts
	if strings.TrimSpace(exts) == "" {
		exts = defaultVideoExts
	}
	includeRules := job.IncludeRules
	deletedFiles, deletedDirs := 0, 0

	var walk func(fid, rel string, isRoot bool) (bool, error)
	walk = func(fid, rel string, isRoot bool) (bool, error) {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			return false, err
		}
		for _, en := range entries {
			if !en.IsDir {
				continue
			}
			childRel := path.Join(rel, en.Name)
			if _, err := walk(en.FID, childRel, false); err != nil {
				e.logs.Warn(0, "外部门控清理子目录 %s 失败: %v", childRel, shortErr(err))
			}
		}
		entries, err = q.List(ctx, fid)
		if err != nil {
			return true, err
		}
		for _, en := range entries {
			if en.IsDir || isIgnorable(en.Name) || !isVideoName(en.Name, exts) {
				continue
			}
			if !MatchInclude(en.Name, includeRules) {
				continue
			}
			srcPath := "/" + strings.TrimPrefix(path.Join(job.SourcePath, rel, en.Name), "/")
			done, derr := e.st.IsDone(job.ID, srcPath, en.Size, en.Modified.UnixMilli())
			if derr != nil {
				e.logs.Warn(0, "外部门控检查完成记录失败 %s: %v", srcPath, derr)
				continue
			}
			if !done {
				continue
			}
			if err := q.Delete(ctx, en.FID); err != nil {
				e.logs.Warn(0, "外部门控删除源文件失败 %s: %v", en.Name, shortErr(err))
				continue
			}
			deletedFiles++
			e.logs.Info(0, "外部门控：已删除夸克源文件：%s", en.Name)
		}
		if isRoot {
			return true, nil
		}
		left, err := q.List(ctx, fid)
		if err != nil {
			return true, nil
		}
		if hasChildDir(left) || hasVideo(left, exts) {
			return true, nil
		}
		residue := countFiles(left)
		if err := q.Delete(ctx, fid); err != nil {
			e.logs.Warn(0, "外部门控删除源目录失败 %s: %v", rel, shortErr(err))
			return true, nil
		}
		deletedDirs++
		if residue > 0 {
			e.logs.Info(0, "外部门控：已删除源目录 %s（含 %d 个其他文件）", rel, residue)
		} else {
			e.logs.Info(0, "外部门控：已删除源目录 %s", rel)
		}
		return false, nil
	}
	_, err = walk(rootFID, relBase, true)
	return deletedFiles, deletedDirs, err
}
