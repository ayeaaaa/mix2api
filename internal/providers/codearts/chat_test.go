package codearts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

var _ providers.HTTPError = (*APIError)(nil)

func TestChat1017ToolChoiceNoneKeepsDeclarations(t *testing.T) {
	build, err := buildChatBody(t5Request(t, map[string]any{
		"model": "deepseek-v4.1-flash-1017", "messages": t5Messages(t5UserMessage("do the thing")),
		"tool_choice": "none", "tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "run_shell", "parameters": map[string]any{"type": "object"}}}},
	}, ""))
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := build.Body["tools"].([]any)
	if len(tools) != 1 || build.Body["tool_choice"] != "none" || build.Body["model"] != "deepseek-v4.1-flash-1017" {
		t.Fatalf("1017 tool declarations/choice/model lost: %v", build.Body)
	}
}

func TestChatLongPrefixDefaultCohortRotatesThreeAccounts(t *testing.T) {
	t.Setenv("WB_AFFINITY_MAX_MSGS", "1")
	fake, _ := newT5Fake(t, nil)
	p, _ := newT5Provider(t, "u0", "u1", "u2", "u3", "u4", "u5")
	for i := 0; i < 6; i++ {
		req := t5Request(t, map[string]any{"model": "GLM-5.2", "messages": t5Messages(t5UserMessage("first"), map[string]any{"role": "assistant", "content": fmt.Sprint(i)})}, "")
		s, err := p.OpenChat(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		t5CollectFrames(t, s)
		_ = s.Close()
	}
	counts := map[string]int{}
	for _, call := range fake.snapshot() {
		counts[call.Header.Get("X-Auth-Token")]++
	}
	if len(counts) != 3 {
		t.Fatalf("default cohort used wrong membership: %v", counts)
	}
	for _, n := range counts {
		if n != 2 {
			t.Fatalf("default cohort not round robin: %v", counts)
		}
	}
}

func TestChatLongPrefixRotatesWithinV1Partition(t *testing.T) {
	t.Setenv("WB_AFFINITY_MAX_MSGS", "1")
	fake, _ := newT5Fake(t, nil)
	p, _ := newT5Provider(t, "u0", "u1", "u2", "u3", "u4", "u5")
	if _, err := p.store.Merge(map[string]any{"affinity_provider_strategies": map[string]any{"codearts": "partition"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		req := t5Request(t, map[string]any{"model": "GLM-5.2", "messages": t5Messages(t5UserMessage("first"), map[string]any{"role": "assistant", "content": fmt.Sprint(i)})}, "")
		s, err := p.OpenChat(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		t5CollectFrames(t, s)
		_ = s.Close()
	}
	counts := map[string]int{}
	for _, call := range fake.snapshot() {
		counts[call.Header.Get("X-Auth-Token")]++
	}
	if len(counts) != 2 {
		t.Fatalf("long affinity not bounded rotation: %v", counts)
	}
	for _, n := range counts {
		if n != 3 {
			t.Fatalf("not round robin: %v", counts)
		}
	}
}

func TestChat1017NoneChoiceKeepsLegacyFunctions(t *testing.T) {
	for _, choice := range []any{"none", map[string]any{"type": "none"}} {
		for _, legacy := range []bool{false, true} {
			payload := map[string]any{"model": "deepseek-v4.1-flash-1017", "messages": t5Messages(t5UserMessage("do the thing")), "tool_choice": choice}
			function := map[string]any{"name": "run_shell", "parameters": map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}, "required": []any{"command"}}}
			if legacy {
				payload["functions"] = []any{function}
			} else {
				payload["tools"] = []any{map[string]any{"type": "function", "function": function}}
			}
			build, err := buildChatBody(t5Request(t, payload, ""))
			if err != nil {
				t.Fatal(err)
			}
			tools, _ := build.Body["tools"].([]any)
			if len(tools) != 1 || build.Body["tool_choice"] != "none" {
				t.Fatalf("choice=%v legacy=%v: tool declarations or none selection lost: %v", choice, legacy, build.Body)
			}
			fn := tools[0].(map[string]any)["function"].(map[string]any)
			params := fn["parameters"].(map[string]any)
			if fn["name"] != "run_shell" || params["properties"].(map[string]any)["command"] == nil {
				t.Fatalf("function schema lost: %v", fn)
			}
			if _, exists := build.Body["functions"]; exists {
				t.Fatal("legacy declarations must be represented as modern tools on the upstream wire")
			}
		}
	}
}

func TestChat1017LegacyFunctionSelection(t *testing.T) {
	for _, tc := range []struct {
		legacy any
		modern string
		want   string
	}{
		{"none", "", "none"}, {"auto", "", "auto"}, {"none", "auto", "auto"}, {map[string]any{"name": "run_shell"}, "", "required"},
	} {
		payload := map[string]any{"model": "deepseek-v4.1-flash-1017", "messages": t5Messages(t5UserMessage("hi")), "functions": []any{map[string]any{"name": "run_shell", "parameters": map[string]any{"type": "object"}}}, "function_call": tc.legacy}
		if tc.modern != "" {
			payload["tool_choice"] = tc.modern
		}
		build, err := buildChatBody(t5Request(t, payload, ""))
		if err != nil {
			t.Fatal(err)
		}
		if build.Body["tool_choice"] != tc.want || len(chatList(build.Body["tools"])) != 1 {
			t.Fatalf("legacy=%v modern=%s: selection/schema lost: %v", tc.legacy, tc.modern, build.Body)
		}
	}
}

type t5Capture struct {
	Method string
	Path   string
	Host   string
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

type t5Fake struct {
	mu       sync.Mutex
	calls    int
	captures []t5Capture
	respond  func(w http.ResponseWriter, r *http.Request, call int)
}

func (f *t5Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	_ = decoder.Decode(&body)

	f.mu.Lock()
	f.calls++
	call := f.calls
	f.captures = append(f.captures, t5Capture{
		Method: r.Method,
		Path:   r.URL.Path,
		Host:   r.Host,
		Header: r.Header.Clone(),
		Body:   body,
		Raw:    append([]byte(nil), raw...),
	})
	respond := f.respond
	f.mu.Unlock()

	if respond != nil {
		respond(w, r, call)
		return
	}
	t5WriteSuccess(w)
}

func (f *t5Fake) snapshot() []t5Capture {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]t5Capture, len(f.captures))
	copy(out, f.captures)
	return out
}

func (f *t5Fake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func newT5Fake(t *testing.T, respond func(w http.ResponseWriter, r *http.Request, call int)) (*t5Fake, *httptest.Server) {
	t.Helper()
	fake := &t5Fake{respond: respond}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Setenv("WB_CODEARTS_SNAP_HOST", server.URL)
	t.Setenv("WB_CODEARTS_BENEFIT_HOST", server.URL)
	t.Setenv("WB_CODEARTS_STS_HOST", server.URL)
	return fake, server
}

func t5WriteSSEFrames(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, frame := range frames {
		_, _ = io.WriteString(w, frame)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func t5DataFrame(payload string) string {
	return "data: " + payload + "\n\n"
}

func t5WriteSuccess(w http.ResponseWriter) {
	t5WriteSSEFrames(w,
		t5DataFrame(`{"id":"upstream","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`),
		t5DataFrame(`{"id":"upstream","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":null}]}`),
		t5DataFrame(`{"id":"upstream","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		t5DataFrame(`{"id":"upstream","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`),
		"data: [DONE]\n\n",
	)
}

func newT5Provider(t *testing.T, uids ...string) (*Provider, map[string]*Account) {
	t.Helper()
	dir := t.TempDir()
	provider, err := New(config.New(filepath.Join(dir, "settings.json")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cfg, err := SaveConfig(provider.store, map[string]any{
		"enabled":                true,
		"stream_timeout_seconds": 600,
		"models_ttl_seconds":     3600,
		"max_concurrent":         1,
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	provider.pool.SetConfig(cfg)
	provider.chatRetryDelay = time.Millisecond
	provider.streamIdleTimeout = 2 * time.Second

	accounts := make(map[string]*Account, len(uids))
	for _, uid := range uids {
		auth := testAuth(uid)
		auth.Expiration = time.Now().Add(4 * time.Hour)
		account, err := provider.Pool().Add(auth)
		if err != nil {
			t.Fatalf("Pool.Add(%s): %v", uid, err)
		}
		setAccountCatalog(t, account, []Model{
			{"id": "GLM-5.2", "max_tokens": int64(8192)},
			{"id": "GLM-5.3-Flash", "max_tokens": int64(32000)},
			{"id": "Qwen3-VL-235B", "max_tokens": int64(8192)},
		}, time.Now())
		accounts[uid] = account
	}
	return provider, accounts
}

func t5Request(t *testing.T, values map[string]any, sessionKey string) providers.ChatRequest {
	t.Helper()
	raw := make(map[string]json.RawMessage, len(values))
	for key, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal %s: %v", key, err)
		}
		raw[key] = encoded
	}
	return providers.ChatRequest{Raw: raw, SessionKey: sessionKey}
}

func t5Messages(values ...any) []any {
	return values
}

func t5UserMessage(text string) map[string]any {
	return map[string]any{"role": "user", "content": text}
}

func t5DecodeFrame(t *testing.T, frame []byte) map[string]any {
	t.Helper()
	text := string(frame)
	if !strings.HasPrefix(text, "data: ") || !strings.HasSuffix(text, "\n\n") {
		t.Fatalf("not a complete SSE data frame: %q", text)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(text, "data: "), "\n\n")
	var decoded map[string]any
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("decode frame %q: %v", text, err)
	}
	return decoded
}

func t5CollectFrames(t *testing.T, stream providers.ChatStream) [][]byte {
	t.Helper()
	frames := make([][]byte, 0, 8)
	for index := 0; index < 200; index++ {
		frame, err := stream.Next()
		if errors.Is(err, io.EOF) {
			return frames
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if !bytes.HasPrefix(frame, []byte("data: ")) || !bytes.HasSuffix(frame, []byte("\n\n")) {
			t.Fatalf("Next returned an incomplete frame: %q", frame)
		}
		frames = append(frames, frame)
	}
	t.Fatal("stream did not terminate")
	return nil
}

func t5Delta(frame []byte) map[string]any {
	var decoded map[string]any
	text := strings.TrimSuffix(strings.TrimPrefix(string(frame), "data: "), "\n\n")
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return nil
	}
	choices, _ := decoded["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	choice, _ := choices[0].(map[string]any)
	delta, _ := choice["delta"].(map[string]any)
	return delta
}

func t5Finish(frame []byte) any {
	var decoded map[string]any
	text := strings.TrimSuffix(strings.TrimPrefix(string(frame), "data: "), "\n\n")
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return nil
	}
	choices, _ := decoded["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	choice, _ := choices[0].(map[string]any)
	return choice["finish_reason"]
}

func t5Text(value any) string {
	return modelText(value)
}

func t5FrameStrings(frames [][]byte) string {
	var builder strings.Builder
	for _, frame := range frames {
		builder.Write(frame)
	}
	return builder.String()
}

func t5HeaderMap(header http.Header) map[string][]string {
	return map[string][]string(header)
}

func TestChatDisabledProviderReturnsV1BadRequest(t *testing.T) {
	dir := t.TempDir()
	provider, err := New(config.New(filepath.Join(dir, "settings.json")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("OpenChat error = %T %v, want *APIError", err, err)
	}
	if apiErr.HTTPStatus() != http.StatusBadRequest || apiErr.ErrorType() != "invalid_request_error" {
		t.Fatalf("disabled provider mapping = %d/%s", apiErr.HTTPStatus(), apiErr.ErrorType())
	}
	const want = "CodeArts 出口未启用：请到设置页打开「启用 CodeArts 出口」。"
	if apiErr.SafeMessage() != want {
		t.Fatalf("disabled message = %q, want %q", apiErr.SafeMessage(), want)
	}
}

func TestChatLiveSettingsDisableRejectsImmediately(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, accounts := newT5Provider(t, "u1")

	if _, err := SaveConfig(provider.store, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable settings: %v", err)
	}
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindBadRequest ||
		apiErr.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("disabled after live settings = %v, want v1 400", err)
	}
	if apiErr.SafeMessage() != disabledChatMessage {
		t.Fatalf("live-disabled message = %q", apiErr.SafeMessage())
	}
	if fake.callCount() != 0 {
		t.Fatalf("disabled realm reached upstream: calls = %d", fake.callCount())
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("disabled realm leaked a slot: %d", accounts["u1"].activeConcurrent)
	}

	if _, err := SaveConfig(provider.store, map[string]any{"enabled": true}); err != nil {
		t.Fatalf("re-enable settings: %v", err)
	}
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("re-enabled OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if fake.callCount() != 1 {
		t.Fatalf("re-enabled calls = %d, want 1", fake.callCount())
	}
}

func TestChatBodyAllowlistCanonicalAndClamp(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":                 "glm-5.2",
		"messages":              t5Messages(t5UserMessage("hi")),
		"temperature":           0.2,
		"top_p":                 0.9,
		"top_k":                 5,
		"seed":                  7,
		"frequency_penalty":     0.1,
		"presence_penalty":      0.2,
		"stop":                  "END",
		"response_format":       map[string]any{"type": "json_object"},
		"parallel_tool_calls":   false,
		"max_completion_tokens": 999999,
		"n":                     2,
		"stream_options":        map[string]any{"include_usage": true},
		"user":                  "cli",
		"conversation_id":       "not-a-chat-id",
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()

	captures := fake.snapshot()
	if len(captures) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(captures))
	}
	if captures[0].Method != http.MethodPost {
		t.Fatalf("method = %q, want POST", captures[0].Method)
	}
	if captures[0].Header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", captures[0].Header.Get("Content-Type"))
	}
	if captures[0].Path != chatCompletionsPath {
		t.Fatalf("path = %q, want %q", captures[0].Path, chatCompletionsPath)
	}
	body := captures[0].Body
	if got := t5Text(body["model"]); got != "GLM-5.2" {
		t.Fatalf("model = %q, want GLM-5.2", got)
	}
	if got := t5Text(body["max_tokens"]); got != "8192" {
		t.Fatalf("max_tokens = %q, want clamped 8192", got)
	}
	if _, exists := body["max_completion_tokens"]; exists {
		t.Fatalf("max_completion_tokens was not folded into max_tokens: %#v", body)
	}
	for _, key := range []string{"n", "stream_options", "user", "conversation_id", "reasoningEffort", "thinking", "enable_thinking"} {
		if _, exists := body[key]; exists {
			t.Fatalf("disallowed key %q reached upstream: %#v", key, body)
		}
	}
	if body["stream"] != true || body["tool_stream"] != true {
		t.Fatalf("stream flags = %#v/%#v", body["stream"], body["tool_stream"])
	}
	stop, ok := body["stop"].([]any)
	if !ok || len(stop) != 1 || stop[0] != "END" {
		t.Fatalf("stop = %#v, want [END]", body["stop"])
	}
	for _, key := range []string{"temperature", "top_p", "top_k", "seed", "frequency_penalty", "presence_penalty", "response_format", "parallel_tool_calls"} {
		if _, exists := body[key]; !exists {
			t.Fatalf("allowed key %q was dropped: %#v", key, body)
		}
	}
	if body["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls = %#v, want false", body["parallel_tool_calls"])
	}
}

func TestChatClampsBothTokenSpellings(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":                 "GLM-5.2",
		"messages":              t5Messages(t5UserMessage("hi")),
		"max_tokens":            200000,
		"max_completion_tokens": 190000,
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()
	body := fake.snapshot()[0].Body
	if t5Text(body["max_tokens"]) != "8192" || t5Text(body["max_completion_tokens"]) != "8192" {
		t.Fatalf("both token spellings not clamped: %#v", body)
	}
}

func TestChatNullMaxTokensFoldsCompletionTokens(t *testing.T) {
	_, body, err := t5OpenBody(t, map[string]any{
		"model":                 "GLM-5.2",
		"messages":              t5Messages(t5UserMessage("hi")),
		"max_tokens":            nil,
		"max_completion_tokens": 4096,
	})
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	if got := t5Text(body["max_tokens"]); got != "4096" {
		t.Fatalf("max_tokens = %q, want completion value 4096", got)
	}
	if _, exists := body["max_completion_tokens"]; exists {
		t.Fatalf("max_completion_tokens was not folded: %#v", body)
	}
}

func TestChatInvalidOutputTokensRejectedWithoutFailover(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, accounts := newT5Provider(t, "u1")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":      "GLM-5.2",
		"messages":   t5Messages(t5UserMessage("hi")),
		"max_tokens": "abc",
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("error = %v, want 400", err)
	}
	if !strings.Contains(apiErr.SafeMessage(), "max_tokens must be a positive integer") {
		t.Fatalf("message = %q", apiErr.SafeMessage())
	}
	if fake.callCount() != 0 {
		t.Fatalf("upstream calls = %d, want 0", fake.callCount())
	}
	account := accounts["u1"]
	if account.State.CoolUntil != 0 {
		t.Fatalf("validation error cooled the account: %+v", account.State)
	}
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", account.activeConcurrent)
	}
}

func t5OpenBody(t *testing.T, values map[string]any) (*t5Fake, map[string]any, error) {
	t.Helper()
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, values, ""))
	if err == nil {
		_ = stream.Close()
	}
	captures := fake.snapshot()
	if len(captures) == 0 {
		return fake, nil, err
	}
	return fake, captures[len(captures)-1].Body, err
}

