package raccoon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// Raccoon's model_catalog groups models by category. Media models live in
// non-chat categories; Task 1 only advertises images, so video categories are
// deliberately filtered out even when the upstream catalog lists them.
var (
	mediaImageCategoryTypes = map[string]bool{
		"image":            true,
		"images":           true,
		"image_generation": true,
		"image_edit":       true,
		"image_editing":    true,
	}
	mediaVideoCategoryTypes = map[string]bool{
		"video":            true,
		"videos":           true,
		"video_generation": true,
		"text-to-video":    true,
		"image-to-video":   true,
	}
	mediaImageTags = map[string]bool{
		"image":            true,
		"image_generation": true,
		"image_edit":       true,
		"image_editing":    true,
		"text-to-image":    true,
		"image-to-image":   true,
	}
	mediaVideoTags = map[string]bool{
		"video":            true,
		"video_generation": true,
		"text-to-video":    true,
		"image-to-video":   true,
	}
)

// Raccoon image endpoints and limits mirror upstream wb_raccoon.py. The
// generation endpoint takes JSON and the edit endpoint takes multipart; neither
// carries a model id, because the upstream picks the model from the account.
const (
	raccoonImagesGenPath   = "/api/web/llm/v2/images/gen"
	raccoonImagesEditsPath = "/api/web/llm/v2/images/edits"
	raccoonImageModelID    = "raccoon-image-gen"
	raccoonImageMaxEdge    = 3840
	raccoonImageMaxPixels  = raccoonImageMaxEdge * 2160
	raccoonImageMaxEdits   = 16
	raccoonImageMaxBytes   = 8 << 20
	raccoonImageTimeout    = 300 * time.Second
)

var raccoonImageSizePattern = regexp.MustCompile(`^(\d{1,5})\s*[xX×*]\s*(\d{1,5})$`)

// mediaEnabled is the direct-call gate. The platform also checks Capabilities,
// but a provider method must never reach upstream while the feature is off.
func (p *Provider) mediaEnabled() bool {
	if p == nil || p.store == nil {
		return false
	}
	cfg := LoadConfig(p.store)
	return cfg.Enabled && cfg.MediaEnabled
}

// MediaModels implements providers.MediaProvider. It reuses the existing
// Raccoon catalog request path and returns image models with their upstream
// tags plus normalized modalities. The platform caches this result.
func (p *Provider) MediaModels(ctx context.Context, realm string) ([]providers.Model, error) {
	if p == nil || p.pool == nil {
		return nil, &providers.MediaError{Code: "no_route", Message: "Raccoon 媒体出口不可用"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if trimmed := strings.TrimSpace(realm); trimmed != "" && !strings.EqualFold(trimmed, ProviderRealm) {
		return nil, &providers.MediaError{Code: "no_route", Message: "Raccoon 媒体出口只服务 raccoon 区"}
	}
	return p.pool.MediaModels(ctx)
}

// GenerateImage implements providers.MediaProvider. Raccoon's generation
// endpoint is JSON and never carries a model id: the upstream chooses the
// model from the account's product configuration.
func (p *Provider) GenerateImage(ctx context.Context, req providers.MediaRequest) (providers.MediaImageResult, error) {
	if !p.mediaEnabled() {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "no_route", Message: "Raccoon 媒体出口未启用",
		}
	}
	body, err := buildRaccoonGenerateBody(req)
	if err != nil {
		return providers.MediaImageResult{}, err
	}
	return p.runRaccoonImage(ctx, req, raccoonImagesGenPath, body, "application/json")
}

// EditImage implements providers.MediaProvider. Edits are sent as
// multipart/form-data with one image part per decoded data URL.
func (p *Provider) EditImage(ctx context.Context, req providers.MediaRequest) (providers.MediaImageResult, error) {
	if !p.mediaEnabled() {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "no_route", Message: "Raccoon 媒体出口未启用",
		}
	}
	body, contentType, err := buildRaccoonEditBody(req)
	if err != nil {
		return providers.MediaImageResult{}, err
	}
	return p.runRaccoonImage(ctx, req, raccoonImagesEditsPath, body, contentType)
}

