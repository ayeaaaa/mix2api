package workbuddy

import (
	"encoding/json"
	"strings"
	"testing"
)

func buildWorkBuddyRuleBody(t *testing.T, settings map[string]any, model string, payload map[string]any) map[string]any {
	t.Helper()
	dir := t.TempDir()
	writeChatAccount(t, dir, "rule-account", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, settings)
	body, _, err := provider.buildChatBody(chatRequest(t, model, payload))
	if err != nil {
		t.Fatalf("buildChatBody: %v", err)
	}
	return body
}

func workBuddyRuleSettings(rules map[string]any) map[string]any {
	return map[string]any{"model_reasoning_efforts": rules}
}

func TestChatReasoningRulesNoRuleLeavesBodyUnchanged(t *testing.T) {
	payload := map[string]any{
		"model":            "glm-5.3",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "high",
	}
	base := buildWorkBuddyRuleBody(t, map[string]any{}, "glm-5.3", payload)
	other := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
		"other-model": map[string]any{"effort": "low"},
	}), "glm-5.3", payload)
	baseJSON, _ := json.Marshal(base)
	otherJSON, _ := json.Marshal(other)
	if string(baseJSON) != string(otherJSON) {
		t.Fatalf("unmatched rule changed body:\nbase=%s\nother=%s", baseJSON, otherJSON)
	}
}

func TestChatReasoningRulesHonorExplicitAndOverride(t *testing.T) {
	t.Run("explicit wins without override", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"glm-5.3": map[string]any{"effort": "high"},
		}), "glm-5.3", map[string]any{
			"model":            "glm-5.3",
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			"reasoning_effort": "low",
		})
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want low", body["reasoning_effort"])
		}
	})

	t.Run("override wins and removes conflicts", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"glm-5.3": map[string]any{"effort": "high", "override": true},
		}), "glm-5.3", map[string]any{
			"model":            "glm-5.3",
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			"reasoning_effort": "low",
			"reasoningEffort":  "medium",
			"thinking":         map[string]any{"type": "disabled"},
			"enable_thinking":  false,
		})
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

func TestChatReasoningRuleNoneFallbackAndDisable(t *testing.T) {
	t.Run("always thinking falls back to first allowed effort", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"kimi-k3.1-pro": map[string]any{"effort": "none"},
		}), "kimi-k3.1-pro", map[string]any{
			"model":    "kimi-k3.1-pro",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want first allowed low", body["reasoning_effort"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("disabled thinking was not removed: %#v", body["thinking"])
		}
	})

	t.Run("fixed effort model without disable flag falls back", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"kimi-k3": map[string]any{"effort": "none"},
		}), "kimi-k3", map[string]any{
			"model":    "kimi-k3",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if body["reasoning_effort"] != "medium" {
			t.Fatalf("reasoning_effort = %#v, want fixed medium", body["reasoning_effort"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("disabled thinking was not removed: %#v", body["thinking"])
		}
	})

	t.Run("onlyReasoning model without disable flag falls back", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"grok-4.7": map[string]any{"effort": "none"},
		}), "grok-4.7", map[string]any{
			"model":    "grok-4.7",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want first allowed low", body["reasoning_effort"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("disabled thinking was not removed: %#v", body["thinking"])
		}
	})

	t.Run("explicit none maps to fallback for fixed effort model", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, map[string]any{}, "kimi-k3", map[string]any{
			"model":            "kimi-k3",
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			"reasoning_effort": "none",
		})
		if body["reasoning_effort"] != "medium" {
			t.Fatalf("reasoning_effort = %#v, want fixed medium", body["reasoning_effort"])
		}
	})

	t.Run("disableable model keeps none and disabled thinking", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"glm-5.3": map[string]any{"effort": "none"},
		}), "glm-5.3", map[string]any{
			"model":    "glm-5.3",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if body["reasoning_effort"] != "none" {
			t.Fatalf("reasoning_effort = %#v, want none", body["reasoning_effort"])
		}
		thinking, _ := body["thinking"].(map[string]any)
		if thinking["type"] != "disabled" {
			t.Fatalf("thinking = %#v, want disabled", body["thinking"])
		}
	})
}

func TestChatReasoningRuleExplicitMarkerAndInternalKeysStripped(t *testing.T) {
	t.Run("marker blocks non-override rule and is stripped", func(t *testing.T) {
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"glm-5.3": map[string]any{"effort": "high"},
		}), "glm-5.3", map[string]any{
			"model":               "glm-5.3",
			"messages":            []any{map[string]any{"role": "user", "content": "hi"}},
			"_explicit_reasoning": true,
			"_private":            "secret",
		})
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
		body := buildWorkBuddyRuleBody(t, workBuddyRuleSettings(map[string]any{
			"glm-5.3": map[string]any{"effort": "high", "override": true},
		}), "glm-5.3", map[string]any{
			"model":               "glm-5.3",
			"messages":            []any{map[string]any{"role": "user", "content": "hi"}},
			"_explicit_reasoning": true,
		})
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
