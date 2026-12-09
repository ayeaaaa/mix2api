package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCatalogArchive(t *testing.T, path string, payload map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create archive dir: %v", err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal archive: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write archive: %v", err)
	}
}

// TestCatalogRemoteOffReplaysArchiveAndHydratesLiveIDs pins the whole remote
// switch: no request-triggered or daily upstream fetch, archive pricing wins,
// generation models stay out of the chat list, and the live IDs still make the
// intl free alias resolve to the original id instead of the paid -sg build.
func TestCatalogRemoteOffReplaysArchiveAndHydratesLiveIDs(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "auto")
	provider, _ := newCatalogProvider(t, realmIntl, map[string]any{
		"workbuddy": map[string]any{
			realmIntl: map[string]any{"catalog_remote_enabled": false},
		},
	}, map[string]any{
		"uid":         "remote-off",
		"accessToken": "token-remote-off",
		"realm":       realmIntl,
	})

	archivePath := filepath.Join(t.TempDir(), "product-config-intl.json")
	provider.catalogArchivePath = func(string) string { return archivePath }
	archive := catalogPayload(
		[]string{"deepseek-v4.1-flash", "hy3", "minimax-video-h3"},
		map[string]map[string]any{
			"deepseek-v4.1-flash": {"credits": "x0.00"},
			"hy3":                 {"credits": "x0.00"},
			"minimax-video-h3":    {"tags": []any{"text-to-video"}},
		}, nil)
	writeCatalogArchive(t, archivePath, archive)

	calls := 0
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		calls++
		return nil, context.DeadlineExceeded
	})

	models, err := provider.Models(context.Background(), false)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if calls != 0 {
		t.Fatalf("remote-off Models contacted upstream %d times", calls)
	}
	ids := catalogModelIDs(models)
	if !containsString(ids, "deepseek-v4.1-flash") || !containsString(ids, "hy3") {
		t.Fatalf("archive replay lost chat models: %v", ids)
	}
	if containsString(ids, "minimax-video-h3") {
		t.Fatalf("generation model leaked into chat list: %v", ids)
	}
	if got := catalogModelByID(t, models, "deepseek-v4.1-flash")["credits"]; got != "x0.00" {
		t.Fatalf("archive credits = %v, want archive x0.00", got)
	}
	meta, ok := provider.CatalogMeta()
	if !ok || meta.Source != "archive" {
		t.Fatalf("CatalogMeta = %#v/%v, want archive", meta, ok)
	}
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("archive live-id alias = %q, want original", got)
	}

	// The daily background pass is covered by the same gate.
	result, done, err := provider.CatalogDailyRefresh(context.Background())
	if err != nil {
		t.Fatalf("CatalogDailyRefresh: %v", err)
	}
	if done || result.OK || calls != 0 {
		t.Fatalf("remote-off daily pass = %#v done=%v calls=%d", result, done, calls)
	}

	// Manual refresh is never gated: it still contacts upstream and updates the
	// archive for the next remote-off start.
	manual := catalogPayload(
		[]string{"deepseek-v4.1-flash-sg", "hy3"},
		map[string]map[string]any{
			"deepseek-v4.1-flash-sg": {"credits": "x0.11"},
			"hy3":                    {"credits": "x0.00"},
		}, nil)
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		calls++
		return catalogHTTPResponse(http.StatusOK, manual), nil
	})
	result, err = provider.RefreshCatalog(context.Background())
	if err != nil {
		t.Fatalf("RefreshCatalog: %v", err)
	}
	if !result.OK || result.Source == nil || *result.Source != "remote" || calls != 1 {
		t.Fatalf("manual refresh = %#v calls=%d", result, calls)
	}
	archived, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read refreshed archive: %v", err)
	}
	if !strings.Contains(string(archived), "deepseek-v4.1-flash-sg") {
		t.Fatalf("manual refresh did not persist the new archive: %s", archived)
	}
}

// TestCatalogRemotePersistsSuccessfulFetch verifies the archive is written at
// the default accounts-dir location, so a later remote-off start has a replay
// source without any configuration.
func TestCatalogRemotePersistsSuccessfulFetch(t *testing.T) {
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "archive-write",
		"accessToken": "token-archive-write",
		"realm":       realmIntl,
	})
	payload := catalogPayload([]string{"hy3"}, map[string]map[string]any{
		"hy3": {"credits": "x0.00"},
	}, nil)
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, payload), nil
	})
	if _, err := provider.Models(context.Background(), true); err != nil {
		t.Fatalf("Models: %v", err)
	}
	archivePath := filepath.Join(filepath.Dir(provider.store.Path), "catalog", "product-config-intl.json")
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("archive was not written at %s: %v", archivePath, err)
	}
	var stored map[string]any
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("archive is not JSON: %v", err)
	}
	if !strings.Contains(string(data), `"hy3"`) {
		t.Fatalf("archive does not carry the fetched catalogue: %s", data)
	}
}

// TestCatalogGenerationModelFilteredButMediaTagsRetained covers the upstream
// v2.4.3 filter: tag-recognised generation models are removed from the chat
// catalogue while the same payload still projects them for /v1/media/models.
func TestCatalogGenerationModelFilteredButMediaTagsRetained(t *testing.T) {
	meta := map[string]map[string]any{
		"hy3":              {"credits": "x0.00"},
		"minimax-video-h3": {"tags": []any{"text-to-video"}},
		"img-gen-2":        {"tags": []any{"image-to-image", "text-to-image"}},
		"tts-1":            {"tags": []any{"Text-To-Speech"}},
	}
	ids := []string{"hy3", "minimax-video-h3", "img-gen-2", "tts-1"}
	got := curateRemoteCatalog(realmIntl, ids, meta)
	if strings.Join(got, ",") != "hy3" {
		t.Fatalf("curated ids = %v, want only hy3", got)
	}

	payload := catalogPayload(ids, meta, nil)
	media := mediaModelsFromPayload(payload)
	mediaIDs := make([]string, 0, len(media))
	for _, model := range media {
		mediaIDs = append(mediaIDs, metaText(model["id"]))
	}
	for _, want := range []string{"minimax-video-h3", "img-gen-2"} {
		if !containsString(mediaIDs, want) {
			t.Fatalf("media catalogue lost %q: %v", want, mediaIDs)
		}
	}
	if containsString(mediaIDs, "hy3") || containsString(mediaIDs, "tts-1") {
		t.Fatalf("non media-image/video model leaked into media catalogue: %v", mediaIDs)
	}

	// Remote completion keeps a live-only model even when upstream omits a
	// credits field; hiding it made /v1/models shorter than the live catalogue.
	merged := mergeCatalog([]catalogEntry{{ID: "unknown-live", Meta: map[string]any{
		"tags": []any{"new"},
	}}}, realmIntl, true, "remote")
	if !containsString(catalogEntryIDs(merged), "unknown-live") {
		t.Fatalf("live-only unpriced model was dropped: %v", catalogEntryIDs(merged))
	}
}
