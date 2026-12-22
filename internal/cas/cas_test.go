package cas

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestSliceSizeLadder(t *testing.T) {
	const mib = int64(1024 * 1024)
	cases := []struct {
		size int64
		want int64
		desc string
	}{
		{0, 10 * mib, "empty"},
		{280, 10 * mib, "tiny file"},
		{9 * mib, 10 * mib, "below one slice"},
		{999 * 10 * mib, 10 * mib, "exactly 999 parts at 10 MiB"},
		{999*10*mib + 1, 20 * mib, "one byte over 999 parts -> 20 MiB tier (upstream)"},
		{10478655095, 20 * mib, "9.759 GiB -> 20 MiB (upstream value)"},
		{999 * 20 * mib, 20 * mib, "exactly 999 parts at 20 MiB"},
		{999*20*mib + 1, 50 * mib, "one byte over 999 parts at 20 MiB -> 1999-part tier"},
		{20970205348, 50 * mib, "19.530 GiB -> 50 MiB (same as upstream)"},
		{1999 * 50 * mib, 50 * mib, "exactly 1999 parts at 50 MiB"},
		{1024 * 1024 * mib, 530 * mib, "1 TiB -> ceil(1TiB/1999/10MiB)=53 x 10 MiB"},
	}
	for _, c := range cases {
		got := SliceSize(c.size)
		if got != c.want {
			t.Errorf("%s: SliceSize(%d) = %d, want %d", c.desc, c.size, got, c.want)
		}
	}
	// The computed tier must always stay within the 1999-part ceiling and be a
	// multiple of the 10 MiB unit.
	for _, size := range []int64{
		100 * 1024 * mib, 200 * 1024 * mib, 1024 * 1024 * mib,
	} {
		slice := SliceSize(size)
		if parts := ExpectedParts(size, slice); parts > MaxPartsLarge {
			t.Errorf("size %d -> slice %d -> %d parts (>%d)", size, slice, parts, MaxPartsLarge)
		}
		if slice%DefaultSliceSize != 0 {
			t.Errorf("size %d: slice %d is not a multiple of 10 MiB", size, slice)
		}
	}
	// The 20 MiB tier boundary is 999*20 MiB, not 999*10 MiB.
	const at20 = int64(999) * 20 * mib
	if SliceSize(at20) != 20*mib || SliceSize(at20+1) != 50*mib {
		t.Fatal("20 MiB tier boundary is wrong")
	}
}

// naiveDigests is an independent port of the reference digest computation
// (189upload_1.py calc_all): per-slice MD5 (upper-case hex) over part_size
// chunks; sliceMd5 = the single slice's MD5 for one-slice files, else
// MD5("\n"-joined upper-case slice MD5s).
func naiveDigests(data []byte, sliceSize int64) (string, string) {
	fileSum := md5.Sum(data)
	fileMD5 := hex.EncodeToString(fileSum[:])
	if int64(len(data)) <= sliceSize {
		return fileMD5, fileMD5
	}
	var sliceHex []string
	for off := 0; off < len(data); off += int(sliceSize) {
		end := off + int(sliceSize)
		if end > len(data) {
			end = len(data)
		}
		sum := md5.Sum(data[off:end])
		sliceHex = append(sliceHex, strings.ToUpper(hex.EncodeToString(sum[:])))
	}
	joined := strings.Join(sliceHex, "\n")
	final := md5.Sum([]byte(joined))
	return fileMD5, hex.EncodeToString(final[:])
}

// referencePartSize is a direct port of the reference formula from
// 189upload_1.py (part_size), kept as an independent oracle for SliceSize.
func referencePartSize(size int64) int64 {
	const DEFAULT = int64(10 * 1024 * 1024)
	if size > DEFAULT*2*999 {
		mult := int64(math.Ceil(float64(size) / 1999 / float64(DEFAULT)))
		if mult < 5 {
			mult = 5
		}
		return mult * DEFAULT
	}
	if size > DEFAULT*999 {
		return DEFAULT * 2
	}
	return DEFAULT
}