func TestChatReasoningEffortMapping(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		values := map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}
		for key, value := range extra {
			values[key] = value
		}
		return values
	}

	t.Run("direct", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"reasoning_effort": "high"}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "high" {
			t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
		}
	})

	t.Run("camel", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"reasoningEffort": "medium"}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "medium" {
			t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
		}
	})

	t.Run("thinking enabled", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"thinking": map[string]any{"type": "enabled"}}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "high" {
			t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
		}
	})

	t.Run("thinking budget max", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"thinking": map[string]any{
			"type": "enabled", "budget_tokens": 31999,
		}}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "max" {
			t.Fatalf("reasoning_effort = %#v, want max", body["reasoning_effort"])
		}
	})

	t.Run("thinking explicit max", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"thinking": map[string]any{
			"type": "enabled", "effort": "max",
		}}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "max" {
			t.Fatalf("reasoning_effort = %#v, want max", body["reasoning_effort"])
		}
	})

	t.Run("thinking disabled", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"thinking": map[string]any{"type": "disabled"}}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "none" {
			t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
		}
	})

	t.Run("enable thinking false", func(t *testing.T) {
		_, body, err := t5OpenBody(t, base(map[string]any{"enable_thinking": false}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "none" {
			t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
		}
	})

	t.Run("invalid", func(t *testing.T) {
		fake, body, err := t5OpenBody(t, base(map[string]any{"reasoning_effort": "auto"}))
		if err == nil {
			t.Fatalf("OpenChat succeeded with invalid effort: %#v", body)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("error = %v, want 400", err)
		}
		if !strings.Contains(apiErr.SafeMessage(), "reasoning_effort must be one of") {
			t.Fatalf("message = %q", apiErr.SafeMessage())
		}
		if fake.callCount() != 0 {
			t.Fatalf("invalid effort reached upstream %d times", fake.callCount())
		}
	})

	t.Run("always thinking none becomes low", func(t *testing.T) {
		_, body, err := t5OpenBody(t, map[string]any{
			"model":            "glm-5.3-flash",
			"messages":         t5Messages(t5UserMessage("hi")),
			"reasoning_effort": "none",
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		if body["reasoning_effort"] != "low" {
			t.Fatalf("reasoning_effort = %#v, want low", body["reasoning_effort"])
		}
	})

	t.Run("always thinking rejects medium", func(t *testing.T) {
		fake, _, err := t5OpenBody(t, map[string]any{
			"model":            "glm-5.3-flash",
			"messages":         t5Messages(t5UserMessage("hi")),
			"reasoning_effort": "medium",
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("error = %v, want 400", err)
		}
		if fake.callCount() != 0 {
			t.Fatalf("invalid effort reached upstream %d times", fake.callCount())
		}
	})
}

func TestChatContentImagesAndTools(t *testing.T) {
	t.Run("content parts", func(t *testing.T) {
		_, body, err := t5OpenBody(t, map[string]any{
			"model": "GLM-5.2",
			"messages": t5Messages(
				map[string]any{"role": "developer", "content": "rules"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "hello "},
					map[string]any{"type": "text", "text": "world"},
				}},
			),
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		messages, _ := body["messages"].([]any)
		if len(messages) != 2 {
			t.Fatalf("messages = %#v", messages)
		}
		first, _ := messages[0].(map[string]any)
		if first["role"] != "system" {
			t.Fatalf("developer role = %#v, want system", first["role"])
		}
		second, _ := messages[1].(map[string]any)
		if second["content"] != "hello world" {
			t.Fatalf("flattened content = %#v, want hello world", second["content"])
		}
	})

	t.Run("images", func(t *testing.T) {
		_, body, err := t5OpenBody(t, map[string]any{
			"model": "Qwen3-VL-235B",
			"messages": t5Messages(map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "look"},
					map[string]any{"type": "image_url", "image_url": map[string]any{
						"url": "data:image/png;base64,AAA", "detail": "high",
					}},
					map[string]any{"type": "image", "source": map[string]any{
						"type": "base64", "media_type": "image/jpeg", "data": "BBB",
					}},
					map[string]any{"type": "image", "source": map[string]any{
						"type": "url", "url": "https://example.test/img.png",
					}},
					map[string]any{"type": "input_image", "image_url": "https://example.test/resp.png"},
				},
			}),
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		messages, _ := body["messages"].([]any)
		message, _ := messages[0].(map[string]any)
		parts, ok := message["content"].([]any)
		if !ok || len(parts) != 5 {
			t.Fatalf("image content = %#v", message["content"])
		}
		want := []map[string]any{
			{"type": "text", "text": "look"},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA", "detail": "high"}},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64,BBB"}},
			{"type": "image_url", "image_url": map[string]any{"url": "https://example.test/img.png"}},
			{"type": "image_url", "image_url": map[string]any{"url": "https://example.test/resp.png"}},
		}
		for index, expected := range want {
			part, _ := parts[index].(map[string]any)
			left, _ := json.Marshal(part)
			right, _ := json.Marshal(expected)
			if string(left) != string(right) {
				t.Fatalf("part %d = %s, want %s", index, left, right)
			}
		}
	})

	t.Run("tools and tool choice", func(t *testing.T) {
		_, body, err := t5OpenBody(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
			"tools": []any{
				map[string]any{"type": "function", "function": map[string]any{"name": "ok", "parameters": map[string]any{}}},
				map[string]any{"type": "function"},
				map[string]any{"type": "web_search"},
				map[string]any{"type": "function", "function": map[string]any{"name": "no_params"}},
				map[string]any{"type": "function", "function": map[string]any{"name": "ok"}},
				map[string]any{"name": "flat", "description": "d"},
			},
			"tool_choice": map[string]any{
				"type": "function", "function": map[string]any{"name": "flat"},
			},
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		tools, _ := body["tools"].([]any)
		if len(tools) != 1 {
			t.Fatalf("tools = %#v, want only flat", tools)
		}
		tool, _ := tools[0].(map[string]any)
		fn, _ := tool["function"].(map[string]any)
		if fn["name"] != "flat" {
			t.Fatalf("function = %#v", fn)
		}
		params, _ := fn["parameters"].(map[string]any)
		if params["type"] != "object" || params["properties"] == nil {
			t.Fatalf("flat tool parameters not normalized: %#v", params)
		}
		if body["tool_choice"] != "required" {
			t.Fatalf("tool_choice = %#v, want required", body["tool_choice"])
		}
	})

	t.Run("tool pairing repair", func(t *testing.T) {
		_, body, err := t5OpenBody(t, map[string]any{
			"model": "GLM-5.2",
			"messages": t5Messages(
				map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
					map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "a", "arguments": "{}"}},
					map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "b", "arguments": "{}"}},
				}},
				map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
					map[string]any{"id": "call_3", "type": "function", "function": map[string]any{"name": "c", "arguments": "{}"}},
				}, "reasoning_content": "more"},
				map[string]any{"role": "user", "content": "wait"},
				map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "one"},
				map[string]any{"role": "tool", "tool_call_id": "call_2", "content": "two"},
				map[string]any{"role": "tool", "tool_call_id": "orphan", "content": "drop"},
			),
		})
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		messages, _ := body["messages"].([]any)
		if len(messages) != 4 {
			t.Fatalf("repaired messages = %#v", messages)
		}
		assistant, _ := messages[0].(map[string]any)
		calls, _ := assistant["tool_calls"].([]any)
		if len(calls) != 2 {
			t.Fatalf("merged calls = %#v, want call_1/call_2 only", calls)
		}
		if assistant["reasoning_content"] != "more" {
			t.Fatalf("reasoning_content = %#v", assistant["reasoning_content"])
		}
		result1, _ := messages[1].(map[string]any)
		result2, _ := messages[2].(map[string]any)
		intruder, _ := messages[3].(map[string]any)
		if result1["tool_call_id"] != "call_1" || result2["tool_call_id"] != "call_2" || intruder["content"] != "wait" {
			t.Fatalf("tool result repack order = %#v", messages)
		}
	})
}

