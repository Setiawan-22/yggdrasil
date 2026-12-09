package storage

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
)

const (
	defaultThumbMaxWidth  = 320
	defaultThumbMaxHeight = 320
	maxThumbSourceBytes   = 20 << 20   // 20 MiB
	maxThumbSourcePixels  = 25_000_000 // prevents PNG/JPEG decompression bombs
	defaultJPEGQuality    = 85
)

// IsSupportedThumbnailMIME reports whether mimeType can be converted to an
// image thumbnail by GenerateThumbnail.
func IsSupportedThumbnailMIME(mimeType string) bool {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(mimeType)), ";")
	base = strings.TrimSpace(base)
	return base == "image/png" || base == "image/jpeg" || base == "image/jpg"
}

// GenerateThumbnail safely decodes a PNG/JPEG image from r (rejecting oversized
// dimensions before decoding pixels), resizes it preserving aspect ratio to fit
// within maxWidth x maxHeight, and returns encoded thumbnail bytes and MIME type.
func GenerateThumbnail(r io.Reader, mimeType string, maxWidth, maxHeight int) ([]byte, string, error) {
	if r == nil {
		return nil, "", errors.New("storage: thumbnail reader is nil")
	}
	if !IsSupportedThumbnailMIME(mimeType) {
		return nil, "", fmt.Errorf("storage: unsupported thumbnail mime type %q", mimeType)
	}
	if maxWidth <= 0 {
		maxWidth = defaultThumbMaxWidth
	}
	if maxHeight <= 0 {
		maxHeight = defaultThumbMaxHeight
	}

	raw, err := io.ReadAll(io.LimitReader(r, maxThumbSourceBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("storage: read thumbnail input: %w", err)
	}
	if int64(len(raw)) > maxThumbSourceBytes {
		return nil, "", fmt.Errorf("storage: source image exceeds %d bytes", maxThumbSourceBytes)
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("storage: decode image config: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", errors.New("storage: image has non-positive dimensions")
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxThumbSourcePixels {
		return nil, "", fmt.Errorf("storage: image resolution %dx%d exceeds safety cap", cfg.Width, cfg.Height)
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("storage: decode image: %w", err)
	}

	targetW, targetH := fitBox(cfg.Width, cfg.Height, maxWidth, maxHeight)
	resized := resizeBilinear(src, targetW, targetH)

	var out bytes.Buffer
	if format == "jpeg" {
		if err := jpeg.Encode(&out, resized, &jpeg.Options{Quality: defaultJPEGQuality}); err != nil {
			return nil, "", fmt.Errorf("storage: encode jpeg thumbnail: %w", err)
		}
		return out.Bytes(), "image/jpeg", nil
	}

	if err := png.Encode(&out, resized); err != nil {
		return nil, "", fmt.Errorf("storage: encode png thumbnail: %w", err)
	}
	return out.Bytes(), "image/png", nil
}

func fitBox(w, h, maxW, maxH int) (int, int) {
	if w <= maxW && h <= maxH {
		return w, h
	}
	scaleW := float64(maxW) / float64(w)
	scaleH := float64(maxH) / float64(h)
	scale := min(scaleW, scaleH)

	nw := max(1, int(float64(w)*scale+0.5))
	nh := max(1, int(float64(h)*scale+0.5))
	return nw, nh
}

func resizeBilinear(src image.Image, dstW, dstH int) *image.NRGBA {
	srcBounds := src.Bounds()
	srcW := srcBounds.Dx()
	srcH := srcBounds.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW == 0 || srcH == 0 {
		return dst
	}

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*float64(srcH)/float64(dstH) - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := min(int(sy), srcH-1)
		y1 := min(y0+1, srcH-1)
		fy := sy - float64(y0)
		if fy < 0 {
			fy = 0
		}

		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*float64(srcW)/float64(dstW) - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := min(int(sx), srcW-1)
			x1 := min(x0+1, srcW-1)
			fx := sx - float64(x0)
			if fx < 0 {
				fx = 0
			}

			c00 := color.NRGBAModel.Convert(src.At(srcBounds.Min.X+x0, srcBounds.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(srcBounds.Min.X+x1, srcBounds.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(srcBounds.Min.X+x0, srcBounds.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(srcBounds.Min.X+x1, srcBounds.Min.Y+y1)).(color.NRGBA)

			dst.SetNRGBA(x, y, color.NRGBA{
				R: interpChannel(c00.R, c10.R, c01.R, c11.R, fx, fy),
				G: interpChannel(c00.G, c10.G, c01.G, c11.G, fx, fy),
				B: interpChannel(c00.B, c10.B, c01.B, c11.B, fx, fy),
				A: interpChannel(c00.A, c10.A, c01.A, c11.A, fx, fy),
			})
		}
	}
	return dst
}

func interpChannel(c00, c10, c01, c11 uint8, fx, fy float64) uint8 {
	top := float64(c00)*(1-fx) + float64(c10)*fx
	bottom := float64(c01)*(1-fx) + float64(c11)*fx
	v := top*(1-fy) + bottom*fy
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}
