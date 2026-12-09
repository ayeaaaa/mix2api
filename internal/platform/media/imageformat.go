package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Vision image format compatibility. Some providers only accept png/jpeg/webp/
// gif. The real format is detected from magic bytes (never the extension) and
// the unsupported union (TIFF/SVG/AVIF/HEIC/BMP/JP2/ICO/TGA) is converted
// according to image_format_policy.
const (
	ImageFormatPolicyOff  = "off"
	ImageFormatPolicyPNG  = "png"
	ImageFormatPolicyJPEG = "jpeg"
	ImageFormatPolicyAuto = "auto"

	DefaultImageFormatPolicy = ImageFormatPolicyAuto

	// MaxImageFormatBytes and MaxImageFormatPixels protect against
	// decompression bombs and memory exhaustion at the conversion boundary.
	MaxImageFormatBytes  = 32 << 20
	MaxImageFormatPixels = 40_000_000

	imageFormatJPEGQuality    = 85
	imageFormatMaxOutputBytes = 64 << 20
	imageFormatConcurrency    = 2
)

var imageFormatTimeout = 20 * time.Second

const imageFormatCommandWaitDelay = 500 * time.Millisecond

var imageFormatSemaphore = make(chan struct{}, imageFormatConcurrency)

var imageFormatMIME = map[string]string{
	"png":  "image/png",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
	"tiff": "image/tiff",
	"svg":  "image/svg+xml",
	"avif": "image/avif",
	"heic": "image/heic",
	"heif": "image/heif",
	"bmp":  "image/bmp",
	"jp2":  "image/jp2",
	"ico":  "image/x-icon",
	"tga":  "image/x-tga",
}

var imageFormatExtension = map[string]string{
	"png":  "png",
	"jpeg": "jpg",
	"gif":  "gif",
	"webp": "webp",
	"tiff": "tiff",
	"svg":  "svg",
	"avif": "avif",
	"heic": "heic",
	"heif": "heif",
	"bmp":  "bmp",
	"jp2":  "jp2",
	"ico":  "ico",
	"tga":  "tga",
}

var imageFormatMIMEToFormat = map[string]string{
	"image/png":                "png",
	"image/jpeg":               "jpeg",
	"image/jpg":                "jpeg",
	"image/gif":                "gif",
	"image/webp":               "webp",
	"image/tiff":               "tiff",
	"image/tif":                "tiff",
	"image/svg+xml":            "svg",
	"image/svg":                "svg",
	"image/avif":               "avif",
	"image/heic":               "heic",
	"image/heif":               "heic",
	"image/bmp":                "bmp",
	"image/x-ms-bmp":           "bmp",
	"image/x-bmp":              "bmp",
	"image/jp2":                "jp2",
	"image/jpeg2000":           "jp2",
	"image/jpx":                "jp2",
	"image/x-icon":             "ico",
	"image/vnd.microsoft.icon": "ico",
	"image/ico":                "ico",
	"image/x-tga":              "tga",
	"image/tga":                "tga",
}

// ValidImageFormatPolicy reports whether value is one of off/png/jpeg/auto.
func ValidImageFormatPolicy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case ImageFormatPolicyOff, ImageFormatPolicyPNG, ImageFormatPolicyJPEG, ImageFormatPolicyAuto:
		return true
	default:
		return false
	}
}

// NormalizeImageFormatPolicy resolves a stored policy. Unknown or empty values
// fall back to auto, matching the upstream setting loader.
func NormalizeImageFormatPolicy(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if ValidImageFormatPolicy(value) {
		return value
	}
	return DefaultImageFormatPolicy
}

// ImageMIMEForFormat returns the canonical MIME type for a detected format.
func ImageMIMEForFormat(format string) string {
	return imageFormatMIME[strings.ToLower(strings.TrimSpace(format))]
}

// ImageExtensionForFormat returns the canonical file extension for a format.
func ImageExtensionForFormat(format string) string {
	return imageFormatExtension[strings.ToLower(strings.TrimSpace(format))]
}

// IsNativeImageFormat reports whether providers already accept the format and
// it must pass through untouched.
func IsNativeImageFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png", "jpeg", "gif", "webp":
		return true
	default:
		return false
	}
}

func isConvertibleImageFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "tiff", "svg", "avif", "heic", "heif", "bmp", "jp2", "ico", "tga":
		return true
	default:
		return false
	}
}

func imageFormatFromMIME(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	return imageFormatMIMEToFormat[mime]
}

