package workbuddy

import (
	"strings"
	"testing"
)

func TestSanitizeBillingHeaderLine(t *testing.T) {
	full := "x-anthropic-billing-header: cc_version=2.1.37; cc_entrypoint=cli; cch=abc;\nYou are helpful."
	out := sanitizeText(full, true, true, true)
	if strings.Contains(strings.ToLower(out), "x-anthropic-billing") || strings.Contains(out, "cch=") {
		t.Fatalf("billing header leaked: %q", out)
	}
	if out != "You are helpful." {
		t.Fatalf("surrounding text = %q", out)
	}
	short := sanitizeText("x-anthropic-billing-hdr: cch=abc;\nKeep me.", true, true, true)
	if strings.Contains(strings.ToLower(short), "x-anthropic-billing") || !strings.Contains(short, "Keep me.") {
		t.Fatalf("short billing header = %q", short)
	}
}

func TestSanitizeDropsHeaderOnlySystemMessage(t *testing.T) {
	messages := sanitizeChatMessages([]any{
		map[string]any{"role": "system", "content": "x-anthropic-billing-header: cch=abc;"},
		map[string]any{"role": "user", "content": "hi"},
	})
	if len(messages) != 1 {
		t.Fatalf("header-only system message survived: %#v", messages)
	}
	if creditText(messages[0].(map[string]any)["role"]) != "user" {
		t.Fatalf("remaining message = %#v", messages)
	}
}

func TestSanitizeClientIdentityStrings(t *testing.T) {
	for _, input := range []string{
		"You are Claude Code, Anthropic's official CLI for Claude.",
		"You are a coding agent running in the Codex CLI.",
		"You are an AI agent powered by DeepSeek Harness.",
	} {
		if out := sanitizeText(input, true, true, true); !strings.Contains(out, "You are a helpful AI assistant.") {
			t.Fatalf("identity %q -> %q", input, out)
		}
	}
	// User content is data, not a client fingerprint.
	user := "You are an AI agent powered by DeepSeek Harness."
	out := sanitizeChatMessages([]any{map[string]any{"role": "user", "content": user}})
	if got := creditText(out[0].(map[string]any)["content"]); got != user {
		t.Fatalf("user content was rewritten: %q", got)
	}
}

func TestSanitizeDSHAndChannelPhrases(t *testing.T) {
	gui := "You are interacting with the user through the DeepSeek Harness Web GUI whose URL the runtime context names."
	if out := sanitizeText(gui, true, true, true); !strings.Contains(out, "whose URL is named in the runtime context") ||
		strings.Contains(out, "DeepSeek Harness") {
		t.Fatalf("GUI rewrite = %q", out)
	}
	fileRef := "Tokens prefixed with @ are paths the user explicitly referenced."
	if out := sanitizeText(fileRef, true, true, true); !strings.Contains(out, "paths that the user") {
		t.Fatalf("file-ref rewrite = %q", out)
	}
	if out := sanitizeText("code 11128", false, true, false); out != "code 11128" {
		t.Fatalf("11128 body text was rewritten: %q", out)
	}
	if out := sanitizeText("Sisyphus-Junior - Focused executor from OhMyOpenCode", false, true, false); out != "Sisyphus-Junior - Focused executor" {
		t.Fatalf("OMO rewrite = %q", out)
	}
}

func TestSanitizeToolsAndBillingScope(t *testing.T) {
	header := "x-anthropic-billing-header: cch=abc;"
	assistant := sanitizeChatMessages([]any{
		map[string]any{"role": "assistant", "content": header},
		map[string]any{"role": "user", "content": header},
	})
	if len(assistant) != 2 || !strings.Contains(creditText(assistant[0].(map[string]any)["content"]), "x-anthropic-billing") {
		t.Fatalf("assistant billing text was removed: %#v", assistant)
	}
	system := sanitizeChatMessages([]any{
		map[string]any{"role": "system", "content": header},
		map[string]any{"role": "user", "content": "hi"},
	})
	if len(system) != 1 || creditText(system[0].(map[string]any)["role"]) != "user" {
		t.Fatalf("header-only system message survived: %#v", system)
	}
	tools := sanitizeTools([]any{map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "run",
			"description": "You are Claude Code, Anthropic's official CLI for Claude.",
		},
	}})
	desc := tools.([]any)[0].(map[string]any)["function"].(map[string]any)["description"]
	if desc != "You are a helpful AI assistant." {
		t.Fatalf("tool description = %q", desc)
	}
	if out := sanitizeText("mention x-anthropic-billing-header here", false, true, false); strings.Contains(out, "x-anthropic-billing-header") {
		t.Fatalf("bare billing key = %q", out)
	}
}

