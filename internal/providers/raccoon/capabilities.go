package raccoon

import "github.com/ayeaaaa/mix2api-v2/internal/providers"

// Capabilities reports Raccoon's optional platform surfaces. Media is opt-in
// through raccoon.media_enabled and is image-only; video stays unimplemented.
func (p *Provider) Capabilities() providers.Capabilities {
	if p == nil || p.store == nil {
		return providers.Capabilities{}
	}
	cfg := LoadConfig(p.store)
	if !cfg.MediaEnabled {
		return providers.Capabilities{}
	}
	return providers.Capabilities{
		MediaGeneration: true,
		MediaImages:     true,
	}
}