// TestSliceSizeReferenceParity: SliceSize must equal the reference formula
// (189upload_1.py part_size) for every tier boundary and real-world size —
// the former probe ladder deviated here (20 MiB first) and produced
// non-canonical .cas payloads that fail rapid-upload restore.
func TestSliceSizeReferenceParity(t *testing.T) {
	const mib = int64(1024 * 1024)
	sizes := []int64{
		0, 1, 280,
		9 * mib,
		999*10*mib - 1, 999 * 10 * mib, 999*10*mib + 1,
		10478655095,
		999*20*mib - 1, 999 * 20 * mib, 999*20*mib + 1,
		20970205348,       // 19.53 GiB → 50 MiB (400 片), the real-world case
		1999 * 50 * mib,   // exactly 1999 parts at 50 MiB
		100 * 1024 * mib,  // 100 GiB → 60 MiB
		1024 * 1024 * mib, // 1 TiB → 530 MiB
		1<<40 + 12345,
	}
	for _, size := range sizes {
		want := referencePartSize(size)
		got := SliceSize(size)
		if got != want {
			t.Errorf("SliceSize(%d) = %d, reference part_size = %d", size, got, want)
		}
		if got%DefaultSliceSize != 0 {
			t.Errorf("SliceSize(%d) = %d is not a multiple of 10 MiB", size, got)
		}
		if parts := ExpectedParts(size, got); parts > MaxPartsLarge {
			t.Errorf("size %d -> slice %d -> %d parts (>%d)", size, got, parts, MaxPartsLarge)
		}
	}
	if got := SliceSize(20970205348); got != 50*mib {
		t.Fatalf("19.53 GiB slice = %d, want 50 MiB (reference formula)", got)
	}
}

func TestHasherMatchesProtocol(t *testing.T) {
	data := make([]byte, 0)
	for i := 0; i < 25*1024*1024+123; i++ {
		data = append(data, byte(i*31+7))
	}
	for _, sliceSize := range []int64{
		10 * 1024 * 1024,
		4 * 1024 * 1024,
		1024 * 1024,
	} {
		h := NewHasher(sliceSize)
		// Write in irregular chunks to exercise slice boundaries.
		for off := 0; off < len(data); {
			n := 777777
			if off+n > len(data) {
				n = len(data) - off
			}
			if _, err := h.Write(data[off : off+n]); err != nil {
				t.Fatal(err)
			}
			off += n
		}
		gotMD5, gotSlice, size := h.Sum()
		wantMD5, wantSlice := naiveDigests(data, sliceSize)
		if size != int64(len(data)) {
			t.Fatalf("size = %d, want %d", size, len(data))
		}
		if gotMD5 != wantMD5 {
			t.Errorf("file md5 = %s, want %s", gotMD5, wantMD5)
		}
		if gotSlice != wantSlice {
			t.Errorf("slice md5 = %s, want %s", gotSlice, wantSlice)
		}
		parts := ExpectedParts(int64(len(data)), sliceSize)
		if len(h.SliceB64s()) != parts {
			t.Errorf("slice b64 count = %d, want %d", len(h.SliceB64s()), parts)
		}
	}
}

func TestHasherSingleSliceUsesFileDigest(t *testing.T) {
	data := []byte("hello quark to tianyi cas")
	h := NewHasher(10 * 1024 * 1024)
	if _, err := h.Write(data); err != nil {
		t.Fatal(err)
	}
	fileMD5, sliceMD5, _ := h.Sum()
	want, _ := naiveDigests(data, 10*1024*1024)
	if fileMD5 != want || sliceMD5 != want {
		t.Fatalf("got %s/%s, want %s", fileMD5, sliceMD5, want)
	}
}

