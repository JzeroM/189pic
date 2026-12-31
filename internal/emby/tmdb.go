package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/JzeroM/189pic/internal/meta"
)

var errTMDBNotConfigured = errors.New("未配置 TMDB API Key")

type tmdbRuntime struct {
	mu           sync.Mutex
	consecutive  int
	blockedUntil time.Time
	lastError    string
	authError    string
}

func (s *Service) tmdbClient() (*meta.TMDBClient, error) {
	cfg := s.st.Config()
	key := strings.TrimSpace(cfg.TMDBAPIKey)
	if key == "" {
		return nil, errTMDBNotConfigured
	}
	proxy := ""
	if cfg.Proxy.UseForTMDB {
		proxy = strings.TrimSpace(cfg.Proxy.URL)
	}
	c := meta.NewTMDBClient(key, proxy)
	c.SetLanguage(cfg.TMDBLanguage)
	apiBase := strings.TrimSpace(cfg.TMDBAPIBase)
	if apiBase == "" {
		apiBase = s.tmdbBase
	}
	if apiBase != "" {
		c.SetBase(apiBase)
	}
	imgBase := strings.TrimSpace(cfg.TMDBImageBase)
	if imgBase == "" {
		imgBase = s.tmdbImageBase
	}
	if imgBase != "" {
		c.SetImageBase(imgBase)
	}
	return c, nil
}

func tmdbErrorKind(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errTMDBNotConfigured) {
		return "config"
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "http 401") || strings.Contains(low, "http 403") || strings.Contains(low, "invalid api key"):
		return "auth"
	case strings.Contains(low, "http 429") || strings.Contains(low, "too many requests"):
		return "rate_limit"
	case strings.Contains(low, "http 404") || strings.Contains(low, "context canceled") || strings.Contains(low, "context deadline"):
		if strings.Contains(low, "http 404") {
			return "not_found"
		}
		return "transient"
	case strings.Contains(low, "timeout") || strings.Contains(low, "timed out") || strings.Contains(low, "eof") ||
		strings.Contains(low, "connection") || strings.Contains(low, "http 5") || strings.Contains(low, "temporarily"):
		return "transient"
	default:
		return "transient"
	}
}

func (s *Service) tmdbGate() error {
	s.tmdbRuntime.mu.Lock()
	defer s.tmdbRuntime.mu.Unlock()
	if s.tmdbRuntime.authError != "" {
		return fmt.Errorf("TMDB 认证失败，请检查 API Key: %s", s.tmdbRuntime.authError)
	}
	if time.Now().Before(s.tmdbRuntime.blockedUntil) {
		return fmt.Errorf("TMDB 暂时不可用，退避至 %s", s.tmdbRuntime.blockedUntil.Format("15:04:05"))
	}
	return nil
}

func (s *Service) tmdbRecordSuccess() {
	s.tmdbRuntime.mu.Lock()
	s.tmdbRuntime.consecutive = 0
	s.tmdbRuntime.blockedUntil = time.Time{}
	s.tmdbRuntime.lastError = ""
	s.tmdbRuntime.mu.Unlock()
}