// runRaccoonImage rotates accounts exactly like chat/media upstream: pick a
// ready account, ensure its token, call the image endpoint, and only fail over
// on failures that another account can plausibly fix.
func (p *Provider) runRaccoonImage(
	ctx context.Context,
	req providers.MediaRequest,
	path string,
	raw []byte,
	contentType string,
) (providers.MediaImageResult, error) {
	if p == nil || p.pool == nil {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "no_route", Message: "Raccoon 媒体出口不可用",
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := p.pool.HTTPClient()
	if client == nil {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "upstream", Message: "Raccoon 媒体 HTTP 客户端未配置",
		}
	}
	tokens := p.pool.TokenManager()
	accounts := p.pool.Accounts()
	if len(accounts) == 0 {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "no_route", Message: "没有可用的 Raccoon 账号执行生图请求",
		}
	}

	exclude := blockedRaccoonAccounts(accounts, mediaAllowedAccounts(req.Params))
	attempts := len(accounts) + 1
	if attempts < 2 {
		attempts = 2
	}
	var lastErr *providers.MediaError
	rateRetries := 0

	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return providers.MediaImageResult{}, err
		}
		account, pickErr := p.pool.Pick(raccoonImageModelID, "", exclude)
		if pickErr != nil {
			var hourlyErr *HourlyLimitError
			if errors.As(pickErr, &hourlyErr) {
				if lastErr == nil {
					return providers.MediaImageResult{}, &providers.MediaError{
						Code: "rate_limit", Message: "raccoon: hourly limit reached", Status: http.StatusTooManyRequests,
					}
				}
				break
			}
			if p.pool.anyBusy() && len(exclude) < len(accounts) {
				if err := sleepContext(ctx, 50*time.Millisecond); err != nil {
					return providers.MediaImageResult{}, err
				}
				continue
			}
			break
		}
		uid, _ := account.currentUID()
		if !p.pool.Acquire(account) {
			if uid != "" {
				exclude[uid] = true
			}
			continue
		}

		result, callErr := p.sendRaccoonImage(ctx, account, client, tokens, path, raw, contentType)
		p.pool.Release(account)
		if callErr == nil {
			_ = p.pool.NoteSuccess(account, raccoonImageModelID)
			if current, _ := account.currentUID(); current != "" {
				uid = current
			}
			result.Account = uid
			result.Kind = "image"
			return result, nil
		}
		if err := ctx.Err(); err != nil {
			return providers.MediaImageResult{}, err
		}

		mediaErr := mediaErrorFromRaccoon(callErr)
		lastErr = mediaErr
		if mediaErr.Code == "invalid_request" {
			return providers.MediaImageResult{}, mediaErr
		}
		if mediaErr.Code == "rate_limit" {
			message := mediaErr.Message
			if mediaErr.Detail != "" && !strings.Contains(message, mediaErr.Detail) {
				message = strings.TrimSpace(message + " [" + mediaErr.Detail + "]")
			}
			_ = p.pool.NoteRateLimit(account, message, raccoonImageModelID)
			rateRetries++
		} else if mediaErr.Code == "no_credit" {
			_ = p.pool.NoteCreditExhausted(account, mediaErr.Message)
		} else {
			p.noteMediaFailure(account, mediaErr)
		}
		if current, _ := account.currentUID(); current != "" {
			uid = current
		}
		if uid != "" {
			exclude[uid] = true
		}
		if mediaErr.Code == "rate_limit" && attempt < attempts-1 && len(exclude) < len(accounts) {
			if _, sleepErr := p.pool.rateRetryBackoff(ctx, rateRetries); sleepErr != nil {
				return providers.MediaImageResult{}, sleepErr
			}
		}
	}
	if lastErr != nil {
		return providers.MediaImageResult{}, lastErr
	}
	return providers.MediaImageResult{}, &providers.MediaError{
		Code: "no_route", Message: "没有可用的 Raccoon 账号执行生图请求",
	}
}