func TestChatNestedToolSchemaNormalization(t *testing.T) {
	_, body, err := t5OpenBody(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
		"tools": []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "nested",
				"parameters": map[string]any{
					"type": "dict",
					"properties": map[string]any{
						"name": map[string]any{"type": "str", "description": nil},
						"age":  map[string]any{"type": "int"},
						"tags": map[string]any{
							"type":  "list",
							"items": []any{map[string]any{"type": "text"}, "junk"},
						},
						"meta": map[string]any{
							"type":       "dict",
							"properties": map[string]any{"ok": map[string]any{"type": "bool"}},
							"required":   []any{nil, "ok", ""},
						},
					},
					"required": []any{nil, "name", ""},
					"$defs":    map[string]any{"inner": map[string]any{"type": "float"}},
					"anyOf":    []any{map[string]any{"type": "float"}},
				},
			},
		}},
	})
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %#v", tools)
	}
	tool, _ := tools[0].(map[string]any)
	function, _ := tool["function"].(map[string]any)
	params, _ := function["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("parameter type = %#v, want object", params["type"])
	}
	properties, _ := params["properties"].(map[string]any)
	name, _ := properties["name"].(map[string]any)
	if name["type"] != "string" {
		t.Fatalf("name.type = %#v, want string", name["type"])
	}
	if _, exists := name["description"]; exists {
		t.Fatalf("null description survived: %#v", name)
	}
	age, _ := properties["age"].(map[string]any)
	if age["type"] != "integer" {
		t.Fatalf("age.type = %#v, want integer", age["type"])
	}
	tags, _ := properties["tags"].(map[string]any)
	items, _ := tags["items"].(map[string]any)
	if tags["type"] != "array" || items["type"] != "string" {
		t.Fatalf("tags schema = %#v", tags)
	}
	meta, _ := properties["meta"].(map[string]any)
	metaProperties, _ := meta["properties"].(map[string]any)
	okSchema, _ := metaProperties["ok"].(map[string]any)
	metaRequired, _ := meta["required"].([]any)
	if meta["type"] != "object" || okSchema["type"] != "boolean" ||
		len(metaRequired) != 1 || metaRequired[0] != "ok" {
		t.Fatalf("meta schema = %#v", meta)
	}
	required, _ := params["required"].([]any)
	if len(required) != 1 || required[0] != "name" {
		t.Fatalf("required = %#v, want [name]", required)
	}
	defs, _ := params["$defs"].(map[string]any)
	inner, _ := defs["inner"].(map[string]any)
	branches, _ := params["anyOf"].([]any)
	branch, _ := branches[0].(map[string]any)
	if inner["type"] != "number" || branch["type"] != "number" {
		t.Fatalf("nested definitions = %#v / %#v", inner, branch)
	}
}

func TestChatIdentityHeadersChatIDAndPromptCache(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, accounts := newT5Provider(t, "u1")
	accounts["u1"].SetModelBenefit(map[string]bool{"glm-5.2": true})

	conversationID := "0123456789abcdef0123456789abcdef"
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":           "GLM-5.2",
		"messages":        t5Messages(t5UserMessage("hi")),
		"conversation_id": conversationID,
	}, "ignored-session"))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()

	captures := fake.snapshot()
	if len(captures) != 1 {
		t.Fatalf("calls = %d", len(captures))
	}
	capture := captures[0]
	body := capture.Body
	if body["chat_id"] != conversationID || body["prompt_cache_key"] != conversationID {
		t.Fatalf("chat_id/prompt_cache_key = %#v/%#v", body["chat_id"], body["prompt_cache_key"])
	}
	if _, ok := body["user_prompt"]; ok {
		t.Fatalf("mainland body gained user_prompt: %#v", body)
	}
	wantSession := t5SHA("codearts-session:" + conversationID)
	headers := capture.Header
	if got := headers.Get("Chat-Id"); got != conversationID {
		t.Fatalf("Chat-Id = %q, want %q", got, conversationID)
	}
	if got := headers.Get("Session-Id"); got != wantSession {
		t.Fatalf("Session-Id = %q, want %q", got, wantSession)
	}
	if got := headers.Get("x-auth-token"); got != "cloud-token-u1" {
		t.Fatalf("x-auth-token = %q", got)
	}
	if headers.Get("X-Language") != "zh-cn" || headers.Get("app-id") != "CodeAgent3.0" || headers.Get("is_confidential") != "false" {
		t.Fatalf("identity headers = %#v", t5HeaderMap(headers))
	}
	if headers.Get("maas_type") != "benefit" {
		t.Fatalf("maas_type = %q, want benefit", headers.Get("maas_type"))
	}
	if len(headers.Get("x-snap-traceid")) != 32 || len(headers.Get("x-ot-trace-id")) != 32 {
		t.Fatalf("trace headers = %q/%q", headers.Get("x-snap-traceid"), headers.Get("x-ot-trace-id"))
	}
	wantOT := t5SHA("codearts-ot-session:u1")
	if headers.Get("x-ot-session-id") != wantOT || headers.Get("user-session-id") != wantOT {
		t.Fatalf("ot session headers = %q/%q, want %q", headers.Get("x-ot-session-id"), headers.Get("user-session-id"), wantOT)
	}
	sum := sha256.Sum256(capture.Raw)
	if got := headers.Get("X-Sdk-Content-Sha256"); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("X-Sdk-Content-Sha256 = %q", got)
	}
	authorization := headers.Get("Authorization")
	lowerAuth := strings.ToLower(authorization)
	if !strings.HasPrefix(authorization, "SDK-HMAC-SHA256 ") || !strings.Contains(lowerAuth, "signedheaders=") {
		t.Fatalf("Authorization is not a Huawei signature: %q", authorization)
	}
	if !strings.Contains(lowerAuth, "x-auth-token") {
		t.Fatalf("identity headers were not signed: %q", authorization)
	}
	if strings.Contains(lowerAuth, "chat-id") || strings.Contains(lowerAuth, "session-id") {
		t.Fatalf("post-sign identity headers leaked into SignedHeaders: %q", authorization)
	}

	sessionKey := "sess-abc"
	stream, err = provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, sessionKey))
	if err != nil {
		t.Fatalf("OpenChat session: %v", err)
	}
	_ = stream.Close()
	captures = fake.snapshot()
	second := captures[len(captures)-1]
	wantChatID := t5SHA(sessionKey)
	if second.Body["chat_id"] != wantChatID || second.Body["prompt_cache_key"] != wantChatID {
		t.Fatalf("session chat id = %#v, want %q", second.Body["chat_id"], wantChatID)
	}
	if second.Header.Get("x-ot-session-id") != wantOT {
		t.Fatalf("ot session is not stable per account: %q vs %q", second.Header.Get("x-ot-session-id"), wantOT)
	}
	if second.Header.Get("x-ot-trace-id") == capture.Header.Get("x-ot-trace-id") {
		t.Fatal("x-ot-trace-id did not change between requests")
	}
	if second.Header.Get("x-snap-traceid") == capture.Header.Get("x-snap-traceid") {
		t.Fatal("x-snap-traceid did not change between requests")
	}
}

func TestChatDerivesConversationIDs(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model": "GLM-5.2",
		"messages": t5Messages(
			map[string]any{"role": "system", "content": "rules"},
			t5UserMessage("hello"),
		),
		"conversation_id": "not-valid",
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()
	body := fake.snapshot()[0].Body
	want := t5SHA("codearts:hello")
	if body["chat_id"] != want {
		t.Fatalf("first-user chat id = %#v, want %q", body["chat_id"], want)
	}

	stream, err = provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(map[string]any{"role": "system", "content": "rules"}),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat random: %v", err)
	}
	_ = stream.Close()
	randomID := fake.snapshot()[1].Body["chat_id"]
	text, _ := randomID.(string)
	if !validChatID(text) {
		t.Fatalf("random chat id = %#v, want 32 hex", randomID)
	}
}

func TestChatUnknownModelUsesDefaultOutputClamp(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":      "unknown-model",
		"messages":   t5Messages(t5UserMessage("hi")),
		"max_tokens": 999999,
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()
	if got := t5Text(fake.snapshot()[0].Body["max_tokens"]); got != "65536" {
		t.Fatalf("default clamp = %q, want 65536", got)
	}
}

func TestChatEmptyEventStreamSynthesizesV1Terminal(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("empty clean-EOF stream = %v, want v1 success", err)
	}
	frames := t5CollectFrames(t, stream)
	if len(frames) != 2 {
		t.Fatalf("empty stream frames = %d, want finish + DONE", len(frames))
	}
	if t5Finish(frames[0]) != "stop" {
		t.Fatalf("empty stream finish = %#v, want stop", t5Finish(frames[0]))
	}
	if !strings.Contains(string(frames[1]), "[DONE]") {
		t.Fatalf("empty stream terminal = %q, want [DONE]", frames[1])
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", accounts["u1"].activeConcurrent)
	}
}

func t5SHA(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:32]
}

