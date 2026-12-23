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

func TestPreviewAndApply(t *testing.T) {
	api := newFakeAPI()
	api.addDir("/", "S1", "剧集")
	api.addFile("/剧集", "F1", "01.mp4")
	api.addFile("/剧集", "F2", "02.mp4")
	api.addFile("/剧集", "F3", "notes.txt")
	api.addDir("/剧集", "S2", "Season 2")
	api.addFile("/剧集/Season 2", "F4", "03.mp4")

	req := Request{Path: "/剧集", Pattern: `^(\d+)`, Template: `S01E${1}`}
	plan, err := Preview(context.Background(), api, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Total != 3 || plan.Matched != 2 || plan.Rename != 2 || plan.Skip != 0 || plan.Conflict != 0 || len(plan.Items) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Items[0].NewName != "S01E01.mp4" || plan.Items[1].NewName != "S01E02.mp4" {
		t.Fatalf("items = %+v", plan.Items)
	}

	res, err := Apply(context.Background(), api, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Renamed != 2 || res.Failed != 0 || res.Conflict != 0 {
		t.Fatalf("apply = %+v", res)
	}
	if got := strings.Join(api.names("S1"), ","); got != "S01E01.mp4,S01E02.mp4,Season 2,notes.txt" {
		t.Fatalf("names after rename = %s", got)
	}
	// Recursive picks up the nested episode and continues the sequence.
	plan, err = Preview(context.Background(), api, Request{Path: "/剧集", Pattern: `^S01E(\d+)`, Template: `E${1}`, Recursive: true})
	if err != nil || plan.Matched != 2 || plan.Rename != 2 {
		t.Fatalf("recursive plan = %+v %v", plan, err)
	}
	plan, err = Preview(context.Background(), api, Request{Path: "/剧集", Pattern: `^\d+`, Template: `x`, Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Matched != 1 || plan.Rename != 1 || plan.Items[0].NewName != "x.mp4" {
		t.Fatalf("recursive plan 2 = %+v", plan)
	}
}

func TestPreviewConflictsAndSeqTemplate(t *testing.T) {
	api := newFakeAPI()
	api.addDir("/", "D", "剧集")
	api.addFile("/剧集", "F1", "a.mp4")
	api.addFile("/剧集", "F2", "b.mp4")
	api.addFile("/剧集", "F3", "S01E01.mp4")

	// Both a and b would become S01E01.mp4 -> conflict; plus existing name.
	plan, err := Preview(context.Background(), api, Request{Path: "/剧集", Pattern: `[ab]`, Template: `S01E01`})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Conflict != 2 || plan.Rename != 0 {
		t.Fatalf("conflict plan = %+v", plan)
	}
	for _, it := range plan.Items {
		if it.Status != "conflict" {
			t.Fatalf("item = %+v", it)
		}
	}

	// Template with task name and zero-padded sequence.
	plan, err = Preview(context.Background(), api, Request{Path: "/剧集", TaskName: "怪奇物语", Template: `{task} - {seq:02}`})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Rename != 3 {
		t.Fatalf("seq plan = %+v", plan)
	}
	if plan.Items[0].NewName != "怪奇物语 - 01.mp4" || plan.Items[2].NewName != "怪奇物语 - 03.mp4" {
		t.Fatalf("seq names = %+v", plan.Items)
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
