package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
)

// integrationAuth guards the cross-device integration API with the
// integration token configured in the transfer module settings.
func (s *Server) integrationAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		want := strings.TrimSpace(s.st.Config().IntegrationToken)
		if want == "" {
			writeErr(w, http.StatusServiceUnavailable, "未配置跨设备集成 Token")
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			writeErr(w, http.StatusUnauthorized, "集成 Token 无效")
			return
		}
		next(w, r)
	}
}

func (s *Server) rotateIntegrationToken(w http.ResponseWriter, r *http.Request) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	token := hex.EncodeToString(buf)
	if err := s.st.UpdateConfig(func(c *store.Config) { c.IntegrationToken = token }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"integrationToken": token})
}

func (s *Server) integrationHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true, "service": "189pic-transfer"})
}

func (s *Server) jobViewFor(j *store.Job) jobView {
	v := jobView{Job: *j}
	runs, _ := s.st.Runs(j.ID, 1)
	if len(runs) > 0 {
		v.LastRun = &runs[0]
	}
	for _, a := range s.engine.Active() {
		if a.JobID == j.ID {
			live := a
			v.Running = true
			v.Live = &live
			break
		}
	}
	if !v.Running && v.LastRun != nil && v.LastRun.Status == "canceled" {
		v.Resumable = s.jobResumable(j.ID, v.LastRun)
	}
	v.External, _ = s.st.ExternalProgressForJob(j.ID)
	return v
}

func (s *Server) integrationJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.st.Jobs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]jobView, 0, len(jobs))
	for i := range jobs {
		out = append(out, s.jobViewFor(&jobs[i]))
	}
	writeJSON(w, out)
}

func (s *Server) integrationGetJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	job, err := s.st.Job(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	writeJSON(w, s.jobViewFor(job))
}

func (s *Server) integrationCreateJob(w http.ResponseWriter, r *http.Request) {
	var in jobInput
	if !decodeJSON(w, r, &in) {
		return
	}
	job, err := in.validate()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.checkJobAccounts(&job); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.st.SaveJob(&job)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"id": id, "job": s.jobViewFor(&job)})
}

func (s *Server) integrationUpdateJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.engine.IsRunning(id) {
		writeErr(w, http.StatusConflict, "任务运行中，不可编辑，请先停止")
		return
	}
	existing, err := s.st.Job(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	var in jobInput
	if !decodeJSON(w, r, &in) {
		return
	}
	job, err := in.validate()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	job.ID = id
	job.Paused = existing.Paused
	if err := s.checkJobAccounts(&job); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.st.SaveJob(&job); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true, "job": s.jobViewFor(&job)})
}

func (s *Server) integrationDeleteJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.engine.IsRunning(id) {
		writeErr(w, http.StatusConflict, "任务正在运行，请先停止")
		return
	}
	if _, err := s.st.Job(id); err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if _, err := s.engine.ClearCheckpoints(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.st.DeleteJob(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.engine.ReloadScheduler()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) integrationRunJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if r.ContentLength > 0 {
		_ = decodeJSONOptional(r, &req)
	}
	if req.Mode == "" {
		req.Mode = "run"
	}
	job, err := s.st.Job(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if job.Kind == "bt" {
		writeErr(w, http.StatusBadRequest, "BT 任务接口已预留，当前版本尚未开放")
		return
	}
	switch req.Mode {
	case "run":
		runID, err := s.engine.StartRun(id, "run")
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode})
	case "resume":
		runID, err := s.engine.StartResume(id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode})
	case "fresh":
		cleared, err := s.engine.ClearCheckpoints(id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		runID, err := s.engine.Start(id, "fresh", false)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"runId": runID, "mode": req.Mode, "cleared": cleared})
	default:
		writeErr(w, http.StatusBadRequest, "mode 仅支持 run / resume / fresh")
	}
}

