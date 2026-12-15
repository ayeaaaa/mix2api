package api

import "testing"

func TestResponsesExplicitReasoningMarker(t *testing.T) {
	chat, err := responsesToChat(rawPayload(t, map[string]any{
		"model":     "m1",
		"input":     "hi",
		"reasoning": map[string]any{"summary": "auto"},
	}))
	if err != nil {
		t.Fatalf("responsesToChat: %v", err)
	}
	if chat["_explicit_reasoning"] != true {
		t.Fatalf("_explicit_reasoning = %#v, want true", chat["_explicit_reasoning"])
	}
	if _, exists := chat["reasoning_effort"]; exists {
		t.Fatalf("unexpected reasoning_effort = %#v", chat["reasoning_effort"])
	}

	chat, err = responsesToChat(rawPayload(t, map[string]any{
		"model":     "m1",
		"input":     "hi",
		"reasoning": map[string]any{"effort": "high"},
	}))
	if err != nil {
		t.Fatalf("responsesToChat effort: %v", err)
	}
	if chat["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v, want high", chat["reasoning_effort"])
	}
	if _, exists := chat["_explicit_reasoning"]; exists {
		t.Fatalf("unexpected marker with explicit effort: %#v", chat["_explicit_reasoning"])
	}
}

func TestMessagesExplicitReasoningMarker(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		payload := map[string]any{
			"model":  "m1",
			"stream": true,
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
		for key, value := range extra {
			payload[key] = value
		}
		return payload
	}

	chat, err := messagesToChat(base(map[string]any{
		"thinking": map[string]any{"type": "enabled"},
	}))
	if err != nil {
		t.Fatalf("messagesToChat: %v", err)
	}
	if chat["_explicit_reasoning"] != true {
		t.Fatalf("_explicit_reasoning = %#v, want true", chat["_explicit_reasoning"])
	}
	if _, exists := chat["reasoning_effort"]; exists {
		t.Fatalf("unexpected reasoning_effort = %#v", chat["reasoning_effort"])
	}

	chat, err = messagesToChat(base(map[string]any{
		"output_config": map[string]any{"effort": "high"},
	}))
	if err != nil {
		t.Fatalf("messagesToChat effort: %v", err)
	}
	if chat["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v, want high", chat["reasoning_effort"])
	}
	if _, exists := chat["_explicit_reasoning"]; exists {
		t.Fatalf("unexpected marker with explicit effort: %#v", chat["_explicit_reasoning"])
	}
}
