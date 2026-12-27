// Package syncer implements the Quark -> 189(CAS) transfer engine.
package syncer

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/robfig/cron/v3"
)

// ActiveRun is the live state of a running job.
type ActiveRun struct {
	RunID   int64
	JobID   int64
	JobName string
	Trigger string
	Started time.Time

	mu         sync.Mutex
	total      int
	ok         int
	skipped    int
	failed     int
	bytes      int64
	current    string
	progress   int
	cancel     context.CancelFunc
	done       bool
	phase      string
	eta        int64
	downSpeed  float64
	upSpeed    float64
	rapid      bool
	stalled    bool
	channel    string
	resumeOnly bool
	// files tracks every file of the current run (queued, running and
	// finished) keyed by path relative to the source root, plus display order.
	files       map[string]*FileProgress
	order       []string
	fileCancels map[string]context.CancelCauseFunc
	// resumeCh lets the web API hand a paused file back to the scheduler;
	// pausedFiles keeps the full sourceFile of every paused row so a resume
	// request can rebuild it exactly (FID, size, mtime).
	resumeCh    chan string
	pausedFiles map[string]sourceFile
	// retryCh / abandonCh let the workbench resolve failed files manually.
	retryCh   chan string
	abandonCh chan string
}

// FileProgress is the live progress of one file inside a running job.
type FileProgress struct {
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	Size      int64   `json:"size"`
	Progress  int     `json:"progress"`
	Phase     string  `json:"phase"`
	ETA       int64   `json:"eta"`
	Down      int64   `json:"down"`      // bytes downloaded
	Up        int64   `json:"up"`        // bytes uploaded
	DownSpeed float64 `json:"downSpeed"` // bytes/sec
	UpSpeed   float64 `json:"upSpeed"`   // bytes/sec
	Rapid     bool    `json:"rapid"`
	Status    string  `json:"status"` // queued / running / success / skipped / failed / canceled / resumable
	Detail    string  `json:"detail"`
	// UpdatedAt is the unix-ms time of the last write to this file (progress,
	// detail or phase). Snapshot uses it to flag a running file that has gone
	// quiet — the per-file counterpart of the job-level stall badge.
	UpdatedAt int64 `json:"updatedAt"`
	// Stalled is computed lazily in Snapshot (never stored): true when a
	// running file has had no update for stallHintTimeout.
	Stalled bool `json:"stalled"`
}

// Snapshot is a JSON friendly view of an ActiveRun.
type Snapshot struct {
	RunID     int64          `json:"runId"`
	JobID     int64          `json:"jobId"`
	JobName   string         `json:"jobName"`
	Trigger   string         `json:"trigger"`
	Started   int64          `json:"started"`
	Total     int            `json:"total"`
	OK        int            `json:"ok"`
	Skipped   int            `json:"skipped"`
	Failed    int            `json:"failed"`
	Bytes     int64          `json:"bytes"`
	Current   string         `json:"current"`
	Progress  int            `json:"progress"`
	Phase     string         `json:"phase"`
	ETA       int64          `json:"eta"`       // seconds, -1 when unknown
	DownSpeed float64        `json:"downSpeed"` // download bytes/sec
	UpSpeed   float64        `json:"upSpeed"`   // upload bytes/sec
	Rapid     bool           `json:"rapid"`     // current file hit 秒传
	Stalled   bool           `json:"stalled"`   // no bytes moved on either side recently
	Channel   string         `json:"channel"`   // active transfer channel, e.g. hybrid/read3
	Files     []FileProgress `json:"files"`     // live progress of every active file
	Running   int            `json:"running"`   // number of files streaming right now
}

// Engine owns the clients, scheduler and running jobs.
type Engine struct {
	st      *store.Store
	logs    *logx.Hub
	dataDir string

	mu             sync.Mutex
	quarkCli       *quark.Client
	c189           *cloud189.Client
	quarkAccounts  map[int64]*quark.Client
	tianyiAccounts map[int64]*cloud189.Client
	active         map[int64]*ActiveRun

	schedMu  sync.Mutex
	cron     *cron.Cron
	watchers map[int64]context.CancelFunc
	started  time.Time

	// cooldownUntil remembers files that failed recently so monitor mode
	// does not retry them every few seconds.
	cooldownMu    sync.Mutex
	cooldownUntil map[string]time.Time

	// watchErrMu throttles repeated monitor scan errors (same message for 5m).
	watchErrMu   sync.Mutex
	watchErrSeen map[int64]watchScanError
}

type watchScanError struct {
	msg string
	at  time.Time
}

// New creates an engine and initialises clients and the scheduler.
func New(st *store.Store, logs *logx.Hub) *Engine {
	dataDir := st.Dir()
	e := &Engine{
		st:             st,
		logs:           logs,
		dataDir:        dataDir,
		active:         map[int64]*ActiveRun{},
		quarkAccounts:  map[int64]*quark.Client{},
		tianyiAccounts: map[int64]*cloud189.Client{},
		watchers:       map[int64]context.CancelFunc{},
		cooldownUntil:  map[string]time.Time{},
		watchErrSeen:   map[int64]watchScanError{},
		started:        time.Now(),
	}
	cleanupSpill(spillDir(dataDir))               // 上次进程被硬杀（OOM/断电）可能留下孤儿 spill 文件
	cleanupSpill(os.TempDir())                    // 旧版本溢出到系统临时目录，一并清理
	cleanupCheckpoints(dataDir, checkpointMaxAge) // 断点检查点过期清理
	logMemHint(logs)                              // 小内存主机提示
	_ = st.EnsureDefaultAccounts()
	e.ReloadClients()
	_ = st.FailRunningRuns()
	e.ReloadScheduler()
	go e.keepAlive()
	return e
}

