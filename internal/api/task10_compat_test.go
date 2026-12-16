package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func task10Provider(stream *stubStream) *stubProvider {
	return &stubProvider{
		id:         "workbuddy",
		realm:      "intl",
		models:     []providers.Model{{"id": "m1"}},
		openStream: stream,
	}
}

func TestLegacyCompletionsNonStreamStringAndArrayPrompt(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		body        string
		wantContent string
		checkParams bool
	}{
		{
			name:        "string prompt on /v1/completions",
			path:        "/v1/completions",
			body:        `{"model":"m1","prompt":"hello","max_tokens":16,"temperature":0.2,"stop":["END"]}`,
			wantContent: "hello",
			checkParams: true,
		},
		{
			name:        "array prompt on /completions",
			path:        "/completions",
			body:        `{"model":"m1","prompt":["first","second"]}`,
			wantContent: "first\nsecond",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := task10Provider(newStubStream(chatSSE(textChunks("up1", "answer")...)...))
			server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
			rec := serveRequest(server.Handler(), http.MethodPost, tc.path, tc.body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
			}
			body := decodeBody(t, rec)
			if body["object"] != "text_completion" {
				t.Fatalf("object = %#v, want text_completion", body["object"])
			}
			if body["model"] != "m1" {
				t.Fatalf("model = %#v, want m1", body["model"])
			}
			choices, _ := body["choices"].([]any)
			if len(choices) != 1 {
				t.Fatalf("choices = %#v", body["choices"])
			}
			choice, _ := choices[0].(map[string]any)
			if choice["text"] != "answer" {
				t.Fatalf("choice text = %#v, want answer", choice["text"])
			}
			if _, hasMessage := choice["message"]; hasMessage {
				t.Fatalf("legacy choice leaked message: %#v", choice)
			}
			if choice["finish_reason"] != "stop" {
				t.Fatalf("finish_reason = %#v, want stop", choice["finish_reason"])
			}
			if got := stringValue(choice["index"]); got != "0" {
				t.Fatalf("index = %#v, want 0", choice["index"])
			}
			usage, _ := body["usage"].(map[string]any)
			if stringValue(usage["total_tokens"]) != "12" || stringValue(usage["prompt_tokens"]) != "10" || stringValue(usage["completion_tokens"]) != "2" {
				t.Fatalf("usage = %#v", usage)
			}

			opened := provider.opened()
			if len(opened) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(opened))
			}
			raw := opened[0].Raw
			if _, exists := raw["prompt"]; exists {
				t.Fatalf("legacy prompt forwarded upstream: %s", raw["prompt"])
			}
			var messages []map[string]any
			if err := json.Unmarshal(raw["messages"], &messages); err != nil {
				t.Fatalf("messages JSON %s: %v", raw["messages"], err)
			}
			if len(messages) != 1 || messages[0]["role"] != "user" || messages[0]["content"] != tc.wantContent {
				t.Fatalf("messages = %#v, want one user message %q", messages, tc.wantContent)
			}
			if tc.checkParams {
				if string(raw["max_tokens"]) != "16" {
					t.Fatalf("max_tokens = %s, want 16", raw["max_tokens"])
				}
				if string(raw["temperature"]) != "0.2" {
					t.Fatalf("temperature = %s, want 0.2", raw["temperature"])
				}
				if !strings.Contains(string(raw["stop"]), "END") {
					t.Fatalf("stop = %s, want END", raw["stop"])
				}
			}
		})
	}
}

