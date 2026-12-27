package shareweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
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
	n, err := s.nodeForRequest(r, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := r.URL.Query()
	q.Del("nodeId")
	force := r.URL.Query().Get("refresh") == "1"
	q.Del("refresh")
	key := fmt.Sprintf("remote|%d|%s|%s", n.ID, n.URL, q.Encode())
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	data, err := s.cachedBrowseJSON(ctx, key, 20*time.Second, force, func(fctx context.Context) ([]byte, error) {
		nctx, ncancel := context.WithTimeout(fctx, 25*time.Second)
		defer ncancel()
		status, raw, nerr := callNodeRaw(nctx, n, http.MethodGet, "/api/integration/v1/browse?"+q.Encode(), nil)
		if nerr != nil {
			return nil, fmt.Errorf("连接传输节点「%s」失败: %v", n.Name, nerr)
		}
		if status != http.StatusOK {
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && m["error"] != nil {
				return nil, errors.New(fmt.Sprint(m["error"]))
			}
			return nil, fmt.Errorf("传输节点「%s」返回 HTTP %d", n.Name, status)
		}
		return raw, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeRawPass(w, http.StatusOK, data)
}

func (s *Server) transferForgetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	nid := queryInt64(r, "nodeId")
	s.proxyToNode(w, r, nid, http.MethodPost, "/api/integration/v1/jobs/"+id+"/forget", nil)
}

func (s *Server) transferJobLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Del("nodeId")
	s.proxyToNode(w, r, 0, http.MethodGet, "/api/integration/v1/logs?"+q.Encode(), nil)
}

func (s *Server) transferSnapshots(w http.ResponseWriter, r *http.Request) {
	nid := queryInt64(r, "nodeId")
	nodes, err := s.st.TransferNodes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	targets := make([]store.TransferNode, 0, len(nodes))
	for _, n := range nodes {
		if nid > 0 {
			if n.ID == nid {
				targets = append(targets, n)
			}
		} else if n.Enabled {
			targets = append(targets, n)
		}
	}
	if nid > 0 && len(targets) == 0 {
		writeErr(w, http.StatusNotFound, "传输节点不存在")
		return
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := make([]map[string]any, 0)
	var singleErr error
	var singleStatus int
	var singleRaw []byte
	for i := range targets {
		n := targets[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			status, raw, err := callNodeRaw(ctx, &n, http.MethodGet, "/api/integration/v1/snapshots", nil)
			if nid > 0 && (err != nil || status != http.StatusOK) {
				mu.Lock()
				singleErr, singleStatus, singleRaw = err, status, raw
				mu.Unlock()
				return
			}
			if err != nil || status != http.StatusOK {
				return
			}
			var list []map[string]any
			if json.Unmarshal(raw, &list) != nil {
				return
			}
			for _, item := range list {
				if item == nil {
					continue
				}
				item["nodeId"] = n.ID
				item["nodeName"] = n.Name
			}
			mu.Lock()
			out = append(out, list...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if nid > 0 && singleErr != nil && singleStatus == 0 {
		writeErr(w, http.StatusBadGateway, "传输节点不可用: "+singleErr.Error())
		return
	}
	if nid > 0 && singleStatus != 0 && singleStatus != http.StatusOK {
		proxyNodeError(w, &targets[0], singleStatus, singleRaw, nil)
		return
	}
	sort.SliceStable(out, func(i, j int) bool {
		ci, _ := out[i]["createdAt"].(string)
		cj, _ := out[j]["createdAt"].(string)
		if ci != cj {
			return ci > cj
		}
		return queryInt64Map(out[i], "id") > queryInt64Map(out[j], "id")
	})
	writeJSON(w, out)
}

func queryInt64Map(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

func (s *Server) transferSnapshotGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		writeErr(w, http.StatusBadRequest, "缺少传输节点")
		return
	}
	s.proxyToNode(w, r, nid, http.MethodGet, "/api/integration/v1/snapshots/"+id, nil)
}

func (s *Server) transferSnapshotDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	nid := queryInt64(r, "nodeId")
	if nid <= 0 {
		writeErr(w, http.StatusBadRequest, "缺少传输节点")
		return
	}
	s.proxyToNode(w, r, nid, http.MethodDelete, "/api/integration/v1/snapshots/"+id, nil)
}

func (s *Server) transferSnapshotsBatchDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []struct {
			NodeID int64 `json:"nodeId"`
			ID     int64 `json:"id"`
		} `json:"items"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "未选择快照")
		return
	}
	groups := map[int64][]int64{}
	seen := map[int64]map[int64]bool{}
	for _, it := range req.Items {
		if it.NodeID <= 0 || it.ID <= 0 {
			writeErr(w, http.StatusBadRequest, "快照参数无效")
			return
		}
		if seen[it.NodeID] == nil {
			seen[it.NodeID] = map[int64]bool{}
		}
		if seen[it.NodeID][it.ID] {
			continue
		}
		seen[it.NodeID][it.ID] = true
		groups[it.NodeID] = append(groups[it.NodeID], it.ID)
	}
	if len(groups) == 0 {
		writeErr(w, http.StatusBadRequest, "未选择快照")
		return
	}
	nodes, err := s.st.TransferNodes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	byID := make(map[int64]store.TransferNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	nodeIDs := make([]int64, 0, len(groups))
	for nid := range groups {
		nodeIDs = append(nodeIDs, nid)
	}
	sort.Slice(nodeIDs, func(i, j int) bool { return nodeIDs[i] < nodeIDs[j] })
	type nodeResult struct {
		NodeID   int64  `json:"nodeId"`
		NodeName string `json:"nodeName,omitempty"`
		Deleted  int64  `json:"deleted"`
		Error    string `json:"error,omitempty"`
	}
	results := make([]nodeResult, len(nodeIDs))
	var wg sync.WaitGroup
	for idx, nid := range nodeIDs {
		idx, nid := idx, nid
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := nodeResult{NodeID: nid}
			n, ok := byID[nid]
			if !ok {
				res.Error = "传输节点不存在"
				results[idx] = res
				return
			}
			res.NodeName = n.Name
			if !n.Enabled {
				res.Error = fmt.Sprintf("传输节点「%s」已禁用", n.Name)
				results[idx] = res
				return
			}
			body, _ := json.Marshal(map[string]any{"ids": groups[nid]})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			status, raw, err := callNodeRaw(ctx, &n, http.MethodPost, "/api/integration/v1/snapshots/batch-delete", body)
			if err != nil {
				res.Error = fmt.Sprintf("连接传输节点「%s」失败: %v", n.Name, err)
				results[idx] = res
				return
			}
			if status != http.StatusOK {
				res.Error = fmt.Sprintf("传输节点「%s」返回 HTTP %d", n.Name, status)
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil && m["error"] != nil {
					res.Error = fmt.Sprint(m["error"])
				}
				results[idx] = res
				return
			}
			var out struct {
				Deleted int64 `json:"deleted"`
			}
			if json.Unmarshal(raw, &out) == nil {
				res.Deleted = out.Deleted
			}
			results[idx] = res
		}()
	}
	wg.Wait()
	var total int64
	for _, res := range results {
		total += res.Deleted
	}
	writeJSON(w, map[string]any{"ok": true, "deleted": total, "results": results})
}