func TestChatRequestFromModelAndMessagesFallback(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	message, _ := json.Marshal(t5UserMessage("hi"))
	stream, err := provider.OpenChat(context.Background(), providers.ChatRequest{
		Model:    "glm-5.2",
		Messages: []json.RawMessage{message},
	})
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()
	body := fake.snapshot()[0].Body
	if body["model"] != "GLM-5.2" {
		t.Fatalf("model = %#v", body["model"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
}

func TestChatStreamStandardEvents(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w,
			t5DataFrame(`{"id":"other","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`),
			t5DataFrame(`{"id":"other","choices":[{"index":0,"delta":{"content":"hi","reasoning_content":"think"},"finish_reason":null}]}`),
			t5DataFrame(`{"id":"other","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":null}]}`),
			t5DataFrame(`{"id":"other","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
			t5DataFrame(`{"id":"other","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`),
			"data: [DONE]\n\n",
		)
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	frames := t5CollectFrames(t, stream)
	if len(frames) < 5 {
		t.Fatalf("frames = %d, want at least 5", len(frames))
	}

	finishes := 0
	done := 0
	usageIndex := -1
	doneIndex := -1
	for index, frame := range frames {
		if strings.Contains(string(frame), "[DONE]") {
			done++
			doneIndex = index
			continue
		}
		decoded := t5DecodeFrame(t, frame)
		if decoded["id"] != "chatcmpl-codearts" {
			t.Fatalf("frame %d id = %#v", index, decoded["id"])
		}
		if finish := t5Finish(frame); finish != nil {
			if finish != "tool_calls" {
				t.Fatalf("finish = %#v, want tool_calls", finish)
			}
			finishes++
		}
		choices, _ := decoded["choices"].([]any)
		if len(choices) == 0 {
			if decoded["usage"] != nil && usageIndex < 0 {
				usageIndex = index
			}
		}
	}
	if finishes != 1 {
		t.Fatalf("finish chunks = %d, want exactly 1", finishes)
	}
	if done != 1 || doneIndex != len(frames)-1 {
		t.Fatalf("DONE frames = %d at %d, last index %d", done, doneIndex, len(frames)-1)
	}
	if usageIndex < 0 || usageIndex > doneIndex {
		t.Fatalf("usage frame index = %d, done = %d", usageIndex, doneIndex)
	}

	firstDelta := t5Delta(frames[0])
	if firstDelta["role"] != "assistant" {
		t.Fatalf("first delta = %#v", firstDelta)
	}
	secondDelta := t5Delta(frames[1])
	if secondDelta["content"] != "hi" || secondDelta["reasoning_content"] != "think" {
		t.Fatalf("second delta = %#v", secondDelta)
	}
	thirdDelta := t5Delta(frames[2])
	calls, _ := thirdDelta["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls delta = %#v", thirdDelta["tool_calls"])
	}
	account := accounts["u1"]
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent after DONE = %d, want 0", account.activeConcurrent)
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d", fake.callCount())
	}
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after DONE = %v, want io.EOF", err)
	}
}

func TestChatStreamSnapshotShapes(t *testing.T) {
	t.Run("text snapshots", func(t *testing.T) {
		newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			t5WriteSSEFrames(w,
				t5DataFrame(`{"text":"你","prompt_tokens":3,"completion_tokens":1}`),
				t5DataFrame(`{"text":"你好","prompt_tokens":3,"completion_tokens":2}`),
				t5DataFrame(`{"text":"[DONE]","error_code":"0"}`),
			)
		})
		provider, accounts := newT5Provider(t, "u1")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		frames := t5CollectFrames(t, stream)
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("text-snapshot DONE did not release the slot: %d", accounts["u1"].activeConcurrent)
		}
		var content strings.Builder
		finishes := 0
		for _, frame := range frames {
			if delta := t5Delta(frame); delta != nil {
				if text, ok := delta["content"].(string); ok {
					content.WriteString(text)
					if strings.Contains(text, "[DONE]") {
						t.Fatalf("DONE leaked as content: %q", text)
					}
				}
			}
			if t5Finish(frame) != nil {
				finishes++
			}
		}
		if content.String() != "你好" {
			t.Fatalf("content = %q, want 你好", content.String())
		}
		if finishes != 1 {
			t.Fatalf("finish chunks = %d, want 1", finishes)
		}
		if strings.Count(t5FrameStrings(frames), "[DONE]") != 1 {
			t.Fatalf("DONE count mismatch: %q", frames)
		}
	})

	t.Run("output snapshots", func(t *testing.T) {
		newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			t5WriteSSEFrames(w,
				t5DataFrame(`{"output":[{"type":"output_text","text":"he"}]}`),
				t5DataFrame(`{"output":[{"type":"output_text","text":"hello"}]}`),
				t5DataFrame(`{"output":[{"type":"output_text","text":"hello"}]}`),
				"data: [DONE]\n\n",
			)
		})
		provider, _ := newT5Provider(t, "u1")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		frames := t5CollectFrames(t, stream)
		var content strings.Builder
		for _, frame := range frames {
			if delta := t5Delta(frame); delta != nil {
				if text, ok := delta["content"].(string); ok {
					content.WriteString(text)
				}
			}
		}
		if content.String() != "hello" {
			t.Fatalf("content = %q, want hello", content.String())
		}
	})

	t.Run("top level delta", func(t *testing.T) {
		newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			t5WriteSSEFrames(w,
				t5DataFrame(`{"delta":{"reasoning_content":"r"}}`),
				t5DataFrame(`{"delta":{"content":"ok"}}`),
				"data: [DONE]\n\n",
			)
		})
		provider, _ := newT5Provider(t, "u1")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		frames := t5CollectFrames(t, stream)
		if len(frames) < 3 {
			t.Fatalf("frames = %d", len(frames))
		}
		if t5Delta(frames[0])["reasoning_content"] != "r" {
			t.Fatalf("reasoning delta = %#v", t5Delta(frames[0]))
		}
		if t5Delta(frames[1])["content"] != "ok" {
			t.Fatalf("content delta = %#v", t5Delta(frames[1]))
		}
		if t5Finish(frames[2]) != "stop" {
			t.Fatalf("finish = %#v, want stop", t5Finish(frames[2]))
		}
	})
}

func TestChatStreamCleanEOFBeforeDoneSynthesizesV1Success(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w, t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`))
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	first, err := stream.Next()
	if err != nil || t5Delta(first)["content"] != "partial" {
		t.Fatalf("first frame = %q, err %v", first, err)
	}
	finish, err := stream.Next()
	if err != nil {
		t.Fatalf("synthetic finish after clean EOF: %v", err)
	}
	if t5Finish(finish) != "stop" {
		t.Fatalf("synthetic finish = %#v, want stop", t5Finish(finish))
	}
	usageFrame, err := stream.Next()
	if err != nil {
		t.Fatalf("synthetic usage after clean EOF: %v", err)
	}
	usage, _ := t5DecodeFrame(t, usageFrame)["usage"].(map[string]any)
	if t5Text(usage["total_tokens"]) != "3" {
		t.Fatalf("synthetic usage = %#v", usage)
	}
	done, err := stream.Next()
	if err != nil {
		t.Fatalf("synthetic DONE after clean EOF: %v", err)
	}
	if !strings.Contains(string(done), "[DONE]") {
		t.Fatalf("synthetic terminal = %q, want [DONE]", done)
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", accounts["u1"].activeConcurrent)
	}
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after synthesized terminal = %v", err)
	}
}

func TestChatStreamIdleTimeoutCancelsAndReleases(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w, t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"first"},"finish_reason":null}]}`))
		<-r.Context().Done()
	})
	provider, accounts := newT5Provider(t, "u1")
	provider.streamIdleTimeout = 75 * time.Millisecond
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	first, err := stream.Next()
	if err != nil || t5Delta(first)["content"] != "first" {
		t.Fatalf("first frame = %q, err %v", first, err)
	}
	started := time.Now()
	_, err = stream.Next()
	elapsed := time.Since(started)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindUpstream ||
		apiErr.HTTPStatus() != http.StatusBadGateway {
		t.Fatalf("idle timeout = %v, want upstream 502", err)
	}
	if !strings.Contains(apiErr.SafeMessage(), "idle timeout") {
		t.Fatalf("idle timeout message = %q", apiErr.SafeMessage())
	}
	if elapsed > time.Second {
		t.Fatalf("idle timeout took %v, want per-read bound", elapsed)
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("idle timeout leaked a slot: %d", accounts["u1"].activeConcurrent)
	}
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after idle timeout = %v, want io.EOF", err)
	}
}

func TestChatStreamPostDoneConcurrentClose(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w,
			t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}`),
			"data: [DONE]\n\n",
		)
		<-r.Context().Done()
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for index := 0; index < 200; index++ {
			_, _ = stream.Next()
		}
	}()
	go func() {
		defer wg.Done()
		for index := 0; index < 200; index++ {
			_ = stream.Close()
		}
	}()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("post-DONE Next/Close did not finish promptly")
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("post-DONE close leaked a slot: %d", accounts["u1"].activeConcurrent)
	}
}

func TestChatStreamReadErrorAfterChunkIsUpstreamError(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Declare more bytes than are written so the client body read fails
		// with an unexpected EOF rather than a clean EOF after the frame.
		w.Header().Set("Content-Length", "100000")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"first"},"finish_reason":null}]}`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	first, err := stream.Next()
	if err != nil || t5Delta(first)["content"] != "first" {
		t.Fatalf("first frame = %q, err %v", first, err)
	}
	_, err = stream.Next()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindUpstream || apiErr.HTTPStatus() != http.StatusBadGateway {
		t.Fatalf("read error = %v, want upstream 502 (not clean EOF)", err)
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", accounts["u1"].activeConcurrent)
	}
}

func TestChatStreamEmbeddedParameterErrorIsRedactedBadRequest(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w, t5DataFrame(`{"error_code":"invalid_param","error_msg":"The request param is invalid token cloud-token-u1 refresh-token-u1"}`))
	})
	provider, accounts := newT5Provider(t, "u1")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindBadRequest || apiErr.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("error = %v, want bad request", err)
	}
	if strings.Contains(apiErr.SafeMessage(), "cloud-token-u1") || strings.Contains(apiErr.SafeMessage(), "refresh-token-u1") {
		t.Fatalf("secret leaked in safe message: %q", apiErr.SafeMessage())
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d, want no failover", fake.callCount())
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", accounts["u1"].activeConcurrent)
	}
}

func TestChatEmbeddedNestedErrorMapping(t *testing.T) {
	cases := []struct {
		name    string
		frame   string
		kind    ErrorKind
		status  int
		errType string
	}{
		{
			name:    "nested auth code",
			frame:   `{"error":{"code":401,"message":"expired"}}`,
			kind:    KindAuth,
			status:  http.StatusBadGateway,
			errType: "invalid_request_error",
		},
		{
			name:    "nested forbidden code",
			frame:   `{"error":{"code":403,"message":"forbidden"}}`,
			kind:    KindAuth,
			status:  http.StatusBadGateway,
			errType: "invalid_request_error",
		},
		{
			name:    "nested rate code",
			frame:   `{"error":{"code":429,"message":"slow down"}}`,
			kind:    KindRateLimited,
			status:  http.StatusTooManyRequests,
			errType: "rate_limit_error",
		},
		{
			name:    "nested auth type",
			frame:   `{"error":{"type":"authentication_error","message":"bad key"}}`,
			kind:    KindAuth,
			status:  http.StatusBadGateway,
			errType: "invalid_request_error",
		},
		{
			name:    "nested rate type",
			frame:   `{"error":{"type":"rate_limit_error","message":"slow down"}}`,
			kind:    KindRateLimited,
			status:  http.StatusTooManyRequests,
			errType: "rate_limit_error",
		},
		{
			name:    "nested credit code",
			frame:   `{"error":{"code":"credit_exhausted","message":"no balance"}}`,
			kind:    KindCreditExhausted,
			status:  http.StatusTooManyRequests,
			errType: "rate_limit_error",
		},
		{
			name:    "nested concurrency code",
			frame:   `{"error":{"code":"concurrent_session_limit","message":"busy"}}`,
			kind:    KindConcurrency,
			status:  http.StatusTooManyRequests,
			errType: "rate_limit_error",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiErr := embeddedChatError([]byte(tc.frame), testAuth("u1"))
			if apiErr == nil {
				t.Fatalf("embeddedChatError(%s) = nil", tc.frame)
			}
			if apiErr.Kind != tc.kind || apiErr.HTTPStatus() != tc.status || apiErr.ErrorType() != tc.errType {
				t.Fatalf("mapping = kind %v status %d type %q, want kind %v status %d type %q",
					apiErr.Kind, apiErr.HTTPStatus(), apiErr.ErrorType(), tc.kind, tc.status, tc.errType)
			}
		})
	}

	for _, benign := range []string{
		`{"message":"just a note"}`,
		`{"error_msg":"informational"}`,
		`{"message":"note","choices":[{"index":0,"delta":{"content":"ok"}}]}`,
	} {
		if apiErr := embeddedChatError([]byte(benign), testAuth("u1")); apiErr != nil {
			t.Fatalf("benign payload %s mapped to %v", benign, apiErr)
		}
	}
}

