package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/api"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func writeBodyTimeoutSSE(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ssePayload(chatChunk(content, "stop"), "[DONE]"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func stallBodyTimeoutSSE(w http.ResponseWriter, r *http.Request, release <-chan struct{}, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, frame := range frames {
		_, _ = io.WriteString(w, frame)
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	select {
	case <-r.Context().Done():
	case <-release:
	}
}

func requestModel(r *http.Request) string {
	raw, _ := io.ReadAll(r.Body)
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	model, _ := payload["model"].(string)
	return model
}

func accountUIDFromAuth(auth string) string {
	return strings.TrimPrefix(auth, "Bearer access-")
}

func TestBodyTimeoutConfigResolutionAndValidation(t *testing.T) {
	t.Run("defaults and priority", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "settings.json")
		writePoolSettings(t, dir, map[string]any{
			"upstream": map[string]any{
				"header_timeout_seconds": 45,
				"idle_timeout_seconds":   90,
				"body_timeout_seconds":   300,
				"body_timeout_by_effort": map[string]any{"high": 420},
				"body_timeout_by_model":  map[string]any{"hy4flash-free": 180},
				"body_timeout_by_model_effort": map[string]any{
					"hy4flash-free|max": 600,
				},
			},
		})
		store := config.New(path)
		cfg := LoadConfig(store, realmIntl)
		if cfg.TimeoutSeconds != 45 || cfg.StreamTimeoutSeconds != 90 {
			t.Fatalf("legacy timeouts = %v/%v", cfg.TimeoutSeconds, cfg.StreamTimeoutSeconds)
		}
		if cfg.BodyTimeoutSeconds != 300 {
			t.Fatalf("BodyTimeoutSeconds = %d", cfg.BodyTimeoutSeconds)
		}
		if !cfg.BodyTimeoutConfigured() {
			t.Fatal("override maps did not mark body timeout configured")
		}
		cases := []struct {
			model  string
			effort string
			want   int
		}{
			{"other", "", 300},
			{"other", "high", 420},
			{"hy4flash-free", "low", 180},
			{"HY4FLASH-FREE", "HIGH", 180},
			{"hy4flash-free", "max", 600},
			{"HY4FLASH-FREE", "MAX", 600},
			{"hy4flash-free-sg", "low", 180},
			{"hy4flash-free-cn", "max", 600},
		}
		for _, tc := range cases {
			if got := cfg.ResolveBodyTimeout(tc.model, tc.effort); got != tc.want {
				t.Fatalf("ResolveBodyTimeout(%q, %q) = %d, want %d", tc.model, tc.effort, got, tc.want)
			}
		}

		// A default scalar 300 with empty maps keeps the old install on the
		// legacy idle timeout; a non-default value or any override takes over.
		plain := defaultConfig(realmIntl)
		plain.StreamTimeoutSeconds = 600
		if plain.BodyTimeoutConfigured() {
			t.Fatal("default body timeout should not count as configured")
		}
		timeouts := chatStreamTimeoutsFor(plain, chatRequest(t, "m", map[string]any{"stream": true}), "m", "")
		if timeouts.idle != 600*time.Second || timeouts.idleIsBodyTimeout || timeouts.totalBudget != 0 {
			t.Fatalf("legacy streaming timeouts = %+v", timeouts)
		}
		nonstream := chatStreamTimeoutsFor(plain, chatRequest(t, "m", map[string]any{}), "m", "")
		if nonstream.totalBudget != 300*time.Second || nonstream.bodyTimeoutSeconds != 300 {
			t.Fatalf("non-stream default budget = %+v", nonstream)
		}
		overridden := defaultConfig(realmIntl)
		overridden.BodyTimeoutByModel = map[string]int{"m": 420}
		overridden.StreamTimeoutSeconds = 600
		timeouts = chatStreamTimeoutsFor(overridden, chatRequest(t, "m", map[string]any{"stream": true}), "m", "")
		if timeouts.idle != 420*time.Second || !timeouts.idleIsBodyTimeout || timeouts.bodyTimeoutSeconds != 420 {
			t.Fatalf("override streaming timeouts = %+v", timeouts)
		}
	})

	t.Run("load normalizes invalid values", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "settings.json")
		writePoolSettings(t, dir, map[string]any{
			"workbuddy": map[string]any{
				"intl": map[string]any{
					"body_timeout_seconds":   true,
					"body_timeout_by_effort": map[string]any{"high": 0, "low": 30, "bad": true, "": 40},
					"body_timeout_by_model":  map[string]any{"m": 86401, "n": 20.5},
					"body_timeout_by_model_effort": map[string]any{
						"m|high": 45, "m": 60, "m|": 60, "|high": 60,
						"m|high|max": 60, "m||high": 60, " | ": 60, "m|low": 0,
					},
				},
			},
		})
		cfg := LoadConfig(config.New(path), realmIntl)
		if cfg.BodyTimeoutSeconds != defaultBodyTimeoutSeconds {
			t.Fatalf("invalid scalar = %d, want default", cfg.BodyTimeoutSeconds)
		}
		if len(cfg.BodyTimeoutByEffort) != 1 || cfg.BodyTimeoutByEffort["low"] != 30 {
			t.Fatalf("cleaned effort map = %#v", cfg.BodyTimeoutByEffort)
		}
		if len(cfg.BodyTimeoutByModel) != 0 {
			t.Fatalf("cleaned model map = %#v", cfg.BodyTimeoutByModel)
		}
		if len(cfg.BodyTimeoutByModelEffort) != 1 || cfg.BodyTimeoutByModelEffort["m|high"] != 45 {
			t.Fatalf("cleaned model|effort map = %#v", cfg.BodyTimeoutByModelEffort)
		}
	})

	t.Run("strict save validation and map clearing", func(t *testing.T) {
		store := config.New(filepath.Join(t.TempDir(), "settings.json"))
		if _, err := SaveConfig(store, realmIntl, map[string]any{
			"body_timeout_seconds":   240,
			"body_timeout_by_effort": map[string]any{"high": 420},
			"body_timeout_by_model":  map[string]any{"m": 180},
			"body_timeout_by_model_effort": map[string]any{
				"m|max": 600,
			},
		}); err != nil {
			t.Fatalf("valid save: %v", err)
		}
		cfg := LoadConfig(store, realmIntl)
		if cfg.BodyTimeoutSeconds != 240 || cfg.ResolveBodyTimeout("m", "high") != 180 ||
			cfg.ResolveBodyTimeout("m", "max") != 600 {
			t.Fatalf("saved body timeout config = %#v", cfg)
		}
		invalidScalars := []any{true, false, "300", 300.5, json.Number("300.5"), 0, -1, 86401, nil}
		for _, value := range invalidScalars {
			if _, err := SaveConfig(store, realmIntl, map[string]any{"body_timeout_seconds": value}); err == nil {
				t.Fatalf("body_timeout_seconds=%#v was accepted", value)
			}
		}
		invalidMaps := []any{
			[]any{1}, "x", 5, true, nil,
			map[string]any{"": 30},
			map[string]any{"   ": 30},
			map[string]any{"high": true},
			map[string]any{"high": "30"},
			map[string]any{"high": 30.5},
			map[string]any{"high": 0},
			map[string]any{"high": 86401},
			map[string]any{"high": nil},
		}
		for _, key := range bodyTimeoutMapKeys {
			for _, value := range invalidMaps {
				if _, err := SaveConfig(store, realmIntl, map[string]any{key: value}); err == nil {
					t.Fatalf("%s=%#v was accepted", key, value)
				}
			}
		}
		for _, key := range []string{"m", "|high", "m|", " | ", "m|high|max", "m||high"} {
			if _, err := SaveConfig(store, realmIntl, map[string]any{
				"body_timeout_by_model_effort": map[string]any{key: 60},
			}); err == nil {
				t.Fatalf("body_timeout_by_model_effort key %q was accepted", key)
			}
		}
		// An empty map replaces the stored table instead of deep-merging.
		if _, err := SaveConfig(store, realmIntl, map[string]any{
			"body_timeout_by_effort":       map[string]any{},
			"body_timeout_by_model":        map[string]any{},
			"body_timeout_by_model_effort": map[string]any{},
		}); err != nil {
			t.Fatalf("clear maps: %v", err)
		}
		cfg = LoadConfig(store, realmIntl)
		if len(cfg.BodyTimeoutByEffort) != 0 || len(cfg.BodyTimeoutByModel) != 0 ||
			len(cfg.BodyTimeoutByModelEffort) != 0 || cfg.ResolveBodyTimeout("m", "max") != 240 {
			t.Fatalf("cleared maps = %#v", cfg)
		}
	})

	t.Run("settings view and save", func(t *testing.T) {
		dir := t.TempDir()
		store := config.New(filepath.Join(dir, "settings.json"))
		provider, err := New(realmIntl, store)
		if err != nil {
			t.Fatal(err)
		}
		err = provider.SaveSettings(context.Background(), map[string]any{
			"upstream": map[string]any{
				"body_timeout_seconds":   240,
				"body_timeout_by_effort": map[string]any{"high": 420},
				"body_timeout_by_model":  map[string]any{"m": 180},
				"body_timeout_by_model_effort": map[string]any{
					"m|max": 600,
				},
			},
		})
		if err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}
		view, err := provider.SettingsView(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		upstream, _ := view["upstream"].(map[string]any)
		if upstream["body_timeout_seconds"] != 240 {
			t.Fatalf("view body_timeout_seconds = %#v", upstream["body_timeout_seconds"])
		}
		effort, _ := upstream["body_timeout_by_effort"].(map[string]int)
		if effort["high"] != 420 {
			t.Fatalf("view effort map = %#v", upstream["body_timeout_by_effort"])
		}
		for _, realm := range []string{realmIntl, realmCN} {
			cfg := LoadConfig(store, realm)
			if cfg.BodyTimeoutSeconds != 240 || cfg.ResolveBodyTimeout("m", "max") != 600 {
				t.Fatalf("%s saved config = %#v", realm, cfg)
			}
		}
		for _, value := range []any{true, 0, 300.5, 86401} {
			if err := provider.SaveSettings(context.Background(), map[string]any{
				"upstream": map[string]any{"body_timeout_seconds": value},
			}); err == nil {
				t.Fatalf("invalid upstream value %#v was accepted", value)
			}
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/settings/save",
			strings.NewReader(`{"upstream":{"body_timeout_by_model":{"m":0}}}`))
		provider.handleSettingsSave(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid upstream HTTP status = %d body=%s", rec.Code, rec.Body)
		}
	})
}

