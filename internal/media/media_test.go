package media

import (
	"fmt"
	"strings"
	"testing"
)

func TestRecognizeCases(t *testing.T) {
	cases := []struct {
		name, rel, root string
		typ             string
		title           string
		year, season    int
		ep, epEnd       int
		date            string
	}{
		{"[字幕组][怪奇物语][S01E08][1080p][x265].mkv", "怪奇物语/Season 01/[字幕组][怪奇物语][S01E08][1080p][x265].mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"怪奇物语 第一季 第08集 2160p.mkv", "怪奇物语/怪奇物语 第一季 第08集 2160p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"03.mp4", "某剧/Season 02/03.mp4", "某剧", "tv", "某剧", 0, 2, 3, 0, ""},
		{"[Fansub] 进击的巨人 第12话 [BDRip 10bit].mkv", "进击的巨人/[Fansub] 进击的巨人 第12话 [BDRip 10bit].mkv", "进击的巨人", "anime", "进击的巨人", 0, 1, 12, 0, ""},
		{"奔跑吧.20240105.第1期.1080p.mp4", "奔跑吧/奔跑吧.20240105.第1期.1080p.mp4", "奔跑吧", "variety", "奔跑吧", 0, 1, 1, 0, "2024-01-05"},
		{"流浪地球2.2023.2160p.BluRay.x265.mkv", "流浪地球2.2023.2160p.BluRay.x265.mkv", "流浪地球2", "movie", "流浪地球2", 2023, 0, 0, 0, ""},
		{"E01-E02.mkv", "某剧/Season 1/E01-E02.mkv", "某剧", "tv", "某剧", 0, 1, 1, 2, ""},
		{"SP01.mkv", "某剧/特别篇/SP01.mkv", "某剧", "tv", "某剧", 0, 1, 1, 0, ""},
		{"怪奇物语.08.1080p.mkv", "怪奇物语/Season 01/怪奇物语.08.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"怪奇物语.8.1080p.mkv", "怪奇物语/Season 01/怪奇物语.8.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"08.1080p.mkv", "怪奇物语/Season 01/08.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"86.不存在的战区.01.1080p.mkv", "86.不存在的战区/86.不存在的战区.01.1080p.mkv", "86.不存在的战区", "tv", "86.不存在的战区", 0, 1, 1, 0, ""},
		{"怪奇物语.08.09.1080p.mkv", "怪奇物语/Season 01/怪奇物语.08.09.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 9, 0, ""},
		{"怪奇物语.08-09.1080p.mkv", "怪奇物语/Season 01/怪奇物语.08-09.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 9, ""},
		{"怪奇物语.1.08.1080p.mkv", "怪奇物语/Season 01/怪奇物语.1.08.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"怪奇物语.2024.08.1080p.mkv", "怪奇物语/Season 01/怪奇物语.2024.08.1080p.mkv", "怪奇物语", "tv", "怪奇物语", 2024, 1, 8, 0, ""},
		{"怪奇物语.08.1080p.10bit.mkv", "怪奇物语/Season 01/怪奇物语.08.1080p.10bit.mkv", "怪奇物语", "tv", "怪奇物语", 0, 1, 8, 0, ""},
		{"86.不存在的战区.1080p.mkv", "86.不存在的战区/86.不存在的战区.1080p.mkv", "86.不存在的战区", "movie", "86.不存在的战区", 0, 0, 0, 0, ""},
		{"怪奇物语.2016.1080p.mkv", "怪奇物语/怪奇物语.2016.1080p.mkv", "怪奇物语", "movie", "怪奇物语", 2016, 0, 0, 0, ""},
	}
	for _, c := range cases {
		info := Recognize(c.name, c.rel, c.root, "")
		if info.MediaType != c.typ || info.Title != c.title || info.Year != c.year || info.Season != c.season || info.Episode != c.ep || info.EpisodeEnd != c.epEnd || (c.date != "" && info.Date != c.date) {
			t.Errorf("%s => %+v; want type=%s title=%q year=%d S%dE%d-%d date=%s", c.name, info, c.typ, c.title, c.year, c.season, c.ep, c.epEnd, c.date)
		}
	}
}

func TestRecognizeNoiseAndFullwidth(t *testing.T) {
	info := Recognize("［某剧］　第２季　第０５集　４Ｋ.mp4", "某剧/Season 02/［某剧］　第２季　第０５集　４Ｋ.mp4", "某剧", "")
	if info.Title != "某剧" || info.Season != 2 || info.Episode != 5 {
		t.Fatalf("info = %+v", info)
	}
	info = Recognize("某剧.S02E10.1080p.WEB-DL.DTS-HD.MA.7.1.H.265-GROUP.mkv", "", "", "")
	if info.Title != "某剧" || info.Season != 2 || info.Episode != 10 || info.Quality != "1080p" {
		t.Fatalf("info = %+v", info)
	}
}

func TestRecognizeBareLeadingEpisodeAndTaskNameFallback(t *testing.T) {
	info := Recognize("08.1080p.mkv", "", "", "怪奇物语")
	if info.Title != "怪奇物语" || info.Episode != 8 || info.Season != 1 || info.MediaType != "tv" {
		t.Fatalf("leading bare episode = %+v", info)
	}
	info = Recognize("8.mkv", "", "", "怪奇物语")
	if info.Title != "怪奇物语" || info.Episode != 8 || info.Season != 1 {
		t.Fatalf("leading bare episode no quality = %+v", info)
	}
	info = Recognize("怪奇物语.5.1.1080p.mkv", "", "", "")
	if info.Episode != 0 {
		t.Fatalf("audio channel 5.1 must not be an episode: %+v", info)
	}
}

func TestRecognizeLeadingBareEpisodeWithMetadata(t *testing.T) {
	for _, name := range []string{
		"04_4K_HDR.mp4",
		"04_2160p_HDR.mp4",
		"04_4K_HDR_10bit.mp4",
		"04_4K_DV_HDR.mp4",
		"04_HDR.mp4",
		"04_4K.mp4",
	} {
		info := Recognize(name, "怪奇物语/"+name, "", "怪奇物语")
		if info.Episode != 4 || info.Season != 1 || info.Title != "怪奇物语" {
			t.Errorf("%s => %+v; want 怪奇物语 S01E04", name, info)
		}
		if name != "04_4K_HDR_10bit.mp4" && info.MediaType != "tv" {
			t.Errorf("%s mediaType => %+v; want tv", name, info)
		}
		// Folder/task context is optional: episode recognition must not depend on it.
		info = Recognize(name, "", "", "")
		if info.Episode != 4 || info.Season != 1 {
			t.Errorf("%s without context => %+v; want S01E04", name, info)
		}
	}
}

func TestRecognizeTechnicalTags(t *testing.T) {
	info := Recognize("Dune.2021.2160p.WEB-DL.x265.10bit.HDR10+.DTS-HD.MA.7.1-GROUP.mkv", "Dune/Dune.2021.2160p.WEB-DL.x265.10bit.HDR10+.DTS-HD.MA.7.1-GROUP.mkv", "", "")
	if info.Resolution != "2160p" || info.Source != "WEB-DL" || info.VideoCodec != "x265" || info.BitDepth != "10bit" || info.HDR != "HDR10+" || info.AudioCodec != "DTS-HD MA" || info.AudioChannels != "7.1" || info.ReleaseGroup != "GROUP" {
		t.Fatalf("tech tags = %+v", info)
	}
	if info.Episode != 0 || info.Part != 0 {
		t.Fatalf("technical tags leaked into episode/part: %+v", info)
	}
	info = Recognize("Show.S01E08.1080p.BluRay.x264.DDP5.1.PROPER.mkv", "Show/Season 01/Show.S01E08.1080p.BluRay.x264.DDP5.1.PROPER.mkv", "", "")
	if info.Title != "Show" || info.Season != 1 || info.Episode != 8 || info.Source != "BluRay" || info.VideoCodec != "x264" || info.AudioCodec != "DDP" || info.AudioChannels != "5.1" || info.Customization != "PROPER" {
		t.Fatalf("second tech tags = %+v", info)
	}
	info = Recognize("Movie.2024.1080p.WEBRip.AAC2.0.H.264.EXTENDED.mp4", "", "", "")
	if info.Resolution != "1080p" || info.Source != "WEBRip" || info.VideoCodec != "H.264" || info.AudioCodec != "AAC" || info.AudioChannels != "2.0" || info.Edition != "EXTENDED" {
		t.Fatalf("third tech tags = %+v", info)
	}
}

func TestHarryPotterRangeAndTechnicalTags(t *testing.T) {
	info := Recognize("Harry.Potter.S01E01.2160p.HMAX.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-年糕.mkv", "", "", "")
	if info.Title != "Harry.Potter" || info.Season != 1 || info.Episode != 1 || info.EpisodeEnd != 0 {
		t.Fatalf("single episode info = %+v", info)
	}
	if info.Resolution != "2160p" || info.Source != "WEB-DL" || info.Platform != "HMAX" || info.VideoCodec != "H.265" || info.AudioCodec != "DDP" || info.AudioChannels != "5.1" || info.AudioTag != "DDP5.1.Atmos" || info.HDR != "DV" || info.ReleaseGroup != "年糕" {
		t.Fatalf("tech info = %+v", info)
	}
	info = Recognize("Harry.Potter.S01E01-02.2160p.HMAX.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-年糕.mkv", "", "", "")
	if info.Season != 1 || info.Episode != 1 || info.EpisodeEnd != 2 || info.Title != "Harry.Potter" || info.Platform != "HMAX" || info.AudioTag != "DDP5.1.Atmos" || info.HDR != "DV" || info.ReleaseGroup != "年糕" {
		t.Fatalf("range info = %+v", info)
	}
	info = Recognize("Show.E01.2160p.WEB-DL.mkv", "", "", "")
	if info.Episode != 1 || info.EpisodeEnd != 0 || info.Title != "Show" {
		t.Fatalf("E01 rate info = %+v", info)
	}
	info = Recognize("Show.E01-E02.1080p.mkv", "", "", "")
	if info.Episode != 1 || info.EpisodeEnd != 2 {
		t.Fatalf("E range info = %+v", info)
	}
	// Trailing range-like suffix must not be mistaken for a release group.
	info = Recognize("Show.S01E01-02.mkv", "", "", "")
	if info.Episode != 1 || info.EpisodeEnd != 2 || info.ReleaseGroup != "" {
		t.Fatalf("range suffix leaked into release group: %+v", info)
	}
}

func TestPlatformAndAudioTagRecognition(t *testing.T) {
	cases := []struct{ name, platform string }{
		{"Movie.2024.2160p.HMAX.WEB-DL.DDP5.1.mkv", "HMAX"},
		{"Movie.2024.2160p.WEB-DL.HBO Max.mkv", "HMAX"},
		{"Movie.2024.2160p.NF.WEB-DL.mkv", "NF"},
		{"Movie.2024.2160p.DSNP.WEB-DL.mkv", "DSNP"},
		{"Movie.2024.2160p.AMZN.WEB-DL.mkv", "AMZN"},
		{"Movie.2024.2160p.ATVP.WEB-DL.mkv", "ATVP"},
		{"Movie.2024.2160p.爱奇艺.WEB-DL.mkv", "iQIYI"},
		{"Movie.2024.2160p.WEB-DL.mkv", ""},
	}
	for _, c := range cases {
		info := Recognize(c.name, "", "", "")
		if info.Platform != c.platform {
			t.Fatalf("%s platform = %q, want %q (%+v)", c.name, info.Platform, c.platform, info)
		}
	}
	audioCases := []struct{ name, codec, tag string }{
		{"Movie.2024.1080p.DDP5.1.mkv", "DDP", "DDP5.1"},
		{"Movie.2024.1080p.DDP5.1.Atmos.mkv", "DDP", "DDP5.1.Atmos"},
		{"Movie.2024.1080p.DTS-HD.MA.7.1.mkv", "DTS-HD MA", "DTS-HD MA 7.1"},
		{"Movie.2024.1080p.AAC2.0.mkv", "AAC", "AAC2.0"},
		{"Movie.2024.1080p.TrueHD.7.1.Atmos.mkv", "TrueHD", "TrueHD 7.1.Atmos"},
	}
	for _, c := range audioCases {
		info := Recognize(c.name, "", "", "")
		if info.AudioCodec != c.codec || info.AudioTag != c.tag {
			t.Fatalf("%s audio = codec %q tag %q, want %q/%q (%+v)", c.name, info.AudioCodec, info.AudioTag, c.codec, c.tag, info)
		}
	}
}

func TestMiddleDotSeparatorsMatchDotSeparators(t *testing.T) {
	base := "Harry.Potter.S01E01-02.2160p.HMAX.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-年糕.mkv"
	want := Recognize(base, "", "", "")
	for _, sep := range []string{"·", "・", "•"} {
		name := strings.ReplaceAll(base, ".", sep)
		// Keep extension dot for path.Ext; filenames ending ·mkv are not valid extensions.
		name = strings.TrimSuffix(name, sep+"mkv") + ".mkv"
		got := Recognize(name, "", "", "")
		if got.Title != want.Title || got.Season != want.Season || got.Episode != want.Episode || got.EpisodeEnd != want.EpisodeEnd ||
			got.Resolution != want.Resolution || got.Platform != want.Platform || got.Source != want.Source ||
			got.VideoCodec != want.VideoCodec || got.HDR != want.HDR || got.AudioCodec != want.AudioCodec ||
			got.AudioChannels != want.AudioChannels || got.AudioTag != want.AudioTag || got.ReleaseGroup != want.ReleaseGroup {
			t.Fatalf("separator %q mismatch:\n got=%+v\nwant=%+v", sep, got, want)
		}
	}
}

func TestAtmosSpaceAndDotInputsRecognizeIdentically(t *testing.T) {
	base := "Harry.Potter.S01E01.2160p.HMAX.WEB-DL.%s.DV.HDR.H.265-GROUP.mkv"
	dot := Recognize(fmt.Sprintf(base, "DDP5.1.Atmos"), "", "", "")
	space := Recognize(fmt.Sprintf(base, "DDP5.1 Atmos"), "", "", "")
	for _, got := range []Info{dot, space} {
		if got.Title != "Harry.Potter" || got.Platform != "HMAX" || got.Source != "WEB-DL" || got.AudioCodec != "DDP" || got.AudioChannels != "5.1" || got.AudioTag != "DDP5.1.Atmos" || got.HDR != "DV" || got.VideoCodec != "H.265" || got.ReleaseGroup != "GROUP" {
			t.Fatalf("atmos recognition = %+v", got)
		}
	}
}