// DetectImageFormat sniffs the real format from magic bytes. It returns an
// empty string when the bytes are not a recognized image.
func DetectImageFormat(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "webp"
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return "bmp"
	case len(data) >= 4 && (string(data[:4]) == "II*\x00" || string(data[:4]) == "MM\x00*"):
		return "tiff"
	case len(data) >= 12 && bytes.Equal(data[:12], []byte("\x00\x00\x00\x0cjP  \r\n\x87\n")):
		return "jp2"
	case len(data) >= 4 && bytes.Equal(data[:4], []byte("\x00\x00\x01\x00")):
		return "ico"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		brand := strings.ToLower(string(data[8:12]))
		switch brand {
		case "avif", "avis":
			return "avif"
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "msf1":
			return "heic"
		}
	}
	text := data
	if len(text) > 1024 {
		text = text[:1024]
	}
	text = bytes.TrimLeft(text, "\xef\xbb\xbf \t\r\n")
	lower := bytes.ToLower(text)
	if bytes.HasPrefix(lower, []byte("<?xml")) || bytes.HasPrefix(lower, []byte("<svg")) ||
		bytes.Contains(lower, []byte("<svg")) {
		return "svg"
	}
	if len(data) >= 18 && bytes.Equal(data[len(data)-18:], []byte("TRUEVISION-XFILE.\x00")) {
		return "tga"
	}
	return ""
}

// sniffImageFormat uses magic bytes first. The declared MIME is only trusted
// for formats with no reliable header magic (TGA); native formats and formats
// with strong magic must never bypass detection, otherwise arbitrary bytes
// declared image/png would be forwarded verbatim.
func sniffImageFormat(data []byte, declaredMIME string) string {
	if format := DetectImageFormat(data); format != "" {
		return format
	}
	if imageFormatFromMIME(declaredMIME) == "tga" {
		return "tga"
	}
	return ""
}

func imageFormatError(message string) *Error {
	return &Error{Code: "unsupported_image_format", Message: message, Status: 415}
}

// NormalizeImage detects and, when needed, converts an input image according to
// policy. Native png/jpeg/gif/webp bytes are returned untouched. The returned
// MIME always matches the returned magic bytes.
func NormalizeImage(data []byte, policy string) ([]byte, string, error) {
	return NormalizeImageWithMIME(data, "", policy)
}

// NormalizeImageWithMIME is NormalizeImage with the caller-declared MIME as a
// tie breaker when magic detection is inconclusive.
func NormalizeImageWithMIME(data []byte, declaredMIME, policy string) ([]byte, string, error) {
	policy = NormalizeImageFormatPolicy(policy)
	if len(data) == 0 {
		return nil, "", imageFormatError("输入图是空文件")
	}
	format := sniffImageFormat(data, declaredMIME)
	if format == "" {
		if policy == ImageFormatPolicyOff {
			mime := strings.TrimSpace(strings.Split(declaredMIME, ";")[0])
			if mime == "" {
				mime = "application/octet-stream"
			}
			return data, mime, nil
		}
		return nil, "", imageFormatError("无法识别的图片格式；请换成 PNG/JPEG 后重试")
	}
	mime := ImageMIMEForFormat(format)
	if mime == "" {
		mime = strings.TrimSpace(strings.Split(declaredMIME, ";")[0])
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	if policy == ImageFormatPolicyOff || IsNativeImageFormat(format) {
		return data, mime, nil
	}
	if !isConvertibleImageFormat(format) {
		return nil, "", imageFormatError("不支持的图片格式：" + format)
	}
	if len(data) > MaxImageFormatBytes {
		return nil, "", imageFormatError(fmt.Sprintf(
			"输入图 %.1f MB，超过图片转换 %.0f MB 上限",
			float64(len(data))/1048576, float64(MaxImageFormatBytes)/1048576))
	}
	if format != "bmp" && imageFormatConverter() == "" {
		return nil, "", imageFormatError("服务器没有可用的图片转换器（ImageMagick/ffmpeg）；请把图片转成 PNG/JPEG 后重试")
	}

	ctx, cancel := context.WithTimeout(context.Background(), imageFormatTimeout)
	defer cancel()
	select {
	case imageFormatSemaphore <- struct{}{}:
		defer func() { <-imageFormatSemaphore }()
	case <-ctx.Done():
		return nil, "", imageFormatError("图片转换超时，请缩小图片后重试")
	}

	out, target, err := convertImage(ctx, data, format, policy)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", imageFormatError("图片转换超时，请缩小图片后重试")
		}
		return nil, "", imageFormatError("图片转换失败：" + err.Error())
	}
	if len(out) > imageFormatMaxOutputBytes {
		return nil, "", imageFormatError("转换后的图片超过输出上限")
	}
	outMIME := ImageMIMEForFormat(target)
	if outMIME == "" {
		return nil, "", imageFormatError("图片转换失败：未知输出格式")
	}
	return out, outMIME, nil
}

