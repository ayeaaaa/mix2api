package raccoon

import (
	"path/filepath"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestCapabilities(t *testing.T) {
	provider := &Provider{}
	caps := provider.Capabilities()
	if caps.MediaGeneration || caps.MediaImages || caps.MediaVideos || caps.ImageInputInChat ||
		caps.AgentModelSpecs || caps.WindowProbe || caps.QuotaScan || caps.UsageLimits {
		t.Fatalf("raccoon capabilities = %#v", caps)
	}
}

func TestCapabilitiesMediaEnabled(t *testing.T) {
	provider := newTestProviderWithMedia(t)
	caps := provider.Capabilities()
	if !caps.MediaGeneration || !caps.MediaImages {
		t.Fatalf("media flags not enabled: %#v", caps)
	}
	if caps.MediaVideos {
		t.Fatalf("raccoon advertises video without an implementation: %#v", caps)
	}
}

func TestCapabilitiesMediaRequiresEnabledProvider(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := SaveConfig(store, map[string]any{
		"enabled":       false,
		"media_enabled": true,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	caps := (&Provider{store: store}).Capabilities()
	if caps.MediaGeneration || caps.MediaImages || caps.MediaVideos {
		t.Fatalf("disabled provider advertised media: %#v", caps)
	}
}
