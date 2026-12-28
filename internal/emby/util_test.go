package emby

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
)

func TestNormalizeBaseURL(t *testing.T) {
	valid := map[string]string{
		"http://192.168.1.10:9999":         "http://192.168.1.10:9999",
		"https://emby.example.com":         "https://emby.example.com",
		"https://emby.example.com/sub/":    "https://emby.example.com/sub",
		"http://example.com:8080/prefix/p": "http://example.com:8080/prefix/p",
		"https://example.com:443":          "https://example.com:443",
		"http://example.com":               "http://example.com",
		"  http://10.0.0.2:9999  ":         "http://10.0.0.2:9999",
	}
	for in, want := range valid {
		got, err := NormalizeBaseURL(in)
		if err != nil {
			t.Fatalf("NormalizeBaseURL(%q) error: %v", in, err)
		}
		if got != want {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
	invalid := []string{
		"", "192.168.1.10:9999", "emby.example.com", "ftp://emby.example.com",
		"http://", "https://", "http://example.com?x=1", "http://example.com#frag",
		"http://example.com:bad", "ws://example.com",
	}
	for _, in := range invalid {
		if got, err := NormalizeBaseURL(in); err == nil {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizeBackendURL(t *testing.T) {
	if got, err := NormalizeBackendURL("  "); err != nil || got != "" {
		t.Fatalf("empty backend = %q err=%v", got, err)
	}
	got, err := NormalizeBackendURL("http://127.0.0.1:8096/")
	if err != nil || got != "http://127.0.0.1:8096" {
		t.Fatalf("backend = %q err=%v", got, err)
	}
	if _, err := NormalizeBackendURL("127.0.0.1:8096"); err == nil {
		t.Fatal("backend without scheme should be rejected")
	}
}

func TestValidateDirectURLHosts(t *testing.T) {
	builtins := []string{
		"ctyun.cn",
		"ctyunxs.cn",
		"cloudcube.telecomjs.com",
		"cloudcube.wuxi.cn",
		"shusheng1.mini189.cn",
		"sub.ctyun.cn",
	}
	for _, h := range builtins {
		raw := "http://" + h + "/path/file?x=1"
		got, known, err := ValidateDirectURL(raw, "", true)
		if err != nil {
			t.Fatalf("ValidateDirectURL(%q): %v", raw, err)
		}
		if !known || !strings.HasPrefix(got, "https://"+h+"/") {
			t.Fatalf("ValidateDirectURL(%q) = %q known=%v", raw, got, known)
		}
	}
	// Configurable extra hosts, including wildcard form.
	if got, known, err := ValidateDirectURL("http://cdn.example.net/a", "*.example.net, extra.org", true); err != nil || !known || !strings.HasPrefix(got, "https://cdn.example.net/a") {
		t.Fatalf("extra host = %q known=%v err=%v", got, known, err)
	}
	// Unknown host allowed unless strict.
	if _, known, err := ValidateDirectURL("https://unknown.example.org/a", "", false); err != nil || known {
		t.Fatalf("non-strict unknown known=%v err=%v", known, err)
	}
	if _, _, err := ValidateDirectURL("https://unknown.example.org/a", "", true); err == nil {
		t.Fatal("strict mode should reject unknown host")
	}
	if _, _, err := ValidateDirectURL("ftp://ctyun.cn/a", "", false); err == nil {
		t.Fatal("non-http scheme should be rejected")
	}
}

func TestNormalizeCASInfoLegacyAndExplicitSlice(t *testing.T) {
	// Legacy five-field CAS: no slice_size/slice_md5s, formula decides.
	size := int64(30) << 30
	legacy := &cas.Info{Name: "old.mkv", Size: size, MD5: "aa", SliceMD5: "bb"}
	effective, source, err := NormalizeCASInfo(legacy)
	if err != nil {
		t.Fatalf("legacy NormalizeCASInfo: %v", err)
	}
	if effective != cas.SliceSize(size) || source != "formula" {
		t.Fatalf("legacy effective=%d source=%s, want %d formula", effective, source, cas.SliceSize(size))
	}
	if legacy.MD5 != "AA" || legacy.SliceMD5 != "BB" {
		t.Fatalf("normalized hashes = %q/%q", legacy.MD5, legacy.SliceMD5)
	}

	// Explicit slice_size must win even when it differs from the formula.
	explicit := &cas.Info{Name: "new.mkv", Size: size, MD5: "CC", SliceMD5: "DD", SliceSize: 20 << 20}
	effective, source, err = NormalizeCASInfo(explicit)
	if err != nil {
		t.Fatalf("explicit NormalizeCASInfo: %v", err)
	}
	if effective != 20<<20 || source != "payload" {
		t.Fatalf("explicit effective=%d source=%s, want 20MiB payload", effective, source)
	}

	// slice_md5s count must match the effective slice count when present.
	parts := cas.ExpectedParts(size, 20<<20)
	md5s := make([]string, parts)
	for i := range md5s {
		md5s[i] = "ab"
	}
	withList := &cas.Info{Name: "list.mkv", Size: size, MD5: "EE", SliceMD5: "FF", SliceSize: 20 << 20, SliceMD5s: md5s}
	if got, src, err := NormalizeCASInfo(withList); err != nil || got != 20<<20 || src != "payload" {
		t.Fatalf("withList got=%d src=%s err=%v", got, src, err)
	}
	badList := &cas.Info{Name: "bad.mkv", Size: size, MD5: "EE", SliceMD5: "FF", SliceSize: 20 << 20, SliceMD5s: []string{"ab"}}
	if _, _, err := NormalizeCASInfo(badList); err == nil {
		t.Fatal("mismatched slice_md5s count should fail")
	}
	tooSmall := &cas.Info{Name: "big.mkv", Size: size, MD5: "EE", SliceMD5: "FF", SliceSize: 10 << 20}
	if _, _, err := NormalizeCASInfo(tooSmall); err == nil {
		t.Fatal("slice_size exceeding part ceiling should fail")
	}
	if _, _, err := NormalizeCASInfo(&cas.Info{Name: "x.mkv", Size: 1}); err == nil {
		t.Fatal("missing md5 should fail")
	}
}

func TestSTRMAndRestoreNamesAreSanitized(t *testing.T) {
	if got := STRMName("../../evil.mkv"); strings.ContainsAny(got, "/\\") {
		t.Fatalf("STRMName not sanitized: %q", got)
	}
	if got := STRMName("a/b.mp4"); got != "a_b.strm" {
		t.Fatalf("STRMName = %q", got)
	}
	if got := STRMName(".."); !strings.HasSuffix(got, ".strm") || strings.Contains(got, "..") {
		t.Fatalf("STRMName(..) = %q", got)
	}
	tmp := tempRestoreName("movie.mkv", "abcdef0123456789", time.Unix(1700000000, 42))
	if !strings.HasPrefix(tmp, "movie.abcdef01-") || !strings.HasSuffix(tmp, ".mkv") {
		t.Fatalf("tempRestoreName = %q", tmp)
	}
	tmp2 := tempRestoreName("movie.mkv", "abcdef0123456789", time.Unix(1700000000, 43))
	if tmp == tmp2 {
		t.Fatal("temporary restore names must be unique")
	}
}

func TestWriteSTRMAndSafeJoin(t *testing.T) {
	dir := t.TempDir()
	rel := safeRelPath("媒体", "剧集", STRMName("E01.mkv"))
	if rel != "媒体/剧集/E01.strm" {
		t.Fatalf("safeRelPath = %q", rel)
	}
	if err := writeSTRM(dir, rel, "https://emby.example.com", "tok123"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "媒体", "剧集", "E01.strm"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "https://emby.example.com/play/tok123\n" {
		t.Fatalf("STRM content = %q", data)
	}
	// Rewriting with a new base changes the content.
	if err := writeSTRM(dir, rel, "http://192.168.1.10:9999/prefix/", "tok123"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(dir, "媒体", "剧集", "E01.strm"))
	if string(data) != "http://192.168.1.10:9999/prefix/play/tok123\n" {
		t.Fatalf("STRM content after rewrite = %q", data)
	}
	if _, err := safeJoinUnder(dir, "../escape"); err == nil {
		t.Fatal("safeJoinUnder should reject escape")
	}
}

func TestPlainJSONCASAndDecodeCompat(t *testing.T) {
	// Ensure legacyCAS helper payload decodes and normalizes through the scanner path.
	data := legacyCAS(t, "旧片.mp4", 30<<30, "cc", "dd")
	info, err := cas.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	eff, src, err := NormalizeCASInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	if eff != cas.SliceSize(info.Size) || src != "formula" {
		t.Fatalf("eff=%d src=%s", eff, src)
	}
}
