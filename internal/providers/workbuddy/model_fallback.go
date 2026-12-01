package workbuddy

import (
	"errors"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const maxModelFallbackHops = 3

// modelFallbackSettings is the panel's opt-in 6004 model fallback chain.
type modelFallbackSettings struct {
	Enabled   bool
	AutoChain bool
	Chains    map[string][]string
}

// modelFallbackConfig reads the platform setting fail-open. A malformed
// section simply disables the feature.
func (p *Provider) modelFallbackConfig(settings map[string]any) modelFallbackSettings {
	out := modelFallbackSettings{Chains: map[string][]string{}}
	raw, _ := settings["model_fallback"].(map[string]any)
	if raw == nil {
		return out
	}
	out.Enabled, _ = raw["enabled"].(bool)
	out.AutoChain, _ = raw["auto_chain"].(bool)
	chains, _ := raw["chains"].(map[string]any)
	for source, rawTargets := range chains {
		source = strings.ToLower(strings.TrimSpace(metaText(source)))
		if source == "" {
			continue
		}
		targets := make([]string, 0, 4)
		for _, rawTarget := range metaStringList(rawTargets) {
			target := strings.TrimSpace(rawTarget)
			if target == "" || strings.EqualFold(target, source) {
				continue
			}
			targets = append(targets, target)
		}
		if len(targets) > 0 {
			out.Chains[source] = targets
		}
	}
	return out
}

// shouldModelFallback reports whether the primary failure is the 6004 quota
// cap that the chain is allowed to replace.
func (p *Provider) shouldModelFallback(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	return apiErr.Kind == KindRateLimited && apiErr.QuotaCapped
}

// fallbackCandidates returns the models to try, manual chain first and then
// (when auto_chain is on) free models followed by the rest of the catalogue.
// Virtual aliases, non-chat entries, visited models and models outside the
// API key allow-list are excluded.
func (p *Provider) fallbackCandidates(model string, cfg modelFallbackSettings, visited map[string]bool, allowed []string) []string {
	out := make([]string, 0, 4)
	seen := make(map[string]bool)
	add := func(candidate string) {
		candidate = strings.TrimSpace(candidate)
		lower := strings.ToLower(candidate)
		if candidate == "" || seen[lower] || visited[lower] ||
			virtualAliasModels[lower] || !isChatModel(candidate) {
			return
		}
		if !providers.ModelAllowed(allowed, candidate) {
			return
		}
		seen[lower] = true
		out = append(out, candidate)
	}

	for _, candidate := range cfg.Chains[strings.ToLower(strings.TrimSpace(model))] {
		add(candidate)
	}
	if cfg.AutoChain {
		for _, candidate := range p.FreeModelIDs() {
			add(candidate)
		}
		entries := p.snapshotCatalog().entries
		if len(entries) == 0 {
			entries = mergeCatalog(nil, p.realm, false, "bundled")
		}
		for _, entry := range entries {
			add(entry.ID)
		}
	}
	return out
}

// chatBodyHasQuotaCap detects the upstream 6004 quota marker in an error body.
func chatBodyHasQuotaCap(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "6004") ||
		strings.Contains(lower, "usage exceeds frequency limit")
}
