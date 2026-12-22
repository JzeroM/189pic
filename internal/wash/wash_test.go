package wash

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

func TestFormatStampBeijing(t *testing.T) {
	utc := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	if got := FormatStamp(utc); got != "2026-12-22 15:30:45" {
		t.Fatalf("FormatStamp = %q", got)
	}
	// Crossing midnight in Beijing.
	late := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	if got := FormatStamp(late); got != "2027-01-01 00:00:00" {
		t.Fatalf("year boundary = %q", got)
	}
	// A time already in UTC+8 keeps the same wall clock.
	cst := time.FixedZone("CST", 8*3600)
	if got := FormatStamp(time.Date(2026, 6, 1, 9, 8, 7, 0, cst)); got != "2026-06-01 09:08:07" {
		t.Fatalf("cst input = %q", got)
	}
}

func TestNewPlanValidation(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	if _, err := NewPlan(100, "a.mkv", 1, MinTailBytes-1, now); err == nil {
		t.Fatal("tail below minimum must fail")
	}
	if _, err := NewPlan(100, "a.mkv", 1, MaxTailBytes+1, now); err == nil {
		t.Fatal("tail above maximum must fail")
	}
	if _, err := NewPlan(-1, "a.mkv", 1, DefaultTailBytes, now); err == nil {
		t.Fatal("negative source size must fail")
	}
	plan, err := NewPlan(100, "a.mkv", 1, MinTailBytes, now)
	if err != nil {
		t.Fatal(err)
	}
	if plan.FinalSize != 100+MinTailBytes || len(plan.Tail) != int(MinTailBytes) {
		t.Fatalf("plan = %+v", plan)
	}
	if string(plan.Tail) != "2026-12-22 15:30:45" {
		t.Fatalf("minimum tail = %q", plan.Tail)
	}
}

func TestPlanDeterministicAndUnique(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	p1, err := NewPlan(12345, "movie.mkv", 1700000000000, DefaultTailBytes, now)
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := NewPlan(12345, "movie.mkv", 1700000000000, DefaultTailBytes, now)
	if !bytes.Equal(p1.Tail, p2.Tail) || p1.Stamp != p2.Stamp {
		t.Fatal("same inputs must produce the same tail")
	}
	if p1.FinalSize != 12345+DefaultTailBytes {
		t.Fatalf("final size = %d", p1.FinalSize)
	}
	if string(p1.Tail[:MinTailBytes]) != "2026-12-22 15:30:45" {
		t.Fatalf("stamp prefix = %q", p1.Tail[:MinTailBytes])
	}
	// Different name, time, size or mtime must produce a different tail.
	p3, _ := NewPlan(12345, "other.mkv", 1700000000000, DefaultTailBytes, now)
	p4, _ := NewPlan(12345, "movie.mkv", 1700000000000, DefaultTailBytes, now.Add(time.Second))
	p5, _ := NewPlan(12345, "movie.mkv", 1700000000001, DefaultTailBytes, now)
	p6, _ := NewPlan(12346, "movie.mkv", 1700000000000, DefaultTailBytes, now)
	for _, p := range []*Plan{p3, p4, p5, p6} {
		if bytes.Equal(p.Tail, p1.Tail) {
			t.Fatalf("expected distinct tail for %+v", p)
		}
	}
}

func TestReaderPassesSourceAndAppendsTail(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	src := []byte("original video payload 0123456789")
	plan, err := NewPlan(int64(len(src)), "movie.mkv", 42, 64, now)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte(nil), src...), plan.Tail...)
	if len(want) != int(plan.FinalSize) {
		t.Fatalf("want len %d != FinalSize %d", len(want), plan.FinalSize)
	}
	for _, chunk := range []int{1, 2, 3, 7, 19, 31, 64, 77, 4096} {
		r := NewReader(bytes.NewReader(src), plan)
		var out []byte
		buf := make([]byte, chunk)
		for {
			n, err := r.Read(buf)
			out = append(out, buf[:n]...)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("chunk %d read: %v", chunk, err)
			}
		}
		if !bytes.Equal(out, want) {
			t.Fatalf("chunk %d output mismatch (%d bytes)", chunk, len(out))
		}
	}
	// The source is a byte-exact prefix of the washed output.
	if !bytes.Equal(want[:len(src)], src) {
		t.Fatal("source bytes must be passed through unchanged")
	}
}

func TestReaderRejectsShortSource(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	plan, _ := NewPlan(100, "movie.mkv", 1, 64, now)
	r := NewReader(bytes.NewReader(make([]byte, 50)), plan)
	_, err := io.ReadAll(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want unexpected EOF", err)
	}
}

func TestReaderZeroSourceSize(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 45, 0, time.UTC)
	plan, err := NewPlan(0, "empty.mkv", 0, MinTailBytes, now)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(NewReader(bytes.NewReader(nil), plan))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(plan.Tail) {
		t.Fatalf("out = %q", out)
	}
}
