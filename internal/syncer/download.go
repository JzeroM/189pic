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

	"github.com/JzeroM/189pic/internal/cas"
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

// dlConcurrency resolves the parallel range connections used for large
// downloads: explicit environment variable wins, then the per-instance web
// setting, then the built-in default. Quark's CDN throttles per connection,
// so one stream is slow.
func dlConcurrency(preferred int) int {
	if v := os.Getenv("Q2T_DL_CONCURRENCY"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return clampConcurrency(n)
		}
	}
	if preferred > 0 {
		return clampConcurrency(preferred)
	}
	return 4
}

func clampConcurrency(n int) int {
	if n < 1 {
		return 1
	}
	if n > 16 {
		return 16
	}
	return n
}

// dlPartSize resolves the size of one downloaded range in bytes
// (environment variable > web setting > default).
func dlPartSize(preferredMB int) int64 {
	if v := os.Getenv("Q2T_DL_PART_MB"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return int64(n) * 1024 * 1024
		}
	}
	if preferredMB > 0 {
		return int64(preferredMB) * 1024 * 1024
	}
	return 10 * 1024 * 1024
}

// progressAgg aggregates concurrent workers into one progress report.
// The reported speed is the combined total across all connections.
type progressAgg struct {
	total int64
	read  int64
	last  int64
	at    time.Time
	start time.Time
	on    func(read, total int64, speed float64)
	mu    sync.Mutex
}

// newProgressAgg creates an aggregator. initial bytes (e.g. resumed data) are
// counted into the progress but never into the speed window.
func newProgressAgg(total, initial int64, on func(read, total int64, speed float64)) *progressAgg {
	now := time.Now()
	return &progressAgg{
		total: total,
		read:  initial,
		last:  initial,
		at:    now,
		start: now,
		on:    on,
	}
}

func (a *progressAgg) add(n int64) {
	atomic.AddInt64(&a.read, n)
}

// report should be called periodically (e.g. from a ticker goroutine).
func (a *progressAgg) report() {
	if a.on == nil {
		return
	}
	read := atomic.LoadInt64(&a.read)
	now := time.Now()
	a.mu.Lock()
	elapsed := now.Sub(a.at).Seconds()
	delta := read - a.last
	a.last, a.at = read, now
	start := a.start
	a.mu.Unlock()
	speed := 0.0
	if elapsed >= 0.05 {
		speed = float64(delta) / elapsed
	} else if since := now.Sub(start).Seconds(); since >= 0.05 {
		speed = float64(read) / since // first window: average since start
	}
	a.on(read, a.total, speed)
}

// countingReader feeds the shared guard and progress aggregator.
type countingReader struct {
	r     io.Reader
	guard *stallGuard
	agg   *progressAgg
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 {
		if c.guard != nil {
			c.guard.touch()
		}
		if c.agg != nil {
			c.agg.add(int64(n))
		}
	}
	return n, err
}

// offsetWriter writes into a file at a fixed offset (parts arrive out of order).
type offsetWriter struct {
	f   *os.File
	off int64
}

func (w *offsetWriter) Write(p []byte) (int, error) {
	n, err := w.f.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

// downloadRanged downloads size bytes with parallel range requests and writes
// them into tmpPath. Quark's CDN throttles per connection, so a single stream
// is far slower than N concurrent ranges.
//
// When resume is non-nil, ranges already on disk are skipped and newly
// finished ranges are recorded so a later retry continues from the断点.
func downloadRanged(ctx context.Context, tmpPath string, size, partSize int64, concurrency int,
	openRange func(ctx context.Context, start, end int64) (io.ReadCloser, error),
	onProgress func(read, total int64, speed float64),
	onStall func(string),
	resume *resumeState) error {
	if size <= 0 {
		return fmt.Errorf("无效的文件大小: %d", size)
	}
	if partSize <= 0 {
		partSize = 10 * 1024 * 1024
	}
	if concurrency < 1 {
		concurrency = 4
	}
	f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, serr := f.Stat(); serr != nil || st.Size() != size {
		if err := f.Truncate(size); err != nil {
			return err
		}
	}

	dlCtx, guard := newStallGuard(ctx, stallTimeout(), onStall)
	defer guard.close()

	agg := newProgressAgg(size, resume.completedBytes(), onProgress)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-dlCtx.Done():
				return
			case <-ticker.C:
				agg.report()
			}
		}
	}()
	defer close(done)

	type part struct{ start, end int64 }
	parts := make(chan part)
	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error
	fail := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			guard.close() // cancels dlCtx, aborting the other workers
		})
	}

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range parts {
				if dlCtx.Err() != nil {
					return
				}
				rc, err := openRange(dlCtx, p.start, p.end)
				if err != nil {
					fail(fmt.Errorf("分段 %d-%d: %w", p.start, p.end, err))
					return
				}
				counter := &countingReader{r: rc, guard: guard, agg: agg}
				buf := make([]byte, 1024*1024)
				_, err = io.CopyBuffer(&offsetWriter{f: f, off: p.start}, counter, buf)
				rc.Close()
				if err != nil {
					fail(fmt.Errorf("分段 %d-%d: %w", p.start, p.end, err))
					return
				}
				if resume != nil {
					if err := resume.mark(p.start, p.end); err != nil {
						fail(fmt.Errorf("记录断点失败: %w", err))
						return
					}
				}
			}
		}()
	}

	skipped := 0
	for off := int64(0); off < size; off += partSize {
		end := off + partSize - 1
		if end >= size {
			end = size - 1
		}
		if resume != nil && resume.covers(off, end) {
			skipped++
			continue
		}
		select {
		case parts <- part{off, end}:
		case <-dlCtx.Done():
		}
		if dlCtx.Err() != nil {
			break
		}
	}
	close(parts)
	wg.Wait()
	agg.report()

	if serr := guard.stalledErr(); serr != nil {
		return serr
	}
	if firstErr != nil {
		return firstErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := dlCtx.Err(); err != nil {
		return fmt.Errorf("下载被中止: %w", err)
	}
	return f.Sync()
}

// hashFile computes the file MD5 and 189 slice MD5 over an existing file.
func hashFile(path string, sliceSize int64, onProgress func(read, total int64)) (string, string, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", "", nil, err
	}
	h := cas.NewHasher(sliceSize)
	buf := make([]byte, 1024*1024)
	var read int64
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := h.Write(buf[:n]); werr != nil {
				return "", "", nil, werr
			}
			read += int64(n)
			if onProgress != nil {
				onProgress(read, st.Size())
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", nil, err
		}
	}
	md5Hex, sliceMD5, _ := h.Sum()
	return md5Hex, sliceMD5, h.SliceB64s(), nil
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
	start    time.Time
	windowAt time.Time
	lastTick time.Time

	// onProgress receives downloaded bytes, total and the transfer speed.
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
			winElapsed := now.Sub(s.windowAt).Seconds()
			speed := 0.0
			if winElapsed >= 0.05 {
				speed = float64(s.window) / winElapsed
			} else if since := now.Sub(s.start).Seconds(); since >= 0.05 {
				speed = float64(s.read) / since // first window: average since start
			}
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
		start:      now,
		windowAt:   now,
		lastTick:   now.Add(-time.Hour), // report immediately on first chunk
		onProgress: onProgress,
		tick:       500 * time.Millisecond,
	}
}

// TempDir returns the resolved download temp directory.
func (e *Engine) TempDir() string {
	return e.tempDir()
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
