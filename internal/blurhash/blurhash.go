package blurhash

import (
	"bytes"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
)

const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz#$%*+,-.:;=?@[]^_{|}~"

// maxDecodePixels caps the decoded size of one artwork file at 16 MP. A PNG or
// JPEG header may claim any dimensions, and the full-resolution decode happens
// before any downsampling, so an unbounded Decode is a decompression bomb that
// spikes RSS inside the 128 MiB container.
const maxDecodePixels = 16_000_000

// EncodeBytes decodes JPEG/PNG bytes and computes a compact Jellyfin-compatible BlurHash (4x3).
// Decodes transiently into a tiny 32x32 linear RGB sample grid so memory is immediately reclaimed.
// Artwork larger than 16 MP is skipped after reading only its header.
func EncodeBytes(raw []byte) string {
	hash, _, _ := EncodeBytesWithSize(raw)
	return hash
}

// EncodeBytesWithSize is EncodeBytes plus the pixel dimensions read from the
// SAME image.DecodeConfig header parse — no extra decode and no extra I/O.
// Width/height are returned whenever the header parse succeeds (even when the
// full decode is skipped by the 16 MP bomb guard or fails on corrupt pixel
// data), because the header dimensions are the best truthful value available;
// they are 0 only when the header itself cannot be parsed.
func EncodeBytesWithSize(raw []byte) (hash string, width, height int) {
	if len(raw) < 32 {
		return "", 0, 0
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", 0, 0
	}
	width, height = cfg.Width, cfg.Height
	if int64(cfg.Width)*int64(cfg.Height) > maxDecodePixels {
		return "", width, height
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil || img == nil {
		return "", width, height
	}
	return EncodeImage(img, 4, 3), width, height
}

// EncodeImage computes a standard RFC BlurHash with (xComp, yComp) components (typically 4x3).
func EncodeImage(img image.Image, xComp, yComp int) string {
	if xComp < 1 || xComp > 9 || yComp < 1 || yComp > 9 {
		return ""
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}

	// Downsample into at most 32x32 linear-RGB grid (~12 KiB stack/heap) for ultra-fast O(1) DCT.
	sw, sh := w, h
	if sw > 32 {
		sw = 32
	}
	if sh > 32 {
		sh = 32
	}
	lin := make([][3]float64, sw*sh)
	for y := 0; y < sh; y++ {
		srcY := b.Min.Y + (y*h)/sh
		for x := 0; x < sw; x++ {
			srcX := b.Min.X + (x*w)/sw
			r16, g16, b16, _ := img.At(srcX, srcY).RGBA()
			lin[y*sw+x] = [3]float64{
				srgbToLinear(float64(r16>>8) / 255.0),
				srgbToLinear(float64(g16>>8) / 255.0),
				srgbToLinear(float64(b16>>8) / 255.0),
			}
		}
	}

	factors := make([][3]float64, xComp*yComp)
	for j := 0; j < yComp; j++ {
		for i := 0; i < xComp; i++ {
			norm := 2.0
			if i == 0 && j == 0 {
				norm = 1.0
			}
			var r, g, bl float64
			for y := 0; y < sh; y++ {
				cy := math.Cos(math.Pi * float64(j) * float64(y) / float64(sh))
				rowOff := y * sw
				for x := 0; x < sw; x++ {
					basis := math.Cos(math.Pi*float64(i)*float64(x)/float64(sw)) * cy
					px := lin[rowOff+x]
					r += basis * px[0]
					g += basis * px[1]
					bl += basis * px[2]
				}
			}
			scale := norm / float64(sw*sh)
			factors[j*xComp+i] = [3]float64{r * scale, g * scale, bl * scale}
		}
	}

	dc := factors[0]
	ac := factors[1:]

	var out strings.Builder
	out.Grow(4 + 2*len(ac))

	sizeFlag := (xComp - 1) + (yComp-1)*9
	encode83(&out, sizeFlag, 1)

	var maxVal float64
	if len(ac) > 0 {
		var actualMax float64
		for _, f := range ac {
			for k := 0; k < 3; k++ {
				if v := math.Abs(f[k]); v > actualMax {
					actualMax = v
				}
			}
		}
		quantMax := int(math.Max(0, math.Min(82, math.Floor(actualMax*166-0.5))))
		maxVal = float64(quantMax+1) / 166.0
		encode83(&out, quantMax, 1)
	} else {
		maxVal = 1.0
		encode83(&out, 0, 1)
	}

	encode83(&out, encodeDC(dc[0], dc[1], dc[2]), 4)
	for _, f := range ac {
		encode83(&out, encodeAC(f[0], f[1], f[2], maxVal), 2)
	}
	return out.String()
}

func srgbToLinear(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func linearToSRGB(v float64) int {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	if v <= 0.0031308 {
		return int(math.Round(v * 12.92 * 255.0))
	}
	return int(math.Round((1.055*math.Pow(v, 1.0/2.4) - 0.055) * 255.0))
}

func signPow(v, exp float64) float64 {
	res := math.Pow(math.Abs(v), exp)
	if v < 0 {
		return -res
	}
	return res
}

func encodeDC(r, g, b float64) int {
	return (linearToSRGB(r) << 16) + (linearToSRGB(g) << 8) + linearToSRGB(b)
}

func encodeAC(r, g, b, maxVal float64) int {
	qr := int(math.Max(0, math.Min(18, math.Floor(signPow(r/maxVal, 0.5)*9+9.5))))
	qg := int(math.Max(0, math.Min(18, math.Floor(signPow(g/maxVal, 0.5)*9+9.5))))
	qb := int(math.Max(0, math.Min(18, math.Floor(signPow(b/maxVal, 0.5)*9+9.5))))
	return qr*19*19 + qg*19 + qb
}

func encode83(sb *strings.Builder, val, length int) {
	if val < 0 {
		val = 0
	}
	buf := make([]byte, length)
	for i := length - 1; i >= 0; i-- {
		buf[i] = alphabet[val%83]
		val /= 83
	}
	sb.Write(buf)
}
