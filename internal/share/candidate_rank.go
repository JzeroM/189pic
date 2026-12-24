package share

import (
	"math/rand"

	"github.com/JzeroM/189pic/internal/dedupe"
)

func compareCandidates(cfg dedupe.Config, skipExtension bool, a, b plannedFile) int {
	return dedupe.Compare(cfg, a.sf.entry.Name, a.sf.entry.Size, b.sf.entry.Name, b.sf.entry.Size, skipExtension)
}

// candidateRandIntn is replaceable in tests for deterministic tie-break checks.
var candidateRandIntn = rand.Intn

func bestCandidateIndex(cfg dedupe.Config, skipExtension bool, grp []plannedFile) int {
	best := []int{0}
	for i := 1; i < len(grp); i++ {
		switch compareCandidates(cfg, skipExtension, grp[i], grp[best[0]]) {
		case 1:
			best = []int{i}
		case 0:
			best = append(best, i)
		}
	}
	if len(best) == 1 {
		return best[0]
	}
	return best[candidateRandIntn(len(best))]
}
