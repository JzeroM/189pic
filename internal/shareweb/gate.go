package shareweb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/share"
	"github.com/JzeroM/189pic/internal/store"
)

type gateLiveFile struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

type gateLiveSnapshot struct {
	Files []gateLiveFile `json:"files"`
}

type gateJob struct {
	Node         store.TransferNode
	ID           int64             `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	SourcePath   string            `json:"sourcePath"`
	TargetPath   string            `json:"targetPath"`
	ExternalGate bool              `json:"externalGate"`
	DeleteSource bool              `json:"deleteSource"`
	Running      bool              `json:"running"`
	Live         *gateLiveSnapshot `json:"live,omitempty"`
}

type gateProgressResp struct {
	JobID      int64  `json:"jobId"`
	SourcePath string `json:"sourcePath"`
	Exists     bool   `json:"exists"`
	Videos     int    `json:"videos"`
	CASDone    int    `json:"casDone"`
	CASMissing int    `json:"casMissing"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
}

type shareGateStatus struct {
	ID           int64    `json:"id"`
	GateMatched  bool     `json:"gateMatched"`
	MatchedJobs  []string `json:"matchedJobs"`
	CASHave      int      `json:"casHave"`
	CASTotal     int      `json:"casTotal"`
	CASPercent   float64  `json:"casPercent"`
	CASComplete  bool     `json:"casComplete"`
	Transferring bool     `json:"transferring"`
}

type cleanupNodeResp struct {
	OK           bool   `json:"ok"`
	Blocked      bool   `json:"blocked,omitempty"`
	Error        string `json:"error,omitempty"`
	DeletedFiles int    `json:"deletedFiles"`
	DeletedDirs  int    `json:"deletedDirs"`
	Videos       int    `json:"videos"`
	CASDone      int    `json:"casDone"`
}

func cleanGatePath(p string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(p), func(r rune) bool { return r == '/' || r == '\\' })
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		out = append(out, part)
	}
	return "/" + strings.Join(out, "/")
}

func gatePathWithin(child, parent string) bool {
	return child == parent || strings.HasPrefix(child, parent+"/")
}

func callNodeRawTimeout(ctx context.Context, n *store.TransferNode, method, apiPath string, body []byte, timeout time.Duration) (int, []byte, error) {
	if n == nil {
		return 0, nil, fmt.Errorf("节点为空")
	}
	base := strings.TrimRight(strings.TrimSpace(n.URL), "/")
	if base == "" {
		return 0, nil, fmt.Errorf("节点地址为空")
	}
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, base+apiPath, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(n.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(n.Token))
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, nil
}

func matchGateJobs(t *store.ShareTask, jobs []gateJob) []gateJob {
	if t == nil {
		return nil
	}
	save := cleanGatePath(t.SavePath)
	var out []gateJob
	for _, j := range jobs {
		if j.Kind != "" && j.Kind != "quark" {
			continue
		}
		if !j.ExternalGate || !j.DeleteSource {
			continue
		}
		root := cleanGatePath(j.SourcePath)
		if !gatePathWithin(save, root) {
			continue
		}
		out = append(out, j)
	}
	return out
}

// targetPathFromSavedDirs derives the saved directory from a set of saved
// file directories (deepest unique/common directory), falling back to SavePath.
func targetPathFromSavedDirs(t *store.ShareTask, dirs map[string]bool) (string, bool) {
	if t == nil {
		return "", false
	}
	if len(dirs) == 1 {
		for d := range dirs {
			return d, true
		}
	}
	if len(dirs) > 1 {
		// Common ancestor of all saved dirs.
		var paths [][]string
		for d := range dirs {
			paths = append(paths, strings.Split(strings.Trim(d, "/"), "/"))
		}
		common := paths[0]
		for _, p := range paths[1:] {
			n := len(common)
			if len(p) < n {
				n = len(p)
			}
			i := 0
			for i < n && common[i] == p[i] {
				i++
			}
			common = common[:i]
		}
		if len(common) > 0 {
			return "/" + strings.Join(common, "/"), true
		}
	}
	save := cleanGatePath(t.SavePath)
	if save != "" && save != "/" {
		return save, true
	}
	return "", false
}

