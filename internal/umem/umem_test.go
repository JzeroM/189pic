package umem

import "testing"

func TestAvailableNonZero(t *testing.T) {
	if Available() == 0 {
		t.Fatal("available memory should not be zero")
	}
}

func TestGrowCheck(t *testing.T) {
	old := minFreeBytes
	defer func() { minFreeBytes = old }()

	SetMinFree(1 << 62) // absurd floor: must refuse
	if err := GrowCheck(1); err == nil {
		t.Fatal("expected ErrNotEnoughMemory with huge floor")
	}
	SetMinFree(1) // tiny floor: must allow a small alloc
	if err := GrowCheck(4096); err != nil {
		t.Fatalf("small grow should pass: %v", err)
	}
}

func TestAllocFree(t *testing.T) {
	old := minFreeBytes
	SetMinFree(1)
	defer func() { minFreeBytes = old }()

	buf, free, err := Alloc(64 * 1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(buf) != 64*1024 {
		t.Fatalf("len = %d", len(buf))
	}
	// writable across the region (guard pages are outside the usable slice)
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = 0xAB
	}
	if buf[0] != 0xAB {
		t.Fatal("buffer not writable")
	}
	last := (len(buf) - 1) &^ 4095
	if buf[last] != 0xAB {
		t.Fatal("buffer not writable near end")
	}
	free()
}

func TestAllocRejectsWhenLowMem(t *testing.T) {
	old := minFreeBytes
	SetMinFree(1 << 62)
	defer func() { minFreeBytes = old }()
	if _, _, err := Alloc(1024); err == nil {
		t.Fatal("Alloc must refuse when memory is low (caller spills to disk)")
	}
}

// withAdaptiveFloor switches to the adaptive (never-SetMinFree) mode for one
// test and restores the explicit state afterwards.
func withAdaptiveFloor(t *testing.T) {
	t.Helper()
	oldVal, oldSet := minFreeBytes, minFreeSet
	minFreeSet = false
	t.Cleanup(func() { minFreeBytes, minFreeSet = oldVal, oldSet })
}

// TestEffectiveFloorAdaptive: 未显式配置时地板按可用内存 1/3 自适应，
// 收敛到 [16 MiB, 256 MiB]——256 MiB 的固定地板在 936 MB 小机上把所有
// 分配拒到磁盘（anon-rss 到 400 MB 就被宿主 OOM 杀）。
func TestEffectiveFloorAdaptive(t *testing.T) {
	withAdaptiveFloor(t)
	cases := []struct{ avail, want uint64 }{
		{300 << 20, 100 << 20}, // 1/3
		{9 << 20, 16 << 20},    // 下限 16 MiB
		{3 << 30, 256 << 20},   // 上限 256 MiB（大内存主机）
	}
	for _, c := range cases {
		if got := effectiveFloor(c.avail); got != c.want {
			t.Fatalf("effectiveFloor(avail=%d MiB) = %d MiB, want %d MiB", c.avail>>20, got>>20, c.want>>20)
		}
	}
}

// TestGrowCheckAdaptiveFloor: 自适应地板下，可用 300 MiB 时 50 MiB 的分配
// 应当放行（旧固定地板会拒绝并把整条流水线推到磁盘）。
func TestGrowCheckAdaptiveFloor(t *testing.T) {
	withAdaptiveFloor(t)
	old := availableMem
	defer func() { availableMem = old }()
	availableMem = func() uint64 { return 300 << 20 }

	if err := GrowCheck(50 << 20); err != nil {
		t.Fatalf("50 MiB grow should pass with adaptive floor: %v", err)
	}
	if err := GrowCheck(250 << 20); err == nil {
		t.Fatal("250 MiB grow must be refused to keep the 1/3 guardrail")
	}

	// 显式 SetMinFree 仍然优先于自适应值
	SetMinFree(1 << 62)
	defer func() { minFreeSet = false }()
	if err := GrowCheck(50 << 20); err == nil {
		t.Fatal("explicit huge floor must refuse")
	}
}
