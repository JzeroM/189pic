//go:build unix

package umem

import "golang.org/x/sys/unix"

const pageSize = 4096

// alloc maps `size` bytes with guard pages at both ends (upstream
// NewGuardedMemory): an overrun faults instead of silently corrupting a
// neighbour. Returns the usable slice and a free func.
func alloc(size int64) ([]byte, func(), error) {
	if size <= 0 {
		return nil, func() {}, nil
	}
	usable := roundUp(size, pageSize)
	total := usable + 2*pageSize
	raw, err := unix.Mmap(-1, 0, int(total), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return nil, nil, err
	}
	_ = unix.Mprotect(raw[:pageSize], unix.PROT_NONE)       // lower guard
	_ = unix.Mprotect(raw[total-pageSize:], unix.PROT_NONE) // upper guard
	free := func() { _ = unix.Munmap(raw) }
	return raw[pageSize : pageSize+size], free, nil
}

func roundUp(n, align int64) int64 {
	return (n + align - 1) &^ (align - 1)
}
