package media

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/png"
)

const maxWatermarkPixels = 40_000_000

var (
	ErrNotPNG        = errors.New("image must be a PNG")
	ErrImageTooLarge = errors.New("image dimensions exceed the local watermark limit")
)

// WatermarkResult describes the local bottom-margin crop.
type WatermarkResult struct {
	Width       int `json:"width"`
	Height      int `json:"height"`
	CroppedRows int `json:"cropped_rows"`
}

// StripBottomWhitePNG removes trailing rows that are entirely opaque white.
// It is deliberately local and deterministic: no upstream call, no account
// selection, no credit spend. Non-PNG input is rejected.
func StripBottomWhitePNG(data []byte) ([]byte, WatermarkResult, error) {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")) {
		return nil, WatermarkResult{}, ErrNotPNG
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, WatermarkResult{}, ErrNotPNG
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width*config.Height > maxWatermarkPixels {
		return nil, WatermarkResult{}, ErrImageTooLarge
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, WatermarkResult{}, ErrNotPNG
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(canvas, canvas.Bounds(), decoded, bounds.Min, draw.Src)

	lastNonWhite := -1
	for y := height - 1; y >= 0 && lastNonWhite < 0; y-- {
		for x := 0; x < width; x++ {
			offset := canvas.PixOffset(x, y)
			if canvas.Pix[offset] != 0xff || canvas.Pix[offset+1] != 0xff ||
				canvas.Pix[offset+2] != 0xff || canvas.Pix[offset+3] != 0xff {
				lastNonWhite = y
				break
			}
		}
	}
	if lastNonWhite < 0 || lastNonWhite == height-1 {
		return data, WatermarkResult{Width: width, Height: height}, nil
	}
	cropped := image.NewNRGBA(image.Rect(0, 0, width, lastNonWhite+1))
	draw.Draw(cropped, cropped.Bounds(), canvas, image.Point{}, draw.Src)
	var out bytes.Buffer
	if err := png.Encode(&out, cropped); err != nil {
		return nil, WatermarkResult{}, err
	}
	return out.Bytes(), WatermarkResult{
		Width: width, Height: lastNonWhite + 1, CroppedRows: height - (lastNonWhite + 1),
	}, nil
}
