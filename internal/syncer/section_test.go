package syncer

import (
	"bytes"
	"io"
	"testing"

	"github.com/JzeroM/189pic/internal/umem"
)

// TestStreamSectionReaderSlices: the section reader hands out sequential
// slices that, concatenated, equal the source stream (the property that keeps
// the CAS digests identical to a sequential hash).
func TestStreamSectionReaderSlices(t *testing.T) {
	umem.SetMinFree(1)
	payload := make([]byte, 10*1024+777) // 3+ slices of 4 KiB + tail
	for i := range payload {
		payload[i] = byte(i * 17)
	}
	store := newBlockStore(1<<20, t.TempDir())
	defer store.Close()

	ssr := newStreamSectionReader(bytes.NewReader(payload), store)
	const seg = 4 * 1024
	var out []byte
	for off := 0; off < len(payload); off += seg {
		n := seg
		if off+n > len(payload) {
			n = len(payload) - off
		}
		blk, err := ssr.Next(int64(n))
		if err != nil {
			t.Fatalf("next: %v", err)
		}
		b, _ := io.ReadAll(blk.Reader())
		out = append(out, b...)
		store.Put(blk) // free/reuse like FreeSectionReader
	}
	if !bytes.Equal(out, payload) {
		t.Fatalf("sliced stream != source (%d vs %d bytes)", len(out), len(payload))
	}
}

// TestStreamSectionReaderReusesBlocks: freed blocks are reused across Next
// calls (FreeSectionReader semantics), so the store never grows unbounded.
func TestStreamSectionReaderReusesBlocks(t *testing.T) {
	umem.SetMinFree(1)
	payload := bytes.Repeat([]byte("x"), 6*1024)
	store := newBlockStore(1<<20, t.TempDir())
	defer store.Close()
	ssr := newStreamSectionReader(bytes.NewReader(payload), store)

	b1, err := ssr.Next(2048)
	if err != nil {
		t.Fatal(err)
	}
	store.Put(b1)
	b2, err := ssr.Next(2048)
	if err != nil {
		t.Fatal(err)
	}
	store.Put(b2)
	if store.Spilled() {
		t.Fatal("small in-memory slicing must not spill")
	}
}
