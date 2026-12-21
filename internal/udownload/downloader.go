package udownload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/uhttp"
)

// FetchFunc fetches the byte range [start, start+length) and returns a reader
// over exactly those bytes (already Range-validated by the implementation).
type FetchFunc func(ctx context.Context, start, length int64) (io.ReadCloser, error)

// Config configures a Downloader (upstream net.Downloader knobs).
type Config struct {
	Concurrency int                 // parallel chunk fetches (link.Concurrency)
	PartSize    int64               // chunk size (link.PartSize)
	Limiter     *ConcurrencyLimiter // global cap on concurrent fetches (optional)
	Buffers     BufferStore         // chunk buffer pool (memory-first + disk spill); nil → heap
	Fetch       FetchFunc
	Touch       func()      // optional stall-guard heartbeat called during reads
	OnBytes     func(int64) // optional, called after each chunk lands
}

// Downloader fetches a byte range using parallel, independently-retried chunks
// (upstream net.Downloader semantics: chunked fetch + retry classification +
// jitter + concurrency limit), writing each chunk at its known offset.
type Downloader struct {
	cfg       Config
	backoffMu sync.Mutex
	backoff   int // grows on overload (extra jitter), decays on success
}

// New builds a Downloader.
func New(cfg Config) *Downloader {
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	if cfg.Concurrency > 64 {
		cfg.Concurrency = 64
	}
	if cfg.PartSize <= 0 {
		cfg.PartSize = 10 << 20
	}
	if cfg.Buffers == nil {
		cfg.Buffers = defaultBufferStore()
	}
	return &Downloader{cfg: cfg}
}

// maxChunkRetries follows upstream net.DefaultPartBodyMaxRetries.
const maxChunkRetries = 3

// FetchRange fills dst with the bytes [start, start+length). dst offset 0
// corresponds to `start`. Chunks are fetched concurrently and each retried
// independently, so one bad chunk never corrupts or aborts the rest.
func (d *Downloader) FetchRange(ctx context.Context, start int64, dst io.WriterAt, length int64) error {
	if length <= 0 {
		return nil
	}
	type chunkJob struct{ off, n int64 } // off relative to start
	var jobs []chunkJob
	for off := int64(0); off < length; off += d.cfg.PartSize {
		n := d.cfg.PartSize
		if off+n > length {
			n = length - off
		}
		jobs = append(jobs, chunkJob{off, n})
	}

	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	var (
		errOnce  sync.Once
		firstErr error
	)
	fail := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			wcancel()
		})
	}

	jobCh := make(chan chunkJob)
	var wg sync.WaitGroup
	workers := d.cfg.Concurrency
	if workers > len(jobs) {
		workers = len(jobs)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				if wctx.Err() != nil {
					return
				}
				if err := d.fetchChunk(wctx, start+job.off, dst, job.off, job.n); err != nil {
					fail(err)
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobCh)
		for _, j := range jobs {
			select {
			case jobCh <- j:
			case <-wctx.Done():
				return
			}
		}
	}()

	wg.Wait()
	return firstErr
}

// fetchChunk downloads one chunk into dst at relOff, retrying transient /
// overload failures with jitter (upstream tryDownloadChunk classification).
func (d *Downloader) fetchChunk(ctx context.Context, absStart int64, dst io.WriterAt, relOff, n int64) error {
	var lastErr error
	for attempt := 0; attempt <= maxChunkRetries; attempt++ {
		if attempt > 0 {
			delay := d.jitter(attempt)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := d.cfg.Limiter.Acquire(ctx); err != nil {
			return err
		}
		rc, err := d.cfg.Fetch(ctx, absStart, n)
		if err != nil {
			d.cfg.Limiter.Release()
			if isPermanent(err) {
				return err
			}
			d.noteOverload()
			lastErr = err
			continue
		}
		ow := io.NewOffsetWriter(dst, relOff)
		cr := &countingReader{r: rc, touch: d.cfg.Touch}
		got, cerr := io.CopyBuffer(ow, cr, make([]byte, 32*1024))
		_ = rc.Close()
		d.cfg.Limiter.Release()
		if cerr == nil && got == n {
			d.noteSuccess()
			if d.cfg.OnBytes != nil {
				d.cfg.OnBytes(n)
			}
			return nil
		}
		if cerr != nil && isPermanent(cerr) {
			return cerr
		}
		d.noteOverload()
		if cerr != nil {
			lastErr = cerr
		} else {
			lastErr = fmt.Errorf("分块短读: %d != %d", got, n)
		}
	}
	return fmt.Errorf("分块 %d 重试 %d 次后仍失败: %w", absStart, maxChunkRetries, lastErr)
}

// jitter returns an escalating, randomized backoff (200–500 ms base, growing
// with overload). Upstream uses rand(200~500ms); we widen under sustained
// overload.
func (d *Downloader) jitter(attempt int) time.Duration {
	d.backoffMu.Lock()
	b := d.backoff
	d.backoffMu.Unlock()
	base := 200 + rand.Intn(300)
	span := time.Duration(base*(1<<uint(minInt(attempt, 4)))) * time.Millisecond
	span += time.Duration(b*100) * time.Millisecond
	if span > 5*time.Second {
		span = 5 * time.Second
	}
	return span
}

func (d *Downloader) noteOverload() {
	d.backoffMu.Lock()
	if d.backoff < 8 {
		d.backoff++
	}
	d.backoffMu.Unlock()
}

func (d *Downloader) noteSuccess() {
	d.backoffMu.Lock()
	if d.backoff > 0 {
		d.backoff--
	}
	d.backoffMu.Unlock()
}

// isPermanent reports whether err is non-retryable (e.g. 404/403/416).
func isPermanent(err error) bool {
	var se *uhttp.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case 408, 429, 500, 502, 503, 504:
			return false // transient / overload
		case 400, 401, 403, 404, 410, 416, 451:
			return true
		default:
			return se.Code >= 400 && se.Code < 500
		}
	}
	return false // network / timeout errors are retryable
}

// countingReader feeds the stall-guard heartbeat and optional byte counter.
type countingReader struct {
	r     io.Reader
	touch func()
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && c.touch != nil {
		c.touch()
	}
	return n, err
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
