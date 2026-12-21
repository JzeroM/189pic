//go:build !unix

package umem

// alloc falls back to the Go heap where mmap guard pages are unavailable.
func alloc(size int64) ([]byte, func(), error) {
	if size <= 0 {
		return nil, func() {}, nil
	}
	buf := make([]byte, size)
	return buf, func() {}, nil
}
