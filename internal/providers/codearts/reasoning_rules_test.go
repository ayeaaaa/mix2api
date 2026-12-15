package codearts

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func openCodeArtsRuleBody(t *testing.T, values map[string]any, rules map[string]any) (map[string]any, error) {
	t.Helper()
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	if rules != nil {
		if _, err := provider.store.Merge(map[string]any{"model_reasoning_efforts": rules}); err != nil {
			t.Fatalf("merge settings: %v", err)
		}
	}
	stream, err := provider.OpenChat(context.Background(), t5Request(t, values, ""))
	if err == nil {
		_ = stream.Close()
	}
	captures := fake.snapshot()
	if len(captures) == 0 {
		return nil, err
	}
	return captures[len(captures)-1].Body, err
}

func codeArtsRuleValues(model string, extra map[string]any) map[string]any {
	values := map[string]any{
		"model":    model,
		"messages": t5Messages(t5UserMessage("hi")),
	}
	for key, value := range extra {
		values[key] = value
	}
	return values
}

func TestCodeArtsChatReasoningRulesNoRuleLeavesBodyUnchanged(t *testing.T) {
	values := codeArtsRuleValues("GLM-5.2", map[string]any{"reasoning_effort": "high"})
	base, err := openCodeArtsRuleBody(t, values, nil)
	if err != nil {
		t.Fatalf("base OpenChat: %v", err)
	}
	other, err := openCodeArtsRuleBody(t, values, map[string]any{
		"other-model": map[string]any{"effort": "low"},
	})
	if err != nil {
		t.Fatalf("other OpenChat: %v", err)
	}
	baseJSON, _ := json.Marshal(base)
	otherJSON, _ := json.Marshal(other)
	if string(baseJSON) != string(otherJSON) {
		t.Fatalf("unmatched rule changed body:\nbase=%s\nother=%s", baseJSON, otherJSON)
	}
}

func TestCodeArtsChatReasoningRulesHonorExplicitAndOverride(t *testing.T) {
	t.Run("explicit wins without override", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("GLM-5.2", map[string]any{
			"reasoning_effort": "low",
		}), map[string]any{
			"GLM-5.2": map[string]any{"effort": "high"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want low", body["reasoning_effort"])
		}
	})

	t.Run("override wins and removes conflicts", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("GLM-5.2", map[string]any{
			"reasoning_effort": "low",
			"reasoningEffort":  "medium",
			"thinking":         map[string]any{"type": "enabled"},
			"enable_thinking":  false,
		}), map[string]any{
			"GLM-5.2": map[string]any{"effort": "high", "override": true},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "high" {
			t.Fatalf("reasoning_effort = %#v, want high", body["reasoning_effort"])
		}
		for _, key := range []string{"reasoningEffort", "thinking", "enable_thinking"} {
			if _, exists := body[key]; exists {
				t.Fatalf("override left %q in body: %#v", key, body)
			}
		}
	})
}

func TestCodeArtsChatReasoningRuleNoneFallbackAndDisable(t *testing.T) {
	t.Run("always thinking falls back to first allowed effort", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("glm-5.3-flash", nil), map[string]any{
			"glm-5.3-flash": map[string]any{"effort": "none"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want low", body["reasoning_effort"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("disabled thinking leaked: %#v", body["thinking"])
		}
	})

	t.Run("disableable model keeps none", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("GLM-5.2", nil), map[string]any{
			"GLM-5.2": map[string]any{"effort": "none"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "none" {
			t.Fatalf("reasoning_effort = %#v, want none", body["reasoning_effort"])
		}
	})
}

func TestCodeArtsChatReasoningRuleExplicitMarkerAndInternalKeysStripped(t *testing.T) {
	t.Run("marker blocks non-override rule and is stripped", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("GLM-5.2", map[string]any{
			"_explicit_reasoning": true,
			"_private":            "secret",
		}), map[string]any{
			"GLM-5.2": map[string]any{"effort": "high"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if _, exists := body["reasoning_effort"]; exists {
			t.Fatalf("rule overwrote explicit marker: %#v", body["reasoning_effort"])
		}
		for key := range body {
			if strings.HasPrefix(key, "_") {
				t.Fatalf("internal key %q leaked into body", key)
			}
		}
	})

	t.Run("override marker still applies and is stripped", func(t *testing.T) {
		body, err := openCodeArtsRuleBody(t, codeArtsRuleValues("GLM-5.2", map[string]any{
			"_explicit_reasoning": true,
		}), map[string]any{
			"GLM-5.2": map[string]any{"effort": "high", "override": true},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "high" {
			t.Fatalf("reasoning_effort = %#v, want high", body["reasoning_effort"])
		}
		for key := range body {
			if strings.HasPrefix(key, "_") {
				t.Fatalf("internal key %q leaked into body", key)
			}
		}
	})
}

func TestCodeArtsCatalogReasoningCanDisable(t *testing.T) {
	provider := newEmptyCatalogProvider(t)
	entries := provider.wireModels([]Model{
		{"id": "GLM-5.2", "name": "GLM-5.2"},
		{"id": "GLM-5.3-Flash", "name": "GLM-5.3-Flash"},
		{"id": "Qwen3-VL-235B", "name": "Qwen3-VL-235B"},
	})
	glm := catalogModelByID(t, entries, "GLM-5.2")
	if got, ok := glm["reasoning_can_disable"].(bool); !ok || !got {
		t.Fatalf("GLM-5.2 reasoning_can_disable = %v, want true", glm["reasoning_can_disable"])
	}
	flash := catalogModelByID(t, entries, "GLM-5.3-Flash")
	if got, ok := flash["reasoning_can_disable"].(bool); !ok || got {
		t.Fatalf("GLM-5.3-Flash reasoning_can_disable = %v, want false", flash["reasoning_can_disable"])
	}
	if got, _ := flash["always_reasoning"].(bool); !got {
		t.Fatalf("GLM-5.3-Flash always_reasoning = %v", flash["always_reasoning"])
	}
	qwen := catalogModelByID(t, entries, "Qwen3-VL-235B")
	if _, exists := qwen["reasoning_can_disable"]; exists {
		t.Fatalf("non-reasoning model advertised reasoning_can_disable: %v", qwen["reasoning_can_disable"])
	}
	if !reflect.DeepEqual(catalogStrings(t, glm["reasoning_efforts"]), reasoningEfforts["glm-5.2"]) {
		t.Fatalf("GLM-5.2 reasoning_efforts changed: %v", glm["reasoning_efforts"])
	}
}