// seasonTargetPath derives the saved directory for a season from saved file
// records. Falls back to SavePath only when there is no saved record for the season.
func seasonTargetPath(t *store.ShareTask, saved []store.ShareSaved, season int) (string, bool) {
	if t == nil {
		return "", false
	}
	dirs := map[string]bool{}
	for _, r := range saved {
		sn := r.Season
		if sn == 0 {
			// Best effort filename parse for older records.
			if ps, _ := seasonEpisodeName(r.FileName); ps != 0 {
				sn = ps
			}
		}
		if sn != season {
			continue
		}
		if r.DstPath != "" {
			dirs[cleanGatePath(path.Dir(r.DstPath))] = true
		}
	}
	return targetPathFromSavedDirs(t, dirs)
}

// allSavedTargetPath derives the saved directory across all saved records
// (used for movie / files-mode gate cleanup).
func allSavedTargetPath(t *store.ShareTask, saved []store.ShareSaved) (string, bool) {
	if t == nil {
		return "", false
	}
	dirs := map[string]bool{}
	for _, r := range saved {
		if r.DstPath != "" {
			dirs[cleanGatePath(path.Dir(r.DstPath))] = true
		}
	}
	return targetPathFromSavedDirs(t, dirs)
}

func seasonEpisodeName(name string) (int, int) {
	low := strings.ToLower(name)
	// SxxExx / Season x patterns sufficient for older saved records.
	parseNum := func(s string) int {
		n := 0
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				if i == 0 {
					return 0
				}
				break
			}
			n = n*10 + int(s[i]-'0')
		}
		return n
	}
	if i := strings.Index(low, "s"); i >= 0 && i+3 < len(low) && low[i+1] >= '0' && low[i+1] <= '9' {
		s := parseNum(low[i+1:])
		j := i + 1
		for j < len(low) && low[j] >= '0' && low[j] <= '9' {
			j++
		}
		if j < len(low) && low[j] == 'e' {
			e := parseNum(low[j+1:])
			if s > 0 && e > 0 {
				return s, e
			}
		}
	}
	if i := strings.Index(low, "season"); i >= 0 {
		rest := strings.TrimSpace(low[i+6:])
		rest = strings.TrimLeft(rest, " ._-")
		s := parseNum(rest)
		if s > 0 {
			return s, 0
		}
	}
	return 0, 0
}

func urlQueryEscape(s string) string {
	// Minimal query escaping for paths.
	r := strings.NewReplacer("%", "%25", "&", "%26", "+", "%2B", " ", "%20", "#", "%23", "?", "%3F")
	return r.Replace(s)
}

// gateJobTransferring reports whether this share task has a file in the
// matched gate job's in-progress queue (running/paused). The file path must
// fall under the share task's SavePath so a broad gate job covering multiple
// shows only marks the corresponding card.
func gateJobTransferring(t *store.ShareTask, j gateJob) bool {
	if t == nil || !j.Running || j.Live == nil {
		return false
	}
	root := cleanGatePath(j.SourcePath)
	save := cleanGatePath(t.SavePath)
	for _, f := range j.Live.Files {
		if f.Status != "running" && f.Status != "paused" {
			continue
		}
		fp := strings.TrimSpace(f.Path)
		if fp == "" {
			continue
		}
		var full string
		if strings.HasPrefix(fp, "/") {
			full = cleanGatePath(fp)
		} else {
			full = cleanGatePath(path.Join(root, fp))
		}
		if gatePathWithin(full, save) {
			return true
		}
	}
	return false
}

