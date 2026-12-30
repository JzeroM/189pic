package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/rename"
	"github.com/JzeroM/189pic/internal/store"
)

func validateTemplateInput(in store.RenameTemplate) error {
	if strings.TrimSpace(in.Name) == "" {
		return errors.New("模板名称不能为空")
	}
	if strings.TrimSpace(in.Template) == "" {
		return errors.New("重命名模板不能为空")
	}
	switch in.MediaType {
	case "", "general", "tv", "movie", "variety", "anime":
	default:
		return errors.New("适用媒体类型无效")
	}
	if in.MediaType == "" {
		in.MediaType = "general"
	}
	if err := (rename.Rule{Pattern: strings.TrimSpace(in.Pattern), Template: strings.TrimSpace(in.Template)}).Validate(); err != nil {
		return err
	}
	return nil
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.RenameTemplates()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, list)
}

func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request) {
	var in store.RenameTemplate
	if !decodeJSON(w, r, &in) {
		return
	}
	if err := validateTemplateInput(in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Pattern = strings.TrimSpace(in.Pattern)
	in.Template = strings.TrimSpace(in.Template)
	if in.MediaType == "" {
		in.MediaType = "general"
	}
	id, err := s.st.SaveRenameTemplate(&in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"id": id})
}

func (s *Server) updateTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.st.RenameTemplate(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "模板不存在")
		return
	}
	if existing.Builtin {
		writeErr(w, http.StatusBadRequest, "内置模板不可修改，请复制后编辑")
		return
	}
	var in store.RenameTemplate
	if !decodeJSON(w, r, &in) {
		return
	}
	if err := validateTemplateInput(in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in.ID = id
	in.Name = strings.TrimSpace(in.Name)
	in.Pattern = strings.TrimSpace(in.Pattern)
	in.Template = strings.TrimSpace(in.Template)
	if in.MediaType == "" {
		in.MediaType = "general"
	}
	if _, err := s.st.SaveRenameTemplate(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) setTemplateEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "缺少 enabled 参数")
		return
	}
	if err := s.st.SetRenameTemplateEnabled(id, *in.Enabled); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": *in.Enabled})
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.DeleteRenameTemplate(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) copyTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tp, err := s.st.RenameTemplate(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "模板不存在")
		return
	}
	cp := store.RenameTemplate{
		Name: tp.Name + " 副本", Description: tp.Description, MediaType: tp.MediaType,
		Pattern: tp.Pattern, Template: tp.Template,
	}
	if err := validateTemplateInput(cp); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id2, err := s.st.SaveRenameTemplate(&cp)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"id": id2})
}

func (s *Server) exportTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.RenameTemplates()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type exp struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		MediaType   string `json:"mediaType"`
		Pattern     string `json:"pattern"`
		Template    string `json:"template"`
	}
	out := make([]exp, 0, len(list))
	for _, t := range list {
		out = append(out, exp{t.Name, t.Description, t.MediaType, t.Pattern, t.Template})
	}
	writeJSON(w, map[string]any{"version": 1, "templates": out})
}

