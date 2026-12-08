package codie

import (
	"bytes"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
)

// ImageType detects JPEG or PNG image dimensions and returns content type and filename.
func ImageType(b []byte) (string, string, error) {
	cfg, format, e := image.DecodeConfig(bytes.NewReader(b))
	if e != nil {
		return "", "", errors.New("image must contain a valid JPEG or PNG")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 {
		return "", "", errors.New("unsupported image dimensions")
	}
	switch format {
	case "jpeg":
		return "image/jpeg", "screen.jpg", nil
	case "png":
		return "image/png", "screen.png", nil
	}
	return "", "", errors.New("unsupported image format")
}
