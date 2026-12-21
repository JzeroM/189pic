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
