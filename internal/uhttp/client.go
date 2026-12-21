package uhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrBlockedIP is returned for requests aimed at a cloud-metadata / link-local
// endpoint (upstream safeTransport SSRF guard).
var ErrBlockedIP = errors.New("拒绝访问云元数据/链路本地地址")

// StatusError is a non-success HTTP status from DoRange/DoFull, carrying the
// code so callers can classify retryable vs permanent failures.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("HTTP %d %.200s", e.Code, e.Body)
}

// IsBlockedIP reports whether ip is a cloud-metadata / link-local address we
// must never dial (169.254.0.0/16 covers 169.254.169.254).
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// link-local 169.254.0.0/16
		if ip4[0] == 169 && ip4[1] == 254 {
			return true
		}
		// "this host" 0.0.0.0
		if ip4[0] == 0 && ip4[1] == 0 && ip4[2] == 0 && ip4[3] == 0 {
			return true
		}
	}
	return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}

// dialContext resolves the address and rejects blocked IPs before dialing
// (upstream safeTransport, applied at dial time).
func dialContext(base *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, ipa := range ips {
			if IsBlockedIP(ipa.IP) {
				return nil, ErrBlockedIP
			}
		}
		return base.DialContext(ctx, network, addr)
	}
}

// NewTransport builds the shared HTTP transport.
//
// HTTP/2 is deliberately DISABLED (mirroring upstream net.NewHttpClient): with
// HTTP/2 every concurrent range GET multiplexes over one TCP connection, and a
// throttled CDN node stalls them all with "http2: timeout awaiting response
// headers". HTTP/1.1 gives each request its own connection — isolated and with
// more aggregate bandwidth.
func NewTransport(responseHeaderTimeout time.Duration) *http.Transport {
	base := &net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialContext(base),
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: 2 * time.Second,
	}
}

// NewClient wraps NewTransport in an *http.Client with no overall timeout
// (streaming bodies).
func NewClient(responseHeaderTimeout time.Duration) *http.Client {
	return &http.Client{Timeout: 0, Transport: NewTransport(responseHeaderTimeout)}
}

// SetProxy configures an explicit proxy (in addition to HTTP(S)_PROXY env).
func SetProxy(c *http.Client, proxyURL string) error {
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL == "" {
		return nil
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return fmt.Errorf("代理地址无效: %w", err)
	}
	if t, ok := c.Transport.(*http.Transport); ok {
		t.Proxy = http.ProxyURL(u)
	}
	return nil
}

// RangeReader is a range response body that also carries the server-declared
// total size (from Content-Range / Content-Length), used for upstream-style
// checkTotalBytes validation.
type RangeReader interface {
	io.ReadCloser
	TotalBytes() int64
}

type rangeBody struct {
	io.ReadCloser
	total int64
}

func (b *rangeBody) TotalBytes() int64 { return b.total }

// parseTotal extracts the declared total size from Content-Range ("bytes s-e/total")
// or Content-Length, matching upstream checkTotalBytes. Returns -1 when unknown.
func parseTotal(resp *http.Response) int64 {
	cr := resp.Header.Get("Content-Range")
	if cr != "" {
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			if total, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil {
				return total
			}
		}
	}
	if resp.ContentLength > 0 {
		// For a 206 chunk Content-Length is the chunk length, not the total —
		// do not treat it as the total. Only 200 (full body) is reliable here.
		if resp.StatusCode == http.StatusOK {
			return resp.ContentLength
		}
	}
	return -1
}

// DoRange issues a validated range GET for [start, start+length).
//
// It returns a reader positioned at `start` covering exactly `length` bytes.
// Robustness (upstream net.GetRangeReaderFromLink + GetRangedHttpReader):
//   - 206: verifies Content-Range start matches, returns the body;
//   - 200 (server ignored Range): skips to `start` then caps to `length`;
//   - anything else: error with the response snippet.
//
// This is the single low-level download primitive used by the Downloader and
// the quark client.
func DoRange(ctx context.Context, client *http.Client, rawURL string, header http.Header, start, length int64) (io.ReadCloser, error) {
	if length == 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if length < 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
	} else {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+length-1))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if !checkContentRange(resp.Header, start) {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("Range 响应起点不符（Content-Range != %d）", start)
		}
		return &rangeBody{ReadCloser: resp.Body, total: parseTotal(resp)}, nil
	case http.StatusOK:
		// Server ignored Range: skip to offset and cap the length.
		var rc io.ReadCloser
		if length < 0 {
			rc, err = GetRangedHttpReader(resp.Body, start, 1<<62)
		} else {
			rc, err = GetRangedHttpReader(resp.Body, start, length)
		}
		if err != nil {
			return nil, err
		}
		return &rangeBody{ReadCloser: rc, total: parseTotal(resp)}, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, &StatusError{Code: resp.StatusCode, Body: string(body)}
	}
}
