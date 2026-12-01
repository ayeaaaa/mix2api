package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const embeddingsBodyLimit = 8 << 20

type embeddingsRequest struct {
	Model string `json:"model"`
	Input any    `json:"input"`
	Realm string `json:"realm"`
}

// handleEmbeddings is the opt-in OpenAI-compatible embeddings endpoint. It
// uses the provider's account pool and chat transport, but records a distinct
// usage kind so embeddings never look like chat traffic.
func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeV1Error(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	if !s.embeddingsEnabled() {
		writeV1Error(w, http.StatusForbidden, "invalid_request_error", "embeddings endpoint is disabled; enable it in settings")
		return
	}
	defer func() { _ = r.Body.Close() }()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, embeddingsBodyLimit))
	decoder.UseNumber()
	var request embeddingsRequest
	if err := decoder.Decode(&request); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeV1Error(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body exceeds 8 MiB")
			return
		}
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	model := strings.TrimSpace(request.Model)
	if model == "" {
		model = "bge-m3"
	}
	inputs, err := normalizeEmbeddingInput(request.Input)
	if err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	realm, bare, failure := s.resolveEmbeddingRealm(r, model, request.Realm)
	if failure != nil {
		writeFailure(w, failure)
		return
	}
	provider := s.providerForRealm(realm)
	embeddingProvider, ok := provider.(providers.EmbeddingProvider)
	if !ok || embeddingProvider == nil {
		writeV1Error(w, http.StatusNotFound, "invalid_request_error", "embeddings are not supported for this realm")
		return
	}
	if patterns := keyAllowedModels(r); len(patterns) > 0 {
		allowed := providers.ModelAllowed(patterns, bare) ||
			providers.ModelAllowed(patterns, realm+"/"+bare) ||
			providers.ModelAllowed(patterns, realm+":"+bare)
		if !allowed {
			writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "model is not allowed by this API key")
			return
		}
	}
	started := time.Now()
	response, err := embeddingProvider.Embeddings(r.Context(), providers.EmbeddingRequest{
		Model: bare, Input: inputs, AllowedAccounts: keyAllowedAccounts(r),
	})
	if err != nil {
		failure := providerFailure(err)
		s.observeProtocol(r, ProtocolObservation{
			Protocol: "embeddings", Model: bare, RequestedModel: model, Realm: realm,
			Kind: "embedding", Outcome: "failed", Error: true,
			Status: failure.Status, Message: failure.Message,
			ElapsedMS: time.Since(started).Milliseconds(),
		})
		writeFailure(w, err)
		return
	}
	normalized, usage, err := normalizeEmbeddingsResponse(response.Body, len(inputs))
	if err != nil {
		writeV1Error(w, http.StatusBadGateway, "server_error", err.Error())
		return
	}
	modelID := strings.TrimSpace(response.Model)
	if modelID == "" {
		modelID = bare
	}
	s.observeProtocol(r, ProtocolObservation{
		Protocol: "embeddings", Model: modelID, RequestedModel: model, Realm: realm,
		Account: response.Account, Kind: "embedding", Outcome: "completed",
		Usage: usage, Status: http.StatusOK, ElapsedMS: time.Since(started).Milliseconds(),
	})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(normalized)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(normalized)
}

func (s *Server) embeddingsEnabled() bool {
	if s == nil || s.settings == nil || s.settings.Store == nil {
		return false
	}
	data, err := s.settings.Store.Load()
	if err != nil {
		return false
	}
	enabled, _ := data["embeddings_enabled"].(bool)
	return enabled
}

func normalizeEmbeddingInput(value any) ([]string, error) {
	switch typed := value.(type) {
	case nil:
		return nil, errors.New("input is required")
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, errors.New("input cannot be empty")
		}
		return []string{typed}, nil
	case []any:
		if len(typed) == 0 {
			return nil, errors.New("input cannot be an empty array")
		}
		out := make([]string, 0, len(typed))
		for index, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("input[%d] must be a string", index)
			}
			if strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("input[%d] cannot be empty", index)
			}
			out = append(out, text)
		}
		return out, nil
	default:
		return nil, errors.New("input must be a string or an array of strings")
	}
}

