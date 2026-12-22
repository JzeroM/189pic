package udownload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/uhttp"
)

// Sentinel retry classifications, mirroring upstream net/downloader's
// errNeedRetry / errCancelConcurrency / errInfiniteRetry.
var (
	errNeedRetry         = errors.New("need retry")         // transient: retry with jitter
	errCancelConcurrency = errors.New("cancel concurrency") // overload: shrink concurrency, retry
	errInfiniteRetry     = errors.New("infinite retry")     // reader's chunk: retry immediately
)

// streamState carries the adaptive concurrency and the id of the chunk the
// reader is currently waiting on (upstream d.concurrency / d.readingID).
type streamState struct {
	mu          sync.Mutex
	concurrency int64
	active      int64
	readingID   int64
}

func newStreamState(conc int) *streamState {
	return &streamState{concurrency: int64(conc), readingID: -1}
}

// gate reserves one active fetch slot, backing off while active >= concurrency.
func (s *streamState) gate(ctx context.Context) bool {
	for {
		s.mu.Lock()
		if s.active < s.concurrency {
			s.active++
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return false
		}
	}
}

func (s *streamState) ungate() {
	s.mu.Lock()
	s.active--
	s.mu.Unlock()
}

// shrink reduces allowed concurrency on overload (upstream d.concurrency = -n).
func (s *streamState) shrink() {
	s.mu.Lock()
	if s.concurrency > 1 {
		s.concurrency--
	}
	s.mu.Unlock()
}

func (s *streamState) setReadingID(id int64) {
	s.mu.Lock()
	s.readingID = id
	s.mu.Unlock()
}

func (s *streamState) isReading(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readingID == id
}

// Download returns a sequential reader over [start, start+length): the range is
// fetched in parallel PartSize chunks (out-of-order completion is fine) but
// emitted strictly in order — upstream net.Downloader → multiReadCloser
// semantics. Chunk buffers come from Config.Buffers (memory-first + disk spill),
// so memory stays bounded and this never OOMs; buffers are reused via Put.
func (d *Downloader) Download(ctx context.Context, start, length int64) (io.ReadCloser, error) {
	if length <= 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	// No global slot is taken for the whole stream: upstream download() holds
	// one at entry, but it has no per-chunk billing — we do (fetchChunkBuffer /
	// fetchOnce). Holding an extra stream-lifetime slot here double-charged
	// every file (1 + readConcurrency slots instead of readConcurrency), so
	// parallel × (1+readN) could exceed the budget while real in-flight
	// requests were well below it. Billing rule: one slot per in-flight HTTP
	// request. When slots are scarce the chunk layer queues (Acquire) instead
	// of failing.

	// maxPart + single-chunk fast path (upstream download() maxPart==1).
	maxPart := 1
	if length > d.cfg.PartSize {
		maxPart = int((length + d.cfg.PartSize - 1) / d.cfg.PartSize)
	}
	conc := d.cfg.Concurrency
	if conc > maxPart {
		conc = maxPart
	}
	if maxPart == 1 {
		// fetchOnce → fetchChunkBuffer acquires/releases the request slot itself.
		return d.fetchOnce(ctx, start, length, 0, length)
	}

	wctx, wcancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	st := newStreamState(conc)

	var errOnce sync.Once
	fail := func(err error) {
		errOnce.Do(func() {
			_ = pw.CloseWithError(err)
			wcancel()
		})
	}

	type chunkJob struct {
		idx    int
		off, n int64
	}
	jobs := make([]chunkJob, 0, maxPart)
	idx := 0
	for off := int64(0); off < length; off += d.cfg.PartSize {
		n := d.cfg.PartSize
		if off+n > length {
			n = length - off
		}
		jobs = append(jobs, chunkJob{idx, off, n})
		idx++
	}

	type res struct {
		idx int
		buf Buffer
		n   int64
	}
	results := make(chan res, conc)

	jobCh := make(chan chunkJob, conc)
	var (
		workersWg    sync.WaitGroup
		feederDone   = make(chan struct{})
		resultsDone  = make(chan struct{})
		assembleDone = make(chan struct{})
		allDone      = make(chan struct{})
	)
	for i := 0; i < conc; i++ {
		workersWg.Add(1)
		go func() {
			defer workersWg.Done()
			for job := range jobCh {
				if wctx.Err() != nil {
					return
				}
				if !st.gate(wctx) {
					return
				}
				buf, err := d.cfg.Buffers.Get(job.n)
				if err != nil {
					st.ungate()
					fail(fmt.Errorf("分配分块缓冲失败: %w", err))
					return
				}
				ferr := d.fetchChunkBuffer(wctx, start+job.off, buf, job.idx, job.n, length, st)
				st.ungate()
				if ferr != nil {
					d.cfg.Buffers.Put(buf)
					fail(fmt.Errorf("下载分块 %d 失败: %w", job.idx, ferr))
					return
				}
				if d.cfg.OnBytes != nil {
					d.cfg.OnBytes(job.n)
				}
				select {
				case results <- res{job.idx, buf, job.n}:
				case <-wctx.Done():
					d.cfg.Buffers.Put(buf)
					return
				}
			}
		}()
	}
	go func() {
		defer close(feederDone)
		defer close(jobCh)
		for _, j := range jobs {
			select {
			case jobCh <- j:
			case <-wctx.Done():
				return
			}
		}
	}()
	go func() {
		workersWg.Wait()
		close(results)
		close(resultsDone)
	}()

	// Assembler: reorder out-of-order chunks, write in order, reuse buffers.
	go func() {
		defer close(assembleDone)
		pending := map[int]res{}
		next := 0
		// On every exit path return the buffers still owned here, so no buffer
		// outlives Close (the caller frees the mmap-backed store right after).
		defer func() {
			for _, rr := range pending {
				d.cfg.Buffers.Put(rr.buf)
			}
		}()
		for r := range results {
			pending[r.idx] = r
			for {
				rr, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				st.setReadingID(int64(next)) // readingID priority for retries
				if _, err := io.Copy(pw, io.NewSectionReader(rr.buf, 0, rr.n)); err != nil {
					d.cfg.Buffers.Put(rr.buf)
					wcancel()
					return
				}
				d.cfg.Buffers.Put(rr.buf) // block reuse (upstream finishBuf)
				next++
			}
		}
		if wctx.Err() != nil {
			_ = pw.CloseWithError(wctx.Err())
			return
		}
		_ = pw.Close()
	}()

	// Supervisor: closes allDone once EVERY goroutine above has exited. Close
	// waits on it before the caller frees the backing buffers — otherwise a
	// late write into an unmapped mmap block is a SIGSEGV (program restart).
	go func() {
		<-feederDone
		<-resultsDone
		<-assembleDone
		close(allDone)
	}()

	return &streamReader{ReadCloser: pr, cancel: wcancel, done: allDone}, nil
}