// ReloadClients rebuilds the API clients from stored settings.
func (e *Engine) ReloadClients() {
	cfg := e.st.Config()
	q := quark.New(quark.Options{
		Cookie: cfg.QuarkCookie,
		OnCookie: func(c string) {
			_ = e.st.SetQuarkCookie(c)
		},
	})
	c := cloud189.New(cloud189.Options{
		Username: cfg.TianyiUsername,
		Password: cfg.TianyiPassword,
		Token:    cfg.TianyiToken,
		OnToken: func(t cloud189.Token) {
			_ = e.st.SetTianyiToken(t)
		},
	})
	e.mu.Lock()
	e.quarkCli = q
	e.c189 = c
	e.quarkAccounts = map[int64]*quark.Client{}
	e.tianyiAccounts = map[int64]*cloud189.Client{}
	e.mu.Unlock()
	go e.initTianyiSession(c)
	go e.initTianyiAccounts()
}

func (e *Engine) initTianyiSession(c *cloud189.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if c.LoggedIn() {
		if err := c.Init(ctx); err != nil {
			e.logs.Warn(0, "天翼会话恢复失败: %v（可在设置中重新登录）", err)
		} else {
			e.logs.Info(0, "天翼会话已恢复")
		}
		return
	}
	cfg := e.st.Config()
	if cfg.TianyiUsername == "" || cfg.TianyiPassword == "" {
		return
	}
	if err := c.Login(ctx, ""); err != nil {
		e.logs.Warn(0, "天翼自动登录失败: %v（可在设置中登录）", err)
		return
	}
	e.logs.Info(0, "天翼账号已登录")
}

func (e *Engine) keepAlive() {
	ticker := time.NewTicker(3 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		e.mu.Lock()
		clients := make([]*cloud189.Client, 0, len(e.tianyiAccounts)+1)
		if e.c189 != nil {
			clients = append(clients, e.c189)
		}
		for _, c := range e.tianyiAccounts {
			if c != nil && c != e.c189 {
				clients = append(clients, c)
			}
		}
		e.mu.Unlock()
		for _, c := range clients {
			if c == nil || !c.LoggedIn() {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := c.KeepAlive(ctx)
			cancel()
			if err != nil {
				if cloud189.IsTransientError(err) {
					e.logs.Warn(0, "天翼会话保活暂时失败: %v", err)
					continue
				}
				rctx, rcancel := context.WithTimeout(context.Background(), 45*time.Second)
				rerr := c.RecoverSession(rctx)
				rcancel()
				if rerr != nil {
					e.logs.Warn(0, "天翼会话刷新恢复失败: %v", rerr)
				} else {
					e.logs.Info(0, "天翼会话已自动刷新恢复")
				}
			}
		}
	}
}

// Quark returns the current Quark client.
func (e *Engine) Quark() *quark.Client {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.quarkCli
}

// Tianyi returns the current 189 client.
func (e *Engine) Tianyi() *cloud189.Client {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.c189
}

// QuarkForAccount returns (and caches) the Quark client for one stored
// account. A missing account yields nil; callers report a clear error.
func (e *Engine) QuarkForAccount(id int64) *quark.Client {
	if id <= 0 {
		return nil
	}
	e.mu.Lock()
	if c := e.quarkAccounts[id]; c != nil {
		e.mu.Unlock()
		return c
	}
	e.mu.Unlock()
	a, err := e.st.CloudAccount(id)
	if err != nil || a.Provider != "quark" {
		return nil
	}
	q := quark.New(quark.Options{
		Cookie: a.Cookie,
		OnCookie: func(c string) {
			_ = e.st.SetCloudAccountQuarkCookie(id, c)
		},
	})
	e.mu.Lock()
	e.quarkAccounts[id] = q
	e.mu.Unlock()
	return q
}

// TianyiForAccount returns (and caches) the 189 client for one stored account.
func (e *Engine) TianyiForAccount(id int64) *cloud189.Client {
	if id <= 0 {
		return nil
	}
	e.mu.Lock()
	if c := e.tianyiAccounts[id]; c != nil {
		e.mu.Unlock()
		return c
	}
	e.mu.Unlock()
	a, err := e.st.CloudAccount(id)
	if err != nil || a.Provider != "tianyi" {
		return nil
	}
	c := cloud189.New(cloud189.Options{
		Username: a.Username,
		Password: a.Password,
		Token:    a.Token,
		OnToken: func(t cloud189.Token) {
			_ = e.st.SetCloudAccountTianyiToken(id, t)
			_ = e.st.UpdateCloudAccountState(id, "logged_in", "", 0)
		},
	})
	e.mu.Lock()
	e.tianyiAccounts[id] = c
	e.mu.Unlock()
	return c
}

// SetTianyiAccountClient installs a client created by an interactive login
// flow so the engine reuses its live session.
func (e *Engine) SetTianyiAccountClient(id int64, c *cloud189.Client) {
	if id <= 0 || c == nil {
		return
	}
	e.mu.Lock()
	if e.tianyiAccounts == nil {
		e.tianyiAccounts = map[int64]*cloud189.Client{}
	}
	e.tianyiAccounts[id] = c
	e.mu.Unlock()
}

// InvalidateAccountClients drops cached clients after account edits/deletes.
func (e *Engine) InvalidateAccountClients(id int64) {
	e.mu.Lock()
	delete(e.quarkAccounts, id)
	delete(e.tianyiAccounts, id)
	e.mu.Unlock()
}

func (e *Engine) initTianyiAccounts() {
	list, err := e.st.CloudAccounts("tianyi")
	if err != nil {
		return
	}
	for _, a := range list {
		if a.Token == nil {
			continue
		}
		c := e.TianyiForAccount(a.ID)
		if c == nil || !c.LoggedIn() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		err := c.Init(ctx)
		cancel()
		if err != nil {
			e.logs.Warn(0, "天翼账号「%s」会话恢复失败: %v", a.Name, err)
			_ = e.st.UpdateCloudAccountState(a.ID, "error", err.Error(), 0)
		} else {
			_ = e.st.UpdateCloudAccountState(a.ID, "logged_in", "", 0)
		}
	}
}

func (e *Engine) defaultCloudAccount(provider string) *store.CloudAccount {
	a, err := e.st.DefaultCloudAccount(provider)
	if err != nil {
		return nil
	}
	return a
}

// DefaultQuark returns the first managed Quark account client, or the legacy
// default client when no managed account exists (testing/old databases).
func (e *Engine) DefaultQuark() *quark.Client {
	if a := e.defaultCloudAccount("quark"); a != nil {
		if q := e.QuarkForAccount(a.ID); q != nil {
			return q
		}
	}
	return e.Quark()
}

// DefaultTianyi returns the first managed Tianyi account client, or the
// legacy default client when no managed account exists.
func (e *Engine) DefaultTianyi() *cloud189.Client {
	if a := e.defaultCloudAccount("tianyi"); a != nil {
		if c := e.TianyiForAccount(a.ID); c != nil {
			return c
		}
	}
	return e.Tianyi()
}

// QuarkForJob picks the job's bound Quark account, falling back to the first
// managed account then the legacy client when account id is zero.
func (e *Engine) QuarkForJob(job *store.Job) (*quark.Client, error) {
	if job != nil && job.QuarkAccountID > 0 {
		q := e.QuarkForAccount(job.QuarkAccountID)
		if q == nil {
			return nil, fmt.Errorf("任务绑定的夸克账号不存在或已删除")
		}
		return q, nil
	}
	q := e.DefaultQuark()
	if q == nil || strings.TrimSpace(q.Cookie()) == "" {
		return nil, fmt.Errorf("任务未绑定夸克账号，请在工作台账号管理中绑定后重试")
	}
	return q, nil
}

// TianyiForJob picks the job's bound Tianyi account, falling back to the
// first managed account then the legacy client when account id is zero.
func (e *Engine) TianyiForJob(job *store.Job) (*cloud189.Client, error) {
	if job != nil && job.TianyiAccountID > 0 {
		c := e.TianyiForAccount(job.TianyiAccountID)
		if c == nil {
			return nil, fmt.Errorf("任务绑定的天翼账号不存在或已删除")
		}
		return c, nil
	}
	c := e.DefaultTianyi()
	if c == nil {
		return nil, fmt.Errorf("任务未绑定天翼账号，请在工作台账号管理中绑定后重试")
	}
	return c, nil
}

// CheckDirsForJob validates source/target directories using the job's bound
// accounts (0 falls back to the default clients).
func (e *Engine) CheckDirsForJob(ctx context.Context, srcPath, dstPath string, quarkAccountID, tianyiAccountID int64) error {
	q, _ := e.QuarkForJob(&store.Job{QuarkAccountID: quarkAccountID})
	if q != nil && strings.TrimSpace(q.Cookie()) != "" {
		if _, err := q.ResolvePath(ctx, srcPath); err != nil {
			return fmt.Errorf("夸克源目录不存在（需先创建）: %w", err)
		}
	}
	c, _ := e.TianyiForJob(&store.Job{TianyiAccountID: tianyiAccountID})
	if c != nil && c.LoggedIn() {
		if _, err := c.ResolveDir(ctx, dstPath); err != nil {
			return fmt.Errorf("天翼目标目录不可用（需先创建）: %w", err)
		}
	}
	return nil
}

// Started reports the process start time.
func (e *Engine) Started() time.Time { return e.started }

// Active returns a snapshot of all running jobs.
func (e *Engine) Active() []Snapshot {
	e.mu.Lock()
	runs := make([]*ActiveRun, 0, len(e.active))
	for _, r := range e.active {
		runs = append(runs, r)
	}
	e.mu.Unlock()
	out := make([]Snapshot, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Snapshot())
	}
	return out
}

