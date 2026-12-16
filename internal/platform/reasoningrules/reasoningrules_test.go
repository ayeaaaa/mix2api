package reasoningrules

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestValidEffortAndNormalize(t *testing.T) {
	for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if !ValidEffort(level) {
			t.Fatalf("ValidEffort(%q) = false", level)
		}
	}
	for _, level := range []string{"", "off", "auto", "ultra", "HIGH", " high "} {
		if ValidEffort(level) {
			t.Fatalf("ValidEffort(%q) = true", level)
		}
	}
	if got := NormalizeModel("  Model-ID  "); got != "model-id" {
		t.Fatalf("NormalizeModel = %q", got)
	}
}

func TestParseSettingsIgnoresMalformedAndEmptyEntries(t *testing.T) {
	settings := map[string]any{
		SettingKey: map[string]any{
			" Model ":      map[string]any{"effort": " HIGH ", "override": true},
			"minimal":      map[string]any{"effort": "minimal"},
			"empty":        map[string]any{"effort": ""},
			"bad-effort":   map[string]any{"effort": "off"},
			"bad-override": map[string]any{"effort": "low", "override": "yes"},
			"bad-key":      map[string]any{"effort": "low", "extra": true},
			"not-object":   "high",
			"   ":          map[string]any{"effort": "low"},
		},
	}
	got := ParseSettings(settings)
	want := Rules{
		"model":   {Effort: "high", Override: true},
		"minimal": {Effort: "minimal", Override: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSettings = %#v, want %#v", got, want)
	}
	if empty := ParseSettings(nil); len(empty) != 0 {
		t.Fatalf("ParseSettings(nil) = %#v", empty)
	}
	if view := ParseSettings(nil).ToMap(); view == nil || len(view) != 0 {
		t.Fatalf("ToMap on empty rules = %#v", view)
	}
}

func TestValidatePatch(t *testing.T) {
	got, err := ValidatePatch(map[string]any{
		" Model ": map[string]any{"effort": " HIGH ", "override": true},
		"other":   map[string]any{"effort": "low"},
		"remove":  map[string]any{"effort": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Rules{
		"model":  {Effort: "high", Override: true},
		"other":  {Effort: "low", Override: false},
		"remove": {Effort: "", Override: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ValidatePatch = %#v, want %#v", got, want)
	}

	for _, tc := range []struct {
		name string
		raw  any
		want string
	}{
		{"non-object", []any{}, "must be an object"},
		{"nil", nil, "must be an object"},
		{"empty model", map[string]any{"  ": map[string]any{"effort": "low"}}, "nonempty model IDs"},
		{"non-object rule", map[string]any{"m": "high"}, "effort and optional override"},
		{"unknown key", map[string]any{"m": map[string]any{"effort": "low", "x": 1}}, "effort and optional override"},
		{"missing effort", map[string]any{"m": map[string]any{}}, "must be a string"},
		{"non-string effort", map[string]any{"m": map[string]any{"effort": 3}}, "must be a string"},
		{"non-bool override", map[string]any{"m": map[string]any{"effort": "low", "override": "true"}}, "must be a string"},
		{"unsupported effort", map[string]any{"m": map[string]any{"effort": "off"}}, "unsupported model reasoning effort: off"},
		{"duplicate normalized", map[string]any{
			"Model":   map[string]any{"effort": "low"},
			" model ": map[string]any{"effort": "high"},
		}, "duplicate model reasoning rule: model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidatePatch(tc.raw); err == nil || !contains(err.Error(), tc.want) {
				t.Fatalf("ValidatePatch(%#v) err = %v, want substring %q", tc.raw, err, tc.want)
			}
		})
	}
}

func TestMerge(t *testing.T) {
	base := Rules{
		"a": {Effort: "low"},
		"b": {Effort: "high", Override: true},
	}
	got := Merge(base, Rules{
		"b": {Effort: ""},
		"c": {Effort: "max"},
	})
	want := Rules{
		"a": {Effort: "low"},
		"c": {Effort: "max"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Merge = %#v, want %#v", got, want)
	}
	if len(base) != 2 {
		t.Fatalf("Merge mutated base: %#v", base)
	}
}

func TestApplyAnyNoRuleDoesNotMutate(t *testing.T) {
	payload := map[string]any{"model": "m", "reasoningEffort": "low"}
	before := cloneAny(payload)
	if effort, applied := ApplyAny(payload, nil, "m"); applied || effort != "" {
		t.Fatalf("ApplyAny(nil rules) = %q, %v", effort, applied)
	}
	if !reflect.DeepEqual(payload, before) {
		t.Fatalf("payload mutated: %#v", payload)
	}
	rules := Rules{"other": {Effort: "high", Override: true}}
	if _, applied := ApplyAny(payload, rules, "m"); applied {
		t.Fatal("unknown model applied")
	}
	if !reflect.DeepEqual(payload, before) {
		t.Fatalf("payload mutated for unknown model: %#v", payload)
	}
}

func TestApplyAnyAppliesRuleAndHonorsExplicitFields(t *testing.T) {
	rules := Rules{"model": {Effort: "high"}}
	payload := map[string]any{"model": "model"}
	effort, applied := ApplyAny(payload, rules, " MODEL ")
	if !applied || effort != "high" || payload["reasoning_effort"] != "high" {
		t.Fatalf("ApplyAny = %q, %v, payload=%#v", effort, applied, payload)
	}

	explicitPayloads := []map[string]any{
		{"reasoning_effort": "low"},
		{"reasoningEffort": "low"},
		{"enable_thinking": false},
		{"thinking": map[string]any{"type": "enabled"}},
		{"_explicit_reasoning": true},
	}
	for _, payload := range explicitPayloads {
		before := cloneAny(payload)
		if effort, applied := ApplyAny(payload, rules, "model"); applied || effort != "" {
			t.Fatalf("explicit payload %#v applied = %q, %v", payload, effort, applied)
		}
		if !reflect.DeepEqual(payload, before) {
			t.Fatalf("explicit payload mutated: %#v", payload)
		}
	}

	// thinking without a type key is not explicit reasoning.
	payload = map[string]any{"thinking": map[string]any{"budget_tokens": 100}}
	if effort, applied := ApplyAny(payload, rules, "model"); !applied || effort != "high" {
		t.Fatalf("non-explicit thinking skipped: %q, %v", effort, applied)
	}
}

func TestApplyAnyOverrideAndNone(t *testing.T) {
	rules := Rules{"model": {Effort: "high", Override: true}}
	payload := map[string]any{
		"reasoning_effort": "low",
		"reasoningEffort":  "medium",
		"thinking":         map[string]any{"type": "disabled"},
		"enable_thinking":  false,
	}
	effort, applied := ApplyAny(payload, rules, "model")
	if !applied || effort != "high" {
		t.Fatalf("override apply = %q, %v", effort, applied)
	}
	if payload["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v", payload["reasoning_effort"])
	}
	for _, key := range []string{"reasoningEffort", "thinking", "enable_thinking"} {
		if _, exists := payload[key]; exists {
			t.Fatalf("override left %q in payload: %#v", key, payload)
		}
	}

	noneRules := Rules{"model": {Effort: "none"}}
	payload = map[string]any{"model": "model"}
	effort, applied = ApplyAny(payload, noneRules, "model")
	if !applied || effort != "none" {
		t.Fatalf("none apply = %q, %v", effort, applied)
	}
	thinking, _ := payload["thinking"].(map[string]any)
	if payload["reasoning_effort"] != "none" || thinking["type"] != "disabled" {
		t.Fatalf("none payload = %#v", payload)
	}
}

func TestApplyRaw(t *testing.T) {
	raw := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// No rule leaves payload untouched.
	payload := map[string]json.RawMessage{
		"model":            raw("model"),
		"reasoning_effort": raw("low"),
	}
	before := cloneRaw(payload)
	if _, applied := ApplyRaw(payload, nil, "model"); applied {
		t.Fatal("ApplyRaw with no rule applied")
	}
	if !reflect.DeepEqual(payload, before) {
		t.Fatalf("payload mutated: %#v", payload)
	}

	// Non-override respects explicit fields.
	rules := Rules{"model": {Effort: "high"}}
	explicitPayloads := []map[string]json.RawMessage{
		{"reasoning_effort": raw("low")},
		{"reasoningEffort": raw("low")},
		{"enable_thinking": raw(false)},
		{"thinking": raw(map[string]any{"type": "enabled"})},
		{"_explicit_reasoning": raw(true)},
	}
	for _, payload := range explicitPayloads {
		before := cloneRaw(payload)
		if _, applied := ApplyRaw(payload, rules, "model"); applied {
			t.Fatalf("explicit raw payload %#v applied", payload)
		}
		if !reflect.DeepEqual(payload, before) {
			t.Fatalf("explicit raw payload mutated: %#v", payload)
		}
	}

	// Non-object thinking values are not explicit.
	payload = map[string]json.RawMessage{
		"thinking": raw("enabled"),
	}
	if effort, applied := ApplyRaw(payload, rules, "model"); !applied || effort != "high" {
		t.Fatalf("non-object thinking skipped: %q, %v", effort, applied)
	}
	if string(payload["reasoning_effort"]) != `"high"` {
		t.Fatalf("reasoning_effort raw = %s", payload["reasoning_effort"])
	}

	// Override removes conflicting keys and writes the rule.
	overrideRules := Rules{"model": {Effort: "high", Override: true}}
	payload = map[string]json.RawMessage{
		"reasoning_effort": raw("low"),
		"reasoningEffort":  raw("medium"),
		"thinking":         raw(map[string]any{"type": "disabled"}),
		"enable_thinking":  raw(false),
		"model":            raw("model"),
	}
	effort, applied := ApplyRaw(payload, overrideRules, "model")
	if !applied || effort != "high" {
		t.Fatalf("override raw = %q, %v", effort, applied)
	}
	if string(payload["reasoning_effort"]) != `"high"` {
		t.Fatalf("reasoning_effort raw = %s", payload["reasoning_effort"])
	}
	for _, key := range []string{"reasoningEffort", "thinking", "enable_thinking"} {
		if _, exists := payload[key]; exists {
			t.Fatalf("override raw left %q: %#v", key, payload)
		}
	}

	// none writes thinking disabled.
	noneRules := Rules{"model": {Effort: "none"}}
	payload = map[string]json.RawMessage{"model": raw("model")}
	effort, applied = ApplyRaw(payload, noneRules, "model")
	if !applied || effort != "none" {
		t.Fatalf("none raw = %q, %v", effort, applied)
	}
	if string(payload["reasoning_effort"]) != `"none"` {
		t.Fatalf("none reasoning_effort raw = %s", payload["reasoning_effort"])
	}
	if string(payload["thinking"]) != `{"type":"disabled"}` {
		t.Fatalf("none thinking raw = %s", payload["thinking"])
	}
}

func cloneAny(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for key, value := range src {
		out[key] = value
	}
	return out
}

func cloneRaw(src map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(src))
	for key, value := range src {
		out[key] = append(json.RawMessage(nil), value...)
	}
	return out
}

func contains(haystack, needle string) bool {
	return len(needle) == 0 || len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
