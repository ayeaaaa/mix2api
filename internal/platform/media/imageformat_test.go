package media

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testBMP(width, height, bpp int, alpha byte) []byte {
	rowSize := ((bpp*width + 31) / 32) * 4
	pixelBytes := rowSize * height
	const offset = 54
	data := make([]byte, offset+pixelBytes)
	copy(data, "BM")
	binary.LittleEndian.PutUint32(data[2:], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[10:], offset)
	binary.LittleEndian.PutUint32(data[14:], 40)
	binary.LittleEndian.PutUint32(data[18:], uint32(width))
	binary.LittleEndian.PutUint32(data[22:], uint32(height))
	binary.LittleEndian.PutUint16(data[26:], 1)
	binary.LittleEndian.PutUint16(data[28:], uint16(bpp))
	binary.LittleEndian.PutUint32(data[34:], uint32(pixelBytes))
	bytesPerPixel := bpp / 8
	for y := 0; y < height; y++ {
		base := offset + y*rowSize
		for x := 0; x < width; x++ {
			pos := base + x*bytesPerPixel
			data[pos] = 0
			data[pos+1] = 0
			data[pos+2] = 255
			if bytesPerPixel == 4 {
				data[pos+3] = alpha
			}
		}
	}
	return data
}

func forceImageFormatConverter(t *testing.T, kind string) {
	t.Helper()
	imageFormatConverterForTest = func() string { return kind }
	t.Cleanup(func() { imageFormatConverterForTest = nil })
}

