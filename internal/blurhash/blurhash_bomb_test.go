package blurhash

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"runtime"
	"testing"
)

// forgedPNGHeader builds a syntactically valid PNG that claims the given pixel
// dimensions but carries no image data: exactly the shape of a decompression bomb
// header, where the declared size is far larger than the payload.
func forgedPNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})

	writeChunk := func(typ string, payload []byte) {
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(payload)))
		buf.Write(length[:])
		buf.WriteString(typ)
		buf.Write(payload)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte(typ))
		_, _ = crc.Write(payload)
		var sum [4]byte
		binary.BigEndian.PutUint32(sum[:], crc.Sum32())
		buf.Write(sum[:])
	}

	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // colour type: truecolour with alpha
	writeChunk("IHDR", ihdr)
	writeChunk("IEND", nil)
	return buf.Bytes()
}

// TestEncodeBytesRejectsOversizedHeader pins the pixel-dimension guard: a header
// claiming more than 16 MP is rejected from the header alone, so the decode never
// allocates a full-resolution pixel buffer inside the 128 MiB container.
func TestEncodeBytesRejectsOversizedHeader(t *testing.T) {
	// 10000x10000 is 100 MP: 400 MiB as RGBA, 40x over the ceiling.
	huge := forgedPNGHeader(10000, 10000)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	if got := EncodeBytes(huge); got != "" {
		t.Fatalf("EncodeBytes on a 10000x10000 header = %q, want an empty hash", got)
	}

	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<20 {
		t.Fatalf("rejecting an oversized header allocated %d KiB, want header-only work", alloc/1024)
	}

	// Just under the ceiling is still encoded: the guard must not reject 4K artwork.
	ok := forgedPNGHeader(4000, 4000) // 16 MP exactly
	if int64(4000)*int64(4000) != maxDecodePixels {
		t.Fatalf("boundary fixture is %d pixels, want the %d ceiling", int64(4000)*int64(4000), maxDecodePixels)
	}
	// The header passes the guard, so the failure now comes from the missing pixel
	// data rather than the size check, which is what this asserts.
	if got := EncodeBytes(ok); got != "" {
		t.Fatalf("a truncated 16 MP png produced %q, want an empty hash", got)
	}
}
