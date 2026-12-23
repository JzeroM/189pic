package share

import "github.com/JzeroM/189pic/internal/meta"

func metaParseEpisode(name string) int {
	return meta.ParseFilename(name).Episode
}
