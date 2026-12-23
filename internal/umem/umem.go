// Package umem provides memory allocation that prefers the heap/mmap and knows
// the system's real free memory, so callers can decide to spill to disk before
// an OOM (upstream OpenList internal/mem: NewGuardedMemory + MemoryGrowCheck).
package umem

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// ErrNotEnoughMemory is returned when allocating would push free memory below
// the configured floor.
var ErrNotEnoughMemory = errors.New("可用内存不足")

// minFreeBytes is the safety floor: never consume the last bit of RAM.
// When SetMinFree was never called the floor adapts to the host (see
// effectiveFloor) — a fixed 256 MiB default refused EVERY allocation on
// small hosts (936 MB, ~291 MB available), forcing all buffers to disk.
var minFreeBytes uint64 = 256 << 20

// minFreeSet reports whether the floor was explicitly configured.
var minFreeSet bool

// SetMinFree sets the free-memory floor (bytes) used by GrowCheck.
func SetMinFree(bytes uint64) { minFreeBytes = bytes; minFreeSet = true }

// availableMem is swappable for tests.
var availableMem = readMemAvailable

// Available reports the system's currently available memory in bytes.
// It reads /proc/meminfo (MemAvailable) on Linux and falls back to a large
// value where the source is unavailable (allocation then relies on the caller's
// own budget).
func Available() uint64 { return availableMem() }

// GrowCheck reports whether growing by `need` bytes would leave at least the
// effective floor free. It mirrors upstream mem.MemoryGrowCheck.
func GrowCheck(need uint64) error {
	avail := Available()
	floor := effectiveFloor(avail)
	if avail < need || avail-need < floor {
		return ErrNotEnoughMemory
	}
	return nil
}

// effectiveFloor resolves the free-memory floor for a given MemAvailable.
// An explicit SetMinFree wins. Otherwise the floor adapts: 1/3 of what is
// currently available, clamped to [16 MiB, 256 MiB] — generous on big hosts,
// still leaves a real guardrail on a 1 GB VPS (where a fixed 256 MiB floor
// refused every allocation and pushed the whole pipeline to disk).
func effectiveFloor(avail uint64) uint64 {
	if minFreeSet {
		return minFreeBytes
	}
	f := avail / 3
	if f > 256<<20 {
		f = 256 << 20
	}
	if f < 16<<20 {
		f = 16 << 20
	}
	return f
}

// Alloc reserves `size` bytes, preferring mmap (guarded on unix) and refusing
// to allocate when real free memory would drop below the floor. The caller must
// invoke the returned free func. On ErrNotEnoughMemory the caller should spill
// to disk instead.
func Alloc(size int64) ([]byte, func(), error) {
	if size <= 0 {
		return nil, func() {}, nil
	}
	if err := GrowCheck(uint64(size)); err != nil {
		return nil, nil, err
	}
	return alloc(size)
}

// readMemAvailable parses MemAvailable from /proc/meminfo.
func readMemAvailable() uint64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return math_MaxUint64 // unknown: don't block allocation
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseUint(fields[1], 10, 64)
				if err == nil {
					return kb * 1024
				}
			}
		}
	}
	return math_MaxUint64
}

const math_MaxUint64 = ^uint64(0)
