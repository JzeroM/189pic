package rename

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/quark"
)

func TestRuleRegexReplacement(t *testing.T) {
	cases := []struct {
		rule    Rule
		in      string
		seq     int
		want    string
		matched bool
	}{
		{Rule{Pattern: `^【电影TT】花好月圆(\d+)`, Template: `${1}`}, "【电影TT】花好月圆01.mp4", 1, "01.mp4", true},
		{Rule{Pattern: `^(\d+)`, Template: `S02E${1}`}, "01.mp4", 1, "S02E01.mp4", true},
		{Rule{Pattern: `^(\d+)`, Template: `S02E$1`}, "02.mkv", 2, "S02E02.mkv", true},
		{Rule{Pattern: `TV`, Template: `WEB`}, "Movie.TV.mkv", 1, "Movie.WEB.mkv", true},
		{Rule{Pattern: `^Nomatch`, Template: `X`}, "01.mp4", 1, "01.mp4", false},
	}
	for _, c := range cases {
		got, matched, err := c.rule.Apply(c.in, "任务", c.seq)
		if err != nil {
			t.Fatalf("%+v %s: %v", c.rule, c.in, err)
		}
		if got != c.want || matched != c.matched {
			t.Errorf("%+v %s → %q matched=%v, want %q matched=%v", c.rule, c.in, got, matched, c.want, c.matched)
		}
	}
}

func TestRuleTemplateTokens(t *testing.T) {
	got, matched, err := (Rule{Template: "{task} - {seq:03}"}).Apply("01.mp4", "怪奇物语", 7)
	if err != nil || !matched || got != "怪奇物语 - 007.mp4" {
		t.Fatalf("template = %q matched=%v err=%v", got, matched, err)
	}
	got, _, err = (Rule{Template: "{name}.{ext}"}).Apply("abc.MKV", "t", 1)
	if err != nil || got != "abc.MKV" {
		t.Fatalf("ext token = %q err=%v", got, err)
	}
	got, _, err = (Rule{Template: "{orig}"}).Apply("abc.mp4", "t", 1)
	if err != nil || got != "abc.mp4" {
		t.Fatalf("orig token = %q err=%v", got, err)
	}
	got, _, err = (Rule{Pattern: `^(\d+)`, Template: `{task}_$1`}).Apply("05.mkv", "剧", 5)
	if err != nil || got != "剧_05.mkv" {
		t.Fatalf("task+capture = %q err=%v", got, err)
	}
}

func TestRuleValidation(t *testing.T) {
	if err := (Rule{Template: "{unknown}"}).Validate(); err == nil {
		t.Fatal("unknown token must be rejected")
	}
	if err := (Rule{Pattern: "(", Template: "x"}).Validate(); err == nil {
		t.Fatal("invalid regex must be rejected")
	}
	if err := (Rule{}).Validate(); err == nil {
		t.Fatal("empty template must be rejected")
	}
	if _, _, err := (Rule{Template: "../evil"}).Apply("a.mp4", "", 1); err == nil {
		t.Fatal("path separator must be rejected")
	}
	if err := (Rule{Template: "   "}).Validate(); err == nil {
		t.Fatal("blank template must be rejected")
	}
}

type fakeAPI struct {
	paths   map[string]string
	entries map[string][]quark.Entry
	nextFID int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{paths: map[string]string{"/": "root"}, entries: map[string][]quark.Entry{}}
}

func (f *fakeAPI) addFile(dirPath, fid, name string) {
	f.entries[f.paths[dirPath]] = append(f.entries[f.paths[dirPath]], quark.Entry{FID: fid, Name: name})
}

func (f *fakeAPI) addDir(parentPath, fid, name string) {
	f.entries[f.paths[parentPath]] = append(f.entries[f.paths[parentPath]], quark.Entry{FID: fid, Name: name, IsDir: true})
	f.paths[strings.TrimSuffix(parentPath, "/")+"/"+name] = fid
	if f.entries[fid] == nil {
		f.entries[fid] = []quark.Entry{}
	}
}

func (f *fakeAPI) ResolvePath(_ context.Context, p string) (string, error) {
	if fid, ok := f.paths[p]; ok {
		return fid, nil
	}
	return "", fmt.Errorf("夸克目录不存在: %s", p)
}

