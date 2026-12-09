package workbuddy

import (
	"errors"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// exitModelSuffixes are the CodeArts-style batch suffixes that otherwise
// identify the same model on a peer/backup exit. Translation strips a known
// suffix first, then tries the peer's alternate batch suffix. The target
// catalogue still decides whether the candidate is actually served.
var exitModelSuffixes = []string{"-1017", "-9999"}

// exitModelAliases are explicit cross-exit renames that cannot be derived from
// a batch suffix. The intl exit sends deepseek-v4.1-flash as the -sg build; the
// China exit still calls the same model deepseek-v4.1-flash.
var exitModelAliases = map[string]map[string]map[string]string{
	realmIntl: {
		realmCN: {
			"deepseek-v4.1-flash-sg": "deepseek-v4.1-flash",
		},
	},
}

// exitFallbackTarget is one ordered chain hop. model is the translated model
// accepted by that exit; config is the target's live snapshot so the stream is
// opened with the same settings the gate just checked.
type exitFallbackTarget struct {
	provider *Provider
	external providers.Provider
	config   Config
	model    string
}

// resolveExitModel translates model for toRealm using the bundled catalogues.
// It is the package-level form used by callers without a live provider (tests
// and the admin surface); the provider method below prefers the live target
// catalogue.
func resolveExitModel(fromRealm, toRealm, model string) (string, bool) {
	from, ok := normalizeRealm(fromRealm)
	if !ok {
		return "", false
	}
	to, ok := normalizeRealm(toRealm)
	if !ok {
		return "", false
	}
	for _, candidate := range exitModelCandidates(from, to, model) {
		if canonical, ok := staticCatalogModelID(to, candidate); ok && isChatModel(canonical) {
			return canonical, true
		}
	}
	return "", false
}

// resolveExitModel translates model for the target provider's live catalogue.
// Explicit renames win, then the exact id, then suffix/base variants. A model
// the target does not advertise is never returned, so a fallback can never
// invent a model on the peer exit.
func (p *Provider) resolveExitModel(fromRealm, toRealm, model string) (string, bool) {
	from, ok := normalizeRealm(fromRealm)
	if !ok {
		return "", false
	}
	to, ok := normalizeRealm(toRealm)
	if !ok {
		return "", false
	}
	target := p.providerForRealm(to)
	if target == nil {
		return resolveExitModel(from, to, model)
	}
	for _, candidate := range exitModelCandidates(from, to, model) {
		if canonical, ok := target.catalogModelID(candidate); ok && isChatModel(canonical) {
			return canonical, true
		}
	}
	return "", false
}

// exitModelCandidates returns the deterministic translation candidates. The
// explicit alias is tried before the exact id because it encodes a real rename;
// batch suffixes are then expanded in both directions (base, alternate suffix,
// and base-plus-suffix) but only the target catalogue can accept one.
func exitModelCandidates(fromRealm, toRealm, model string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	out := make([]string, 0, 8)
	seen := make(map[string]bool)
	add := func(candidate string) {
		candidate = strings.TrimSpace(candidate)
		lower := strings.ToLower(candidate)
		if candidate == "" || seen[lower] {
			return
		}
		seen[lower] = true
		out = append(out, candidate)
	}

	if aliases, ok := exitModelAliases[fromRealm]; ok {
		if targets, ok := aliases[toRealm]; ok {
			if mapped, ok := targets[strings.ToLower(model)]; ok {
				add(mapped)
			}
		}
	}
	add(model)

	base, suffix := splitExitModelSuffix(model)
	if suffix != "" {
		add(base)
		for _, alternate := range exitModelSuffixes {
			if alternate != suffix {
				add(base + alternate)
			}
		}
		return out
	}
	for _, alternate := range exitModelSuffixes {
		add(model + alternate)
	}
	return out
}

func splitExitModelSuffix(model string) (string, string) {
	lower := strings.ToLower(model)
	for _, suffix := range exitModelSuffixes {
		if strings.HasSuffix(lower, suffix) && len(model) > len(suffix) {
			return strings.TrimSpace(model[:len(model)-len(suffix)]), suffix
		}
	}
	return model, ""
}

// staticCatalogModelID resolves a candidate against the bundled realm table and
// returns the catalog's canonical spelling.
func staticCatalogModelID(realm, model string) (string, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", false
	}
	for _, entry := range staticCatalogForRealm(realm) {
		if entry.ID == model {
			return entry.ID, true
		}
	}
	for _, entry := range staticCatalogForRealm(realm) {
		if strings.EqualFold(entry.ID, model) {
			return entry.ID, true
		}
	}
	return "", false
}

