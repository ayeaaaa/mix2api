package raccoon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func openRaccoonRuleBody(t *testing.T, payload map[string]any, rules map[string]any) (map[string]any, error) {
	t.Helper()
	p, _ := newChatPool(t, Config{Enabled: true, MaxConcurrent: 1}, "u-rule")
	if rules != nil {
		if _, err := p.store.Merge(map[string]any{"model_reasoning_efforts": rules}); err != nil {
			t.Fatalf("merge settings: %v", err)
		}
	}
	fake := &chatFake{}
	server := httptest.NewServer(fake)
	defer server.Close()
	configureChatPool(t, p, server.URL)
	stream, err := p.OpenChat(context.Background(), chatRequest(chatRaw(t, payload), ""))
	if err == nil {
		drainChat(t, stream)
		_ = stream.Close()
	}
	_, _, bodies, _, _ := fake.snapshot()
	if len(bodies) == 0 {
		return nil, err
	}
	return bodies[len(bodies)-1], err
}

func raccoonRulePayload(model string, extra map[string]any) map[string]any {
	payload := map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}
	for key, value := range extra {
		payload[key] = value
	}
	return payload
}

func TestRaccoonChatReasoningRulesNoRuleLeavesBodyUnchanged(t *testing.T) {
	payload := raccoonRulePayload("sn-deepseek-v4-1-flash-1017", map[string]any{
		"reasoning_effort": "high",
	})
	base, err := openRaccoonRuleBody(t, payload, nil)
	if err != nil {
		t.Fatalf("base OpenChat: %v", err)
	}
	other, err := openRaccoonRuleBody(t, payload, map[string]any{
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

func TestRaccoonChatReasoningRulesHonorExplicitAndOverride(t *testing.T) {
	const model = "sn-deepseek-v4-1-flash-1017"
	t.Run("explicit wins without override", func(t *testing.T) {
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, map[string]any{
			"reasoning_effort": "low",
		}), map[string]any{
			model: map[string]any{"effort": "high"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["raccoon_thinking_level"] != "level_1" {
			t.Fatalf("raccoon_thinking_level = %#v, want level_1", body["raccoon_thinking_level"])
		}
		if _, exists := body["reasoning_effort"]; exists {
			t.Fatalf("reasoning_effort leaked: %#v", body)
		}
	})

	t.Run("override wins and removes conflicts", func(t *testing.T) {
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, map[string]any{
			"reasoning_effort": "low",
			"thinking":         map[string]any{"type": "enabled"},
			"enable_thinking":  false,
		}), map[string]any{
			model: map[string]any{"effort": "high", "override": true},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["raccoon_thinking_level"] != "level_5" {
			t.Fatalf("raccoon_thinking_level = %#v, want level_5", body["raccoon_thinking_level"])
		}
		for _, key := range []string{"reasoning_effort", "thinking", "enable_thinking"} {
			if _, exists := body[key]; exists {
				t.Fatalf("override left %q in body: %#v", key, body)
			}
		}
	})
}

func TestRaccoonChatReasoningRuleNoneFallbackAndDisable(t *testing.T) {
	t.Run("always thinking falls back to first allowed effort", func(t *testing.T) {
		const model = "rule-always-thinking"
		raccoonReasoningEfforts[model] = []string{"low", "high"}
		t.Cleanup(func() { delete(raccoonReasoningEfforts, model) })
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, nil), map[string]any{
			model: map[string]any{"effort": "none"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["raccoon_thinking_level"] != "level_1" {
			t.Fatalf("raccoon_thinking_level = %#v, want level_1", body["raccoon_thinking_level"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("disabled thinking leaked: %#v", body["thinking"])
		}
	})

	t.Run("disableable model maps none to off", func(t *testing.T) {
		const model = "sn-deepseek-v4-1-flash-1017"
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, nil), map[string]any{
			model: map[string]any{"effort": "none"},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["raccoon_thinking_level"] != "off" {
			t.Fatalf("raccoon_thinking_level = %#v, want off", body["raccoon_thinking_level"])
		}
		if _, exists := body["thinking"]; exists {
			t.Fatalf("thinking reached upstream: %#v", body)
		}
	})
}

func TestRaccoonChatReasoningRuleExplicitMarkerAndInternalKeysStripped(t *testing.T) {
	const model = "sn-deepseek-v4-1-flash-1017"
	t.Run("marker blocks non-override rule and is stripped", func(t *testing.T) {
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, map[string]any{
			"_explicit_reasoning": true,
			"_private":            "secret",
		}), map[string]any{
			model: map[string]any{"effort": "high"},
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
		body, err := openRaccoonRuleBody(t, raccoonRulePayload(model, map[string]any{
			"_explicit_reasoning": true,
		}), map[string]any{
			model: map[string]any{"effort": "high", "override": true},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["raccoon_thinking_level"] != "level_5" {
			t.Fatalf("raccoon_thinking_level = %#v, want level_5", body["raccoon_thinking_level"])
		}
		if _, exists := body["reasoning_effort"]; exists {
			t.Fatalf("reasoning_effort leaked: %#v", body)
		}
		for key := range body {
			if strings.HasPrefix(key, "_") {
				t.Fatalf("internal key %q leaked into body", key)
			}
		}
	})
}

func TestRaccoonCatalogReasoningCanDisable(t *testing.T) {
	deepseek := catalogModelEntry("sn-deepseek-v4-1-flash-1017", "DeepSeek V4.1 Flash 1017",
		1000000, 100000, []string{"reasoning"}, 0)
	if got, ok := deepseek["reasoning_can_disable"].(bool); !ok || !got {
		t.Fatalf("1017 reasoning_can_disable = %v, want true", deepseek["reasoning_can_disable"])
	}
	if got := deepseek["reasoning_default_effort"]; got != "high" {
		t.Fatalf("1017 reasoning_default_effort = %v, want high", got)
	}

	const model = "rule-always-thinking"
	raccoonReasoningEfforts[model] = []string{"low", "high"}
	t.Cleanup(func() { delete(raccoonReasoningEfforts, model) })
	entry := catalogModelEntry(model, "Always Thinking", 100000, 10000, []string{"reasoning"}, 0)
	if got, ok := entry["reasoning_can_disable"].(bool); !ok || got {
		t.Fatalf("always-thinking reasoning_can_disable = %v, want false", entry["reasoning_can_disable"])
	}
}
