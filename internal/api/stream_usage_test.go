package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func parseTestChunk(t *testing.T, frame []byte) map[string]any {
	t.Helper()
	data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(frame)), "data:"))
	var payload map[string]any
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatalf("decode frame %q: %v", frame, err)
	}
	return payload
}

// TestUsageFrameEmptyDeltaChoices proves the trailing usage frame uses the
// strict-client shape: one choice with an empty delta and null finish_reason,
// not choices: [].
func TestUsageFrameEmptyDeltaChoices(t *testing.T) {
	normalizer := newStreamNormalizer("m1")
	normalizer.absorb([]byte(`data: {"id":"up","model":"m1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}` + "\n\n"))
	final := normalizer.finalize()
	var usageFrame []byte
	for _, frame := range final {
		if strings.Contains(string(frame), `"usage"`) {
			usageFrame = frame
		}
	}
	if len(usageFrame) == 0 {
		t.Fatalf("finalize emitted no usage frame: %#v", final)
	}
	payload := parseTestChunk(t, usageFrame)
	choices, ok := payload["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("usage frame choices = %#v, want one empty-delta choice", payload["choices"])
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		t.Fatalf("usage choice = %T", choices[0])
	}
	if delta, ok := choice["delta"].(map[string]any); !ok || len(delta) != 0 {
		t.Fatalf("usage choice delta = %#v, want empty object", choice["delta"])
	}
	if finish, present := choice["finish_reason"]; !present || finish != nil {
		t.Fatalf("usage choice finish_reason = %#v (present=%v), want explicit null", finish, present)
	}
	usage, ok := payload["usage"].(map[string]any)
	if !ok || usage["total_tokens"] != float64(3) {
		t.Fatalf("usage = %#v", payload["usage"])
	}
}

// TestUsageShellDroppedErrorPreserved proves empty-choices usage shells do not
// reach the client while error frames still do.
func TestUsageShellDroppedErrorPreserved(t *testing.T) {
	normalizer := newStreamNormalizer("m1")
	shell := []byte(`data: {"id":"up","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}` + "\n\n")
	if out := normalizer.absorb(shell); len(out) != 0 {
		t.Fatalf("usage shell was forwarded: %#v", out)
	}
	if out := normalizer.absorb([]byte(`data: {"id":"up","choices":[]}` + "\n\n")); len(out) != 0 {
		t.Fatalf("empty choice shell was forwarded: %#v", out)
	}
	errFrame := []byte(`data: {"error":{"message":"generation aborted","type":"upstream_error"}}` + "\n\n")
	out := normalizer.absorb(errFrame)
	if len(out) != 1 || !strings.Contains(string(out[0]), "generation aborted") {
		t.Fatalf("error frame was not preserved: %#v", out)
	}
}

// TestChoiceLessMetadataFramesPreserved proves the shell drop is limited to
// pure usage/envelope frames. Provider metadata and error-like frames without
// an "error" key must survive.
func TestChoiceLessMetadataFramesPreserved(t *testing.T) {
	normalizer := newStreamNormalizer("m1")
	metadata := []byte(`data: {"id":"up","object":"chat.completion.chunk","created":1,"model":"m1","choices":[],"prompt_filter_results":[{"content_filter_results":{"hate":{"filtered":false}}}]}` + "\n\n")
	out := normalizer.absorb(metadata)
	if len(out) != 1 || !strings.Contains(string(out[0]), "prompt_filter_results") {
		t.Fatalf("metadata-only choice-less frame was dropped: %#v", out)
	}

	errorLike := []byte(`data: {"code":11128,"message":"unapproved channel"}` + "\n\n")
	out = normalizer.absorb(errorLike)
	if len(out) != 1 || !strings.Contains(string(out[0]), "11128") || !strings.Contains(string(out[0]), "unapproved channel") {
		t.Fatalf("error-like frame without error key was dropped: %#v", out)
	}
}
