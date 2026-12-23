// Package wash implements in-stream fingerprint washing: while a file is
// streamed from the source to the cloud, a small deterministic trailer is
// appended so the uploaded bytes, whole-file MD5, slice digests and the final
// .cas all describe the washed file instead of the original one.
//
// The source bytes are passed through untouched; only the tail is appended.
// The trailer layout is:
//
//	[ Beijing wall-clock time "2006-01-02 15:04:05" (19 bytes) ]
//	[ deterministic pseudo-random filler derived from file identity + time ]
//
// The total trailer length is fixed and configured globally, so the final file
// size is known before the upload starts (required by the 189 multipart init).
package wash

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	// StampLayout is the ASCII timestamp written at the start of the tail.
	StampLayout = "2006-01-02 15:04:05"
	// MinTailBytes is the size of the timestamp itself.
	MinTailBytes int64 = 19
	// MaxTailBytes caps the configurable trailer length.
	MaxTailBytes int64 = 1 << 20
	// DefaultTailBytes is the default trailer length.
	DefaultTailBytes int64 = 4096
	// Tag marks a CAS payload as generated from a washed stream.
	Tag = "ts-append:v1"
)

// beijing is a fixed UTC+8 zone (China has no DST), avoiding any dependency on
// tzdata inside minimal containers.
var beijing = time.FixedZone("CST", 8*3600)

// FormatStamp renders t as Beijing wall-clock time "2006-01-02 15:04:05".
func FormatStamp(t time.Time) string {
	return t.In(beijing).Format(StampLayout)
}

// Plan is the deterministic wash plan for one file transfer attempt.
type Plan struct {
	SourceSize int64  // original source size
	FinalSize  int64  // SourceSize + len(Tail)
	Stamp      string // Beijing time written at the start of the tail
	Tail       []byte // exact trailer appended to the stream
}

// NewPlan builds the wash plan for a file. now is sampled once when the file
// starts processing and reused for all retries of this attempt. The output is
// deterministic for identical arguments.
func NewPlan(srcSize int64, name string, mtime int64, tailBytes int64, now time.Time) (*Plan, error) {
	if srcSize < 0 {
		return nil, fmt.Errorf("无效的源文件大小: %d", srcSize)
	}
	if tailBytes < MinTailBytes || tailBytes > MaxTailBytes {
		return nil, fmt.Errorf("洗码尾巴长度必须在 %d ~ %d 字节之间", MinTailBytes, MaxTailBytes)
	}
	stamp := FormatStamp(now)
	tail := make([]byte, tailBytes)
	copy(tail, stamp)
	seed := fmt.Sprintf("189pic-wash-v1|%s|%d|%d|%s", name, srcSize, mtime, stamp)
	fillDeterministic(tail[MinTailBytes:], seed)
	return &Plan{
		SourceSize: srcSize,
		FinalSize:  srcSize + tailBytes,
		Stamp:      stamp,
		Tail:       tail,
	}, nil
}

func fillDeterministic(dst []byte, seed string) {
	var ctr uint64
	for len(dst) > 0 {
		h := sha256.New()
		_, _ = h.Write([]byte(seed))
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], ctr)
		_, _ = h.Write(b[:])
		sum := h.Sum(nil)
		n := copy(dst, sum)
		dst = dst[n:]
		ctr++
	}
}

// Reader passes the source bytes through unchanged and then appends Tail. It
// verifies the source delivers exactly SourceSize bytes and supports arbitrary
// read buffer sizes.
type Reader struct {
	src     io.Reader
	plan    *Plan
	readSrc int64
	tailOff int
}

// NewReader wraps src with the wash plan.
func NewReader(src io.Reader, plan *Plan) *Reader {
	return &Reader{src: src, plan: plan}
}

// ResumeReader wraps src for a transfer resumed at washed-space offset
// （断点续传）：body bytes continue from that offset（body 与 washed 偏移在
// 尾段之前一一对应），the tail resumes at offset-SourceSize. offset must
// not exceed FinalSize and should land on a slice boundary.
func ResumeReader(src io.Reader, plan *Plan, offset int64) *Reader {
	r := NewReader(src, plan)
	r.readSrc = offset
	if r.readSrc > plan.SourceSize {
		r.readSrc = plan.SourceSize
	}
	tail := offset - r.readSrc
	if tail < 0 {
		tail = 0
	}
	if tail > int64(len(plan.Tail)) {
		tail = int64(len(plan.Tail))
	}
	r.tailOff = int(tail)
	return r
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.plan == nil {
		return 0, errors.New("wash: nil plan")
	}
	if r.readSrc < r.plan.SourceSize {
		remaining := r.plan.SourceSize - r.readSrc
		buf := p
		if int64(len(buf)) > remaining {
			buf = p[:int(remaining)]
		}
		n, err := r.src.Read(buf)
		r.readSrc += int64(n)
		if n > 0 {
			if errors.Is(err, io.EOF) && r.readSrc < r.plan.SourceSize {
				return n, io.ErrUnexpectedEOF
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return n, err
			}
			return n, nil
		}
		if errors.Is(err, io.EOF) {
			if r.readSrc < r.plan.SourceSize {
				return 0, io.ErrUnexpectedEOF
			}
			// Source complete; fall through to the tail.
		} else if err != nil {
			return 0, err
		} else {
			return 0, nil
		}
	}
	if r.tailOff >= len(r.plan.Tail) {
		return 0, io.EOF
	}
	n := copy(p, r.plan.Tail[r.tailOff:])
	r.tailOff += n
	return n, nil
}