func TestChatStreamTimeoutErrorsAndBudget(t *testing.T) {
	newBlockedStream := func(timeouts chatStreamTimeouts) (*chatStream, io.WriteCloser) {
		reader, writer := io.Pipe()
		stream, err := newChatStream(
			context.Background(), func() {}, reader, "", nil, nil, realmIntl, "m", timeouts,
		)
		if err != nil {
			t.Fatalf("newChatStream: %v", err)
		}
		return stream, writer
	}
	checkTimeout := func(t *testing.T, timeouts chatStreamTimeouts, wantMessage string, maxElapsed time.Duration) {
		t.Helper()
		stream, writer := newBlockedStream(timeouts)
		defer writer.Close()
		start := time.Now()
		_, err := stream.Next()
		if err == nil {
			t.Fatal("Next unexpectedly succeeded")
		}
		if elapsed := time.Since(start); elapsed > maxElapsed {
			t.Fatalf("timeout took %v, want <= %v", elapsed, maxElapsed)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.Timeout || apiErr.HTTPStatus() != http.StatusBadGateway {
			t.Fatalf("error = %v, want 502 timeout", err)
		}
		if !strings.Contains(apiErr.SafeMessage(), wantMessage) {
			t.Fatalf("message = %q, want %q", apiErr.SafeMessage(), wantMessage)
		}
		_ = stream.Close()
	}

	t.Run("legacy idle error", func(t *testing.T) {
		checkTimeout(t, chatStreamTimeouts{idle: 40 * time.Millisecond},
			"upstream chat stream idle timeout", time.Second)
	})
	t.Run("streaming body timeout error", func(t *testing.T) {
		checkTimeout(t, chatStreamTimeouts{
			idle: 40 * time.Millisecond, idleIsBodyTimeout: true, bodyTimeoutSeconds: 7,
		}, "upstream chat body timeout after 7s", time.Second)
	})
	t.Run("non-stream total budget", func(t *testing.T) {
		checkTimeout(t, chatStreamTimeouts{
			idle: 5 * time.Second, totalBudget: 40 * time.Millisecond, bodyTimeoutSeconds: 7,
		}, "upstream chat body timeout after 7s", time.Second)
	})
}

func TestBodyTimeoutStreamingRetriesSameAccountAndNoFallback(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-retry", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
		"model_fallback": map[string]any{
			"enabled": true,
			"chains":  map[string]any{"deepseek-v4.1-flash": []any{"glm-5.3"}},
		},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	var auths, models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		model := requestModel(r)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		calls++
		call := calls
		auths = append(auths, auth)
		models = append(models, model)
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("", "")))
			return
		}
		writeBodyTimeoutSSE(w, "Hello after body retry")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	frames := drainChatFrames(t, stream)
	joined := strings.Join(frames, "")
	if !strings.Contains(joined, "Hello after body retry") {
		t.Fatalf("frames = %q", joined)
	}
	mu.Lock()
	gotCalls := calls
	gotAuths := append([]string(nil), auths...)
	gotModels := append([]string(nil), models...)
	mu.Unlock()
	if gotCalls != 2 || gotAuths[0] != gotAuths[1] || gotAuths[0] != "Bearer access-acct-retry" {
		t.Fatalf("same-account retry calls=%d auths=%v", gotCalls, gotAuths)
	}
	for _, model := range gotModels {
		if model == "glm-5.3" {
			t.Fatalf("timeout triggered model fallback: models=%v", gotModels)
		}
	}
	usage := chatStreamUsage(t, stream)
	if !usage.AutoRetry || usage.Account != "acct-retry" || usage.Model != "deepseek-v4.1-flash" {
		t.Fatalf("usage snapshot = %+v", usage)
	}
	account := accountByUID(t, provider.Pool(), "acct-retry")
	account.mu.RLock()
	state := account.State
	account.mu.RUnlock()
	if state.ErrCount != 0 || !state.CoolUntil.IsZero() || state.Disabled || state.LastError != "" {
		t.Fatalf("timeout penalized account: %+v", state)
	}
}

