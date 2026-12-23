package rename

import (
	"context"
	"errors"
	"path"
	"sort"
	"strings"

	"github.com/JzeroM/189pic/internal/quark"
)

// QuarkAPI is the narrow Quark surface the rename service needs.
type QuarkAPI interface {
	ResolvePath(ctx context.Context, p string) (string, error)
	List(ctx context.Context, fid string) ([]quark.Entry, error)
	Rename(ctx context.Context, fid, newName string) error
}

// Request is a batch rename preview/apply request.
type Request struct {
	Path      string `json:"path"`
	Pattern   string `json:"pattern"`
	Template  string `json:"template"`
	Recursive bool   `json:"recursive"`
	TaskName  string `json:"taskName,omitempty"`
}

// PreviewItem is one file's rename plan/result.
type PreviewItem struct {
	FID     string `json:"fid"`
	RelPath string `json:"relPath"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
	// Status: rename (pending), renamed, skip, conflict, error.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// PreviewResult is returned by Preview.
type PreviewResult struct {
	Path     string        `json:"path"`
	Total    int           `json:"total"`   // files found
	Matched  int           `json:"matched"` // files matched by the rule
	Rename   int           `json:"rename"`
	Skip     int           `json:"skip"`
	Conflict int           `json:"conflict"`
	Error    int           `json:"error"`
	Items    []PreviewItem `json:"items"`
}

// ApplyResult is returned by Apply.
type ApplyResult struct {
	Path     string        `json:"path"`
	Total    int           `json:"total"`
	Matched  int           `json:"matched"`
	Renamed  int           `json:"renamed"`
	Skip     int           `json:"skip"`
	Conflict int           `json:"conflict"`
	Failed   int           `json:"failed"`
	Items    []PreviewItem `json:"items"`
}

type fileRef struct {
	fid    string
	dirRel string
	name   string
}

func collectFiles(ctx context.Context, q QuarkAPI, rootFID string, recursive bool) (files []fileRef, existing map[string]map[string]bool, err error) {
	existing = map[string]map[string]bool{}
	var walk func(fid, dirRel string) error
	walk = func(fid, dirRel string) error {
		entries, err := q.List(ctx, fid)
		if err != nil {
			return err
		}
		names := existing[dirRel]
		if names == nil {
			names = map[string]bool{}
			existing[dirRel] = names
		}
		for _, e := range entries {
			names[e.Name] = true
			if e.IsDir {
				if recursive {
					if err := walk(e.FID, path.Join(dirRel, e.Name)); err != nil {
						return err
					}
				}
				continue
			}
			files = append(files, fileRef{fid: e.FID, dirRel: dirRel, name: e.Name})
		}
		return nil
	}
	if err := walk(rootFID, ""); err != nil {
		return nil, nil, err
	}
	sort.Slice(files, func(i, j int) bool {
		return path.Join(files[i].dirRel, files[i].name) < path.Join(files[j].dirRel, files[j].name)
	})
	return files, existing, nil
}

// Preview lists files and computes proposed renames without changing anything.
func Preview(ctx context.Context, q QuarkAPI, req Request) (*PreviewResult, error) {
	cleanPath := quark.CleanQuarkPath(req.Path)
	if cleanPath == "" || cleanPath == "/" {
		return nil, errors.New("请选择要重命名的夸克目录")
	}
	rule := Rule{Pattern: req.Pattern, Template: req.Template}
	if err := rule.Validate(); err != nil {
		return nil, err
	}
	rootFID, err := q.ResolvePath(ctx, cleanPath)
	if err != nil {
		return nil, err
	}
	files, existing, err := collectFiles(ctx, q, rootFID, req.Recursive)
	if err != nil {
		return nil, err
	}
	label := strings.TrimSpace(req.TaskName)
	if label == "" {
		label = path.Base(cleanPath)
	}
	res := &PreviewResult{Path: cleanPath, Total: len(files), Items: []PreviewItem{}}
	seq := 0
	var items []PreviewItem
	for _, f := range files {
		ok, err := rule.Matches(f.name)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		seq++
		res.Matched++
		newName, _, aerr := rule.Apply(f.name, label, seq)
		it := PreviewItem{
			FID:     f.fid,
			RelPath: path.Join(f.dirRel, f.name),
			OldName: f.name,
			NewName: newName,
		}
		switch {
		case aerr != nil:
			it.Status = "error"
			it.Reason = aerr.Error()
			res.Error++
		case newName == f.name:
			it.Status = "skip"
			it.Reason = "无需重命名"
			res.Skip++
		default:
			it.Status = "rename"
		}
		items = append(items, it)
	}
	// Collision detection per directory against existing names and among the
	// pending proposed names.
	targetCount := map[string]int{}
	for _, it := range items {
		if it.Status != "rename" {
			continue
		}
		dir := path.Dir(it.RelPath)
		if dir == "." {
			dir = ""
		}
		targetCount[dir+"\x00"+it.NewName]++
	}
	for i := range items {
		it := &items[i]
		if it.Status != "rename" {
			continue
		}
		dir := path.Dir(it.RelPath)
		if dir == "." {
			dir = ""
		}
		key := dir + "\x00" + it.NewName
		if targetCount[key] > 1 {
			it.Status = "conflict"
			it.Reason = "多个文件将重命名为同一名称"
			res.Conflict++
			continue
		}
		if existing[dir][it.NewName] {
			it.Status = "conflict"
			it.Reason = "目标名称已存在"
			res.Conflict++
			continue
		}
		res.Rename++
	}
	res.Items = items
	return res, nil
}

// Apply recomputes the plan and executes the renames that are safe.
func Apply(ctx context.Context, q QuarkAPI, req Request) (*ApplyResult, error) {
	plan, err := Preview(ctx, q, req)
	if err != nil {
		return nil, err
	}
	res := &ApplyResult{Path: plan.Path, Total: plan.Total, Matched: plan.Matched, Items: plan.Items}
	for i := range res.Items {
		it := &res.Items[i]
		switch it.Status {
		case "rename":
			if err := q.Rename(ctx, it.FID, it.NewName); err != nil {
				it.Status = "error"
				it.Reason = err.Error()
				res.Failed++
			} else {
				it.Status = "renamed"
				res.Renamed++
			}
		case "skip":
			res.Skip++
		case "conflict":
			res.Conflict++
		case "error":
			res.Failed++
		}
	}
	return res, nil
}