func (p *Provider) sendRaccoonImage(
	ctx context.Context,
	account *Account,
	client *HTTPClient,
	tokens *TokenManager,
	path string,
	raw []byte,
	contentType string,
) (providers.MediaImageResult, error) {
	if tokens != nil {
		if err := tokens.Ensure(ctx, account); err != nil {
			return providers.MediaImageResult{}, err
		}
	}
	snapshot := account.refreshCredentials()
	if snapshot.Deleted {
		return providers.MediaImageResult{}, ErrAccountDeleted
	}
	headers := chatHeaders(snapshot.Auth, "")
	headers.Set("Content-Type", contentType)
	headers.Set("Accept", "application/json")
	payload, err := client.DoMediaJSON(
		accountContext(ctx, account), http.MethodPost, path, headers, raw,
		p.pool.ProxyURL(account), raccoonImageTimeout,
		authSecretValues(snapshot.Auth)...,
	)
	if err != nil {
		return providers.MediaImageResult{}, err
	}
	return parseRaccoonImage(payload)
}

func (p *Provider) noteMediaFailure(account *Account, mediaErr *providers.MediaError) {
	if p == nil || p.pool == nil || account == nil || mediaErr == nil {
		return
	}
	switch mediaErr.Code {
	case "auth":
		_ = p.pool.NoteError(account, mediaErr.Message, false, true)
	case "no_credit":
		_ = p.pool.NoteCreditExhausted(account, mediaErr.Message)
	case "upstream":
		soft := mediaErr.Status == 0 || mediaErr.Status >= http.StatusInternalServerError
		_ = p.pool.NoteError(account, mediaErr.Message, soft, false)
	default:
		_ = p.pool.NoteError(account, mediaErr.Message, false, false)
	}
}

func mediaAllowedAccounts(params map[string]any) []string {
	if params == nil {
		return nil
	}
	switch typed := params["allowed_accounts"].(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	default:
		return nil
	}
}

func mediaErrorFromRaccoon(err error) *providers.MediaError {
	if err == nil {
		return nil
	}
	var mediaErr *providers.MediaError
	if errors.As(err, &mediaErr) && mediaErr != nil {
		return mediaErr
	}
	if errors.Is(err, ErrAccountDeleted) {
		return &providers.MediaError{Code: "auth", Message: "Raccoon 账号已删除"}
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		code := "upstream"
		switch {
		case apiErr.Kind == KindCreditExhausted || apiErr.Status == http.StatusPaymentRequired:
			code = "no_credit"
		case apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden:
			code = "auth"
		case apiErr.Status == http.StatusTooManyRequests || apiErr.Kind == KindRateLimited:
			code = "rate_limit"
		case apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError:
			code = "invalid_request"
		case apiErr.Kind == KindAuth:
			code = "auth"
		}
		message := strings.TrimSpace(apiErr.SafeMessage())
		if message == "" {
			message = "Raccoon 生图请求失败"
		}
		return &providers.MediaError{
			Code: code, Message: message, Status: apiErr.Status, Detail: apiErr.Code,
		}
	}
	return &providers.MediaError{Code: "upstream", Message: "Raccoon 生图请求失败"}
}

// buildRaccoonGenerateBody mirrors upstream generate_image: prompt is the only
// required field, size is clamped, and model is never sent.
func buildRaccoonGenerateBody(req providers.MediaRequest) ([]byte, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" && req.Body != nil {
		prompt = raccoonString(req.Body["prompt"])
	}
	if prompt == "" {
		return nil, &providers.MediaError{Code: "invalid_request", Message: "prompt 必填且不能为空"}
	}
	if req.Body != nil {
		if value, ok := req.Body["image"]; ok && value != nil {
			return nil, &providers.MediaError{
				Code: "invalid_request", Message: "/v1/images/generations 不接受 image 参数，请改用 /v1/images/edits",
			}
		}
	}

	body := map[string]any{"prompt": prompt}
	source := req.Body
	if size := raccoonString(source["size"]); size != "" {
		body["size"] = clampRaccoonImageSize(size)
	} else if size := raccoonString(req.Params["size"]); size != "" {
		body["size"] = clampRaccoonImageSize(size)
	}
	for _, key := range []string{"quality", "n", "response_format"} {
		if value, ok := source[key]; ok && value != nil {
			body[key] = value
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, &providers.MediaError{Code: "invalid_request", Message: "无法编码生图请求"}
	}
	return raw, nil
}