// buildShareGateStatus computes remote gate status for one share task: gate
// job match, CAS progress, and whether a matched gate job is transferring.
func (s *Server) buildShareGateStatus(ctx context.Context, t *store.ShareTask, saved []store.ShareSaved, prog share.Progress, gateJobs []gateJob) shareGateStatus {
	st := shareGateStatus{ID: t.ID}
	matched := matchGateJobs(t, gateJobs)
	st.GateMatched = len(matched) > 0
	if !st.GateMatched {
		return st
	}
	for _, j := range matched {
		st.MatchedJobs = append(st.MatchedJobs, j.Node.Name+" / "+j.Name)
		if gateJobTransferring(t, j) {
			st.Transferring = true
		}
	}
	type gpReq struct {
		job      gateJob
		target   string
		expected int
		files    bool
	}
	var reqs []gpReq
	if prog.Mode == "tv" && len(prog.Seasons) > 0 {
		for _, j := range matched {
			for _, sp := range prog.Seasons {
				if sp.Total <= 0 {
					continue
				}
				st.CASTotal += sp.Total
				target, ok := seasonTargetPath(t, saved, sp.Season)
				if !ok || !gatePathWithin(target, cleanGatePath(j.SourcePath)) {
					continue
				}
				reqs = append(reqs, gpReq{job: j, target: target, expected: sp.Total})
			}
		}
	} else if prog.Mode == "files" {
		target := cleanGatePath(t.SavePath)
		for _, j := range matched {
			if !gatePathWithin(target, cleanGatePath(j.SourcePath)) {
				continue
			}
			reqs = append(reqs, gpReq{job: j, target: target, files: true})
		}
	}
	type gpResult struct {
		req gpReq
		gp  gateProgressResp
		ok  bool
	}
	if len(reqs) > 0 {
		ch := make(chan gpResult, len(reqs))
		var wg sync.WaitGroup
		for _, req := range reqs {
			req := req
			wg.Add(1)
			go func() {
				defer wg.Done()
				gp, ok := s.queryGateProgressCached(ctx, req.job, req.target, req.expected)
				ch <- gpResult{req: req, gp: gp, ok: ok}
			}()
		}
		wg.Wait()
		close(ch)
		for r := range ch {
			if !r.ok {
				continue
			}
			st.CASHave += r.gp.CASDone
			if r.req.files {
				st.CASTotal += r.gp.Videos
			}
		}
	}
	if st.CASTotal > 0 {
		if st.CASHave > st.CASTotal {
			st.CASHave = st.CASTotal
		}
		st.CASPercent = float64(st.CASHave) / float64(st.CASTotal) * 100
		st.CASComplete = st.CASHave >= st.CASTotal
	}
	return st
}

const cleanupRunningStaleAfter = 15 * time.Minute

type cleanupTarget struct {
	Job        gateJob
	Season     int
	SourcePath string
	Expected   int
}

func cleanupTargetKey(nodeID, jobID int64, season int, sourcePath string) string {
	return fmt.Sprintf("%d|%d|%d|%s", nodeID, jobID, season, cleanGatePath(sourcePath))
}

func cleanupSeasonsForTask(t *store.ShareTask, prog share.Progress) []share.SeasonProgress {
	if t == nil || prog.Mode != "tv" {
		return nil
	}
	if len(prog.Seasons) > 0 {
		return prog.Seasons
	}
	var out []share.SeasonProgress
	for _, s := range t.TmdbSeasons {
		if s.EpisodeCount > 0 {
			out = append(out, share.SeasonProgress{Season: s.SeasonNumber, Total: s.EpisodeCount})
		}
	}
	if len(out) == 0 && t.TmdbTotalEpisodes > 0 {
		sn := t.TmdbSeason
		if sn < 0 {
			sn = 0
		}
		out = append(out, share.SeasonProgress{Season: sn, Total: t.TmdbTotalEpisodes})
	}
	return out
}

// expectedCleanupTargets describes every gate cleanup target required before a
// follow task can be archived. For manual complete tasks one force target per
// matched gate job covers the whole SavePath.
func expectedCleanupTargets(t *store.ShareTask, saved []store.ShareSaved, prog share.Progress, matched []gateJob, manual bool) []cleanupTarget {
	if t == nil || len(matched) == 0 {
		return nil
	}
	var out []cleanupTarget
	if manual {
		src := cleanGatePath(t.SavePath)
		for _, j := range matched {
			if gatePathWithin(src, cleanGatePath(j.SourcePath)) {
				out = append(out, cleanupTarget{Job: j, Season: 0, SourcePath: src, Expected: 0})
			}
		}
		return out
	}
	switch prog.Mode {
	case "tv":
		seasons := cleanupSeasonsForTask(t, prog)
		for _, j := range matched {
			for _, sp := range seasons {
				if sp.Total <= 0 {
					continue
				}
				target, ok := seasonTargetPath(t, saved, sp.Season)
				if !ok {
					target = cleanGatePath(t.SavePath)
				}
				if !gatePathWithin(target, cleanGatePath(j.SourcePath)) {
					continue
				}
				out = append(out, cleanupTarget{Job: j, Season: sp.Season, SourcePath: target, Expected: sp.Total})
			}
		}
	case "movie":
		target, ok := allSavedTargetPath(t, saved)
		if !ok {
			target = cleanGatePath(t.SavePath)
		}
		for _, j := range matched {
			if gatePathWithin(target, cleanGatePath(j.SourcePath)) {
				out = append(out, cleanupTarget{Job: j, Season: 0, SourcePath: target, Expected: 1})
			}
		}
	default:
		target, ok := allSavedTargetPath(t, saved)
		if !ok {
			target = cleanGatePath(t.SavePath)
		}
		for _, j := range matched {
			if gatePathWithin(target, cleanGatePath(j.SourcePath)) {
				out = append(out, cleanupTarget{Job: j, Season: 0, SourcePath: target, Expected: 0})
			}
		}
	}
	return out
}

