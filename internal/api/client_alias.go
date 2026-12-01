package api

import "strings"

// claudeAliasTarget resolves Claude Desktop's claude-* names to real model IDs.
// Unknown claude-* names stay untouched and are rejected by normal discovery.
func claudeAliasTarget(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(low, "claude-opus"):
		return "deepseek-v4-pro"
	case strings.HasPrefix(low, "claude-sonnet"), strings.HasPrefix(low, "claude-haiku"):
		return "deepseek-v4.1-flash"
	default:
		return ""
	}
}

// applyClientModelAlias maps a client-only model name when the panel switch is
// on. The original spelling is kept in Client for the key allow-list and error
// text; Canonical/Upstream become the real model so responses echo what ran.
func (s *Server) applyClientModelAlias(ref modelRef) modelRef {
	if s == nil || s.settings == nil || s.settings.Store == nil {
		return ref
	}
	data, err := s.settings.Store.Load()
	if err != nil {
		return ref
	}
	enabled, _ := data["claude_aliases_enabled"].(bool)
	if !enabled {
		return ref
	}
	target := claudeAliasTarget(ref.Upstream)
	if target == "" {
		return ref
	}
	ref.Client = ref.Raw
	ref.Alias = true
	ref.Upstream = target
	if ref.Qualified {
		ref.Canonical = canonicalModelID(ref.Exit, target)
	} else {
		ref.Canonical = target
	}
	return ref
}
