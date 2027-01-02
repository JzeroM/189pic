// Package share implements scheduled Quark share-link auto-save tasks.
package share

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/JzeroM/189pic/internal/dedupe"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/rename"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/robfig/cron/v3"
)

// QuarkFunc returns the current Quark client (rebuilt when settings change).
type QuarkFunc func() *quark.Client

// Result summarizes one share task check.
type Result struct {
	NewFiles int `json:"newFiles"`
	Saved    int `json:"saved"`
	Renamed  int `json:"renamed"`
	Skipped  int `json:"skipped"`
	Failed   int `json:"failed"`
}

// Manager schedules and runs share tasks.
type Manager struct {
	st             *store.Store
	logs           *logx.Hub
	quark          QuarkFunc
	quarkByAccount func(int64) *quark.Client

	mu      sync.Mutex
	running map[int64]context.CancelFunc
	sched   map[int64]context.CancelFunc
	cron    *cron.Cron

	hookMu  sync.Mutex
	onCheck func(int64)
}

// SetOnCheck installs a callback fired after each share check/manual state
// change so the workbench can reconcile gate cleanup tasks.
func (m *Manager) SetOnCheck(fn func(int64)) {
	m.hookMu.Lock()
	m.onCheck = fn
	m.hookMu.Unlock()
}

func (m *Manager) fireCheckHook(id int64) {
	m.hookMu.Lock()
	fn := m.onCheck
	m.hookMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

// New creates a manager and loads the current schedules.
func New(st *store.Store, logs *logx.Hub, qf QuarkFunc) *Manager {
	m := &Manager{
		st: st, logs: logs, quark: qf,
		running: map[int64]context.CancelFunc{},
		sched:   map[int64]context.CancelFunc{},
	}
	m.ReloadScheduler()
	return m
}

// SetAccountResolver installs a per-task Quark account client resolver. Tasks
// with QuarkAccountID > 0 use it so multiple local accounts stay isolated.
func (m *Manager) SetAccountResolver(fn func(int64) *quark.Client) {
	m.mu.Lock()
	m.quarkByAccount = fn
	m.mu.Unlock()
}

func (m *Manager) quarkForTask(t *store.ShareTask) *quark.Client {
	if t != nil && t.QuarkAccountID > 0 {
		m.mu.Lock()
		fn := m.quarkByAccount
		m.mu.Unlock()
		if fn != nil {
			return fn(t.QuarkAccountID)
		}
		return nil
	}
	return m.quark()
}

// Close stops all scheduled and running share tasks.
func (m *Manager) Close() {
	m.mu.Lock()
	for id, cancel := range m.sched {
		cancel()
		delete(m.sched, id)
	}
	for id, cancel := range m.running {
		cancel()
		delete(m.running, id)
	}
	m.mu.Unlock()
}

// ReloadScheduler rebuilds interval loops from stored share tasks.
func (m *Manager) ReloadScheduler() {
	tasks, err := m.st.ShareTasks()
	if err != nil {
		m.logs.Error(0, "读取追更任务失败: %v", err)
		return
	}
	m.mu.Lock()
	for id, cancel := range m.sched {
		cancel()
		delete(m.sched, id)
	}
	oldCron := m.cron
	m.cron = nil
	m.mu.Unlock()
	if oldCron != nil {
		oldCron.Stop()
	}
	parser := cronParser()
	c := cron.New(cron.WithParser(parser), cron.WithLocation(time.Local))
	globalCron := strings.TrimSpace(m.st.Config().GlobalCron)
	m.mu.Lock()
	m.cron = c
	m.mu.Unlock()
	for _, t := range tasks {
		if !t.Enabled || t.ArchivedAt > 0 {
			continue
		}
		id := t.ID
		name := t.Name
		mode := t.TriggerMode
		if mode == "" {
			mode = "interval"
		}
		if mode == "cron" || mode == "global" {
			// Task cron has priority over the global cron fallback.
			expr := strings.TrimSpace(t.Cron)
			if expr == "" {
				expr = globalCron
			}
			if expr == "" {
				m.logs.Warn(0, "追更任务「%s」未配置自身 cron 且全局 cron 为空，回退间隔模式", name)
				mode = "interval"
			} else if norm, err := NormalizeCron(expr); err == nil {
				expr = norm
			}
			if mode != "interval" {
				if expr == "" {
					continue
				}
				if _, err := c.AddFunc(expr, func() {
					if !m.IsRunning(id) {
						if err := m.StartAsync(id); err != nil && !strings.Contains(err.Error(), "正在检查") {
							m.logs.Warn(0, "追更任务「%s」未启动: %v", name, err)
						}
					}
				}); err != nil {
					m.logs.Warn(0, "追更任务「%s」定时表达式无效: %v", name, err)
					continue
				}
				if mode == "global" {
					m.logs.Info(0, "追更任务「%s」已启用，跟随全局 cron：%s", name, expr)
				} else {
					m.logs.Info(0, "追更任务「%s」已启用，定时：%s", name, expr)
				}
				continue
			}
		}
		interval := time.Duration(t.IntervalMinutes) * time.Minute
		if interval < time.Minute {
			interval = time.Minute
		}
		ctx, cancel := context.WithCancel(context.Background())
		m.mu.Lock()
		m.sched[id] = cancel
		m.mu.Unlock()
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if !m.IsRunning(id) {
						if err := m.StartAsync(id); err != nil && !strings.Contains(err.Error(), "正在检查") {
							m.logs.Warn(0, "追更任务「%s」未启动: %v", name, err)
						}
					}
				}
			}
		}()
		m.logs.Info(0, "追更任务「%s」已启用，每 %d 分钟检查一次", name, t.IntervalMinutes)
	}
	c.Start()
}