func TestBodyTimeoutStreamingRetriesOtherAccountAndRecordsUsage(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-a", realmIntl, map[string]any{"product": productDesktop})
	writeChatAccount(t, dir, "acct-b", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	var auths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = requestModel(r)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		calls++
		call := calls
		auths = append(auths, auth)
		mu.Unlock()
		if call <= 2 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("", "")))
			return
		}
		writeBodyTimeoutSSE(w, "Hello after account switch")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	var records []usage.RecordInput
	gateway := api.New(api.ServerOptions{
		Providers:  []providers.Provider{provider},
		APIKeyAuth: func(h http.Handler) http.Handler { return h },
		RecordUsage: func(_ context.Context, in usage.RecordInput) error {
			records = append(records, in)
			return nil
		},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"intl/deepseek-v4.1-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
	))
	req.Header.Set("Content-Type", "application/json")
	gateway.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "Hello after account switch") {
		t.Fatalf("response body = %q", rec.Body)
	}
	mu.Lock()
	gotCalls := calls
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if gotCalls != 3 {
		t.Fatalf("calls = %d, want 3", gotCalls)
	}
	if gotAuths[0] != gotAuths[1] || gotAuths[2] == gotAuths[0] {
		t.Fatalf("account sequence = %v, want same then other", gotAuths)
	}
	if len(records) != 1 {
		t.Fatalf("usage records = %d, want 1", len(records))
	}
	if !records[0].AutoRetry || records[0].Account != accountUIDFromAuth(gotAuths[2]) ||
		records[0].Model != "deepseek-v4.1-flash" || records[0].Outcome != "completed" {
		t.Fatalf("usage record = %+v", records[0])
	}
	for _, uid := range []string{"acct-a", "acct-b"} {
		account := accountByUID(t, provider.Pool(), uid)
		account.mu.RLock()
		state := account.State
		account.mu.RUnlock()
		if state.ErrCount != 0 || !state.CoolUntil.IsZero() || state.Disabled || state.LastError != "" {
			t.Fatalf("timeout penalized %s: %+v", uid, state)
		}
	}
}

