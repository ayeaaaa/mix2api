package workbuddy

import (
	"context"
	"testing"
)

func TestCatalogStaticRemovesHy3AndAddsV273Models(t *testing.T) {
	newModels := []string{"hy4std", "hy4flash", "hy4flash-free", "minimax-m4", "glm-5.4"}
	for _, realm := range []string{realmIntl, realmCN} {
		ids := staticCatalogIDs(realm)
		for _, removed := range []string{"hy3", "hy3-x"} {
			if containsString(ids, removed) {
				t.Fatalf("%s static catalog still contains removed model %q: %v", realm, removed, ids)
			}
		}
		for _, added := range newModels {
			if !containsString(ids, added) {
				t.Fatalf("%s static catalog missing new model %q: %v", realm, added, ids)
			}
			meta, ok := staticMetaForRealm(realm, added)
			if !ok || meta["name"] == nil || meta["name"] == "" {
				t.Fatalf("%s static metadata for %q = %#v/%v", realm, added, meta, ok)
			}
			if got := mapInt64(meta["maxInputTokens"]); got <= 0 {
				t.Fatalf("%s %s maxInputTokens = %d", realm, added, got)
			}
			if got := mapInt64(meta["maxOutputTokens"]); got <= 0 {
				t.Fatalf("%s %s maxOutputTokens = %d", realm, added, got)
			}
		}
		if meta, ok := staticMetaForRealm(realm, "hy4flash-free"); !ok || !creditsIsFree(meta["credits"]) {
			t.Fatalf("%s hy4flash-free should be free: %#v", realm, meta)
		}
	}

	provider, _ := providerWithAccount(t, realmIntl)
	models, err := provider.Models(context.Background(), false)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	ids := catalogModelIDs(models)
	for _, removed := range []string{"hy3", "hy3-x"} {
		if containsString(ids, removed) {
			t.Fatalf("bundled intl models still advertise %q: %v", removed, ids)
		}
	}
	for _, added := range newModels {
		if !containsString(ids, added) {
			t.Fatalf("bundled intl models missing %q: %v", added, ids)
		}
	}

	cnProvider, _ := providerWithAccount(t, realmCN)
	cnModels, err := cnProvider.Models(context.Background(), false)
	if err != nil {
		t.Fatalf("Models(cn): %v", err)
	}
	cnIDs := catalogModelIDs(cnModels)
	for _, removed := range []string{"hy3", "hy3-x"} {
		if containsString(cnIDs, removed) {
			t.Fatalf("bundled cn models still advertise %q: %v", removed, cnIDs)
		}
	}
	for _, added := range newModels {
		if !containsString(cnIDs, added) {
			t.Fatalf("bundled cn models missing %q: %v", added, cnIDs)
		}
	}
}