// resolveEmbeddingRealm picks the provider realm from the API key binding,
// an explicit realm field, or a model prefix. A key binding is authoritative;
// a conflicting prefix is rejected rather than silently routed elsewhere.
func (s *Server) resolveEmbeddingRealm(r *http.Request, model, explicit string) (string, string, *apiFailure) {
	raw := strings.TrimSpace(model)
	bare := raw
	prefixRealm := ""
	if head, tail, ok := strings.Cut(raw, "/"); ok {
		switch strings.ToLower(strings.TrimSpace(head)) {
		case "cn", "intl", "global":
			prefixRealm = strings.ToLower(strings.TrimSpace(head))
			bare = strings.TrimSpace(tail)
		}
	}
	if prefixRealm == "" {
		if head, tail, ok := strings.Cut(raw, ":"); ok {
			switch strings.ToLower(strings.TrimSpace(head)) {
			case "cn", "intl", "global":
				prefixRealm = strings.ToLower(strings.TrimSpace(head))
				bare = strings.TrimSpace(tail)
			}
		}
	}
	if bare == "" {
		return "", "", localFailure(http.StatusBadRequest, "model is required")
	}
	realm := strings.ToLower(strings.TrimSpace(explicit))
	if realm == "global" {
		realm = "intl"
	}
	if realm != "" && realm != "cn" && realm != "intl" {
		return "", "", localFailure(http.StatusBadRequest, "realm must be one of cn, intl")
	}
	if prefixRealm == "global" {
		prefixRealm = "intl"
	}
	if prefixRealm != "" {
		if realm != "" && realm != prefixRealm {
			return "", "", localFailure(http.StatusBadRequest, "model realm conflicts with the explicit realm")
		}
		realm = prefixRealm
	}
	bound := s.requestBoundRealm(r)
	if bound == "gateway" {
		bound = ""
	}
	if bound != "" && bound != "cn" && bound != "intl" {
		return "", "", localFailure(http.StatusBadRequest, "invalid API key realm")
	}
	if bound != "" {
		if realm != "" && realm != bound {
			return "", "", localFailure(http.StatusBadRequest, "model realm conflicts with the API key binding")
		}
		realm = bound
	}
	if realm == "" {
		realm = "cn"
	}
	return realm, bare, nil
}

func normalizeEmbeddingsResponse(raw []byte, want int) ([]byte, map[string]any, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, nil, errors.New("upstream response is not JSON")
	}
	var items []map[string]any
	if err := json.Unmarshal(object["data"], &items); err != nil {
		return nil, nil, errors.New("upstream response is missing data vectors")
	}
	if len(items) != want {
		return nil, nil, fmt.Errorf("upstream returned %d vectors for %d inputs", len(items), want)
	}
	out := make([]map[string]any, len(items))
	seen := make(map[int]bool, len(items))
	for index, item := range items {
		vector, ok := item["embedding"].([]any)
		if !ok || len(vector) == 0 {
			return nil, nil, fmt.Errorf("upstream data[%d] has no vector", index)
		}
		for _, value := range vector {
			if _, ok := value.(float64); !ok {
				return nil, nil, fmt.Errorf("upstream data[%d] has a non-numeric vector", index)
			}
		}
		position := index
		if value, present := item["index"]; present {
			number, ok := value.(float64)
			if !ok || number < 0 || number >= float64(want) || number != float64(int(number)) {
				return nil, nil, fmt.Errorf("upstream data[%d] has an invalid index", index)
			}
			position = int(number)
		}
		if seen[position] {
			return nil, nil, fmt.Errorf("upstream vector index %d is duplicated", position)
		}
		seen[position] = true
		item["object"] = "embedding"
		item["index"] = position
		out[index] = item
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	object["data"] = data
	object["object"] = json.RawMessage(`"list"`)
	normalized, err := json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	usage := map[string]any{}
	if rawUsage := object["usage"]; len(rawUsage) > 0 {
		_ = json.Unmarshal(rawUsage, &usage)
	}
	return normalized, usage, nil
}
