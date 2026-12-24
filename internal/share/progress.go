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

	"github.com/JzeroM/189pic/internal/meta"
	"github.com/JzeroM/189pic/internal/store"
)

// SeasonProgress is one season's contribution to the single aggregate bar.
type SeasonProgress struct {
	Season   int     `json:"season"`
	Have     int     `json:"have"`
	Total    int     `json:"total"`
	Percent  float64 `json:"percent"`
	Complete bool    `json:"complete"`
	Label    string  `json:"label"`
}

// Progress is the computed follow progress shown in the share module UI.
type Progress struct {
	Mode     string           `json:"mode"` // tv / movie / files
	Saved    int              `json:"saved"`
	Have     int              `json:"have"`
	Total    int              `json:"total"`
	Percent  float64          `json:"percent"`
	Label    string           `json:"label"`
	Complete bool             `json:"complete"`
	Seasons  []SeasonProgress `json:"seasons,omitempty"`
}

func intPtr(v int) *int { return &v }

func seasonEpisode(file string) (season, episode int) {
	p := meta.ParseFilename(file)
	return p.Season, p.Episode
}

// ComputeProgress derives aggregate follow progress from saved files and the
// task's TMDB season snapshots. Season numbering overrides filename parsing.
func ComputeProgress(t *store.ShareTask, saved []store.ShareSaved) Progress {
	p := Progress{Saved: len(saved), Mode: "files"}
	if t == nil {
		return p
	}
	switch t.TmdbMediaType {
	case "tv":
		p.Mode = "tv"
		// TMDB season snapshot map (fallback to legacy single season).
		sp := map[int]int{}
		for _, s := range t.TmdbSeasons {
			sp[s.SeasonNumber] = s.EpisodeCount
		}
		if len(sp) == 0 && t.TmdbTotalEpisodes > 0 {
			sn := t.TmdbSeason
			if sn < 0 {
				sn = 0
			}
			sp[sn] = t.TmdbTotalEpisodes
		}
		// Tracked seasons: numbered selected dirs + seasons seen in saved files.
		tracked := map[int]bool{}
		for _, it := range t.SelectedItems {
			if it.IsDir && it.Number != nil && *it.Number >= 0 {
				tracked[*it.Number] = true
			}
		}
		type rec struct {
			season  int
			episode int
			name    string
		}
		singleSeason := 0
		if len(sp) == 1 {
			for sn := range sp {
				singleSeason = sn
			}
		}
		var recs []rec
		for _, r := range saved {
			sn := r.Season
			ep := r.Episode
			if sn == 0 || ep == 0 {
				ps, pe := seasonEpisode(r.FileName)
				if sn == 0 {
					sn = ps
				}
				if ep == 0 {
					ep = pe
				}
				if sn == 0 {
					ps, pe = seasonEpisode(r.SavedName)
					if sn == 0 {
						sn = ps
					}
					if ep == 0 {
						ep = pe
					}
				}
			}
			if sn == 0 && len(tracked) == 1 {
				for only := range tracked {
					sn = only
				}
			}
			if sn == 0 && singleSeason >= 0 {
				sn = singleSeason
			}
			if sn > 0 {
				tracked[sn] = true
			}
			recs = append(recs, rec{season: sn, episode: ep, name: r.SavedName})
		}
		if len(tracked) == 0 {
			if _, ok := sp[1]; ok {
				tracked[1] = true
			} else if len(sp) > 0 {
				for sn := range sp {
					tracked[sn] = true
					break
				}
			}
		}
		if len(tracked) > 0 && len(sp) > 0 {
			sns := make([]int, 0, len(tracked))
			for sn := range tracked {
				sns = append(sns, sn)
			}
			// stable order by season number
			for i := 1; i < len(sns); i++ {
				for j := i; j > 0 && sns[j] < sns[j-1]; j-- {
					sns[j], sns[j-1] = sns[j-1], sns[j]
				}
			}
			totalSum, haveSum, allComplete, anyKnown := 0, 0, true, false
			for _, sn := range sns {
				total := sp[sn]
				eps := map[int]bool{}
				noEpFiles := 0
				for _, r := range recs {
					if r.season != sn {
						continue
					}
					if r.episode > 0 {
						if total <= 0 || r.episode <= total {
							eps[r.episode] = true
						}
					} else if total > 0 {
						noEpFiles++
					}
				}
				have := len(eps)
				if total > 0 && noEpFiles > 0 {
					have += noEpFiles
					if have > total {
						have = total
					}
				} else if total == 0 {
					have = len(eps) + noEpFiles
					if have == 0 {
						for _, r := range recs {
							if r.season == sn {
								have++
							}
						}
					}
				}
				spg := SeasonProgress{Season: sn, Have: have, Total: total}
				if total > 0 {
					anyKnown = true
					spg.Percent = float64(have) / float64(total) * 100
					spg.Complete = have >= total
					totalSum += total
					hv := have
					if hv > total {
						hv = total
					}
					haveSum += hv
					if !spg.Complete {
						allComplete = false
					}
				} else {
					allComplete = false
				}
				// per-season label (kept for archives/details; UI shows one bar)
				if total > 0 {
					spg.Label = fmt.Sprintf("S%02d %d/%d 集", sn, have, total)
				} else {
					spg.Label = fmt.Sprintf("S%02d 集数未知（%d 个文件）", sn, have)
				}
				p.Seasons = append(p.Seasons, spg)
			}
			if anyKnown {
				p.Total = totalSum
				p.Have = haveSum
				p.Percent = float64(haveSum) / float64(totalSum) * 100
				p.Complete = allComplete
				p.Label = fmt.Sprintf("已追更 %d / %d 集", haveSum, totalSum)
			} else {
				p.Label = fmt.Sprintf("已转存 %d 个文件", len(saved))
			}
		} else {
			p.Label = fmt.Sprintf("已转存 %d 个文件", len(saved))
		}
		if t.ReopenPending && !t.ManualComplete {
			if p.Complete || p.Total > 0 {
				p.Complete = false
				if p.Percent >= 100 {
					p.Percent = 99
				}
				if p.Total > 0 {
					if p.Have >= p.Total {
						p.Label = fmt.Sprintf("已追更 %d / %d 集 · 等待新集", p.Have, p.Total)
					} else {
						p.Label = fmt.Sprintf("%s · 等待新集", p.Label)
					}
				} else {
					p.Label = fmt.Sprintf("已转存 %d 个文件 · 等待新集", len(saved))
				}
			}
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
		p.Label = fmt.Sprintf("已转存 %d 个文件", len(saved))
		p.Complete = t.ManualComplete
		if t.ManualComplete {
			p.Percent = 100
			p.Label = fmt.Sprintf("已转存 %d 个文件（已标记完成）", len(saved))
		}
	}
	return p
}

// SetManualComplete marks a task complete (or reopens it), snapshots on the
// transition to complete, and reports the new status to the linked transfer.
func (m *Manager) SetManualComplete(ctx context.Context, id int64, complete bool) error {
	t, err := m.st.ShareTask(id)
	if err != nil {
		return fmt.Errorf("分享任务不存在")
	}
	beforeSaved, _ := m.st.ShareSavedList(id)
	before := ComputeProgress(t, beforeSaved)
	if err := m.st.SetShareTaskManualComplete(id, complete); err != nil {
		return err
	}
	t.ManualComplete = complete
	if complete {
		_ = m.st.SetShareTaskReopenPending(id, false)
		t.ReopenPending = false
		if !before.Complete {
			m.saveSnapshot(t, "manual")
		}
	} else {
		_ = m.st.SetShareTaskReopenPending(id, true)
		t.ReopenPending = true
	}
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

// SnapshotData is the immutable JSON content of a completed follow archive.
type SnapshotData struct {
	SnapshotID     int64                `json:"snapshotId,omitempty"`
	TaskID         int64                `json:"taskId"`
	TaskName       string               `json:"taskName"`
	CompletedAt    int64                `json:"completedAt"`
	CompletionType string               `json:"completionType"`
	ShareURL       string               `json:"shareUrl"`
	SavePath       string               `json:"savePath"`
	Extensions     string               `json:"extensions"`
	TemplateID     int64                `json:"templateId,omitempty"`
	RenamePattern  string               `json:"renamePattern,omitempty"`
	RenameTemplate string               `json:"renameTemplate,omitempty"`
	SelectedItems  []store.SelectedItem `json:"selectedItems,omitempty"`
	TMDB           map[string]any       `json:"tmdb,omitempty"`
	Progress       Progress             `json:"progress"`
	Files          []SnapshotFile       `json:"files"`
	CleanupStatus  string               `json:"cleanupStatus"`
	TransferJobID  int64                `json:"transferJobId,omitempty"`
}

// SnapshotFile is one saved file captured in a completion snapshot.
type SnapshotFile struct {
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	FileName   string `json:"fileName"`
	SavedName  string `json:"savedName"`
	SrcPath    string `json:"srcPath"`
	TargetPath string `json:"targetPath"`
	Size       int64  `json:"size"`
	SavedAt    int64  `json:"savedAt"`
}

func (m *Manager) saveSnapshot(t *store.ShareTask, completionType string) int64 {
	if t == nil {
		return 0
	}
	saved, err := m.st.ShareSavedList(t.ID)
	if err != nil {
		m.logs.Warn(0, "分享任务「%s」生成快照失败（读取文件记录）: %v", t.Name, err)
		return 0
	}
	prog := ComputeProgress(t, saved)
	now := time.Now().Unix()
	snap := SnapshotData{
		TaskID: t.ID, TaskName: t.Name, CompletedAt: now, CompletionType: completionType,
		ShareURL: t.ShareURL, SavePath: t.SavePath, Extensions: t.Extensions,
		TemplateID: t.TemplateID, RenamePattern: t.RenamePattern, RenameTemplate: t.RenameTemplate,
		SelectedItems: t.SelectedItems, Progress: prog, Files: make([]SnapshotFile, 0, len(saved)),
		CleanupStatus: "reported", TransferJobID: t.TransferJobID,
	}
	if t.TmdbID > 0 {
		snap.TMDB = map[string]any{
			"id": t.TmdbID, "mediaType": t.TmdbMediaType, "title": t.TmdbTitle,
			"originalTitle": t.TmdbOriginalTitle, "year": t.TmdbYear, "posterPath": t.TmdbPosterPath,
			"seasons": t.TmdbSeasons,
		}
	}
	for _, r := range saved {
		season := r.Season
		ep := r.Episode
		if season == 0 || ep == 0 {
			ps, pe := seasonEpisode(r.FileName)
			if season == 0 {
				season = ps
			}
			if ep == 0 {
				ep = pe
			}
		}
		snap.Files = append(snap.Files, SnapshotFile{
			Season: season, Episode: ep, FileName: r.FileName, SavedName: r.SavedName,
			SrcPath: r.SrcPath, TargetPath: r.DstPath, Size: r.Size, SavedAt: r.SavedAt,
		})
	}
	if t.TransferJobID <= 0 {
		snap.CleanupStatus = "not_linked"
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		m.logs.Warn(0, "分享任务「%s」快照序列化失败: %v", t.Name, err)
		return 0
	}
	id, err := m.st.AddFollowSnapshot(t.ID, t.Name, completionType, string(raw))
	if err != nil {
		m.logs.Warn(0, "分享任务「%s」保存快照失败: %v", t.Name, err)
		return 0
	}
	return id
}