func (s *Server) integrationStopJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.engine.Stop(id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

type integrationRunView struct {
	store.Run
	Live  *syncer.Snapshot `json:"live,omitempty"`
	Items []store.RunItem  `json:"items,omitempty"`
}

func (s *Server) integrationJobRuns(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.st.Job(id); err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	runs, err := s.st.Runs(id, 20)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	active := map[int64]syncer.Snapshot{}
	for _, a := range s.engine.Active() {
		active[a.RunID] = a
	}
	out := make([]integrationRunView, 0, len(runs))
	for _, run := range runs {
		v := integrationRunView{Run: run}
		if live, ok := active[run.ID]; ok {
			cp := live
			v.Live = &cp
		}
		v.Items, _ = s.st.RunItems(run.ID)
		out = append(out, v)
	}
	writeJSON(w, out)
}

func (s *Server) integrationBrowse(w http.ResponseWriter, r *http.Request) {
	accountID := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("accountId")); raw != "" {
		_, _ = fmt.Sscan(raw, &accountID)
	}
	cloud := r.URL.Query().Get("cloud")
	fid := r.URL.Query().Get("fid")
	rawPath := r.URL.Query().Get("path")
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if rawPath != "" {
		switch cloud {
		case "quark":
			q, err := s.quarkByAccount(accountID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			resolved, err := q.ResolvePath(ctx, rawPath)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "目录不存在: "+rawPath)
				return
			}
			fid = resolved
		case "tianyi":
			c, err := s.tianyiByAccount(accountID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			resolved, err := c.ResolveDir(ctx, rawPath)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "目录不存在: "+rawPath)
				return
			}
			fid = resolved
		default:
			writeErr(w, http.StatusBadRequest, "未知云盘")
			return
		}
	}
	type entry struct {
		Name  string `json:"name"`
		ID    string `json:"id"`
		IsDir bool   `json:"isDir"`
		Size  int64  `json:"size"`
	}
	out := make([]entry, 0, 32)
	switch cloud {
	case "quark":
		if fid == "" {
			fid = quark.DriveRoot
		}
		q, err := s.quarkByAccount(accountID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		for _, e := range entries {
			out = append(out, entry{Name: e.Name, ID: e.FID, IsDir: e.IsDir, Size: e.Size})
		}
	case "tianyi":
		if fid == "" {
			fid = cloud189.RootID
		}
		c, err := s.tianyiByAccount(accountID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		entries, err := c.List(ctx, fid)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		for _, e := range entries {
			out = append(out, entry{Name: e.Name, ID: e.ID, IsDir: e.IsDir, Size: e.Size})
		}
	default:
		writeErr(w, http.StatusBadRequest, "未知云盘")
		return
	}
	writeJSON(w, out)
}

func (s *Server) quarkByAccount(accountID int64) (*quark.Client, error) {
	if accountID > 0 {
		a, err := s.st.CloudAccount(accountID)
		if err != nil || a.Provider != "quark" {
			return nil, errors.New("夸克账号不存在")
		}
		q := s.engine.QuarkForAccount(accountID)
		if q == nil {
			return nil, errors.New("夸克账号不存在")
		}
		if strings.TrimSpace(q.Cookie()) == "" {
			return nil, errors.New("夸克账号未配置 Cookie")
		}
		return q, nil
	}
	q := s.engine.DefaultQuark()
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		return nil, errors.New("未配置夸克账号")
	}
	return q, nil
}

func (s *Server) tianyiByAccount(accountID int64) (*cloud189.Client, error) {
	if accountID > 0 {
		a, err := s.st.CloudAccount(accountID)
		if err != nil || a.Provider != "tianyi" {
			return nil, errors.New("天翼账号不存在")
		}
		c := s.engine.TianyiForAccount(accountID)
		if c == nil {
			return nil, errors.New("天翼账号不存在")
		}
		if !c.LoggedIn() {
			return nil, errors.New("天翼账号未登录")
		}
		return c, nil
	}
	c := s.engine.DefaultTianyi()
	if c == nil || !c.LoggedIn() {
		return nil, errors.New("天翼账号未登录")
	}
	return c, nil
}

func (s *Server) checkJobAccounts(job *store.Job) error {
	if job == nil {
		return nil
	}
	if job.Kind == "bt" {
		return errors.New("BT 任务接口已预留，当前版本尚未开放")
	}
	if job.QuarkAccountID > 0 {
		a, err := s.st.CloudAccount(job.QuarkAccountID)
		if err != nil || a.Provider != "quark" {
			return errors.New("所选夸克账号不存在或类型不匹配")
		}
	}
	if job.TianyiAccountID > 0 {
		a, err := s.st.CloudAccount(job.TianyiAccountID)
		if err != nil || a.Provider != "tianyi" {
			return errors.New("所选天翼账号不存在或类型不匹配")
		}
	}
	return nil
}

func decodeJSONOptional(r *http.Request, out any) error {
	dec := json.NewDecoder(r.Body)
	return dec.Decode(out)
}

func (s *Server) integrationListProgress(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ExternalProgressList()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, list)
}

