package workbuddy

import (
	"strings"
	"testing"
)

func rescueTestBody() map[string]any {
	return map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "SYS"},
			map[string]any{"role": "developer", "content": "DEV"},
			map[string]any{"role": "user", "content": "hello"},
			map[string]any{"role": "assistant", "content": "hi"},
			map[string]any{"role": "tool", "content": "result", "tool_call_id": "c1"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{
				"name": "do_it", "description": strings.Repeat("x", 300),
			}},
			map[string]any{"type": "function", "name": "bare", "description": strings.Repeat("y", 300)},
		},
	}
}

func rescueMessagesOf(t *testing.T, body map[string]any) []any {
	t.Helper()
	messages, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %#v", body["messages"])
	}
	return messages
}

func TestRescueStageSplitFoldsSystemIntoUser(t *testing.T) {
	resetRescueCache()
	t.Cleanup(resetRescueCache)
	body := rescueTestBody()
	out := rescueApply(body, rescueStageSplit)
	messages := rescueMessagesOf(t, out)
	if role := metaText(messages[0].(map[string]any)["role"]); role != "system" {
		t.Fatalf("first role = %q, want system", role)
	}
	if content := metaText(messages[0].(map[string]any)["content"]); content != rescueNeutralSystemPrompt {
		t.Fatalf("neutral system = %q", content)
	}
	if count := countRescueRoles(messages, "system", "developer"); count != 1 {
		t.Fatalf("system/developer count = %d, want 1 neutral system", count)
	}
	user := messages[1].(map[string]any)
	content := metaText(user["content"])
	if !strings.HasPrefix(content, "[Context]\nSYS\n\nDEV\n\nhello") {
		t.Fatalf("user context = %q", content)
	}
	// Input is untouched.
	if inputUser := metaText(rescueMessagesOf(t, body)[2].(map[string]any)["content"]); inputUser != "hello" {
		t.Fatalf("input body mutated: %q", inputUser)
	}
}

func TestRescueStageStripRemovesSystemText(t *testing.T) {
	resetRescueCache()
	t.Cleanup(resetRescueCache)
	body := rescueTestBody()
	out := rescueApply(body, rescueStageStrip)
	messages := rescueMessagesOf(t, out)
	if count := countRescueRoles(messages, "system", "developer"); count != 1 {
		t.Fatalf("system/developer count = %d, want 1 neutral system", count)
	}
	if content := metaText(messages[0].(map[string]any)["content"]); content != rescueNeutralSystemPrompt {
		t.Fatalf("neutral system = %q", content)
	}
	for _, raw := range messages[1:] {
		if strings.Contains(metaText(raw.(map[string]any)["content"]), "SYS") {
			t.Fatalf("system text leaked into %#v", raw)
		}
	}
}

func TestRescueStageNeutralTruncatesToolsAndStripsContext(t *testing.T) {
	resetRescueCache()
	t.Cleanup(resetRescueCache)
	body := rescueTestBody()
	originalToolDescription := body["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	// Simulate a body already carrying the stage-1 prefix.
	body["messages"].([]any)[2].(map[string]any)["content"] = "[Context]\nSYS\n\nhello"
	out := rescueApply(body, rescueStageNeutral)
	messages := rescueMessagesOf(t, out)
	user := metaText(messages[1].(map[string]any)["content"])
	if strings.Contains(user, "[Context]") {
		t.Fatalf("context prefix survived stage 3: %q", user)
	}
	tools := out["tools"].([]any)
	first := tools[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	if len([]rune(first)) > rescueToolDescriptionMax+3 || !strings.HasSuffix(first, "...") {
		t.Fatalf("function description = %d runes, want truncated", len([]rune(first)))
	}
	second := tools[1].(map[string]any)["description"].(string)
	if !strings.HasSuffix(second, "...") {
		t.Fatalf("bare tool description not truncated: %q", second)
	}
	// Deep copy: mutating the result must not touch the input body.
	tools[0].(map[string]any)["function"].(map[string]any)["description"] = "mutated"
	if got := body["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string); got != originalToolDescription {
		t.Fatalf("rescueApply shared tool maps with the input: %q", got)
	}
	// Tool args and message roles stay untouched.
	if tool := messages[3].(map[string]any); metaText(tool["tool_call_id"]) != "c1" {
		t.Fatalf("tool message mutated: %#v", tool)
	}
}

func TestRescueKeyStabilityAndSensitivity(t *testing.T) {
	resetRescueCache()
	t.Cleanup(resetRescueCache)
	body := rescueTestBody()
	messages := body["messages"].([]any)
	base := rescueKey("intl", "m1", "passthrough", messages, body["tools"])
	if again := rescueKey("intl", "m1", "passthrough", messages, body["tools"]); again != base {
		t.Fatalf("key unstable: %q vs %q", base, again)
	}
	if other := rescueKey("cn", "m1", "passthrough", messages, body["tools"]); other == base {
		t.Fatal("realm not part of the key")
	}
	if other := rescueKey("intl", "m1", "custom", messages, body["tools"]); other == base {
		t.Fatal("prompt mode not part of the key")
	}
	changed := []any{
		map[string]any{"role": "system", "content": "DIFFERENT"},
		map[string]any{"role": "user", "content": "hello"},
	}
	if other := rescueKey("intl", "m1", "passthrough", changed, body["tools"]); other == base {
		t.Fatal("system text not part of the key")
	}
	if other := rescueKey("intl", "m1", "passthrough", messages, []any{}); other == base {
		t.Fatal("tools not part of the key")
	}
}

func TestRescueCacheLifecycle(t *testing.T) {
	resetRescueCache()
	t.Cleanup(resetRescueCache)
	if _, ok := rescueCacheGet("k"); ok {
		t.Fatal("empty cache hit")
	}
	rescueCachePut("k", rescueStageStrip)
	if stage, ok := rescueCacheGet("k"); !ok || stage != rescueStageStrip {
		t.Fatalf("cache get = %d/%v", stage, ok)
	}
	rescueCacheDelete("k")
	if _, ok := rescueCacheGet("k"); ok {
		t.Fatal("cache delete failed")
	}
}

func countRescueRoles(messages []any, roles ...string) int {
	want := make(map[string]bool, len(roles))
	for _, role := range roles {
		want[role] = true
	}
	count := 0
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if want[strings.ToLower(metaText(message["role"]))] {
			count++
		}
	}
	return count
}
