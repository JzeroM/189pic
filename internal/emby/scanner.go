package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

type ScanStatus struct {
	Running       bool   `json:"running"`
	Paused        bool   `json:"paused"`
	StartedAt     int64  `json:"startedAt"`
	FinishedAt    int64  `json:"finishedAt"`
	LastScanAt    int64  `json:"lastScanAt"`
	NextScanAt    int64  `json:"nextScanAt"`
	DirsScanned   int    `json:"dirsScanned"`
	Requests      int    `json:"requests"`
	NewResources  int    `json:"newResources"`
	Updated       int    `json:"updated"`
	Missing       int    `json:"missing"`
	Invalid       int    `json:"invalid"`
	Errors        int    `json:"errors"`
	LimitHit      bool   `json:"limitHit"`
	PausedByLimit bool   `json:"pausedByLimit"`
	RateLimited   bool   `json:"rateLimited"`
	LastError     string `json:"lastError,omitempty"`
	Phase         string `json:"phase,omitempty"`
}

type Scanner struct {
	st       *Store
	cloudFor func(accountID int64) (Cloud, error)

	mu     sync.Mutex
	status ScanStatus
	scanMu sync.Mutex
}

func NewScanner(st *Store, cloudFor func(int64) (Cloud, error)) *Scanner {
	return &Scanner{st: st, cloudFor: cloudFor}
}

func (s *Scanner) Status() ScanStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Scanner) SetPaused(paused bool) {
	s.mu.Lock()
	s.status.Paused = paused
	s.mu.Unlock()
}

func (s *Scanner) update(fn func(*ScanStatus)) {
	s.mu.Lock()
	fn(&s.status)
	s.mu.Unlock()
}

type scanBudget struct {
	cfg       Config
	start     time.Time
	requests  int
	lastReq   map[int64]time.Time
	limitHit  bool
	dirs      int
	onRequest func()
}

func (b *scanBudget) next(ctx context.Context, accountID int64) error {
	if b.requests >= b.cfg.MaxRequestsScan {
		b.limitHit = true
		return errScanBudget
	}
	if time.Since(b.start) >= time.Duration(b.cfg.MaxScanSeconds)*time.Second {
		b.limitHit = true
		return errScanBudget
	}
	interval := time.Duration(b.cfg.RequestIntervalMS) * time.Millisecond
	if last := b.lastReq[accountID]; !last.IsZero() {
		wait := interval - time.Since(last)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	b.lastReq[accountID] = time.Now()
	b.requests++
	if b.onRequest != nil {
		b.onRequest()
	}
	return nil
}

var (
	errScanBudget  = errors.New("scan budget reached")
	errRateLimited = errors.New("tianyi rate limited")
)

// isRateLimitErr reports whether an upstream error is a 429/rate-limit reply.
func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"429", "too many requests", "rate limit", "请求频繁", "请求过于频繁", "操作频繁", "系统繁忙",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func rateLimitBackoff(interval time.Duration) time.Duration {
	d := 15 * time.Minute
	if interval > d {
		d = interval
	}
	return d
}

func (r Resource) statusNeedsResync(dirID string) bool {
	if r.ParentDirID != dirID {
		return true
	}
	return r.Status == "cas_missing"
}

func rootRemotePrefix(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" || remote == "/" {
		return ""
	}
	return "/" + strings.Trim(remote, "/")
}

func cleanRel(parts ...string) string {
	joined := path.Join(parts...)
	joined = strings.Trim(joined, "/")
	if joined == "." {
		return ""
	}
	return joined
}

func excludedPath(rel, rules string) bool {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return false
	}
	for _, r := range strings.FieldsFunc(rules, func(c rune) bool { return c == '\n' || c == ',' || c == ';' }) {
		r = strings.Trim(strings.TrimSpace(r), "/")
		if r == "" {
			continue
		}
		if rel == r || strings.HasPrefix(rel, r+"/") {
			return true
		}
	}
	return false
}

