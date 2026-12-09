package raccoon

import "testing"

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