func (s *Service) tmdbRecordError(err error) {
	if err == nil {
		return
	}
	kind := tmdbErrorKind(err)
	s.tmdbRuntime.mu.Lock()
	defer s.tmdbRuntime.mu.Unlock()
	s.tmdbRuntime.lastError = err.Error()
	switch kind {
	case "config":
		// Not really a circuit failure; reported per request.
	case "auth":
		s.tmdbRuntime.authError = err.Error()
	case "not_found":
		// Deterministic, does not trip the circuit breaker.
	default:
		s.tmdbRuntime.consecutive++
		if s.tmdbRuntime.consecutive >= 5 {
			delay := time.Duration(1<<minInt(s.tmdbRuntime.consecutive-5, 4)) * 30 * time.Second
			if delay > 10*time.Minute {
				delay = 10 * time.Minute
			}
			s.tmdbRuntime.blockedUntil = time.Now().Add(delay)
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *Service) tmdbCacheGet(key string, out any) bool {
	raw, ok := s.st.TMDBGet(key)
	if !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func (s *Service) tmdbCachePut(key string, v any, ttl time.Duration) {
	if b, err := json.Marshal(v); err == nil {
		s.st.TMDBPut(key, b, ttl)
	}
}

// TMDBSearch searches TMDB with persistent caching and circuit protection.
func (s *Service) TMDBSearch(ctx context.Context, query string, year int, mediaType string) ([]meta.SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("搜索关键词不能为空")
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType == "all" {
		mediaType = ""
	}
	key := fmt.Sprintf("search:%s:%d:%s:%s", mediaType, year, strings.ToLower(query), strings.ToLower(s.st.Config().TMDBLanguage))
	var cached []meta.SearchResult
	if s.tmdbCacheGet(key, &cached) {
		return cached, nil
	}
	if err := s.tmdbGate(); err != nil {
		return nil, err
	}
	client, err := s.tmdbClient()
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := client.SearchTyped(callCtx, query, year, mediaType)
	if err != nil {
		s.tmdbRecordError(err)
		return nil, err
	}
	s.tmdbRecordSuccess()
	if res == nil {
		res = []meta.SearchResult{}
	}
	ttl := 24 * time.Hour
	if len(res) == 0 {
		ttl = time.Hour
	}
	s.tmdbCachePut(key, res, ttl)
	return res, nil
}

// TMDBDetails fetches rich metadata for a TMDB movie/tv id with caching.
func (s *Service) TMDBDetails(ctx context.Context, mediaType string, id int) (meta.Details, error) {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	key := fmt.Sprintf("details:%s:%d:%s", mediaType, id, strings.ToLower(s.st.Config().TMDBLanguage))
	var cached meta.Details
	if s.tmdbCacheGet(key, &cached) {
		return cached, nil
	}
	if err := s.tmdbGate(); err != nil {
		return meta.Details{}, err
	}
	client, err := s.tmdbClient()
	if err != nil {
		return meta.Details{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	d, err := client.Details(callCtx, mediaType, id)
	if err != nil {
		s.tmdbRecordError(err)
		return meta.Details{}, err
	}
	s.tmdbRecordSuccess()
	s.tmdbCachePut(key, d, 7*24*time.Hour)
	return d, nil
}

// TMDBSeasons returns cached TV season metadata.
func (s *Service) TMDBSeasons(ctx context.Context, tvID int) ([]meta.SeasonInfo, error) {
	key := fmt.Sprintf("seasons:%d", tvID)
	var cached []meta.SeasonInfo
	if s.tmdbCacheGet(key, &cached) {
		return cached, nil
	}
	if err := s.tmdbGate(); err != nil {
		return nil, err
	}
	client, err := s.tmdbClient()
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	seasons, err := client.TVSeasons(callCtx, tvID)
	if err != nil {
		s.tmdbRecordError(err)
		return nil, err
	}
	s.tmdbRecordSuccess()
	if seasons == nil {
		seasons = []meta.SeasonInfo{}
	}
	s.tmdbCachePut(key, seasons, 7*24*time.Hour)
	return seasons, nil
}

// TMDBImage proxies a TMDB poster image.
func (s *Service) TMDBImage(ctx context.Context, size, path string) ([]byte, string, error) {
	if err := s.tmdbGate(); err != nil {
		return nil, "", err
	}
	client, err := s.tmdbClient()
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(size) == "" {
		size = "w342"
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	data, ctype, err := client.Image(callCtx, size, path)
	if err != nil {
		s.tmdbRecordError(err)
		return nil, "", err
	}
	return data, ctype, nil
}

// TestTMDB verifies the configured key.
func (s *Service) TestTMDB(ctx context.Context) error {
	client, err := s.tmdbClient()
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.Test(callCtx); err != nil {
		s.tmdbRecordError(err)
		return err
	}
	s.tmdbRuntime.mu.Lock()
	s.tmdbRuntime.authError = ""
	s.tmdbRuntime.blockedUntil = time.Time{}
	s.tmdbRuntime.consecutive = 0
	s.tmdbRuntime.lastError = ""
	s.tmdbRuntime.mu.Unlock()
	return nil
}

func (s *Service) tmdbStatusView() map[string]any {
	cfg := s.st.Config()
	s.tmdbRuntime.mu.Lock()
	defer s.tmdbRuntime.mu.Unlock()
	state := "ok"
	if strings.TrimSpace(cfg.TMDBAPIKey) == "" {
		state = "not_configured"
	} else if s.tmdbRuntime.authError != "" {
		state = "auth_error"
	} else if time.Now().Before(s.tmdbRuntime.blockedUntil) {
		state = "backoff"
	} else if s.tmdbRuntime.lastError != "" {
		state = "retrying"
	}
	return map[string]any{
		"configured": strings.TrimSpace(cfg.TMDBAPIKey) != "",
		"state":      state,
		"lastError":  s.tmdbRuntime.lastError,
		"authError":  s.tmdbRuntime.authError,
		"blockedUntil": func() int64 {
			if s.tmdbRuntime.blockedUntil.IsZero() {
				return 0
			}
			return s.tmdbRuntime.blockedUntil.Unix()
		}(),
		"consecutiveFailures": s.tmdbRuntime.consecutive,
	}
}