func (s *Server) importTemplates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Templates []store.RenameTemplate `json:"templates"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	imported, skipped := 0, 0
	for _, t := range req.Templates {
		if err := validateTemplateInput(t); err != nil {
			skipped++
			continue
		}
		t.ID = 0
		t.Builtin = false
		t.Name = strings.TrimSpace(t.Name)
		if t.MediaType == "" {
			t.MediaType = "general"
		}
		if _, err := s.st.SaveRenameTemplate(&t); err != nil {
			skipped++
			continue
		}
		imported++
	}
	writeJSON(w, map[string]any{"ok": true, "imported": imported, "skipped": skipped})
}

func (s *Server) templatePreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pattern    string `json:"pattern"`
		Template   string `json:"template"`
		SampleName string `json:"sampleName"`
		SamplePath string `json:"samplePath"`
		TaskName   string `json:"taskName"`
		TMDBID     int64  `json:"tmdbId"`
		TMDBYear   int    `json:"tmdbYear"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sample := strings.TrimSpace(req.SampleName)
	if sample == "" {
		sample = "怪奇物语.S01E08.1080p.mkv"
	}
	rule := rename.Rule{Pattern: strings.TrimSpace(req.Pattern), Template: req.Template}
	info := media.Recognize(sample, req.SamplePath, "", req.TaskName)
	if strings.TrimSpace(req.TaskName) != "" {
		info.Title = strings.TrimSpace(req.TaskName)
	}
	if err := rule.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	out, matched, err := rule.ApplyPathWithContext(sample, rename.Context{Task: req.TaskName, Seq: 1, Info: info, TMDBID: req.TMDBID, TMDBYear: req.TMDBYear})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "original": sample, "output": out, "matched": matched,
		"media": info,
	})
}

func (s *Server) recognizeMedia(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		RelPath  string `json:"relPath"`
		RootName string `json:"rootName"`
		TaskName string `json:"taskName"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	info := media.Recognize(req.Name, req.RelPath, req.RootName, req.TaskName)
	writeJSON(w, info)
}

// --- snapshots ---

type snapshotView struct {
	ID             int64              `json:"id"`
	TaskID         int64              `json:"taskId"`
	TaskName       string             `json:"taskName"`
	CompletedAt    int64              `json:"completedAt"`
	CompletionType string             `json:"completionType"`
	Data           *shareSnapshotData `json:"data,omitempty"`
}

func parseSnapshot(snap store.FollowSnapshot) snapshotView {
	v := snapshotView{ID: snap.ID, TaskID: snap.TaskID, TaskName: snap.TaskName, CompletedAt: snap.CompletedAt, CompletionType: snap.CompletionType}
	var data shareSnapshotData
	if json.Unmarshal([]byte(snap.SnapshotJSON), &data) == nil {
		v.Data = &data
	}
	return v
}

// shareSnapshotData mirrors share.SnapshotData for JSON responses without
// importing share's internal types into the store layer.
type shareSnapshotData struct {
	TaskID              int64            `json:"taskId"`
	TaskName            string           `json:"taskName"`
	CompletedAt         int64            `json:"completedAt"`
	CompletionType      string           `json:"completionType"`
	ShareURL            string           `json:"shareUrl"`
	SavePath            string           `json:"savePath"`
	Extensions          string           `json:"extensions"`
	TemplateID          int64            `json:"templateId,omitempty"`
	RenamePattern       string           `json:"renamePattern,omitempty"`
	RenameTemplate      string           `json:"renameTemplate,omitempty"`
	SelectedItems       []map[string]any `json:"selectedItems,omitempty"`
	TMDB                map[string]any   `json:"tmdb,omitempty"`
	Progress            map[string]any   `json:"progress"`
	Files               []map[string]any `json:"files"`
	CleanupStatus       string           `json:"cleanupStatus"`
	CleanupDeletedFiles int              `json:"cleanupDeletedFiles,omitempty"`
	CleanupDeletedDirs  int              `json:"cleanupDeletedDirs,omitempty"`
	CleanupError        string           `json:"cleanupError,omitempty"`
	ArchivedAt          int64            `json:"archivedAt,omitempty"`
	TransferJobID       int64            `json:"transferJobId,omitempty"`
}

func (s *Server) listSnapshots(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.FollowSnapshots()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]snapshotView, 0, len(list))
	for _, snap := range list {
		out = append(out, parseSnapshot(snap))
	}
	writeJSON(w, out)
}

func (s *Server) getSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	snap, err := s.st.FollowSnapshot(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "快照不存在")
		return
	}
	writeJSON(w, parseSnapshot(*snap))
}

func (s *Server) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.DeleteFollowSnapshot(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// silence unused imports if handlers evolve
var _ = context.Background
var _ = fmt.Sprintf
var _ = time.Now
