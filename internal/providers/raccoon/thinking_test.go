package raccoon

import (
	"encoding/json"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestNormalizeCatalogRaccoonThinkingMetadata(t *testing.T) {
	payload := map[string]any{
		"categories": []any{
			map[string]any{
				"type": "chat",
				"models": []any{
					map[string]any{
						"name": "sn-minimax-m4",
						"params": map[string]any{
							"raccoon_thinking": map[string]any{
								"supported":     true,
								"can_disable":   false,
								"default_level": "level_3",
								"display_levels": []any{
									map[string]any{"value": "level_1"},
									map[string]any{"value": "level_3"},
									map[string]any{"value": "level_4"},
									map[string]any{"value": "level_5"},
								},
							},
						},
					},
				},
			},
		},
	}
	catalog, err := normalizeCatalog(payload)
	if err != nil {
		t.Fatalf("normalizeCatalog: %v", err)
	}
	if len(catalog.models) != 1 {
		t.Fatalf("models = %d", len(catalog.models))
	}
	item := catalog.models[0]
	if item["reasoning"] != true || item["reasoning_can_disable"] != false {
		t.Fatalf("reasoning metadata = %#v", item)
	}
	if got := catalogStringList(item["reasoning_efforts"]); len(got) != 4 || got[0] != "low" || got[1] != "medium" || got[2] != "high" || got[3] != "max" {
		t.Fatalf("reasoning_efforts = %#v", got)
	}
	if got := catalogStringList(item["reasoning_raw_levels"]); len(got) != 4 || got[0] != "level_1" || got[3] != "level_5" {
		t.Fatalf("reasoning_raw_levels = %#v", got)
	}
	if item["reasoning_default_effort"] != "medium" {
		t.Fatalf("default effort = %#v", item["reasoning_default_effort"])
	}
	wire := wireCatalogModels(catalog.models, 1)[0]
	if wire["reasoning_can_disable"] != false || wire["reasoning_default_effort"] != "medium" {
		t.Fatalf("wire metadata = %#v", wire)
	}
	if got := catalogStringList(wire["reasoning_efforts"]); len(got) != 4 || got[2] != "high" || got[3] != "max" {
		t.Fatalf("wire efforts = %#v", got)
	}
}

func TestApplyRaccoonThinkingLevel(t *testing.T) {
	modelMeta := func(canDisable bool, levels []string) providers.Model {
		return providers.Model{
			"id":                    "sn-minimax-m4",
			"reasoning":             true,
			"reasoning_can_disable": canDisable,
			"reasoning_raw_levels":  levels,
		}
	}
	pool := &Pool{}
	account := &Account{Models: []providers.Model{
		modelMeta(false, []string{"level_1", "level_3", "level_4", "level_5"}),
	}}
	body := func(raw map[string]any) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for key, value := range raw {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			out[key] = encoded
		}
		return out
	}
	cases := []struct {
		name string
		in   map[string]any
		want string
	}{
		{"high maps to level_4 when catalog has both", map[string]any{"reasoning_effort": "high"}, "level_4"},
		{"max maps to level_5", map[string]any{"reasoning_effort": "max"}, "level_5"},
		{"off falls back for non-disableable", map[string]any{"reasoning_effort": "off"}, "level_1"},
		{"explicit off falls back", map[string]any{"raccoon_thinking_level": "off"}, "level_1"},
		{"explicit level preserved", map[string]any{"raccoon_thinking_level": "level_2"}, "level_2"},
		{"thinking enabled maps medium", map[string]any{"thinking": map[string]any{"type": "enabled"}}, "level_3"},
		{"thinking disabled falls back", map[string]any{"thinking": map[string]any{"type": "disabled"}}, "level_1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bodyMap := body(tc.in)
			pool.applyRaccoonThinkingLevel(account, "sn-minimax-m4", bodyMap)
			raw, ok := bodyMap["raccoon_thinking_level"]
			if !ok {
				t.Fatalf("missing raccoon_thinking_level: %#v", bodyMap)
			}
			var got string
			if err := json.Unmarshal(raw, &got); err != nil || got != tc.want {
				t.Fatalf("level = %q (err=%v), want %q", got, err, tc.want)
			}
			for _, key := range []string{"reasoning_effort", "reasoningEffort", "reasoning", "thinking"} {
				if _, exists := bodyMap[key]; exists {
					t.Fatalf("%s leaked: %#v", key, bodyMap)
				}
			}
		})
	}

	t.Run("disableable model can turn off", func(t *testing.T) {
		acc := &Account{Models: []providers.Model{modelMeta(true, []string{"level_1", "level_5"})}}
		bodyMap := body(map[string]any{"reasoning_effort": "off"})
		pool.applyRaccoonThinkingLevel(acc, "sn-minimax-m4", bodyMap)
		var got string
		if err := json.Unmarshal(bodyMap["raccoon_thinking_level"], &got); err != nil || got != "off" {
			t.Fatalf("level = %q (err=%v), want off", got, err)
		}
	})

	t.Run("known non-disableable fallback without catalog", func(t *testing.T) {
		bodyMap := body(map[string]any{"reasoning_effort": "off"})
		pool.applyRaccoonThinkingLevel(nil, "sn-minimax-m4", bodyMap)
		var got string
		if err := json.Unmarshal(bodyMap["raccoon_thinking_level"], &got); err != nil || got != "level_1" {
			t.Fatalf("level = %q (err=%v), want level_1", got, err)
		}
	})
}

func TestBuildChatBodyAllowsRaccoonThinkingFields(t *testing.T) {
	req := providers.ChatRequest{
		Model: "sn-minimax-m4",
		Raw: map[string]json.RawMessage{
			"model":                  mustRawJSON("sn-minimax-m4"),
			"messages":               mustRawJSON([]any{map[string]any{"role": "user", "content": "hi"}}),
			"raccoon_thinking_level": mustRawJSON("level_2"),
			"reasoning":              mustRawJSON(map[string]any{"effort": "high"}),
		},
	}
	body, model, err := buildChatBody(req)
	if err != nil {
		t.Fatalf("buildChatBody: %v", err)
	}
	if model != "sn-minimax-m4" || body["raccoon_thinking_level"] == nil || body["reasoning"] == nil {
		t.Fatalf("body = %#v, model=%q", body, model)
	}
}
