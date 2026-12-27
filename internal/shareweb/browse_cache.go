package shareweb

import (
	"context"
	"time"
)

type browseCacheEntry struct {
	data    []byte
	expires time.Time
}

type browseInflight struct {
	done chan struct{}
	data []byte
	err  error
}

// cachedBrowseJSON caches directory listings briefly and coalesces concurrent
// identical requests (singleflight) so opening/enlarging the picker doesn't
// repeatedly hammer Quark.
func (s *Server) cachedBrowseJSON(ctx context.Context, key string, ttl time.Duration, force bool, fn func(context.Context) ([]byte, error)) ([]byte, error) {
	now := time.Now()
	if !force {
		s.browseMu.Lock()
		if e, ok := s.browseCache[key]; ok && now.Before(e.expires) {
			data := e.data
			s.browseMu.Unlock()
			return data, nil
		}
		s.browseMu.Unlock()
	}
	s.browseMu.Lock()
	if s.browseCache == nil {
		s.browseCache = map[string]browseCacheEntry{}
	}
	if s.browseInflight == nil {
		s.browseInflight = map[string]*browseInflight{}
	}
	if call, ok := s.browseInflight[key]; ok {
		done := call.done
		s.browseMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
		s.browseMu.Lock()
		data, err := call.data, call.err
		s.browseMu.Unlock()
		return data, err
	}
	call := &browseInflight{done: make(chan struct{})}
	s.browseInflight[key] = call
	s.browseMu.Unlock()

	data, err := fn(ctx)

	s.browseMu.Lock()
	if err == nil {
		s.browseCache[key] = browseCacheEntry{data: data, expires: time.Now().Add(ttl)}
	}
	call.data, call.err = data, err
	delete(s.browseInflight, key)
	close(call.done)
	s.browseMu.Unlock()
	return data, err
}

func (s *Server) invalidateBrowseCache(prefix string) {
	s.browseMu.Lock()
	defer s.browseMu.Unlock()
	for k := range s.browseCache {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(s.browseCache, k)
		}
	}
}