// Scan performs one bounded incremental scan over all enabled roots.
func (s *Scanner) Scan(ctx context.Context) error {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	cfg := s.st.Config()
	baseURL, berr := NormalizeBaseURL(cfg.PlayBaseURL)
	if berr != nil {
		baseURL = strings.TrimRight(cfg.PlayBaseURL, "/")
	}
	start := time.Now()
	s.update(func(st *ScanStatus) {
		*st = ScanStatus{Running: true, Paused: st.Paused, StartedAt: start.Unix(), Phase: "scanning"}
	})
	var budget *scanBudget
	budget = &scanBudget{cfg: cfg, start: start, lastReq: map[int64]time.Time{}, onRequest: func() {
		s.update(func(st *ScanStatus) { st.Requests = budget.requests })
	}}
	var scanErr error
	rateLimited := false
	changed := 0
	defer func() {
		now := time.Now()
		interval := time.Duration(cfg.ScanIntervalMin) * time.Minute
		if interval <= 0 {
			interval = time.Hour
		}
		nextDelay := interval
		if budget.limitHit {
			// Resume the remaining budget slice shortly instead of waiting a full interval.
			nextDelay = time.Minute
		}
		if rateLimited {
			nextDelay = rateLimitBackoff(interval)
		}
		next := now.Add(nextDelay).Unix()
		s.update(func(st *ScanStatus) {
			st.Running = false
			st.FinishedAt = now.Unix()
			st.LastScanAt = now.Unix()
			st.NextScanAt = next
			st.LimitHit = budget.limitHit
			st.PausedByLimit = budget.limitHit
			st.RateLimited = rateLimited
			st.Phase = "idle"
			if scanErr != nil && st.LastError == "" {
				st.LastError = scanErr.Error()
			}
		})
		if changed > 0 && cfg.EmbyAutoRefresh && strings.TrimSpace(cfg.BackendURL) != "" && strings.TrimSpace(cfg.EmbyAPIKey) != "" {
			_ = refreshEmby(context.Background(), cfg)
		}
	}()

	roots, err := s.st.Roots()
	if err != nil {
		scanErr = err
		return err
	}
	for i := range roots {
		if ctx.Err() != nil {
			scanErr = ctx.Err()
			return scanErr
		}
		root := roots[i]
		if !root.Enabled {
			continue
		}
		c, cerr := s.cloudFor(root.AccountID)
		if cerr != nil {
			s.update(func(st *ScanStatus) { st.Errors++; st.LastError = cerr.Error() })
			continue
		}
		if changedRoot, err := s.scanRoot(ctx, cfg, baseURL, &root, c, budget); err != nil {
			if errors.Is(err, errRateLimited) {
				rateLimited = true
				break
			}
			if errors.Is(err, errScanBudget) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if errors.Is(err, errScanBudget) {
					budget.limitHit = true
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					scanErr = err
					return err
				}
				break
			}
			s.update(func(st *ScanStatus) { st.Errors++; st.LastError = err.Error() })
			continue
		} else {
			changed += changedRoot
		}
	}
	return nil
}