// buildRaccoonEditBody mirrors upstream edit_image: prompt/size/quality/n/
// response_format form fields plus one image part per data URL.
func buildRaccoonEditBody(req providers.MediaRequest) ([]byte, string, error) {
	prompt := strings.TrimSpace(req.Prompt)
	source := req.Body
	if prompt == "" && source != nil {
		prompt = raccoonString(source["prompt"])
	}
	if prompt == "" {
		return nil, "", &providers.MediaError{Code: "invalid_request", Message: "prompt 必填且不能为空"}
	}
	var imagesValue any
	if source != nil {
		imagesValue = source["image"]
		if imagesValue == nil {
			imagesValue = source["images"]
		}
	}
	if imagesValue == nil && req.Params != nil {
		imagesValue = req.Params["images"]
	}
	images, err := decodeRaccoonImages(imagesValue)
	if err != nil {
		return nil, "", err
	}
	if len(images) == 0 {
		return nil, "", &providers.MediaError{
			Code: "invalid_request", Message: "改图必须至少提供一张 image",
		}
	}
	if len(images) > raccoonImageMaxEdits {
		return nil, "", &providers.MediaError{
			Code: "invalid_request", Message: fmt.Sprintf("单次改图最多 %d 张参考图", raccoonImageMaxEdits),
		}
	}

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.WriteField("prompt", prompt); err != nil {
		return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
	}
	size := raccoonString(source["size"])
	if size == "" {
		size = raccoonString(req.Params["size"])
	}
	if size != "" {
		if err := writer.WriteField("size", clampRaccoonImageSize(size)); err != nil {
			return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
		}
	}
	for _, key := range []string{"quality", "response_format"} {
		if value := raccoonString(source[key]); value != "" {
			if err := writer.WriteField(key, value); err != nil {
				return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
			}
		}
	}
	if value, ok := source["n"]; ok && value != nil {
		if err := writer.WriteField("n", raccoonWholeNumber(value)); err != nil {
			return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
		}
	}
	for index, image := range images {
		headers := make(textproto.MIMEHeader)
		headers.Set("Content-Disposition", fmt.Sprintf(
			`form-data; name="image"; filename="image_%d.%s"`, index, image.ext,
		))
		headers.Set("Content-Type", image.mime)
		part, err := writer.CreatePart(headers)
		if err != nil {
			return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
		}
		if _, err := part.Write(image.data); err != nil {
			return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", &providers.MediaError{Code: "invalid_request", Message: "无法编码改图请求"}
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

type raccoonImagePart struct {
	data []byte
	mime string
	ext  string
}

func decodeRaccoonImages(value any) ([]raccoonImagePart, error) {
	var items []any
	switch typed := value.(type) {
	case string:
		items = []any{typed}
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	case []any:
		items = typed
	case nil:
		return nil, nil
	default:
		return nil, &providers.MediaError{Code: "invalid_request", Message: "image 必须是字符串或字符串数组"}
	}
	out := make([]raccoonImagePart, 0, len(items))
	for _, item := range items {
		var raw []byte
		switch typed := item.(type) {
		case []byte:
			raw = typed
		case string:
			decoded, err := decodeRaccoonImageData(typed)
			if err != nil {
				return nil, err
			}
			raw = decoded
		default:
			return nil, &providers.MediaError{Code: "invalid_request", Message: "image 必须是字符串或字符串数组"}
		}
		if len(raw) == 0 {
			return nil, &providers.MediaError{Code: "invalid_request", Message: "解码后的图片为空"}
		}
		if len(raw) > raccoonImageMaxBytes {
			return nil, &providers.MediaError{
				Code: "invalid_request",
				Message: fmt.Sprintf("输入图 %.1f MB，超过 %.0f MB 上限",
					float64(len(raw))/1048576, float64(raccoonImageMaxBytes)/1048576),
			}
		}
		mimeType, ext := sniffRaccoonImageMIME(raw)
		out = append(out, raccoonImagePart{data: raw, mime: mimeType, ext: ext})
	}
	return out, nil
}

func decodeRaccoonImageData(value string) ([]byte, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return nil, &providers.MediaError{Code: "invalid_request", Message: "image 不能为空"}
	}
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return nil, &providers.MediaError{
			Code: "invalid_request", Message: "改图的 image 必须已经归一成 data:image/*;base64,... 形式",
		}
	}
	encoded := text
	if strings.HasPrefix(lower, "data:") {
		comma := strings.IndexByte(text, ',')
		if comma < 0 || !strings.Contains(strings.ToLower(text[:comma]), ";base64") {
			return nil, &providers.MediaError{Code: "invalid_request", Message: "无效的 data URI 图片"}
		}
		encoded = text[comma+1:]
	}
	encoded = strings.TrimSpace(encoded)
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, &providers.MediaError{Code: "invalid_request", Message: "无法解码 base64 图片输入"}
	}
	return raw, nil
}

