// Package logx keeps a bounded in-memory log ring for the web UI plus a
// rolling log file.
package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const ringSize = 2000

// Entry is one log line.
type Entry struct {
	Seq     int64  `json:"seq"`
	Time    int64  `json:"time"`
	Level   string `json:"level"`
	RunID   int64  `json:"runId,omitempty"`
	Message string `json:"message"`
}

// Hub fans log lines out to the UI.
type Hub struct {
	mu      sync.Mutex
	entries []Entry
	seq     int64
	subs    map[chan Entry]struct{}
	file    *os.File
}

// New creates a hub writing to dir/app-YYYY-MM-DD.log.
func New(dir string) (*Hub, error) {
	h := &Hub{subs: map[chan Entry]struct{}{}}
	if dir == "" {
		return h, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, "app-"+time.Now().Format("2006-01-02")+".log")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	h.file = f
	return h, nil
}

// Close closes the log file.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file != nil {
		h.file.Close()
	}
}

// Log appends a line.
func (h *Hub) Log(level string, runID int64, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	now := time.Now()
	h.mu.Lock()
	h.seq++
	e := Entry{Seq: h.seq, Time: now.Unix(), Level: level, RunID: runID, Message: msg}
	h.entries = append(h.entries, e)
	if len(h.entries) > ringSize {
		h.entries = append([]Entry(nil), h.entries[len(h.entries)-ringSize:]...)
	}
	if h.file != nil {
		fmt.Fprintf(h.file, "[%s] [%s] %s\n", now.Format("15:04:05"), level, msg)
	}
	subs := make([]chan Entry, 0, len(h.subs))
	for ch := range h.subs {
		subs = append(subs, ch)
	}
	h.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- e:
		default:
		}
	}
}

func (h *Hub) Info(runID int64, format string, args ...any)  { h.Log("INFO", runID, format, args...) }
func (h *Hub) Warn(runID int64, format string, args ...any)  { h.Log("WARN", runID, format, args...) }
func (h *Hub) Error(runID int64, format string, args ...any) { h.Log("ERROR", runID, format, args...) }

// Entries returns entries with Seq > since, plus the latest sequence number.
func (h *Hub) Entries(since int64, runID int64, limit int) ([]Entry, int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if limit <= 0 || limit > ringSize {
		limit = ringSize
	}
	out := make([]Entry, 0, 64)
	for i := len(h.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := h.entries[i]
		if e.Seq <= since {
			break
		}
		if runID > 0 && e.RunID != runID {
			continue
		}
		out = append(out, e)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, h.seq
}

// Subscribe returns a channel of live entries and an unsubscribe function.
func (h *Hub) Subscribe() (<-chan Entry, func()) {
	ch := make(chan Entry, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}