func (s *Scanner) scanRoot(ctx context.Context, cfg Config, baseURL string, root *Root, c Cloud, budget *scanBudget) (int, error) {
	interval := time.Duration(cfg.ScanIntervalMin) * time.Minute
	if interval <= 0 {
		interval = time.Hour
	}
	now := time.Now()
	dirs, err := s.st.Dirs(root.AccountID, root.ID)
	if err != nil {
		return 0, err
	}
	// Share pointers between byID and the scan queue so path updates detected
	// in a parent listing are immediately visible when the child is scanned.
	byID := map[string]*DirRecord{}
	var rootRec *DirRecord
	for i := range dirs {
		d := &dirs[i]
		byID[d.DirID] = d
		if d.Path == "" {
			rootRec = d
		}
	}
	if rootRec == nil {
		if err := budget.next(ctx, root.AccountID); err != nil {
			return 0, err
		}
		rootID, err := c.ResolveDir(ctx, root.RemotePath)
		if err != nil {
			if isRateLimitErr(err) {
				return 0, errRateLimited
			}
			return 0, fmt.Errorf("解析根目录失败 %s: %w", root.RemotePath, err)
		}
		rec := DirRecord{AccountID: root.AccountID, RootID: root.ID, DirID: rootID, Path: ""}
		if err := s.st.SaveDir(rec); err != nil {
			return 0, err
		}
		rootRec = &rec
		byID[rootID] = rootRec
	}
	// Queue every due directory (including the root, which is due initially
	// and whenever its own interval elapses). Hot directories (never scanned
	// or changed recently) are scanned before cold ones; within a group the
	// oldest scan goes first so budget-limited scans resume fairly.
	queue := []*DirRecord{}
	seenQueue := map[string]bool{}
	if rootRec.LastScanAt == 0 || rootRec.NextScanAt <= now.Unix() {
		queue = append(queue, rootRec)
		seenQueue[rootRec.DirID] = true
	}
	for i := range dirs {
		d := &dirs[i]
		if d.DirID == rootRec.DirID || d.Missing {
			continue
		}
		if excludedPath(d.Path, root.Exclude) {
			continue
		}
		if d.LastScanAt == 0 || d.NextScanAt <= now.Unix() {
			if !seenQueue[d.DirID] {
				queue = append(queue, d)
				seenQueue[d.DirID] = true
			}
		}
	}
	isHot := func(d *DirRecord) bool {
		if d.LastScanAt == 0 {
			return true
		}
		return d.LastChangedAt > 0 && now.Unix()-d.LastChangedAt < 24*3600
	}
	sort.SliceStable(queue, func(i, j int) bool {
		a, b := queue[i], queue[j]
		ha, hb := isHot(a), isHot(b)
		if ha != hb {
			return ha
		}
		if a.LastScanAt != b.LastScanAt {
			return a.LastScanAt < b.LastScanAt
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.DirID < b.DirID
	})
	localBase := strings.Trim(root.LocalSubdir, "/")
	if localBase == "" {
		localBase = path.Base(strings.Trim(root.RemotePath, "/"))
		if localBase == "." || localBase == "/" {
			localBase = fmt.Sprintf("root-%d", root.ID)
		}
	}
	changedCount := 0
	for qi := 0; qi < len(queue); qi++ {
		if ctx.Err() != nil {
			return changedCount, ctx.Err()
		}
		d := queue[qi]
		if d.Missing {
			continue
		}
		if budget.dirs >= cfg.MaxDirsPerScan {
			budget.limitHit = true
			break
		}
		if err := budget.next(ctx, root.AccountID); err != nil {
			if errors.Is(err, errScanBudget) {
				budget.limitHit = true
				break
			}
			return changedCount, err
		}
		entries, lerr := c.List(ctx, d.DirID)
		budget.dirs++
		s.update(func(st *ScanStatus) { st.DirsScanned = budget.dirs })
		scanNow := time.Now()
		if lerr != nil {
			if isRateLimitErr(lerr) {
				d.LastError = lerr.Error()
				d.NextScanAt = scanNow.Add(rateLimitBackoff(interval)).Unix()
				_ = s.st.SaveDir(*d)
				s.update(func(st *ScanStatus) { st.Errors++; st.LastError = lerr.Error() })
				return changedCount, errRateLimited
			}
			retry := interval
			if retry > 5*time.Minute {
				retry = 5 * time.Minute
			}
			d.LastError = lerr.Error()
			d.NextScanAt = scanNow.Add(retry).Unix()
			_ = s.st.SaveDir(*d)
			s.update(func(st *ScanStatus) { st.Errors++; st.LastError = lerr.Error() })
			continue
		}
		existingRes, _ := s.st.ResourcesUnderDir(root.AccountID, d.DirID)
		oldByCAS := map[string]Resource{}
		for _, r := range existingRes {
			oldByCAS[r.CASID] = r
		}
		seenCAS := map[string]bool{}
		seenChildDirs := map[string]bool{}
		dirChanged := false
		aborted := false
		rateLimited := false
		for _, en := range entries {
			if en.IsDir {
				rel := cleanRel(d.Path, en.Name)
				if excludedPath(rel, root.Exclude) {
					continue
				}
				seenChildDirs[en.ID] = true
				if existing := byID[en.ID]; existing != nil {
					pathChanged := existing.Path != rel || existing.RootID != root.ID || existing.ParentID != d.DirID
					if pathChanged {
						existing.Path = rel
						existing.RootID = root.ID
						existing.ParentID = d.DirID
						dirChanged = true
					}
					if existing.Missing {
						existing.Missing = false
						existing.LastError = ""
						existing.NextScanAt = 0
						pathChanged = true
						dirChanged = true
					}
					if pathChanged {
						_ = s.st.SaveDir(*existing)
					}
					if (pathChanged || existing.LastScanAt == 0) && !seenQueue[existing.DirID] {
						queue = append(queue, existing)
						seenQueue[existing.DirID] = true
					}
				} else {
					rec := &DirRecord{AccountID: root.AccountID, RootID: root.ID, DirID: en.ID, ParentID: d.DirID, Path: rel}
					if err := s.st.SaveDir(*rec); err != nil {
						continue
					}
					byID[en.ID] = rec
					queue = append(queue, rec)
					seenQueue[en.ID] = true
					dirChanged = true
				}
				continue
			}
			if !cas.IsName(en.Name) {
				continue
			}
			seenCAS[en.ID] = true
			relDir := d.Path
			casPath := path.Join(rootRemotePrefix(root.RemotePath), relDir, en.Name)
			if !strings.HasPrefix(casPath, "/") {
				casPath = "/" + casPath
			}
			old, hasOld := oldByCAS[en.ID]
			// Unchanged CAS metadata: reuse cached payload and ensure STRM exists.
			if hasOld && old.Status != "cas_deleted" && old.ModTime == en.ModTime.Unix() && old.CASName == en.Name && old.CASPath == casPath {
				if old.statusNeedsResync(d.DirID) {
					if old.Status == "cas_missing" {
						old.Status = "active"
					}
					old.ParentDirID = d.DirID
					old.LastSeenAt = scanNow.Unix()
					old.UpdatedAt = scanNow.Unix()
					_ = s.st.SaveResource(old)
					dirChanged = true
				}
				if old.Status != "invalid" && !old.STRMManualDeleted && old.Token != "" && baseURL != "" {
					full := filepath.Join(cfg.STRMDir, filepath.FromSlash(old.STRMPath))
					if _, statErr := os.Stat(full); statErr != nil {
						_ = writeSTRM(cfg.STRMDir, old.STRMPath, baseURL, old.Token)
					}
				}
				continue
			}
			if err := budget.next(ctx, root.AccountID); err != nil {
				if errors.Is(err, errScanBudget) {
					budget.limitHit = true
					aborted = true
					break
				}
				return changedCount, err
			}
			data, rerr := c.ReadFile(ctx, en.ID, 2<<20)
			if rerr != nil {
				s.update(func(st *ScanStatus) { st.Errors++; st.LastError = rerr.Error() })
				if isRateLimitErr(rerr) {
					d.LastError = rerr.Error()
					d.NextScanAt = scanNow.Add(rateLimitBackoff(interval)).Unix()
					_ = s.st.SaveDir(*d)
					rateLimited = true
					break
				}
				// Read failure is transient or unreachable: keep the old
				// snapshot untouched and do not mark anything missing.
				continue
			}
			info, derr := cas.Decode(data)
			var effective int64
			var source string
			if derr == nil {
				effective, source, derr = NormalizeCASInfo(info)
			}
			if derr != nil {
				token := newToken()
				strmPath := ""
				manualDeleted := false
				if hasOld {
					if old.Token != "" {
						token = old.Token
					}
					strmPath = old.STRMPath
					manualDeleted = old.STRMManualDeleted
				}
				rec := Resource{AccountID: root.AccountID, CASID: en.ID, RootID: root.ID, ParentDirID: d.DirID,
					CASPath: casPath, CASName: en.Name, TargetName: en.Name, Size: en.Size, ModTime: en.ModTime.Unix(),
					STRMPath: strmPath, Token: token, Status: "invalid", STRMManualDeleted: manualDeleted,
					LastSeenAt: scanNow.Unix(), UpdatedAt: scanNow.Unix()}
				_ = s.st.SaveResource(rec)
				delete(oldByCAS, en.ID)
				s.update(func(st *ScanStatus) { st.Invalid++; st.Errors++; st.LastError = derr.Error() })
				dirChanged = true
				continue
			}
			targetName := cas.DeriveRestoreName(en.Name, info.Name)
			token := newToken()
			if hasOld && old.Token != "" {
				token = old.Token
			}
			strmRel := safeRelPath(localBase, d.Path, STRMName(targetName))
			manualDeleted := hasOld && old.STRMManualDeleted && old.CASPath == casPath && old.CASName == en.Name && old.ModTime == en.ModTime.Unix()
			if !manualDeleted && baseURL != "" {
				if werr := writeSTRM(cfg.STRMDir, strmRel, baseURL, token); werr != nil {
					s.update(func(st *ScanStatus) { st.Errors++; st.LastError = werr.Error() })
				}
			}
			rec := Resource{
				AccountID: root.AccountID, CASID: en.ID, RootID: root.ID, ParentDirID: d.DirID,
				CASPath: casPath, CASName: en.Name, TargetName: targetName, Size: info.Size,
				MD5: info.MD5, SliceMD5: info.SliceMD5, SliceMD5s: info.SliceMD5s,
				SliceSize: info.SliceSize, EffectiveSlice: effective, SliceSource: source,
				ModTime: en.ModTime.Unix(), STRMPath: strmRel, Token: token, Status: "active",
				STRMManualDeleted: manualDeleted, LastSeenAt: scanNow.Unix(), UpdatedAt: scanNow.Unix(),
			}
			if !hasOld {
				s.update(func(st *ScanStatus) { st.NewResources++ })
			} else {
				s.update(func(st *ScanStatus) { st.Updated++ })
			}
			_ = s.st.SaveResource(rec)
			delete(oldByCAS, en.ID)
			dirChanged = true
		}
		if rateLimited {
			return changedCount, errRateLimited
		}
		if aborted {
			break
		}
		// Complete directory listing: mark previously seen CAS files absent as
		// cas_missing. Never delete CAS, STRM files or directories.
		for casID, old := range oldByCAS {
			if seenCAS[casID] {
				continue
			}
			if old.Status != "cas_missing" && old.Status != "cas_deleted" {
				old.Status = "cas_missing"
				old.UpdatedAt = scanNow.Unix()
				_ = s.st.SaveResource(old)
				s.update(func(st *ScanStatus) { st.Missing++ })
				changedCount++
			}
		}
		// Children previously known under this directory but absent from the
		// complete listing are marked unreachable (recursively) instead of being
		// deleted. Their resources become cas_missing; STRM files are retained.
		var markSubtree func(start *DirRecord)
		markSubtree = func(start *DirRecord) {
			stack := []*DirRecord{start}
			visited := map[string]bool{}
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if visited[cur.DirID] {
					continue
				}
				visited[cur.DirID] = true
				if !cur.Missing {
					cur.Missing = true
					cur.LastError = "目录不存在或不可达"
					cur.NextScanAt = scanNow.Add(interval).Unix()
					_ = s.st.SaveDir(*cur)
					changedCount++
				}
				if n, err := s.st.MarkResourcesUnderDirMissing(root.AccountID, cur.DirID); err == nil && n > 0 {
					s.update(func(st *ScanStatus) { st.Missing += int(n) })
					changedCount += int(n)
				}
				for id, child := range byID {
					if id != cur.DirID && child.ParentID == cur.DirID {
						stack = append(stack, child)
					}
				}
			}
		}
		for id, child := range byID {
			if id == d.DirID || child.ParentID != d.DirID {
				continue
			}
			if excludedPath(child.Path, root.Exclude) {
				continue
			}
			if seenChildDirs[id] {
				continue
			}
			markSubtree(child)
		}
		d.Generation++
		d.LastScanAt = scanNow.Unix()
		d.LastError = ""
		nextInterval := interval
		if dirChanged {
			d.LastChangedAt = scanNow.Unix()
			nextInterval = interval / 2
			if nextInterval < 5*time.Minute {
				nextInterval = 5 * time.Minute
			}
			changedCount++
		}
		d.NextScanAt = scanNow.Add(nextInterval).Unix()
		_ = s.st.SaveDir(*d)
	}
	if budget.limitHit {
		s.update(func(st *ScanStatus) { st.LimitHit = true; st.PausedByLimit = true })
	}
	return changedCount, nil
}