func TestBodyTimeoutNoRetryAfterContentEmitted(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-content", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("partial", "")))
			return
		}
		writeBodyTimeoutSSE(w, "should not be requested")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	first, err := stream.Next()
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if !strings.Contains(string(first), "partial") {
		t.Fatalf("first frame = %q", first)
	}
	if _, err := stream.Next(); err == nil {
		t.Fatal("timeout after content unexpectedly succeeded")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.Timeout {
			t.Fatalf("error = %v, want timeout", err)
		}
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("calls after content = %d, want 1 (no retry)", gotCalls)
	}
	if usage := chatStreamUsage(t, stream); usage.AutoRetry {
		t.Fatalf("usage marked auto_retry without retry: %+v", usage)
	}
}

func TestBodyTimeoutNonStreamRetriesAndDiscardsPartialAttempt(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-nonstream", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	var auths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = requestModel(r)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		calls++
		call := calls
		auths = append(auths, auth)
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("partial", "")))
			return
		}
		writeBodyTimeoutSSE(w, "Hello after body retry")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	frames := drainChatFrames(t, stream)
	joined := strings.Join(frames, "")
	if strings.Contains(joined, "partial") {
		t.Fatalf("partial first attempt leaked: %q", joined)
	}
	if !strings.Contains(joined, "Hello after body retry") {
		t.Fatalf("frames = %q", joined)
	}
	mu.Lock()
	gotCalls := calls
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if gotCalls != 2 || gotAuths[0] != gotAuths[1] {
		t.Fatalf("non-stream retry calls=%d auths=%v", gotCalls, gotAuths)
	}
	if usage := chatStreamUsage(t, stream); !usage.AutoRetry || usage.Account != "acct-nonstream" {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestBodyTimeoutStreamingResolvedOverrideValue(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-model-timeout", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{
			"body_timeout_seconds": 300,
			"body_timeout_by_model": map[string]any{
				"deepseek-v4.1-flash": 1,
			},
		},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = requestModel(r)
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("", "")))
			return
		}
		writeBodyTimeoutSSE(w, "override applied")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	start := time.Now()
	frames := drainChatFrames(t, stream)
	if elapsed := time.Since(start); elapsed < 700*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("override timeout elapsed = %v, want ~1s", elapsed)
	}
	if !strings.Contains(strings.Join(frames, ""), "override applied") {
		t.Fatalf("frames = %q", frames)
	}
	if usage := chatStreamUsage(t, stream); !usage.AutoRetry {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestChatFrameHasContentClientVisibleDeltaFields(t *testing.T) {
	cases := []struct {
		name  string
		delta string
		want  bool
	}{
		{"content", `{"content":"hi"}`, true},
		{"reasoning_content", `{"reasoning_content":"think"}`, true},
		{"reasoning", `{"reasoning":"think"}`, true},
		{"refusal", `{"refusal":"no"}`, true},
		{"audio", `{"audio":{"data":"AAAA"}}`, true},
		{"tool_calls", `{"tool_calls":[{"index":0,"id":"c1"}]}`, true},
		{"function_call", `{"function_call":{"name":"f","arguments":"{}"}}`, true},
		{"role only", `{"role":"assistant"}`, false},
		{"empty content", `{"content":""}`, false},
		{"empty reasoning", `{"reasoning_content":"","reasoning":"","refusal":""}`, false},
		{"empty audio", `{"audio":{}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := []byte(`data: {"id":"up","choices":[{"index":0,"delta":` + tc.delta + `}]}` + "\n\n")
			if got := chatFrameHasContent(frame); got != tc.want {
				t.Fatalf("chatFrameHasContent(%s) = %v, want %v", tc.delta, got, tc.want)
			}
		})
	}
	if chatFrameHasContent([]byte("data: [DONE]\n\n")) {
		t.Fatal("[DONE] counted as content")
	}
	if chatFrameHasContent([]byte(`data: {"error":{"message":"boom"}}` + "\n\n")) {
		t.Fatal("error frame counted as content")
	}
}

func TestBodyTimeoutNoRetryAfterReasoningContent(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-reasoning", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release,
				ssePayload(`{"id":"up-1","object":"chat.completion.chunk","model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"reasoning_content":"thinking"},"finish_reason":null}]}`))
			return
		}
		writeBodyTimeoutSSE(w, "should not be requested")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	first, err := stream.Next()
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if !strings.Contains(string(first), "thinking") {
		t.Fatalf("first frame = %q", first)
	}
	if _, err := stream.Next(); err == nil {
		t.Fatal("timeout after reasoning unexpectedly succeeded")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.Timeout {
			t.Fatalf("error = %v, want timeout", err)
		}
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("calls after reasoning content = %d, want 1 (no retry)", gotCalls)
	}
	if usage := chatStreamUsage(t, stream); usage.AutoRetry {
		t.Fatalf("usage marked auto_retry without retry: %+v", usage)
	}
}

func TestBodyTimeoutNoAutoRetryWhenRetryCannotOpen(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-retry-fail", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("", "")))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad request"}}`)
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	if _, err := stream.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if _, err := stream.Next(); err == nil {
		t.Fatal("timeout with failed retry unexpectedly succeeded")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.Timeout {
			t.Fatalf("error = %v, want timeout", err)
		}
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("calls = %d, want initial + one failed same-account retry", gotCalls)
	}
	if usage := chatStreamUsage(t, stream); usage.AutoRetry {
		t.Fatalf("usage marked auto_retry when no retry stream opened: %+v", usage)
	}
}

func TestBodyTimeoutNonStreamPostDoneStallKeepsCompletedResponse(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "acct-post-done", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{
		"upstream": map[string]any{"body_timeout_seconds": 1, "stream_timeout_seconds": 30},
	})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			stallBodyTimeoutSSE(w, r, release, ssePayload(chatChunk("Complete response", "stop"), "[DONE]"))
			return
		}
		writeBodyTimeoutSSE(w, "should not be requested")
	}))
	t.Cleanup(func() { close(release); server.Close() })
	provider.chatBaseURL = server.URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	frames := drainChatFrames(t, stream)
	joined := strings.Join(frames, "")
	if !strings.Contains(joined, "Complete response") || !strings.Contains(joined, "[DONE]") {
		t.Fatalf("completed response discarded after post-DONE stall: %q", joined)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("calls after post-DONE stall = %d, want 1 (no retry)", gotCalls)
	}
	if usage := chatStreamUsage(t, stream); usage.AutoRetry {
		t.Fatalf("usage marked auto_retry after post-DONE stall: %+v", usage)
	}
}
