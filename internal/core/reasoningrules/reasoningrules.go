// Package reasoningrules parses and applies the per-model reasoning effort
// settings shared by the settings service and every provider outlet.
package reasoningrules

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// SettingKey is the settings.json key holding per-model reasoning rules.
const SettingKey = "model_reasoning_efforts"

// Rule is one normalized model reasoning rule. An empty Effort marks a
// deletion in a validated settings patch and is never kept in usable rules.
type Rule struct {
	Effort   string
	Override bool
}

// Rules maps normalized (trimmed lowercase) model IDs to usable rules.
type Rules map[string]Rule

var validLevels = map[string]bool{
	"none":    true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
	"max":     true,
}

// ValidEffort reports whether level is one of the supported reasoning levels.
// It expects an already normalized (trimmed lowercase) value.
func ValidEffort(level string) bool {
	return validLevels[level]
}

// NormalizeModel trims and lowercases a model ID for rule lookup and storage.
func NormalizeModel(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

// Lookup returns the rule for model, matching case-insensitively and ignoring
// surrounding whitespace.
func (r Rules) Lookup(model string) (Rule, bool) {
	if len(r) == 0 {
		return Rule{}, false
	}
	rule, ok := r[NormalizeModel(model)]
	if !ok || rule.Effort == "" {
		return Rule{}, false
	}
	return rule, true
}

// ParseSettings extracts usable rules from a merged settings map. Missing
// values and malformed entries are ignored, matching a hand-edited file.
func ParseSettings(settings map[string]any) Rules {
	if settings == nil {
		return Rules{}
	}
	return Parse(settings[SettingKey])
}

// Parse extracts usable rules from a raw decoded settings value. Malformed
// entries and entries with an empty effort are ignored.
func Parse(raw any) Rules {
	rules := Rules{}
	var entries map[string]any
	switch typed := raw.(type) {
	case map[string]any:
		entries = typed
	case Rules:
		for model, rule := range typed {
			key := NormalizeModel(model)
			effort := normalizeEffort(rule.Effort)
			if key == "" || effort == "" || !ValidEffort(effort) {
				continue
			}
			rules[key] = Rule{Effort: effort, Override: rule.Override}
		}
		return rules
	default:
		return rules
	}
	if len(entries) == 0 {
		return rules
	}
	keys := make([]string, 0, len(entries))
	for model := range entries {
		keys = append(keys, model)
	}
	sort.Strings(keys)
	for _, model := range keys {
		cleanModel, rule, err := cleanRule(model, entries[model])
		if err != nil || rule.Effort == "" {
			continue
		}
		rules[cleanModel] = rule
	}
	return rules
}

// ValidatePatch strictly validates a settings save patch. It returns normalized
// rules including entries with an empty effort (deletions). Duplicate model IDs
// after normalization are rejected.
func ValidatePatch(raw any) (Rules, error) {
	var entries map[string]any
	switch typed := raw.(type) {
	case map[string]any:
		entries = typed
	case Rules:
		entries = make(map[string]any, len(typed))
		for model, rule := range typed {
			entries[model] = map[string]any{"effort": rule.Effort, "override": rule.Override}
		}
	default:
		return nil, errors.New("model_reasoning_efforts must be an object")
	}
	patch := make(Rules, len(entries))
	for model, value := range entries {
		cleanModel, rule, err := cleanRule(model, value)
		if err != nil {
			return nil, err
		}
		if _, exists := patch[cleanModel]; exists {
			return nil, fmt.Errorf("duplicate model reasoning rule: %s", cleanModel)
		}
		patch[cleanModel] = rule
	}
	return patch, nil
}

func cleanRule(model string, value any) (string, Rule, error) {
	cleanModel := NormalizeModel(model)
	if cleanModel == "" {
		return "", Rule{}, errors.New("model_reasoning_efforts keys must be nonempty model IDs")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return "", Rule{}, errors.New("model reasoning rules must contain effort and optional override")
	}
	for key := range object {
		if key != "effort" && key != "override" {
			return "", Rule{}, errors.New("model reasoning rules must contain effort and optional override")
		}
	}
	effortRaw, present := object["effort"]
	effort, ok := effortRaw.(string)
	if !present || !ok {
		return "", Rule{}, errors.New("model reasoning effort must be a string and override a boolean")
	}
	override := false
	if overrideRaw, present := object["override"]; present {
		boolean, ok := overrideRaw.(bool)
		if !ok {
			return "", Rule{}, errors.New("model reasoning effort must be a string and override a boolean")
		}
		override = boolean
	}
	effort = normalizeEffort(effort)
	if effort != "" && !ValidEffort(effort) {
		return "", Rule{}, fmt.Errorf("unsupported model reasoning effort: %s", effort)
	}
	return cleanModel, Rule{Effort: effort, Override: override}, nil
}

func normalizeEffort(effort string) string {
	return strings.ToLower(strings.TrimSpace(effort))
}

// Merge returns a new rule table with patch applied over base. A patch entry
// with an empty effort deletes the model; base is not mutated.
func Merge(base, patch Rules) Rules {
	merged := make(Rules, len(base)+len(patch))
	for model, rule := range base {
		key := NormalizeModel(model)
		if key == "" || rule.Effort == "" {
			continue
		}
		merged[key] = rule
	}
	for model, rule := range patch {
		key := NormalizeModel(model)
		if key == "" {
			continue
		}
		if rule.Effort == "" {
			delete(merged, key)
			continue
		}
		merged[key] = rule
	}
	return merged
}

// ToMap returns the JSON-facing settings shape: a non-nil map of model ID to
// {"effort": ..., "override": ...}.
func (r Rules) ToMap() map[string]any {
	out := make(map[string]any, len(r))
	for model, rule := range r {
		if rule.Effort == "" {
			continue
		}
		out[model] = map[string]any{
			"effort":   rule.Effort,
			"override": rule.Override,
		}
	}
	return out
}

// HasExplicitReasoningAny reports whether a decoded request body carries a
// client-supplied reasoning choice. The internal _explicit_reasoning marker is
// set by protocol converters that already consumed the client's reasoning
// fields.
func HasExplicitReasoningAny(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	for _, key := range []string{"reasoning_effort", "reasoningEffort", "enable_thinking"} {
		if _, present := payload[key]; present {
			return true
		}
	}
	if thinking, ok := payload["thinking"].(map[string]any); ok {
		if _, present := thinking["type"]; present {
			return true
		}
	}
	return truthy(payload["_explicit_reasoning"])
}

// HasExplicitReasoningRaw reports whether a raw JSON request body carries a
// client-supplied reasoning choice.
func HasExplicitReasoningRaw(payload map[string]json.RawMessage) bool {
	if payload == nil {
		return false
	}
	for _, key := range []string{"reasoning_effort", "reasoningEffort", "enable_thinking"} {
		if _, present := payload[key]; present {
			return true
		}
	}
	if rawThinking, present := payload["thinking"]; present {
		var thinking map[string]json.RawMessage
		if err := json.Unmarshal(rawThinking, &thinking); err == nil {
			if _, hasType := thinking["type"]; hasType {
				return true
			}
		}
	}
	if rawMarker, present := payload["_explicit_reasoning"]; present {
		var marker any
		if err := json.Unmarshal(rawMarker, &marker); err == nil {
			return truthy(marker)
		}
	}
	return false
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case json.Number:
		number, err := typed.Float64()
		return err == nil && number != 0
	default:
		return true
	}
}

