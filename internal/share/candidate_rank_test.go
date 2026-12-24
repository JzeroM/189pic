package share

import (
	"testing"

	"github.com/JzeroM/189pic/internal/dedupe"
	"github.com/JzeroM/189pic/internal/quark"
)

func makeCandidate(name string, size int64) plannedFile {
	return plannedFile{
		sf:      shareFile{entry: quark.ShareEntry{Name: name, Size: size}},
		desired: name,
	}
}

func TestCompareCandidatesOrder(t *testing.T) {
	cfg := dedupe.Default()
	// 1. Quality beats size.
	if compareCandidates(cfg, true, makeCandidate("E01.2160p.mp4", 100), makeCandidate("E01.1080p.mp4", 900)) <= 0 {
		t.Fatal("2160p smaller file must beat 1080p larger file")
	}
	// 2. Same quality: size beats extension priority.
	if compareCandidates(cfg, false, makeCandidate("E01.1080p.mkv", 900), makeCandidate("E01.1080p.mp4", 100)) <= 0 {
		t.Fatal("same quality larger mkv must beat smaller mp4")
	}
	// 3. Same quality and size: extension priority only when not skipping.
	mp4 := makeCandidate("E01.1080p.mp4", 500)
	mkv := makeCandidate("E01.1080p.mkv", 500)
	if compareCandidates(cfg, false, mp4, mkv) <= 0 {
		t.Fatal("mp4 must beat mkv at equal quality/size")
	}
	if compareCandidates(cfg, true, mp4, mkv) != 0 {
		t.Fatal("skipExtension must ignore extension priority")
	}
	// 4. Custom config byte direction.
	cfg.ByteOrder = "asc"
	if compareCandidates(cfg, true, makeCandidate("E01.1080p.mp4", 500), makeCandidate("E01.1080p.mp4", 100)) >= 0 {
		t.Fatal("asc byte order must prefer smaller file")
	}
}

func TestBestCandidateIndexRandomTieBreak(t *testing.T) {
	cfg := dedupe.Default()
	grp := []plannedFile{
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.1080p.mp4", 500),
	}
	old := candidateRandIntn
	defer func() { candidateRandIntn = old }()
	candidateRandIntn = func(n int) int { return n - 1 }
	if got := bestCandidateIndex(cfg, true, grp); got != 2 {
		t.Fatalf("random pick = %d, want 2", got)
	}
	candidateRandIntn = func(n int) int { return 0 }
	if got := bestCandidateIndex(cfg, true, grp); got != 0 {
		t.Fatalf("random pick = %d, want 0", got)
	}
	candidateRandIntn = func(n int) int { t.Fatal("rand called for non-tied group"); return 0 }
	grp = []plannedFile{
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.2160p.mkv", 100),
	}
	if got := bestCandidateIndex(cfg, true, grp); got != 1 {
		t.Fatalf("quality pick = %d, want 1", got)
	}
}