// IsRunning reports whether a job is running.
func (e *Engine) IsRunning(jobID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.active[jobID]
	return ok
}

// Start launches a job. trigger is "manual", "cron" or "startup"; resumeOnly
// limits the run to unfinished (partial) downloads and does not reschedule.
func (e *Engine) Start(jobID int64, trigger string, resumeOnly bool) (int64, error) {
	job, err := e.st.Job(jobID)
	if err != nil {
		return 0, fmt.Errorf("任务不存在")
	}
	e.mu.Lock()
	if _, ok := e.active[jobID]; ok {
		e.mu.Unlock()
		return 0, fmt.Errorf("任务正在运行")
	}
	runID, err := e.st.CreateRun(jobID, trigger)
	if err != nil {
		e.mu.Unlock()
		return 0, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	ar := &ActiveRun{
		RunID:      runID,
		JobID:      jobID,
		JobName:    job.Name,
		Trigger:    trigger,
		Started:    time.Now(),
		cancel:     cancel,
		resumeOnly: resumeOnly,
		files:      map[string]*FileProgress{},
	}
	e.active[jobID] = ar
	e.mu.Unlock()

	if resumeOnly {
		e.logs.Info(runID, "开始任务「%s」（续传未完成文件）", job.Name)
	} else {
		e.logs.Info(runID, "开始任务「%s」（%s）", job.Name, triggerText(trigger))
	}
	go e.execute(ctx, ar, job)
	return runID, nil
}

// StartResume is the web "续传" entry point: it continues a stopped run from
// its checkpoints as a NEW run record, and clears the pause so automatic
// triggers resume (the user just asked for the job to run again).
func (e *Engine) StartResume(jobID int64) (int64, error) {
	job, err := e.st.Job(jobID)
	if err != nil {
		return 0, fmt.Errorf("任务不存在")
	}
	if job.Paused {
		job.Paused = false
		if _, err := e.st.SaveJob(job); err != nil {
			return 0, err
		}
		e.ReloadScheduler()
	}
	return e.Start(jobID, "resume", true)
}

// StartRun is the web entry point: a full streaming scan that clears a pause
// and restores the schedule.
func (e *Engine) StartRun(jobID int64, _ string) (int64, error) {
	job, err := e.st.Job(jobID)
	if err != nil {
		return 0, fmt.Errorf("任务不存在")
	}
	if job.Paused {
		job.Paused = false
		if _, err := e.st.SaveJob(job); err != nil {
			return 0, err
		}
		e.logs.Info(0, "任务「%s」已恢复调度", job.Name)
		e.ReloadScheduler()
	}
	return e.Start(jobID, "manual", false)
}

// Stop cancels the running job and pauses its schedule: interval, watch and
// cron triggers stay off until the user runs the job again.
func (e *Engine) Stop(jobID int64) error {
	e.mu.Lock()
	ar := e.active[jobID]
	e.mu.Unlock()
	if ar == nil {
		return fmt.Errorf("任务未在运行")
	}
	if job, err := e.st.Job(jobID); err == nil && !job.Paused {
		job.Paused = true
		if _, err := e.st.SaveJob(job); err == nil {
			e.logs.Info(0, "任务「%s」已停止并暂停调度，自动触发已关闭", job.Name)
		}
	}
	ar.cancel()
	e.ReloadScheduler()
	return nil
}

// CheckDirs verifies the job's source and target directories already exist.
// Empty directories are valid. It only validates what is configured: without
// a quark cookie or a tianyi session the check is skipped so jobs can be
// prepared before accounts are set up.
func (e *Engine) CheckDirs(ctx context.Context, srcPath, dstPath string) error {
	return e.CheckDirsForJob(ctx, srcPath, dstPath, 0, 0)
}

// SimulateRunning marks a job as running without doing any work and returns a
// release function. It exists so web handlers can be tested deterministically
// against the "running" state; never used outside tests.
func (e *Engine) SimulateRunning(jobID int64) func() {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, cancel := context.WithCancel(context.Background())
	ar := &ActiveRun{JobID: jobID, JobName: "test", Started: time.Now(), cancel: cancel}
	e.active[jobID] = ar
	return func() {
		e.mu.Lock()
		delete(e.active, jobID)
		e.mu.Unlock()
		cancel()
	}
}

// isPaused reports whether a job's automatic triggers are paused.
func (e *Engine) isPaused(jobID int64) bool {
	job, err := e.st.Job(jobID)
	return err == nil && job.Paused
}

func triggerText(t string) string {
	switch t {
	case "manual":
		return "手动"
	case "cron":
		return "定时"
	case "startup":
		return "启动"
	case "interval":
		return "间隔"
	case "watch":
		return "监控"
	case "resume":
		return "续传"
	case "fresh":
		return "从头开始"
	}
	return t
}

// jobCronExpr resolves the cron expression for a transfer job. A job's own
// cron expression always takes precedence over the global cron setting.
func jobCronExpr(job store.Job, globalCron string) string {
	if expr := strings.TrimSpace(job.Cron); expr != "" {
		return expr
	}
	return strings.TrimSpace(globalCron)
}

// ReloadScheduler rebuilds the schedules from stored jobs.
//
// Trigger modes:
//   - "cron":     standard cron expression (job cron > global cron fallback);
//   - "global":   use the global cron setting;
//   - "interval": run every IntervalMinutes; IntervalMinutes == 0 watches the
//     source directory continuously (rerun as soon as the previous run ends).
func (e *Engine) ReloadScheduler() {
	jobs, err := e.st.Jobs()
	if err != nil {
		e.logs.Error(0, "读取任务失败: %v", err)
		return
	}
	globalCron := strings.TrimSpace(e.st.Config().GlobalCron)
	parser := cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	c := cron.New(cron.WithParser(parser), cron.WithLocation(time.Local))

	// Stop previous interval watchers.
	e.schedMu.Lock()
	if e.watchers == nil {
		e.watchers = map[int64]context.CancelFunc{}
	}
	for id, cancel := range e.watchers {
		cancel()
		delete(e.watchers, id)
	}
	e.schedMu.Unlock()

	for _, j := range jobs {
		if !j.Enabled || j.Paused {
			continue
		}
		jobID := j.ID
		name := j.Name
		switch j.TriggerMode {
		case "interval":
			ctx, cancel := context.WithCancel(context.Background())
			e.schedMu.Lock()
			e.watchers[jobID] = cancel
			e.schedMu.Unlock()
			if j.IntervalMinutes == 0 {
				idleGap := 10 * time.Second
				go runMonitorLoop(ctx, idleGap,
					func() bool { return e.IsRunning(jobID) },
					func() bool {
						if e.isPaused(jobID) {
							return false
						}
						return e.watchHasWork(jobID, name)
					},
					func() {
						if e.isPaused(jobID) {
							return
						}
						if _, err := e.Start(jobID, "watch", false); err != nil {
							e.logs.Warn(0, "任务「%s」未启动: %v", name, err)
						}
					})
				e.logs.Info(0, "任务「%s」已进入持续监控模式（仅在发现新资源时运行）", name)
				continue
			}
			interval := time.Duration(j.IntervalMinutes) * time.Minute
			go runWatchLoop(ctx, interval, time.Second,
				func() bool { return e.IsRunning(jobID) },
				func() {
					if e.isPaused(jobID) {
						return
					}
					if _, err := e.Start(jobID, "interval", false); err != nil {
						e.logs.Warn(0, "任务「%s」未启动: %v", name, err)
					}
				})
			e.logs.Info(0, "任务「%s」将每 %d 分钟同步一次", name, j.IntervalMinutes)
		case "global":
			if globalCron == "" {
				e.logs.Warn(0, "任务「%s」跟随全局 cron 但尚未配置，跳过调度", name)
				continue
			}
			if _, err := c.AddFunc(globalCron, func() {
				if e.isPaused(jobID) {
					return
				}
				if _, err := e.Start(jobID, "cron", false); err != nil {
					e.logs.Warn(0, "定时任务「%s」未启动: %v", name, err)
				}
			}); err != nil {
				e.logs.Warn(0, "任务「%s」的定时表达式无效: %v", name, err)
			}
		default:
			expr := jobCronExpr(j, globalCron)
			if expr == "" {
				continue
			}
			if _, err := c.AddFunc(expr, func() {
				if e.isPaused(jobID) {
					return
				}
				if _, err := e.Start(jobID, "cron", false); err != nil {
					e.logs.Warn(0, "定时任务「%s」未启动: %v", name, err)
				}
			}); err != nil {
				e.logs.Warn(0, "任务「%s」的定时表达式无效: %v", name, err)
			}
		}
	}
	e.schedMu.Lock()
	old := e.cron
	e.cron = c
	e.schedMu.Unlock()
	if old != nil {
		old.Stop()
	}
	c.Start()
}

// runMonitorLoop drives continuous-monitor jobs (interval == 0). It performs a
// lightweight hasWork scan every idleGap and only starts a real run when there
// are actually new/changed eligible files, so idle jobs do not create endless
// empty runs.
func runMonitorLoop(ctx context.Context, idleGap time.Duration, busy func() bool, hasWork func() bool, run func()) {
	if idleGap <= 0 {
		idleGap = 10 * time.Second
	}
	waitIdle := func() bool {
		for busy() {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(2 * time.Second):
			}
		}
		return true
	}
	for {
		if ctx.Err() != nil {
			return
		}
		if !waitIdle() {
			return
		}
		if hasWork() && ctx.Err() == nil {
			if !busy() {
				run()
			}
			if !waitIdle() {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(idleGap):
		}
	}
}

// watchHasWork scans the job source without creating a run and reports
// whether any eligible file still needs processing.
func (e *Engine) watchHasWork(jobID int64, name string) bool {
	job, err := e.st.Job(jobID)
	if err != nil || job == nil {
		return false
	}
	has, err := e.checkWatchWork(job)
	if err != nil {
		e.logWatchScanError(jobID, name, err)
		return false
	}
	e.watchErrMu.Lock()
	delete(e.watchErrSeen, jobID)
	e.watchErrMu.Unlock()
	return has
}

func (e *Engine) checkWatchWork(job *store.Job) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	q, err := e.QuarkForJob(job)
	if err != nil {
		return false, err
	}
	if q == nil || !strings.Contains(q.Cookie(), "=") {
		return false, fmt.Errorf("未配置夸克 Cookie")
	}
	rootFID, err := q.ResolvePath(ctx, job.SourcePath)
	if err != nil {
		return false, fmt.Errorf("夸克源目录不存在: %w", err)
	}
	files, err := e.scan(ctx, q, rootFID, job)
	if err != nil {
		return false, fmt.Errorf("扫描夸克目录失败: %w", err)
	}
	if ignored, ierr := e.st.IgnoredFiles(job.ID); ierr == nil && len(ignored) > 0 {
		files, _ = filterIgnoredFiles(files, ignored)
	}
	// Externally gated follow tasks also treat an existing same-series episode
	// CAS as done during the read-only monitor scan, so a new quality variant
	// does not spawn a run that would be skipped immediately.
	var casState *runState
	if job.ExternalGate && job.SkipExistingCAS {
		if c, cerr := e.TianyiForJob(job); cerr == nil && c != nil && c.LoggedIn() {
			if rootID, rerr := c.ResolveDir(ctx, job.TargetPath); rerr == nil {
				casState = &runState{
					engine: e, job: job, c: c,
					targetRootID: rootID,
					dirIDs:       map[string]string{"": rootID},
					casNames:     map[string]map[string]bool{},
					casEpisodes:  map[string]map[string]string{},
				}
			}
		}
	}
	for _, f := range files {
		if e.inCooldown(job.ID, f.entry.FID) {
			continue
		}
		casName := cas.FileName(f.entry.Name)
		targetPath := "/" + strings.TrimPrefix(path.Join(job.TargetPath, f.relDir, casName), "/")
		done, err := e.st.FindDone(job.ID, f.src, targetPath, f.entry.Size, f.entry.Modified.UnixMilli())
		if err != nil {
			return false, fmt.Errorf("读取同步记录失败: %w", err)
		}
		if done != nil {
			continue
		}
		if casState != nil {
			if dirID, derr := casState.resolveExistingDir(ctx, f.relDir); derr == nil {
				if lerr := casState.loadCASNames(ctx, dirID, f.relDir); lerr == nil {
					if _, _, ok := casState.findCASForFile(f.relDir, f.entry.Name, true); ok {
						continue
					}
				}
			}
		}
		return true, nil
	}
	return false, nil
}

