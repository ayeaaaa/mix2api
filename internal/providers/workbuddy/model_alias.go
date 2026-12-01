package workbuddy

import (
	"os"
	"strings"
)

// intlModelAliases maps a client-visible logical id to the id the intl
// upstream currently accepts. The intl exit renamed deepseek-v4.1-flash to the
// "-sg" build; keeping the logical id in catalog/client responses avoids
// changing API-key allowlists and usage attribution.
var intlModelAliases = map[string]string{
	"deepseek-v4.1-flash": "deepseek-v4.1-flash-sg",
}

type intlModelAliasModeValue int

const (
	intlModelAliasAuto intlModelAliasModeValue = iota
	intlModelAliasOff
	intlModelAliasForce
)

func intlModelAliasMode() intlModelAliasModeValue {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WB_INTL_MODEL_ALIAS"))) {
	case "0", "false", "no", "off":
		return intlModelAliasOff
	case "1", "true", "yes", "on", "force":
		return intlModelAliasForce
	default:
		return intlModelAliasAuto
	}
}

func intlModelAliasEnabled() bool {
	return intlModelAliasMode() != intlModelAliasOff
}

func intlModelAlias(name, realm string) string {
	if realm != realmIntl || !intlModelAliasEnabled() {
		return name
	}
	if target, ok := intlModelAliases[strings.ToLower(strings.TrimSpace(name))]; ok {
		return target
	}
	return name
}

// Provider holds the live model-id set from the last successful remote
// /v3/config fetch (guarded by catalogStateMu). It stores the raw upstream
// ids before curation/merge, because the curated list also blends in the
// bundled snapshot, which always contains the logical id.

// setLiveModelIDs records the raw remote catalogue model ids. An empty or
// nil slice clears the state so a cold process keeps the legacy fallback.
func (p *Provider) setLiveModelIDs(ids []string) {
	if p == nil {
		return
	}
	live := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if id != "" {
			live[id] = true
		}
	}
	p.catalogStateMu.Lock()
	p.liveModelIDs = live
	p.catalogStateMu.Unlock()
}

// liveModelID returns whether the lower-cased model id was present in the
// last raw remote catalogue.
func (p *Provider) liveModelID(model string) bool {
	if p == nil {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(model))
	if id == "" {
		return false
	}
	p.catalogStateMu.RLock()
	defer p.catalogStateMu.RUnlock()
	return p.liveModelIDs[id]
}

// resolveIntlModelAlias is the outbound model resolver for this provider.
// It applies the same WB_INTL_MODEL_ALIAS switch as the package-level
// helper, but the default "auto" mode consults the live remote catalogue:
// a model the live /v3/config still advertises is sent verbatim, while one
// the live catalogue dropped falls back to the renamed -sg build.
func (p *Provider) resolveIntlModelAlias(name string) string {
	if p == nil {
		return name
	}
	if p.realm != realmIntl {
		return name
	}
	switch intlModelAliasMode() {
	case intlModelAliasForce:
		return intlModelAlias(name, p.realm)
	case intlModelAliasOff:
		return name
	}
	if p.liveModelID(name) {
		return name
	}
	return intlModelAlias(name, p.realm)
}