func cleanupCASProgressComplete(target cleanupTarget, gp gateProgressResp) bool {
	if target.Expected > 0 {
		return gp.CASDone >= target.Expected
	}
	return gp.Videos > 0 && gp.CASDone >= gp.Videos
}

// reconcileShareCleanups matches share follow progress to gate jobs and
// ensures per-season (or manual force) cleanup tasks exist.
func (s *Server) reconcileShareCleanups(taskID int64, manual bool) {
	s.reconcileShareCleanupsEx(taskID, manual, manual)
}

func (s *Server) reconcileShareCleanupsEx(taskID int64, manual, reset bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	t, err := s.st.ShareTask(taskID)
	if err != nil || t == nil || t.ArchivedAt > 0 {
		return
	}
	saved, _ := s.st.ShareSavedList(t.ID)
	prog := share.ComputeProgress(t, saved)
	jobs := s.loadGateJobs(ctx)
	matched := matchGateJobs(t, jobs)
	if len(matched) == 0 {
		return
	}
	targets := expectedCleanupTargets(t, saved, prog, matched, manual)
	if len(targets) == 0 {
		return
	}
	existing, _ := s.st.SourceCleanupTasksForShare(t.ID)
	existingByKey := map[string]store.SourceCleanupTask{}
	for _, tk := range existing {
		existingByKey[cleanupTargetKey(tk.NodeID, tk.JobID, tk.Season, tk.SourcePath)] = tk
	}
	for _, target := range targets {
		task := &store.SourceCleanupTask{
			ShareTaskID: t.ID, NodeID: target.Job.Node.ID, JobID: target.Job.ID, JobName: target.Job.Name,
			Season: target.Season, SourcePath: target.SourcePath, ExpectedEpisodes: target.Expected,
		}
		taskReset := false
		if manual {
			task.Force = true
			task.ExpectedEpisodes = 0
			task.SourcePath = cleanGatePath(t.SavePath)
			taskReset = reset
		} else {
			gp, ok, _ := fetchGateProgress(ctx, target.Job, target.SourcePath, target.Expected)
			if !ok || !cleanupCASProgressComplete(target, gp) {
				continue
			}
			if old, ok := existingByKey[cleanupTargetKey(target.Job.Node.ID, target.Job.ID, target.Season, target.SourcePath)]; ok && old.Status == "success" {
				for _, r := range saved {
					if r.SavedAt > old.UpdatedAt {
						taskReset = true
						break
					}
				}
			}
		}
		_, _ = s.st.EnsureSourceCleanupTask(task, taskReset)
	}
	s.processCleanupTasks(ctx, t.ID)
	s.maybeArchiveShare(t.ID)
}

func (s *Server) processCleanupTasks(ctx context.Context, shareID int64) {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	tasks, err := s.st.SourceCleanupTasksForShare(shareID)
	if err != nil {
		return
	}
	for i := range tasks {
		task := tasks[i]
		switch task.Status {
		case "pending", "blocked", "failed":
		default:
			continue
		}
		s.executeCleanupTask(ctx, &task)
		s.invalidateGateProgressCache()
	}
}

// maybeArchiveShare marks a gate-cleaned follow task archived only after every
// expected cleanup target has completed successfully.
func (s *Server) maybeArchiveShare(shareID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t, err := s.st.ShareTask(shareID)
	if err != nil || t == nil || t.ArchivedAt > 0 {
		return
	}
	tasks, err := s.st.SourceCleanupTasksForShare(shareID)
	if err != nil {
		return
	}
	active := make([]store.SourceCleanupTask, 0, len(tasks))
	successKeys := map[string]bool{}
	totalFiles, totalDirs := 0, 0
	for _, tk := range tasks {
		if tk.Status == "cancelled" {
			continue
		}
		active = append(active, tk)
		if tk.Status != "success" {
			return
		}
		successKeys[cleanupTargetKey(tk.NodeID, tk.JobID, tk.Season, tk.SourcePath)] = true
		totalFiles += tk.DeletedFiles
		totalDirs += tk.DeletedDirs
	}
	if len(active) == 0 {
		return
	}
	saved, _ := s.st.ShareSavedList(shareID)
	prog := share.ComputeProgress(t, saved)
	jobs := s.loadGateJobs(ctx)
	matched := matchGateJobs(t, jobs)
	if len(matched) == 0 {
		return
	}
	targets := expectedCleanupTargets(t, saved, prog, matched, t.ManualComplete)
	if len(targets) == 0 {
		return
	}
	for _, tg := range targets {
		if !successKeys[cleanupTargetKey(tg.Job.Node.ID, tg.Job.ID, tg.Season, tg.SourcePath)] {
			return
		}
	}
	if _, err := s.manager.ArchiveGateCleanup(shareID, totalFiles, totalDirs); err != nil {
		s.logs.Warn(0, "门控任务自动归档失败（追更任务 #%d）: %v", shareID, err)
	}
}