func (s *Server) integrationPutProgress(w http.ResponseWriter, r *http.Request) {
	extID := strings.TrimSpace(r.PathValue("externalId"))
	if extID == "" {
		writeErr(w, http.StatusBadRequest, "缺少外部任务 id")
		return
	}
	var p store.ExternalProgress
	if !decodeJSON(w, r, &p) {
		return
	}
	p.ExternalID = extID
	if p.JobID <= 0 {
		writeErr(w, http.StatusBadRequest, "jobId 无效")
		return
	}
	job, err := s.st.Job(p.JobID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "传输任务不存在")
		return
	}
	if strings.TrimSpace(p.SourcePath) == "" {
		writeErr(w, http.StatusBadRequest, "sourcePath 不能为空")
		return
	}
	p.SourcePath = cleanPath(p.SourcePath)
	jobRoot := cleanPath(job.SourcePath)
	if p.SourcePath != jobRoot && !strings.HasPrefix(p.SourcePath, jobRoot+"/") {
		writeErr(w, http.StatusBadRequest, "sourcePath 不在任务源目录内")
		return
	}
	switch p.Status {
	case "following", "complete", "paused":
	default:
		writeErr(w, http.StatusBadRequest, "status 仅支持 following / complete / paused")
		return
	}
	if p.Percent < 0 {
		p.Percent = 0
	}
	if p.Percent > 100 {
		p.Percent = 100
	}
	if p.UpdatedAt == 0 {
		p.UpdatedAt = time.Now().Unix()
	}
	if strings.TrimSpace(p.Name) == "" {
		p.Name = fmt.Sprintf("share-%d", p.JobID)
	}
	if err := s.st.UpsertExternalProgress(p); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Legacy progress reports are retained for compatibility, but cleanup is
	// no longer triggered here: the workbench now calls the per-season
	// cleanup-source endpoint with strict episode/CAS validation.
	writeJSON(w, map[string]any{"ok": true, "gate": gateState(job, p)})
}

func gateState(job *store.Job, p store.ExternalProgress) string {
	if job == nil || !job.ExternalGate {
		return "off"
	}
	if p.Status == "complete" {
		return "release"
	}
	return "hold"
}

func (s *Server) integrationDeleteProgress(w http.ResponseWriter, r *http.Request) {
	extID := strings.TrimSpace(r.PathValue("externalId"))
	if extID == "" {
		writeErr(w, http.StatusBadRequest, "缺少外部任务 id")
		return
	}
	p, err := s.st.DeleteExternalProgress(extID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if p == nil {
		writeErr(w, http.StatusNotFound, "进度记录不存在")
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func normalizeWashBytes(n int64) int64 {
	const minWash, maxWash, defWash int64 = 19, 1 << 20, 4096
	if n == 0 {
		return defWash
	}
	if n < minWash {
		return minWash
	}
	if n > maxWash {
		return maxWash
	}
	return n
}

func (s *Server) integrationGetWashSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"washBytes": normalizeWashBytes(s.st.Config().WashBytes)})
}

