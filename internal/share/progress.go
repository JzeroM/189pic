package share

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

// Progress is the computed follow progress shown in the share module UI.
type Progress struct {
	Mode     string  `json:"mode"` // tv / movie / files
	Saved    int     `json:"saved"`
	Have     int     `json:"have"`
	Total    int     `json:"total"`
	Percent  float64 `json:"percent"`
	Label    string  `json:"label"`
	Complete bool    `json:"complete"`
}

// ComputeProgress derives follow progress from saved-file records and the
// task's TMDB snapshot.
func ComputeProgress(t *store.ShareTask, saved []store.ShareSaved) Progress {
	p := Progress{Saved: len(saved), Mode: "files"}
	if t == nil {
		return p
	}
	switch t.TmdbMediaType {
	case "tv":
		p.Mode = "tv"
		p.Total = t.TmdbTotalEpisodes
		eps := map[int]bool{}
		if p.Total > 0 {
			for _, r := range saved {
				ep := r.Episode
				if ep <= 0 {
					if parsed := parseEpisode(r.SavedName); parsed > 0 {
						ep = parsed
					} else if parsed := parseEpisode(r.FileName); parsed > 0 {
						ep = parsed
					}
				}
				if ep >= 1 && ep <= p.Total {
					eps[ep] = true
				}
			}
			p.Have = len(eps)
			if p.Total > 0 {
				p.Percent = float64(p.Have) / float64(p.Total) * 100
			}
			p.Complete = p.Have >= p.Total
			p.Label = fmt.Sprintf("已追更 %d / %d 集", p.Have, p.Total)
		} else {
			p.Label = fmt.Sprintf("已转存 %d 个文件", len(saved))
		}
		if t.ManualComplete {
			p.Complete = true
			p.Percent = 100
			if p.Total > 0 {
				p.Label = fmt.Sprintf("已追更 %d / %d 集（已标记完成）", p.Have, p.Total)
			} else {
				p.Label = fmt.Sprintf("已转存 %d 个文件（已标记完成）", len(saved))
			}
		}
	case "movie":
		p.Mode = "movie"
		p.Total = 1
		if len(saved) > 0 {
			p.Have = 1
			p.Percent = 100
			p.Label = "已转存"
		} else {
			p.Label = "待转存"
		}
		p.Complete = p.Have >= 1
		if t.ManualComplete {
			p.Complete = true
			p.Percent = 100
			p.Label = "已标记完成"
		}
	default:
		p.Percent = 0
		p.Label = fmt.Sprintf("已转存 %d 个文件", len(saved))
		p.Complete = t.ManualComplete
		if t.ManualComplete {
			p.Percent = 100
			p.Label = fmt.Sprintf("已转存 %d 个文件（已标记完成）", len(saved))
		}
	}
	return p
}

func parseEpisode(name string) int {
	p := parseFilenameEpisode(name)
	return p
}

// parseFilenameEpisode is a tiny wrapper kept separate for testability.
func parseFilenameEpisode(name string) int {
	return metaParseEpisode(name)
}

// SetManualComplete marks a task complete (or reopens it) and reports the new
// status to the linked transfer module.
func (m *Manager) SetManualComplete(ctx context.Context, id int64, complete bool) error {
	t, err := m.st.ShareTask(id)
	if err != nil {
		return fmt.Errorf("分享任务不存在")
	}
	if err := m.st.SetShareTaskManualComplete(id, complete); err != nil {
		return err
	}
	t.ManualComplete = complete
	if err := m.reportProgress(ctx, id); err != nil {
		m.logs.Warn(0, "分享任务「%s」上报追更状态失败：%v", t.Name, err)
		return err
	}
	return nil
}

// reportProgress pushes the task's current follow status to the linked
// transfer module (best effort; failures are returned for logging/retry).
func (m *Manager) reportProgress(ctx context.Context, taskID int64) error {
	t, err := m.st.ShareTask(taskID)
	if err != nil {
		return err
	}
	if t.TransferJobID <= 0 {
		return nil
	}
	cfg := m.st.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.TransferURL), "/")
	token := strings.TrimSpace(cfg.TransferToken)
	if base == "" || token == "" {
		return fmt.Errorf("未配置传输模块地址或 Token")
	}
	saved, err := m.st.ShareSavedList(t.ID)
	if err != nil {
		return err
	}
	prog := ComputeProgress(t, saved)
	status := "following"
	if prog.Complete {
		status = "complete"
	} else if !t.Enabled {
		status = "paused"
	}
	payload := store.ExternalProgress{
		ExternalID:    fmt.Sprintf("share-%d", t.ID),
		JobID:         t.TransferJobID,
		SourcePath:    t.SavePath,
		Name:          t.Name,
		TmdbID:        t.TmdbID,
		MediaType:     t.TmdbMediaType,
		Season:        t.TmdbSeason,
		TotalEpisodes: prog.Total,
		SavedEpisodes: prog.Have,
		Status:        status,
		Percent:       prog.Percent,
		UpdatedAt:     time.Now().Unix(),
	}
	if prog.Mode == "files" {
		payload.SavedEpisodes = len(saved)
	}
	raw, _ := json.Marshal(payload)
	u := base + "/api/integration/v1/progress/" + payload.ExternalID
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("传输模块 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