func (e *Engine) logWatchScanError(jobID int64, name string, err error) {
	msg := err.Error()
	now := time.Now()
	e.watchErrMu.Lock()
	prev, ok := e.watchErrSeen[jobID]
	if ok && prev.msg == msg && now.Sub(prev.at) < 5*time.Minute {
		e.watchErrMu.Unlock()
		return
	}
	e.watchErrSeen[jobID] = watchScanError{msg: msg, at: now}
	e.watchErrMu.Unlock()
	e.logs.Warn(0, "监控任务「%s」扫描失败: %v", name, err)
}

// runWatchLoop drives fixed-interval jobs until ctx is cancelled: it fires on
// every tick, skipping ticks while busy.
func runWatchLoop(ctx context.Context, interval, idleGap time.Duration, busy func() bool, run func()) {
	_ = idleGap
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !busy() {
				run()
			}
		}
	}
}

// ValidateCron checks a cron expression.
func ValidateCron(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	parser := cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	_, err := parser.Parse(expr)
	return err
}

func (a *ActiveRun) Snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	files := make([]FileProgress, 0, len(a.order))
	running := 0
	nowMs := time.Now().UnixMilli()
	for _, rel := range a.order {
		fp := a.files[rel]
		if fp == nil {
			continue
		}
		c := *fp
		// Per-file stall hint: a running file with no recent update. Terminal
		// states are never flagged (they are finished, not wedged).
		c.Stalled = c.Status == "running" && c.UpdatedAt > 0 &&
			nowMs-c.UpdatedAt > stallHintTimeout.Milliseconds()
		files = append(files, c)
		if fp.Status == "running" {
			running++
		}
	}
	return Snapshot{
		RunID:     a.RunID,
		JobID:     a.JobID,
		JobName:   a.JobName,
		Trigger:   a.Trigger,
		Started:   a.Started.Unix(),
		Total:     a.total,
		OK:        a.ok,
		Skipped:   a.skipped,
		Failed:    a.failed,
		Bytes:     a.bytes,
		Current:   a.current,
		Progress:  a.progress,
		Phase:     a.phase,
		ETA:       a.eta,
		DownSpeed: a.downSpeed,
		UpSpeed:   a.upSpeed,
		Rapid:     a.rapid,
		Stalled:   a.stalled,
		Channel:   a.channel,
		Files:     files,
		Running:   running,
	}
}

