package syncer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// stallTimeout is how long a download may stay silent before it is aborted
// and retried. Without this a stalled TCP connection hangs the run forever.
func stallTimeout() time.Duration {
	if v := os.Getenv("Q2T_STALL_TIMEOUT"); v != "" {
		var sec int
		if _, err := fmt.Sscan(v, &sec); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 60 * time.Second
}

// stallGuard aborts a transfer when no bytes moved for stallTimeout().
type stallGuard struct {
	lastActivity atomic.Int64
	lastNote     atomic.Int64

	mu      sync.Mutex
	stalled bool
	reason  string
	done    chan struct{}
	cancel  context.CancelFunc
	timeout time.Duration
	onStall func(string)
}

// newStallGuard watches ctx; when the transfer goes silent for timeout it
// cancels the derived context (aborting the HTTP body read) and calls onStall.
func newStallGuard(ctx context.Context, timeout time.Duration, onStall func(string)) (context.Context, *stallGuard) {
	if timeout <= 0 {
		timeout = stallTimeout()
	}
	child, cancel := context.WithCancel(ctx)
	g := &stallGuard{
		done:    make(chan struct{}),
		cancel:  cancel,
		timeout: timeout,
		onStall: onStall,
	}
	g.touch()
	g.lastNote.Store(time.Now().UnixNano())
	go g.watch(child)
	return child, g
}

func (g *stallGuard) watch(ctx context.Context) {
	// Tick faster than the timeout so detection latency stays bounded.
	interval := g.timeout / 4
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.done:
			return
		case <-ticker.C:
			idle := time.Since(time.Unix(0, g.lastActivity.Load()))
			if idle >= g.timeout {
				reason := fmt.Sprintf("下载停滞 %s 无数据传输", idle.Round(time.Second))
				g.mu.Lock()
				g.stalled = true
				g.reason = reason
				g.mu.Unlock()
				if g.onStall != nil {
					g.onStall(reason)
				}
				g.cancel()
				return
			}
		}
	}
}

// touch marks activity; throttled note reports how long the stream has been
// alive so slow downloads still show progress in the UI.
func (g *stallGuard) touch() {
	g.lastActivity.Store(time.Now().UnixNano())
}

// close stops the watchdog without reporting a stall.
func (g *stallGuard) close() {
	select {
	case <-g.done:
	default:
		close(g.done)
	}
	g.cancel()
}

// stalledErr reports the stall reason if the guard aborted the transfer.
func (g *stallGuard) stalledErr() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stalled {
		return fmt.Errorf("%s", g.reason)
	}
	return nil
}

// speedReader counts bytes, tracks transfer speed and feeds the guard.
type speedReader struct {
	r        io.Reader
	guard    *stallGuard
	total    int64
	read     int64
	window   int64
	windowAt time.Time
	lastTick time.Time

	// onProgress receives downloaded bytes, total and the smoothed speed.
	onProgress func(read, total int64, bytesPerSec float64)
	// tick is the minimum interval between onProgress calls.
	tick time.Duration
}

func (s *speedReader) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if n > 0 {
		s.read += int64(n)
		s.window += int64(n)
		if s.guard != nil {
			s.guard.touch()
		}
		now := time.Now()
		if s.onProgress != nil && now.Sub(s.lastTick) >= s.tick {
			speed := float64(s.window) / now.Sub(s.windowAt).Seconds()
			s.lastTick = now
			s.window, s.windowAt = 0, now
			s.onProgress(s.read, s.total, speed)
		}
	}
	return n, err
}

func newSpeedReader(r io.Reader, total int64, guard *stallGuard, onProgress func(read, total int64, bytesPerSec float64)) *speedReader {
	now := time.Now()
	return &speedReader{
		r:          r,
		guard:      guard,
		total:      total,
		windowAt:   now,
		lastTick:   now.Add(-time.Hour), // report immediately on first chunk
		onProgress: onProgress,
		tick:       500 * time.Millisecond,
	}
}

func (e *Engine) tempDir() string {
	cfg := e.st.Config()
	if strings.TrimSpace(cfg.TempDir) != "" {
		return cfg.TempDir
	}
	return filepath.Join("data", "tmp")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func humanSpeed(bps float64) string {
	return humanBytes(int64(bps)) + "/s"
}

func shortErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
