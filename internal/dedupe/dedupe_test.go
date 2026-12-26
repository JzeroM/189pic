package dedupe

import (
	"testing"
)

func TestDefaultConfigValidAndCoversCommonNames(t *testing.T) {
	cfg := Default()
	norm, err := ValidateAndNormalize(cfg)
	if err != nil {
		t.Fatalf("default invalid: %v", err)
	}
	if len(norm.Quality.Order) != len(ValidQualityKeys) || norm.ByteOrder != "desc" || len(norm.Extensions) == 0 {
		t.Fatalf("bad default: %+v", norm)
	}
	q := QualityRank("Movie.2024.2160p.BluRay.REMUX.HDR10+.DTS-HD.MA.5.1-GROUP.mkv", norm.Quality)
	if q[KeyResolution] == 0 || q[KeyHDR] == 0 || q[KeySource] == 0 || q[KeyAudio] == 0 || q[KeyBitDepth] != 0 {
		t.Fatalf("quality = %+v", q)
	}
	// Aliases of the same semantic tag must share one rank.
	a := QualityRank("E01.4K.mkv", norm.Quality)
	b := QualityRank("E01.2160p.mkv", norm.Quality)
	c := QualityRank("E01.UHD.mkv", norm.Quality)
	if a[KeyResolution] == 0 || a[KeyResolution] != b[KeyResolution] || b[KeyResolution] != c[KeyResolution] {
		t.Fatalf("resolution aliases differ: %v %v %v", a, b, c)
	}
	// HDR10+ must beat plain HDR10.
	plus := QualityRank("E01.HDR10+.mkv", norm.Quality)
	plain := QualityRank("E01.HDR10.mkv", norm.Quality)
	if plus[KeyHDR] <= plain[KeyHDR] {
		t.Fatalf("hdr10+ %d should beat hdr10 %d", plus[KeyHDR], plain[KeyHDR])
	}
	// Punctuation/case variants.
	if QualityRank("E01.10-bit.60 FPS.mkv", norm.Quality)[KeyBitDepth] == 0 {
		t.Fatal("10-bit not matched")
	}
	if QualityRank("E01.10-bit.60 FPS.mkv", norm.Quality)[KeyFPS] == 0 {
		t.Fatal("60 FPS not matched")
	}
	if QualityRank("E01.杜比视界.菁彩HDR.mkv", norm.Quality)[KeyHDR] == 0 {
		t.Fatal("Chinese HDR aliases not matched")
	}
	// Extension must not leak into quality matching (.ts / .dv).
	ex := QualityRank("E01.HDR.ts", norm.Quality)
	if ex[KeySource] != 0 {
		t.Fatalf(".ts extension leaked into source: %+v", ex)
	}
	ex = QualityRank("E01.DV.mkv", norm.Quality)
	if ex[KeyHDR] == 0 {
		t.Fatal("DV should match")
	}
	ex = QualityRank("E01.mkv", norm.Quality)
	for k, v := range ex {
		if v != 0 {
			t.Fatalf("plain filename matched %s=%d", k, v)
		}
	}
}

func TestSubcategoryOrderAndTagReorderAffectResult(t *testing.T) {
	cfg := Default()
	// Default: resolution wins over fps.
	a := "E01.2160p.30fps.mkv"
	b := "E01.1080p.60fps.mkv"
	if Compare(cfg, a, 100, b, 100, true) <= 0 {
		t.Fatal("default resolution-first should prefer 2160p")
	}
	// Move fps before resolution.
	cfg.Quality.Order = []string{KeyFPS, KeyResolution, KeyHDR, KeyBitDepth, KeySource, KeyAudio}
	if Compare(cfg, a, 100, b, 100, true) >= 0 {
		t.Fatal("fps-first should prefer 60fps")
	}
	// Reorder resolution tags so 1080p outranks 2160p.
	cfg = Default()
	cfg.Quality.Groups[KeyResolution] = []string{"1080p/FHD", "4K/2160p/UHD"}
	if Compare(cfg, "E01.2160p.mkv", 100, "E01.1080p.mkv", 100, true) >= 0 {
		t.Fatal("reordered resolution tags should prefer 1080p")
	}
}

func TestByteOrderAndExtensionAndSkip(t *testing.T) {
	cfg := Default()
	// Equal quality: desc prefers larger, asc prefers smaller.
	if Compare(cfg, "E01.1080p.mkv", 500, "E01.1080p.mp4", 100, true) <= 0 {
		t.Fatal("desc should prefer larger")
	}
	cfg.ByteOrder = "asc"
	if Compare(cfg, "E01.1080p.mkv", 500, "E01.1080p.mp4", 100, true) >= 0 {
		t.Fatal("asc should prefer smaller")
	}
	// Equal quality/size: extension priority only when not skipping.
	cfg = Default()
	if Compare(cfg, "E01.mkv", 100, "E01.mp4", 100, false) >= 0 {
		t.Fatal("mp4 should beat mkv when extension participates")
	}
	if Compare(cfg, "E01.mkv", 100, "E01.mp4", 100, true) != 0 {
		t.Fatal("extension must be ignored when skipExtension=true")
	}
	// Unknown extensions tie.
	if Compare(cfg, "E01.zzz", 100, "E01.yyy", 100, false) != 0 {
		t.Fatal("unknown extensions should tie")
	}
}

