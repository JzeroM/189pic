package wash

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// 断点续传：从 washed 流的任意偏移续读，拼接「前半段 + 续读」必须等于
// 一次读完的完整洗码流（源 + 时间戳尾）。
func TestResumeReaderMatchesFullStream(t *testing.T) {
	const srcSize = 5000
	src := make([]byte, srcSize)
	for i := range src {
		src[i] = byte(i*17 + 3)
	}
	plan, err := NewPlan(srcSize, "movie.mkv", 1, MinTailBytes+128, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	full, err := io.ReadAll(NewReader(bytes.NewReader(src), plan))
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(full)) != plan.FinalSize {
		t.Fatalf("full stream = %d bytes, want %d", len(full), plan.FinalSize)
	}

	// 覆盖三种偏移：源体中段、源末尾（进入尾段）、尾段中段
	offsets := []int64{0, 1, 1024, srcSize - 1, srcSize, srcSize + 5, int64(len(full)) - 1, int64(len(full))}
	for _, off := range offsets {
		var got []byte
		if off > 0 {
			got = append(got, full[:off]...)
		}
		// 续读时源从与 off 对应的位置提供（尾段完全来自计划，源已耗尽）
		srcFrom := off
		if srcFrom > srcSize {
			srcFrom = srcSize
		}
		r := ResumeReader(bytes.NewReader(src[srcFrom:]), plan, off)
		rest, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("offset %d: %v", off, err)
		}
		got = append(got, rest...)
		if !bytes.Equal(got, full) {
			t.Fatalf("offset %d: resumed stream differs (got %d bytes, want %d)",
				off, len(got), len(full))
		}
	}
}

// 源已全部读完（只差尾段）时，续读只需空源即可补齐尾段。
func TestResumeReaderTailOnly(t *testing.T) {
	const srcSize = 2048
	plan, err := NewPlan(srcSize, "x.mkv", 1, MinTailBytes, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	r := ResumeReader(bytes.NewReader(nil), plan, srcSize)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plan.Tail) {
		t.Fatalf("tail-only resume = %d bytes, want %d", len(got), len(plan.Tail))
	}
}
