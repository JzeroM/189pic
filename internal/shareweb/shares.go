package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/rename"
	"github.com/JzeroM/189pic/internal/share"
	"github.com/JzeroM/189pic/internal/store"
)

func (s *Server) shareToken(ctx context.Context, accountID int64, pwdID, passcode string) (string, error) {
	key := fmt.Sprintf("%d|%s|%s", accountID, pwdID, passcode)
	s.tokMu.Lock()
	if t, ok := s.tokens[key]; ok && time.Now().Before(t.exp) {
		s.tokMu.Unlock()
		return t.stoken, nil
	}
	s.tokMu.Unlock()
	q := s.QuarkFor(accountID)
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		if accountID > 0 {
			return "", errors.New("所选工作台夸克账号不存在或未配置 Cookie")
		}
		return "", errors.New("未配置夸克 Cookie")
	}
	st, err := q.ShareToken(ctx, pwdID, passcode)
	if err != nil {
		return "", err
	}
	s.tokMu.Lock()
	s.tokens[key] = shareToken{stoken: st, exp: time.Now().Add(5 * time.Minute)}
	s.tokMu.Unlock()
	return st, nil
}

func (s *Server) dropShareToken(key string) {
	s.tokMu.Lock()
	delete(s.tokens, key)
	s.tokMu.Unlock()
}

func shouldRetryShareBrowse(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"分享不存在", "链接不存在", "分享已取消", "已被取消", "链接已过期", "分享已过期",
		"链接已失效", "链接失效", "share expired", "share not found",
	} {
		if strings.Contains(low, tok) {
			return false
		}
	}
	return true
}

