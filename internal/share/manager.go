// Package share implements scheduled Quark share-link auto-save tasks:
// recursively scan a share, filter files by extension, save only new files
// into a Quark folder (mirroring subdirectories), and optionally rename them
// with a user-defined rule. Saved-file records are stored in share_saved so
// later checks do not re-save the same file.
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

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/rename"
	"github.com/JzeroM/189pic/internal/store"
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

// Manager schedules and runs share tasks. It is independent from the sync
// engine and only shares the Quark client + store.
type Manager struct {
	st    *store.Store
	logs  *logx.Hub
	quark QuarkFunc

	mu      sync.Mutex
	running map[int64]context.CancelFunc
	sched   map[int64]context.CancelFunc
}

// New creates a manager and loads the current schedules.
func New(st *store.Store, logs *logx.Hub, qf QuarkFunc) *Manager {
	m := &Manager{
		st:      st,
		logs:    logs,
		quark:   qf,
		running: map[int64]context.CancelFunc{},
		sched:   map[int64]context.CancelFunc{},
	}
	m.ReloadScheduler()
	return m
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
		m.logs.Error(0, "读取分享任务失败: %v", err)
		return
	}
	m.mu.Lock()
	for id, cancel := range m.sched {
		cancel()
		delete(m.sched, id)
	}
	m.mu.Unlock()
	for _, t := range tasks {
		if !t.Enabled {
			continue
		}
		id := t.ID
		name := t.Name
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
							m.logs.Warn(0, "分享任务「%s」未启动: %v", name, err)
						}
					}
				}
			}
		}()
		m.logs.Info(0, "分享任务「%s」已启用，每 %d 分钟检查一次", name, t.IntervalMinutes)
	}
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
		return errors.New("分享任务不存在")
	}
	m.mu.Lock()
	if _, ok := m.running[id]; ok {
		m.mu.Unlock()
		return errors.New("该分享任务正在检查")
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
			m.logs.Error(0, "分享任务「%s」检查失败：%v", task.Name, err)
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
		return errors.New("分享任务未在运行")
	}
	cancel()
	return nil
}

// CheckNow runs one check synchronously (API/tests).
func (m *Manager) CheckNow(ctx context.Context, id int64) (Result, error) {
	task, err := m.st.ShareTask(id)
	if err != nil {
		return Result{}, errors.New("分享任务不存在")
	}
	return m.checkAndRecord(ctx, task)
}

func (m *Manager) checkAndRecord(ctx context.Context, t *store.ShareTask) (Result, error) {
	res, err := m.check(ctx, t)
	now := time.Now().Unix()
	if err != nil {
		status := "failed"
		msg := err.Error()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = "canceled"
			msg = "已停止"
		}
		_ = m.st.SetShareTaskResult(t.ID, status, msg, now)
		return res, err
	}
	status := "success"
	if res.Failed > 0 {
		if res.Saved > 0 {
			status = "partial"
		} else {
			status = "failed"
		}
	}
	msg := fmt.Sprintf("新增转存 %d，重命名 %d，跳过 %d，失败 %d", res.Saved, res.Renamed, res.Skipped, res.Failed)
	if res.Saved == 0 && res.Failed == 0 {
		msg = fmt.Sprintf("没有新文件（跳过 %d）", res.Skipped)
	}
	_ = m.st.SetShareTaskResult(t.ID, status, msg, now)
	m.logs.Info(0, "分享任务「%s」检查完成：%s", t.Name, msg)
	if rerr := m.reportProgress(context.Background(), t.ID); rerr != nil {
		m.logs.Warn(0, "分享任务「%s」上报追更进度失败：%v", t.Name, rerr)
	}
	return res, nil
}

type shareFile struct {
	entry  quark.ShareEntry
	relDir string
}

type plannedFile struct {
	sf      shareFile
	desired string
}

