package raccoon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/media"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// mediaCatalogFixture is a model_catalog response with a chat category, an
// image category, and a video category. The media surface must expose only the
// image models and keep the upstream tags intact.
const mediaCatalogFixture = `{
  "code": 0,
  "data": {
    "categories": [
      {
        "type": "chat",
        "models": [
          {"name": "raccoon-090dd3", "display_name": "Raccoon-Work", "tags": ["general"]}
        ]
      },
      {
        "type": "image",
        "models": [
          {"name": "raccoon-image-alpha", "display_name": "Raccoon Image Alpha", "tags": ["image_generation"]},
          {"name": "raccoon-image-alpha-edit", "display_name": "Raccoon Image Alpha Edit", "tags": ["image_edit"]}
        ]
      },
      {
        "type": "video",
        "models": [
          {"name": "raccoon-video-alpha", "display_name": "Raccoon Video Alpha", "tags": ["text-to-video"]}
        ]
      }
    ]
  }
}`

// newTestProvider builds a provider with media disabled by default. It does not
// contact upstream: capability checks are configuration-only.
func newTestProvider(t *testing.T) *Provider {
	t.Helper()
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	pool := mustPool(t, dir, Config{Enabled: true, MaxConcurrent: 1})
	return &Provider{
		store:       store,
		accountsDir: dir,
		pool:        pool,
		baseURL:     "http://127.0.0.1",
		now:         time.Now,
	}
}

// newTestProviderWithMedia builds an enabled provider whose media flag is on
// and whose pool points at a fake catalog upstream.
func newTestProviderWithMedia(t *testing.T) *Provider {
	t.Helper()
	return newTestProviderWithMediaHandler(t, nil)
}

