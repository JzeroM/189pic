package syncer

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/quark"
)

// SpeedReport is the network baseline probe: raw throughput to quark (down)
// and tianyi (up), single connection vs parallel, so the user can tell
// whether the bottleneck is the code or the network path.
type SpeedReport struct {
	QuarkSingle  float64 `json:"quarkSingle"`  // bytes/sec
	QuarkMulti   float64 `json:"quarkMulti"`   // bytes/sec
	TianyiSingle float64 `json:"tianyiSingle"` // bytes/sec
	TianyiMulti  float64 `json:"tianyiMulti"`  // bytes/sec
	Bottleneck   string  `json:"bottleneck"`
	Note         string  `json:"note"`
}

const speedTestWindow = 8 * time.Second

// deadlineReader yields pseudo data until the deadline, then errors out.
type deadlineReader struct {
	ctx context.Context
	pos int64
}

func (d *deadlineReader) Read(p []byte) (int, error) {
	if d.ctx.Err() != nil {
		return 0, fmt.Errorf("测速时间窗结束")
	}
	for i := range p {
		p[i] = byte(d.pos + int64(i))
	}
	d.pos += int64(len(p))
	return len(p), nil
}

// countingReaderNet counts delivered bytes (independent of cloud189's).
type countingReaderNet struct {
	r     io.Reader
	count int64
}

func (c *countingReaderNet) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.count += int64(n)
	return n, err
}

// SpeedTest probes both cloud directions for ~speedTestWindow each.
func (e *Engine) SpeedTest(ctx context.Context) (*SpeedReport, error) {
	e.mu.Lock()
	q, c := e.quarkCli, e.c189
	e.mu.Unlock()
	rep := &SpeedReport{}
	if q == nil || len(q.Cookie()) == 0 {
		return nil, fmt.Errorf("未配置夸克 Cookie")
	}
	if c == nil || !c.LoggedIn() {
		return nil, fmt.Errorf("天翼账号未登录")
	}

	// ---- quark download probe ----
	f := e.findSpeedTestFile(ctx, q)
	if f == nil {
		rep.Note = "源目录无可测文件，跳过下载测速"
	} else {
		linkCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		link, headers, err := q.DownloadLink(linkCtx, f.FID)
		cancel()
		if err != nil {
			rep.Note = "获取下载地址失败: " + shortErr(err)
		} else {
			info := quark.DownloadInfo{URL: link, Header: headers}
			rep.QuarkSingle = e.probeDownload(ctx, q, info, 1, f.Size)
			rep.QuarkMulti = e.probeDownload(ctx, q, info, 4, f.Size)
		}
	}

	// ---- tianyi upload probe ----
	upCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	session, err := c.BeginUpload(upCtx, cloud189.RootID, "_q2t_speedtest.bin", 1<<30, 10*1024*1024)
	if err != nil {
		rep.Note += " 天翼测速初始化失败: " + shortErr(err)
	} else {
		rep.TianyiSingle = e.probeUpload(upCtx, session, 1)
		rep.TianyiMulti = e.probeUpload(upCtx, session, 4)
	}

	// ---- verdict ----
	switch {
	case rep.QuarkSingle == 0 && rep.TianyiSingle == 0:
		rep.Bottleneck = "无法测量"
	case rep.QuarkSingle > 0 && rep.TianyiSingle > 0 && rep.TianyiSingle < rep.QuarkSingle*0.7:
		rep.Bottleneck = "天翼上传侧"
	case rep.QuarkSingle > 0 && rep.TianyiSingle > 0 && rep.QuarkSingle < rep.TianyiSingle*0.7:
		rep.Bottleneck = "夸克下载侧"
	default:
		rep.Bottleneck = "两侧接近，瓶颈可能在本机带宽"
	}
	e.logs.Info(0, "网络测速：夸克单连 %s / %s 并发，天翼单连 %s / %s 并发 → 瓶颈：%s",
		humanSpeed(rep.QuarkSingle), humanSpeed(rep.QuarkMulti),
		humanSpeed(rep.TianyiSingle), humanSpeed(rep.TianyiMulti), rep.Bottleneck)
	return rep, nil
}

// findSpeedTestFile returns the largest file under the first enabled job's
// source root (the probe discards its bytes).
func (e *Engine) findSpeedTestFile(ctx context.Context, q *quark.Client) *quark.Entry {
	jobs, err := e.st.Jobs()
	if err != nil {
		return nil
	}
	for _, j := range jobs {
		if !j.Enabled {
			continue
		}
		fid, err := q.ResolvePath(ctx, j.SourcePath)
		if err != nil {
			continue
		}
		entries, err := q.List(ctx, fid)
		if err != nil {
			continue
		}
		var best *quark.Entry
		for i := range entries {
			en := entries[i]
			if en.IsDir || en.Size <= 0 {
				continue
			}
			if best == nil || en.Size > best.Size {
				best = &en
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// probeDownload measures download throughput with n parallel range streams
// inside the speed test window. Bytes are discarded.
func (e *Engine) probeDownload(ctx context.Context, q *quark.Client, info quark.DownloadInfo, n int, size int64) float64 {
	wCtx, cancel := context.WithTimeout(ctx, speedTestWindow)
	defer cancel()
	var mu sync.Mutex
	total := int64(0)
	var wg sync.WaitGroup
	chunk := size / int64(n)
	if chunk <= 0 {
		chunk = 1
	}
	start := time.Now()
	for i := 0; i < n; i++ {
		off := int64(i) * chunk
		end := off + chunk - 1
		if end >= size {
			end = size - 1
		}
		wg.Add(1)
		go func(off, end int64) {
			defer wg.Done()
			rc, err := q.OpenRange(wCtx, info, off, end)
			if err != nil {
				return
			}
			defer rc.Close()
			counter := &countingReaderNet{r: rc}
			buf := make([]byte, 256*1024)
			for {
				if _, err := counter.Read(buf); err != nil {
					break
				}
			}
			mu.Lock()
			total += counter.count
			mu.Unlock()
		}(off, end)
	}
	wg.Wait()
	dur := time.Since(start).Seconds()
	if dur <= 0 {
		return 0
	}
	return float64(total) / dur
}

// probeUpload measures upload throughput with n concurrent partial PUTs
// inside the speed test window. Nothing is committed; the session expires.
func (e *Engine) probeUpload(ctx context.Context, session *cloud189.UploadSession, n int) float64 {
	infos := make([]string, n)
	for i := range infos {
		infos[i] = fmt.Sprintf("%d-%s", i+1, "UVRFUkFUSU9O")
	}
	urls, err := session.FetchPartURLs(ctx, infos)
	if err != nil {
		return 0
	}
	wCtx, cancel := context.WithTimeout(ctx, speedTestWindow)
	defer cancel()
	var mu sync.Mutex
	total := int64(0)
	var wg sync.WaitGroup
	start := time.Now()
	for _, u := range urls {
		wg.Add(1)
		go func(pu cloud189.PartURL) {
			defer wg.Done()
			counter := &countingReaderNet{r: &deadlineReader{ctx: wCtx}}
			// Large declared length; the reader errors at the deadline and
			// the request aborts — perfect for a throughput probe.
			_ = session.SendPart(wCtx, pu, counter, 1<<30)
			mu.Lock()
			total += counter.count
			mu.Unlock()
		}(u)
	}
	wg.Wait()
	dur := time.Since(start).Seconds()
	if dur <= 0 {
		return 0
	}
	return float64(total) / dur
}
