package workbuddy

import (
	"strings"
	"testing"
)

func repeatedHistoryBody(repeats int) []any {
	return []any{
		map[string]any{"role": "system", "content": "You are a game assistant."},
		map[string]any{"role": "user", "content": "who is playing?"},
		map[string]any{
			"role":    "assistant",
			"content": strings.Repeat("The tg; the 2144; the user; ", repeats),
		},
		map[string]any{"role": "user", "content": "continue"},
	}
}

func TestScrubRepeatedAssistantHistory(t *testing.T) {
	messages := repeatedHistoryBody(10)
	got, changed := scrubRepeatedHistory(messages)
	if !changed {
		t.Fatal("repeated assistant history was not scrubbed")
	}
	content := metaText(got[2].(map[string]any)["content"])
	if count := strings.Count(content, "The tg"); count != 1 {
		t.Fatalf("assistant repeat count = %d, want 1: %q", count, content)
	}
	if got[1].(map[string]any)["content"] != "who is playing?" ||
		got[3].(map[string]any)["content"] != "continue" {
		t.Fatalf("non-assistant history was modified: %#v", got)
	}
}

func TestScrubRepeatedHistorySkipsCodeAndToolCalls(t *testing.T) {
	code := "```\n" + strings.Repeat("x;", 20) + "\n```"
	tools := []any{map[string]any{"id": "call_1", "type": "function"}}
	messages := []any{
		map[string]any{"role": "assistant", "content": code},
		map[string]any{"role": "assistant", "content": strings.Repeat("The tg; ", 10), "tool_calls": tools},
	}
	got, changed := scrubRepeatedHistory(messages)
	if !changed {
		t.Fatal("repeated text alongside tool_calls was not scrubbed")
	}
	if got[0].(map[string]any)["content"] != code {
		t.Fatal("code block was modified")
	}
	if got[1].(map[string]any)["tool_calls"] == nil {
		t.Fatal("tool_calls were removed")
	}
}

func TestNormalizeChatBodyScrubsHistoryWhenEnabled(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "history-scrub", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"history_repetition_scrub_enabled": true,
	})
	body := map[string]any{"messages": repeatedHistoryBody(10)}
	if err := provider.normalizeChatBody(body, "deepseek-v4.1-flash"); err != nil {
		t.Fatalf("normalizeChatBody: %v", err)
	}
	content := metaText(body["messages"].([]any)[2].(map[string]any)["content"])
	if count := strings.Count(content, "The tg"); count != 1 {
		t.Fatalf("assistant repeat count = %d, want 1: %q", count, content)
	}
}

func TestNormalizeChatBodyLeavesHistoryWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "history-scrub-off", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	body := map[string]any{"messages": repeatedHistoryBody(10)}
	if err := provider.normalizeChatBody(body, "deepseek-v4.1-flash"); err != nil {
		t.Fatalf("normalizeChatBody: %v", err)
	}
	content := metaText(body["messages"].([]any)[2].(map[string]any)["content"])
	if count := strings.Count(content, "The tg"); count != 10 {
		t.Fatalf("disabled scrub changed history: count=%d", count)
	}
}

func TestScrubRepeatedReasoningContent(t *testing.T) {
	reasoning := strings.Repeat("Let me run. ", 12)
	messages := []any{
		map[string]any{
			"role":              "assistant",
			"content":           "final answer",
			"reasoning_content": reasoning,
		},
	}
	got, changed := scrubRepeatedHistory(messages)
	if !changed {
		t.Fatal("repeated reasoning was not scrubbed")
	}
	message := got[0].(map[string]any)
	if count := strings.Count(metaText(message["reasoning_content"]), "Let me run"); count != 1 {
		t.Fatalf("reasoning repeat count = %d, want 1", count)
	}
	if message["content"] != "final answer" {
		t.Fatal("normal assistant content was modified")
	}
}