func TestChatStreamContextCancelClosesAndReleases(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w, t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"first"},"finish_reason":null}]}`))
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	provider, accounts := newT5Provider(t, "u1")
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := provider.OpenChat(ctx, t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	if _, err := stream.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	cancel()
	deadline := time.After(2 * time.Second)
	done := make(chan error, 1)
	go func() {
		_, nextErr := stream.Next()
		done <- nextErr
	}()
	select {
	case nextErr := <-done:
		if !errors.Is(nextErr, context.Canceled) {
			t.Fatalf("Next after cancel = %v, want context.Canceled", nextErr)
		}
	case <-deadline:
		t.Fatal("Next did not observe context cancellation")
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", accounts["u1"].activeConcurrent)
	}
	_ = stream.Close()
	_ = stream.Close()
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent after repeated Close = %d", accounts["u1"].activeConcurrent)
	}
}

func TestChatStreamCloseIsIdempotentAndReleasesOnce(t *testing.T) {
	newT5Fake(t, nil)
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	account := accounts["u1"]
	if account.activeConcurrent != 1 {
		t.Fatalf("activeConcurrent = %d, want 1", account.activeConcurrent)
	}
	for i := 0; i < 3; i++ {
		if err := stream.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
	}
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", account.activeConcurrent)
	}

	second, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("second OpenChat: %v", err)
	}
	if account.activeConcurrent != 1 {
		t.Fatalf("slot was not released for the second request: %d", account.activeConcurrent)
	}
	_ = second.Close()
	if account.activeConcurrent != 0 {
		t.Fatalf("second Close left activeConcurrent = %d", account.activeConcurrent)
	}
}

func TestChatAuthStateUpdatedBeforeSlotRelease(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error_msg":"bad token"}`)
	})
	provider, accounts := newT5Provider(t, "u1")
	account := accounts["u1"]
	activeDuringStateWrite := -1
	provider.pool.stateWriteHook = func() {
		account.mu.Lock()
		activeDuringStateWrite = account.activeConcurrent
		account.mu.Unlock()
	}
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindAuth {
		t.Fatalf("error = %v, want auth", err)
	}
	if activeDuringStateWrite != 1 {
		t.Fatalf("state write saw activeConcurrent=%d, want 1 (NoteError must precede Release)", activeDuringStateWrite)
	}
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent after failure = %d, want 0", account.activeConcurrent)
	}
	provider.pool.stateWriteHook = nil
}

func TestChatSoftStateUpdatedBeforeSlotRelease(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error_msg":"slow down"}`)
	})
	provider, accounts := newT5Provider(t, "u1")
	account := accounts["u1"]
	activeDuringStateWrite := -1
	provider.pool.stateWriteHook = func() {
		account.mu.Lock()
		activeDuringStateWrite = account.activeConcurrent
		account.mu.Unlock()
	}
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindRateLimited {
		t.Fatalf("error = %v, want rate limited", err)
	}
	if activeDuringStateWrite != 1 {
		t.Fatalf("state write saw activeConcurrent=%d, want 1 (NoteError must precede Release)", activeDuringStateWrite)
	}
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent after failure = %d, want 0", account.activeConcurrent)
	}
	provider.pool.stateWriteHook = nil
}

func TestChatConcurrencyRetryThenSuccess(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		if call == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error_msg":"并发会话数已达上限(3个)，请关闭部分会话后重试。"}`)
			return
		}
		t5WriteSuccess(w)
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, "retry"))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	frames := t5CollectFrames(t, stream)
	if len(frames) == 0 {
		t.Fatal("no frames")
	}
	if fake.callCount() != 2 {
		t.Fatalf("calls = %d, want retry once", fake.callCount())
	}
	captures := fake.snapshot()
	if captures[0].Body["chat_id"] != captures[1].Body["chat_id"] {
		t.Fatalf("retry used a different chat_id: %#v/%#v", captures[0].Body["chat_id"], captures[1].Body["chat_id"])
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d", accounts["u1"].activeConcurrent)
	}
}

func TestChatConcurrencyRetryExhaustsThenFailsOver(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		if r.Header.Get("x-auth-token") == "cloud-token-u1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error_msg":"concurrent session limit reached"}`)
			return
		}
		t5WriteSuccess(w)
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if fake.callCount() != 4 {
		t.Fatalf("calls = %d, want 3 on u1 + 1 on u2", fake.callCount())
	}
	if accounts["u1"].State.CoolUntil == 0 {
		t.Fatal("u1 was not cooled after concurrency exhaustion")
	}
	if accounts["u2"].State.CoolUntil != 0 {
		t.Fatalf("u2 cooled unexpectedly: %+v", accounts["u2"].State)
	}
}

func TestChatAuthErrorUsesRotatedTokenForRedaction(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		if r.URL.Path == "/v1/oauth2/tokens" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(tokenTestPayload("u1", "refresh-new-u1", time.Now().Add(time.Hour)))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error_msg":"bad token ST-new-u1 refresh-new-u1"}`)
	})
	provider, accounts := newT5Provider(t, "u1")
	account := accounts["u1"]
	makeT5AuthExpiring(t, account)

	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindAuth {
		t.Fatalf("error = %v, want auth", err)
	}
	for _, leaked := range []string{"ST-new-u1", "refresh-new-u1"} {
		if strings.Contains(apiErr.SafeMessage(), leaked) {
			t.Fatalf("rotated secret %q leaked in safe message: %q", leaked, apiErr.SafeMessage())
		}
		if strings.Contains(account.State.LastError, leaked) || strings.Contains(account.State.Reason, leaked) {
			t.Fatalf("rotated secret %q leaked into state: %+v", leaked, account.State)
		}
	}
	var chatCapture *t5Capture
	for _, capture := range fake.snapshot() {
		if capture.Path == chatCompletionsPath {
			copied := capture
			chatCapture = &copied
		}
	}
	if chatCapture == nil {
		t.Fatal("chat request was not sent")
	}
	if got := chatCapture.Header.Get("x-auth-token"); got != "ST-new-u1" {
		t.Fatalf("chat used stale token %q, want ST-new-u1", got)
	}
}

func makeT5AuthExpiring(t *testing.T, account *Account) {
	t.Helper()
	key, err := NewDPoPKey()
	if err != nil {
		t.Fatalf("NewDPoPKey: %v", err)
	}
	account.mu.Lock()
	account.Auth.DPopPrivateKey = key
	account.Auth.ClientID = oauthClientID()
	account.Auth.Expiration = time.Now().Add(time.Minute)
	account.mu.Unlock()
}

func TestChatStreamErrorUsesRotatedTokenForRedaction(t *testing.T) {
	newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		if r.URL.Path == "/v1/oauth2/tokens" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(tokenTestPayload("u1", "refresh-new-u1", time.Now().Add(time.Hour)))
			return
		}
		t5WriteSSEFrames(w, t5DataFrame(`{"error_code":500,"error_msg":"boom ST-new-u1 refresh-new-u1"}`))
	})
	provider, accounts := newT5Provider(t, "u1")
	account := accounts["u1"]
	makeT5AuthExpiring(t, account)

	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindUpstream {
		t.Fatalf("error = %v, want upstream", err)
	}
	for _, leaked := range []string{"ST-new-u1", "refresh-new-u1"} {
		if strings.Contains(apiErr.SafeMessage(), leaked) {
			t.Fatalf("rotated secret %q leaked in safe message: %q", leaked, apiErr.SafeMessage())
		}
		if strings.Contains(account.State.LastError, leaked) || strings.Contains(account.State.Reason, leaked) {
			t.Fatalf("rotated secret %q leaked into state: %+v", leaked, account.State)
		}
	}
	if account.activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d, want 0", account.activeConcurrent)
	}
}

func TestChatConcurrencyAllAccountsFail(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error_msg":"并发会话数已达上限(3个)"}`)
	})
	provider, accounts := newT5Provider(t, "u1")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusTooManyRequests || apiErr.ErrorType() != "rate_limit_error" {
		t.Fatalf("error = %v, want 429 rate_limit_error", err)
	}
	if fake.callCount() != 3 {
		t.Fatalf("calls = %d, want v1's three concurrency attempts", fake.callCount())
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("activeConcurrent = %d", accounts["u1"].activeConcurrent)
	}
}

func TestChatCreditFailoverMarksAccountAndSucceeds(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		if r.Header.Get("x-auth-token") == "cloud-token-u1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"您的积分已耗尽，请关注活动积分领取活动或者升级套餐。","type":"invalid_request_error","code":400}`)
			return
		}
		t5WriteSuccess(w)
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if fake.callCount() != 2 {
		t.Fatalf("calls = %d, want failover", fake.callCount())
	}
	if accounts["u1"].State.CoolUntil <= float64(time.Now().Unix()) {
		t.Fatalf("credit-exhausted account was not cooled: %+v", accounts["u1"].State)
	}
	if accounts["u1"].State.CreditExhaustedStreak != 1 {
		t.Fatalf("credit streak = %d, want 1", accounts["u1"].State.CreditExhaustedStreak)
	}
	if accounts["u2"].CreditExhausted() || accounts["u2"].State.CoolUntil > float64(time.Now().Unix()) {
		t.Fatalf("healthy account was cooled or parked: %+v", accounts["u2"].State)
	}
	if accounts["u2"].activeConcurrent != 0 || accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("slot leak after credit failover: u1=%d u2=%d", accounts["u1"].activeConcurrent, accounts["u2"].activeConcurrent)
	}
}

func TestChatAllCreditsExhaustedReturnsReadable400(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"insufficient credit","type":"invalid_request_error","code":400}`)
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want 429", err)
	}
	const want = "所有可用的 CodeArts 账号积分已耗尽，请领取积分或升级套餐。"
	if apiErr.SafeMessage() != want {
		t.Fatalf("message = %q, want %q", apiErr.SafeMessage(), want)
	}
	if apiErr.RetryAfter <= 0 || apiErr.ResetAt.IsZero() {
		t.Fatalf("retry metadata = %v/%v, want positive", apiErr.RetryAfter, apiErr.ResetAt)
	}
	if fake.callCount() != 2 {
		t.Fatalf("calls = %d", fake.callCount())
	}
	for uid, account := range accounts {
		if account.State.CoolUntil <= float64(time.Now().Unix()) {
			t.Fatalf("%s was not cooled after credit exhaustion", uid)
		}
		if account.State.CreditExhaustedStreak != 1 {
			t.Fatalf("%s credit streak = %d, want 1", uid, account.State.CreditExhaustedStreak)
		}
		if account.activeConcurrent != 0 {
			t.Fatalf("%s slot leak: %d", uid, account.activeConcurrent)
		}
	}
}

func TestChatAuthTerminalDisablesAndFailsOver(t *testing.T) {
	t.Run("failover to healthy account", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			if r.Header.Get("x-auth-token") == "cloud-token-u1" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error_msg":"bad token cloud-token-u1 refresh-token-u1"}`)
				return
			}
			t5WriteSuccess(w)
		})
		provider, accounts := newT5Provider(t, "u1", "u2")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		_ = t5CollectFrames(t, stream)
		if fake.callCount() != 2 {
			t.Fatalf("calls = %d", fake.callCount())
		}
		if !accounts["u1"].State.Disabled {
			t.Fatal("401 account was not disabled")
		}
		if strings.Contains(accounts["u1"].State.LastError, "cloud-token-u1") || strings.Contains(accounts["u1"].State.LastError, "refresh-token-u1") {
			t.Fatalf("secret leaked into state: %q", accounts["u1"].State.LastError)
		}
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("u1 slot leak: %d", accounts["u1"].activeConcurrent)
		}
	})

	t.Run("only account returns v1 auth status", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error_msg":"forbidden"}`)
		})
		provider, accounts := newT5Provider(t, "u1")
		_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Kind != KindAuth {
			t.Fatalf("error = %v, want auth", err)
		}
		if apiErr.HTTPStatus() != http.StatusBadGateway {
			t.Fatalf("client status = %d, want v1 502", apiErr.HTTPStatus())
		}
		if fake.callCount() != 1 {
			t.Fatalf("calls = %d", fake.callCount())
		}
		if !accounts["u1"].State.Disabled {
			t.Fatal("403 account was not disabled")
		}
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("slot leak: %d", accounts["u1"].activeConcurrent)
		}
	})
}

