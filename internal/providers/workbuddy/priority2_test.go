package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestWorkBuddyBuildChatBody11133ToolSanitization(t *testing.T) {
	dir := t.TempDir()
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	payload := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id": "trunc", "type": "function",
					"function": map[string]any{"name": "write", "arguments": `{"path":`},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": "trunc", "content": "partial"},
			map[string]any{"role": "user", "content": "hi"},
		},
		"tools": []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "write",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"x": map[string]any{"type": "string", "pattern": `\u4e2d`},
						"y": map[string]any{"type": "string", "pattern": `(?=lookahead)`},
					},
				},
			},
		}},
	}
	body, _, err := provider.buildChatBody(providers.ChatRequest{
		Raw:   chatRaw(t, payload),
		Model: "deepseek-v4.1-flash",
	})
	if err != nil {
		t.Fatalf("buildChatBody: %v", err)
	}
	messages, _ := body["messages"].([]any)
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		if message == nil {
			continue
		}
		if message["role"] == "tool" {
			t.Fatalf("paired tool result for truncated call survived: %#v", messages)
		}
		if calls, _ := message["tool_calls"].([]any); len(calls) > 0 {
			t.Fatalf("truncated tool call survived: %#v", message)
		}
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %#v", tools)
	}
	fn, _ := tools[0].(map[string]any)["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	props, _ := params["properties"].(map[string]any)
	x, _ := props["x"].(map[string]any)
	if x["pattern"] != `\x{4E2D}` {
		t.Fatalf("normalized pattern = %#v, want \\x{4E2D}", x["pattern"])
	}
	y, _ := props["y"].(map[string]any)
	if _, exists := y["pattern"]; exists {
		t.Fatalf("unsupported RE2 pattern survived: %#v", y)
	}
}

func TestWorkBuddy14018ParksPaidModelsUntilCSTReset(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-14018", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	fixed := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC) // 10:00 CST
	provider.Pool().now = func() time.Time { return fixed }
	wantReset := time.Date(2026, 12, 30, 4, 0, 0, 0, time.FixedZone("CST", 8*3600))

	fake := &chatTestFake{respond: func(r *http.Request, body []byte) (int, http.Header, []byte) {
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		if payload["model"] == "hy4flash-free" {
			return http.StatusOK, http.Header{"Content-Type": []string{"text/event-stream"}},
				[]byte(ssePayload(chatChunk("free-ok", "stop"), "[DONE]"))
		}
		return http.StatusTooManyRequests, http.Header{"Content-Type": []string{"application/json"}},
			[]byte(`{"code":14018,"msg":"credit exhausted"}`)
	}}
	server := newChatTestServer(t, fake)
	provider.chatBaseURL = server.URL

	_, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err == nil {
		t.Fatal("paid model unexpectedly succeeded on 14018")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want 429", err)
	}
	if !apiErr.ResetAt.Equal(wantReset) {
		t.Fatalf("reset_at = %v, want %v", apiErr.ResetAt, wantReset)
	}
	account := accountByUID(t, provider.Pool(), "u-14018")
	account.mu.RLock()
	balanceUntil := account.balanceUntil
	account.mu.RUnlock()
	if !balanceUntil.Equal(wantReset) {
		t.Fatalf("balanceUntil = %v, want %v", balanceUntil, wantReset)
	}
	if _, pickErr := provider.Pool().Pick("deepseek-v4.1-flash", "", nil); pickErr == nil {
		t.Fatal("paid model still picked while balance-parked")
	}
	if _, pickErr := provider.Pool().Pick("hy4flash-free", "", nil); pickErr != nil {
		t.Fatalf("free model blocked by balance park: %v", pickErr)
	}

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "hy4flash-free", map[string]any{
		"model":    "hy4flash-free",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("free model OpenChat: %v", err)
	}
	drainChatFrames(t, stream)
	_ = stream.Close()
	if calls := fake.snapshot(); len(calls) != 2 {
		t.Fatalf("chat calls = %d, want 2", len(calls))
	}
}

func TestWorkBuddy402ParksBalanceUntilCSTReset(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-402", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	fixed := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	provider.Pool().now = func() time.Time { return fixed }
	fake := &chatTestFake{
		status: http.StatusPaymentRequired,
		body:   `{"error":{"message":"payment required"}}`,
	}
	provider.chatBaseURL = newChatTestServer(t, fake).URL
	_, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want 429", err)
	}
	want := nextCSTReset(fixed)
	if !apiErr.ResetAt.Equal(want) {
		t.Fatalf("reset_at = %v, want %v", apiErr.ResetAt, want)
	}
	account := accountByUID(t, provider.Pool(), "u-402")
	account.mu.RLock()
	balanceUntil := account.balanceUntil
	account.mu.RUnlock()
	if !balanceUntil.Equal(want) {
		t.Fatalf("balanceUntil = %v, want %v", balanceUntil, want)
	}
}