func (f *fakeAPI) List(_ context.Context, fid string) ([]quark.Entry, error) {
	return append([]quark.Entry(nil), f.entries[fid]...), nil
}

func (f *fakeAPI) Rename(_ context.Context, fid, newName string) error {
	for dir, list := range f.entries {
		for i := range list {
			if list[i].FID == fid {
				list[i].Name = newName
				f.entries[dir] = list
				return nil
			}
		}
	}
	return fmt.Errorf("fid not found: %s", fid)
}

func (f *fakeAPI) names(dirFID string) []string {
	var out []string
	for _, e := range f.entries[dirFID] {
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

func TestTemplateYearTMDBPriority(t *testing.T) {
	info := media.Info{MediaType: "movie", Title: "Dune", Year: 2020}
	rule := Rule{Template: `{title}{if:year}.{year}{/if}.{ext}`}
	out, _, err := rule.ApplyWithContext("orig.mkv", Context{Task: "t", Seq: 1, Info: info, TMDBYear: 2021})
	if err != nil || out != "Dune.2021.mkv" {
		t.Fatalf("TMDB year should win over parsed year: out=%q err=%v", out, err)
	}
	out, _, err = rule.ApplyWithContext("orig.mkv", Context{Task: "t", Seq: 1, Info: info})
	if err != nil || out != "Dune.2020.mkv" {
		t.Fatalf("parsed year fallback: out=%q err=%v", out, err)
	}
	info.Year = 0
	out, _, err = rule.ApplyWithContext("orig.mkv", Context{Task: "t", Seq: 1, Info: info, TMDBYear: 2021})
	if err != nil || out != "Dune.2021.mkv" {
		t.Fatalf("TMDB year with no parsed year: out=%q err=%v", out, err)
	}
}

func TestTemplateNewSyntaxAndConditionals(t *testing.T) {
	info := media.Info{MediaType: "tv", Title: "怪奇物语", OriginalTitle: "Stranger Things", Year: 2016, Season: 1, Episode: 8, EpisodeEnd: 9, Date: "2024-01-02", Quality: "1080p"}
	ctx := Context{Task: "任务", Seq: 7, Info: info}
	r := Rule{Template: `{title}.S{season:02}E{episode:02}{if:episode_end}-E{episode_end:02}{/if}{if:year}.{year}{/if}.{ext}`}
	out, matched, err := r.ApplyWithContext("orig.mkv", ctx)
	if err != nil || !matched || out != "怪奇物语.S01E08-E09.2016.mkv" {
		t.Fatalf("out=%q matched=%v err=%v", out, matched, err)
	}
	r = Rule{Template: `{media_type:zh}-{type}`}
	if _, _, err := r.ApplyWithContext("a.mp4", ctx); err == nil {
		t.Fatal("unknown token must error")
	}
	r = Rule{Template: `{media_type:zh}.{date:yyyyMMdd}.{orig}`}
	out, _, err = r.ApplyWithContext("a.mp4", ctx)
	if err != nil || out != "剧集.20240102.a.mp4" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	r = Rule{Template: `{title}{if:year}({year}){/if}`}
	ctx.Info.Year = 0
	out, _, err = r.ApplyWithContext("a.mp4", ctx)
	if err != nil || out != "怪奇物语.mp4" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	r = Rule{Pattern: `^(\d+)`, Template: `S01E${1}.{ext}`}
	out, matched, err = r.ApplyWithContext("03.mp4", Context{Task: "t", Seq: 1, Info: media.Info{Title: "x"}})
	if err != nil || !matched || out != "S01E03.mp4" {
		t.Fatalf("regex capture out=%q matched=%v err=%v", out, matched, err)
	}
	if err := (Rule{Template: `{if:year}x{/if}`}).Validate(); err != nil {
		t.Fatalf("nested valid conditional failed: %v", err)
	}
	if err := (Rule{Template: `{if:year}x`}).Validate(); err == nil {
		t.Fatal("unclosed conditional must error")
	}
}

func TestTemplateSeasonFallbackAndDefaults(t *testing.T) {
	r := Rule{Template: `{season:02|01}.{episode:02|00}.{task}.{ext}`}
	out, _, err := r.ApplyWithContext("a.mp4", Context{Task: "show", Info: media.Info{Title: "x"}})
	if err != nil || out != "01.00.show.mp4" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestTemplateEmptyYearNoDoubleDot(t *testing.T) {
	info := media.Info{MediaType: "tv", Title: "怪奇物语", Season: 1, Episode: 8}
	rule := Rule{Template: `{title}.S{season:02}E{episode:02}.{year}.libitv.{ext}`}
	out, matched, err := rule.ApplyWithContext("怪奇物语.S01E08.1080p.mkv", Context{Info: info})
	if err != nil || !matched || out != "怪奇物语.S01E08.libitv.mkv" {
		t.Fatalf("out=%q matched=%v err=%v", out, matched, err)
	}
	info.Year = 2016
	out, _, err = rule.ApplyWithContext("怪奇物语.S01E08.2016.libitv.mkv", Context{Info: info})
	if err != nil || out != "怪奇物语.S01E08.2016.libitv.mkv" {
		t.Fatalf("with year out=%q err=%v", out, err)
	}
	// 识别年份也应从样例文件名中自动提取
	got, _, err := rule.Apply("怪奇物语.S01E08.2016.libitv.mkv", "t", 1)
	if err != nil || got != "怪奇物语.S01E08.2016.libitv.mkv" {
		t.Fatalf("auto recognize out=%q err=%v", got, err)
	}
}

func TestTemplatePathAndTechnicalTags(t *testing.T) {
	info := media.Info{
		MediaType: "movie", Title: "沙丘", Year: 2021, Resolution: "2160p", Quality: "2160p",
		Source: "WEB-DL", VideoCodec: "x265", BitDepth: "10bit", HDR: "HDR10+",
		AudioCodec: "DTS-HD MA", AudioChannels: "7.1", Edition: "EXTENDED",
		Customization: "REPACK", ReleaseGroup: "GROUP",
	}
	ctx := Context{Task: "沙丘任务", Seq: 1, Info: info, TMDBID: 438631}
	r := Rule{Template: `{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if}{if:edition} · {edition}{/if}{if:resolution} · {resolution}{/if}{if:video_codec} · {video_codec:upper}{/if}{if:audio_codec} · {audio_codec}{/if}{if:customization} · {customization}{/if}{if:release_group} · {release_group}{/if}{if:original_name~[CAS]} [CAS]{/if}{file_ext}`}
	out, matched, err := r.ApplyPathWithContext("Dune.2021.2160p.mkv", ctx)
	if err != nil || !matched {
		t.Fatalf("path out=%q matched=%v err=%v", out, matched, err)
	}
	want := "沙丘 (2021) {tmdb=438631}/沙丘 (2021) · EXTENDED · 2160p · X265 · DTS-HD MA · REPACK · GROUP.mkv"
	if out != want {
		t.Fatalf("path out = %q, want %q", out, want)
	}
	// original_name [CAS] condition
	out, _, err = r.ApplyPathWithContext("Dune.2021.[CAS].mkv", ctx)
	if err != nil || !strings.HasSuffix(out, " [CAS].mkv") {
		t.Fatalf("cas condition out=%q err=%v", out, err)
	}
	// TV path + season_episode + zfill-style tag
	tv := media.Info{MediaType: "tv", Title: "怪奇物语", Year: 2016, Season: 1, Episode: 8, EpisodeEnd: 9, Resolution: "1080p", VideoCodec: "HEVC"}
	ctxTV := Context{Task: "怪奇物语任务", Seq: 1, Info: tv, TMDBID: 66732}
	rTV := Rule{Template: `{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/Season {season:02}/{title} - {season_episode}{if:video_codec} · {video_codec:upper}{/if}{file_ext}`}
	out, _, err = rTV.ApplyPathWithContext("Show.08.1080p.mkv", ctxTV)
	if err != nil {
		t.Fatal(err)
	}
	wantTV := "怪奇物语 (2016) {tmdb=66732}/Season 01/怪奇物语 - S01E08-E09 · HEVC.mkv"
	if out != wantTV {
		t.Fatalf("tv out = %q, want %q", out, wantTV)
	}
	// unsafe path rejected
	if _, _, err := (Rule{Template: `../{title}.{ext}`}).ApplyPathWithContext("a.mkv", ctx); err == nil {
		t.Fatal("path traversal must be rejected")
	}
	// camelCase aliases and original_name
	out, _, err = (Rule{Template: `{videoFormat}-{videoCodec:upper}-{audioCodec}-{releaseGroup}{fileExt}`}).ApplyWithContext("a.mkv", ctx)
	if err != nil || out != "2160p-X265-DTS-HD MA-GROUP.mkv" {
		t.Fatalf("aliases out=%q err=%v", out, err)
	}
	if out, _, err := (Rule{Template: `{title}{if:original_name!~[CAS]}no-cas{/if}{file_ext}`}).ApplyWithContext("a.[CAS].mkv", ctx); err != nil || out != "沙丘.mkv" {
		t.Fatalf("not-contains condition out=%q err=%v", out, err)
	}
}

func TestTemplateAliasesVideoFormatAudioCodec(t *testing.T) {
	info := media.Info{
		Title: "测试", Resolution: "2160p", Quality: "2160p",
		VideoCodec: "x265", AudioCodec: "DTS-HD MA", HDR: "HDR10+",
	}
	ctx := Context{Task: "t", Seq: 1, Info: info}
	for name, tmpl := range map[string]string{
		"video_format": `{video_format}`,
		"videoFormat":  `{videoFormat}`,
		"audio":        `{audio}`,
		"codec":        `{codec}`,
	} {
		out, matched, err := (Rule{Template: tmpl + "{file_ext}"}).ApplyWithContext("a.mkv", ctx)
		if err != nil || !matched {
			t.Fatalf("%s: out=%q matched=%v err=%v", name, out, matched, err)
		}
		want := map[string]string{"video_format": "2160p.mkv", "videoFormat": "2160p.mkv", "audio": "DTS-HD MA.mkv", "codec": "x265.mkv"}[name]
		if out != want {
			t.Fatalf("%s: out=%q want %q", name, out, want)
		}
		if err := (Rule{Template: tmpl}).Validate(); err != nil {
			t.Fatalf("%s validate: %v", name, err)
		}
	}
	// Alias in conditionals.
	out, _, err := (Rule{Template: `{if:video_format}{video_format}{/if}{file_ext}`}).ApplyWithContext("a.mkv", ctx)
	if err != nil || out != "2160p.mkv" {
		t.Fatalf("conditional alias out=%q err=%v", out, err)
	}
}

func TestTemplatePlatformAndAudioTag(t *testing.T) {
	info := media.Info{
		Title: "测试", Resolution: "2160p", Source: "WEB-DL", Platform: "HMAX",
		VideoCodec: "H.265", HDR: "DV", AudioCodec: "DDP", AudioChannels: "5.1",
		AudioTag: "DDP5.1.Atmos", ReleaseGroup: "年糕",
	}
	ctx := Context{Task: "t", Seq: 1, Info: info}
	out, _, err := (Rule{Template: `{platform} - {audio_tag} - {audioTag}`}).ApplyWithContext("a.mkv", ctx)
	if err != nil || out != "HMAX - DDP5.1.Atmos - DDP5.1.Atmos.mkv" {
		t.Fatalf("platform/audio_tag out=%q err=%v", out, err)
	}
	if err := (Rule{Template: `{platform}.{audio_tag}`}).Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestSeasonZeroSpecialTemplate(t *testing.T) {
	r := Rule{Template: `{title}.S{season:02}E{episode:02}.{ext}`}
	ctx := Context{Info: media.Info{MediaType: "tv", Title: "某剧", Season: 0, Episode: 1}}
	out, ok, err := r.ApplyPathWithContext("01.mkv", ctx)
	if err != nil || !ok || out != "某剧.S00E01.mkv" {
		t.Fatalf("season 0 template = %q ok=%v err=%v", out, ok, err)
	}
	r = Rule{Template: `{season_episode}{file_ext}`}
	out, ok, err = r.ApplyPathWithContext("01.mkv", ctx)
	if err != nil || !ok || out != "S00E01.mkv" {
		t.Fatalf("season 0 season_episode = %q ok=%v err=%v", out, ok, err)
	}
	// Movie with no episode must still omit season tokens.
	mctx := Context{Info: media.Info{MediaType: "movie", Title: "电影", Season: 0, Episode: 0}}
	out, _, _ = Rule{Template: `{title}{if:season}.{season}{/if}.{ext}`}.ApplyPathWithContext("m.mkv", mctx)
	if out != "电影.mkv" {
		t.Fatalf("movie season omitted = %q", out)
	}
}