// IsRunning reports whether a share task is checking right now.
func (m *Manager) IsRunning(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.running[id]
	return ok
}

// StartAsync launches a check in the background and returns immediately.
func (m *Manager) StartAsync(id int64) error {
	task, err := m.st.ShareTask(id)
	if err != nil {
		return errors.New("追更任务不存在")
	}
	if task.ArchivedAt > 0 {
		return errors.New("追更任务已归档")
	}
	m.mu.Lock()
	if _, ok := m.running[id]; ok {
		m.mu.Unlock()
		return errors.New("该追更任务正在检查")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	m.running[id] = cancel
	m.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.running, id)
			m.mu.Unlock()
		}()
		if _, err := m.checkAndRecord(ctx, task); err != nil {
			m.logs.Error(0, "追更任务「%s」检查失败：%v", task.Name, err)
		}
	}()
	return nil
}

// Stop cancels a running share task check.
func (m *Manager) Stop(id int64) error {
	m.mu.Lock()
	cancel, ok := m.running[id]
	m.mu.Unlock()
	if !ok {
		return errors.New("追更任务未在运行")
	}
	cancel()
	return nil
}

// CheckNow runs one check synchronously (API/tests).
func (m *Manager) CheckNow(ctx context.Context, id int64) (Result, error) {
	task, err := m.st.ShareTask(id)
	if err != nil {
		return Result{}, errors.New("追更任务不存在")
	}
	if task.ArchivedAt > 0 {
		return Result{}, errors.New("追更任务已归档")
	}
	m.mu.Lock()
	if _, ok := m.running[id]; ok {
		m.mu.Unlock()
		return Result{}, errors.New("该追更任务正在检查")
	}
	m.running[id] = func() {}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.running, id)
		m.mu.Unlock()
	}()
	return m.checkAndRecord(ctx, task)
}

