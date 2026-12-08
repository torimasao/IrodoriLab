package linebridge

import (
	"bytes"
	"crypto/rand"
	"image"
	"image/color"
	"image/png"
	"testing"

	"irodori-lab/internal/codie"
)

func TestNormalizeImageForCodiePassThroughSmallPNG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: 255, G: 120, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	out, err := NormalizeImageForCodie(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, buf.Bytes()) {
		t.Fatalf("expected small PNG to pass through untouched")
	}
}

func TestNormalizeImageForCodieResizesLargeImage(t *testing.T) {
	const w, h = 1600, 1200
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	_, _ = rand.Read(img.Pix)
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var rawBuf bytes.Buffer
	if err := png.Encode(&rawBuf, img); err != nil {
		t.Fatal(err)
	}
	if rawBuf.Len() <= maxCodieImageBytes {
		t.Fatalf("test fixture too small: %d bytes", rawBuf.Len())
	}

	out, err := NormalizeImageForCodie(rawBuf.Bytes())
	if err != nil {
		t.Fatalf("NormalizeImageForCodie failed: %v", err)
	}
	if len(out) > maxCodieImageBytes {
		t.Fatalf("normalized image still exceeds 1 MiB: %d bytes", len(out))
	}
	mimeType, _, err := codie.ImageType(out)
	if err != nil || mimeType != "image/jpeg" {
		t.Fatalf("expected valid JPEG from codie.ImageType, got mime=%q err=%v", mimeType, err)
	}
}

func TestNormalizeImageForCodieInvalidBytes(t *testing.T) {
	if _, err := NormalizeImageForCodie([]byte("not an image")); err == nil {
		t.Fatal("expected error for non-image bytes")
	}
}
