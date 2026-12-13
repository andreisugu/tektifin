package blurhash

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestEncodeJPEGAndGradient(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 4),
				G: uint8(y * 2),
				B: 180,
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	h := EncodeBytes(buf.Bytes())
	// For 4x3 BlurHash: 1 (size) + 1 (maxAC) + 4 (DC) + 2*(11 AC) = 28 chars!
	if len(h) != 28 {
		t.Fatalf("expected 28-char 4x3 blurhash, got len=%d %q", len(h), h)
	}
	if h[0] != 'L' {
		// sizeFlag = (4-1) + (3-1)*9 = 21 -> alphabet[21] == 'L'
		t.Fatalf("expected size header 'L', got %q", h)
	}
	if EncodeBytes([]byte("not an image")) != "" {
		t.Fatalf("expected empty string on invalid image")
	}
}
