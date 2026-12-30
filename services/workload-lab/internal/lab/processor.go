package lab

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
)

const (
	ModeStream   = "stream"
	ModeBuffered = "buffered"
)

// ResizeSyntheticPNG generates a checkerboard PNG, decodes it, resizes with nearest-neighbor, and re-encodes it.
func ResizeSyntheticPNG(width, height, targetW, targetH int) ([]byte, error) {
	if width <= 0 || height <= 0 || width > MaxImageDim || height > MaxImageDim {
		return nil, fmt.Errorf("source dimensions must be between 1 and %d", MaxImageDim)
	}
	if targetW <= 0 || targetH <= 0 || targetW > MaxImageDim || targetH > MaxImageDim {
		return nil, fmt.Errorf("target dimensions must be between 1 and %d", MaxImageDim)
	}

	src := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			shade := uint8(40)
			if ((x/16)+(y/16))%2 == 0 {
				shade = 220
			}
			src.SetNRGBA(x, y, color.NRGBA{R: shade, G: uint8((x * 255) / width), B: uint8((y * 255) / height), A: 255})
		}
	}

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, src); err != nil {
		return nil, fmt.Errorf("encode source png: %w", err)
	}
	decoded, err := png.Decode(bytes.NewReader(encoded.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("decode source png: %w", err)
	}

	dst := image.NewNRGBA(image.Rect(0, 0, targetW, targetH))
	srcBounds := decoded.Bounds()
	for y := range targetH {
		sy := srcBounds.Min.Y + (y*srcBounds.Dy())/targetH
		for x := range targetW {
			sx := srcBounds.Min.X + (x*srcBounds.Dx())/targetW
			dst.Set(x, y, decoded.At(sx, sy))
		}
	}

	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, fmt.Errorf("encode resized png: %w", err)
	}
	return out.Bytes(), nil
}

// Aggregate computes sum(0..items-1) either in O(1) memory ("stream") or by materializing the full slice ("buffered").
func Aggregate(items int, mode string) (int64, int, error) {
	if items <= 0 || items > MaxAggregateItems {
		return 0, 0, fmt.Errorf("items must be between 1 and %d", MaxAggregateItems)
	}
	var sum int64
	switch mode {
	case ModeStream:
		for i := range items {
			sum += int64(i)
		}
		return sum, items, nil
	case ModeBuffered:
		values := make([]int64, items)
		for i := range items {
			values[i] = int64(i)
		}
		for _, v := range values {
			sum += v
		}
		return sum, len(values), nil
	default:
		return 0, 0, fmt.Errorf("mode must be %q or %q", ModeStream, ModeBuffered)
	}
}
