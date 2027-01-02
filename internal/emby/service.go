package emby

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type Service struct {
	st            *Store
	accounts      *AccountManager
	scanner       *Scanner
	playback      *PlaybackService
	proxy         *ClientProxy
	organizer     *Organizer
	cloudFor      func(accountID int64) (Cloud, error)
	tmdbBase      string
	tmdbImageBase string
	tmdbRuntime   tmdbRuntime
	adminPort     int
	clientPort    int

	scanTrigger chan struct{}
}

func NewService(st *Store, adminPort, clientPort int) (*Service, error) {
	return newService(st, adminPort, clientPort, nil)
}

func newService(st *Store, adminPort, clientPort int, cloudFor func(int64) (Cloud, error)) (*Service, error) {
	cfg := st.Config()
	changed := false
	if strings.TrimSpace(cfg.AdminPasswordHash) == "" {
		pw := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
		if pw == "" {
			pw = "admin"
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		cfg.AdminPasswordHash = string(hash)
		changed = true
	}
	if strings.TrimSpace(cfg.SessionSecret) == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		cfg.SessionSecret = hex.EncodeToString(b)
		changed = true
	}
	if strings.TrimSpace(cfg.PlayBaseURL) == "" {
		cfg.PlayBaseURL = "http://127.0.0.1:9999"
		changed = true
	}
	if changed {
		if err := st.SaveConfig(func(c *Config) { *c = cfg }); err != nil {
			return nil, err
		}
	}
	mgr := NewAccountManager(st)
	svc := &Service{
		st: st, accounts: mgr, adminPort: adminPort, clientPort: clientPort, scanTrigger: make(chan struct{}, 1),
	}
	if cloudFor == nil {
		cloudFor = mgr.Client
	}
	svc.cloudFor = cloudFor
	svc.scanner = NewScanner(st, cloudFor)
	svc.playback = NewPlaybackService(st, cloudFor)
	svc.proxy = NewClientProxy(st, svc.playback)
	svc.organizer = NewOrganizer(st, svc)
	svc.playback.organizer = svc.organizer
	return svc, nil
}

func (s *Service) Store() *Store               { return s.st }
func (s *Service) Accounts() *AccountManager   { return s.accounts }
func (s *Service) Scanner() *Scanner           { return s.scanner }
func (s *Service) Playback() *PlaybackService  { return s.playback }
func (s *Service) ClientHandler() http.Handler { return s.proxy }
func (s *Service) Organizer() *Organizer       { return s.organizer }

// SetTMDBBases overrides TMDB API/image hosts (tests).
func (s *Service) SetTMDBBases(apiBase, imageBase string) {
	s.tmdbBase = apiBase
	s.tmdbImageBase = imageBase
}

// RebuildSTRMs rewrites every generated STRM that can be rebuilt with the
// current configured base URL and STRM directory.
func (s *Service) RebuildSTRMs() int {
	n, _ := s.rebuildAllSTRM()
	return n
}

func (s *Service) StartOrganizer(ctx context.Context) {
	if s.organizer != nil {
		s.organizer.Start(ctx)
	}
}

func (s *Service) StartScheduler(ctx context.Context) {
	s.StartBackgroundOptimizations(ctx)
	go func() {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		resetTimer := func() {
			wait := 5 * time.Second
			st := s.scanner.Status()
			if st.Paused {
				wait = time.Minute
			} else if st.NextScanAt > 0 {
				if d := time.Until(time.Unix(st.NextScanAt, 0)); d > wait {
					wait = d
				}
			}
			timer.Reset(wait)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.scanTrigger:
				// Manual scan: mark all persisted directories due, then run one
				// bounded pass; leftovers remain due for the next pass.
				_ = s.st.ResetScanDue()
				s.runScan()
				resetTimer()
			case <-timer.C:
				if !s.scanner.Status().Paused {
					s.runScan()
				}
				resetTimer()
			}
		}
	}()
}

func (s *Service) runScan() {
	if s.scanner.Status().Running {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	_ = s.scanner.Scan(ctx)
}

func (s *Service) TriggerScanAsync() bool {
	if s.scanner.Status().Running {
		return false
	}
	select {
	case s.scanTrigger <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) ScanNow(ctx context.Context) error {
	_ = s.st.ResetScanDue()
	return s.scanner.Scan(ctx)
}

func (s *Service) ValidateBackendURL(raw string) (string, error) {
	u, err := NormalizeBackendURL(raw)
	if err != nil || u == "" {
		return u, err
	}
	parsed, _ := url.Parse(u)
	if parsed != nil {
		host := strings.ToLower(parsed.Hostname())
		port := parsed.Port()
		if port == "" {
			if parsed.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		if (s.clientPort > 0 && port == strconv.Itoa(s.clientPort)) || (s.adminPort > 0 && port == strconv.Itoa(s.adminPort)) {
			if host == "127.0.0.1" || host == "localhost" || host == "0.0.0.0" || host == "::1" || host == "" {
				return "", errors.New("Emby 后端地址不能指向 emby 模块自身端口，避免代理循环")
			}
			for _, ip := range LocalIPs() {
				if host == strings.ToLower(ip) {
					return "", errors.New("Emby 后端地址不能指向 emby 模块自身端口，避免代理循环")
				}
			}
		}
	}
	return u, nil
}

func LocalIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			s := ip.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}
