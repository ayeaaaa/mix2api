package raccoon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
		if r.URL.Path != CatalogPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(mediaCatalogFixture))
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