func TestChatSoftFailuresFailOver(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantCalls    int
		wantCooled   bool
		wantErrCount int
	}{
		{name: "429", status: http.StatusTooManyRequests, body: `{"error_msg":"slow down"}`, wantCalls: 2, wantCooled: true},
		// v2.4.5: an upstream 5xx is retried once without cooling or striking
		// the account; the status is passed through.
		{name: "500", status: http.StatusInternalServerError, body: `{"error_msg":"boom"}`, wantCalls: 2, wantErrCount: 0},
		// 503 is egress-marked (sendChatAttempt marks 502/503/504), so it must
		// rotate without a strike under the connection-layer policy.
		{name: "503", status: http.StatusServiceUnavailable, body: `{"error_msg":"unavailable"}`, wantCalls: 2, wantErrCount: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
				if r.Header.Get("x-auth-token") == "cloud-token-u1" {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				t5WriteSuccess(w)
			})
			provider, accounts := newT5Provider(t, "u1", "u2")
			stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.2",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			if err != nil {
				t.Fatalf("OpenChat: %v", err)
			}
			_ = t5CollectFrames(t, stream)
			if fake.callCount() != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", fake.callCount(), tc.wantCalls)
			}
			if tc.wantCooled && accounts["u1"].State.CoolUntil == 0 {
				t.Fatalf("u1 was not cooled: %+v", accounts["u1"].State)
			}
			if tc.wantErrCount > 0 && accounts["u1"].State.ErrCount != tc.wantErrCount {
				t.Fatalf("u1 err_count = %d, want %d: %+v",
					accounts["u1"].State.ErrCount, tc.wantErrCount, accounts["u1"].State)
			}
			if accounts["u1"].activeConcurrent != 0 || accounts["u2"].activeConcurrent != 0 {
				t.Fatalf("slot leak: u1=%d u2=%d", accounts["u1"].activeConcurrent, accounts["u2"].activeConcurrent)
			}
		})
	}
}

func TestChatNetworkFailureFailsOver(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSuccess(w)
	})
	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadURL := "http://" + deadListener.Addr().String()
	_ = deadListener.Close()

	provider, accounts := newT5Provider(t, "u1", "u2")
	if _, err := provider.store.Merge(map[string]any{"proxy_slots": []any{
		map[string]any{"id": "dead", "url": deadURL, "enabled": true},
	}}); err != nil {
		t.Fatalf("persist proxy slot: %v", err)
	}
	if err := provider.Pool().SetProxySlot("u1", "dead"); err != nil {
		t.Fatalf("SetProxySlot: %v", err)
	}
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if fake.callCount() != 1 {
		t.Fatalf("healthy account call count = %d, want 1", fake.callCount())
	}
	// Connection-refused is a connection-layer failure: rotate with only a
	// LastError note, no cooldown and no strike (upstream parity design §8.4).
	if accounts["u1"].State.CoolUntil != 0 {
		t.Fatalf("network failure cooled u1: %+v", accounts["u1"].State)
	}
	if accounts["u1"].State.ErrCount != 0 {
		t.Fatalf("network failure struck u1: %+v", accounts["u1"].State)
	}
	if accounts["u1"].State.LastError == "" {
		t.Fatalf("network failure left no last_error: %+v", accounts["u1"].State)
	}
	if accounts["u2"].activeConcurrent != 0 {
		t.Fatalf("u2 slot leak: %d", accounts["u2"].activeConcurrent)
	}
}

func TestChatValidation400DoesNotFailover(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error_msg":"The request param is invalid, Please check it"}`)
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("error = %v, want 400", err)
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d, want no failover", fake.callCount())
	}
	if accounts["u1"].State.CoolUntil != 0 {
		t.Fatalf("validation error cooled u1: %+v", accounts["u1"].State)
	}
	if accounts["u1"].activeConcurrent != 0 {
		t.Fatalf("slot leak: %d", accounts["u1"].activeConcurrent)
	}
}

func TestChatUsesAccountProxy(t *testing.T) {
	t.Setenv("WB_CODEARTS_SNAP_HOST", "http://snap.unit.test")
	var mu sync.Mutex
	paths := make([]string, 0, 1)
	hosts := make([]string, 0, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		hosts = append(hosts, r.Host)
		mu.Unlock()
		t5WriteSuccess(w)
	}))
	t.Cleanup(proxy.Close)

	provider, _ := newT5Provider(t, "u1")
	if _, err := provider.store.Merge(map[string]any{"proxy_slots": []any{
		map[string]any{"id": "proxy-1", "url": proxy.URL, "enabled": true},
	}}); err != nil {
		t.Fatalf("persist proxy slot: %v", err)
	}
	if err := provider.Pool().SetProxySlot("u1", "proxy-1"); err != nil {
		t.Fatalf("SetProxySlot: %v", err)
	}
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != chatCompletionsPath {
		t.Fatalf("proxy paths = %#v", paths)
	}
	if len(hosts) != 1 || hosts[0] != "snap.unit.test" {
		t.Fatalf("proxy hosts = %#v", hosts)
	}
}

func TestChatAllKnownZeroCreditsReturnsReadable400(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, accounts := newT5Provider(t, "u1", "u2")
	for _, account := range accounts {
		if err := account.MarkCreditExhausted(); err != nil {
			t.Fatalf("MarkCreditExhausted: %v", err)
		}
	}
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != KindCreditExhausted || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want readable credit-exhausted 429", err)
	}
	if apiErr.SafeMessage() != allCreditsExhaustedMessage {
		t.Fatalf("message = %q, want %q", apiErr.SafeMessage(), allCreditsExhaustedMessage)
	}
	if apiErr.RetryAfter <= 0 || apiErr.ResetAt.IsZero() {
		t.Fatalf("retry metadata = %v/%v, want positive", apiErr.RetryAfter, apiErr.ResetAt)
	}
	if fake.callCount() != 0 {
		t.Fatalf("upstream calls = %d, want 0", fake.callCount())
	}
	for uid, account := range accounts {
		if account.activeConcurrent != 0 {
			t.Fatalf("%s slot leak: %d", uid, account.activeConcurrent)
		}
	}
}

func TestChatNoAccountUnavailableMapsV1BadGateway(t *testing.T) {
	newT5Fake(t, nil)
	provider, _ := newT5Provider(t)
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadGateway {
		t.Fatalf("error = %v, want v1 502", err)
	}
	if !strings.Contains(apiErr.SafeMessage(), "没有可用的 CodeArts 账号") {
		t.Fatalf("message = %q", apiErr.SafeMessage())
	}
}

func TestCodeArtsToolSchemaHardensKeywordTypes(t *testing.T) {
	schema := deepNormalizeChatSchema(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"n": map[string]any{"type": "integer", "minimum": "1"},
			"b": map[string]any{"type": "array", "uniqueItems": "true"},
			"outer": map[string]any{"type": "object", "properties": map[string]any{
				"n": map[string]any{"type": "integer", "minimum": "0"},
			}},
		},
	})
	props := schema["properties"].(map[string]any)
	if props["n"].(map[string]any)["minimum"] != int64(1) {
		t.Fatalf("minimum = %#v", props["n"])
	}
	if props["b"].(map[string]any)["uniqueItems"] != true {
		t.Fatalf("uniqueItems = %#v", props["b"])
	}
	nested := props["outer"].(map[string]any)["properties"].(map[string]any)["n"].(map[string]any)
	if nested["minimum"] != int64(0) {
		t.Fatalf("nested minimum = %#v", nested)
	}
}

// Clients that send no conversation header must still keep one conversation on
// one account; upstream prefix caching is account-scoped.
func TestChatPrefixSessionAffinityWithoutHeader(t *testing.T) {
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "a-affinity", "b-affinity")
	payload := map[string]any{
		"model":    "glm-5.2",
		"messages": t5Messages(t5UserMessage("first")),
	}
	for i := 0; i < 2; i++ {
		stream, err := provider.OpenChat(context.Background(), t5Request(t, payload, ""))
		if err != nil {
			t.Fatalf("OpenChat %d: %v", i, err)
		}
		_ = t5CollectFrames(t, stream)
		_ = stream.Close()
	}
	captures := fake.snapshot()
	if len(captures) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(captures))
	}
	access := func(header string) string {
		_, rest, ok := strings.Cut(header, "Access=")
		if !ok {
			return ""
		}
		value, _, _ := strings.Cut(rest, ",")
		return value
	}
	firstAccount, secondAccount := access(captures[0].Header.Get("Authorization")), access(captures[1].Header.Get("Authorization"))
	if firstAccount == "" || firstAccount != secondAccount {
		t.Fatalf("conversation rotated accounts: %q vs %q", firstAccount, secondAccount)
	}
	firstChat, secondChat := captures[0].Body["chat_id"], captures[1].Body["chat_id"]
	if firstChat == nil || firstChat != secondChat {
		t.Fatalf("chat_id not stable: %#v vs %#v", firstChat, secondChat)
	}
}

func TestChatReasoningEffortMapDisabled(t *testing.T) {
	values := map[string]any{
		"model": "GLM-5.2", "messages": t5Messages(t5UserMessage("hi")),
		"reasoning_effort": "auto",
	}
	// Default: invalid effort is rejected before any upstream call.
	_, _, err := t5OpenBody(t, values)
	if err == nil {
		t.Fatal("invalid effort accepted by default")
	}

	// With the mapping off, the value passes through and reaches upstream.
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	if _, err := provider.store.Merge(map[string]any{"reasoning_effort_map": false}); err != nil {
		t.Fatal(err)
	}
	stream, err := provider.OpenChat(context.Background(), t5Request(t, values, ""))
	if err != nil {
		t.Fatalf("OpenChat with map off: %v", err)
	}
	_ = stream.Close()
	captures := fake.snapshot()
	if len(captures) == 0 {
		t.Fatal("no upstream call")
	}
	if got, _ := captures[0].Body["reasoning_effort"].(string); got != "auto" {
		t.Fatalf("reasoning_effort = %q, want auto", got)
	}
}

