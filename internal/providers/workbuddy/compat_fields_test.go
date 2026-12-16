package workbuddy

import "testing"

func TestChatBodyStripsCompatibilityFields(t *testing.T) {
	body := buildWorkBuddyRuleBody(t, map[string]any{}, "glm-5.3", map[string]any{
		"model":                  "glm-5.3",
		"messages":               []any{map[string]any{"role": "user", "content": "hi"}},
		"store":                  true,
		"prompt_cache_retention": "24h",
		"client_metadata":        map[string]any{"trace_id": "t1"},
		"extra_field":            "keep",
	})
	for _, key := range []string{"store", "prompt_cache_retention", "client_metadata"} {
		if _, exists := body[key]; exists {
			t.Fatalf("WorkBuddy body forwarded %q: %#v", key, body)
		}
	}
	if body["extra_field"] != "keep" {
		t.Fatalf("unrelated unknown field was dropped: %#v", body)
	}
}
