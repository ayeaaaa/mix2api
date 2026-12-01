package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func catalogPayloadWithPromotions(ids []string, meta map[string]map[string]any, promotions []any) map[string]any {
	payload := catalogPayload(ids, meta, nil)
	payload["data"].(map[string]any)["modelPromotions"] = promotions
	return payload
}

func testModelPromotion(modelID string, from, until string, priority int64) map[string]any {
	return map[string]any{
		"enabled":  true,
		"kind":     "discount",
		"modelIds": []any{modelID},
		"discount": map[string]any{
			"discountedCredits": "0x",
			"displayMode":       "replace",
			"factor":            0,
		},
		"priority": priority,
		"schedule": map[string]any{
			"timezone":   "Asia/Shanghai",
			"validFrom":  from,
			"validUntil": until,
		},
	}
}

// TestCatalogModelsUsesActiveModelPromotion reproduces the Global WorkBuddy
// "Free now" promotion: /v3/config reports the promoted model at x0.00 in both
// models[] and modelPromotions[]. The bundled snapshot still has the old paid
// price, so mergeCatalog must not treat the live free price as a placeholder.
func TestCatalogModelsUsesActiveModelPromotion(t *testing.T) {
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":   "promo-account",
		"realm": realmIntl,
	})
	ids := []string{"deepseek-v4.1-flash", "deepseek-v4.1-flash-sg", "hy3"}
	payload := catalogPayload(ids, map[string]map[string]any{
		"deepseek-v4.1-flash":    {"credits": "x0.00"},
		"deepseek-v4.1-flash-sg": {"credits": "x0.11"},
		"hy3":                    {"credits": "x0.00"},
	}, nil)
	payload["data"].(map[string]any)["modelPromotions"] = []any{
		map[string]any{
			"enabled": true,
			"kind":    "discount",
			"modelIds": []any{
				"deepseek-v4.1-flash",
			},
			"discount": map[string]any{
				"discountedCredits": "0x",
				"displayMode":       "replace",
				"factor":            0,
			},
			"schedule": map[string]any{
				"timezone":   "Asia/Shanghai",
				"validFrom":  "2020-01-01T00:00:00+08:00",
				"validUntil": "2099-01-01T00:00:00+08:00",
			},
		},
	}
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, payload), nil
	})

	models, err := provider.Models(context.Background(), true)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	deepseek := catalogModelByID(t, models, "deepseek-v4.1-flash")
	if got := deepseek["credits"]; got != "x0.00" {
		t.Fatalf("promoted model credits = %v, want x0.00", got)
	}
	if free, _ := deepseek["free"].(bool); !free {
		t.Fatal("promoted model should be marked free")
	}
	sibling := catalogModelByID(t, models, "deepseek-v4.1-flash-sg")
	if got := sibling["credits"]; got != "x0.11" {
		t.Fatalf("unpromoted sibling credits = %v, want x0.11", got)
	}
}

func TestCatalogPromotionOverridesLiveListPrice(t *testing.T) {
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":   "promo-priced-account",
		"realm": realmIntl,
	})
	payload := catalogPayloadWithPromotions(
		[]string{"deepseek-v4.1-flash", "deepseek-v4.1-flash-sg"},
		map[string]map[string]any{
			"deepseek-v4.1-flash":    {"credits": "x0.11"},
			"deepseek-v4.1-flash-sg": {"credits": "x0.11"},
		},
		[]any{testModelPromotion("deepseek-v4.1-flash", "2020-01-01T00:00:00+08:00", "2099-01-01T00:00:00+08:00", 200)},
	)
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, payload), nil
	})

	models, err := provider.Models(context.Background(), true)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	deepseek := catalogModelByID(t, models, "deepseek-v4.1-flash")
	if got := deepseek["credits"]; got != "x0.00" {
		t.Fatalf("promoted model credits = %v, want x0.00", got)
	}
	if free, _ := deepseek["free"].(bool); !free {
		t.Fatal("promoted model should be marked free")
	}
	sibling := catalogModelByID(t, models, "deepseek-v4.1-flash-sg")
	if got := sibling["credits"]; got != "x0.11" {
		t.Fatalf("unpromoted sibling credits = %v, want x0.11", got)
	}
}

func TestCatalogExpiredPromotionKeepsBundledPaidPrice(t *testing.T) {
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":   "expired-promo-account",
		"realm": realmIntl,
	})
	// The desktop cache shape (source=cache) keeps #774 protection, so the
	// expired promotion leaves the bundled paid price in place.
	payload := desktopCatalogPayload(
		[]string{"deepseek-v4.1-flash"},
		map[string]map[string]any{
			"deepseek-v4.1-flash": {"credits": "x0.00"},
		},
	)
	payload["modelPromotions"] = []any{
		testModelPromotion("deepseek-v4.1-flash", "2020-01-01T00:00:00+08:00", "2020-01-02T00:00:00+08:00", 200),
	}
	provider.catalogDesktopPath = func(string) string {
		path := filepath.Join(t.TempDir(), "acc-product-config-v3.json")
		data, _ := json.Marshal(payload)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write cache: %v", err)
		}
		return path
	}

	models, err := provider.Models(context.Background(), true)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	deepseek := catalogModelByID(t, models, "deepseek-v4.1-flash")
	if got := deepseek["credits"]; got != "x0.11" {
		t.Fatalf("expired promotion credits = %v, want bundled x0.11", got)
	}
	if free, _ := deepseek["free"].(bool); free {
		t.Fatal("expired promotion must not mark the model free")
	}
}

func TestActiveModelPromotionsHonorsPriorityAndEnabled(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	low := testModelPromotion("target", "2020-01-01T00:00:00+08:00", "2099-01-01T00:00:00+08:00", 10)
	high := testModelPromotion("target", "2020-01-01T00:00:00+08:00", "2099-01-01T00:00:00+08:00", 99)
	high["discount"].(map[string]any)["factor"] = 0.5
	high["discount"].(map[string]any)["discountedCredits"] = "0.10x"
	disabled := testModelPromotion("disabled", "2020-01-01T00:00:00+08:00", "2099-01-01T00:00:00+08:00", 200)
	disabled["enabled"] = false
	payload := map[string]any{"data": map[string]any{"modelPromotions": []any{low, high, disabled}}}

	got := activeModelPromotions(payload, now)
	if promotion := got["target"]; promotion.Credits != "x0.10" {
		t.Fatalf("priority promotion = %#v, want x0.10", promotion)
	}
	if _, ok := got["disabled"]; ok {
		t.Fatal("disabled promotion was applied")
	}
}