func TestValidateAndNormalizeErrors(t *testing.T) {
	cfg := Default()
	if _, err := ValidateAndNormalize(cfg); err != nil {
		t.Fatal(err)
	}
	bad := Default()
	bad.ByteOrder = "sideways"
	if _, err := ValidateAndNormalize(bad); err == nil {
		t.Fatal("bad byte order must fail")
	}
	legacy := Default()
	legacy.Quality.Order = []string{KeyResolution, KeyHDR, KeyBitDepth, KeySource, KeyFPS, KeyAudio}
	norm, err := ValidateAndNormalize(legacy)
	if err != nil {
		t.Fatalf("legacy six-key order must migrate: %v", err)
	}
	if len(norm.Quality.Order) != len(ValidQualityKeys) || norm.Quality.Order[0] != KeyResolution {
		t.Fatalf("legacy order migration = %v", norm.Quality.Order)
	}
	bad = Default()
	bad.Quality.Order = append(bad.Quality.Order, KeyResolution)
	if _, err := ValidateAndNormalize(bad); err == nil {
		t.Fatal("duplicate quality order must fail")
	}
	bad = Default()
	bad.Quality.Groups[KeyResolution] = []string{"4K/2160p", "2160p/8K"}
	if _, err := ValidateAndNormalize(bad); err == nil {
		t.Fatal("alias conflict must fail")
	}
	bad = Default()
	bad.Extensions = []string{"mp4", "MP4"}
	if _, err := ValidateAndNormalize(bad); err == nil {
		t.Fatal("duplicate extension must fail")
	}
	bad = Default()
	bad.Extensions = []string{"bad/ext"}
	if _, err := ValidateAndNormalize(bad); err == nil {
		t.Fatal("invalid extension must fail")
	}
	if got := Resolve(nil); len(got.Quality.Order) != len(ValidQualityKeys) {
		t.Fatal("nil config should resolve defaults")
	}
	broken := &Config{ByteOrder: "bad"}
	if got := Resolve(broken); got.ByteOrder != "desc" {
		t.Fatal("invalid stored config should resolve defaults")
	}
}

func TestNewQualitySubcategoriesAndLegacyMigration(t *testing.T) {
	cfg := Default()
	a := "Movie.2024.1080p.WEB-DL.HEVC.10bit.DTS-HD.MA.7.1.EXTENDED.REPACK.mkv"
	b := "Movie.2024.1080p.WEB-DL.H.264.8bit.AAC.2.0.mkv"
	if Compare(cfg, a, 100, b, 100, true) <= 0 {
		t.Fatal("HEVC/10bit/DTS-HD MA/7.1/REPACK should beat H.264/AAC")
	}
	q := QualityRank(a, cfg.Quality)
	if q[KeyVideoCodec] == 0 || q[KeyAudioChannels] == 0 || q[KeyEdition] == 0 || q[KeyCustomization] == 0 {
		t.Fatalf("new tags not recognized: %+v", q)
	}
	// release group can be configured and ordered.
	cfg.Quality.Groups[KeyReleaseGroup] = []string{"GROUP", "OTHER"}
	if Compare(cfg, "Movie.2024-GROUP.mkv", 100, "Movie.2024-OTHER.mkv", 100, true) <= 0 {
		t.Fatal("configured release group priority must affect result")
	}
	// Old 6-key stored order keeps its order and gets new keys appended.
	legacy := Default()
	legacy.Quality.Order = []string{KeyFPS, KeyResolution, KeyHDR, KeyBitDepth, KeySource, KeyAudio}
	norm, err := ValidateAndNormalize(legacy)
	if err != nil || len(norm.Quality.Order) != len(ValidQualityKeys) || norm.Quality.Order[0] != KeyFPS {
		t.Fatalf("legacy migration norm=%+v err=%v", norm, err)
	}
}

func TestDDP51StillCoveredByAudioAndChannels(t *testing.T) {
	cfg := Default()
	q := QualityRank("Show.2024.2160p.HMAX.WEB-DL.DDP5.1.Atmos.DV.H.265-年糕.mkv", cfg.Quality)
	if q[KeyAudio] == 0 || q[KeyAudioChannels] == 0 || q[KeySource] == 0 || q[KeyHDR] == 0 {
		t.Fatalf("DDP5.1 quality coverage = %+v", q)
	}
	if _, ok := ValidQualityKeys["platform"]; ok || len(ValidQualityKeys) != 11 {
		t.Fatalf("platform must not be added to dedupe priority: %v", ValidQualityKeys)
	}
}

func TestMiddleDotSeparatorQualityMatchesDot(t *testing.T) {
	cfg := Default()
	a := "Show.2024.2160p.HMAX.WEB-DL.DDP5.1.DV.mkv"
	b := "Show·2024·2160p·HMAX·WEB-DL·DDP5.1·DV.mkv"
	qa, qb := QualityRank(a, cfg.Quality), QualityRank(b, cfg.Quality)
	for k := range ValidQualityKeys {
		if qa[k] != qb[k] {
			t.Fatalf("middle dot quality mismatch for %s: %d vs %d", k, qa[k], qb[k])
		}
	}
}
