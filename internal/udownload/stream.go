package udownload

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Download returns a sequential reader over [start, start+length): the range is
// fetched in parallel PartSize chunks (out-of-order completion is fine) but
// emitted strictly in order — upstream net.Downloader → multiReadCloser
// semantics. Memory stays bounded (~Concurrency × PartSize) because the
// bounded results channel back-pressures the fetchers, so chunks are never
// buffered wholesale.
func (d *Downloader) Download(ctx context.Context, start, length int64) (io.ReadCloser, error) {
	if length <= 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	wctx, wcancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()

	type chunkJob struct {
		idx    int
		off, n int64
	}
	var jobs []chunkJob
	idx := 0
	for off := int64(0); off < length; off += d.cfg.PartSize {
		n := d.cfg.PartSize
		if off+n > length {
			n = length - off
		}
		jobs = append(jobs, chunkJob{idx, off, n})
		idx++
	}

	var errOnce sync.Once
	fail := func(err error) {
		errOnce.Do(func() {
			_ = pw.CloseWithError(err)
			wcancel()
		})
	}

	type res struct {
		idx  int
		data []byte
	}
	results := make(chan res, d.cfg.Concurrency)

	// Fetchers: pull chunk jobs, fetch each into a buffer with retry, push to
	// the bounded results channel (back-pressure keeps memory in check).
	jobCh := make(chan chunkJob)
	var fetchWg sync.WaitGroup
	workers := d.cfg.Concurrency
	if workers > len(jobs) {
		workers = len(jobs)
	}
	for i := 0; i < workers; i++ {
		fetchWg.Add(1)
		go func() {
			defer fetchWg.Done()
			for job := range jobCh {
				if wctx.Err() != nil {
					return
				}
				data := make([]byte, job.n)
				if err := d.fetchChunkBytes(wctx, start+job.off, data); err != nil {
					fail(fmt.Errorf("下载分块 %d 失败: %w", job.idx, err))
					return
				}
				if d.cfg.OnBytes != nil {
					d.cfg.OnBytes(job.n)
				}
				select {
				case results <- res{job.idx, data}:
				case <-wctx.Done():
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
	// Close results once every fetcher is done.
	go func() {
		fetchWg.Wait()
		close(results)
	}()

	// Assembler: reorder out-of-order chunks and write them to the pipe in
	// order (the sequential reader downstream never sees the shuffle).
	go func() {
		pending := map[int][]byte{}
		next := 0
		for r := range results {
			pending[r.idx] = r.data
			for {
				data, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				if _, err := pw.Write(data); err != nil {
					// Downstream reader closed / failed.
					wcancel()
					return
				}
				next++
			}
		}
		// results closed: all fetchers finished.
		if wctx.Err() != nil {
			_ = pw.CloseWithError(wctx.Err())
			return
		}
		_ = pw.Close()
	}()

	// Return a reader that releases the derived context on Close; read errors
	// surface the first fetch failure through the pipe.
	return &streamReader{ReadCloser: pr, cancel: wcancel}, nil
}

// streamReader wraps the pipe reader so Close also cancels the fetchers.
type streamReader struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (s *streamReader) Close() error {
	s.cancel()
	return s.ReadCloser.Close()
}

// fetchChunkBytes downloads [absStart, absStart+len(buf)) into buf with the
// upstream retry classification + jitter + overload back-off.
func (d *Downloader) fetchChunkBytes(ctx context.Context, absStart int64, buf []byte) error {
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
		rc, err := d.cfg.Fetch(ctx, absStart, int64(len(buf)))
		if err != nil {
			d.cfg.Limiter.Release()
			if isPermanent(err) {
				return err
			}
			d.noteOverload()
			lastErr = err
			continue
		}
		cr := &countingReader{r: rc, touch: d.cfg.Touch}
		_, rerr := io.ReadFull(cr, buf)
		_ = rc.Close()
		d.cfg.Limiter.Release()
		if rerr == nil {
			d.noteSuccess()
			return nil
		}
		if isPermanent(rerr) {
			return rerr
		}
		d.noteOverload()
		lastErr = rerr
	}
	return fmt.Errorf("重试 %d 次后仍失败: %w", maxChunkRetries, lastErr)
}