func (m *Manager) check(ctx context.Context, t *store.ShareTask) (Result, error) {
	var res Result
	q := m.quark()
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		return res, errors.New("未配置夸克 Cookie")
	}
	link, err := quark.ParseShareURL(t.ShareURL, t.Passcode)
	if err != nil {
		return res, err
	}
	stoken, err := q.ShareToken(ctx, link.PwdID, link.Passcode)
	if err != nil {
		return res, fmt.Errorf("获取分享凭证失败: %w", err)
	}
	entries, err := q.ListShare(ctx, link.PwdID, stoken, link.PdirFID)
	if err != nil {
		return res, fmt.Errorf("读取分享目录失败: %w", err)
	}
	if len(entries) == 0 {
		return res, errors.New("分享内容为空或已失效")
	}
	selFIDs := map[string]bool{}
	selPaths := map[string]bool{}
	for _, it := range t.SelectedItems {
		if it.FID != "" {
			selFIDs[it.FID] = true
		}
		if it.Path != "" {
			selPaths[it.Path] = true
		}
	}
	selectionActive := len(t.SelectedItems) > 0
	seenFIDs := map[string]bool{}
	seenPaths := map[string]bool{}
	visited := map[string]bool{}

	// A share whose root is a single folder is flattened into the save path
	// when no selection is active or exactly that root folder is selected.
	flattenSelected := false
	if len(entries) == 1 && entries[0].IsDir && link.PdirFID == "" {
		root := entries[0]
		rootPath := "/" + root.Name
		exactlyRoot := selectionActive && len(t.SelectedItems) == 1 && (selFIDs[root.FID] || selPaths[rootPath])
		if !selectionActive || exactlyRoot {
			flattenSelected = exactlyRoot
			seenFIDs[root.FID] = true
			seenPaths[rootPath] = true
			visited[root.FID] = true
			entries, err = q.ListShare(ctx, link.PwdID, stoken, root.FID)
			if err != nil {
				return res, fmt.Errorf("读取分享目录失败: %w", err)
			}
		}
	}

	var files []shareFile
	var walk func(list []quark.ShareEntry, relDir string, inherited bool) error
	walk = func(list []quark.ShareEntry, relDir string, inherited bool) error {
		for _, e := range list {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			relPath := "/" + strings.TrimPrefix(path.Join(relDir, e.Name), "/")
			isSel := selFIDs[e.FID] || selPaths[relPath]
			seenFIDs[e.FID] = true
			seenPaths[relPath] = true
			if e.IsDir {
				dirSelected := inherited || isSel
				includeBranch := !selectionActive || dirSelected
				if !includeBranch {
					prefix := relPath + "/"
					for p := range selPaths {
						if strings.HasPrefix(p, prefix) {
							includeBranch = true
							break
						}
					}
				}
				if !includeBranch || visited[e.FID] {
					continue
				}
				visited[e.FID] = true
				sub, err := q.ListShare(ctx, link.PwdID, stoken, e.FID)
				if err != nil {
					return fmt.Errorf("读取分享子目录「%s」失败: %w", e.Name, err)
				}
				if err := walk(sub, path.Join(relDir, e.Name), dirSelected); err != nil {
					return err
				}
				continue
			}
			if selectionActive && !inherited && !isSel {
				continue
			}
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
			files = append(files, shareFile{entry: e, relDir: relDir})
		}
		return nil
	}
	if err := walk(entries, "", flattenSelected); err != nil {
		return res, err
	}
	if selectionActive {
		for _, it := range t.SelectedItems {
			if (it.FID != "" && seenFIDs[it.FID]) || (it.Path != "" && seenPaths[it.Path]) {
				continue
			}
			m.logs.Warn(0, "分享任务「%s」已选目录/文件不存在，跳过：%s", t.Name, it.Path)
		}
	}
	sortShareFiles(files)
	res.NewFiles = len(files)
	if len(files) == 0 {
		return res, nil
	}

	// Resolve/create the save root once.
	if _, err := q.EnsureDir(ctx, t.SavePath); err != nil {
		return res, fmt.Errorf("准备保存目录失败: %w", err)
	}

	totalSaved, err := m.st.ShareSavedCount(t.ID)
	if err != nil {
		return res, err
	}
	rule := rename.Rule{Pattern: t.RenamePattern, Template: t.RenameTemplate}
	hasRename := strings.TrimSpace(t.RenameTemplate) != ""
	if hasRename {
		if err := rule.Validate(); err != nil {
			return res, err
		}
	}
	byDir := map[string][]plannedFile{}
	var dirOrder []string
	seq := totalSaved
	for _, sf := range files {
		seq++
		desired := sf.entry.Name
		if hasRename {
			newName, matched, aerr := rule.Apply(sf.entry.Name, t.Name, seq)
			if aerr != nil {
				m.logs.Warn(0, "分享任务「%s」重命名规则错误（%s）：%v", t.Name, sf.entry.Name, aerr)
				res.Failed++
				continue
			}
			if matched && newName != sf.entry.Name {
				desired = newName
			}
		}
		if _, ok := byDir[sf.relDir]; !ok {
			dirOrder = append(dirOrder, sf.relDir)
		}
		byDir[sf.relDir] = append(byDir[sf.relDir], plannedFile{sf: sf, desired: desired})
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
				m.logs.Warn(0, "分享任务「%s」创建目录失败 %s: %v", t.Name, targetPath, err)
				res.Failed += len(byDir[relDir])
				continue
			}
			dirFID[relDir] = fid
		}
		existingEntries, err := q.List(ctx, fid)
		if err != nil {
			m.logs.Warn(0, "分享任务「%s」读取目标目录失败 %s: %v", t.Name, targetPath, err)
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
				m.logs.Warn(0, "分享任务「%s」跳过已存在目标文件：%s", t.Name, pf.desired)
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
				m.logs.Warn(0, "分享任务「%s」转存失败（%d 个文件）：%v", t.Name, len(batch), err)
				res.Failed += len(batch)
				continue
			}
			if len(topFIDs) != len(batch) {
				m.logs.Warn(0, "分享任务「%s」转存结果数量不匹配：提交 %d，返回 %d", t.Name, len(batch), len(topFIDs))
				res.Failed += len(batch)
				continue
			}
			for i, pf := range batch {
				newFID := topFIDs[i]
				finalName := pf.desired
				if finalName != pf.sf.entry.Name {
					if err := q.Rename(ctx, newFID, finalName); err != nil {
						m.logs.Warn(0, "分享任务「%s」重命名失败 %s → %s: %v", t.Name, pf.sf.entry.Name, finalName, err)
						finalName = pf.sf.entry.Name
						res.Failed++
					} else {
						res.Renamed++
					}
				}
				srcPath := path.Join("/", pf.sf.relDir, pf.sf.entry.Name)
				dstPath := path.Join(targetPath, finalName)
				episode := 0
				if p := meta.ParseFilename(pf.sf.entry.Name); p.Episode > 0 {
					episode = p.Episode
				} else if p := meta.ParseFilename(finalName); p.Episode > 0 {
					episode = p.Episode
				}
				if err := m.st.AddShareSaved(store.ShareSaved{
					TaskID:    t.ID,
					SrcFID:    pf.sf.entry.FID,
					SrcPath:   srcPath,
					DstPath:   dstPath,
					FileName:  pf.sf.entry.Name,
					SavedName: finalName,
					Size:      pf.sf.entry.Size,
					Episode:   episode,
				}); err != nil {
					m.logs.Warn(0, "分享任务「%s」写入转存记录失败：%v", t.Name, err)
				}
				res.Saved++
				if finalName != pf.sf.entry.Name {
					m.logs.Info(0, "分享任务「%s」已转存并重命名：%s → %s", t.Name, pf.sf.entry.Name, finalName)
				} else {
					m.logs.Info(0, "分享任务「%s」已转存：%s", t.Name, finalName)
				}
			}
		}
	}
	return res, nil
}

func sortShareFiles(files []shareFile) {
	// Insertion sort by relative path keeps this package dependency-free while
	// giving a deterministic sequence for {seq}.
	for i := 1; i < len(files); i++ {
		for j := i; j > 0; j-- {
			a := path.Join(files[j-1].relDir, files[j-1].entry.Name)
			b := path.Join(files[j].relDir, files[j].entry.Name)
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