// fetchOnce fetches a single chunk (fast path) with retry and total-size check.
func (d *Downloader) fetchOnce(ctx context.Context, start, length int64, idx int, total int64) (io.ReadCloser, error) {
	buf, err := d.cfg.Buffers.Get(length)
	if err != nil {
		return nil, err
	}
	st := newStreamState(1)
	if err := d.fetchChunkBuffer(ctx, start, buf, idx, length, total, st); err != nil {
		d.cfg.Buffers.Put(buf)
		return nil, err
	}
	if d.cfg.OnBytes != nil {
		d.cfg.OnBytes(length)
	}
	return &bufferReadCloser{buf: buf, reader: buf.Reader(), store: d.cfg.Buffers}, nil
}

// fetchChunkBuffer downloads [absStart, absStart+n) into buf with the upstream
// three-state retry classification, 429 overload back-off, total-size check,
// and readingID priority (the reader's chunk retries immediately).
func (d *Downloader) fetchChunkBuffer(ctx context.Context, absStart int64, buf Buffer, idx int, n, total int64, st *streamState) error {
	var lastErr error
	for attempt := 0; attempt <= maxChunkRetries; attempt++ {
		if attempt > 0 {
			// errInfiniteRetry: the chunk the reader waits on retries without jitter.
			if !st.isReading(int64(idx)) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(d.jitter(attempt)):
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Slot wait: queue for a global connection slot instead of failing.
		// A slot shortage is a LOCAL capacity issue, not upstream overload —
		// it must not shrink this stream's concurrency or raise the global
		// back-off (that used to slow every file down). Real 429/5xx overload
		// is still classified below via d.classify.
		if err := d.cfg.Limiter.Acquire(ctx); err != nil {
			return err // ctx canceled (stop / stall guard)
		}
		rc, err := d.cfg.Fetch(ctx, absStart, n)
		if err != nil {
			d.cfg.Limiter.Release()
			if isPermanent(err) {
				return err
			}
			class := d.classify(err)
			if class == errCancelConcurrency {
				st.shrink()
			}
			d.noteOverload()
			lastErr = err
			continue
		}
		// checkTotalBytes: verify the server-declared total matches (first chunk).
		if idx == 0 {
			if rr, ok := rc.(uhttp.RangeReader); ok {
				if declared := rr.TotalBytes(); declared > 0 && declared != total {
					_ = rc.Close()
					d.cfg.Limiter.Release()
					return fmt.Errorf("总字节数不符: 声明 %d != 期望 %d", declared, total)
				}
			}
		}
		ow := io.NewOffsetWriter(buf, 0)
		cr := &countingReader{r: rc, touch: d.cfg.Touch}
		got, rerr := io.CopyBuffer(ow, cr, make([]byte, 32*1024))
		_ = rc.Close()
		d.cfg.Limiter.Release()
		if rerr == nil && got == n {
			d.noteSuccess()
			return nil
		}
		if rerr != nil && isPermanent(rerr) {
			return rerr
		}
		if class := d.classify(rerr); class == errCancelConcurrency {
			st.shrink()
		}
		d.noteOverload()
		if rerr != nil {
			lastErr = rerr
		} else {
			lastErr = fmt.Errorf("分块短读: %d != %d", got, n)
		}
	}
	return fmt.Errorf("重试 %d 次后仍失败: %w", maxChunkRetries, lastErr)
}

// classify maps a transient error to the upstream retry state.
func (d *Downloader) classify(err error) error {
	if err == nil {
		return errNeedRetry
	}
	var se *uhttp.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case 429, 503, 502, 504, 500:
			return errCancelConcurrency // overload → reduce concurrency
		}
	}
	return errNeedRetry
}

// bufferReadCloser returns a buffer to its store on Close (single-chunk path).
type bufferReadCloser struct {
	buf    Buffer
	reader io.ReadSeeker
	store  BufferStore
}

func (b *bufferReadCloser) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *bufferReadCloser) Close() error {
	b.store.Put(b.buf)
	return nil
}

// streamReader wraps the pipe reader so Close cancels fetchers and waits for
// every internal goroutine to exit before returning. The caller frees the
// mmap-backed buffer store right after Close, so a late write into an unmapped
// block must be impossible (that race was the "program restart" SIGSEGV).
type streamReader struct {
	io.ReadCloser
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (s *streamReader) Close() error {
	s.cancel()
	err := s.ReadCloser.Close() // unblock the assembler's pipe writes
	if s.done != nil {
		<-s.done // wait for feeder/workers/closer/assembler to all exit
	}
	return err
}
