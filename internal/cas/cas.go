// Package cas implements the .cas metadata file used by OpenList-CAS.
//
// A .cas file contains no file data. It stores the properties needed to
// restore the file through the cloud provider's rapid-upload (秒传) feature:
//
//	base64(JSON{"name","size","md5","sliceMd5","slice_size","create_time"})
//
// The slice_size field is an extension: the original OpenList-CAS payload
// only has five fields and always derives the slice size from the file size.
// For files above 999 * 10 MiB that derivation produced an invalid value
// (20 MiB), which the 189 upload endpoint rejects with InvalidPartSize.
// Storing the actual slice size makes the CAS self-describing and restorable
// no matter which tier was used.
package cas

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultSliceSize is the 189 rapid-upload slice size for small files.
	DefaultSliceSize int64 = 10 * 1024 * 1024
	// MaxPartsSmall is the number of slices the endpoint accepts with 10/20 MiB slices.
	MaxPartsSmall = 999
	// MaxPartsLarge is the number of slices accepted with >= 50 MiB slices.
	MaxPartsLarge = 1999
)

// Info is the in-memory form of a .cas payload.
type Info struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MD5      string `json:"md5"`
	SliceMD5 string `json:"sliceMd5"`
	// SliceSize is an extension over the legacy five-field payload.
	SliceSize int64 `json:"slice_size,omitempty"`
}

// Payload is the JSON structure stored inside a .cas file.
type Payload struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	MD5        string `json:"md5"`
	SliceMD5   string `json:"sliceMd5"`
	SliceSize  int64  `json:"slice_size,omitempty"`
	CreateTime string `json:"create_time"`
}

// FileName returns the .cas file name for a source file name.
func FileName(sourceName string) string { return sourceName + ".cas" }

// IsName reports whether name looks like a .cas metadata file.
func IsName(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".cas") }

// Encode serialises info as the base64 payload written to disk.
func Encode(info *Info) ([]byte, error) {
	if info == nil || info.Name == "" || info.MD5 == "" {
		return nil, fmt.Errorf("invalid cas info")
	}
	sliceMD5 := info.SliceMD5
	if sliceMD5 == "" {
		sliceMD5 = info.MD5
	}
	raw, err := json.Marshal(Payload{
		Name:       info.Name,
		Size:       info.Size,
		MD5:        info.MD5,
		SliceMD5:   sliceMD5,
		SliceSize:  info.SliceSize,
		CreateTime: strconv.FormatInt(time.Now().Unix(), 10),
	})
	if err != nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.EncodedLen(len(raw)))
	base64.StdEncoding.Encode(out, raw)
	return out, nil
}

// Decode parses a .cas payload. Both base64 and plain JSON are accepted.
func Decode(data []byte) (*Info, error) {
	data = bytes.TrimSpace(data)
	decoded, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		decoded = data
	}
	var p Payload
	if err := json.Unmarshal(decoded, &p); err != nil {
		return nil, fmt.Errorf("invalid cas payload: %w", err)
	}
	if p.Name == "" || p.Size < 0 || p.MD5 == "" {
		return nil, fmt.Errorf("invalid cas payload")
	}
	if p.SliceMD5 == "" {
		p.SliceMD5 = p.MD5
	}
	return &Info{
		Name:      p.Name,
		Size:      p.Size,
		MD5:       p.MD5,
		SliceMD5:  p.SliceMD5,
		SliceSize: p.SliceSize,
	}, nil
}

// SliceSize returns the upload slice size for a file of the given size.
//
// 189 only accepts a narrow set of slice sizes:
//   - 10 MiB slices for at most 999 parts (files up to ~9.76 GiB)
//   - >= 50 MiB slices for at most 1999 parts (larger files)
//
// The upstream OpenList driver used a 20 MiB tier for files just above
// 999*10 MiB, which the server rejects with "invalid part Size". It also
// never used the 50 MiB tier, so files larger than 999*20 MiB failed too.
func SliceSize(size int64) int64 {
	if size <= DefaultSliceSize*MaxPartsSmall {
		return DefaultSliceSize
	}
	multiplier := (size + int64(MaxPartsLarge)*DefaultSliceSize - 1) / (int64(MaxPartsLarge) * DefaultSliceSize)
	if multiplier < 5 {
		multiplier = 5
	}
	return multiplier * DefaultSliceSize
}

