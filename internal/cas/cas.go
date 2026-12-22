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
	// SliceSize and SliceMD5s are extensions over the legacy five-field
	// payload, keyed exactly like upstream OpenList's x-cas extension
	// ("slice_size" / "slice_md5s") so its DecodeCAS reads them.
	SliceSize int64    `json:"slice_size,omitempty"`
	SliceMD5s []string `json:"slice_md5s,omitempty"`
	// Wash marks a CAS whose entity/hashes were generated from a washed
	// (fingerprint-changed) stream. Optional; legacy tools ignore unknown
	// fields.
	Wash string `json:"wash,omitempty"`
}

// Payload is the JSON structure stored inside a .cas file.
//
// Layout follows upstream OpenList: the five legacy fields are always
// present (so any reference client can parse the file), and slice_size /
// slice_md5s / cloud are optional extensions.
type Payload struct {
	Name       string   `json:"name"`
	Size       int64    `json:"size"`
	MD5        string   `json:"md5"`
	SliceMD5   string   `json:"sliceMd5"`
	SliceMD5s  []string `json:"slice_md5s,omitempty"`
	SliceSize  int64    `json:"slice_size,omitempty"`
	Wash       string   `json:"wash,omitempty"`
	Cloud      string   `json:"cloud,omitempty"`
	CreateTime string   `json:"create_time"`
}

// FileName returns the .cas file name for a source file name.
func FileName(sourceName string) string { return sourceName + ".cas" }

// IsName reports whether name looks like a .cas metadata file.
func IsName(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".cas") }

// Cloud189 identifies the 天翼云(189) slice rule, matching upstream
// OpenList's "cloud" value.
const Cloud189 = "189"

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
		SliceMD5s:  info.SliceMD5s,
		SliceSize:  info.SliceSize,
		Wash:       info.Wash,
		Cloud:      Cloud189,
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
		SliceMD5s: p.SliceMD5s,
		Wash:      p.Wash,
	}, nil
}

// SliceSize returns the upload slice size for a file of the given size.
//
// This is a word-for-word port of upstream OpenList's pkg/torrent.CASSliceSize
// (which is in turn 189pc's partSize): the slice size is determined solely by
// the file size.
//
//	<= 999 x 10 MiB                -> 10 MiB
//	<= 999 x 20 MiB                -> 20 MiB
//	larger                         -> ceil(size / 1999 / 10 MiB) x 10 MiB,
//	                                  clamped to at least 5 x 10 MiB (50 MiB)
//
// The last tier is computed from the 1999-part ceiling rather than a fixed
// constant, so 50/60/70/80 MiB are outputs of the formula, not separate tiers.
// When the endpoint rejects a value, SliceSizeCandidates supplies the probe
// order (20 MiB first, then the formula value and larger multiples).
// Upload, rapid-upload and CAS generation must share this value or the slice
// digests will not match what the cloud stored.
func SliceSize(size int64) int64 {
	const mib = DefaultSliceSize
	if size > mib*2*MaxPartsSmall {
		multiplier := (size + int64(MaxPartsLarge)*mib - 1) / (int64(MaxPartsLarge) * mib)
		if multiplier < 5 {
			multiplier = 5
		}
		return multiplier * mib
	}
	if size > mib*MaxPartsSmall {
		return mib * 2 // 20 MiB
	}
	return mib
}

// SliceSizeCandidates lists the slice sizes worth trying for a file, in the
// order they should be probed.
//
// The 189 endpoint rejects some slice sizes with InvalidPartSize even when the
// part count looks legal (19.53 GiB with the formula's 50 MiB is a real
// example), and the reference implementation skips the 20 MiB tier entirely
// above 999x20 MiB. The ladder therefore starts at 20 MiB (which keeps that
// 19.53 GiB file at 1000 legal parts), then escalates through 10 MiB
// multiples. Every candidate must stay within the 1999-part ceiling; the
// formula value is included so behaviour still matches upstream when accepted.
func SliceSizeCandidates(size int64) []int64 {
	if size <= DefaultSliceSize*MaxPartsSmall {
		return []int64{DefaultSliceSize}
	}
	out := make([]int64, 0, 8)
	seen := map[int64]bool{}
	add := func(cand int64) {
		if cand <= 0 || seen[cand] {
			return
		}
		if (size+cand-1)/cand > MaxPartsLarge {
			return // would exceed the part ceiling
		}
		seen[cand] = true
		out = append(out, cand)
	}

	// 1) 20 MiB first: legal for anything up to 999x20 MiB and, unlike the
	//    upstream ladder, also reachable for slightly larger files.
	add(DefaultSliceSize * 2)
	// 2) The formula value (>= 50 MiB for the big tier).
	add(SliceSize(size))
	// 3) Escalation ladder of 10 MiB multiples.
	for _, mult := range []int64{5, 6, 7, 8, 10, 20, 40, 80, 160} {
		add(mult * DefaultSliceSize)
	}
	if len(out) == 0 {
		// Every candidate exceeded the ceiling; fall back to the formula value
		// so the caller still gets a usable (if doomed) size.
		out = append(out, SliceSize(size))
	}
	return out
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

// Hashes bundles every digest a CAS needs.
type Hashes struct {
	MD5       string   // whole-file MD5 (lower case)
	SliceMD5  string   // 189 slice digest (lower case)
	SliceMD5s []string // per-slice MD5s, upper case (upstream "slice_md5s")
	SliceB64s []string // base64(raw md5) per slice, for the 189 partInfo
}

// Hashes returns all digests computed so far.
func (w *Hasher) Hashes() *Hashes {
	md5Hex, sliceMD5, _ := w.Sum()
	return &Hashes{
		MD5:       md5Hex,
		SliceMD5:  sliceMD5,
		SliceMD5s: w.SliceMD5s(),
		SliceB64s: w.SliceB64s(),
	}
}

// finalize flushes a pending tail slice (multi-slice files only).
func (w *Hasher) finalize() {
	if w.written > w.sliceSize && w.currentSliceSize > 0 {
		w.finishSlice()
	}
}

// SliceMD5s returns the upper-case MD5 of every slice in order, the
// "slice_md5s" list of the upstream CAS payload. A file that fits in one
// slice has a single entry: its whole-file digest (the slice digest rule).
func (w *Hasher) SliceMD5s() []string {
	w.finalize()
	if len(w.sliceMD5s) == 0 && w.written > 0 {
		return []string{strings.ToUpper(hex.EncodeToString(w.fileHash.Sum(nil)))}
	}
	out := make([]string, len(w.sliceMD5s))
	copy(out, w.sliceMD5s)
	return out
}

// SliceB64s returns the base64(raw md5) of every slice in order, as required
// by the 189 partInfo parameter. Single-slice files return their whole-file
// digest (there is exactly one part, and its digest is the file digest).
func (w *Hasher) SliceB64s() []string {
	w.finalize()
	if len(w.sliceB64s) == 0 && w.written > 0 {
		return []string{base64.StdEncoding.EncodeToString(w.fileHash.Sum(nil))}
	}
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