type imageProbe struct {
	Width  int
	Height int
	Colors int
	Opaque bool
}

func autoImageFormatTarget(src string, probe imageProbe) string {
	if src == "svg" || src == "ico" || !probe.Opaque {
		return "png"
	}
	// Unknown dimensions or colors must not guess jpeg: PNG needs no external
	// encoder and stays lossless, which is the safer fallback.
	if probe.Width <= 0 || probe.Height <= 0 || probe.Colors <= 0 {
		return "png"
	}
	if probe.Colors <= 4096 {
		return "png"
	}
	return "jpeg"
}

func convertImage(ctx context.Context, data []byte, src, policy string) ([]byte, string, error) {
	probe := probeImage(ctx, data, src)
	if probe.Width > 0 && probe.Height > 0 &&
		int64(probe.Width)*int64(probe.Height) > MaxImageFormatPixels {
		return nil, "", fmt.Errorf("像素数超过 %d 上限", MaxImageFormatPixels)
	}
	target := autoImageFormatTarget(src, probe)
	switch policy {
	case ImageFormatPolicyPNG:
		target = "png"
	case ImageFormatPolicyJPEG:
		target = "jpeg"
	}
	if src == "bmp" {
		img, err := decodeBMP(ctx, data)
		if err != nil {
			return nil, "", err
		}
		var out []byte
		if target == "jpeg" {
			out, err = encodeJPEG(img)
		} else {
			out, err = encodePNG(img)
		}
		if err != nil {
			return nil, "", err
		}
		return out, target, nil
	}
	out, err := convertWithExternal(ctx, data, src, target)
	if err != nil {
		return nil, "", err
	}
	return out, target, nil
}

func probeImage(ctx context.Context, data []byte, src string) imageProbe {
	if src == "bmp" {
		if width, height, ok := bmpDimensions(data); ok {
			// Colors stay unknown so auto keeps BMP on the pure-Go PNG path.
			return imageProbe{Width: width, Height: height, Opaque: true}
		}
		return imageProbe{}
	}
	return probeWithImageMagick(ctx, data, src)
}

func bmpDimensions(data []byte) (int, int, bool) {
	if len(data) < 26 || string(data[:2]) != "BM" {
		return 0, 0, false
	}
	width := int(int32(binary.LittleEndian.Uint32(data[18:22])))
	height := int64(int32(binary.LittleEndian.Uint32(data[22:26])))
	if width <= 0 || height == 0 {
		return 0, 0, false
	}
	if height < 0 {
		height = -height
	}
	if height > MaxImageFormatPixels {
		return 0, 0, false
	}
	return width, int(height), true
}

