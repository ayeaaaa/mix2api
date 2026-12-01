package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

type embeddingStub struct {
	*stubProvider
	response providers.EmbeddingResponse
	err      error
	requests []providers.EmbeddingRequest
}

func (s *embeddingStub) Embeddings(_ context.Context, req providers.EmbeddingRequest) (providers.EmbeddingResponse, error) {
	s.requests = append(s.requests, req)
	return s.response, s.err
}

func newEmbeddingServer(t *testing.T, enabled bool) (*embeddingStub, *Server, *[]usage.RecordInput) {
	t.Helper()
	store, keyStore, _, _, dir := platformFixture(t)
	if _, err := store.Merge(map[string]any{"embeddings_enabled": enabled}); err != nil {
		t.Fatal(err)
	}
	service := settings.New(settings.Service{Store: store, Keys: keyStore, AccountsDir: dir, UsageDir: dir})
	stub := &embeddingStub{stubProvider: &stubProvider{id: "workbuddy", realm: "cn", models: []providers.Model{{"id": "bge-m3"}}}}
	var recorded []usage.RecordInput
	server := New(ServerOptions{
		Providers: []providers.Provider{stub}, Settings: service, KeyStore: keyStore,
		PanelAuth: passThroughAuth, APIKeyAuth: passThroughAuth,
		RecordUsage: func(_ context.Context, in usage.RecordInput) error {
			recorded = append(recorded, in)
			return nil
		},
	})
	return stub, server, &recorded
}

func TestEmbeddingsEndpointDisabled(t *testing.T) {
	_, server, _ := newEmbeddingServer(t, false)
	rec := doRequest(server, http.MethodPost, "/v1/embeddings", `{"model":"bge-m3","input":"hi"}`, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestEmbeddingsEndpointSuccessAndUsage(t *testing.T) {
	stub, server, recorded := newEmbeddingServer(t, true)
	stub.response = providers.EmbeddingResponse{
		Body:    json.RawMessage(`{"code":0,"model":"bge-m3","data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`),
		Model:   "bge-m3",
		Account: "acct-1",
		Usage:   map[string]any{"prompt_tokens": float64(3), "total_tokens": float64(3)},
	}
	rec := doRequest(server, http.MethodPost, "/v1/embeddings", `{"model":"bge-m3","input":["你好"]}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	body := decodeBody(t, rec)
	if body["object"] != "list" {
		t.Fatalf("object = %#v", body["object"])
	}
	data := body["data"].([]any)
	item := data[0].(map[string]any)
	if item["object"] != "embedding" || fmt.Sprint(item["index"]) != "0" {
		t.Fatalf("data[0] = %#v", item)
	}
	if len(stub.requests) != 1 || stub.requests[0].Model != "bge-m3" || len(stub.requests[0].Input) != 1 {
		t.Fatalf("provider request = %#v", stub.requests)
	}
	if len(*recorded) != 1 {
		t.Fatalf("usage rows = %d", len(*recorded))
	}
	row := (*recorded)[0]
	if row.Kind != "embedding" || row.Model != "bge-m3" || row.Account != "acct-1" || row.Realm != "cn" {
		t.Fatalf("usage row = %#v", row)
	}
}

func TestEmbeddingsEndpointRejectsBadInputAndUpstream(t *testing.T) {
	stub, server, _ := newEmbeddingServer(t, true)
	rec := doRequest(server, http.MethodPost, "/v1/embeddings", `{"model":"bge-m3","input":[]}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty input status=%d body=%s", rec.Code, rec.Body)
	}
	rec = doRequest(server, http.MethodPost, "/v1/embeddings", `{"model":"bge-m3","input":[1]}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-string input status=%d body=%s", rec.Code, rec.Body)
	}
	stub.err = &providers.EmbeddingError{Status: http.StatusNotFound, Type: "invalid_request_error", Code: "model_not_found", Message: "embedding model not found"}
	rec = doRequest(server, http.MethodPost, "/v1/embeddings", `{"model":"nope","input":"hi"}`, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "embedding model not found") {
		t.Fatalf("upstream error status=%d body=%s", rec.Code, rec.Body)
	}
}