// ApplyAny applies the rule for model to a decoded request body and returns
// the applied effort and whether the body changed. It returns ("", false) when
// no rule matches, the rule's effort is empty, or the client explicitly chose
// reasoning and the rule does not force an override. The returned effort lets
// providers substitute a fallback when the model cannot disable thinking.
func ApplyAny(payload map[string]any, rules Rules, model string) (string, bool) {
	if payload == nil {
		return "", false
	}
	rule, ok := rules.Lookup(model)
	if !ok {
		return "", false
	}
	if !rule.Override && HasExplicitReasoningAny(payload) {
		return "", false
	}
	if rule.Override {
		delete(payload, "reasoningEffort")
		delete(payload, "thinking")
		delete(payload, "enable_thinking")
	}
	payload["reasoning_effort"] = rule.Effort
	if rule.Effort == "none" {
		payload["thinking"] = map[string]any{"type": "disabled"}
	}
	return rule.Effort, true
}

// ApplyRaw applies the rule for model to a raw JSON request body. Semantics
// match ApplyAny; untouched bodies keep every key and byte value unchanged.
func ApplyRaw(payload map[string]json.RawMessage, rules Rules, model string) (string, bool) {
	if payload == nil {
		return "", false
	}
	rule, ok := rules.Lookup(model)
	if !ok {
		return "", false
	}
	if !rule.Override && HasExplicitReasoningRaw(payload) {
		return "", false
	}
	if rule.Override {
		delete(payload, "reasoningEffort")
		delete(payload, "thinking")
		delete(payload, "enable_thinking")
	}
	encodedEffort, err := json.Marshal(rule.Effort)
	if err != nil {
		return "", false
	}
	payload["reasoning_effort"] = encodedEffort
	if rule.Effort == "none" {
		payload["thinking"] = json.RawMessage(`{"type":"disabled"}`)
	}
	return rule.Effort, true
}