func (s *Server) integrationPutWashSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WashBytes int64 `json:"washBytes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	n := normalizeWashBytes(req.WashBytes)
	if err := s.st.UpdateConfig(func(c *store.Config) { c.WashBytes = n }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "washBytes": n})
}

// transferSettings carries node-level transfer/performance tuning moved from
// the transfer module settings page to the workbench node management page.
type transferSettings struct {
	StreamWindow        int `json:"streamWindow"`
	MemBudgetMB         int `json:"memBudgetMB"`
	MinFreeMemMB        int `json:"minFreeMemMB"`
	MaxConn             int `json:"maxConn"`
	DownLimitKbps       int `json:"downLimitKbps"`
	UpLimitKbps         int `json:"upLimitKbps"`
	FailCooldownMinutes int `json:"failCooldownMinutes"`
	ReadConcurrency     int `json:"readConcurrency"`
}

func transferSettingsFromConfig(c store.Config) transferSettings {
	return transferSettings{
		StreamWindow: c.StreamWindow, MemBudgetMB: c.MemBudgetMB, MinFreeMemMB: c.MinFreeMemMB,
		MaxConn: c.MaxConn, DownLimitKbps: c.DownLimitKbps, UpLimitKbps: c.UpLimitKbps,
		FailCooldownMinutes: c.FailCooldownMinutes, ReadConcurrency: c.ReadConcurrency,
	}
}

func clampTransferSettings(in transferSettings) transferSettings {
	out := in
	if out.StreamWindow < 0 {
		out.StreamWindow = 0
	} else if out.StreamWindow > 64 {
		out.StreamWindow = 64
	}
	if out.MemBudgetMB < 0 {
		out.MemBudgetMB = 0
	} else if out.MemBudgetMB > 16384 {
		out.MemBudgetMB = 16384
	}
	if out.MinFreeMemMB < 0 {
		out.MinFreeMemMB = 0
	} else if out.MinFreeMemMB > 16384 {
		out.MinFreeMemMB = 16384
	}
	if out.MaxConn < 0 {
		out.MaxConn = 0
	} else if out.MaxConn > store.MaxConnLimit {
		out.MaxConn = store.MaxConnLimit
	}
	if out.DownLimitKbps < 0 {
		out.DownLimitKbps = 0
	}
	if out.UpLimitKbps < 0 {
		out.UpLimitKbps = 0
	}
	if out.FailCooldownMinutes < 0 {
		out.FailCooldownMinutes = 0
	} else if out.FailCooldownMinutes > 1440 {
		out.FailCooldownMinutes = 1440
	}
	if out.ReadConcurrency < 0 {
		out.ReadConcurrency = 0
	} else if out.ReadConcurrency > 16 {
		out.ReadConcurrency = 16
	}
	return out
}

func (s *Server) integrationGetTransferSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, transferSettingsFromConfig(s.st.Config()))
}

func (s *Server) integrationPutTransferSettings(w http.ResponseWriter, r *http.Request) {
	var in transferSettings
	if !decodeJSON(w, r, &in) {
		return
	}
	norm := clampTransferSettings(in)
	if err := s.st.UpdateConfig(func(c *store.Config) {
		c.StreamWindow = norm.StreamWindow
		c.MemBudgetMB = norm.MemBudgetMB
		c.MinFreeMemMB = norm.MinFreeMemMB
		c.MaxConn = norm.MaxConn
		c.DownLimitKbps = norm.DownLimitKbps
		c.UpLimitKbps = norm.UpLimitKbps
		c.FailCooldownMinutes = norm.FailCooldownMinutes
		c.ReadConcurrency = norm.ReadConcurrency
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "settings": norm})
}

func (s *Server) integrationGateProgress(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	sourcePath := strings.TrimSpace(r.URL.Query().Get("sourcePath"))
	if sourcePath == "" {
		writeErr(w, http.StatusBadRequest, "sourcePath 不能为空")
		return
	}
	expected, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("expectedEpisodes")))
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	prog, err := s.engine.GateProgress(ctx, id, sourcePath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if expected > 0 {
		prog.Ready = prog.Videos == expected && prog.CASDone == prog.Videos && prog.CASDone > 0
		if !prog.Ready {
			if prog.Videos != expected {
				prog.Reason = fmt.Sprintf("源视频数量与总集数不一致（源视频 %d 个 / 期望 %d 集）", prog.Videos, expected)
			} else {
				prog.Reason = fmt.Sprintf("已完成 CAS %d / 总集数 %d", prog.CASDone, expected)
			}
		} else {
			prog.Reason = ""
		}
	}
	writeJSON(w, prog)
}

func (s *Server) integrationCleanupSource(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		SourcePath       string `json:"sourcePath"`
		ExpectedEpisodes int    `json:"expectedEpisodes"`
		Force            bool   `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.SourcePath) == "" {
		writeErr(w, http.StatusBadRequest, "sourcePath 不能为空")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := s.engine.CleanupSeasonSource(ctx, id, req.SourcePath, req.ExpectedEpisodes, req.Force)
	if err != nil && res.Error == "" {
		res.Error = err.Error()
	}
	writeJSON(w, res)
}

func (s *Server) integrationForgetJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.st.Job(id); err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if s.engine.IsRunning(id) {
		writeErr(w, http.StatusConflict, "任务正在运行，请先停止")
		return
	}
	if err := s.st.ClearDone(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) integrationLogs(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	runID, _ := strconv.ParseInt(r.URL.Query().Get("runId"), 10, 64)
	entries, last := s.logs.Entries(since, runID, 500)
	writeJSON(w, map[string]any{"entries": entries, "last": last})
}

func (s *Server) integrationSnapshots(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.TransferSnapshots()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, list)
}

func (s *Server) integrationSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	snap, err := s.st.TransferSnapshot(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "快照不存在")
		return
	}
	out := map[string]any{
		"id": snap.ID, "jobId": snap.JobID, "jobName": snap.JobName,
		"trigger": snap.Trigger, "status": snap.Status,
		"startedAt": snap.StartedAt, "finishedAt": snap.FinishedAt,
		"total": snap.Total, "ok": snap.OK, "skipped": snap.Skipped, "failed": snap.Failed,
		"bytes": snap.Bytes, "createdAt": snap.CreatedAt,
	}
	if snap.Error != "" {
		out["error"] = snap.Error
	}
	var data any
	if json.Unmarshal([]byte(snap.SnapshotJSON), &data) == nil {
		out["data"] = data
	}
	writeJSON(w, out)
}

func (s *Server) integrationDeleteSnapshots(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	deleted, err := s.st.DeleteTransferSnapshots(req.IDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deleted == 0 {
		valid := false
		for _, id := range req.IDs {
			if id > 0 {
				valid = true
				break
			}
		}
		if !valid {
			writeErr(w, http.StatusBadRequest, "缺少快照 ID")
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true, "deleted": deleted})
}

func (s *Server) integrationDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.DeleteTransferSnapshot(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "快照不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