// newTestProviderWithMediaHandler is newTestProviderWithMedia plus an image
// endpoint handler. Catalog requests are always served locally.
func newTestProviderWithMediaHandler(t *testing.T, imageHandler http.HandlerFunc) *Provider {
	t.Helper()
	dir := t.TempDir()
	writePoolAuth(t, dir, "u-media", "", poolExpiry(time.Now()), nil)

	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := SaveConfig(store, map[string]any{
		"enabled":       true,
		"media_enabled": true,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == CatalogPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(mediaCatalogFixture))
			return
		}
		if imageHandler != nil {
			imageHandler(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	pool := mustPool(t, dir, Config{Enabled: true, MaxConcurrent: 1})
	configureChatPool(t, pool, upstream.URL)
	return &Provider{
		store:       store,
		accountsDir: dir,
		pool:        pool,
		baseURL:     upstream.URL,
		now:         time.Now,
	}
}

func TestRaccoonMediaDisabledByDefault(t *testing.T) {
	p := newTestProvider(t)
	caps := p.Capabilities()
	if caps.MediaGeneration || caps.MediaImages {
		t.Fatalf("media enabled by default: %#v", caps)
	}
}

func TestRaccoonMediaModelsExposeImageTag(t *testing.T) {
	p := newTestProviderWithMedia(t)
	models, err := p.MediaModels(context.Background(), ProviderRealm)
	if err != nil {
		t.Fatalf("MediaModels: %v", err)
	}
	found := false
	for _, model := range models {
		tags := catalogTagList(model["tags"])
		if containsCatalogTag(tags, "text-to-video") {
			t.Fatalf("video model leaked into image catalog: %#v", model)
		}
		if containsCatalogTag(tags, "image_generation") {
			found = true
			if model["id"] != "raccoon-image-alpha" {
				t.Fatalf("image model id = %#v", model["id"])
			}
			if _, ok := model["modalities"]; !ok {
				t.Fatalf("image model has no modalities: %#v", model)
			}
		}
	}
	if !found {
		t.Fatalf("no model with image_generation tag: %#v", models)
	}

	// The shared media service selects models through PickModel with the
	// canonical tags. A Raccoon row must therefore be selectable by them even
	// though its upstream tags use image_generation/image_edit spellings.
	generation, err := media.PickModel(models, "raccoon-image-alpha", media.TagTextToImage)
	if err != nil {
		t.Fatalf("PickModel(text-to-image): %v", err)
	}
	if generation["id"] != "raccoon-image-alpha" {
		t.Fatalf("generation model = %#v", generation)
	}
	edit, err := media.PickModel(models, "raccoon-image-alpha-edit", media.TagImageToImage)
	if err != nil {
		t.Fatalf("PickModel(image-to-image): %v", err)
	}
	if edit["id"] != "raccoon-image-alpha-edit" {
		t.Fatalf("edit model = %#v", edit)
	}
}

func TestRaccoonMediaVideoStubsReturnNoMediaModel(t *testing.T) {
	p := newTestProviderWithMedia(t)
	req := providers.MediaRequest{Realm: ProviderRealm, Model: "raccoon-video-alpha", Prompt: "hello"}

	var mediaErr *providers.MediaError
	if _, err := p.SubmitVideo(context.Background(), req); !errors.As(err, &mediaErr) || mediaErr.Code != "no_media_model" {
		t.Fatalf("SubmitVideo error = %v, want no_media_model", err)
	}
	if _, err := p.PollVideo(context.Background(), "u-media", "task-1"); !errors.As(err, &mediaErr) || mediaErr.Code != "no_media_model" {
		t.Fatalf("PollVideo error = %v, want no_media_model", err)
	}
	if err := p.DownloadVideo(context.Background(), "u-media", "https://example.test/v.mp4", filepath.Join(t.TempDir(), "v.mp4")); !errors.As(err, &mediaErr) || mediaErr.Code != "no_media_model" {
		t.Fatalf("DownloadVideo error = %v, want no_media_model", err)
	}
	if err := p.CancelVideo(context.Background(), "u-media", "task-1"); !errors.As(err, &mediaErr) || mediaErr.Code != "no_media_model" {
		t.Fatalf("CancelVideo error = %v, want no_media_model", err)
	}
}

const (
	raccoonImageGenPath   = "/api/web/llm/v2/images/gen"
	raccoonImageEditsPath = "/api/web/llm/v2/images/edits"
)

func mediaRequest(model, prompt string, body map[string]any) providers.MediaRequest {
	return providers.MediaRequest{
		Realm:  ProviderRealm,
		Model:  model,
		Prompt: prompt,
		Params: map[string]any{"size": "1024x1024"},
		Body:   body,
	}
}

func TestRaccoonImageGenerationJSON(t *testing.T) {
	var gotPath, gotType string
	var gotBody map[string]any
	p := newTestProviderWithMediaHandler(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"created":1700000000,"data":[{"url":"https://cdn.example/out.png","revised_prompt":"a cat"}],"usage":{"credit":5.5}}`)
	})

	result, err := p.GenerateImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "a cat",
		map[string]any{"model": "raccoon-image-gen", "prompt": "a cat", "size": "1024x1024"},
	))
	if err != nil {
		t.Fatalf("GenerateImage: %v", err)
	}
	if gotPath != raccoonImageGenPath {
		t.Fatalf("upstream path = %q, want %q", gotPath, raccoonImageGenPath)
	}
	if !strings.HasPrefix(gotType, "application/json") {
		t.Fatalf("content type = %q", gotType)
	}
	if gotBody["prompt"] != "a cat" || gotBody["size"] != "1024x1024" {
		t.Fatalf("upstream body = %#v", gotBody)
	}
	if _, ok := gotBody["model"]; ok {
		t.Fatalf("Raccoon image body must not include model: %#v", gotBody)
	}
	if result.URL != "https://cdn.example/out.png" || result.RevisedPrompt != "a cat" {
		t.Fatalf("result = %#v", result)
	}
	if result.Credit == nil || *result.Credit != 5.5 {
		t.Fatalf("credit = %#v", result.Credit)
	}
	if result.Account != "u-media" || result.Kind != "image" || result.Created != 1700000000 {
		t.Fatalf("result metadata = %#v", result)
	}
}

func TestRaccoonImageEditMultipart(t *testing.T) {
	imageBytes := []byte("\x89PNG\r\n\x1a\nfake-raccoon-image")
	imageData := "data:image/png;base64," + base64.StdEncoding.EncodeToString(imageBytes)

	var gotType string
	var gotPrompt, gotSize, gotFilename, gotFileType string
	var gotBytes []byte
	p := newTestProviderWithMediaHandler(t, func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotPrompt = r.FormValue("prompt")
		gotSize = r.FormValue("size")
		file, header, err := r.FormFile("image")
		if err != nil {
			t.Errorf("form file: %v", err)
			http.Error(w, "missing image", http.StatusBadRequest)
			return
		}
		defer file.Close()
		gotFilename = header.Filename
		gotFileType = header.Header.Get("Content-Type")
		gotBytes, _ = io.ReadAll(file)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"created":1700000001,"data":[{"b64_json":"ZWRpdA=="}],"usage":{"credit":3.25}}`)
	})

	result, err := p.EditImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "add a hat",
		map[string]any{
			"prompt": "add a hat",
			"size":   "1024x1024",
			"image":  []any{imageData},
		},
	))
	if err != nil {
		t.Fatalf("EditImage: %v", err)
	}
	if !strings.HasPrefix(gotType, "multipart/form-data") {
		t.Fatalf("content type = %q", gotType)
	}
	if gotPrompt != "add a hat" || gotSize != "1024x1024" {
		t.Fatalf("multipart fields prompt=%q size=%q", gotPrompt, gotSize)
	}
	if gotFilename != "image_0.png" || !strings.HasPrefix(gotFileType, "image/png") {
		t.Fatalf("image part filename=%q type=%q", gotFilename, gotFileType)
	}
	if string(gotBytes) != string(imageBytes) {
		t.Fatalf("upstream image bytes = %q, want %q", gotBytes, imageBytes)
	}
	if result.B64JSON != "ZWRpdA==" || result.Credit == nil || *result.Credit != 3.25 {
		t.Fatalf("result = %#v", result)
	}
}

