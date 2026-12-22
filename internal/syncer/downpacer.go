package syncer

import (
	"os"
	"sync"

	"golang.org/x/time/rate"
)

// 上传是传输的关键路径：文件完成取决于上传，所以管道带宽应该优先给上传，
// 下载只需要领先上传。没有配速时，每个新文件会以全链路速度灌自己的预取
// 窗口（窗口 × 分片 ≈ 500 MiB），把出口带宽吃满数分钟，挤掉所有并行文件
// 的上传（v0.3.11 的「上传变慢」回归），并在小内存容器里把缓冲灌到内存
// 上限触发 OOM 硬杀（进程死亡 →「程序重启，运行中断」）。
//
// downPacer 是所有下载共享的进程级令牌桶。每个活跃传输上报自己的平滑上传
// 速率，桶的限速跟随聚合上传速率，让下载始终只领先一小步：
//
//	下载 ≤ 1.3 × Σ上传 + 1 MiB/s（上传爬坡期保底 4 MiB/s）
//
// 用户显式配置（网页设置 / Q2T_DOWN_LIMIT_KBPS）仍然获胜并保持旧的固定
// 限速语义；Q2T_DOWN_PACE=0 可整体关闭配速（回到 v0.3.11 的不限速行为）。
const (
	downPaceMultiplier = 1.3
	downPaceExtraBps   = float64(1 << 20) // 1 MiB/s：1.3 倍之上的余量
	downPaceFloorBps   = float64(4 << 20) // 4 MiB/s：上传爬坡期保底（v0.3.10 实测下载 4.3 MiB/s 时上传即可跑满 7.2）
	downPaceBurst      = 65536            // 64 KiB，与 newRateLimiter 的 burst 上限一致
)

// downPacer 持有共享下载令牌桶，以及由各传输上报的上传速率。
type downPacer struct {
	mu   sync.Mutex
	ups  map[int64]float64 // 传输句柄 → 平滑上传速率（bytes/s）
	next int64
	lim  *rate.Limiter
}

// globalDownPacer 是进程级共享下载桶，被所有未限速传输（跨任务、跨文件）
// 共享。
var globalDownPacer = &downPacer{
	ups: map[int64]float64{},
	lim: rate.NewLimiter(rate.Limit(downPaceFloorBps), downPaceBurst),
}

// downPaceHandle 是一个传输在配速器里的注册句柄。
type downPaceHandle struct {
	p  *downPacer
	id int64
}

// report 把该传输的平滑上传速率并入预算，重新计算全局下载限速。
func (h *downPaceHandle) report(upBps float64) {
	if h == nil {
		return
	}
	h.p.report(h.id, upBps)
}

// release 注销该传输，预算随之重算（不含它）。
func (h *downPaceHandle) release() {
	if h == nil {
		return
	}
	h.p.remove(h.id)
}

// attach 注册一个传输，返回共享令牌桶与其句柄。
func (p *downPacer) attach() (*rate.Limiter, *downPaceHandle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next++
	id := p.next
	p.ups[id] = 0
	return p.lim, &downPaceHandle{p: p, id: id}
}

func (p *downPacer) remove(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.ups, id)
	p.retargetLocked()
}

func (p *downPacer) report(id int64, upBps float64) {
	if upBps < 0 {
		upBps = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.ups[id]; !ok {
		return // 已注销，忽略
	}
	p.ups[id] = upBps
	p.retargetLocked()
}

// retargetLocked 依据聚合上传速率重算桶限速。调用方须持有 p.mu。
func (p *downPacer) retargetLocked() {
	var sum float64
	for _, v := range p.ups {
		sum += v
	}
	target := downPaceMultiplier*sum + downPaceExtraBps
	if target < downPaceFloorBps {
		target = downPaceFloorBps
	}
	p.lim.SetLimit(rate.Limit(target))
}

// downloadLimiterFor 解析一个传输的下载限速器。优先级：
//  1. 用户配置（网页 下行限速 / Q2T_DOWN_LIMIT_KBPS）：固定限速器，语义不变；
//  2. Q2T_DOWN_PACE=0：不限速（逃生开关）；
//  3. 其余情况：共享自适应配速器（秒传由调用方豁免——它不上传，没有可护
//     的上传带宽）。
func downloadLimiterFor(configuredKB int) (*rate.Limiter, *downPaceHandle) {
	if lim := newRateLimiter(configuredKB, "Q2T_DOWN_LIMIT_KBPS"); lim != nil {
		return lim, nil
	}
	if os.Getenv("Q2T_DOWN_PACE") == "0" {
		return nil, nil
	}
	return globalDownPacer.attach()
}