func TestLegacyCompletionsStreamShape(t *testing.T) {
	frames := chatSSE(
		map[string]any{"id": "up1", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": ""},
		}}},
		map[string]any{"id": "up1", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"content": "Hel"},
		}}},
		map[string]any{"id": "up1", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"content": "lo"},
		}}},
		map[string]any{"id": "up1", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
		}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12}},
	)
	provider := task10Provider(newStubStream(frames...))
	server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
	rec := serveRequest(server.Handler(), http.MethodPost, "/v1/completions",
		`{"model":"m1","prompt":"hi","stream":true}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/event-stream; charset=utf-8" {
		t.Fatalf("content type = %q", got)
	}
	body := rec.Body.String()
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("stream missing [DONE]: %q", body)
	}
	if strings.Contains(body, `"delta"`) || strings.Contains(body, "chat.completion.chunk") {
		t.Fatalf("legacy stream leaked chat chunk shape: %s", body)
	}

	var texts []string
	finish := ""
	sawUsage := false
	for _, block := range strings.Split(body, "\n\n") {
		line := strings.TrimSpace(block)
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
			t.Fatalf("chunk %q: %v", line, err)
		}
		if chunk["object"] != "text_completion" {
			t.Fatalf("chunk object = %#v, want text_completion", chunk["object"])
		}
		if id, _ := chunk["id"].(string); !strings.HasPrefix(id, "cmpl-") {
			t.Fatalf("chunk id = %q, want cmpl- prefix", id)
		}
		choices, _ := chunk["choices"].([]any)
		for _, rawChoice := range choices {
			choice, _ := rawChoice.(map[string]any)
			if _, hasDelta := choice["delta"]; hasDelta {
				t.Fatalf("legacy choice leaked delta: %#v", choice)
			}
			if _, hasMessage := choice["message"]; hasMessage {
				t.Fatalf("legacy choice leaked message: %#v", choice)
			}
			text, ok := choice["text"].(string)
			if !ok {
				t.Fatalf("legacy choice missing text: %#v", choice)
			}
			texts = append(texts, text)
			if value, _ := choice["finish_reason"].(string); value != "" {
				finish = value
			}
		}
		if usage, ok := chunk["usage"].(map[string]any); ok {
			sawUsage = true
			if usage["total_tokens"] != float64(12) {
				t.Fatalf("usage = %#v", usage)
			}
		}
	}
	if strings.Join(texts, "") != "Hello" {
		t.Fatalf("stream text = %q, want Hello", strings.Join(texts, ""))
	}
	if finish != "stop" {
		t.Fatalf("finish = %q, want stop", finish)
	}
	if !sawUsage {
		t.Fatalf("stream missing usage: %s", body)
	}
}

func TestLegacyCompletionsRejectsMissingOrUnsupportedPrompt(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing", `{"model":"m1"}`},
		{"empty array", `{"model":"m1","prompt":[]}`},
		{"token array unsupported", `{"model":"m1","prompt":[1,2,3]}`},
		{"mixed array", `{"model":"m1","prompt":["ok",2]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := task10Provider(newStubStream())
			server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
			rec := serveRequest(server.Handler(), http.MethodPost, "/v1/completions", tc.body, nil)
			requireErrorEnvelope(t, rec, http.StatusBadRequest, "invalid_request_error")
			if calls := provider.opened(); len(calls) != 0 {
				t.Fatalf("provider called for rejected prompt: %d", len(calls))
			}
		})
	}
}

func TestChatCompletionsPathStillUsesChatShape(t *testing.T) {
	provider := task10Provider(newStubStream(chatSSE(textChunks("up1", "answer")...)...))
	server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
	rec := serveRequest(server.Handler(), http.MethodPost, "/v1/chat/completions",
		`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	body := decodeBody(t, rec)
	if body["object"] != "chat.completion" {
		t.Fatalf("object = %#v, want chat.completion", body["object"])
	}
	choice := body["choices"].([]any)[0].(map[string]any)
	if _, ok := choice["message"].(map[string]any); !ok {
		t.Fatalf("chat choice missing message: %#v", choice)
	}
	if _, hasText := choice["text"]; hasText {
		t.Fatalf("chat choice leaked legacy text: %#v", choice)
	}
}

func TestResponsesClientMetadataAndPassiveWebSearch(t *testing.T) {
	stream := newStubStream(chatSSE(textChunks("u", "ok")...)...)
	server, provider := responseTestServer(t, stream, ServerOptions{})
	rec := serveRequest(server.Handler(), http.MethodPost, "/v1/responses", `{
		"model":"m1","input":"hi",
		"client_metadata":{"trace_id":"t1","user_id":"u1"},
		"store":true,
		"prompt_cache_retention":"24h",
		"tools":[
			{"type":"web_search"},
			{"type":"web_search_preview"},
			{"type":"function","name":"run","parameters":{"type":"object"}}
		]
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	opened := provider.opened()
	if len(opened) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(opened))
	}
	raw := opened[0].Raw
	for _, forbidden := range []string{"client_metadata", "store", "prompt_cache_retention"} {
		if _, exists := raw[forbidden]; exists {
			t.Fatalf("responses forwarded %s: %s", forbidden, raw[forbidden])
		}
	}
	var tools []map[string]any
	if err := json.Unmarshal(raw["tools"], &tools); err != nil {
		t.Fatalf("tools JSON %s: %v", raw["tools"], err)
	}
	if len(tools) != 1 {
		t.Fatalf("tools = %#v, want only function run", tools)
	}
	function, _ := tools[0]["function"].(map[string]any)
	if function == nil || stringValue(function["name"]) != "run" {
		t.Fatalf("function tool = %#v", tools[0])
	}
	if strings.Contains(string(raw["tools"]), "web_search") {
		t.Fatalf("passive web_search leaked upstream: %s", raw["tools"])
	}
	body := decodeBody(t, rec)
	if _, exists := body["stored"]; exists {
		t.Fatalf("response claimed persistence: %#v", body["stored"])
	}
}

