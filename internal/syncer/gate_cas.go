package syncer

import (
	"context"
	"path"
	"strings"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/store"
)

// gateCASInventory indexes .cas files under a target directory by their
// quality-agnostic unit identity (TV episode key or same-name file stem).
type gateCASInventory struct {
	units map[string]string // unit key -> actual .cas filename
}

func newGateCASInventory() *gateCASInventory {
	return &gateCASInventory{units: map[string]string{}}
}

// gateSourceUnitKey mirrors episodeCASKey for TV episodes and falls back to
// the same-name CAS stem for movies / unparseable names. relDir is relative to
// the season directory being inspected.
func gateSourceUnitKey(relDir, sourceName string) string {
	if key, ok := episodeCASKey(relDir, sourceName); ok {
		return "e\x00" + relDir + "\x00" + key
	}
	return "f\x00" + relDir + "\x00" + cas.Stem(cas.FileName(sourceName))
}

func (inv *gateCASInventory) add(relDir, casName string) {
	if inv == nil {
		return
	}
	if inv.units == nil {
		inv.units = map[string]string{}
	}
	sourceName := sourceNameFromCASName(casName)
	unit := gateSourceUnitKey(relDir, sourceName)
	if cur := inv.units[unit]; cur == "" || casName < cur {
		inv.units[unit] = casName
	}
}

func (inv *gateCASInventory) match(relDir, sourceName string) (string, bool) {
	if inv == nil {
		return "", false
	}
	unit := gateSourceUnitKey(relDir, sourceName)
	if actual := inv.units[unit]; actual != "" {
		return actual, true
	}
	return "", false
}

func (inv *gateCASInventory) unitMap() map[string]string {
	out := map[string]string{}
	if inv == nil {
		return out
	}
	for k, v := range inv.units {
		out[k] = v
	}
	return out
}

// scanGateTargetCAS reads .cas names from the Tianyi directory mirroring the
// inspected season source path. Failures are best-effort: an empty inventory
// falls back to the existing done-record behaviour.
func (e *Engine) scanGateTargetCAS(ctx context.Context, job *store.Job, targetRel string) *gateCASInventory {
	inv := newGateCASInventory()
	if job == nil {
		return inv
	}
	c, err := e.TianyiForJob(job)
	if err != nil || c == nil || !c.LoggedIn() {
		return inv
	}
	targetRoot := path.Join(job.TargetPath, targetRel)
	rootFID, err := c.ResolveDir(ctx, targetRoot)
	if err != nil {
		return inv
	}
	visited := map[string]bool{rootFID: true}
	var walk func(fid, rel string, depth int)
	walk = func(fid, rel string, depth int) {
		if depth > 12 {
			return
		}
		entries, lerr := c.List(ctx, fid)
		if lerr != nil {
			if e.logs != nil {
				e.logs.Warn(0, "门控 CAS 统计读取目标目录失败 %s: %v", rel, shortErr(lerr))
			}
			return
		}
		for _, en := range entries {
			if en.IsDir {
				if visited[en.ID] {
					continue
				}
				visited[en.ID] = true
				walk(en.ID, path.Join(rel, en.Name), depth+1)
				continue
			}
			if strings.HasSuffix(strings.ToLower(en.Name), ".cas") {
				inv.add(rel, en.Name)
			}
		}
	}
	walk(rootFID, "", 0)
	return inv
}
