package raccoon

import (
	"context"
	"errors"
	"strings"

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

// GenerateImage implements providers.MediaProvider. Task 2 replaces this stub
// with the real Raccoon image call.
func (p *Provider) GenerateImage(ctx context.Context, req providers.MediaRequest) (providers.MediaImageResult, error) {
	return providers.MediaImageResult{}, mediaUnsupported("图片生成")
}

// EditImage implements providers.MediaProvider. Task 2 replaces this stub with
// the real Raccoon image edit call.
func (p *Provider) EditImage(ctx context.Context, req providers.MediaRequest) (providers.MediaImageResult, error) {
	return providers.MediaImageResult{}, mediaUnsupported("图片编辑")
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
	if containsCatalogTag(out, "image_edit") ||
		containsCatalogTag(out, "image_editing") ||
		containsCatalogTag(out, "image-to-image") {
		add("image-to-image")
	}
	if containsCatalogTag(out, "image_generation") ||
		containsCatalogTag(out, "text-to-image") {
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
