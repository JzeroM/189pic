package share

import (
	"testing"

	"github.com/JzeroM/189pic/internal/quark"
)

func makeCandidate(name string, size int64) plannedFile {
	return plannedFile{
		sf:      shareFile{entry: quark.ShareEntry{Name: name, Size: size}},
		desired: name,
	}
}

func TestQualityRankParsing(t *testing.T) {
	q2160 := qualityRankOf("Movie.2024.2160p.WEB-DL.H265.10bit.HDR10+.DDP5.1-GRP.mkv")
	if q2160.Resolution != 2160 || q2160.Source != 4 || q2160.BitDepth != 10 || q2160.HDR != 3 || q2160.Audio != 2 {
		t.Fatalf("2160 quality = %+v", q2160)
	}
	q1080 := qualityRankOf("Movie.2024.1080p.HDR.mkv")
	if q1080.Resolution != 1080 || q1080.HDR != 1 || q1080.BitDepth != 0 {
		t.Fatalf("1080 quality = %+v", q1080)
	}
	if q2160.compare(q1080) <= 0 {
		t.Fatal("2160p should beat 1080p")
	}
	qDV := qualityRankOf("Movie.1080p.DoVi.60fps.mkv")
	if qDV.HDR != 4 || qDV.FPS != 60 {
		t.Fatalf("DV quality = %+v", qDV)
	}
	qPlain := qualityRankOf("Movie.1080p.mkv")
	if qDV.compare(qPlain) <= 0 {
		t.Fatal("DV should beat plain HDR-less")
	}
	if qPlain.compare(qPlain) != 0 {
		t.Fatal("identical quality must compare equal")
	}
	// Same resolution, no other quality tokens: still comparable as equal.
	if qualityRankOf("E01.mp4").compare(qualityRankOf("E01.mkv")) != 0 {
		t.Fatal("no quality tokens must compare equal")
	}
}

func TestCompareCandidatesOrder(t *testing.T) {
	// 1. Quality beats size.
	small2160 := makeCandidate("E01.2160p.mp4", 100)
	big1080 := makeCandidate("E01.1080p.mp4", 900)
	if compareCandidates(small2160, big1080) <= 0 {
		t.Fatal("2160p smaller file must beat 1080p larger file")
	}
	// 2. Same quality: size beats extension priority.
	bigMKV := makeCandidate("E01.1080p.mkv", 900)
	smallMP4 := makeCandidate("E01.1080p.mp4", 100)
	if compareCandidates(bigMKV, smallMP4) <= 0 {
		t.Fatal("same quality larger mkv must beat smaller mp4")
	}
	// 3. Same quality and size: extension priority mp4 > mkv > ts.
	mp4 := makeCandidate("E01.1080p.mp4", 500)
	mkv := makeCandidate("E01.1080p.mkv", 500)
	ts := makeCandidate("E01.1080p.ts", 500)
	if compareCandidates(mp4, mkv) <= 0 {
		t.Fatal("mp4 must beat mkv at equal quality/size")
	}
	if compareCandidates(mkv, ts) <= 0 {
		t.Fatal("mkv must beat ts at equal quality/size")
	}
	// 4. Completely equal candidates compare 0.
	sameA := makeCandidate("E01.1080p.mp4", 500)
	sameB := makeCandidate("E01.1080p.mp4", 500)
	if compareCandidates(sameA, sameB) != 0 {
		t.Fatal("identical candidates must compare equal")
	}
}

func TestBestCandidateIndexRandomTieBreak(t *testing.T) {
	grp := []plannedFile{
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.1080p.mp4", 500),
	}
	old := candidateRandIntn
	defer func() { candidateRandIntn = old }()
	candidateRandIntn = func(n int) int { return n - 1 }
	if got := bestCandidateIndex(grp); got != 2 {
		t.Fatalf("random pick = %d, want 2", got)
	}
	candidateRandIntn = func(n int) int { return 0 }
	if got := bestCandidateIndex(grp); got != 0 {
		t.Fatalf("random pick = %d, want 0", got)
	}
	// Non-tied groups must not invoke randomness.
	candidateRandIntn = func(n int) int { t.Fatal("rand called for non-tied group"); return 0 }
	grp = []plannedFile{
		makeCandidate("E01.1080p.mp4", 500),
		makeCandidate("E01.2160p.mkv", 100),
	}
	if got := bestCandidateIndex(grp); got != 1 {
		t.Fatalf("quality pick = %d, want 1", got)
	}
}
