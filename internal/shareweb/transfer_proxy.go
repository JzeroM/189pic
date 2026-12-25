package shareweb

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

func readBody(r *http.Request) []byte {
	if r.Body == nil {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	return raw
}

func extractNodeID(raw []byte) int64 {
	if len(raw) == 0 {
		return 0
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return 0
	}
	switch v := m["nodeId"].(type) {
	case float64:
		return int64(v)
	case string:
		return parseInt64(v)
	}
	return 0
}

func (s *Server) proxyToNode(w http.ResponseWriter, r *http.Request, nodeID int64, method, path string, body []byte) {
	n, err := s.nodeForRequest(r, nodeID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	status, raw, err := callNodeRaw(ctx, n, method, path, body)
	proxyNodeError(w, n, status, raw, err)
}

// --- transfer jobs proxy ---

func (s *Server) transferJobs(w http.ResponseWriter, r *http.Request) {
	if queryInt64(r, "nodeId") > 0 {
		s.proxyToNode(w, r, 0, http.MethodGet, "/api/integration/v1/jobs", nil)
		return
	}
	nodes, err := s.st.TransferNodes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(nodes) == 0 {
		writeJSON(w, []any{})
		return
	}
	type result struct {
		jobs []any
	}
	results := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i := range nodes {
		if !nodes[i].Enabled {
			continue
		}
		wg.Add(1)
		go func(idx int, n store.TransferNode) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			status, raw, err := callNodeRaw(ctx, &n, http.MethodGet, "/api/integration/v1/jobs", nil)
			if err != nil || status != http.StatusOK {
				return
			}
			var list []any
			if json.Unmarshal(raw, &list) != nil {
				return
			}
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					m["nodeId"] = n.ID
					m["nodeName"] = n.Name
				}
			}
			results[idx].jobs = list
		}(i, nodes[i])
	}
	wg.Wait()
	out := make([]any, 0)
	for _, r := range results {
		out = append(out, r.jobs...)
	}
	writeJSON(w, out)
}

func (s *Server) transferCreateJob(w http.ResponseWriter, r *http.Request) {
	raw := readBody(r)
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	s.proxyToNode(w, r, nid, http.MethodPost, "/api/integration/v1/jobs", raw)
}

func (s *Server) transferGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.proxyToNode(w, r, 0, http.MethodGet, "/api/integration/v1/jobs/"+id, nil)
}

func (s *Server) transferUpdateJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw := readBody(r)
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	s.proxyToNode(w, r, nid, http.MethodPut, "/api/integration/v1/jobs/"+id, raw)
}

func (s *Server) transferDeleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw := readBody(r)
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	s.proxyToNode(w, r, nid, http.MethodDelete, "/api/integration/v1/jobs/"+id, nil)
}

func (s *Server) transferRunJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw := readBody(r)
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	s.proxyToNode(w, r, nid, http.MethodPost, "/api/integration/v1/jobs/"+id+"/run", raw)
}

func (s *Server) transferStopJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw := readBody(r)
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	var body []byte
	if len(raw) > 0 {
		body = raw
	}
	s.proxyToNode(w, r, nid, http.MethodPost, "/api/integration/v1/jobs/"+id+"/stop", body)
}

func (s *Server) transferRetryFile(w http.ResponseWriter, r *http.Request) {
	s.transferFailedFileAction(w, r, "retry")
}

func (s *Server) transferAbandonFile(w http.ResponseWriter, r *http.Request) {
	s.transferFailedFileAction(w, r, "abandon")
}

func (s *Server) transferFailedFileAction(w http.ResponseWriter, r *http.Request, action string) {
	id := r.PathValue("id")
	raw := readBody(r)
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		nid = extractNodeID(raw)
	}
	s.proxyToNode(w, r, nid, http.MethodPost, "/api/integration/v1/jobs/"+id+"/files/"+action, raw)
}

func (s *Server) transferJobRuns(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.proxyToNode(w, r, 0, http.MethodGet, "/api/integration/v1/jobs/"+id+"/runs", nil)
}

func (s *Server) transferBrowse(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Del("nodeId")
	s.proxyToNode(w, r, 0, http.MethodGet, "/api/integration/v1/browse?"+q.Encode(), nil)
}
