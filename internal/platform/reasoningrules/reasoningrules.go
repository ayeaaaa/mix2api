// Package reasoningrules is the platform-facing name for the shared per-model
// reasoning effort rule resolver. The implementation lives in
// internal/core/reasoningrules so provider outlets can import it without
// crossing the provider→platform boundary.
package reasoningrules

import (
	"encoding/json"

	corerules "github.com/ayeaaaa/mix2api-v2/internal/core/reasoningrules"
)

// SettingKey is the settings.json key holding per-model reasoning rules.
const SettingKey = corerules.SettingKey

// Rule is one normalized model reasoning rule.
type Rule = corerules.Rule

// Rules maps normalized model IDs to usable rules.
type Rules = corerules.Rules

// ValidEffort reports whether level is a supported reasoning level.
func ValidEffort(level string) bool { return corerules.ValidEffort(level) }

// NormalizeModel trims and lowercases a model ID.
func NormalizeModel(model string) string { return corerules.NormalizeModel(model) }

// ParseSettings extracts usable rules from a merged settings map.
func ParseSettings(settings map[string]any) Rules { return corerules.ParseSettings(settings) }

// Parse extracts usable rules from a raw decoded settings value.
func Parse(raw any) Rules { return corerules.Parse(raw) }

// ValidatePatch strictly validates a settings save patch.
func ValidatePatch(raw any) (Rules, error) { return corerules.ValidatePatch(raw) }

// Merge returns a new rule table with patch applied over base.
func Merge(base, patch Rules) Rules { return corerules.Merge(base, patch) }

// HasExplicitReasoningAny reports whether a decoded request body carries a
// client-supplied reasoning choice.
func HasExplicitReasoningAny(payload map[string]any) bool {
	return corerules.HasExplicitReasoningAny(payload)
}

// HasExplicitReasoningRaw reports whether a raw JSON request body carries a
// client-supplied reasoning choice.
func HasExplicitReasoningRaw(payload map[string]json.RawMessage) bool {
	return corerules.HasExplicitReasoningRaw(payload)
}

// ApplyAny applies the rule for model to a decoded request body.
func ApplyAny(payload map[string]any, rules Rules, model string) (string, bool) {
	return corerules.ApplyAny(payload, rules, model)
}

// ApplyRaw applies the rule for model to a raw JSON request body.
func ApplyRaw(payload map[string]json.RawMessage, rules Rules, model string) (string, bool) {
	return corerules.ApplyRaw(payload, rules, model)
}