func decodeBMP(ctx context.Context, data []byte) (*image.NRGBA, error) {
	if len(data) < 54 || string(data[:2]) != "BM" {
		return nil, fmt.Errorf("不是 BMP 文件")
	}
	offset := int(binary.LittleEndian.Uint32(data[10:14]))
	headerSize := binary.LittleEndian.Uint32(data[14:18])
	width := int(int32(binary.LittleEndian.Uint32(data[18:22])))
	rawHeight := int64(int32(binary.LittleEndian.Uint32(data[22:26])))
	planes := binary.LittleEndian.Uint16(data[26:28])
	bpp := int(binary.LittleEndian.Uint16(data[28:30]))
	compression := uint32(0)
	if headerSize >= 40 && len(data) >= 34 {
		compression = binary.LittleEndian.Uint32(data[30:34])
	}
	if planes != 1 || width <= 0 || rawHeight == 0 ||
		(compression != 0 && compression != 3) || (bpp != 24 && bpp != 32) {
		return nil, fmt.Errorf("不支持的 BMP 变体")
	}
	height := rawHeight
	topDown := height < 0
	if height < 0 {
		height = -height
	}
	if int64(width)*height > MaxImageFormatPixels {
		return nil, fmt.Errorf("像素数超过 %d 上限", MaxImageFormatPixels)
	}
	heightInt := int(height)
	rowSize := ((bpp*width + 31) / 32) * 4
	if rowSize <= 0 || offset < 0 ||
		int64(offset)+int64(rowSize)*height > int64(len(data)) {
		return nil, fmt.Errorf("BMP 数据被截断")
	}
	img := image.NewNRGBA(image.Rect(0, 0, width, heightInt))
	bytesPerPixel := bpp / 8
	alphaUsed := false
	for y := 0; y < heightInt; y++ {
		if y%64 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		srcY := y
		if !topDown {
			srcY = heightInt - 1 - y
		}
		base := offset + srcY*rowSize
		for x := 0; x < width; x++ {
			pos := base + x*bytesPerPixel
			dst := y*img.Stride + x*4
			img.Pix[dst] = data[pos+2]
			img.Pix[dst+1] = data[pos+1]
			img.Pix[dst+2] = data[pos]
			alpha := byte(255)
			if bpp == 32 {
				alpha = data[pos+3]
				if alpha != 0 {
					alphaUsed = true
				}
			}
			img.Pix[dst+3] = alpha
		}
	}
	if bpp == 32 && !alphaUsed {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return img, nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeJPEG(img image.Image) ([]byte, error) {
	bounds := img.Bounds()
	canvas := image.NewRGBA(bounds)
	draw.Draw(canvas, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(canvas, bounds, img, bounds.Min, draw.Over)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: imageFormatJPEGQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// imageMagickPolicyXML disables every dangerous ImageMagick feature that
// matters for untrusted input: external delegates (which can execute helpers),
// URL/HTTP/FTP/MSL coders (remote fetch and scripting), and @-file indirection.
// It is installed per conversion in an isolated MAGICK_CONFIGURE_PATH.
const imageMagickPolicyXML = `<?xml version="1.0" encoding="UTF-8"?>
<policymap>
  <policy domain="delegate" rights="none" pattern="*" />
  <policy domain="coder" rights="none" pattern="{MSL,URL,HTTP,HTTPS,FTP,EPHEMERAL}" />
  <policy domain="module" rights="none" pattern="{MSL,URL,HTTP,HTTPS,FTP}" />
  <policy domain="path" rights="none" pattern="@*" />
</policymap>
`

func imageMagickPolicyDir(parent string) (string, error) {
	dir := filepath.Join(parent, "magick-config")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "policy.xml"), []byte(imageMagickPolicyXML), 0o600); err != nil {
		return "", err
	}
	return dir, nil
}

func imageMagickEnv(policyDir string) []string {
	env := os.Environ()
	if strings.TrimSpace(policyDir) == "" {
		return env
	}
	return append(env, "MAGICK_CONFIGURE_PATH="+policyDir)
}

func convertWithExternal(ctx context.Context, data []byte, src, dst string) ([]byte, error) {
	converter := imageFormatConverter()
	if converter == "" {
		return nil, fmt.Errorf("没有可用的图片转换器（ImageMagick/ffmpeg）")
	}
	dir, err := os.MkdirTemp("", "mix2api-img-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	srcPath := filepath.Join(dir, "in."+ImageExtensionForFormat(src))
	dstPath := filepath.Join(dir, "out."+ImageExtensionForFormat(dst))
	if err := os.WriteFile(srcPath, data, 0o600); err != nil {
		return nil, err
	}
	source := srcPath
	if src == "tiff" || src == "ico" {
		source += "[0]"
	}
	var cmd *exec.Cmd
	switch converter {
	case "magick", "convert":
		policyDir, policyErr := imageMagickPolicyDir(dir)
		if policyErr != nil {
			return nil, policyErr
		}
		args := []string{"-limit", "memory", "256MiB", "-limit", "map", "512MiB", source}
		if dst == "jpeg" {
			args = append(args, "-background", "white", "-alpha", "remove", "-alpha", "off",
				"-quality", strconv.Itoa(imageFormatJPEGQuality))
		}
		args = append(args, dstPath)
		cmd = exec.CommandContext(ctx, converter, args...)
		cmd.Env = imageMagickEnv(policyDir)
	case "ffmpeg":
		codec := "png"
		if dst == "jpeg" {
			codec = "mjpeg"
		}
		// The input is a local temp file. Restrict ffmpeg to the file protocol
		// so a crafted playlist/segment reference cannot fetch a URL.
		args := []string{"-v", "error", "-y", "-protocol_whitelist", "file", "-i", srcPath, "-frames:v", "1", "-c:v", codec}
		if dst == "jpeg" {
			args = append(args, "-q:v", "2")
		}
		args = append(args, dstPath)
		cmd = exec.CommandContext(ctx, "ffmpeg", args...)
	default:
		return nil, fmt.Errorf("未知的图片转换器 %q", converter)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = imageFormatCommandWaitDelay
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if len(message) > 160 {
			message = message[:160]
		}
		if message == "" {
			message = err.Error()
		}
		return nil, fmt.Errorf("%s", message)
	}
	file, err := os.Open(dstPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	out, err := readAllLimit(file, imageFormatMaxOutputBytes)
	if err != nil {
		return nil, err
	}
	if err := validateConvertedImage(out, dst); err != nil {
		return nil, err
	}
	return out, nil
}

func validateConvertedImage(data []byte, target string) error {
	switch target {
	case "png":
		if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
			return fmt.Errorf("转换器没有返回 PNG")
		}
	case "jpeg":
		if len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
			return fmt.Errorf("转换器没有返回 JPEG")
		}
	default:
		return fmt.Errorf("未知输出格式 %q", target)
	}
	return nil
}

func readAllLimit(file *os.File, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("转换后的图片超过 %d 字节上限", limit)
	}
	return data, nil
}

func probeWithImageMagick(ctx context.Context, data []byte, src string) imageProbe {
	converter := imageFormatConverter()
	if converter != "magick" && converter != "convert" {
		return imageProbe{}
	}
	dir, err := os.MkdirTemp("", "mix2api-probe-")
	if err != nil {
		return imageProbe{}
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "probe."+ImageExtensionForFormat(src))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return imageProbe{}
	}
	source := path
	if src == "tiff" || src == "ico" {
		source += "[0]"
	}
	policyDir, policyErr := imageMagickPolicyDir(dir)
	if policyErr != nil {
		return imageProbe{}
	}
	format := "%w %h %[opaque] %[colors]"
	var cmd *exec.Cmd
	if _, err := exec.LookPath("identify"); err == nil {
		cmd = exec.CommandContext(ctx, "identify", "-format", format+"\n", source)
	} else if converter == "magick" {
		cmd = exec.CommandContext(ctx, "magick", "identify", "-format", format+"\n", source)
	} else {
		cmd = exec.CommandContext(ctx, "convert", source, "-format", format, "info:")
	}
	cmd.Env = imageMagickEnv(policyDir)
	cmd.WaitDelay = imageFormatCommandWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return imageProbe{}
	}
	line := strings.TrimSpace(string(out))
	if index := strings.IndexByte(line, '\n'); index >= 0 {
		line = line[:index]
	}
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return imageProbe{}
	}
	width, errWidth := strconv.Atoi(fields[0])
	height, errHeight := strconv.Atoi(fields[1])
	colors, _ := strconv.Atoi(fields[3])
	if errWidth != nil || errHeight != nil || width <= 0 || height <= 0 {
		return imageProbe{}
	}
	return imageProbe{
		Width: width, Height: height, Colors: colors,
		Opaque: strings.EqualFold(fields[2], "true"),
	}
}

var (
	imageFormatConverterMu     sync.Mutex
	imageFormatConverterCached string
	imageFormatConverterReady  bool
	// imageFormatConverterForTest overrides detection in unit tests.
	imageFormatConverterForTest func() string
)

func imageFormatConverter() string {
	if imageFormatConverterForTest != nil {
		return imageFormatConverterForTest()
	}
	imageFormatConverterMu.Lock()
	defer imageFormatConverterMu.Unlock()
	if imageFormatConverterReady {
		return imageFormatConverterCached
	}
	imageFormatConverterCached = detectImageFormatConverter()
	imageFormatConverterReady = true
	return imageFormatConverterCached
}

func detectImageFormatConverter() string {
	if path, err := exec.LookPath("magick"); err == nil && path != "" {
		return "magick"
	}
	if path, err := exec.LookPath("convert"); err == nil && path != "" {
		// Windows ships an unrelated convert.exe; only trust ImageMagick.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		versionCmd := exec.CommandContext(ctx, path, "-version")
		versionCmd.WaitDelay = imageFormatCommandWaitDelay
		out, _ := versionCmd.CombinedOutput()
		if bytes.Contains(out, []byte("ImageMagick")) {
			return "convert"
		}
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		return "ffmpeg"
	}
	return ""
}