func sniffRaccoonImageMIME(raw []byte) (string, string) {
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", "png"
	case bytes.HasPrefix(raw, []byte("\xff\xd8\xff")):
		return "image/jpeg", "jpg"
	case len(raw) >= 12 && bytes.HasPrefix(raw, []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")):
		return "image/webp", "webp"
	case bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a")):
		return "image/gif", "gif"
	default:
		return "image/png", "png"
	}
}

// clampRaccoonImageSize keeps a request inside the 3840-edge / 3840x2160
// pixel box used by Raccoon. The exact 9999x9999 -> 3840x2160 result is part
// of the provider contract.
func clampRaccoonImageSize(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	match := raccoonImageSizePattern.FindStringSubmatch(text)
	if match == nil {
		return text
	}
	width, _ := strconv.Atoi(match[1])
	height, _ := strconv.Atoi(match[2])
	if width <= 0 || height <= 0 {
		return text
	}
	originalWidth, originalHeight := width, height
	if width > raccoonImageMaxEdge {
		width = raccoonImageMaxEdge
	}
	if height > raccoonImageMaxEdge {
		height = raccoonImageMaxEdge
	}
	if width*height > raccoonImageMaxPixels {
		height = raccoonImageMaxPixels / width
		if height < 1 {
			height = 1
		}
	}
	if width > 8 {
		width = (width / 8) * 8
	}
	if height > 8 {
		height = (height / 8) * 8
	}
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	if width == originalWidth && height == originalHeight {
		return text
	}
	return fmt.Sprintf("%dx%d", width, height)
}

func raccoonString(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func raccoonWholeNumber(value any) string {
	switch typed := value.(type) {
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	case float32:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case string:
		return strings.TrimSpace(typed)
	default:
		return fmt.Sprint(value)
	}
}

func parseRaccoonImage(payload map[string]any) (providers.MediaImageResult, error) {
	root := payload
	if nested, ok := payload["data"].(map[string]any); ok {
		if _, hasItems := nested["data"]; hasItems {
			root = nested
		}
	}
	var first map[string]any
	if items, ok := root["data"].([]any); ok && len(items) > 0 {
		first, _ = items[0].(map[string]any)
	}
	if first == nil {
		if direct, ok := root["data"].(map[string]any); ok {
			first = direct
		}
	}
	if first == nil {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "empty_result", Message: "上游返回成功，但 data[0] 里既没有 url 也没有 b64_json",
		}
	}

	result := providers.MediaImageResult{}
	result.URL, _ = first["url"].(string)
	result.B64JSON, _ = first["b64_json"].(string)
	result.RevisedPrompt, _ = first["revised_prompt"].(string)
	result.URL = strings.TrimSpace(result.URL)
	result.B64JSON = strings.TrimSpace(result.B64JSON)
	if result.URL == "" && result.B64JSON == "" {
		return providers.MediaImageResult{}, &providers.MediaError{
			Code: "empty_result", Message: "上游返回成功，但 data[0] 里既没有 url 也没有 b64_json",
		}
	}
	if created, ok := raccoonNumber(root["created"]); ok {
		result.Created = int64(created)
	}
	if result.Created == 0 {
		if created, ok := raccoonNumber(payload["created"]); ok {
			result.Created = int64(created)
		}
	}
	for _, source := range []map[string]any{root, payload} {
		if usage, ok := source["usage"].(map[string]any); ok {
			if credit, ok := raccoonNumber(usage["credit"]); ok {
				value := credit
				result.Credit = &value
				break
			}
		}
	}
	return result, nil
}

func raccoonNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		return number, err == nil
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return number, err == nil
	default:
		return 0, false
	}
}

// SubmitVideo implements providers.MediaProvider. Raccoon's video surface is
// not implemented yet; the stable no_media_model code keeps the platform's
// error mapping deterministic.
func (p *Provider) SubmitVideo(ctx context.Context, req providers.MediaRequest) (providers.MediaVideoSubmit, error) {
	return providers.MediaVideoSubmit{}, mediaUnsupported("视频生成")
}

// PollVideo implements providers.MediaProvider.
func (p *Provider) PollVideo(ctx context.Context, account, upstreamID string) (providers.MediaVideoState, error) {
	return providers.MediaVideoState{}, mediaUnsupported("视频生成")
}

// DownloadVideo implements providers.MediaProvider.
func (p *Provider) DownloadVideo(ctx context.Context, account, url, dest string) error {
	return mediaUnsupported("视频生成")
}

// CancelVideo implements providers.MediaProvider.
func (p *Provider) CancelVideo(ctx context.Context, account, upstreamID string) error {
	return mediaUnsupported("视频生成")
}

func mediaUnsupported(surface string) error {
	return &providers.MediaError{
		Code:    "no_media_model",
		Message: "Raccoon 媒体暂不支持" + surface,
	}
}

// MediaModels fetches every usable account's catalog and returns the union of
// its image models. It does not use the chat catalog cache because the shared
// cache only stores normalized chat entries.
func (p *Pool) MediaModels(ctx context.Context) ([]providers.Model, error) {
	if p == nil {
		return nil, errors.New("raccoon: pool is nil")
	}
	if ctx == nil {
		return nil, errors.New("raccoon: nil context")
	}
	accounts := p.Accounts()
	if len(accounts) == 0 {
		return nil, nil
	}
	usable := usableCatalogAccounts(accounts)
	if len(usable) == 0 {
		return nil, nil
	}
	client := p.HTTPClient()
	if client == nil {
		return nil, errors.New("raccoon: catalog http client is not configured")
	}
	tokens := p.TokenManager()

	union := newCatalogUnion()
	var firstErr error
	fetched := 0
	for _, account := range usable {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		payload, err := p.mediaCatalogPayload(ctx, account, client, tokens)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		fetched++
		union.add(normalizeMediaCatalog(payload))
	}
	if fetched == 0 && firstErr != nil {
		return nil, firstErr
	}
	return union.modelsList(), nil
}

// mediaCatalogPayload mirrors fetchAccountCatalog's token ensure and single
// 401/403 refresh, but returns the raw payload for media normalization.
func (p *Pool) mediaCatalogPayload(
	ctx context.Context,
	account *Account,
	client *HTTPClient,
	tokens *TokenManager,
) (map[string]any, error) {
	if tokens != nil {
		if err := tokens.Ensure(ctx, account); err != nil {
			return nil, err
		}
	}
	payload, generation, err := p.requestCatalog(ctx, account, client, tokens)
	if err != nil {
		if !IsAuthError(err) || tokens == nil {
			return nil, err
		}
		if refreshErr := tokens.RefreshIfGeneration(ctx, account, generation); refreshErr != nil {
			return nil, refreshErr
		}
		payload, _, err = p.requestCatalog(ctx, account, client, tokens)
		if err != nil {
			return nil, err
		}
	}
	return payload, nil
}