func TestIntlChatUsesStationHostAndSecurityToken(t *testing.T) {
	t.Setenv("WB_CODEARTS_CLIENT_IP", "10.0.1.145")
	p, err := NewWithStation(newTestStore(t), International)
	if err != nil {
		t.Fatal(err)
	}
	account := &Account{Auth: testAuth("u1")}
	account.Auth.CloudDragonToken = ""
	account.Auth.SecurityToken = "sts"
	req, err := p.newChatRequest(context.Background(), account, "GLM-5.2", "chat", []byte(`{"model":"GLM-5.2","messages":[]}`), []any{
		map[string]any{"role": "user", "content": "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Host != "snap-access.ap-southeast-1.myhuaweicloud.com" {
		t.Fatalf("host = %s", req.URL.Host)
	}
	if req.Header.Get("x-language") != "en-us" {
		t.Fatalf("language = %q", req.Header.Get("x-language"))
	}
	if req.Header.Get("x-auth-token") != "" {
		t.Fatalf("x-auth-token = %q, want empty", req.Header.Get("x-auth-token"))
	}
	if req.Header.Get("X-Security-Token") != "sts" {
		t.Fatalf("security token = %q", req.Header.Get("X-Security-Token"))
	}
	if req.Header.Get("User-Agent") != defaultIDEUserAgent ||
		req.Header.Get("Accept") != "*/*" ||
		req.Header.Get("Accept-Encoding") != "gzip, deflate, br, zstd" ||
		req.Header.Get("Connection") != "keep-alive" {
		t.Fatalf("transport fingerprint = %#v", req.Header)
	}
	if req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", req.Header.Get("Content-Type"))
	}
	for _, key := range []string{"X-Encrypt-Capable", "x-session-affinity", "x-message-id", "app-id", "is_confidential", "Chat-Id", "Session-Id", "X-Sdk-Content-Sha256"} {
		if got := req.Header.Get(key); got != "" {
			t.Fatalf("%s = %q, want absent", key, got)
		}
	}
	if req.Header.Get("model-id") != "GLM-5.2" || req.Header.Get("model-name") != "GLM-5.2" {
		t.Fatalf("model metadata = %q/%q", req.Header.Get("model-id"), req.Header.Get("model-name"))
	}
	if req.Header.Get("user-session-id") != req.Header.Get("x-ot-session-id") ||
		!strings.HasPrefix(req.Header.Get("user-session-id"), "ses_") {
		t.Fatalf("session headers = %#v", req.Header)
	}
	if !strings.HasPrefix(req.Header.Get("user-msg-id"), "msg_") {
		t.Fatalf("user-msg-id = %q", req.Header.Get("user-msg-id"))
	}
	if req.Header.Get("x-snap-traceid") != req.Header.Get("x-ot-trace-id")+"_"+req.Header.Get("x-ot-span-id") {
		t.Fatalf("trace headers = %#v", req.Header)
	}
	authorization := req.Header.Get("Authorization")
	if !strings.Contains(authorization, "SignedHeaders=client-ip;created-time;host;ide-name;ide-version;model-id;model-name;plugin-name;plugin-version;user-msg-id;user-session-id;x-language;x-ot-client-type;x-ot-client-version;x-ot-function;x-ot-parent-session-id;x-ot-session-id;x-ot-span-id;x-ot-trace-id;x-sdk-date;x-security-token;x-snap-traceid") {
		t.Fatalf("SignedHeaders = %q", authorization)
	}
}

func TestIntlChatStripsGatewayBodyFields(t *testing.T) {
	fake := &t5Fake{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	intl := International
	intl.SnapHost = server.URL
	store := newTestStore(t)
	if _, err := SaveConfigForStation(store, intl, map[string]any{
		"enabled": true, "stream_timeout_seconds": 600, "models_ttl_seconds": 3600,
	}); err != nil {
		t.Fatal(err)
	}
	provider, err := NewWithStation(store, intl)
	if err != nil {
		t.Fatal(err)
	}
	auth := testAuth("u1")
	auth.CloudDragonToken = ""
	auth.SecurityToken = "sts"
	auth.Station = "international"
	account, err := provider.Pool().Add(auth)
	if err != nil {
		t.Fatal(err)
	}
	setAccountCatalog(t, account, []Model{{"id": "GLM-5.2", "max_tokens": int64(8192)}}, time.Now())

	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":           "GLM-5.2",
		"messages":        t5Messages(t5UserMessage("hi")),
		"conversation_id": "0123456789abcdef0123456789abcdef",
	}, "intl-body"))
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Close()
	captures := fake.snapshot()
	if len(captures) != 1 {
		t.Fatalf("calls = %d", len(captures))
	}
	body := captures[0].Body
	if _, ok := body["chat_id"]; ok {
		t.Fatalf("chat_id leaked into intl body: %#v", body)
	}
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("prompt_cache_key leaked into intl body: %#v", body)
	}
	if body["user_prompt"] != "hi" {
		t.Fatalf("user_prompt = %#v, want hi", body["user_prompt"])
	}
}

func TestIntlChatHasNoBenefitHeader(t *testing.T) {
	p, err := NewWithStation(newTestStore(t), International)
	if err != nil {
		t.Fatal(err)
	}
	account := &Account{Auth: testAuth("u1")}
	account.Auth.CloudDragonToken = ""
	account.Auth.SecurityToken = "ST"
	account.SetModelBenefit(map[string]bool{"GLM-5.2": true})
	req, err := p.newChatRequest(context.Background(), account, "GLM-5.2", "chat", []byte(`{"model":"GLM-5.2","messages":[]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("maas_type"); got != "" {
		t.Fatalf("maas_type = %q, want empty", got)
	}
}

// The international work must not change the mainland wire shape. This test
// pins the legacy body and the WB_CODEARTS_OT_SESSION opt-out.
func TestMainlandChatKeepsLegacyBodyAndOTSwitch(t *testing.T) {
	t.Setenv("WB_CODEARTS_OT_SESSION", "0")
	fake, _ := newT5Fake(t, nil)
	provider, _ := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":       "GLM-5.2",
		"messages":    t5Messages(t5UserMessage("hi")),
		"user_prompt": "client-supplied",
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = stream.Close()
	captures := fake.snapshot()
	if len(captures) != 1 {
		t.Fatalf("calls = %d", len(captures))
	}
	body := captures[0].Body
	if _, ok := body["user_prompt"]; ok {
		t.Fatalf("mainland body gained user_prompt: %#v", body)
	}
	headers := captures[0].Header
	if headers.Get("Chat-Id") == "" || headers.Get("Session-Id") == "" {
		t.Fatalf("legacy identity headers missing: %#v", headers)
	}
	for _, name := range []string{"x-ot-session-id", "user-session-id", "x-ot-trace-id"} {
		if got := headers.Get(name); got != "" {
			t.Fatalf("%s = %q, want empty when WB_CODEARTS_OT_SESSION=0", name, got)
		}
	}
}

func TestChatEgressErrorsDoNotCool(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprintf("http %d", status), func(t *testing.T) {
			fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
				if r.Header.Get("x-auth-token") == "cloud-token-u1" {
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"error_msg":"connection layer failure"}`)
					return
				}
				t5WriteSuccess(w)
			})
			provider, accounts := newT5Provider(t, "u1", "u2")
			stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.2",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			if err != nil {
				t.Fatalf("OpenChat: %v", err)
			}
			_ = t5CollectFrames(t, stream)
			if fake.callCount() != 2 {
				t.Fatalf("calls = %d, want 2 (failover to u2)", fake.callCount())
			}
			u1 := accounts["u1"]
			if u1.State.CoolUntil != 0 {
				t.Fatalf("egress set cool_until = %v, want 0", u1.State.CoolUntil)
			}
			if u1.State.ErrCount != 0 {
				t.Fatalf("egress set err_count = %d, want 0", u1.State.ErrCount)
			}
			if u1.State.Disabled {
				t.Fatal("egress disabled the account")
			}
			if u1.State.LastError == "" {
				t.Fatal("egress did not record last_error")
			}
			if u1.activeConcurrent != 0 || accounts["u2"].activeConcurrent != 0 {
				t.Fatalf("slot leak: u1=%d u2=%d", u1.activeConcurrent, accounts["u2"].activeConcurrent)
			}
		})
	}
}

func TestChatCooldownConfigPaths(t *testing.T) {
	t.Run("default credit cooldown is exponential and recoverable", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			if r.Header.Get("x-auth-token") == "cloud-token-u1" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error_msg":"积分已耗尽"}`)
				return
			}
			t5WriteSuccess(w)
		})
		provider, accounts := newT5Provider(t, "u1", "u2")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v (u2 should serve after u1 cools)", err)
		}
		_ = t5CollectFrames(t, stream)
		if accounts["u1"].State.CoolUntil <= float64(time.Now().Unix()) {
			t.Fatalf("credit exhaustion did not cool: %+v", accounts["u1"].State)
		}
		if accounts["u1"].State.CreditExhaustedStreak != 1 {
			t.Fatalf("credit streak = %d, want 1", accounts["u1"].State.CreditExhaustedStreak)
		}
		if !strings.Contains(accounts["u1"].State.LastError, "积分") {
			t.Fatalf("u1 last_error = %q, want the credit marker", accounts["u1"].State.LastError)
		}
		if fake.callCount() != 2 {
			t.Fatalf("calls = %d, want 2", fake.callCount())
		}
	})

	t.Run("explicit zero credit cooldown still parks", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			if r.Header.Get("x-auth-token") == "cloud-token-u1" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error_msg":"积分已耗尽"}`)
				return
			}
			t5WriteSuccess(w)
		})
		provider, accounts := newT5Provider(t, "u1", "u2")
		cfg, err := SaveConfig(provider.store, map[string]any{"credit_cooldown_seconds": 0})
		if err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		provider.pool.SetConfig(cfg)
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v (u2 should serve after u1 parks)", err)
		}
		_ = t5CollectFrames(t, stream)
		if accounts["u1"].State.CoolUntil != 0 {
			t.Fatalf("explicit zero credit cooldown cooled instead of parking: %+v", accounts["u1"].State)
		}
		if !accounts["u1"].CreditExhausted() {
			t.Fatal("explicit zero credit cooldown did not park the account")
		}
		if fake.callCount() != 2 {
			t.Fatalf("calls = %d, want 2", fake.callCount())
		}
	})

	t.Run("configured credit cooldown is recoverable", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			if r.Header.Get("x-auth-token") == "cloud-token-u1" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error_msg":"积分已耗尽"}`)
				return
			}
			t5WriteSuccess(w)
		})
		_ = fake
		provider, accounts := newT5Provider(t, "u1", "u2")
		cfg, err := SaveConfig(provider.store, map[string]any{"credit_cooldown_seconds": 120})
		if err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		provider.pool.SetConfig(cfg)
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v (u2 should serve)", err)
		}
		_ = t5CollectFrames(t, stream)
		if accounts["u1"].State.Disabled {
			t.Fatalf("credit cooldown disabled the account: %+v", accounts["u1"].State)
		}
		if until := accounts["u1"].State.CoolUntil; until <= float64(time.Now().Unix()) ||
			until > float64(time.Now().Add(130*time.Second).Unix()) {
			t.Fatalf("credit cool_until = %v, want ~now+120s", until)
		}
	})

	t.Run("configured auth cooldown backs off instead of disabling", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error_msg":"token expired"}`)
		})
		_ = fake
		provider, accounts := newT5Provider(t, "u1")
		cfg, err := SaveConfig(provider.store, map[string]any{
			"auth_cooldown_seconds":     30,
			"auth_cooldown_max_seconds": 90,
		})
		if err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		provider.pool.SetConfig(cfg)
		_, err = provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Kind != KindAuth {
			t.Fatalf("err = %v, want auth", err)
		}
		if accounts["u1"].State.Disabled {
			t.Fatalf("auth cooldown disabled the account: %+v", accounts["u1"].State)
		}
		if until := accounts["u1"].State.CoolUntil; until <= float64(time.Now().Unix()) {
			t.Fatalf("auth cool_until = %v, want a backoff", until)
		}
		if fake.callCount() < 1 {
			t.Fatalf("calls = %d", fake.callCount())
		}
	})
}