func TestWorkBuddy14017ActivatesIntlTrialAndRetriesOnce(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-14017", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})

	var mu sync.Mutex
	chatCalls := 0
	registerCalls := 0
	trialCalls := 0
	submittedRegion := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/chat/completions":
			chatCalls++
			if chatCalls == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"code":14017,"msg":"trial not activated"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ssePayload(chatChunk("activated-ok", "stop"), "[DONE]"))
		case "/auth/realms/copilot/overseas/user/register":
			registerCalls++
			if registerCalls == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"code":500,"msg":"region required"}`)
				return
			}
			if r.Header.Get("X-User-Id") != "u-14017" {
				t.Errorf("register X-User-Id = %q", r.Header.Get("X-User-Id"))
			}
			_, _ = io.WriteString(w, `{"code":200}`)
		case "/billing/area/get-country-code":
			_, _ = io.WriteString(w, `{"code":0,"data":{"data":{"list":[{"Code":"65","EnName":"Singapore","IOS2":"SG"}]}}}`)
		case "/console/login/account":
			var payload struct {
				Attributes map[string][]string `json:"attributes"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode region body: %v", err)
			}
			if names := payload.Attributes["countryName"]; len(names) == 1 {
				submittedRegion = names[0]
			}
			_, _ = io.WriteString(w, `{"code":0}`)
		case "/billing/ide/trial":
			trialCalls++
			if r.Header.Get("X-User-Id") != "u-14017" || r.Header.Get("X-Domain") != "www.workbuddy.ai" {
				t.Errorf("trial headers = %v", r.Header)
			}
			_, _ = io.WriteString(w, `{"code":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	provider.chatBaseURL = server.URL
	provider.trialBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	frames := drainChatFrames(t, stream)
	_ = stream.Close()
	if len(frames) == 0 || !strings.Contains(frames[0], "activated-ok") {
		t.Fatalf("frames = %#v", frames)
	}
	mu.Lock()
	gotChat, gotRegister, gotTrial, gotRegion := chatCalls, registerCalls, trialCalls, submittedRegion
	mu.Unlock()
	if gotChat != 2 || gotRegister != 2 || gotTrial != 1 || gotRegion != "SG" {
		t.Fatalf("calls chat=%d register=%d trial=%d region=%q, want 2/2/1/SG",
			gotChat, gotRegister, gotTrial, gotRegion)
	}
	account := accountByUID(t, provider.Pool(), "u-14017")
	account.mu.RLock()
	cooling := account.State.CoolUntil
	balanceUntil := account.balanceUntil
	account.mu.RUnlock()
	if !cooling.IsZero() || !balanceUntil.IsZero() {
		t.Fatalf("account was parked after activation: cool=%v balance=%v", cooling, balanceUntil)
	}
	provider.trialActivationMu.Lock()
	_, recorded := provider.trialActivationAt["u-14017"]
	provider.trialActivationMu.Unlock()
	if !recorded {
		t.Fatal("trial activation cooldown timestamp was not recorded")
	}
}

func TestWorkBuddyBalanceParkRevivesOnPositiveCreditRefresh(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-revive", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	account := accountByUID(t, provider.Pool(), "u-revive")
	if err := provider.Pool().NoteBalanceExhausted(account, "deepseek-v4.1-flash", "credit exhausted"); err != nil {
		t.Fatal(err)
	}
	account.mu.RLock()
	parked := !account.balanceUntil.IsZero()
	account.mu.RUnlock()
	if !parked {
		t.Fatal("account was not balance-parked")
	}
	if err := provider.Pool().SetCredits("u-revive", &CreditSnapshot{Remain: 100, Size: 100}); err != nil {
		t.Fatal(err)
	}
	account.mu.RLock()
	balanceUntil := account.balanceUntil
	account.mu.RUnlock()
	if !balanceUntil.IsZero() {
		t.Fatalf("positive credit refresh did not lift balance park: %v", balanceUntil)
	}
}

func TestWorkBuddy14017DoesNotActivateCN(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-cn-14017", realmCN, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmCN, dir, map[string]any{})
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if strings.HasPrefix(r.URL.Path, "/auth/realms") || strings.HasPrefix(r.URL.Path, "/billing/") {
			t.Errorf("CN realm called trial endpoint %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"code":14017,"msg":"trial not activated"}`)
	}))
	defer server.Close()
	provider.chatBaseURL = server.URL
	provider.trialBaseURL = server.URL
	_, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err == nil {
		t.Fatal("OpenChat unexpectedly succeeded")
	}
	if hits == 0 {
		t.Fatal("CN chat was not attempted")
	}
}