// TestHasherSingleSliceDigests is the regression test for the failed CAS
// upload ("分片摘要数量不匹配: 0 != 1"): single-slice files must still
// produce exactly one slice digest / partInfo entry.
func TestHasherSingleSliceDigests(t *testing.T) {
	data := []byte("the quick brown fox .cas payload")
	h := NewHasher(DefaultSliceSize)
	if _, err := h.Write(data); err != nil {
		t.Fatal(err)
	}
	hashes := h.Hashes()

	if len(hashes.SliceB64s) != 1 {
		t.Fatalf("SliceB64s = %d entries, want 1", len(hashes.SliceB64s))
	}
	wantRaw := md5.Sum(data)
	if hashes.SliceB64s[0] != base64.StdEncoding.EncodeToString(wantRaw[:]) {
		t.Fatalf("SliceB64s[0] = %q, want base64 of the file digest", hashes.SliceB64s[0])
	}
	if len(hashes.SliceMD5s) != 1 || hashes.SliceMD5s[0] != strings.ToUpper(hashes.MD5) {
		t.Fatalf("SliceMD5s = %v, want [%s]", hashes.SliceMD5s, strings.ToUpper(hashes.MD5))
	}
	if hashes.SliceMD5 != hashes.MD5 {
		t.Fatalf("single-slice digest rule broken: %s != %s", hashes.SliceMD5, hashes.MD5)
	}

	// Multi-slice keeps one entry per complete slice (existing behaviour).
	big := make([]byte, 3*1024*1024+7)
	for i := range big {
		big[i] = byte(i)
	}
	h2 := NewHasher(1024 * 1024)
	if _, err := h2.Write(big); err != nil {
		t.Fatal(err)
	}
	hh := h2.Hashes()
	if len(hh.SliceB64s) != 4 || len(hh.SliceMD5s) != 4 {
		t.Fatalf("multi-slice entries = %d/%d, want 4/4", len(hh.SliceB64s), len(hh.SliceMD5s))
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	info := &Info{
		Name:      "电影.mkv",
		Size:      10478655095,
		MD5:       "AABBCC",
		SliceMD5:  "DDEEFF",
		SliceSize: 50 * 1024 * 1024,
	}
	payload, err := Encode(info)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Name != info.Name || decoded.Size != info.Size ||
		decoded.MD5 != info.MD5 || decoded.SliceMD5 != info.SliceMD5 ||
		decoded.SliceSize != info.SliceSize {
		t.Fatalf("decoded = %+v, want %+v", decoded, info)
	}
	if !IsName("a.MKV.CAS") || IsName("a.mkv") {
		t.Fatal("IsName mismatch")
	}
	if FileName("a.mkv") != "a.mkv.cas" {
		t.Fatal("FileName mismatch")
	}
}

func TestDecodeLegacyFiveFields(t *testing.T) {
	legacy := []byte(`{"name":"old.mp4","size":123,"md5":"abc","sliceMd5":"def","create_time":"1"}`)
	info, err := Decode(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if info.SliceSize != 0 {
		t.Fatalf("legacy slice size = %d, want 0 (derive from size)", info.SliceSize)
	}
	raw, _ := json.Marshal(Payload{Name: "x", Size: 1, MD5: "m", SliceMD5: "s", CreateTime: "1"})
	if _, err := Decode(raw); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRejectsInvalid(t *testing.T) {
	for _, payload := range []string{"", "not-json", `{"name":"","size":1,"md5":"x"}`, `{"name":"a","size":-1,"md5":"x"}`} {
		if _, err := Decode([]byte(payload)); err == nil {
			t.Errorf("Decode(%q) unexpectedly succeeded", payload)
		}
	}
}

func TestDeriveRestoreName(t *testing.T) {
	cases := []struct{ casName, original, want string }{
		{"movie.mkv.cas", "movie.mkv", "movie.mkv"},
		{"movie.cas", "movie.mkv", "movie.mkv"},
		{"测试 01.mp4.cas", "测试 01.mp4", "测试 01.mp4"},
	}
	for _, c := range cases {
		if got := DeriveRestoreName(c.casName, c.original); got != c.want {
			t.Errorf("DeriveRestoreName(%q,%q) = %q, want %q", c.casName, c.original, got, c.want)
		}
	}
}

func TestHasherWriteConsistency(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 700000)
	h := NewHasher(10 * 1024 * 1024)
	if _, err := h.Write(data); err != nil {
		t.Fatal(err)
	}
	got, _, size := h.Sum()
	want, _ := naiveDigests(data, 10*1024*1024)
	if got != want || size != int64(len(data)) {
		t.Fatalf("hash %s size %d, want %s size %d", got, size, want, len(data))
	}
}