func (s *Server) executeCleanupTask(_ context.Context, task *store.SourceCleanupTask) {
	attempts := task.Attempts + 1
	_ = s.st.MarkSourceCleanupTaskRunning(task.ID)
	completed := false
	finish := func(status string, deletedFiles, deletedDirs int, errMsg string) {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, status, deletedFiles, deletedDirs, errMsg, attempts)
		completed = true
	}
	defer func() {
		if r := recover(); r != nil {
			_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "pending", 0, 0, fmt.Sprintf("清理任务异常中断: %v", r), attempts)
			return
		}
		if !completed {
			if cur, _ := s.st.SourceCleanupTask(task.ID); cur != nil && cur.Status == "running" {
				_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "pending", 0, 0, "清理中断，已自动恢复重试", attempts)
			}
		}
	}()
	n, err := s.st.TransferNode(task.NodeID)
	if err != nil || n == nil || !n.Enabled {
		finish("pending", 0, 0, "节点离线或已禁用，等待重试")
		return
	}
	body, _ := json.Marshal(map[string]any{
		"sourcePath":       task.SourcePath,
		"expectedEpisodes": task.ExpectedEpisodes,
		"force":            task.Force,
	})
	nctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	status, raw, err := callNodeRawTimeout(nctx, n, http.MethodPost, fmt.Sprintf("/api/integration/v1/jobs/%d/cleanup-source", task.JobID), body, 10*time.Minute)
	if err != nil {
		finish("pending", 0, 0, "节点离线，等待重试: "+err.Error())
		return
	}
	if status != http.StatusOK {
		msg := strings.TrimSpace(string(raw))
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m["error"] != nil {
			msg = fmt.Sprint(m["error"])
		}
		if msg == "" {
			msg = fmt.Sprintf("节点返回 HTTP %d", status)
		}
		finish("failed", 0, 0, msg)
		return
	}
	var res cleanupNodeResp
	if err := json.Unmarshal(raw, &res); err != nil {
		finish("failed", 0, 0, "解析节点清理结果失败: "+err.Error())
		return
	}
	if res.Blocked {
		finish("blocked", res.DeletedFiles, res.DeletedDirs, res.Error)
		return
	}
	if res.Error != "" && !res.OK {
		finish("failed", res.DeletedFiles, res.DeletedDirs, res.Error)
		return
	}
	finish("success", res.DeletedFiles, res.DeletedDirs, "")
}

func (s *Server) cleanupLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		staleBefore := time.Now().Add(-cleanupRunningStaleAfter).Unix()
		_, _ = s.st.RecoverStaleSourceCleanupTasks(staleBefore, "清理执行超时中断，已自动恢复重试")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		tasks, _ := s.st.SourceCleanupTasksRetryable()
		for i := range tasks {
			// Tasks whose share task was deleted are cancelled on deletion;
			// otherwise retry pending/blocked/failed work.
			if _, err := s.st.ShareTask(tasks[i].ShareTaskID); err != nil {
				_ = s.st.UpdateSourceCleanupTaskResult(tasks[i].ID, "cancelled", tasks[i].DeletedFiles, tasks[i].DeletedDirs, "追更任务已删除", tasks[i].Attempts)
				continue
			}
			s.cleanupMu.Lock()
			cur, _ := s.st.SourceCleanupTask(tasks[i].ID)
			if cur != nil && (cur.Status == "pending" || cur.Status == "blocked" || cur.Status == "failed") {
				s.executeCleanupTask(ctx, cur)
			}
			s.cleanupMu.Unlock()
		}
		shares, _ := s.st.ShareTasks()
		for i := range shares {
			select {
			case <-ctx.Done():
				cancel()
				return
			default:
			}
			s.reconcileShareCleanupsEx(shares[i].ID, shares[i].ManualComplete, false)
		}
		cancel()
	}
}