func TestBrandScope(t *testing.T) {
	const brand = "DeepSeek Harness"
	messages := sanitizeChatMessages([]any{
		map[string]any{"role": "system", "content": "Read the DeepSeek Harness documentation."},
		map[string]any{"role": "developer", "content": "Read the DeepSeek Harness documentation."},
		map[string]any{"role": "assistant", "content": "Read the DeepSeek Harness documentation."},
		map[string]any{"role": "user", "content": "Read the DeepSeek Harness documentation."},
	})
	if len(messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(messages))
	}
	for i, role := range []string{"system", "developer"} {
		got := creditText(messages[i].(map[string]any)["content"])
		if strings.Contains(got, brand) {
			t.Fatalf("%s brand was not reduced: %q", role, got)
		}
		if !strings.Contains(got, "DeepSeek") {
			t.Fatalf("%s brand reduction lost the word: %q", role, got)
		}
	}
	for i, role := range []string{"assistant", "user"} {
		got := creditText(messages[i+2].(map[string]any)["content"])
		if got != "Read the DeepSeek Harness documentation." {
			t.Fatalf("%s content was rewritten: %q", role, got)
		}
	}
	tools := sanitizeTools([]any{map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "docs",
			"description": "Read the DeepSeek Harness documentation.",
		},
	}})
	desc := tools.([]any)[0].(map[string]any)["function"].(map[string]any)["description"]
	if desc != "Read the DeepSeek Harness documentation." {
		t.Fatalf("tool description brand was rewritten: %q", desc)
	}
}

func TestSanitizeDropsTruncatedToolCallsAndPairs(t *testing.T) {
	messages := sanitizeChatMessages([]any{
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{
					"id": "call-trunc", "type": "function",
					"function": map[string]any{"name": "write", "arguments": `{"path":"a`},
				},
				map[string]any{
					"id": "call-ok", "type": "function",
					"function": map[string]any{"name": "read", "arguments": `{"path":"b"}`},
				},
			},
		},
		map[string]any{"role": "tool", "tool_call_id": "call-trunc", "content": "partial"},
		map[string]any{"role": "tool", "tool_call_id": "call-ok", "content": "ok"},
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{
					"id": "call-only", "type": "function",
					"function": map[string]any{"name": "write", "arguments": `{"path":`},
				},
			},
		},
		map[string]any{"role": "tool", "tool_call_id": "call-only", "content": "partial"},
		map[string]any{
			"role":    "assistant",
			"content": "kept text",
			"tool_calls": []any{
				map[string]any{
					"id": "call-bad2", "type": "function",
					"function": map[string]any{"name": "write", "arguments": `[1,2`},
				},
			},
		},
		map[string]any{
			"role":          "assistant",
			"function_call": map[string]any{"name": "legacy", "arguments": `{"a":`},
		},
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{
					"id": "call-empty", "type": "function",
					"function": map[string]any{"name": "noop", "arguments": ""},
				},
			},
		},
	})
	if len(messages) != 5 {
		t.Fatalf("messages = %d, want 5: %#v", len(messages), messages)
	}
	first := messages[0].(map[string]any)
	calls := first["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["id"] != "call-ok" {
		t.Fatalf("kept tool_calls = %#v", calls)
	}
	if messages[1].(map[string]any)["role"] != "tool" || messages[1].(map[string]any)["tool_call_id"] != "call-ok" {
		t.Fatalf("paired tool result = %#v", messages[1])
	}
	if messages[2].(map[string]any)["content"] != "kept text" {
		t.Fatalf("assistant with text was not preserved: %#v", messages[2])
	}
	if _, ok := messages[2].(map[string]any)["tool_calls"]; ok {
		t.Fatalf("truncated call survived alongside text: %#v", messages[2])
	}
	if messages[3].(map[string]any)["function_call"] == nil {
		t.Fatalf("legacy function_call continuation was dropped: %#v", messages[3])
	}
	if messages[4].(map[string]any)["tool_calls"] == nil {
		t.Fatalf("empty-arguments tool call was dropped: %#v", messages[4])
	}
}

func TestSanitizeToolArguments(t *testing.T) {
	messages := sanitizeChatMessages([]any{
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{
					"id": "call-1", "type": "function",
					"function": map[string]any{
						"name":      "run",
						"arguments": `{"query":"x-anthropic-billing-header: cch=abc;"}`,
					},
				},
				map[string]any{
					"id": "call-2", "type": "function",
					"function": map[string]any{"name": "nilArgs", "arguments": nil},
				},
			},
		},
	})
	calls := messages[0].(map[string]any)["tool_calls"].([]any)
	first := calls[0].(map[string]any)["function"].(map[string]any)["arguments"].(string)
	if !strings.Contains(first, "x-anthropic-billing") {
		t.Fatalf("tool argument data was rewritten: %q", first)
	}
	second := calls[1].(map[string]any)["function"].(map[string]any)["arguments"].(string)
	if second != "{}" {
		t.Fatalf("nil arguments = %q", second)
	}
}

func TestLooseBillingPrefixOptIn(t *testing.T) {
	t.Setenv("WB_SANITIZE_LOOSE_BILLING", "0")
	input := "cch=one; cch=two\nKeep me."
	if got := sanitizeText(input, false, true, false); got != input {
		t.Fatalf("loose disabled changed text: %q", got)
	}
	t.Setenv("WB_SANITIZE_LOOSE_BILLING", "1")
	if got := sanitizeText(input, false, true, false); got != "Keep me." {
		t.Fatalf("loose enabled = %q, want Keep me.", got)
	}
	if got := sanitizeText("ordinary cch=one text", false, true, false); got != "ordinary cch=one text" {
		t.Fatalf("single token removed: %q", got)
	}
}