// catalogModelID resolves a candidate against this provider's live/last-good
// catalogue, then the bundled table. It performs no network I/O.
func (p *Provider) catalogModelID(model string) (string, bool) {
	model = strings.TrimSpace(model)
	if p == nil || model == "" {
		return "", false
	}
	entries := p.snapshotCatalog().entries
	if len(entries) == 0 {
		entries = mergeCatalog(nil, p.realm, false, "bundled")
	}
	for _, entry := range entries {
		if entry.ID == model {
			return entry.ID, true
		}
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.ID, model) {
			return entry.ID, true
		}
	}
	if _, ok := staticMetaForRealm(p.realm, model); ok {
		return model, true
	}
	return "", false
}

// exitFallbackTargets returns the ordered, gated exits to try after the primary
// exit failed. The legacy intl→cn switch remains the fallback when no chain is
// configured; a configured chain is authoritative so operators can order and
// prune exits explicitly.
func (p *Provider) exitFallbackTargets(
	req providers.ChatRequest,
	model string,
	primaryErr error,
	cfg Config,
) []exitFallbackTarget {
	if p == nil {
		return nil
	}
	if req.AllowRealmFallback != nil && !*req.AllowRealmFallback {
		return nil
	}
	if req.Headers != nil && strings.TrimSpace(req.Headers.Get("X-Realm")) != "" {
		return nil
	}
	var apiErr *APIError
	if !errors.As(primaryErr, &apiErr) || apiErr == nil {
		return nil
	}
	if apiErr.Kind != KindRateLimited && apiErr.Kind != KindUnavailable {
		return nil
	}

	if len(cfg.RealmFallbackChain) > 0 {
		targets := make([]exitFallbackTarget, 0, len(cfg.RealmFallbackChain))
		for _, realm := range cfg.RealmFallbackChain {
			if realm == p.realm {
				continue
			}
			if realm == "raccoon" {
				external := p.raccoonFallbackTarget()
				if external == nil {
					continue
				}
				targetModel, ok := external.ResolveFallbackModel(model)
				if !ok || !providers.ModelAllowed(req.AllowedModels, targetModel) {
					continue
				}
				if !external.ReadyForModel(targetModel) {
					continue
				}
				targets = append(targets, exitFallbackTarget{
					external: external,
					model:    targetModel,
				})
				continue
			}
			peer := p.providerForRealm(realm)
			if peer == nil {
				continue
			}
			peerCfg := peer.refreshChatConfig()
			if !peerCfg.Enabled {
				continue
			}
			targetModel, ok := p.resolveExitModel(p.realm, realm, model)
			if !ok || !providers.ModelAllowed(req.AllowedModels, targetModel) {
				continue
			}
			peerPool := peer.Pool()
			if peerPool == nil || peerPool.CountReady(targetModel) == 0 {
				continue
			}
			targets = append(targets, exitFallbackTarget{
				provider: peer,
				config:   peerCfg,
				model:    targetModel,
			})
		}
		return targets
	}

	if !p.shouldRealmFallback(req, model, primaryErr, cfg) {
		return nil
	}
	peer := p.Peer()
	if peer == nil {
		return nil
	}
	peerCfg := peer.refreshChatConfig()
	if !peerCfg.Enabled {
		return nil
	}
	return []exitFallbackTarget{{
		provider: peer,
		config:   peerCfg,
		model:    model,
	}}
}