// ExpectedParts returns the number of slices for size/sliceSize.
func ExpectedParts(size, sliceSize int64) int {
	if size <= 0 {
		return 0
	}
	return int((size + sliceSize - 1) / sliceSize)
}

// Hasher computes the whole-file MD5 and the 189 slice MD5 in one pass.
//
// The slice digest is MD5 over the newline-joined upper-case MD5 of every
// slice, matching the 189 upload protocol. Files that fit in a single slice
// use the file digest as slice digest.
type Hasher struct {
	sliceSize        int64
	fileHash         hash.Hash
	sliceHash        hash.Hash
	written          int64
	currentSliceSize int64
	sliceMD5s        []string
	sliceB64s        []string
}

// NewHasher creates a Hasher. A non-positive sliceSize falls back to 10 MiB.
func NewHasher(sliceSize int64) *Hasher {
	if sliceSize <= 0 {
		sliceSize = DefaultSliceSize
	}
	return &Hasher{
		sliceSize: sliceSize,
		fileHash:  md5.New(),
		sliceHash: md5.New(),
	}
}

// Write implements io.Writer.
func (w *Hasher) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		remaining := w.sliceSize - w.currentSliceSize
		n := int64(len(p))
		if n > remaining {
			n = remaining
		}
		chunk := p[:n]
		if _, err := w.fileHash.Write(chunk); err != nil {
			return 0, err
		}
		if _, err := w.sliceHash.Write(chunk); err != nil {
			return 0, err
		}
		w.written += n
		w.currentSliceSize += n
		p = p[n:]
		if w.currentSliceSize == w.sliceSize {
			w.finishSlice()
		}
	}
	return total, nil
}

func (w *Hasher) finishSlice() {
	if w.currentSliceSize == 0 {
		return
	}
	sum := w.sliceHash.Sum(nil)
	w.sliceMD5s = append(w.sliceMD5s, strings.ToUpper(hex.EncodeToString(sum)))
	w.sliceB64s = append(w.sliceB64s, base64.StdEncoding.EncodeToString(sum))
	w.sliceHash.Reset()
	w.currentSliceSize = 0
}

// Sum returns the lower-case file MD5 and the 189 slice MD5.
func (w *Hasher) Sum() (fileMD5, sliceMD5 string, size int64) {
	if w.written > w.sliceSize && w.currentSliceSize > 0 {
		w.finishSlice()
	}
	fileMD5 = hex.EncodeToString(w.fileHash.Sum(nil))
	sliceMD5 = fileMD5
	if w.written > w.sliceSize {
		joined := strings.Join(w.sliceMD5s, "\n")
		sum := md5.Sum([]byte(joined))
		sliceMD5 = hex.EncodeToString(sum[:])
	}
	return fileMD5, sliceMD5, w.written
}

// SliceB64s returns the base64(raw md5) of every slice in order, as required
// by the 189 partInfo parameter. Only complete slices are included.
func (w *Hasher) SliceB64s() []string {
	out := make([]string, len(w.sliceB64s))
	copy(out, w.sliceB64s)
	return out
}

// DeriveRestoreName maps a .cas file name to the name of the restored file.
// The stored original name is only used for its extension.
func DeriveRestoreName(casName, originalName string) string {
	base := strings.TrimSuffix(casName, ".cas")
	ext := ""
	if i := strings.LastIndex(originalName, "."); i >= 0 {
		ext = originalName[i:]
	}
	if !strings.HasSuffix(strings.ToLower(base), strings.ToLower(ext)) && ext != "" {
		base += ext
	}
	return base
}
