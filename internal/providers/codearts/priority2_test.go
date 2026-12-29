package codearts

import "testing"

func TestCodeArtsBuildChatBodyDropsTruncatedToolCallsAndNormalizesPattern(t *testing.T) {
	build, err := buildChatBody(t5Request(t, map[string]any{
		"model": "GLM-5.2",
		"messages": t5Messages(
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id": "trunc", "type": "function",
					"function": map[string]any{"name": "write", "arguments": `{"path":`},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": "trunc", "content": "partial"},
			t5UserMessage("hi"),
		),
		"tools": []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "write",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"x": map[string]any{"type": "string", "pattern": `\u4e2d`},
						"y": map[string]any{"type": "string", "pattern": `(?=lookahead)`},
					},
				},
			},
		}},
	}, ""))
	if err != nil {
		t.Fatalf("buildChatBody: %v", err)
	}
	messages, _ := build.Body["messages"].([]any)
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		if message == nil {
			continue
		}
		if message["role"] == "tool" {
			t.Fatalf("paired tool result survived: %#v", messages)
		}
		if calls, _ := message["tool_calls"].([]any); len(calls) > 0 {
			t.Fatalf("truncated tool call survived: %#v", message)
		}
	}
	tools, _ := build.Body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %#v", tools)
	}
	fn, _ := tools[0].(map[string]any)["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	props, _ := params["properties"].(map[string]any)
	x, _ := props["x"].(map[string]any)
	if x["pattern"] != `\x{4E2D}` {
		t.Fatalf("normalized pattern = %#v", x["pattern"])
	}
	y, _ := props["y"].(map[string]any)
	if _, exists := y["pattern"]; exists {
		t.Fatalf("unsupported pattern survived: %#v", y)
	}
}