func (m *Manager) checkAndRecord(ctx context.Context, t *store.ShareTask) (Result, error) {
	beforeSaved, _ := m.st.ShareSavedList(t.ID)
	before := ComputeProgress(t, beforeSaved)
	res, err := m.check(ctx, t)
	now := time.Now().Unix()
	if err != nil {
		status := "failed"
		msg := err.Error()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = "canceled"
			msg = "已停止"
		} else if le, ok := IsLinkInvalid(err); ok {
			status = "link_invalid"
			msg = le.Reason
			_ = m.st.SetShareTaskLinkInvalid(t.ID, true, le.Reason, now)
		} else if quark.IsTransientError(err) && !t.LinkInvalid && (t.LastStatus == "success" || t.LastStatus == "partial") {
			// Transient network/API failures must not flap a healthy task to
			// failed; keep the last successful badge and surface the warning.
			msg := fmt.Sprintf("本次检查暂时失败：%s（已保留上次成功状态）", err.Error())
			_ = m.st.SetShareTaskTransientMessage(t.ID, msg, now)
			m.logs.Warn(0, "追更任务「%s」%s", t.Name, msg)
			m.fireCheckHook(t.ID)
			return res, err
		}
		_ = m.st.SetShareTaskResult(t.ID, status, msg, now)
		m.fireCheckHook(t.ID)
		return res, err
	}
	// A successful scan clears stale state; record new episodes and expire
	// tasks that have seen no new files for longer than MaxUpdateDays.
	maxDays := t.MaxUpdateDays
	if maxDays < 1 {
		maxDays = 7
	}
	baseline := t.LastNewAt
	if baseline == 0 {
		for _, r := range beforeSaved {
			if r.SavedAt > baseline {
				baseline = r.SavedAt
			}
		}
		if baseline == 0 && !t.CreatedAt.IsZero() {
			baseline = t.CreatedAt.Unix()
		}
	}
	stale := res.Saved == 0 && baseline > 0 && now-baseline > int64(maxDays)*86400
	status := "success"
	msg := fmt.Sprintf("新增转存 %d，重命名 %d，跳过 %d，失败 %d", res.Saved, res.Renamed, res.Skipped, res.Failed)
	if res.Saved == 0 && res.Failed == 0 {
		msg = fmt.Sprintf("没有新文件（跳过 %d）", res.Skipped)
	}
	if res.Saved > 0 {
		_ = m.st.SetShareTaskLastNewAt(t.ID, now)
		_ = m.st.SetShareTaskLinkInvalid(t.ID, false, "", 0)
	} else if stale {
		reason := fmt.Sprintf("超过 %d 天未更新新集", maxDays)
		status = "link_invalid"
		msg = reason
		_ = m.st.SetShareTaskLinkInvalid(t.ID, true, reason, now)
	} else {
		// Link recovered / previously warned but still fresh.
		_ = m.st.SetShareTaskLinkInvalid(t.ID, false, "", 0)
	}
	if res.Failed > 0 && status != "link_invalid" {
		if res.Saved > 0 {
			status = "partial"
		} else {
			status = "failed"
		}
	}
	_ = m.st.SetShareTaskResult(t.ID, status, msg, now)
	if t.QuarkAccountID > 0 {
		if a, aerr := m.st.CloudAccount(t.QuarkAccountID); aerr == nil && a != nil && a.Status != "ok" {
			_ = m.st.UpdateCloudAccountState(t.QuarkAccountID, "ok", "", 0)
		}
	}
	m.logs.Info(0, "追更任务「%s」检查完成：%s", t.Name, msg)
	// Completion snapshot on the following -> complete transition.
	if fresh, ferr := m.st.ShareTask(t.ID); ferr == nil {
		if fresh.ReopenPending && res.Saved > 0 {
			_ = m.st.SetShareTaskReopenPending(t.ID, false)
			fresh.ReopenPending = false
		}
		afterSaved, _ := m.st.ShareSavedList(t.ID)
		after := ComputeProgress(fresh, afterSaved)
		if !before.Complete && after.Complete {
			m.saveSnapshot(fresh, "auto")
		}
	}
	m.fireCheckHook(t.ID)
	return res, nil
}

func (m *Manager) effectiveRule(t *store.ShareTask) (rename.Rule, bool, error) {
	pat := strings.TrimSpace(t.RenamePattern)
	tmpl := strings.TrimSpace(t.RenameTemplate)
	if tmpl != "" {
		return rename.Rule{Pattern: pat, Template: tmpl}, true, nil
	}
	if t.TemplateID > 0 {
		tp, err := m.st.RenameTemplate(t.TemplateID)
		if err == nil && tp != nil {
			return rename.Rule{Pattern: tp.Pattern, Template: tp.Template}, true, nil
		}
	}
	return rename.Rule{}, false, nil
}

type shareFile struct {
	entry            quark.ShareEntry
	srcRelDir        string
	targetRelDir     string
	baseTargetRelDir string
	season           int
	info             media.Info
}

type plannedFile struct {
	sf      shareFile
	desired string // final filename
	relDir  string // target directory relative to task SavePath
}