func TestResponsesPassiveWebSearchOnlyDropsToolChoice(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"web_search object choice", `{"model":"m1","input":"hi","tools":[{"type":"web_search"}],"tool_choice":{"type":"web_search"}}`},
		{"web_search_preview object choice", `{"model":"m1","input":"hi","tools":[{"type":"web_search_preview"}],"tool_choice":{"type":"web_search_preview"}}`},
		{"web_search auto choice", `{"model":"m1","input":"hi","tools":[{"type":"web_search"}],"tool_choice":"auto"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream := newStubStream(chatSSE(textChunks("u", "ok")...)...)
			server, provider := responseTestServer(t, stream, ServerOptions{})
			rec := serveRequest(server.Handler(), http.MethodPost, "/v1/responses", tc.body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
			}
			opened := provider.opened()
			if len(opened) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(opened))
			}
			raw := opened[0].Raw
			if _, exists := raw["tools"]; exists {
				t.Fatalf("passive tool forwarded: %s", raw["tools"])
			}
			if _, exists := raw["tool_choice"]; exists {
				t.Fatalf("passive tool_choice forwarded: %s", raw["tool_choice"])
			}
		})
	}
}

func TestChatCompatibilityFieldsAcceptedAndStripped(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "store true with retention 24h",
			body: `{"model":"m1","messages":[{"role":"user","content":"hi"}],"store":true,"prompt_cache_retention":"24h"}`,
		},
		{
			name: "store false with in_memory retention",
			body: `{"model":"m1","messages":[{"role":"user","content":"hi"}],"store":false,"prompt_cache_retention":"in_memory"}`,
		},
		{
			name: "client metadata ignored",
			body: `{"model":"m1","messages":[{"role":"user","content":"hi"}],"client_metadata":{"trace_id":"t1"},"store":true}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := task10Provider(newStubStream(chatSSE(textChunks("up1", "ok")...)...))
			server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
			rec := serveRequest(server.Handler(), http.MethodPost, "/v1/chat/completions", tc.body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
			}
			opened := provider.opened()
			if len(opened) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(opened))
			}
			raw := opened[0].Raw
			for _, forbidden := range []string{"store", "prompt_cache_retention", "client_metadata"} {
				if _, exists := raw[forbidden]; exists {
					t.Fatalf("chat forwarded %s: %s", forbidden, raw[forbidden])
				}
			}
			body := decodeBody(t, rec)
			if body["object"] != "chat.completion" {
				t.Fatalf("object = %#v, want chat.completion", body["object"])
			}
			if _, exists := body["store"]; exists {
				t.Fatalf("chat response claimed store: %#v", body["store"])
			}
			if _, exists := body["stored"]; exists {
				t.Fatalf("chat response claimed stored: %#v", body["stored"])
			}
		})
	}
}

func TestResponsesStoreAndPromptCacheRetentionAcceptedAndStripped(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "store true with retention 24h",
			body: `{"model":"m1","input":"hi","store":true,"prompt_cache_retention":"24h"}`,
		},
		{
			name: "store false with in_memory retention",
			body: `{"model":"m1","input":"hi","store":false,"prompt_cache_retention":"in_memory"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream := newStubStream(chatSSE(textChunks("u", "ok")...)...)
			server, provider := responseTestServer(t, stream, ServerOptions{})
			rec := serveRequest(server.Handler(), http.MethodPost, "/v1/responses", tc.body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
			}
			opened := provider.opened()
			if len(opened) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(opened))
			}
			raw := opened[0].Raw
			for _, forbidden := range []string{"store", "prompt_cache_retention"} {
				if _, exists := raw[forbidden]; exists {
					t.Fatalf("responses forwarded %s: %s", forbidden, raw[forbidden])
				}
			}
			body := decodeBody(t, rec)
			if _, exists := body["store"]; exists {
				t.Fatalf("responses response claimed store: %#v", body["store"])
			}
			if _, exists := body["stored"]; exists {
				t.Fatalf("responses response claimed stored: %#v", body["stored"])
			}
		})
	}
}

func TestChatPassiveWebSearchDroppedWithoutExecutor(t *testing.T) {
	provider := task10Provider(newStubStream(chatSSE(textChunks("up1", "ok")...)...))
	server := newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
	rec := serveRequest(server.Handler(), http.MethodPost, "/v1/chat/completions", `{
		"model":"m1","messages":[{"role":"user","content":"hi"}],
		"tools":[
			{"type":"web_search"},
			{"type":"web_search_preview"},
			{"type":"function","function":{"name":"run"}}
		]
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	opened := provider.opened()
	if len(opened) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(opened))
	}
	raw := opened[0].Raw
	if strings.Contains(string(raw["tools"]), "web_search") {
		t.Fatalf("passive chat web_search leaked upstream: %s", raw["tools"])
	}
	var tools []map[string]any
	if err := json.Unmarshal(raw["tools"], &tools); err != nil {
		t.Fatalf("tools JSON %s: %v", raw["tools"], err)
	}
	if len(tools) != 1 || tools[0]["type"] != "function" {
		t.Fatalf("tools = %#v, want only function tool", tools)
	}

	provider = task10Provider(newStubStream(chatSSE(textChunks("up1", "ok")...)...))
	server = newTestServer(ServerOptions{Version: "test", Providers: []providers.Provider{provider}})
	rec = serveRequest(server.Handler(), http.MethodPost, "/v1/chat/completions", `{
		"model":"m1","messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"web_search"}],
		"tool_choice":"auto"
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("passive-only status = %d body=%s", rec.Code, rec.Body)
	}
	raw = provider.opened()[0].Raw
	if _, exists := raw["tools"]; exists {
		t.Fatalf("passive-only tools forwarded: %s", raw["tools"])
	}
	if _, exists := raw["tool_choice"]; exists {
		t.Fatalf("passive-only tool_choice forwarded: %s", raw["tool_choice"])
	}
}
