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

type gateJob struct {
	Node         store.TransferNode
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	SourcePath   string `json:"sourcePath"`
	TargetPath   string `json:"targetPath"`
	ExternalGate bool   `json:"externalGate"`
	DeleteSource bool   `json:"deleteSource"`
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

// loadGateJobs fetches jobs from all enabled nodes (best effort per node).
func (s *Server) loadGateJobs(ctx context.Context) []gateJob {
	nodes, err := s.st.TransferNodes()
	if err != nil {
		return nil
	}
	var mu sync.Mutex
	var out []gateJob
	var wg sync.WaitGroup
	for i := range nodes {
		n := nodes[i]
		if !n.Enabled {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			nctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			status, raw, err := callNodeRaw(nctx, &n, http.MethodGet, "/api/integration/v1/jobs", nil)
			if err != nil || status != http.StatusOK {
				return
			}
			var list []gateJob
			if json.Unmarshal(raw, &list) != nil {
				return
			}
			for i := range list {
				list[i].Node = n
			}
			mu.Lock()
			out = append(out, list...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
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

// seasonTargetPath derives the saved directory for a season from saved file
// records (deepest unique/common directory). Falls back to SavePath only when
// there is no saved record for the season.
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
	if len(dirs) == 1 {
		for d := range dirs {
			return d, true
		}
	}
	if len(dirs) > 1 {
		// Common ancestor of all saved dirs for this season.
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
	return "", false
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

func queryGateProgress(ctx context.Context, j gateJob, target string, expected int) (gateProgressResp, bool) {
	var out gateProgressResp
	q := fmt.Sprintf("sourcePath=%s&expectedEpisodes=%d", urlQueryEscape(target), expected)
	nctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	status, raw, err := callNodeRaw(nctx, &j.Node, http.MethodGet, fmt.Sprintf("/api/integration/v1/jobs/%d/gate-progress?%s", j.ID, q), nil)
	if err != nil || status != http.StatusOK {
		return out, false
	}
	if json.Unmarshal(raw, &out) != nil {
		return out, false
	}
	return out, true
}

func urlQueryEscape(s string) string {
	// Minimal query escaping for paths.
	r := strings.NewReplacer("%", "%25", "&", "%26", "+", "%2B", " ", "%20", "#", "%23", "?", "%3F")
	return r.Replace(s)
}

// buildShareGateView computes gate match summary, total CAS progress and
// cleanup state for one share task. CAS progress is aggregated over all
// tracked seasons and all matched gate targets.
func (s *Server) buildShareGateView(ctx context.Context, t *store.ShareTask, saved []store.ShareSaved, prog share.Progress, gateJobs []gateJob) shareTaskView {
	v := shareTaskView{ShareTask: *t}
	v.SavedCount = len(saved)
	v.Progress = prog
	v.LastUpdateAt = t.LastNewAt
	if v.LastUpdateAt == 0 {
		for _, r := range saved {
			if r.SavedAt > v.LastUpdateAt {
				v.LastUpdateAt = r.SavedAt
			}
		}
	}
	if v.LastUpdateAt == 0 && !t.CreatedAt.IsZero() {
		v.LastUpdateAt = t.CreatedAt.Unix()
	}
	if tasks, err := s.st.SourceCleanupTasksForShare(t.ID); err == nil {
		v.Cleanups = tasks
		for i := len(tasks) - 1; i >= 0; i-- {
			if tasks[i].Status != "cancelled" {
				v.CleanupStatus = tasks[i].Status
				if tasks[i].Error != "" && v.CleanupError == "" {
					v.CleanupError = tasks[i].Error
				}
				break
			}
		}
	}
	matched := matchGateJobs(t, gateJobs)
	v.GateMatched = len(matched) > 0
	if !v.GateMatched {
		return v
	}
	for _, j := range matched {
		label := j.Node.Name + " / " + j.Name
		v.MatchedJobs = append(v.MatchedJobs, label)
	}
	if prog.Mode == "tv" && len(prog.Seasons) > 0 {
		for _, j := range matched {
			for _, sp := range prog.Seasons {
				if sp.Total <= 0 {
					continue
				}
				v.CASTotal += sp.Total
				target, ok := seasonTargetPath(t, saved, sp.Season)
				if !ok {
					continue
				}
				if !gatePathWithin(target, cleanGatePath(j.SourcePath)) {
					continue
				}
				if gp, ok := queryGateProgress(ctx, j, target, sp.Total); ok {
					v.CASHave += gp.CASDone
				}
			}
		}
	} else if prog.Mode == "files" {
		for _, j := range matched {
			target := cleanGatePath(t.SavePath)
			if gp, ok := queryGateProgress(ctx, j, target, 0); ok {
				v.CASHave += gp.CASDone
				v.CASTotal += gp.Videos
			}
		}
	}
	if v.CASTotal > 0 {
		if v.CASHave > v.CASTotal {
			v.CASHave = v.CASTotal
		}
		v.CASPercent = float64(v.CASHave) / float64(v.CASTotal) * 100
		v.CASComplete = v.CASHave >= v.CASTotal
	}
	return v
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
	if err != nil || t == nil {
		return
	}
	saved, _ := s.st.ShareSavedList(t.ID)
	prog := share.ComputeProgress(t, saved)
	jobs := s.loadGateJobs(ctx)
	matched := matchGateJobs(t, jobs)
	if len(matched) == 0 {
		return
	}
	if manual {
		for _, j := range matched {
			task := &store.SourceCleanupTask{
				ShareTaskID: t.ID, NodeID: j.Node.ID, JobID: j.ID, JobName: j.Name,
				Season: 0, SourcePath: cleanGatePath(t.SavePath), ExpectedEpisodes: 0, Force: true,
			}
			_, _ = s.st.EnsureSourceCleanupTask(task, reset)
		}
	} else {
		if len(prog.Seasons) == 0 {
			return
		}
		existing, _ := s.st.SourceCleanupTasksForShare(t.ID)
		existingByKey := map[string]store.SourceCleanupTask{}
		for _, tk := range existing {
			existingByKey[fmt.Sprintf("%d|%d|%d|%s", tk.NodeID, tk.JobID, tk.Season, tk.SourcePath)] = tk
		}
		for _, j := range matched {
			for _, sp := range prog.Seasons {
				if sp.Total <= 0 || !sp.Complete {
					continue
				}
				target, ok := seasonTargetPath(t, saved, sp.Season)
				if !ok {
					target = cleanGatePath(t.SavePath)
				}
				if !gatePathWithin(target, cleanGatePath(j.SourcePath)) {
					continue
				}
				task := &store.SourceCleanupTask{
					ShareTaskID: t.ID, NodeID: j.Node.ID, JobID: j.ID, JobName: j.Name,
					Season: sp.Season, SourcePath: target, ExpectedEpisodes: sp.Total,
				}
				reset := false
				if old, ok := existingByKey[fmt.Sprintf("%d|%d|%d|%s", j.Node.ID, j.ID, sp.Season, target)]; ok && old.Status == "success" {
					for _, r := range saved {
						if r.Season == sp.Season && r.SavedAt > old.UpdatedAt {
							reset = true
							break
						}
					}
				}
				_, _ = s.st.EnsureSourceCleanupTask(task, reset)
			}
		}
	}
	s.processCleanupTasks(ctx, t.ID)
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
	}
}

func (s *Server) executeCleanupTask(ctx context.Context, task *store.SourceCleanupTask) {
	attempts := task.Attempts + 1
	_ = s.st.MarkSourceCleanupTaskRunning(task.ID)
	n, err := s.st.TransferNode(task.NodeID)
	if err != nil || n == nil || !n.Enabled {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "pending", 0, 0, "节点离线或已禁用，等待重试", attempts)
		return
	}
	body, _ := json.Marshal(map[string]any{
		"sourcePath":       task.SourcePath,
		"expectedEpisodes": task.ExpectedEpisodes,
		"force":            task.Force,
	})
	nctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	status, raw, err := callNodeRawTimeout(nctx, n, http.MethodPost, fmt.Sprintf("/api/integration/v1/jobs/%d/cleanup-source", task.JobID), body, 10*time.Minute)
	if err != nil {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "pending", 0, 0, "节点离线，等待重试: "+err.Error(), attempts)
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
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "failed", 0, 0, msg, attempts)
		return
	}
	var res cleanupNodeResp
	if err := json.Unmarshal(raw, &res); err != nil {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "failed", 0, 0, "解析节点清理结果失败: "+err.Error(), attempts)
		return
	}
	if res.Blocked {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "blocked", res.DeletedFiles, res.DeletedDirs, res.Error, attempts)
		return
	}
	if res.Error != "" && !res.OK {
		_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "failed", res.DeletedFiles, res.DeletedDirs, res.Error, attempts)
		return
	}
	_ = s.st.UpdateSourceCleanupTaskResult(task.ID, "success", res.DeletedFiles, res.DeletedDirs, "", attempts)
}

func (s *Server) cleanupLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		tasks, _ := s.st.SourceCleanupTasksRetryable()
		for i := range tasks {
			// Tasks whose share task was deleted are cancelled on deletion;
			// otherwise retry pending/blocked/failed work.
			if _, err := s.st.ShareTask(tasks[i].ShareTaskID); err != nil {
				_ = s.st.UpdateSourceCleanupTaskResult(tasks[i].ID, "cancelled", tasks[i].DeletedFiles, tasks[i].DeletedDirs, "分享任务已删除", tasks[i].Attempts)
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