func writeSTRM(strmDir, rel, baseURL, token string) error {
	full, err := safeJoinUnder(strmDir, rel)
	if err != nil {
		return err
	}
	line := strings.TrimRight(baseURL, "/") + "/play/" + token + "\n"
	if old, err := os.ReadFile(full); err == nil && string(old) == line {
		return nil
	}
	return atomicWriteFile(full, []byte(line))
}

func refreshEmby(ctx context.Context, cfg Config) error {
	base := strings.TrimRight(strings.TrimSpace(cfg.BackendURL), "/")
	if base == "" || strings.TrimSpace(cfg.EmbyAPIKey) == "" {
		return nil
	}
	client := &http.Client{Timeout: 10 * time.Second}
	paths := []string{base + "/Library/Refresh", base + "/emby/Library/Refresh"}
	if strings.HasSuffix(base, "/emby") {
		paths = []string{base + "/Library/Refresh", strings.TrimSuffix(base, "/emby") + "/Library/Refresh"}
	}
	var lastErr error
	for _, u := range paths {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("X-Emby-Token", strings.TrimSpace(cfg.EmbyAPIKey))
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_ = res.Body.Close()
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("Emby 刷新失败: HTTP %d", res.StatusCode)
	}
	return lastErr
}

// ScanStatusJSON is used by the status API.
func (s *Scanner) StatusJSON() []byte {
	b, _ := json.Marshal(s.Status())
	return b
}
