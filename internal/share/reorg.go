package share

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/JzeroM/189pic/internal/store"
)

// DefaultReorgTemplate is used when split/reorganize is enabled but the task
// has no selected community template or temporary rename template.
const DefaultReorgTemplate = `{title}.S{season:02}E{episode:02}.{ext}`

// ReorgRuleEnd returns the inclusive target end episode for a rule.
func ReorgRuleEnd(r store.ReorgRule) int {
	return r.ToStart + (r.FromEnd - r.FromStart)
}

// ReorgSeasonDir formats a season folder with two-digit padding, including
// Season 00 for specials.
func ReorgSeasonDir(season int) string {
	return fmt.Sprintf("Season %02d", season)
}

// ValidateReorgConfig validates split/reorganize rules. Disabled configs are
// accepted as-is so users can keep rules while toggling the feature off.
func ValidateReorgConfig(cfg store.ReorgConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if len(cfg.Rules) == 0 {
		return errors.New("启用拆分重组时请至少添加一条规则")
	}
	for i, r := range cfg.Rules {
		if r.FromStart < 1 || r.FromEnd < r.FromStart {
			return fmt.Errorf("第 %d 条规则原区间无效：原起始集需 >= 1 且结束集不能小于起始集", i+1)
		}
		if r.ToSeason < 0 {
			return fmt.Errorf("第 %d 条规则新季号不能小于 0", i+1)
		}
		if r.ToStart < 1 {
			return fmt.Errorf("第 %d 条规则新起始集需 >= 1", i+1)
		}
	}
	for i := 0; i < len(cfg.Rules); i++ {
		for j := i + 1; j < len(cfg.Rules); j++ {
			a, b := cfg.Rules[i], cfg.Rules[j]
			if a.FromStart <= b.FromEnd && b.FromStart <= a.FromEnd {
				return fmt.Errorf("第 %d 条与第 %d 条规则的原区间重叠：%d-%d 与 %d-%d", i+1, j+1, a.FromStart, a.FromEnd, b.FromStart, b.FromEnd)
			}
			if a.ToSeason == b.ToSeason {
				ae, be := ReorgRuleEnd(a), ReorgRuleEnd(b)
				if a.ToStart <= be && b.ToStart <= ae {
					return fmt.Errorf("第 %d 条与第 %d 条规则的目标区间重叠：Season %02d E%02d-E%02d 与 E%02d-E%02d", i+1, j+1, a.ToSeason, a.ToStart, ae, b.ToStart, be)
				}
			}
		}
	}
	return nil
}

// MapReorgEpisode maps an original episode (and optional episode range end)
// through the configured rules. Missing original episodes naturally create
// gaps in the target numbering because mapping is offset-based.
func MapReorgEpisode(cfg store.ReorgConfig, oldEpisode, oldEnd int) (season, episode, episodeEnd int, ok bool) {
	if !cfg.Enabled || oldEpisode <= 0 {
		return 0, 0, 0, false
	}
	for _, r := range cfg.Rules {
		if oldEpisode < r.FromStart || oldEpisode > r.FromEnd {
			continue
		}
		episode = r.ToStart + (oldEpisode - r.FromStart)
		if oldEnd > oldEpisode {
			end := oldEnd
			if end > r.FromEnd {
				end = r.FromEnd
			}
			if end > oldEpisode {
				episodeEnd = r.ToStart + (end - r.FromStart)
			}
		}
		return r.ToSeason, episode, episodeEnd, true
	}
	return 0, 0, 0, false
}

func applyReorgToFiles(files []shareFile, cfg store.ReorgConfig) {
	if !cfg.Enabled || len(cfg.Rules) == 0 {
		return
	}
	for i := range files {
		sf := &files[i]
		oldEp := sf.info.Episode
		if oldEp <= 0 {
			oldEp = metaParse(sf.entry.Name)
		}
		if oldEp <= 0 {
			continue
		}
		season, ep, epEnd, ok := MapReorgEpisode(cfg, oldEp, sf.info.EpisodeEnd)
		if !ok {
			continue
		}
		sf.info.Season = season
		sf.info.Episode = ep
		sf.info.EpisodeEnd = epEnd
		sf.season = season
		base := strings.Trim(sf.baseTargetRelDir, "/")
		if base == "" {
			sf.targetRelDir = ReorgSeasonDir(season)
		} else {
			sf.targetRelDir = path.Join(base, ReorgSeasonDir(season))
		}
	}
}
