package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

var (
	gateNodeTimeout     = 4 * time.Second
	gateProgressTimeout = 10 * time.Second
	gateJobsTTL         = 6 * time.Second
	gateProgressTTL     = 8 * time.Second
)

type gateProgressCacheEntry struct {
	resp    gateProgressResp
	ok      bool
	expires time.Time
}

type gateProgressCall struct {
	done chan struct{}
	resp gateProgressResp
	ok   bool
}

func cloneGateJobs(in []gateJob) []gateJob {
	return append([]gateJob(nil), in...)
}

func (s *Server) invalidateGateProgressCache() {
	s.gateMu.Lock()
	s.gateProgressCache = nil
	s.gateMu.Unlock()
}

func (s *Server) invalidateGateCache() {
	s.gateMu.Lock()
	s.gateJobsCache = nil
	s.gateJobsCacheSet = false
	s.gateJobsExpires = time.Time{}
	s.gateProgressCache = nil
	s.gateMu.Unlock()
}

// loadGateJobs returns cached jobs from all enabled nodes. Concurrent callers
// share one refresh; a failed node keeps its previous cached jobs so an
// offline VPS never blocks or empties the page.
func (s *Server) loadGateJobs(ctx context.Context) []gateJob {
	s.gateMu.Lock()
	if s.gateJobsCacheSet && time.Now().Before(s.gateJobsExpires) {
		out := cloneGateJobs(s.gateJobsCache)
		s.gateMu.Unlock()
		return out
	}
	if call := s.gateJobsCall; call != nil {
		s.gateMu.Unlock()
		select {
		case <-call:
		case <-ctx.Done():
		}
		s.gateMu.Lock()
		out := cloneGateJobs(s.gateJobsCache)
		s.gateMu.Unlock()
		return out
	}
	old := cloneGateJobs(s.gateJobsCache)
	call := make(chan struct{})
	s.gateJobsCall = call
	s.gateMu.Unlock()

	jobs := s.fetchGateJobs(ctx, old)

	s.gateMu.Lock()
	s.gateJobsCache = jobs
	s.gateJobsCacheSet = true
	s.gateJobsExpires = time.Now().Add(gateJobsTTL)
	s.gateJobsCall = nil
	close(call)
	out := cloneGateJobs(jobs)
	s.gateMu.Unlock()
	return out
}

func (s *Server) fetchGateJobs(ctx context.Context, old []gateJob) []gateJob {
	nodes, err := s.st.TransferNodes()
	if err != nil {
		return old
	}
	type nodeResult struct {
		node store.TransferNode
		jobs []gateJob
		ok   bool
	}
	var wg sync.WaitGroup
	results := make([]nodeResult, len(nodes))
	enabled := 0
	for i := range nodes {
		n := nodes[i]
		if !n.Enabled {
			continue
		}
		enabled++
		results[i] = nodeResult{node: n}
		wg.Add(1)
		go func(idx int, node store.TransferNode) {
			defer wg.Done()
			nctx, cancel := context.WithTimeout(ctx, gateNodeTimeout)
			defer cancel()
			status, raw, err := callNodeRaw(nctx, &node, http.MethodGet, "/api/integration/v1/jobs", nil)
			if err != nil || status != http.StatusOK {
				return
			}
			var list []gateJob
			if json.Unmarshal(raw, &list) != nil {
				return
			}
			for j := range list {
				list[j].Node = node
			}
			results[idx].jobs = list
			results[idx].ok = true
		}(i, n)
	}
	wg.Wait()
	if enabled == 0 {
		return nil
	}
	okNodes := map[int64]bool{}
	var out []gateJob
	for _, r := range results {
		if !r.node.Enabled {
			continue
		}
		if r.ok {
			okNodes[r.node.ID] = true
			out = append(out, r.jobs...)
		}
	}
	for _, j := range old {
		if !okNodes[j.Node.ID] {
			out = append(out, j)
		}
	}
	return out
}

func fetchGateProgress(ctx context.Context, j gateJob, target string, expected int) (gateProgressResp, bool, error) {
	var out gateProgressResp
	q := fmt.Sprintf("sourcePath=%s&expectedEpisodes=%d", urlQueryEscape(target), expected)
	nctx, cancel := context.WithTimeout(ctx, gateProgressTimeout)
	defer cancel()
	status, raw, err := callNodeRaw(nctx, &j.Node, http.MethodGet, fmt.Sprintf("/api/integration/v1/jobs/%d/gate-progress?%s", j.ID, q), nil)
	if err != nil {
		if errors.Is(nctx.Err(), context.DeadlineExceeded) {
			return out, false, context.DeadlineExceeded
		}
		return out, false, err
	}
	if status != http.StatusOK {
		return out, false, fmt.Errorf("节点返回 HTTP %d", status)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, false, err
	}
	return out, true, nil
}

// queryGateProgressCached caches per-node/job/season CAS progress, coalesces
// concurrent identical requests, and falls back to stale data on node errors.
func (s *Server) queryGateProgressCached(ctx context.Context, j gateJob, target string, expected int) (gateProgressResp, bool) {
	key := fmt.Sprintf("%d|%d|%s|%d", j.Node.ID, j.ID, target, expected)
	s.gateMu.Lock()
	if e, ok := s.gateProgressCache[key]; ok && time.Now().Before(e.expires) {
		s.gateMu.Unlock()
		return e.resp, e.ok
	}
	stale, hasStale := s.gateProgressCache[key]
	if call := s.gateProgressCalls[key]; call != nil {
		s.gateMu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
		}
		s.gateMu.Lock()
		if e, ok := s.gateProgressCache[key]; ok {
			s.gateMu.Unlock()
			return e.resp, e.ok
		}
		s.gateMu.Unlock()
		return gateProgressResp{}, false
	}
	if s.gateProgressCalls == nil {
		s.gateProgressCalls = map[string]*gateProgressCall{}
	}
	call := &gateProgressCall{done: make(chan struct{})}
	s.gateProgressCalls[key] = call
	s.gateMu.Unlock()

	resp, ok, fetchErr := fetchGateProgress(ctx, j, target, expected)

	s.gateMu.Lock()
	if s.gateProgressCache == nil {
		s.gateProgressCache = map[string]gateProgressCacheEntry{}
	}
	if ok {
		s.gateProgressCache[key] = gateProgressCacheEntry{resp: resp, ok: true, expires: time.Now().Add(gateProgressTTL)}
	} else if hasStale && stale.ok {
		resp, ok = stale.resp, true
		s.gateProgressCache[key] = gateProgressCacheEntry{resp: resp, ok: true, expires: time.Now().Add(2 * time.Second)}
	} else if ctx.Err() != nil || errors.Is(fetchErr, context.DeadlineExceeded) || errors.Is(fetchErr, context.Canceled) {
		// Do not cache cancellation/timeout as a zero result; the next poll
		// should be able to recover immediately.
		delete(s.gateProgressCache, key)
	} else {
		s.gateProgressCache[key] = gateProgressCacheEntry{ok: false, expires: time.Now().Add(time.Second)}
	}
	call.resp, call.ok = resp, ok
	delete(s.gateProgressCalls, key)
	close(call.done)
	s.gateMu.Unlock()
	return resp, ok
}