// renameInfoForTask resolves {title}/{original_title}/{year}: TMDB title and
// year override task name and filename/folder parsed values; task name and
// parsed values are fallbacks. IgnoreYear suppresses all year outputs.
func renameInfoForTask(t *store.ShareTask, info media.Info) media.Info {
	out := info
	if t == nil {
		return out
	}
	if t.IgnoreYear {
		out.Year = 0
	} else if t.TmdbYear > 0 {
		out.Year = t.TmdbYear
	}
	if t.TmdbID > 0 && strings.TrimSpace(t.TmdbTitle) != "" {
		out.Title = strings.TrimSpace(t.TmdbTitle)
		out.OriginalTitle = strings.TrimSpace(t.TmdbOriginalTitle)
	} else if strings.TrimSpace(t.Name) != "" {
		out.Title = strings.TrimSpace(t.Name)
	}
	return out
}

// renameTMDBYearForTask suppresses the TMDB fallback year when the task asks
// to ignore years.
func renameTMDBYearForTask(t *store.ShareTask) int {
	if t == nil || t.IgnoreYear {
		return 0
	}
	return t.TmdbYear
}

func (m *Manager) check(ctx context.Context, t *store.ShareTask) (Result, error) {
	var res Result
	q := m.quarkForTask(t)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		if t.QuarkAccountID > 0 {
			return res, errors.New("所选夸克账号不存在或未配置 Cookie")
		}
		return res, errors.New("未配置夸克 Cookie")
	}
	link, err := quark.ParseShareURL(t.ShareURL, t.Passcode)
	if err != nil {
		return res, &LinkInvalidError{Reason: err.Error()}
	}
	stoken, err := q.ShareToken(ctx, link.PwdID, link.Passcode)
	if err != nil {
		if le := classifyShareError(err); le != err {
			return res, le
		}
		return res, fmt.Errorf("获取分享凭证失败: %w", err)
	}
	// Safeguard: if the save directory was deleted manually, recreate it and
	// clear stale saved-file records so the share content is transferred again.
	if _, rerr := q.ResolvePath(ctx, t.SavePath); rerr != nil {
		if strings.Contains(rerr.Error(), "不存在") {
			n, _ := m.st.ShareSavedCount(t.ID)
			if n > 0 {
				_ = m.st.ClearShareSaved(t.ID)
				m.logs.Info(0, "追更任务「%s」保存目录不存在，已重建并清除 %d 条旧转存记录", t.Name, n)
			}
			if _, eerr := q.EnsureDir(ctx, t.SavePath); eerr != nil {
				return res, fmt.Errorf("重建保存目录失败: %w", eerr)
			}
		} else {
			return res, fmt.Errorf("检查保存目录失败: %w", rerr)
		}
	}
	entries, err := q.ListShare(ctx, link.PwdID, stoken, link.PdirFID)
	if err != nil {
		if le := classifyShareError(err); le != err {
			return res, le
		}
		return res, fmt.Errorf("读取分享目录失败: %w", err)
	}
	if len(entries) == 0 {
		return res, &LinkInvalidError{Reason: "所选链接目录为空"}
	}
	selFIDs := map[string]bool{}
	selPaths := map[string]bool{}
	numByFID := map[string]int{}
	numByPath := map[string]int{}
	hasNumByFID := map[string]bool{}
	hasNumByPath := map[string]bool{}
	for _, it := range t.SelectedItems {
		if it.FID != "" {
			selFIDs[it.FID] = true
		}
		if it.Path != "" {
			selPaths[it.Path] = true
		}
		if it.IsDir && it.Number != nil && *it.Number >= 0 {
			if it.FID != "" {
				numByFID[it.FID] = *it.Number
				hasNumByFID[it.FID] = true
			}
			if it.Path != "" {
				numByPath[it.Path] = *it.Number
				hasNumByPath[it.Path] = true
			}
		}
	}
	selectionActive := len(t.SelectedItems) > 0
	seenFIDs := map[string]bool{}
	seenPaths := map[string]bool{}
	visited := map[string]bool{}

	rootName := ""
	rootPrefix := ""
	flattenSelected := false
	flatten := false
	if len(entries) == 1 && entries[0].IsDir && link.PdirFID == "" {
		root := entries[0]
		rootPrefix = "/" + root.Name
		rootPath := "/" + root.Name
		rootNum := -1
		if hasNumByFID[root.FID] {
			rootNum = numByFID[root.FID]
		} else if hasNumByPath[rootPath] {
			rootNum = numByPath[rootPath]
		}
		exactlyRoot := selectionActive && len(t.SelectedItems) == 1 && (selFIDs[root.FID] || selPaths[rootPath])
		if !selectionActive || (exactlyRoot && rootNum < 0) {
			flattenSelected = selectionActive && exactlyRoot
			flatten = true
			rootName = root.Name
			seenFIDs[root.FID] = true
			seenPaths[rootPath] = true
			visited[root.FID] = true
			entries, err = q.ListShare(ctx, link.PwdID, stoken, root.FID)
			if err != nil {
				if le := classifyShareError(err); le != err {
					return res, le
				}
				return res, fmt.Errorf("读取分享目录失败: %w", err)
			}
			if len(entries) == 0 {
				return res, &LinkInvalidError{Reason: "所选链接目录为空"}
			}
		}
	}

	selectedPath := func(relPath string) bool {
		if selPaths[relPath] {
			return true
		}
		if rootPrefix != "" && strings.HasPrefix(relPath, rootPrefix+"/") {
			if selPaths[strings.TrimPrefix(relPath, rootPrefix)] {
				return true
			}
		}
		return false
	}
	hasSelectedUnder := func(relPath string) bool {
		prefix := relPath + "/"
		altPrefix := ""
		if rootPrefix != "" && strings.HasPrefix(relPath, rootPrefix+"/") {
			altPrefix = strings.TrimPrefix(relPath, rootPrefix) + "/"
		}
		for p := range selPaths {
			if strings.HasPrefix(p, prefix) || (altPrefix != "" && strings.HasPrefix(p, altPrefix)) {
				return true
			}
		}
		if rootPrefix != "" && relPath == rootPrefix {
			for p := range selPaths {
				if strings.HasPrefix(p, "/") {
					return true
				}
			}
		}
		return false
	}
	var files []shareFile
	sawAnyFile := false
	matchedSelection := false
	visitedDirs := 0
	scannedFiles := 0
	var walk func(list []quark.ShareEntry, srcRelDir, targetRel, baseTargetRel string, inSelected bool, seasonInherited int) error
	walk = func(list []quark.ShareEntry, srcRelDir, targetRel, baseTargetRel string, inSelected bool, seasonInherited int) error {
		for _, e := range list {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			relPath := "/" + strings.TrimPrefix(path.Join(srcRelDir, e.Name), "/")
			isSel := selFIDs[e.FID] || selectedPath(relPath)
			if isSel {
				matchedSelection = true
			}
			seenFIDs[e.FID] = true
			seenPaths[relPath] = true
			if e.IsDir {
				hasNum := hasNumByFID[e.FID] || hasNumByPath[relPath]
				num := 0
				if hasNumByFID[e.FID] {
					num = numByFID[e.FID]
				} else if hasNumByPath[relPath] {
					num = numByPath[relPath]
				}
				dirTarget := targetRel
				dirBase := baseTargetRel
				dirSeason := seasonInherited
				dirInSelected := inSelected
				if selectionActive {
					if isSel {
						if hasNum {
							dirTarget = fmt.Sprintf("Season %d", num)
							dirBase = ""
							dirSeason = num
						} else if inSelected {
							// An explicitly checked nested subfolder keeps its
							// relative name under the selected parent's target.
							dirTarget = path.Join(targetRel, e.Name)
							dirBase = path.Join(baseTargetRel, e.Name)
						} else {
							// A checked folder is a root: its own name and all
							// unselected ancestor directories are not saved.
							dirTarget = targetRel
						}
						dirInSelected = true
					} else if inSelected {
						// Inside a selected directory, unchecked child folders
						// are skipped completely (neither folder nor files saved).
						continue
					} else {
						// Ancestor scaffolding outside the selection: only walk it
						// if it contains an explicitly selected descendant.
						if !hasSelectedUnder(relPath) {
							for _, it := range t.SelectedItems {
								if it.FID == e.FID {
									goto hasSelection
								}
							}
							continue
						}
					hasSelection:
						dirTarget = targetRel
						dirInSelected = false
					}
				} else {
					if hasNum {
						dirTarget = fmt.Sprintf("Season %d", num)
						dirBase = ""
						dirSeason = num
					} else {
						dirTarget = path.Join(targetRel, e.Name)
						dirBase = path.Join(baseTargetRel, e.Name)
					}
				}
				if visited[e.FID] {
					continue
				}
				visited[e.FID] = true
				visitedDirs++
				sub, err := q.ListShare(ctx, link.PwdID, stoken, e.FID)
				if err != nil {
					if le := classifyShareError(err); le != err {
						return le
					}
					return fmt.Errorf("读取分享子目录「%s」失败: %w", e.Name, err)
				}
				if err := walk(sub, path.Join(srcRelDir, e.Name), dirTarget, dirBase, dirInSelected, dirSeason); err != nil {
					return err
				}
				continue
			}
			scannedFiles++
			if selectionActive && !inSelected && !isSel {
				continue
			}
			sawAnyFile = true
			if !matchExtensions(e.Name, t.Extensions) {
				continue
			}
			saved, err := m.st.ShareSavedExists(t.ID, e.FID)
			if err != nil {
				return err
			}
			if saved {
				res.Skipped++
				continue
			}
			srcPath := path.Join(srcRelDir, e.Name)
			info := media.Recognize(e.Name, srcPath, rootName, t.Name)
			season := info.Season
			if seasonInherited >= 0 {
				season = seasonInherited
				info.Season = seasonInherited
			}
			files = append(files, shareFile{
				entry: e, srcRelDir: srcRelDir, targetRelDir: targetRel, baseTargetRelDir: baseTargetRel, season: season, info: info,
			})
		}
		return nil
	}
	rootInherited := false
	if flatten {
		rootInherited = flattenSelected
	}
	_ = rootInherited
	if err := walk(entries, "", "", "", flattenSelected || !selectionActive && flatten, -1); err != nil {
		return res, err
	}
	if !sawAnyFile {
		if selectionActive && !matchedSelection {
			m.logs.Warn(0, "追更任务「%s」所选内容未匹配到：选中 %d 项，遍历目录 %d 个，扫描文件 %d 个", t.Name, len(t.SelectedItems), visitedDirs, scannedFiles)
			return res, errors.New("所选目录不存在或分享内容已变化，请重新选择分享内容")
		}
		m.logs.Warn(0, "追更任务「%s」所选链接目录为空：选中 %d 项，遍历目录 %d 个，扫描文件 %d 个", t.Name, len(t.SelectedItems), visitedDirs, scannedFiles)
		return res, &LinkInvalidError{Reason: "所选链接目录为空"}
	}
	_ = rootInherited
	if selectionActive {
		for _, it := range t.SelectedItems {
			if (it.FID != "" && seenFIDs[it.FID]) || (it.Path != "" && seenPaths[it.Path]) {
				continue
			}
			m.logs.Warn(0, "追更任务「%s」已选目录/文件不存在，跳过：%s", t.Name, it.Path)
		}
	}
	applyReorgToFiles(files, t.Reorg)
	sortShareFiles(files)
	// Account for videos already present in the target directory (saved
	// before this task existed, by an older link, or before records were kept)
	// so follow progress counts previous episodes too.
	m.reconcileTargetSaved(ctx, t, q)
	res.NewFiles = len(files)
	if len(files) == 0 {
		return res, nil
	}
	if _, err := q.EnsureDir(ctx, t.SavePath); err != nil {
		return res, fmt.Errorf("准备保存目录失败: %w", err)
	}

	rule, hasRename, err := m.effectiveRule(t)
	if err != nil {
		return res, err
	}
	if !hasRename && t.Reorg.Enabled && len(t.Reorg.Rules) > 0 {
		rule = rename.Rule{Template: DefaultReorgTemplate}
		hasRename = true
	}
	if hasRename {
		if err := rule.Validate(); err != nil {
			return res, err
		}
	}

	totalSaved, err := m.st.ShareSavedCount(t.ID)
	if err != nil {
		return res, err
	}
	existingKeys := map[string]bool{}
	savedList, _ := m.st.ShareSavedList(t.ID)
	sp := strings.TrimSuffix(t.SavePath, "/")
	for _, sr := range savedList {
		rel := strings.TrimPrefix(sr.DstPath, sp)
		rel = strings.TrimPrefix(rel, "/")
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		name := sr.SavedName
		if name == "" {
			name = sr.FileName
		}
		existingKeys[targetDedupeKey(dir, name)] = true
	}
	priority := dedupe.Resolve(m.st.Config().DedupePriority)
	var candidates []plannedFile
	seq := totalSaved
	seqBySeason := map[int]int{}
	for _, sf := range files {
		seq++
		seqBySeason[sf.season]++
		desired := sf.entry.Name
		relDir := strings.Trim(sf.targetRelDir, "/")
		if hasRename {
			ctxRule := rename.Context{Task: t.Name, Seq: seq, Info: renameInfoForTask(t, sf.info), TMDBID: t.TmdbID, TMDBYear: renameTMDBYearForTask(t)}
			newPath, matched, aerr := rule.ApplyPathWithContext(sf.entry.Name, ctxRule)
			if aerr != nil {
				m.logs.Warn(0, "追更任务「%s」重命名规则错误（%s）：%v", t.Name, sf.entry.Name, aerr)
				res.Failed++
				continue
			}
			if matched && newPath != sf.entry.Name {
				if strings.Contains(newPath, "/") {
					// Directory-structured templates are rooted at SavePath.
					desired = path.Base(newPath)
					relDir = strings.Trim(path.Dir(newPath), "./")
					if relDir == "." {
						relDir = ""
					}
				} else {
					desired = newPath
				}
			}
		}
		key := targetDedupeKey(relDir, desired)
		if existingKeys[key] {
			res.Skipped++
			m.logs.Info(0, "追更任务「%s」重复优先级：已存在同前缀记录，跳过 %s → %s", t.Name, sf.entry.Name, path.Join(relDir, desired))
			continue
		}
		candidates = append(candidates, plannedFile{sf: sf, desired: desired, relDir: relDir})
	}
	if len(candidates) > 1 {
		groups := map[string][]plannedFile{}
		var keys []string
		for _, pf := range candidates {
			key := targetDedupeKey(pf.relDir, pf.desired)
			if _, ok := groups[key]; !ok {
				keys = append(keys, key)
			}
			groups[key] = append(groups[key], pf)
		}
		var chosen []plannedFile
		for _, key := range keys {
			grp := groups[key]
			best := bestCandidateIndex(priority, t.IgnoreExtension, grp)
			chosen = append(chosen, grp[best])
			for i, pf := range grp {
				if i == best {
					continue
				}
				res.Skipped++
				m.logs.Info(0, "追更任务「%s」重复优先级：前缀相同，保留 %s → %s（%d），跳过 %s → %s（%d）",
					t.Name, grp[best].sf.entry.Name, grp[best].desired, grp[best].sf.entry.Size, pf.sf.entry.Name, pf.desired, pf.sf.entry.Size)
			}
		}
		candidates = chosen
	}
	res.NewFiles = len(candidates)
	byDir := map[string][]plannedFile{}
	var dirOrder []string
	for _, pf := range candidates {
		if _, ok := byDir[pf.relDir]; !ok {
			dirOrder = append(dirOrder, pf.relDir)
		}
		byDir[pf.relDir] = append(byDir[pf.relDir], pf)
	}
	if len(candidates) == 0 {
		return res, nil
	}

	dirFID := map[string]string{}
	for _, relDir := range dirOrder {
		targetPath := t.SavePath
		if relDir != "" {
			targetPath = path.Join(t.SavePath, relDir)
		}
		fid, ok := dirFID[relDir]
		if !ok {
			fid, err = q.EnsureDir(ctx, targetPath)
			if err != nil {
				m.logs.Warn(0, "追更任务「%s」创建目录失败 %s: %v", t.Name, targetPath, err)
				res.Failed += len(byDir[relDir])
				continue
			}
			dirFID[relDir] = fid
		}
		existingEntries, err := q.List(ctx, fid)
		if err != nil {
			m.logs.Warn(0, "追更任务「%s」读取目标目录失败 %s: %v", t.Name, targetPath, err)
			res.Failed += len(byDir[relDir])
			continue
		}
		used := map[string]bool{}
		for _, e := range existingEntries {
			used[e.Name] = true
		}
		var chosen []plannedFile
		for _, pf := range byDir[relDir] {
			if used[pf.desired] {
				m.logs.Warn(0, "追更任务「%s」跳过已存在目标文件：%s", t.Name, pf.desired)
				res.Skipped++
				continue
			}
			used[pf.desired] = true
			chosen = append(chosen, pf)
		}
		for start := 0; start < len(chosen); start += 100 {
			end := start + 100
			if end > len(chosen) {
				end = len(chosen)
			}
			batch := chosen[start:end]
			fids := make([]string, len(batch))
			tokens := make([]string, len(batch))
			for i, pf := range batch {
				fids[i] = pf.sf.entry.FID
				tokens[i] = pf.sf.entry.Token
			}
			topFIDs, err := q.SaveShare(ctx, link.PwdID, stoken, fid, fids, tokens)
			if err != nil {
				m.logs.Warn(0, "追更任务「%s」转存失败（%d 个文件）：%v", t.Name, len(batch), err)
				res.Failed += len(batch)
				continue
			}
			if len(topFIDs) != len(batch) {
				m.logs.Warn(0, "追更任务「%s」转存结果数量不匹配：提交 %d，返回 %d", t.Name, len(batch), len(topFIDs))
				res.Failed += len(batch)
				continue
			}
			for i, pf := range batch {
				newFID := topFIDs[i]
				finalName := pf.desired
				if finalName != pf.sf.entry.Name {
					if err := q.Rename(ctx, newFID, finalName); err != nil {
						m.logs.Warn(0, "追更任务「%s」重命名失败 %s → %s: %v", t.Name, pf.sf.entry.Name, finalName, err)
						finalName = pf.sf.entry.Name
						res.Failed++
					} else {
						res.Renamed++
					}
				}
				srcPath := path.Join("/", pf.sf.srcRelDir, pf.sf.entry.Name)
				dstPath := path.Join(targetPath, finalName)
				episode := pf.sf.info.Episode
				if episode == 0 {
					if p := metaParse(pf.sf.entry.Name); p > 0 {
						episode = p
					} else if p := metaParse(finalName); p > 0 {
						episode = p
					}
				}
				if err := m.st.AddShareSaved(store.ShareSaved{
					TaskID: t.ID, SrcFID: pf.sf.entry.FID, SrcPath: srcPath, DstPath: dstPath,
					FileName: pf.sf.entry.Name, SavedName: finalName, Size: pf.sf.entry.Size,
					Season: pf.sf.season, Episode: episode,
				}); err != nil {
					m.logs.Warn(0, "追更任务「%s」写入转存记录失败：%v", t.Name, err)
				}
				res.Saved++
				if finalName != pf.sf.entry.Name {
					m.logs.Info(0, "追更任务「%s」已转存并重命名：%s → %s", t.Name, pf.sf.entry.Name, finalName)
				} else {
					m.logs.Info(0, "追更任务「%s」已转存：%s", t.Name, finalName)
				}
			}
		}
	}
	return res, nil
}

func metaParse(name string) int {
	info := media.Recognize(name, "", "", "")
	return info.Episode
}

func targetDedupeKey(relDir, filename string) string {
	relDir = strings.Trim(relDir, "/")
	if relDir == "." {
		relDir = ""
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	return strings.ToLower(path.Join(relDir, stem))
}

func sortShareFiles(files []shareFile) {
	for i := 1; i < len(files); i++ {
		for j := i; j > 0; j-- {
			a := path.Join(files[j-1].targetRelDir, files[j-1].entry.Name)
			b := path.Join(files[j].targetRelDir, files[j].entry.Name)
			if a <= b {
				break
			}
			files[j-1], files[j] = files[j], files[j-1]
		}
	}
}

func matchExtensions(name, exts string) bool {
	raw := strings.TrimSpace(exts)
	if raw == "" || raw == "*" {
		return true
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if ext == "" {
		return false
	}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	}) {
		p := strings.ToLower(strings.TrimSpace(part))
		p = strings.TrimPrefix(p, ".")
		if p == "*" || (p != "" && p == ext) {
			return true
		}
	}
	return false
}