// TestCodeArts5xxPassthroughAndSingleRetry pins the v2.4.5 upstream 5xx
// contract: the upstream status and body are passed through to the client, the
// request is retried exactly once after a backoff, and the account is never
// cooled or struck for a temporary backend failure.
func TestCodeArts5xxPassthroughAndSingleRetry(t *testing.T) {
	for _, status := range []int{
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			body := fmt.Sprintf(`{"error_msg":"upstream %d detail"}`, status)
			fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
			provider, accounts := newT5Provider(t, "u1")
			_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.2",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v, want *APIError", err)
			}
			if apiErr.Kind != KindServer {
				t.Fatalf("kind = %v, want KindServer", apiErr.Kind)
			}
			if got := apiErr.HTTPStatus(); got != status {
				t.Fatalf("client status = %d, want passthrough %d", got, status)
			}
			want := fmt.Sprintf("upstream %d detail", status)
			if got := apiErr.SafeMessage(); got != want {
				t.Fatalf("safe message = %q, want %q", got, want)
			}
			if fake.callCount() != 2 {
				t.Fatalf("calls = %d, want exactly one retry (2)", fake.callCount())
			}
			if accounts["u1"].State.CoolUntil != 0 {
				t.Fatalf("5xx cooled the account: %+v", accounts["u1"].State)
			}
			if accounts["u1"].State.ErrCount != 0 {
				t.Fatalf("5xx struck the account: err_count=%d", accounts["u1"].State.ErrCount)
			}
			if accounts["u1"].activeConcurrent != 0 {
				t.Fatalf("slot leak: %d", accounts["u1"].activeConcurrent)
			}
		})
	}

	t.Run("three accounts still retry only once", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = io.WriteString(w, `{"error_msg":"Backend timeout"}`)
		})
		provider, accounts := newT5Provider(t, "u1", "u2", "u3")
		_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusGatewayTimeout {
			t.Fatalf("error = %v, want passthrough 504", err)
		}
		// The retry budget is global to the request: the three-account pool
		// must not turn one 504 into three attempts.
		if fake.callCount() != 2 {
			t.Fatalf("calls = %d, want exactly 2 across three accounts", fake.callCount())
		}
		for uid, account := range accounts {
			if account.State.CoolUntil != 0 || account.State.ErrCount != 0 {
				t.Fatalf("%s was cooled/struck: %+v", uid, account.State)
			}
			if account.activeConcurrent != 0 {
				t.Fatalf("%s slot leak: %d", uid, account.activeConcurrent)
			}
		}
	})
}

// TestCodeArtsContext covers the context-window guard: shrink the output
// reservation when prompt + completion overflows, refuse only when even the
// minimum reservation cannot fit, and never guess when the window is unknown.
func TestCodeArtsContext(t *testing.T) {
	const (
		model  = "deepseek-v4.1-flash-1017"
		window = int64(1048576)
		output = int64(65536)
	)
	newAccount := func(t *testing.T, models []Model) *Account {
		t.Helper()
		return &Account{Models: cloneModels(models)}
	}
	fitted := func(t *testing.T) *Account {
		t.Helper()
		return newAccount(t, []Model{{"id": model, "context_window": window, "max_tokens": output}})
	}
	bodyWithChars := func(n int, extra map[string]any) map[string]any {
		body := map[string]any{
			"model":    model,
			"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("a", n)}},
		}
		for key, value := range extra {
			body[key] = value
		}
		return body
	}

	t.Run("cold start fallback resolves the dated build", func(t *testing.T) {
		if got := chatContextLimit(newAccount(t, nil), model); got != window {
			t.Fatalf("cold-start context = %d, want %d", got, window)
		}
		if got := chatContextLimit(newAccount(t, nil), "deepseek-v4.1-flash"); got <= 0 {
			t.Fatalf("base-name context = %d, want a positive fallback", got)
		}
		if got := chatContextLimit(newAccount(t, nil), "no-such-model"); got != 0 {
			t.Fatalf("unknown model context = %d, want 0 (never guess)", got)
		}
	})

	t.Run("request that fits is untouched", func(t *testing.T) {
		body := bodyWithChars(2, map[string]any{"max_tokens": output})
		before := cloneChatBody(body)
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if fmt.Sprint(body) != fmt.Sprint(before) {
			t.Fatalf("fitting request changed the body: %v", body)
		}
	})

	t.Run("no explicit max gets no injected key", func(t *testing.T) {
		body := bodyWithChars(2, nil)
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if _, ok := body["max_tokens"]; ok {
			t.Fatalf("fit injected max_tokens: %v", body)
		}
		if _, ok := body["max_completion_tokens"]; ok {
			t.Fatalf("fit injected max_completion_tokens: %v", body)
		}
	})

	t.Run("unknown model is never guessed", func(t *testing.T) {
		body := bodyWithChars(5_000_000, map[string]any{"max_tokens": output})
		before := cloneChatBody(body)
		if err := fitChatContextWindow(newAccount(t, nil), "unknown-model", body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if fmt.Sprint(body) != fmt.Sprint(before) {
			t.Fatalf("unknown model changed the body: %v", body)
		}
	})

	t.Run("just over the window shrinks the reserve", func(t *testing.T) {
		body := bodyWithChars(3_600_000, map[string]any{"max_tokens": output})
		prompt := estimateChatPromptTokens(body)
		if prompt <= window-output {
			t.Fatalf("test setup prompt = %d, want > %d", prompt, window-output)
		}
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		reserve := modelInt(body["max_tokens"])
		if reserve >= output || reserve < contextMinOutputReserve {
			t.Fatalf("reserve = %d, want shrunk within [%d,%d)", reserve, contextMinOutputReserve, output)
		}
		if prompt+reserve > window {
			t.Fatalf("prompt %d + reserve %d > window %d", prompt, reserve, window)
		}
	})

	t.Run("max_completion_tokens spelling also shrinks", func(t *testing.T) {
		body := bodyWithChars(3_600_000, map[string]any{"max_completion_tokens": output})
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if got := modelInt(body["max_completion_tokens"]); got >= output {
			t.Fatalf("max_completion_tokens = %d, want shrunk", got)
		}
	})

	t.Run("explicit small max is never grown", func(t *testing.T) {
		body := bodyWithChars(1_000, map[string]any{"max_tokens": int64(100)})
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if got := modelInt(body["max_tokens"]); got != 100 {
			t.Fatalf("max_tokens = %d, want 100", got)
		}
	})

	t.Run("far over the window is an actionable 400", func(t *testing.T) {
		body := bodyWithChars(5_000_000, map[string]any{"max_tokens": output})
		before := cloneChatBody(body)
		err := fitChatContextWindow(fitted(t), model, body)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("error = %v, want 400", err)
		}
		if got := apiErr.ErrorCode(); got != "context_window_exceeded" {
			t.Fatalf("code = %q, want context_window_exceeded", got)
		}
		for _, marker := range []string{"上下文", "压缩"} {
			if !strings.Contains(apiErr.SafeMessage(), marker) {
				t.Fatalf("message %q missing %q", apiErr.SafeMessage(), marker)
			}
		}
		if fmt.Sprint(body) != fmt.Sprint(before) {
			t.Fatalf("refusal changed the body: %v", body)
		}
	})

	t.Run("image payload is not charged as text", func(t *testing.T) {
		blob := strings.Repeat("z", 10_000_000)
		body := map[string]any{
			"model": model,
			"messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "看看这个截图"},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64," + blob,
				}},
			}}},
			"max_tokens": output,
		}
		if got := estimateChatPromptTokens(body); got >= 10_000 {
			t.Fatalf("image-heavy prompt estimated %d tokens, want < 10000", got)
		}
		before := cloneChatBody(body)
		if err := fitChatContextWindow(fitted(t), model, body); err != nil {
			t.Fatalf("fit: %v", err)
		}
		if fmt.Sprint(body) != fmt.Sprint(before) {
			t.Fatalf("image-heavy request changed: %v", body)
		}
	})

	t.Run("text beside an image is still charged", func(t *testing.T) {
		blob := strings.Repeat("z", 1_000_000)
		body := map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": strings.Repeat("a", 360_000)},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64," + blob,
				}},
			}}},
		}
		if got := estimateChatPromptTokens(body); got <= 90_000 {
			t.Fatalf("text beside image estimated %d tokens, want > 90000", got)
		}
	})
}

// TestCodeArtsImageBudget pins the 9.5 MiB encoded-image ceiling. Requests
// proven to work pass; requests proven to fail upstream are refused with an
// actionable 400 before the slow upstream call.
func TestCodeArtsImageBudget(t *testing.T) {
	imageBody := func(payload int, shape string) map[string]any {
		blob := strings.Repeat("A", payload)
		var part map[string]any
		if shape == "anthropic" {
			part = map[string]any{"type": "image", "source": map[string]any{
				"type": "base64", "media_type": "image/png", "data": blob,
			}}
		} else {
			part = map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:image/png;base64," + blob,
			}}
		}
		return map[string]any{"messages": []any{map[string]any{
			"role": "user", "content": []any{part},
		}}}
	}

	t.Run("measured working sizes pass", func(t *testing.T) {
		for _, payload := range []int{7_900_000, 9_030_000} {
			if err := checkChatImageBudget(imageBody(payload, "image_url")); err != nil {
				t.Fatalf("payload %d refused: %v", payload, err)
			}
		}
	})

	t.Run("measured failing sizes are a 400", func(t *testing.T) {
		for _, payload := range []int{10_100_000, 10_680_000, 11_980_000} {
			err := checkChatImageBudget(imageBody(payload, "image_url"))
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
				t.Fatalf("payload %d = %v, want 400", payload, err)
			}
			if got := apiErr.ErrorCode(); got != "image_payload_too_large" {
				t.Fatalf("payload %d code = %q, want image_payload_too_large", payload, got)
			}
			for _, marker := range []string{"图片", "压缩"} {
				if !strings.Contains(apiErr.SafeMessage(), marker) {
					t.Fatalf("payload %d message %q missing %q", payload, apiErr.SafeMessage(), marker)
				}
			}
		}
	})

	t.Run("anthropic source counts too", func(t *testing.T) {
		err := checkChatImageBudget(imageBody(12_000_000, "anthropic"))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("anthropic image = %v, want 400", err)
		}
	})

	t.Run("text-only is never charged", func(t *testing.T) {
		body := map[string]any{"messages": []any{map[string]any{
			"role": "user", "content": strings.Repeat("a", 20_000_000),
		}}}
		if got := chatImagePayloadBytes(body); got != 0 {
			t.Fatalf("text-only payload = %d, want 0", got)
		}
		if err := checkChatImageBudget(body); err != nil {
			t.Fatalf("text-only refused: %v", err)
		}
	})

	t.Run("bytes are summed across messages", func(t *testing.T) {
		part := map[string]any{"type": "image_url", "image_url": map[string]any{
			"url": "data:image/png;base64," + strings.Repeat("A", 5_000_000),
		}}
		body := map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{part}},
			map[string]any{"role": "user", "content": []any{part}},
		}}
		if got := chatImagePayloadBytes(body); got <= maxRequestImageBytes {
			t.Fatalf("summed payload = %d, want > %d", got, maxRequestImageBytes)
		}
		if err := checkChatImageBudget(body); err == nil {
			t.Fatal("oversized summed payload was not refused")
		}
	})

	t.Run("OpenChat refuses before the upstream call", func(t *testing.T) {
		fake, _ := newT5Fake(t, nil)
		provider, accounts := newT5Provider(t, "u1")
		_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model": "GLM-5.2",
			"messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64," + strings.Repeat("A", 10_100_000),
				}},
			}}},
		}, ""))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("OpenChat = %v, want 400", err)
		}
		if fake.callCount() != 0 {
			t.Fatalf("upstream calls = %d, want 0 (refused before send)", fake.callCount())
		}
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("slot leak: %d", accounts["u1"].activeConcurrent)
		}
	})
}
