package uhttp

import (
	"fmt"
	"net/http"
)

// Range is a byte range within a resource, mirroring upstream OpenList's
// pkg/http_range.Range. Length < 0 means "to the end".
type Range struct {
	Start  int64
	Length int64
}

// ContentRange renders the "bytes start-end/size" value for a response header.
func (r Range) ContentRange(size int64) string {
	if r.Length < 0 {
		return fmt.Sprintf("bytes %d-%d/%d", r.Start, size-1, size)
	}
	end := r.Start + r.Length - 1
	if size >= 0 && end >= size {
		end = size - 1
	}
	return fmt.Sprintf("bytes %d-%d/%d", r.Start, end, size)
}

// ApplyRangeToHttpHeader sets the Range request header (inclusive end).
func ApplyRangeToHttpHeader(r Range, h http.Header) http.Header {
	if h == nil {
		h = http.Header{}
	}
	if r.Length < 0 {
		h.Set("Range", fmt.Sprintf("bytes=%d-", r.Start))
	} else {
		h.Set("Range", fmt.Sprintf("bytes=%d-%d", r.Start, r.Start+r.Length-1))
	}
	return h
}

// ParseContentRangeStart extracts the start offset from a Content-Range
// response header ("bytes <start>-<end>/<size>"). ok is false when the header
// is missing or malformed.
func ParseContentRangeStart(h http.Header) (start int64, ok bool) {
	v := h.Get("Content-Range")
	if v == "" {
		return 0, false
	}
	var s, e, total int64
	var unit string
	if _, err := fmt.Sscanf(v, "%s %d-%d/%d", &unit, &s, &e, &total); err != nil {
		// try "bytes <start>-<end>/*"
		if _, err2 := fmt.Sscanf(v, "%s %d-%d/", &unit, &s, &e); err2 != nil {
			return 0, false
		}
	}
	return s, true
}

// checkContentRange verifies the response really covers the requested start
// offset (upstream net.checkContentRange). A misbehaving proxy/CDN can answer
// 206 with the wrong range; trusting it would silently corrupt the data.
func checkContentRange(h http.Header, wantStart int64) bool {
	start, ok := ParseContentRangeStart(h)
	if !ok {
		// No Content-Range: fall back to accepting (some servers omit it on a
		// plain 206); the caller separately handles the 200 (no-range) case.
		return true
	}
	return start == wantStart
}

// rangeHeaderStart parses the start out of a request's Range header (for tests).
func rangeHeaderStart(h http.Header) (int64, bool) {
	v := h.Get("Range")
	var s, e int64
	if n, _ := fmt.Sscanf(v, "bytes=%d-%d", &s, &e); n == 2 {
		return s, true
	}
	if n, _ := fmt.Sscanf(v, "bytes=%d-", &s); n == 1 {
		return s, true
	}
	return 0, false
}