func TestImageMagickPolicyHardensExternalConversion(t *testing.T) {
	dir := t.TempDir()
	policyDir, err := imageMagickPolicyDir(dir)
	if err != nil {
		t.Fatalf("policy dir: %v", err)
	}
	policy, err := os.ReadFile(filepath.Join(policyDir, "policy.xml"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	text := string(policy)
	for _, marker := range []string{
		`domain="delegate" rights="none"`,
		`domain="coder" rights="none"`,
		`MSL`, `URL`, `HTTP`, `@*`,
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("policy missing %q: %s", marker, text)
		}
	}
	env := imageMagickEnv(policyDir)
	found := false
	for _, entry := range env {
		if entry == "MAGICK_CONFIGURE_PATH="+policyDir {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("MAGICK_CONFIGURE_PATH not set to %q: %v", policyDir, env)
	}
}

func TestImageFormatPolicyNormalization(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ImageFormatPolicyAuto},
		{"AUTO", ImageFormatPolicyAuto},
		{" auto ", ImageFormatPolicyAuto},
		{"bogus", ImageFormatPolicyAuto},
		{"off", ImageFormatPolicyOff},
		{"png", ImageFormatPolicyPNG},
		{"jpeg", ImageFormatPolicyJPEG},
	} {
		if got := NormalizeImageFormatPolicy(tc.in); got != tc.want {
			t.Fatalf("policy %q = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, value := range []string{"off", "png", "jpeg", "auto"} {
		if !ValidImageFormatPolicy(value) {
			t.Fatalf("%q should be a valid policy", value)
		}
	}
	if ValidImageFormatPolicy("bogus") {
		t.Fatal("bogus policy accepted")
	}
	if DefaultConfig().ImageFormatPolicy != ImageFormatPolicyAuto {
		t.Fatalf("default policy = %q", DefaultConfig().ImageFormatPolicy)
	}
}

func TestImageFormatDetection(t *testing.T) {
	samples := []struct {
		format string
		mime   string
		data   []byte
	}{
		{"png", "image/png", []byte("\x89PNG\r\n\x1a\n")},
		{"jpeg", "image/jpeg", []byte("\xff\xd8\xff\xe0")},
		{"gif", "image/gif", []byte("GIF89a")},
		{"webp", "image/webp", append([]byte("RIFF\x00\x00\x00\x00WEBP"), make([]byte, 8)...)},
		{"bmp", "image/bmp", testBMP(2, 2, 24, 0)},
		{"tiff", "image/tiff", append([]byte("II*\x00"), make([]byte, 32)...)},
		{"avif", "image/avif", append([]byte("\x00\x00\x00\x18ftypavif"), make([]byte, 32)...)},
		{"heic", "image/heic", append([]byte("\x00\x00\x00\x18ftypheic"), make([]byte, 32)...)},
		{"jp2", "image/jp2", append([]byte("\x00\x00\x00\x0cjP  \r\n\x87\n"), make([]byte, 32)...)},
		{"ico", "image/x-icon", append([]byte("\x00\x00\x01\x00"), make([]byte, 32)...)},
		{"tga", "image/x-tga", append(make([]byte, 32), []byte("TRUEVISION-XFILE.\x00")...)},
		{"svg", "image/svg+xml", []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
	}
	for _, sample := range samples {
		if got := DetectImageFormat(sample.data); got != sample.format {
			t.Fatalf("%s detection = %q", sample.format, got)
		}
		if got := ImageMIMEForFormat(sample.format); got != sample.mime {
			t.Fatalf("%s mime = %q, want %q", sample.format, got, sample.mime)
		}
	}
	if got := DetectImageFormat(nil); got != "" {
		t.Fatalf("empty detection = %q", got)
	}
	if got := DetectImageFormat([]byte("not an image")); got != "" {
		t.Fatalf("unknown detection = %q", got)
	}
}

func TestImageFormatPassthrough(t *testing.T) {
	pngBytes := []byte("\x89PNG\r\n\x1a\nnot-a-full-png")
	jpegBytes := []byte("\xff\xd8\xffnot-a-full-jpeg")
	gifBytes := []byte("GIF89a-not-a-full-gif")
	webpBytes := append([]byte("RIFF\x00\x00\x00\x00WEBP"), []byte("not-a-full-webp")...)
	for _, tc := range []struct {
		data []byte
		mime string
	}{
		{pngBytes, "image/png"},
		{jpegBytes, "image/jpeg"},
		{gifBytes, "image/gif"},
		{webpBytes, "image/webp"},
	} {
		for _, policy := range []string{"auto", "png", "jpeg"} {
			out, mime, err := NormalizeImage(tc.data, policy)
			if err != nil {
				t.Fatalf("policy %s passthrough %s: %v", policy, tc.mime, err)
			}
			if !bytes.Equal(out, tc.data) || mime != tc.mime {
				t.Fatalf("policy %s passthrough = %q %q", policy, mime, out)
			}
		}
	}

	bmpBytes := testBMP(2, 2, 24, 0)
	out, mime, err := NormalizeImageWithMIME(bmpBytes, "image/bmp", "off")
	if err != nil {
		t.Fatalf("off passthrough: %v", err)
	}
	if !bytes.Equal(out, bmpBytes) || mime != "image/bmp" {
		t.Fatalf("off passthrough = %q %q", mime, out)
	}
}

func TestImageFormatBMPConversion(t *testing.T) {
	bmp24 := testBMP(4, 4, 24, 0)
	out, mime, err := NormalizeImage(bmp24, "png")
	if err != nil {
		t.Fatalf("bmp24 -> png: %v", err)
	}
	if mime != "image/png" || !bytes.HasPrefix(out, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("bmp24 -> png = %q %q", mime, out[:8])
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	if decoded.Bounds().Dx() != 4 || decoded.Bounds().Dy() != 4 {
		t.Fatalf("png bounds = %v", decoded.Bounds())
	}
	pixel := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA)
	if pixel.R < 200 || pixel.G > 60 || pixel.B > 60 || pixel.A != 255 {
		t.Fatalf("png pixel = %#v", pixel)
	}

	bmp32 := testBMP(3, 2, 32, 128)
	out, mime, err = NormalizeImage(bmp32, "png")
	if err != nil {
		t.Fatalf("bmp32 -> png: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("bmp32 mime = %q", mime)
	}
	decoded, err = png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode bmp32 png: %v", err)
	}
	pixel = color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA)
	if pixel.A != 128 {
		t.Fatalf("bmp32 alpha = %d, want 128", pixel.A)
	}

	out, mime, err = NormalizeImage(bmp24, "jpeg")
	if err != nil {
		t.Fatalf("bmp24 -> jpeg: %v", err)
	}
	if mime != "image/jpeg" || !bytes.HasPrefix(out, []byte("\xff\xd8\xff")) {
		t.Fatalf("bmp24 -> jpeg = %q %q", mime, out[:3])
	}
	decodedJPEG, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	pixel = color.NRGBAModel.Convert(decodedJPEG.At(0, 0)).(color.NRGBA)
	if pixel.R < 180 || pixel.G > 90 || pixel.B > 90 {
		t.Fatalf("jpeg pixel = %#v", pixel)
	}

	out, mime, err = NormalizeImage(bmp24, "auto")
	if err != nil {
		t.Fatalf("bmp24 auto: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("bmp auto mime = %q", mime)
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("auto png decode: %v", err)
	}
}

func TestImageFormatUnsupported(t *testing.T) {
	_, _, err := NormalizeImage([]byte("not an image"), "auto")
	if err == nil {
		t.Fatal("unknown bytes accepted")
	}
	var mediaErr *Error
	if !errors.As(err, &mediaErr) || mediaErr.Code != "unsupported_image_format" || mediaErr.Status != 415 {
		t.Fatalf("unknown error = %#v", err)
	}

	forceImageFormatConverter(t, "")
	_, _, err = NormalizeImageWithMIME([]byte("not an image"), "image/tiff", "auto")
	if err == nil || !errors.As(err, &mediaErr) || mediaErr.Code != "unsupported_image_format" {
		t.Fatalf("corrupt tiff error = %#v", err)
	}
}

func TestImageFormatOversize(t *testing.T) {
	oversize := make([]byte, MaxImageFormatBytes+1)
	copy(oversize, "BM")
	_, _, err := NormalizeImage(oversize, "auto")
	if err == nil {
		t.Fatal("oversize bytes accepted")
	}
	var mediaErr *Error
	if !errors.As(err, &mediaErr) || mediaErr.Code != "unsupported_image_format" {
		t.Fatalf("oversize error = %#v", err)
	}

	huge := make([]byte, 54)
	copy(huge, "BM")
	binary.LittleEndian.PutUint32(huge[10:], 54)
	binary.LittleEndian.PutUint32(huge[14:], 40)
	binary.LittleEndian.PutUint32(huge[18:], 10000)
	binary.LittleEndian.PutUint32(huge[22:], 5000)
	binary.LittleEndian.PutUint16(huge[26:], 1)
	binary.LittleEndian.PutUint16(huge[28:], 24)
	if _, _, err := NormalizeImage(huge, "png"); err == nil {
		t.Fatal("oversize pixels accepted")
	}
}

func TestImageFormatNoConverter(t *testing.T) {
	forceImageFormatConverter(t, "")
	tiff := append([]byte("II*\x00"), make([]byte, 32)...)
	_, _, err := NormalizeImageWithMIME(tiff, "image/tiff", "auto")
	if err == nil {
		t.Fatal("tiff converted without a converter")
	}
	var mediaErr *Error
	if !errors.As(err, &mediaErr) || mediaErr.Code != "unsupported_image_format" {
		t.Fatalf("tiff error = %#v", err)
	}

	out, mime, err := NormalizeImageWithMIME(tiff, "image/tiff", "off")
	if err != nil {
		t.Fatalf("off tiff passthrough: %v", err)
	}
	if !bytes.Equal(out, tiff) || mime != "image/tiff" {
		t.Fatalf("off tiff = %q %q", mime, out)
	}

	if _, mime, err := NormalizeImage(testBMP(2, 2, 24, 0), "png"); err != nil || mime != "image/png" {
		t.Fatalf("pure-go bmp requires no converter: mime=%q err=%v", mime, err)
	}
}

func TestImageFormatAutoTarget(t *testing.T) {
	cases := []struct {
		src   string
		probe imageProbe
		want  string
	}{
		{"svg", imageProbe{Width: 10, Height: 10, Opaque: true, Colors: 1}, "png"},
		{"ico", imageProbe{Width: 10, Height: 10, Opaque: true, Colors: 1}, "png"},
		{"tiff", imageProbe{Width: 10, Height: 10, Opaque: false, Colors: 1}, "png"},
		{"tiff", imageProbe{Width: 10, Height: 10, Opaque: true, Colors: 0}, "png"},
		{"tiff", imageProbe{Width: 0, Height: 0, Opaque: true, Colors: 0}, "png"},
		{"tiff", imageProbe{Width: 100, Height: 100, Opaque: true, Colors: 100}, "png"},
		{"tiff", imageProbe{Width: 100, Height: 100, Opaque: true, Colors: 100000}, "jpeg"},
	}
	for _, tc := range cases {
		if got := autoImageFormatTarget(tc.src, tc.probe); got != tc.want {
			t.Fatalf("auto target %s %#v = %q, want %q", tc.src, tc.probe, got, tc.want)
		}
	}
}

func TestImageFormatExternalSVG(t *testing.T) {
	if imageFormatConverter() == "" {
		t.Skip("no external image converter")
	}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><rect width="16" height="16" fill="red"/></svg>`)
	out, mime, err := NormalizeImage(svg, "png")
	if err != nil {
		t.Skipf("external SVG conversion unavailable: %v", err)
	}
	if mime != "image/png" || !bytes.HasPrefix(out, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("svg -> png = %q %q", mime, out[:8])
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode svg png: %v", err)
	}
	if decoded.Bounds().Dx() == 0 || decoded.Bounds().Dy() == 0 {
		t.Fatalf("svg png bounds = %v", decoded.Bounds())
	}
}

func TestImageFormatTimeout(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "magick")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	previousTimeout := imageFormatTimeout
	imageFormatTimeout = 100 * time.Millisecond
	imageFormatConverterMu.Lock()
	imageFormatConverterReady = false
	imageFormatConverterMu.Unlock()
	t.Cleanup(func() {
		imageFormatTimeout = previousTimeout
		imageFormatConverterMu.Lock()
		imageFormatConverterReady = false
		imageFormatConverterMu.Unlock()
	})

	tiff := append([]byte("II*\x00"), make([]byte, 32)...)
	_, _, err := NormalizeImageWithMIME(tiff, "image/tiff", "auto")
	if err == nil {
		t.Fatal("slow converter did not time out")
	}
	if !strings.Contains(err.Error(), "超时") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestImageFormatNativeMIMEGarbage(t *testing.T) {
	for _, mime := range []string{
		"image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/tiff",
	} {
		_, _, err := NormalizeImageWithMIME([]byte("not an image"), mime, "auto")
		if err == nil {
			t.Fatalf("garbage declared %s was accepted", mime)
		}
		var mediaErr *Error
		if !errors.As(err, &mediaErr) || mediaErr.Code != "unsupported_image_format" || mediaErr.Status != 415 {
			t.Fatalf("garbage declared %s error = %#v", mime, err)
		}
	}
	// off remains an explicit passthrough, even for garbage the caller declared.
	out, mime, err := NormalizeImageWithMIME([]byte("not an image"), "image/png", "off")
	if err != nil || !bytes.Equal(out, []byte("not an image")) || mime != "image/png" {
		t.Fatalf("off garbage passthrough = %q %q err=%v", mime, out, err)
	}
}

func TestImageFormatWeakMIMEFallback(t *testing.T) {
	if got := sniffImageFormat([]byte("tga-without-footer"), "image/x-tga"); got != "tga" {
		t.Fatalf("tga declared fallback = %q", got)
	}
	for _, mime := range []string{"image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/tiff", "image/svg+xml"} {
		if got := sniffImageFormat([]byte("not an image"), mime); got != "" {
			t.Fatalf("garbage declared %s sniffed as %q", mime, got)
		}
	}
}

func TestImageFormatDataURLBase64Encodings(t *testing.T) {
	bmp := testBMP(2, 2, 24, 0)
	encodings := []struct {
		name string
		enc  *base64.Encoding
	}{
		{"std", base64.StdEncoding},
		{"raw-std", base64.RawStdEncoding},
		{"url", base64.URLEncoding},
		{"raw-url", base64.RawURLEncoding},
	}
	for _, tc := range encodings {
		payload := tc.enc.EncodeToString(bmp)
		data, mime, err := decodeImageDataURL("data:image/bmp;base64," + payload)
		if err != nil {
			t.Fatalf("%s decode: %v", tc.name, err)
		}
		if !bytes.Equal(data, bmp) || mime != "image/bmp" {
			t.Fatalf("%s decoded = %d bytes mime=%q", tc.name, len(data), mime)
		}
	}
	rawURL := base64.RawURLEncoding.EncodeToString(bmp)
	if !strings.ContainsAny(rawURL, "-_") || strings.Contains(rawURL, "=") {
		t.Fatalf("fixture is not URL-safe/unpadded: %q", rawURL)
	}
}
