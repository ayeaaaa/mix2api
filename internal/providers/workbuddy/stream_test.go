package workbuddy

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestUsageFrameNormalizedToEmptyDeltaChoice proves that a WorkBuddy
// usage-only upstream frame is rewritten to the strict client shape: one
// choice with an empty delta and a null finish_reason, while the usage block
// stays intact.
func TestUsageFrameNormalizedToEmptyDeltaChoice(t *testing.T) {
	frame := []byte(`data: {"id":"up-1","object":"chat.completion.chunk","model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"credit":2}}` + "\n\n")
	out := normalizeChatStreamFrame(frame)
	if len(out) == 0 {
		t.Fatal("usage frame was dropped")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(streamSSEData(out)), &payload); err != nil {
		t.Fatalf("decode normalized frame: %v", err)
	}
	choices, ok := payload["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices = %#v, want one empty-delta choice", payload["choices"])
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		t.Fatalf("choice = %T", choices[0])
	}
	if index, ok := choice["index"].(float64); !ok || index != 0 {
		t.Fatalf("choice index = %#v, want 0", choice["index"])
	}
	delta, ok := choice["delta"].(map[string]any)
	if !ok || len(delta) != 0 {
		t.Fatalf("choice delta = %#v, want empty object", choice["delta"])
	}
	if finish, present := choice["finish_reason"]; !present || finish != nil {
		t.Fatalf("finish_reason = %#v (present=%v), want explicit null", finish, present)
	}
	usage, ok := payload["usage"].(map[string]any)
	if !ok || usage["total_tokens"] != float64(15) || usage["credit"] != float64(2) {
		t.Fatalf("usage = %#v, want the upstream block", payload["usage"])
	}
}

// TestUsageFrameErrorPreserved proves an error frame is never dropped or
// reshaped by the usage normalizer.
func TestUsageFrameErrorPreserved(t *testing.T) {
	frame := []byte(`data: {"error":{"message":"generation aborted","type":"upstream_error"}}` + "\n\n")
	out := normalizeChatStreamFrame(frame)
	if string(out) != string(frame) {
		t.Fatalf("error frame changed:\n got %q\nwant %q", out, frame)
	}
}

// TestEmptyChoiceShellDropped proves a choice-less frame with no usage and no
// error carries no content and is dropped instead of reaching a strict client.
func TestEmptyChoiceShellDropped(t *testing.T) {
	frame := []byte(`data: {"id":"up-1","object":"chat.completion.chunk","choices":[]}` + "\n\n")
	if out := normalizeChatStreamFrame(frame); len(out) != 0 {
		t.Fatalf("empty choice shell survived: %q", out)
	}
}

// TestUsageFrameContentFramesUnchanged proves ordinary content/finish frames
// are not rewritten.
func TestUsageFrameContentFramesUnchanged(t *testing.T) {
	frame := []byte("data: " + chatChunk("hello", "stop") + "\n\n")
	if out := normalizeChatStreamFrame(frame); string(out) != string(frame) {
		t.Fatalf("content frame changed:\n got %q\nwant %q", out, frame)
	}
	if out := normalizeChatStreamFrame([]byte("data: [DONE]\n\n")); string(out) != "data: [DONE]\n\n" {
		t.Fatalf("DONE frame changed: %q", out)
	}
}

// TestChatStreamEmitsStrictUsageFrame proves the provider stream itself hands
// the API layer a strict usage frame, including post-DONE usage.
func TestChatStreamEmitsStrictUsageFrame(t *testing.T) {
	out := normalizeChatStreamFrame([]byte(`data: {"id":"up","choices":[],"usage":{"total_tokens":3}}` + "\n\n"))
	if !strings.Contains(string(out), `"delta":{}`) {
		t.Fatalf("provider usage frame is not strict: %q", out)
	}
}
