package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestEmbeddingsUpstreamPathAndBody(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "embed-account", realmCN, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmCN, dir, map[string]any{})
	fake := &chatTestFake{
		status: 200,
		body:   `{"code":0,"model":"bge-m3","data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`,
	}
	provider.chatBaseURL = newChatTestServer(t, fake).URL

	response, err := provider.Embeddings(context.Background(), providers.EmbeddingRequest{
		Model: "bge-m3", Input: []string{"你好"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Account != "embed-account" || response.Model != "bge-m3" {
		t.Fatalf("response = %#v", response)
	}
	if response.Usage["total_tokens"] != float64(3) {
		t.Fatalf("usage = %#v", response.Usage)
	}
	calls := fake.snapshot()
	if len(calls) != 1 || calls[0].Path != "/v2/embeddings" {
		t.Fatalf("calls = %#v", calls)
	}
	var sent struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	if err := json.Unmarshal(calls[0].Body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Model != "bge-m3" || len(sent.Input) != 1 || sent.Input[0] != "你好" {
		t.Fatalf("request body = %#v", sent)
	}
}

func TestEmbeddingsModelNotFoundAndInputTooLarge(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantCode   string
	}{
		{"model not found", 500, `{"code":11351,"msg":"embedding model [nope] not found"}`, 404, "model_not_found"},
		{"input too large", 500, `{"code":11353,"msg":"tei failed 413"}`, 400, "input_too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeChatAccount(t, dir, "embed-account", realmCN, map[string]any{"product": productDesktop})
			provider := setupChatProvider(t, realmCN, dir, map[string]any{})
			fake := &chatTestFake{status: tc.status, body: tc.body}
			provider.chatBaseURL = newChatTestServer(t, fake).URL
			_, err := provider.Embeddings(context.Background(), providers.EmbeddingRequest{Model: "nope", Input: []string{"x"}})
			var embedErr *providers.EmbeddingError
			if !errors.As(err, &embedErr) {
				t.Fatalf("err = %T %v", err, err)
			}
			if embedErr.Status != tc.wantStatus || embedErr.Code != tc.wantCode {
				t.Fatalf("err = %#v", embedErr)
			}
			if len(fake.snapshot()) != 1 {
				t.Fatalf("request-level error rotated accounts: %d calls", len(fake.snapshot()))
			}
		})
	}
}
