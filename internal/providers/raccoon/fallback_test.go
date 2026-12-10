package raccoon

import (
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestResolveFallbackModelNormalizesCrossExitIDs(t *testing.T) {
	provider := newTestProvider(t)
	cases := map[string]string{
		"kimi-k3":                  "sn-kimi-k3",
		"glm-5.3":                  "sn-glm-5-3",
		"deepseek-v4.1-flash":      "sn-deepseek-v4-1-flash-1017",
		"deepseek-v4.1-flash-1017": "sn-deepseek-v4-1-flash-1017",
	}
	for requested, want := range cases {
		got, ok := provider.ResolveFallbackModel(requested)
		if !ok || got != want {
			t.Fatalf("ResolveFallbackModel(%q) = (%q, %v), want (%q, true)", requested, got, ok, want)
		}
	}
	if got, ok := provider.ResolveFallbackModel("totally-unknown"); ok || got != "" {
		t.Fatalf("unknown model = (%q, %v)", got, ok)
	}
}

func TestReadyForModelRequiresHealthyCatalogAccount(t *testing.T) {
	provider := newTestProvider(t)
	if provider.ReadyForModel("sn-kimi-k3") {
		t.Fatal("provider without accounts reported a ready model")
	}
	dir := t.TempDir()
	writePoolAuth(t, dir, "u-ready", "", time.Now().Add(time.Hour), nil)
	provider = &Provider{pool: mustPool(t, dir, Config{Enabled: true, MaxConcurrent: 1})}
	account := provider.pool.Get("u-ready")
	account.mu.Lock()
	account.Models = []providers.Model{{"id": "sn-kimi-k3"}}
	account.mu.Unlock()
	if !provider.ReadyForModel("sn-kimi-k3") {
		t.Fatal("healthy catalog account was not ready")
	}
	if provider.ReadyForModel("sn-glm-5-3") {
		t.Fatal("account was ready for a model outside its catalog")
	}
}