// touchLocked refreshes one file's last-update stamp (callers hold a.mu).
func touchLocked(fp *FileProgress) { fp.UpdatedAt = time.Now().UnixMilli() }

// beginFile transitions a file into running (parallel-aware). Files queued by
// initFiles keep their position in the queue; direct calls in unit tests still
// register a new entry.
func (a *ActiveRun) beginFile(rel, name string, size int64) {
	a.mu.Lock()
	if a.files == nil {
		a.files = map[string]*FileProgress{}
	}
	if _, ok := a.files[rel]; !ok {
		a.order = append(a.order, rel)
	}
	a.files[rel] = &FileProgress{
		Name: name, Path: rel, Size: size, Status: "running", Phase: "stream", ETA: -1,
	}
	touchLocked(a.files[rel])
	if a.current == "" {
		a.current = name
	}
	a.phase = "stream"
	a.aggregateLocked()
	a.mu.Unlock()
}

// pauseFile marks a manually stopped file as paused in place: it keeps its
// row (and its position) in the running tab, keeps the progress it reached,
// and its only action becomes "续传". accepted is how many parts the 189
// session already holds (0 when resuming is not possible).
func (a *ActiveRun) pauseFile(rel string, f sourceFile, accepted int64) {
	a.mu.Lock()
	if a.pausedFiles == nil {
		a.pausedFiles = map[string]sourceFile{}
	}
	a.pausedFiles[rel] = f
	if fp := a.files[rel]; fp != nil {
		fp.Status = "paused"
		fp.Phase = "paused"
		fp.DownSpeed, fp.UpSpeed = 0, 0
		fp.ETA = -1
		fp.Stalled = false
		if accepted > 0 {
			fp.Detail = fmt.Sprintf("已停止（已接受 %d 片，点击续传）", accepted)
		} else {
			fp.Detail = "已停止（点击续传）"
		}
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// setResumeChan installs (or clears) the channel the scheduler reads resume
// requests from.
func (a *ActiveRun) setResumeChan(ch chan string) {
	a.mu.Lock()
	a.resumeCh = ch
	a.mu.Unlock()
}

// setFileActionChannels installs (or clears) channels for failed-file actions.
func (a *ActiveRun) setFileActionChannels(retryCh, abandonCh chan string) {
	a.mu.Lock()
	a.retryCh = retryCh
	a.abandonCh = abandonCh
	a.mu.Unlock()
}

// requestFileRetry hands a failed file back to the scheduler for a priority
// retry at the front of the waiting queue.
func (a *ActiveRun) requestFileRetry(rel string) bool {
	a.mu.Lock()
	fp := a.files[rel]
	ch := a.retryCh
	if fp == nil || fp.Status != "failed" || ch == nil {
		a.mu.Unlock()
		return false
	}
	prevDetail := fp.Detail
	fp.Detail = "正在重新排队（等待队列优先）…"
	touchLocked(fp)
	a.mu.Unlock()
	select {
	case ch <- rel:
		return true
	default:
		a.mu.Lock()
		if p := a.files[rel]; p != nil && p.Status == "failed" {
			p.Detail = prevDetail
		}
		a.mu.Unlock()
		return false
	}
}

// requestFileAbandon hands a failed file to the scheduler so it moves to the
// other/abandoned tab and is recorded as skipped for future runs.
func (a *ActiveRun) requestFileAbandon(rel string) bool {
	a.mu.Lock()
	fp := a.files[rel]
	ch := a.abandonCh
	if fp == nil || fp.Status != "failed" || ch == nil {
		a.mu.Unlock()
		return false
	}
	a.mu.Unlock()
	select {
	case ch <- rel:
		return true
	default:
		return false
	}
}

// markQueuedForRetry resets a failed row to queued before the scheduler
// starts it again.
func (a *ActiveRun) markQueuedForRetry(rel string) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Status = "queued"
		fp.Phase = "queued"
		fp.DownSpeed, fp.UpSpeed = 0, 0
		fp.ETA = -1
		fp.Stalled = false
		fp.Detail = "等待重试（队列优先）"
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// abandonFile marks a failed file as abandoned in the other tab and returns
// its original failure detail.
func (a *ActiveRun) abandonFile(rel string) string {
	a.mu.Lock()
	reason := ""
	if fp := a.files[rel]; fp != nil {
		reason = strings.TrimSpace(fp.Detail)
		fp.Status = "abandoned"
		fp.Phase = ""
		fp.DownSpeed, fp.UpSpeed = 0, 0
		fp.ETA = 0
		fp.Stalled = false
		if reason != "" {
			fp.Detail = "已放弃：" + reason
		} else {
			fp.Detail = "已放弃"
		}
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
	return reason
}

// removeFailedResult adjusts run counters when a failed file is retried or
// abandoned (optionally replacing the failure with a skipped count).
func (a *ActiveRun) removeFailedResult(addSkipped bool) {
	a.mu.Lock()
	if a.failed > 0 {
		a.failed--
	}
	if addSkipped {
		a.skipped++
	}
	a.mu.Unlock()
}

// requestFileResume hands a paused file back to the scheduler. It returns
// false when the file is not paused (or the task is not accepting resumes).
func (a *ActiveRun) requestFileResume(rel string) bool {
	a.mu.Lock()
	fp := a.files[rel]
	ch := a.resumeCh
	f, ok := a.pausedFiles[rel]
	if fp == nil || fp.Status != "paused" || ch == nil || !ok {
		a.mu.Unlock()
		return false
	}
	fp.Detail = "正在续传…"
	fp.Phase = "link"
	touchLocked(fp)
	delete(a.pausedFiles, rel)
	a.mu.Unlock()
	select {
	case ch <- rel:
		return true
	default:
		// Scheduler buffer full: put the row back so the user can click again.
		a.mu.Lock()
		if p := a.files[rel]; p != nil && p.Status == "paused" {
			p.Detail = "已停止（点击续传）"
			p.Phase = "paused"
		}
		a.pausedFiles[rel] = f
		a.mu.Unlock()
		return false
	}
}

// seedResumeProgress pre-fills a queued file's row with the progress already
// held by its checkpoint, so a resumed run does not show 0% for work that is
// already uploaded. accepted/sliceSize come straight from the checkpoint and
// the mapping mirrors updateFile's 1..95 streaming scale over the uploaded
// (washed) size.
func (a *ActiveRun) seedResumeProgress(rel string, accepted, sliceSize, finalSize int64) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		done := accepted * sliceSize
		if done > finalSize {
			done = finalSize
		}
		// updateFile uses `done*94/(2*Size)` where Size is the source size and
		// done is measured on the washed stream; here finalSize covers both.
		pct := 1
		if finalSize > 0 {
			pct = 1 + int(done*94/(2*finalSize))
		}
		if pct > 95 {
			pct = 95
		}
		if pct < 1 {
			pct = 1
		}
		fp.Progress = pct
		fp.Detail = fmt.Sprintf("等待续传（已接受 %d 片）", accepted)
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// clearPaused drops every paused-file record (the task is over).
func (a *ActiveRun) clearPaused() {
	a.mu.Lock()
	a.pausedFiles = nil
	a.mu.Unlock()
}

// cancelQueued marks every still-waiting file as canceled (task stopped).
func (a *ActiveRun) cancelQueued(detail string) {
	a.mu.Lock()
	for _, rel := range a.order {
		if fp := a.files[rel]; fp != nil && fp.Status == "queued" {
			fp.Status = "canceled"
			fp.Phase = ""
			fp.ETA = 0
			fp.Detail = detail
		}
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// setFileCancel stores the cancel function for a running file's attempt.
func (a *ActiveRun) setFileCancel(rel string, cancel context.CancelCauseFunc) {
	a.mu.Lock()
	if a.fileCancels == nil {
		a.fileCancels = map[string]context.CancelCauseFunc{}
	}
	a.fileCancels[rel] = cancel
	a.mu.Unlock()
}

// clearFileCancel drops the finished attempt's cancel function.
func (a *ActiveRun) clearFileCancel(rel string) {
	a.mu.Lock()
	delete(a.fileCancels, rel)
	a.mu.Unlock()
}

// requestFileStop cancels one running file's attempt with errFileStop. It
// returns false when the file is not currently running.
func (a *ActiveRun) requestFileStop(rel string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	fp := a.files[rel]
	cancel := a.fileCancels[rel]
	if fp == nil || fp.Status != "running" || cancel == nil {
		return false
	}
	fp.Detail = "正在停止…"
	cancel(errFileStop)
	return true
}

// updateFile writes one file's live numbers and recomputes the job aggregate.
func (a *ActiveRun) updateFile(rel string, down, up int64, downSpeed, upSpeed float64) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Down, fp.Up = down, up
		fp.DownSpeed, fp.UpSpeed = downSpeed, upSpeed
		if fp.Size > 0 {
			done := down
			if up > done {
				done = up
			}
			fp.Progress = 1 + int(done*94/(2*fp.Size))
			if fp.Progress > 95 {
				fp.Progress = 95
			}
		}
		fp.ETA = streamETA(fp.Size, down, up, downSpeed, upSpeed)
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// setFileSpeeds updates one file's live speeds without touching bytes.
func (a *ActiveRun) setFileSpeeds(rel string, downSpeed, upSpeed float64) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.DownSpeed, fp.UpSpeed = downSpeed, upSpeed
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// setFileDetail updates one file's descriptive line and phase.
func (a *ActiveRun) setFileDetail(rel, detail, phase string) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Detail = detail
		if phase != "" {
			fp.Phase = phase
		}
		touchLocked(fp)
	}
	a.mu.Unlock()
}

// setFileProgress sets one file's progress percentage.
func (a *ActiveRun) setFileProgress(rel string, p int) {
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Progress = p
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// finishFile marks a file's terminal status (keeps it visible in the list).
func (a *ActiveRun) finishFile(rel, status string) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Status = status
		if status == "success" || status == "skipped" {
			fp.Progress = 100
			fp.ETA = 0
		} else if status == "canceled" {
			fp.ETA = 0
			if fp.Detail == "" {
				fp.Detail = "已停止"
			}
		} else if status == "resumable" {
			fp.Phase = "resumable"
			fp.ETA = -1
			fp.Stalled = false
			if fp.Detail == "" {
				fp.Detail = "任务已停止（可续传）"
			}
		} else if status == "failed" && fp.Detail == "" {
			// Never leave a failed file without a reason: every failure path
			// writes one, but a missing reason is worse than an honest "unknown".
			fp.Detail = "失败（原因未记录）"
		}
		fp.DownSpeed, fp.UpSpeed = 0, 0
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// fileProgress returns one file's current progress percentage.
func (a *ActiveRun) fileProgress(rel string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if fp := a.files[rel]; fp != nil {
		return fp.Progress
	}
	return 0
}

// finishResumable marks a file that was in progress when the task stopped as
// resumable, preserving its progress and checkpoint detail.
func (a *ActiveRun) finishResumable(rel string, accepted int64) {
	a.mu.Lock()
	if fp := a.files[rel]; fp != nil {
		fp.Status = "resumable"
		fp.Phase = "resumable"
		fp.DownSpeed, fp.UpSpeed = 0, 0
		fp.ETA = -1
		fp.Stalled = false
		if accepted > 0 {
			fp.Detail = fmt.Sprintf("任务已停止（已接受 %d 片，可续传）", accepted)
		} else {
			fp.Detail = "任务已停止（可续传）"
		}
		touchLocked(fp)
	}
	a.aggregateLocked()
	a.mu.Unlock()
}

// aggregateLocked recomputes the job-wide progress/speeds/ETA from the files.
// Callers must hold a.mu.
func (a *ActiveRun) aggregateLocked() {
	if len(a.files) == 0 {
		return
	}
	var totalSize, totalDone, totalMoved int64
	var speedD, speedU float64
	running := 0
	var fastest string
	var fastestSpeed float64
	for _, rel := range a.order {
		fp := a.files[rel]
		if fp == nil {
			continue
		}
		totalSize += fp.Size
		done := fp.Down
		if fp.Up > done {
			done = fp.Up
		}
		moved := fp.Down + fp.Up
		if fp.Status == "success" || fp.Status == "skipped" {
			done = fp.Size
			moved = 2 * fp.Size
		}
		if fp.Size > 0 {
			if moved > 2*fp.Size {
				moved = 2 * fp.Size
			}
			if done > fp.Size {
				done = fp.Size
			}
		}
		totalMoved += moved
		totalDone += done
		if fp.Status == "running" {
			running++
			speedD += fp.DownSpeed
			speedU += fp.UpSpeed
			if sp := fp.DownSpeed + fp.UpSpeed; sp > fastestSpeed {
				fastestSpeed = sp
				fastest = fp.Name
			}
		}
	}
	if totalSize > 0 {
		p := 1 + int(totalMoved*94/(2*totalSize))
		if p > 95 {
			p = 95
		}
		a.progress = p
	}
	a.downSpeed, a.upSpeed = speedD, speedU
	switch {
	case running > 1:
		a.current = fmt.Sprintf("并行 %d 个文件（最快：%s）", running, fastest)
		a.phase = "stream"
	case running == 1 && fastest != "":
		a.current = fastest
	}
	if running > 0 {
		rem := totalSize - totalDone
		a.eta = etaSeconds(rem, speedD+speedU)
	}
}

// setChannel records which transfer channel is in use.
func (a *ActiveRun) setChannel(ch string) {
	a.mu.Lock()
	a.channel = ch
	a.mu.Unlock()
}

func cooldownKey(jobID int64, fid string) string {
	return fmt.Sprintf("%d|%s", jobID, fid)
}

// inCooldown reports whether a file failed recently and is cooling down.
func (e *Engine) inCooldown(jobID int64, fid string) bool {
	e.cooldownMu.Lock()
	defer e.cooldownMu.Unlock()
	until, ok := e.cooldownUntil[cooldownKey(jobID, fid)]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(e.cooldownUntil, cooldownKey(jobID, fid))
		return false
	}
	return true
}

// cooldownLeft returns the remaining cooldown time for a file.
func (e *Engine) cooldownLeft(jobID int64, fid string, d time.Duration) time.Duration {
	e.cooldownMu.Lock()
	defer e.cooldownMu.Unlock()
	if until, ok := e.cooldownUntil[cooldownKey(jobID, fid)]; ok {
		return time.Until(until)
	}
	return d
}

// markCooldown records that a file failed and must rest for d.
func (e *Engine) markCooldown(jobID int64, fid string, d time.Duration) {
	if d <= 0 {
		return
	}
	e.cooldownMu.Lock()
	defer e.cooldownMu.Unlock()
	e.cooldownUntil[cooldownKey(jobID, fid)] = time.Now().Add(d)
}

// clearCooldown removes a file's cooldown after a success.
func (e *Engine) clearCooldown(jobID int64, fid string) {
	e.cooldownMu.Lock()
	defer e.cooldownMu.Unlock()
	delete(e.cooldownUntil, cooldownKey(jobID, fid))
}

// setStalled marks whether the pipeline has gone quiet (both directions).
func (a *ActiveRun) setStalled(v bool) {
	a.mu.Lock()
	a.stalled = v
	a.mu.Unlock()
}

// setSpeed stores the current download/upload speeds in bytes/sec.
func (a *ActiveRun) setSpeed(down, up float64) {
	a.mu.Lock()
	a.downSpeed = down
	a.upSpeed = up
	a.mu.Unlock()
}

// setRapid marks whether the current file hit 秒传.
func (a *ActiveRun) setRapid(v bool) {
	a.mu.Lock()
	a.rapid = v
	a.mu.Unlock()
}

// setPhase labels the current stage (download / hash / upload / cas).
func (a *ActiveRun) setPhase(phase string) {
	a.mu.Lock()
	a.phase = phase
	a.mu.Unlock()
}

// setETA stores the estimated seconds remaining (-1 clears it).
func (a *ActiveRun) setETA(sec int64) {
	a.mu.Lock()
	a.eta = sec
	a.mu.Unlock()
}

// etaSeconds estimates the time left at the given speed.
func etaSeconds(remaining int64, speed float64) int64 {
	if remaining <= 0 {
		return 0
	}
	if speed < 1 {
		return -1
	}
	return int64(float64(remaining)/speed) + 1
}

func (a *ActiveRun) setTotal(n int) {
	a.mu.Lock()
	a.total = n
	a.mu.Unlock()
}

func (a *ActiveRun) setCurrent(name string) {
	a.mu.Lock()
	a.current = name
	a.progress = 0
	a.mu.Unlock()
}

// setCurrentDetail updates the descriptive line without resetting progress.
func (a *ActiveRun) setCurrentDetail(detail string) {
	a.mu.Lock()
	a.current = detail
	a.mu.Unlock()
}

func (a *ActiveRun) setProgress(p int) {
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	a.mu.Lock()
	a.progress = p
	a.mu.Unlock()
}

func (a *ActiveRun) addResult(status string, size int64) {
	a.mu.Lock()
	switch status {
	case "success":
		a.ok++
		a.bytes += size
	case "skipped":
		a.skipped++
	case "failed":
		a.failed++
	}
	a.mu.Unlock()
}
