package media

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func encodeWatermarkPNG(t *testing.T, width, height, whiteBottom int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if y >= height-whiteBottom {
				img.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{20, 40, 60, 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStripBottomWhitePNG(t *testing.T) {
	input := encodeWatermarkPNG(t, 12, 20, 6)
	out, result, err := StripBottomWhitePNG(input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Width != 12 || result.Height != 14 || result.CroppedRows != 6 {
		t.Fatalf("result = %#v", result)
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dy() != 14 || decoded.Bounds().Dx() != 12 {
		t.Fatalf("decoded bounds = %v", decoded.Bounds())
	}
	r, g, b, a := decoded.At(0, 13).RGBA()
	if r == 0xffff && g == 0xffff && b == 0xffff && a == 0xffff {
		t.Fatalf("bottom row should be non-white pixel")
	}
}

func TestStripBottomWhitePNGLeavesUnchangedCases(t *testing.T) {
	noMargin := encodeWatermarkPNG(t, 8, 8, 0)
	out, result, err := StripBottomWhitePNG(noMargin)
	if err != nil || result.CroppedRows != 0 || !bytes.Equal(out, noMargin) {
		t.Fatalf("no-margin changed: %#v %v", result, err)
	}
	allWhite := encodeWatermarkPNG(t, 8, 8, 8)
	out, result, err = StripBottomWhitePNG(allWhite)
	if err != nil || result.CroppedRows != 0 || !bytes.Equal(out, allWhite) {
		t.Fatalf("all-white changed: %#v %v", result, err)
	}
}

func TestStripBottomWhitePNGRejectsNonPNG(t *testing.T) {
	if _, _, err := StripBottomWhitePNG([]byte("not a png")); err != ErrNotPNG {
		t.Fatalf("err = %v, want ErrNotPNG", err)
	}
}
