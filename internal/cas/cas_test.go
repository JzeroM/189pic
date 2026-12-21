package cas

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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
		{280, 10 * mib, "tiny file (upstream regression)"},
		{9 * mib, 10 * mib, "below one slice"},
		{999 * 10 * mib, 10 * mib, "exactly 999 parts"},
		{999*10*mib + 1, 50 * mib, "one byte over 999 parts -> 50 MiB tier"},
		{10478655095, 50 * mib, "the reported 9.759 GiB file that hit InvalidPartSize"},
		{10035 * mib, 50 * mib, "9.8 GiB"},
		{1999 * 50 * mib, 50 * mib, "exactly 1999 parts at 50 MiB"},
	}
	for _, c := range cases {
		got := SliceSize(c.size)
		if got != c.want {
			t.Errorf("%s: SliceSize(%d) = %d, want %d", c.desc, c.size, got, c.want)
		}
		if parts := ExpectedParts(c.size, got); parts > MaxPartsLarge {
			t.Errorf("%s: %d parts exceed limit %d", c.desc, parts, MaxPartsLarge)
		}
	}

	// Large files must also stay inside the 1999 part limit.
	for _, size := range []int64{
		100 * 1024 * mib,
		200 * 1024 * mib,
		1024 * 1024 * mib,
	} {
		slice := SliceSize(size)
		parts := ExpectedParts(size, slice)
		if parts > MaxPartsLarge {
			t.Errorf("size %d -> slice %d -> %d parts, exceeds %d", size, slice, parts, MaxPartsLarge)
		}
		if slice%DefaultSliceSize != 0 {
			t.Errorf("size %d: slice %d is not a multiple of 10 MiB", size, slice)
		}
	}
}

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

// TestSliceSizeCandidates covers the 19.5 GiB failure: the formula's 50 MiB
// was rejected by the endpoint, so candidates must escalate while staying
// inside the 1999-part limit.
func TestSliceSizeCandidates(t *testing.T) {
	const mib = int64(1024 * 1024)
	size := int64(20970205348) // 19.53 GiB, the file that failed
	cands := SliceSizeCandidates(size)
	if len(cands) < 2 {
		t.Fatalf("expected several candidates, got %v", cands)
	}
	if cands[0] != SliceSize(size) {
		t.Fatalf("first candidate = %d, want the formula value %d", cands[0], SliceSize(size))
	}
	seen := map[int64]bool{}
	var prev int64
	for _, c := range cands {
		if seen[c] {
			t.Fatalf("duplicate candidate %d", c)
		}
		seen[c] = true
		if c < prev {
			t.Fatalf("candidates must not shrink: %v", cands)
		}
		prev = c
		if c%mib*10 != 0 {
			t.Fatalf("candidate %d is not a multiple of 10 MiB", c)
		}
		parts := (size + c - 1) / c
		if parts > 1999 {
			t.Fatalf("candidate %d yields %d parts (>1999)", c, parts)
		}
	}
	if len(cands) < 3 {
		t.Fatalf("want an escalation ladder, got %v", cands)
	}

	// Small files keep the single 10 MiB value.
	if got := SliceSizeCandidates(5 * mib); len(got) != 1 || got[0] != 10*mib {
		t.Fatalf("small file candidates = %v", got)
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