func (s *Server) browseShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ShareURL       string `json:"shareUrl"`
		Passcode       string `json:"passcode"`
		PdirFID        string `json:"pdirFid"`
		QuarkAccountID int64  `json:"quarkAccountId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	link, err := quark.ParseShareURL(req.ShareURL, req.Passcode)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	key := fmt.Sprintf("share|%d|%s|%s|%s", req.QuarkAccountID, link.PwdID, link.Passcode, req.PdirFID)
	tokKey := fmt.Sprintf("%d|%s|%s", req.QuarkAccountID, link.PwdID, link.Passcode)
	force := r.URL.Query().Get("refresh") == "1"
	data, err := s.cachedBrowseJSON(ctx, key, 30*time.Second, force, func(ctx context.Context) ([]byte, error) {
		q := s.QuarkFor(req.QuarkAccountID)
		if q == nil {
			return nil, errors.New("所选工作台夸克账号不存在")
		}
		stoken, err := s.shareToken(ctx, req.QuarkAccountID, link.PwdID, link.Passcode)
		if err != nil {
			return nil, errors.New("读取分享失败: " + err.Error())
		}
		entries, err := q.ListShare(ctx, link.PwdID, stoken, req.PdirFID)
		if err != nil && shouldRetryShareBrowse(err) {
			s.dropShareToken(tokKey)
			if st2, terr := s.shareToken(ctx, req.QuarkAccountID, link.PwdID, link.Passcode); terr == nil {
				if entries2, lerr := q.ListShare(ctx, link.PwdID, st2, req.PdirFID); lerr == nil {
					entries, err = entries2, nil
				} else {
					err = lerr
				}
			}
		}
		if err != nil {
			return nil, errors.New("读取分享目录失败: " + err.Error())
		}
		type item struct {
			FID   string `json:"fid"`
			Name  string `json:"name"`
			IsDir bool   `json:"isDir"`
			Size  int64  `json:"size"`
		}
		out := make([]item, 0, len(entries))
		for _, e := range entries {
			out = append(out, item{FID: e.FID, Name: e.Name, IsDir: e.IsDir, Size: e.Size})
		}
		return json.Marshal(out)
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeRawPass(w, http.StatusOK, data)
}

type shareTaskView struct {
	store.ShareTask
	Running          bool                      `json:"running"`
	SavedCount       int                       `json:"savedCount"`
	Progress         share.Progress            `json:"progress"`
	QuarkAccountName string                    `json:"quarkAccountName,omitempty"`
	TransferNodeName string                    `json:"transferNodeName,omitempty"`
	LastUpdateAt     int64                     `json:"lastUpdateAt"`
	GateMatched      bool                      `json:"gateMatched"`
	MatchedJobs      []string                  `json:"matchedJobs,omitempty"`
	CASHave          int                       `json:"casHave"`
	CASTotal         int                       `json:"casTotal"`
	CASPercent       float64                   `json:"casPercent"`
	CASComplete      bool                      `json:"casComplete"`
	Transferring     bool                      `json:"transferring"`
	Cleanups         []store.SourceCleanupTask `json:"cleanups,omitempty"`
	CleanupStatus    string                    `json:"cleanupStatus,omitempty"`
	CleanupError     string                    `json:"cleanupError,omitempty"`
}

func (s *Server) localShareView(t *store.ShareTask, saved []store.ShareSaved, prog share.Progress) shareTaskView {
	v := shareTaskView{ShareTask: *t, SavedCount: len(saved), Progress: prog}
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
	v.Running = s.manager.IsRunning(t.ID)
	if t.QuarkAccountID > 0 {
		if a, err := s.st.CloudAccount(t.QuarkAccountID); err == nil {
			v.QuarkAccountName = a.Name
		}
	}
	if t.TransferNodeID > 0 {
		if n, err := s.st.TransferNode(t.TransferNodeID); err == nil && n != nil {
			v.TransferNodeName = n.Name
		}
	}
	return v
}

// listShares returns local share data immediately. Remote gate status is
// fetched separately by /api/shares/gate-status so slow/offline nodes never
// block opening the follow page.
func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.st.ShareTasks()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]shareTaskView, 0, len(tasks))
	for i := range tasks {
		t := tasks[i]
		if t.ArchivedAt > 0 {
			continue
		}
		saved, _ := s.st.ShareSavedList(t.ID)
		prog := share.ComputeProgress(&t, saved)
		out = append(out, s.localShareView(&t, saved, prog))
	}
	writeJSON(w, out)
}

// listShareGateStatus enriches share tasks with remote gate match, CAS
// progress and transferring state. Results are cached per node/job/season and
// queried in parallel with short timeouts.
func (s *Server) listShareGateStatus(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.st.ShareTasks()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	activeTasks := make([]store.ShareTask, 0, len(tasks))
	for i := range tasks {
		if tasks[i].ArchivedAt == 0 {
			activeTasks = append(activeTasks, tasks[i])
		}
	}
	if len(activeTasks) == 0 {
		writeJSON(w, []shareGateStatus{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	jobs := s.loadGateJobs(ctx)
	out := make([]shareGateStatus, len(activeTasks))
	var wg sync.WaitGroup
	for i := range activeTasks {
		i := i
		t := activeTasks[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			saved, _ := s.st.ShareSavedList(t.ID)
			prog := share.ComputeProgress(&t, saved)
			out[i] = s.buildShareGateStatus(ctx, &t, saved, prog, jobs)
		}()
	}
	wg.Wait()
	writeJSON(w, out)
}

type shareTaskInput struct {
	Name            string               `json:"name"`
	ShareURL        string               `json:"shareUrl"`
	Passcode        string               `json:"passcode"`
	SavePath        string               `json:"savePath"`
	Extensions      string               `json:"extensions"`
	IntervalMinutes int                  `json:"intervalMinutes"`
	TriggerMode     string               `json:"triggerMode"`
	Cron            string               `json:"cron"`
	IgnoreExtension *bool                `json:"ignoreExtension"`
	IgnoreYear      *bool                `json:"ignoreYear"`
	Enabled         bool                 `json:"enabled"`
	MaxUpdateDays   int                  `json:"maxUpdateDays"`
	RenamePattern   string               `json:"renamePattern"`
	RenameTemplate  string               `json:"renameTemplate"`
	SelectedItems   []store.SelectedItem `json:"selectedItems"`
	TmdbID          int64                `json:"tmdbId"`
	TmdbMediaType   string               `json:"tmdbMediaType"`
	TmdbTitle       string               `json:"tmdbTitle"`
	TmdbOriginal    string               `json:"tmdbOriginalTitle"`
	TmdbYear        int                  `json:"tmdbYear"`
	TmdbPosterPath  string               `json:"tmdbPosterPath"`
	TmdbSeason      int                  `json:"tmdbSeason"`
	TmdbTotal       int                  `json:"tmdbTotalEpisodes"`
	TmdbSeasons     []store.TmdbSeason   `json:"tmdbSeasons"`
	TemplateID      int64                `json:"templateId"`
	QuarkAccountID  int64                `json:"quarkAccountId"`
	TransferJobID   int64                `json:"transferJobId"`
	TransferNodeID  int64                `json:"transferNodeId"`
	Reorg           store.ReorgConfig    `json:"reorg"`
}

func (s *Server) validateShareInput(in *shareTaskInput) (store.ShareTask, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return store.ShareTask{}, errors.New("任务名称不能为空")
	}
	rawURL := strings.TrimSpace(in.ShareURL)
	if rawURL == "" {
		return store.ShareTask{}, errors.New("分享链接不能为空")
	}
	passcode := strings.TrimSpace(in.Passcode)
	if _, err := quark.ParseShareURL(rawURL, passcode); err != nil {
		return store.ShareTask{}, err
	}
	if strings.TrimSpace(in.SavePath) == "" {
		return store.ShareTask{}, errors.New("保存目录不能为空")
	}
	savePath := cleanPath(in.SavePath)
	if savePath == "/" {
		return store.ShareTask{}, errors.New("保存目录不能是根目录")
	}
	mode := strings.TrimSpace(in.TriggerMode)
	if mode == "" {
		mode = "interval"
	}
	cronExpr := strings.TrimSpace(in.Cron)
	switch mode {
	case "interval":
		if in.IntervalMinutes < 1 {
			return store.ShareTask{}, errors.New("检查间隔至少 1 分钟")
		}
	case "cron":
		if cronExpr == "" {
			return store.ShareTask{}, errors.New("请填写定时表达式")
		}
		norm, err := share.NormalizeCron(cronExpr)
		if err != nil {
			return store.ShareTask{}, fmt.Errorf("定时表达式无效: %w", err)
		}
		cronExpr = norm
	default:
		return store.ShareTask{}, errors.New("运行方式仅支持 interval / cron")
	}
	ignoreExt := true
	if in.IgnoreExtension != nil {
		ignoreExt = *in.IgnoreExtension
	}
	ignoreYear := false
	if in.IgnoreYear != nil {
		ignoreYear = *in.IgnoreYear
	}
	maxUpdateDays := in.MaxUpdateDays
	if maxUpdateDays <= 0 {
		maxUpdateDays = 10
	}
	if maxUpdateDays > 365 {
		maxUpdateDays = 365
	}
	exts := strings.TrimSpace(in.Extensions)
	if exts == "" {
		return store.ShareTask{}, errors.New("请填写要转存的扩展名（逗号分隔，* 表示全部）")
	}
	pat := strings.TrimSpace(in.RenamePattern)
	tmpl := strings.TrimSpace(in.RenameTemplate)
	if tmpl == "" && pat != "" {
		return store.ShareTask{}, errors.New("填写重命名模板后才能使用匹配正则")
	}
	if tmpl != "" {
		if err := (rename.Rule{Pattern: pat, Template: tmpl}).Validate(); err != nil {
			return store.ShareTask{}, err
		}
	}
	var selected []store.SelectedItem
	seen := map[string]bool{}
	usedNumbers := map[int]string{}
	for _, it := range in.SelectedItems {
		p := cleanPath(it.Path)
		if p == "" || p == "/" {
			continue
		}
		key := it.FID + "|" + p
		if seen[key] {
			continue
		}
		seen[key] = true
		itemName := strings.TrimSpace(it.Name)
		if itemName == "" {
			itemName = p[strings.LastIndex(p, "/")+1:]
		}
		sel := store.SelectedItem{FID: strings.TrimSpace(it.FID), Path: p, Name: itemName, IsDir: it.IsDir}
		if it.Number != nil {
			if !it.IsDir {
				return store.ShareTask{}, errors.New("只有目录可以填写编号")
			}
			if *it.Number < 0 {
				return store.ShareTask{}, errors.New("目录编号必须是非负整数")
			}
			if prev, dup := usedNumbers[*it.Number]; dup {
				return store.ShareTask{}, fmt.Errorf("目录编号 %d 重复：%s 与 %s", *it.Number, prev, p)
			}
			usedNumbers[*it.Number] = p
			n := *it.Number
			sel.Number = &n
		}
		selected = append(selected, sel)
	}
	if in.TemplateID < 0 {
		in.TemplateID = 0
	}
	if in.TemplateID > 0 {
		if _, err := s.st.RenameTemplate(in.TemplateID); err != nil {
			return store.ShareTask{}, errors.New("所选模板不存在")
		}
	}
	if err := share.ValidateReorgConfig(in.Reorg); err != nil {
		return store.ShareTask{}, err
	}
	if in.QuarkAccountID <= 0 {
		id, _ := s.st.EnsureDefaultLocalQuarkAccount()
		if id <= 0 {
			return store.ShareTask{}, errors.New("请先在工作台「账号管理」添加本地夸克账号")
		}
		in.QuarkAccountID = id
	}
	if a, err := s.st.CloudAccount(in.QuarkAccountID); err != nil || a.Provider != "local_quark" {
		return store.ShareTask{}, errors.New("所选工作台本地夸克账号不存在")
	}
	if in.TransferNodeID > 0 {
		if n, err := s.st.TransferNode(in.TransferNodeID); err != nil || n == nil {
			return store.ShareTask{}, errors.New("所选传输节点不存在")
		}
	}
	t := store.ShareTask{
		Name: name, ShareURL: rawURL, Passcode: passcode, SavePath: savePath,
		Extensions: exts, IntervalMinutes: in.IntervalMinutes,
		TriggerMode: mode, Cron: cronExpr, IgnoreExtension: ignoreExt, IgnoreYear: ignoreYear, Enabled: in.Enabled, MaxUpdateDays: maxUpdateDays,
		RenamePattern: pat, RenameTemplate: tmpl, SelectedItems: selected,
		TemplateID: in.TemplateID, QuarkAccountID: in.QuarkAccountID,
		TransferJobID: in.TransferJobID, TransferNodeID: in.TransferNodeID,
		Reorg: in.Reorg,
	}
	if in.TmdbID > 0 {
		mt := strings.TrimSpace(in.TmdbMediaType)
		if mt != "tv" && mt != "movie" {
			return store.ShareTask{}, errors.New("TMDB 类型仅支持 tv / movie")
		}
		t.TmdbID = in.TmdbID
		t.TmdbMediaType = mt
		t.TmdbTitle = strings.TrimSpace(in.TmdbTitle)
		t.TmdbOriginalTitle = strings.TrimSpace(in.TmdbOriginal)
		t.TmdbYear = in.TmdbYear
		t.TmdbPosterPath = strings.TrimSpace(in.TmdbPosterPath)
		if mt == "tv" {
			seenSeason := map[int]bool{}
			total := 0
			for _, sn := range in.TmdbSeasons {
				if sn.SeasonNumber < 0 || sn.EpisodeCount < 0 {
					return store.ShareTask{}, errors.New("TMDB 季数据无效")
				}
				if seenSeason[sn.SeasonNumber] {
					continue
				}
				seenSeason[sn.SeasonNumber] = true
				total += sn.EpisodeCount
				t.TmdbSeasons = append(t.TmdbSeasons, sn)
			}
			t.TmdbTotalEpisodes = total
		}
	}
	if t.TransferJobID < 0 {
		t.TransferJobID = 0
	}
	return t, nil
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	var in shareTaskInput
	if !decodeJSON(w, r, &in) {
		return
	}
	t, err := s.validateShareInput(&in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if t.TemplateID > 0 {
		tp, _ := s.st.RenameTemplate(t.TemplateID)
		if tp != nil && !tp.Enabled {
			writeErr(w, http.StatusBadRequest, "所选模板已停用，请重新选择")
			return
		}
	}
	id, err := s.st.SaveShareTask(&t)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateProgressCache()
	s.manager.ReloadScheduler()
	if err := s.manager.StartAsync(id); err != nil {
		s.logs.Warn(0, "追更任务「%s」首次检查未启动: %v", t.Name, err)
	}
	writeJSON(w, map[string]any{"id": id})
}

func (s *Server) updateShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.st.ShareTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "追更任务不存在")
		return
	}
	if s.manager.IsRunning(id) {
		writeErr(w, http.StatusConflict, "追更任务正在检查，请先停止")
		return
	}
	var in shareTaskInput
	if !decodeJSON(w, r, &in) {
		return
	}
	t, err := s.validateShareInput(&in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if t.TemplateID > 0 && t.TemplateID != existing.TemplateID {
		tp, _ := s.st.RenameTemplate(t.TemplateID)
		if tp != nil && !tp.Enabled {
			writeErr(w, http.StatusBadRequest, "所选模板已停用，请重新选择")
			return
		}
	}
	t.ID = id
	t.ManualComplete = existing.ManualComplete
	t.ReopenPending = existing.ReopenPending
	t.LastNewAt = existing.LastNewAt
	t.LinkInvalid = existing.LinkInvalid
	t.LinkInvalidReason = existing.LinkInvalidReason
	t.LinkInvalidAt = existing.LinkInvalidAt
	if strings.TrimSpace(t.ShareURL) != strings.TrimSpace(existing.ShareURL) || strings.TrimSpace(t.Passcode) != strings.TrimSpace(existing.Passcode) {
		t.LastNewAt = time.Now().Unix()
		t.LinkInvalid = false
		t.LinkInvalidReason = ""
		t.LinkInvalidAt = 0
	}
	if _, err := s.st.SaveShareTask(&t); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateProgressCache()
	s.manager.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.manager.IsRunning(id) {
		writeErr(w, http.StatusConflict, "追更任务正在检查，请先停止")
		return
	}
	_ = s.st.CancelSourceCleanupTasks(id)
	// Best-effort remove legacy manual binding from transfer module.
	if t, err := s.st.ShareTask(id); err == nil && t.TransferJobID > 0 {
		s.unreport(t)
	}
	if err := s.st.DeleteShareTask(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateProgressCache()
	s.manager.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) checkShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.manager.StartAsync(id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	s.invalidateGateProgressCache()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) stopShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.manager.Stop(id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) resetShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.manager.IsRunning(id) {
		writeErr(w, http.StatusConflict, "追更任务正在检查，请先停止")
		return
	}
	if _, err := s.st.ShareTask(id); err != nil {
		writeErr(w, http.StatusNotFound, "追更任务不存在")
		return
	}
	n, _ := s.st.ShareSavedCount(id)
	if err := s.st.ClearShareSaved(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.st.ResetShareTaskState(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateGateProgressCache()
	writeJSON(w, map[string]any{"ok": true, "cleared": n})
}

func (s *Server) completeShare(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Complete bool `json:"complete"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if !req.Complete {
		_ = s.st.CancelSourceCleanupTasks(id)
		res, err := s.manager.ReopenTask(ctx, id)
		if err != nil {
			if _, terr := s.st.ShareTask(id); terr != nil {
				writeErr(w, http.StatusNotFound, "追更任务不存在")
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		_ = s.manager.StartAsync(id)
		out := map[string]any{"ok": true, "recreated": res.Recreated, "clearedRecords": res.ClearedRecords, "missingFiles": res.MissingFiles}
		if res.Warning != "" {
			out["warning"] = res.Warning
		}
		writeJSON(w, out)
		return
	}
	err := s.manager.SetManualComplete(ctx, id, true)
	if err == nil {
		go s.reconcileShareCleanups(id, true)
	}
	if err != nil {
		if _, terr := s.st.ShareTask(id); terr != nil {
			writeErr(w, http.StatusNotFound, "追更任务不存在")
			return
		}
		writeJSON(w, map[string]any{"ok": true, "warning": "已更新本地状态，但上报传输模块失败: " + err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) unreport(task *store.ShareTask) {
	if task == nil {
		return
	}
	cfg := s.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.TransferURL), "/")
	token := strings.TrimSpace(cfg.TransferToken)
	if task.TransferNodeID > 0 {
		if node, err := s.st.TransferNode(task.TransferNodeID); err == nil && node != nil {
			base = strings.TrimRight(strings.TrimSpace(node.URL), "/")
			token = strings.TrimSpace(node.Token)
		}
	}
	if base == "" || token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := base + "/api/integration/v1/progress/share-" + itoa64(task.ID)
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
