package share

import (
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/store"
)

func TestValidateReorgConfig(t *testing.T) {
	valid := store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
		{FromStart: 1, FromEnd: 12, ToSeason: 1, ToStart: 1},
		{FromStart: 13, FromEnd: 25, ToSeason: 2, ToStart: 1},
		{FromStart: 30, FromEnd: 32, ToSeason: 0, ToStart: 1},
	}}
	if err := ValidateReorgConfig(valid); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := ValidateReorgConfig(store.ReorgConfig{Enabled: false, Rules: []store.ReorgRule{{FromStart: 5, FromEnd: 1, ToSeason: -1}}}); err != nil {
		t.Fatalf("disabled config should not be validated: %v", err)
	}
	cases := []struct {
		name string
		cfg  store.ReorgConfig
		want string
	}{
		{"empty", store.ReorgConfig{Enabled: true}, "至少添加一条规则"},
		{"bad range", store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{{FromStart: 5, FromEnd: 4, ToSeason: 1, ToStart: 1}}}, "原区间无效"},
		{"bad season", store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{{FromStart: 1, FromEnd: 2, ToSeason: -1, ToStart: 1}}}, "新季号"},
		{"bad toStart", store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{{FromStart: 1, FromEnd: 2, ToSeason: 1, ToStart: 0}}}, "新起始集"},
		{"source overlap", store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
			{FromStart: 1, FromEnd: 12, ToSeason: 1, ToStart: 1},
			{FromStart: 12, FromEnd: 20, ToSeason: 2, ToStart: 1},
		}}, "原区间重叠"},
		{"target overlap", store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
			{FromStart: 1, FromEnd: 5, ToSeason: 2, ToStart: 1},
			{FromStart: 10, FromEnd: 14, ToSeason: 2, ToStart: 4},
		}}, "目标区间重叠"},
	}
	for _, tc := range cases {
		err := ValidateReorgConfig(tc.cfg)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v want contain %q", tc.name, err, tc.want)
		}
	}
}

func TestMapReorgEpisodeAndReorgSeasonDir(t *testing.T) {
	cfg := store.ReorgConfig{Enabled: true, Rules: []store.ReorgRule{
		{FromStart: 1, FromEnd: 12, ToSeason: 1, ToStart: 1},
		{FromStart: 13, FromEnd: 25, ToSeason: 2, ToStart: 1},
		{FromStart: 40, FromEnd: 42, ToSeason: 0, ToStart: 1},
	}}
	cases := []struct {
		oldEp, oldEnd, wantS, wantE, wantEnd int
		ok                                   bool
	}{
		{1, 0, 1, 1, 0, true},
		{12, 0, 1, 12, 0, true},
		{13, 0, 2, 1, 0, true},
		{25, 0, 2, 13, 0, true},
		{4, 0, 1, 4, 0, true}, // gap preservation: old 04 stays E04
		{1, 2, 1, 1, 2, true}, // multi-episode range
		{40, 0, 0, 1, 0, true},
		{26, 0, 0, 0, 0, false},
		{0, 0, 0, 0, 0, false},
	}
	for _, c := range cases {
		s, e, ee, ok := MapReorgEpisode(cfg, c.oldEp, c.oldEnd)
		if ok != c.ok || s != c.wantS || e != c.wantE || ee != c.wantEnd {
			t.Errorf("map(%d,%d) = (%d,%d,%d,%v), want (%d,%d,%d,%v)", c.oldEp, c.oldEnd, s, e, ee, ok, c.wantS, c.wantE, c.wantEnd, c.ok)
		}
	}
	if got := ReorgSeasonDir(1); got != "Season 01" {
		t.Fatalf("season 1 dir = %q", got)
	}
	if got := ReorgSeasonDir(0); got != "Season 00" {
		t.Fatalf("season 0 dir = %q", got)
	}
	if got := ReorgSeasonDir(12); got != "Season 12" {
		t.Fatalf("season 12 dir = %q", got)
	}
	if ReorgRuleEnd(cfg.Rules[1]) != 13 {
		t.Fatalf("rule 2 end = %d", ReorgRuleEnd(cfg.Rules[1]))
	}
}
