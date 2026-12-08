package linebridge

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
)

const (
	maxCodieImageBytes  = 1 << 20    // 1 MiB limit enforced by CODE27 /chat/turns
	targetReencodeBytes = 960 * 1024 // leave safe margin below 1 MiB
)

// NormalizeImageForCodie ensures an image downloaded from LINE is a valid JPEG/PNG
// within CODE27's 1 MiB upload limit, resizing and JPEG-compressing larger photos automatically.
func NormalizeImageForCodie(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errors.New("image data is empty")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("unsupported or corrupted image data")
	}
	if cfg.Width < 1 || cfg.Height < 1 {
		return nil, errors.New("invalid image dimensions")
	}
	if len(raw) <= maxCodieImageBytes && (format == "jpeg" || format == "png") && cfg.Width <= 4096 && cfg.Height <= 4096 {
		return raw, nil
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("failed to decode image for resizing")
	}
	type attempt struct {
		maxDim  int
		quality int
	}
	attempts := []attempt{
		{1280, 82},
		{1280, 70},
		{1024, 68},
		{800, 62},
		{640, 52},
		{480, 45},
	}
	for i, a := range attempts {
		dst := resizeImageBilinear(src, a.maxDim)
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: a.quality}); err != nil {
			return nil, err
		}
		limit := targetReencodeBytes
		if i == len(attempts)-1 {
			limit = maxCodieImageBytes
		}
		if buf.Len() <= limit {
			return buf.Bytes(), nil
		}
	}
	return nil, errors.New("image remains larger than 1 MiB after compression")
}

func resizeImageBilinear(src image.Image, maxDim int) *image.RGBA {
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	if srcW < 1 {
		srcW = 1
	}
	if srcH < 1 {
		srcH = 1
	}
	dstW, dstH := srcW, srcH
	if maxDim > 0 && (srcW > maxDim || srcH > maxDim) {
		if srcW >= srcH {
			dstW = maxDim
			dstH = max(1, (srcH*maxDim)/srcW)
		} else {
			dstH = maxDim
			dstW = max(1, (srcW*maxDim)/srcH)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := float64(y) * float64(srcH) / float64(dstH)
		y0 := int(sy)
		if y0 >= srcH {
			y0 = srcH - 1
		}
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dstW; x++ {
			sx := float64(x) * float64(srcW) / float64(dstW)
			x0 := int(sx)
			if x0 >= srcW {
				x0 = srcW - 1
			}
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			fx := sx - float64(x0)

			c00 := rgbaOverWhite(src.At(sb.Min.X+x0, sb.Min.Y+y0))
			c10 := rgbaOverWhite(src.At(sb.Min.X+x1, sb.Min.Y+y0))
			c01 := rgbaOverWhite(src.At(sb.Min.X+x0, sb.Min.Y+y1))
			c11 := rgbaOverWhite(src.At(sb.Min.X+x1, sb.Min.Y+y1))

			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy

			r := uint8(clamp255(float64(c00.R)*w00 + float64(c10.R)*w10 + float64(c01.R)*w01 + float64(c11.R)*w11))
			g := uint8(clamp255(float64(c00.G)*w00 + float64(c10.G)*w10 + float64(c01.G)*w01 + float64(c11.G)*w11))
			b := uint8(clamp255(float64(c00.B)*w00 + float64(c10.B)*w10 + float64(c01.B)*w01 + float64(c11.B)*w11))
			dst.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return dst
}

func rgbaOverWhite(c color.Color) color.RGBA {
	r, g, b, a := c.RGBA()
	if a == 0xffff {
		return color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 255}
	}
	inv := 0xffff - a
	outR := (r + inv) >> 8
	outG := (g + inv) >> 8
	outB := (b + inv) >> 8
	if outR > 255 {
		outR = 255
	}
	if outG > 255 {
		outG = 255
	}
	if outB > 255 {
		outB = 255
	}
	return color.RGBA{R: uint8(outR), G: uint8(outG), B: uint8(outB), A: 255}
}

func clamp255(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}
