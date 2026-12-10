package providers

import (
	"encoding/json"
	"testing"
)

func TestWithModelUpdatesRawWithoutMutatingOriginal(t *testing.T) {
	raw := map[string]json.RawMessage{
		"model":    json.RawMessage(`"kimi-k3"`),
		"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`),
	}
	req := ChatRequest{Raw: raw, Model: "kimi-k3"}

	next := WithModel(req, "sn-kimi-k3")

	if next.Model != "sn-kimi-k3" {
		t.Fatalf("Model = %q, want sn-kimi-k3", next.Model)
	}
	if got := string(next.Raw["model"]); got != `"sn-kimi-k3"` {
		t.Fatalf("Raw[model] = %s, want \"sn-kimi-k3\"", got)
	}
	if got := string(next.Raw["messages"]); got != `[{"role":"user","content":"hi"}]` {
		t.Fatalf("Raw[messages] = %s, want unchanged", got)
	}
	if got := string(raw["model"]); got != `"kimi-k3"` {
		t.Fatalf("original Raw[model] mutated to %s, want \"kimi-k3\"", got)
	}
	if req.Model != "kimi-k3" {
		t.Fatalf("original Model mutated to %q, want kimi-k3", req.Model)
	}
}

func TestWithModelPreservesMessagesWhenRawAbsent(t *testing.T) {
	messages := []json.RawMessage{json.RawMessage(`{"role":"user","content":"hi"}`)}
	next := WithModel(ChatRequest{Model: "kimi-k3", Messages: messages}, "sn-kimi-k3")

	if got := string(next.Raw["model"]); got != `"sn-kimi-k3"` {
		t.Fatalf("Raw[model] = %s, want \"sn-kimi-k3\"", got)
	}
	if got := string(next.Raw["messages"]); got != `[{"role":"user","content":"hi"}]` {
		t.Fatalf("Raw[messages] = %s, want typed Messages preserved", got)
	}
}