func TestRaccoonImageSizeClamp(t *testing.T) {
	var gotSize string
	p := newTestProviderWithMediaHandler(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		gotSize, _ = body["size"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"url":"https://cdn.example/clamped.png"}]}`)
	})

	_, err := p.GenerateImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "x",
		map[string]any{"prompt": "x", "size": "9999x9999"},
	))
	if err != nil {
		t.Fatalf("GenerateImage: %v", err)
	}
	if gotSize != "3840x2160" {
		t.Fatalf("clamped size = %q, want 3840x2160", gotSize)
	}
}

func TestRaccoonImageErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "bad request", status: http.StatusBadRequest, body: `{"message":"bad prompt"}`, want: "invalid_request"},
		{name: "payment required", status: http.StatusPaymentRequired, body: `{"message":"insufficient credits"}`, want: "no_credit"},
		{name: "rate limited", status: http.StatusTooManyRequests, body: `{"message":"slow down"}`, want: "rate_limit"},
		{name: "upstream", status: http.StatusInternalServerError, body: `{"message":"boom"}`, want: "upstream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProviderWithMediaHandler(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := p.GenerateImage(context.Background(), mediaRequest(
				"raccoon-image-gen", "x",
				map[string]any{"prompt": "x", "size": "1024x1024"},
			))
			var mediaErr *providers.MediaError
			if !errors.As(err, &mediaErr) || mediaErr == nil {
				t.Fatalf("error = %v, want *providers.MediaError", err)
			}
			if mediaErr.Code != tc.want {
				t.Fatalf("code = %q, want %q (message %q)", mediaErr.Code, tc.want, mediaErr.Message)
			}
			if mediaErr.Status != tc.status {
				t.Fatalf("status = %d, want %d", mediaErr.Status, tc.status)
			}
		})
	}
}

func TestMediaRaccoonSharedServiceSelection(t *testing.T) {
	p := newTestProviderWithMediaHandler(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != raccoonImageGenPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"created":1700000002,"data":[{"b64_json":"c2hhcmVk"}],"usage":{"credit":2.5}}`)
	})

	cfg := media.DefaultConfig()
	cfg.Enabled = true
	cfg.Realm = ProviderRealm
	tasks := media.NewTaskStore(media.TaskStoreOptions{Dir: t.TempDir()})
	service := media.NewService(media.ServiceOptions{
		ConfigFunc: func() media.Config { return cfg },
		Providers:  []providers.Provider{p},
		Pricing:    media.NewPricing(t.TempDir()),
		Tasks:      tasks,
	})
	t.Cleanup(service.Tasks.Stop)
	response, err := service.GenerateImage(context.Background(), media.ImageRequest{
		Model: "raccoon-image-alpha", Prompt: "a cat", Size: "1024x1024",
	})
	if err != nil {
		t.Fatalf("service.GenerateImage: %v", err)
	}
	if response.Model != "raccoon-image-alpha" || response.Mode != "generate" {
		t.Fatalf("response = %#v", response)
	}
	if len(response.Data) != 1 || response.Data[0]["b64_json"] != "c2hhcmVk" {
		t.Fatalf("response data = %#v", response.Data)
	}
	if response.Credit == nil || *response.Credit != 2.5 {
		t.Fatalf("response credit = %#v", response.Credit)
	}
}

func TestRaccoonImageRequiresMediaEnabled(t *testing.T) {
	p := newTestProvider(t)
	_, err := p.GenerateImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "x", map[string]any{"prompt": "x"},
	))
	var mediaErr *providers.MediaError
	if !errors.As(err, &mediaErr) || mediaErr == nil || mediaErr.Code != "no_route" {
		t.Fatalf("error = %v, want no_route", err)
	}
}

func TestRaccoonMediaModelsNormalizeGenericImageTag(t *testing.T) {
	payload := map[string]any{
		"data": map[string]any{
			"categories": []any{
				map[string]any{
					"type": "生图模型",
					"models": []any{
						map[string]any{
							"name":         "raccoon-image-gen",
							"display_name": "小浣熊生图",
							"tags":         []any{"image"},
						},
					},
				},
			},
		},
	}
	models := normalizeMediaCatalog(payload)
	if len(models) != 1 {
		t.Fatalf("models = %#v", models)
	}
	tags := catalogTagList(models[0]["tags"])
	if !containsCatalogTag(tags, "text-to-image") {
		t.Fatalf("generic image tag was not normalized: %#v", tags)
	}
	if _, err := media.PickModel(models, "raccoon-image-gen", media.TagTextToImage); err != nil {
		t.Fatalf("PickModel(text-to-image): %v", err)
	}
}