// normalizeMediaCatalog extracts image models from a model_catalog response.
// Chat and video categories are ignored; an image category without explicit
// tags contributes a stable image_generation tag so clients can discover it.
func normalizeMediaCatalog(payload map[string]any) []providers.Model {
	if payload == nil {
		return nil
	}
	data := payload
	if nested, ok := payload["data"].(map[string]any); ok {
		data = nested
	}
	categories, _ := data["categories"].([]any)
	models := make([]providers.Model, 0)
	seen := make(map[string]bool)
	for _, rawCategory := range categories {
		category, ok := rawCategory.(map[string]any)
		if !ok {
			continue
		}
		categoryType := strings.ToLower(strings.TrimSpace(catalogText(category["type"])))
		if categoryType == "chat" || mediaVideoCategoryTypes[categoryType] {
			continue
		}
		items, _ := category["models"].([]any)
		for _, rawItem := range items {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			id := mediaModelID(item)
			if id == "" || seen[strings.ToLower(id)] {
				continue
			}

			tags := catalogTagList(item["tags"])
			if len(tags) == 0 {
				params, _ := item["params"].(map[string]any)
				tags = catalogTagList(params["tags"])
			}
			if containsAnyMediaTag(tags, mediaVideoTags) {
				continue
			}
			if !containsAnyMediaTag(tags, mediaImageTags) {
				if !mediaImageCategoryTypes[categoryType] {
					continue
				}
				tags = append(tags, imageCategoryTag(categoryType))
			}
			tags = withCanonicalMediaTags(tags)
			seen[strings.ToLower(id)] = true

			display := catalogTruthyText(item["display_name"])
			if strings.TrimSpace(display) == "" {
				display = catalogTruthyText(item["description"])
			}
			display = truncateRunes(strings.TrimSpace(display), maxModelDisplayRunes)
			if display == "" {
				display = id
			}
			models = append(models, mediaModelEntry(id, display, tags))
		}
	}
	return models
}

func mediaModelID(item map[string]any) string {
	id := catalogTruthyText(item["name"])
	if strings.TrimSpace(id) == "" {
		id = catalogTruthyText(item["model_name"])
	}
	if strings.TrimSpace(id) == "" {
		id = catalogTruthyText(item["id"])
	}
	return strings.TrimSpace(id)
}

func imageCategoryTag(categoryType string) string {
	switch categoryType {
	case "image_edit", "image_editing":
		return "image_edit"
	default:
		return "image_generation"
	}
}

func containsAnyMediaTag(tags []string, allowed map[string]bool) bool {
	for _, tag := range tags {
		if allowed[tag] {
			return true
		}
	}
	return false
}

// withCanonicalMediaTags preserves Raccoon's upstream tags while adding the
// platform media service's canonical vocabulary, so PickModel can select the
// same rows by text-to-image / image-to-image.
func withCanonicalMediaTags(tags []string) []string {
	out := append([]string(nil), tags...)
	add := func(tag string) {
		if !containsCatalogTag(out, tag) {
			out = append(out, tag)
		}
	}
	edit := containsCatalogTag(out, "image_edit") ||
		containsCatalogTag(out, "image_editing") ||
		containsCatalogTag(out, "image-to-image")
	if edit {
		add("image-to-image")
	}
	// Raccoon's live catalog uses a generic "image" tag. Treat it as
	// text-to-image unless the row is explicitly an edit model, so the row is
	// selectable by the shared media service instead of being listed but
	// unusable.
	if containsCatalogTag(out, "image_generation") ||
		containsCatalogTag(out, "text-to-image") ||
		(containsCatalogTag(out, "image") && !edit) {
		add("text-to-image")
	}
	return out
}

// mediaModelEntry is the provider-neutral media catalog row. It carries the
// upstream tags, canonical media tags, and the modality spelling clients read.
func mediaModelEntry(id, name string, tags []string) providers.Model {
	inputs := []string{"text"}
	if containsCatalogTag(tags, "image_edit") ||
		containsCatalogTag(tags, "image_editing") ||
		containsCatalogTag(tags, "image-to-image") {
		inputs = append(inputs, "image")
	}
	return providers.Model{
		"id":                id,
		"object":            "model",
		"owned_by":          "sensetime",
		"provider":          ProviderID,
		"name":              name,
		"tags":              append([]string(nil), tags...),
		"input_modalities":  inputs,
		"output_modalities": []string{"image"},
		"modalities": map[string]any{
			"input":  inputs,
			"output": []string{"image"},
		},
	}
}
