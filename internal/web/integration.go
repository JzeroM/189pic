package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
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

func (s *Server) integrationJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.st.Jobs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		progress, _ := s.st.ExternalProgressForJob(j.ID)
		out = append(out, map[string]any{
			"id": j.ID, "name": j.Name, "enabled": j.Enabled,
			"sourcePath": j.SourcePath, "targetPath": j.TargetPath,
			"externalGate": j.ExternalGate, "deleteSource": j.DeleteSource,
			"cleanupDirs": j.CleanupDirs, "running": s.engine.IsRunning(j.ID),
			"externalProgress": progress,
		})
	}
	writeJSON(w, out)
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
	// A complete report releases the external gate. Cleanup runs in the
	// background because it may traverse/delete many Quark entries.
	if p.Status == "complete" && job.ExternalGate && job.DeleteSource {
		go func(jobID int64, sourcePath string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if _, _, err := s.engine.CleanupExternalSource(ctx, jobID, sourcePath); err != nil {
				s.logs.Warn(0, "外部门控清理失败（job %d / %s）: %v", jobID, sourcePath, err)
			}
		}(p.JobID, p.SourcePath)
	}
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
