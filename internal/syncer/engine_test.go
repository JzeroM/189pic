package syncer

import (
	"strings"
	"testing"
	"time"
)

func TestAllowedExt(t *testing.T) {
	cases := []struct {
		name string
		exts string
		want bool
	}{
		{"movie.mkv", "", true},
		{"movie.MKV", "mp4,mkv", true},
		{"movie.mp4", ".MP4;mkv", true},
		{"movie.txt", "mp4,mkv", false},
		{"noext", "", false},
		{"anything.bin", "*", true},
		{"动画 01.ts", "ts", true},
	}
	for _, c := range cases {
		if got := allowedExt(c.name, c.exts); got != c.want {
			t.Errorf("allowedExt(%q,%q) = %v, want %v", c.name, c.exts, got, c.want)
		}
	}
}

func TestIgnorable(t *testing.T) {
	for _, name := range []string{"a.cas", "A.CAS", ".hidden.mp4", "a.mp4.part", "x.tmp", "y.downloading"} {
		if !isIgnorable(name) {
			t.Errorf("%q should be ignored", name)
		}
	}
	for _, name := range []string{"a.mp4", "电影.mkv", "b.ts"} {
		if isIgnorable(name) {
			t.Errorf("%q should not be ignored", name)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:                       "0 B",
		1023:                    "1023 B",
		1024:                    "1.00 KiB",
		10478655095:             "9.76 GiB",
		1999 * 50 * 1024 * 1024: "97.61 GiB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateCron(t *testing.T) {
	valid := []string{"", "0 * * * *", "0 */6 * * *", "*/15 * * * *", "@daily", "30 2 * * *"}
	for _, expr := range valid {
		if err := ValidateCron(expr); err != nil {
			t.Errorf("ValidateCron(%q) = %v", expr, err)
		}
	}
	for _, expr := range []string{"not cron", "0 0 0 0 0 0 0"} {
		if err := ValidateCron(expr); err == nil {
			t.Errorf("ValidateCron(%q) unexpectedly valid", expr)
		}
	}
}

func TestActiveRunSnapshot(t *testing.T) {
	ar := &ActiveRun{JobName: "demo", Started: time.Now()}
	ar.setTotal(3)
	ar.setCurrent("a.mp4")
	ar.setProgress(42)
	ar.addResult("success", 100)
	ar.addResult("skipped", 50)
	ar.addResult("failed", 10)
	snap := ar.Snapshot()
	if snap.Total != 3 || snap.OK != 1 || snap.Skipped != 1 || snap.Failed != 1 {
		t.Fatalf("snapshot counters: %+v", snap)
	}
	if snap.Bytes != 100 || snap.Progress != 42 || snap.Current != "a.mp4" {
		t.Fatalf("snapshot fields: %+v", snap)
	}
	ar.setProgress(300)
	if ar.Snapshot().Progress != 100 {
		t.Fatalf("progress not clamped")
	}
}

func TestTriggerText(t *testing.T) {
	if triggerText("manual") != "手动" || !strings.Contains(triggerText("cron"), "定时") {
		t.Fatal("trigger text mismatch")
	}
}
