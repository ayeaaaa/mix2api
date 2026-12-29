package workbuddy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestSameRateLimitErrorMatchesCopiedBestRate(t *testing.T) {
	apiErr := &APIError{
		Kind:         KindRateLimited,
		Status:       429,
		UpstreamCode: "14017",
		Message:      "trial not activated",
		RetryAfter:   time.Minute,
		ResetAt:      time.Unix(2000, 0),
	}
	best := shorterRateError(nil, apiErr)
	if best == apiErr {
		t.Fatal("shorterRateError no longer copies the candidate; update the stale-rate clear path")
	}
	if !sameRateLimitError(best, apiErr) {
		t.Fatal("copied bestRate was not recognized as the same rate error")
	}
	other := *apiErr
	other.UpstreamCode = "6004"
	if sameRateLimitError(best, &other) {
		t.Fatal("different rate errors compared equal")
	}
}

func TestPushedDeviceTokenWritesMergeFreshDiskState(t *testing.T) {
	oldClock := deviceTokenClock
	now := time.Unix(6000, 0)
	deviceTokenClock = func() time.Time { return now }
	defer func() {
		deviceTokenClock = oldClock
		ResetDeviceTokenCache()
	}()
	ResetDeviceTokenCache()
	dir := t.TempDir()
	if err := SetPushedDeviceToken(dir, "token-a", "uid-a", 0); err != nil {
		t.Fatal(err)
	}
	// Prime the 5s cache with uid-a only.
	if token, _ := resolveDeviceTokenWithSource(dir, "cn", "uid-a", ""); token != "token-a" {
		t.Fatalf("uid-a token = %q", token)
	}
	// Simulate an external feeder updating the shared state file within TTL.
	statePath := filepath.Join(dir, deviceTokenPushFile)
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state pushedDeviceTokenState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state.Accounts["uid-b"] = pushedDeviceTokenEntry{Token: "token-b", UpdatedAt: 1}
	updated, _ := json.Marshal(state)
	if err := os.WriteFile(statePath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	// Set must merge against disk (not the stale cache) and preserve uid-b.
	if err := SetPushedDeviceToken(dir, "token-c", "uid-c", 0); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var afterSet pushedDeviceTokenState
	if err := json.Unmarshal(raw, &afterSet); err != nil {
		t.Fatal(err)
	}
	for uid, want := range map[string]string{"uid-a": "token-a", "uid-b": "token-b", "uid-c": "token-c"} {
		if got := afterSet.Accounts[uid].Token; got != want {
			t.Fatalf("after Set %s = %q, want %q (state=%+v)", uid, got, want, afterSet)
		}
	}
	// Prime cache again, add uid-d externally, then clear global only.
	state = afterSet
	state.Global = &pushedDeviceTokenEntry{Token: "global-token", UpdatedAt: 1}
	updated, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	if token, _ := resolveDeviceTokenWithSource(dir, "cn", "uid-missing", ""); token != "global-token" {
		t.Fatalf("global token = %q", token)
	}
	state.Accounts["uid-d"] = pushedDeviceTokenEntry{Token: "token-d", UpdatedAt: 1}
	updated, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ClearPushedDeviceToken(dir, "", false); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var afterClear pushedDeviceTokenState
	if err := json.Unmarshal(raw, &afterClear); err != nil {
		t.Fatal(err)
	}
	if afterClear.Global != nil {
		t.Fatalf("global token was not cleared: %+v", afterClear.Global)
	}
	if got := afterClear.Accounts["uid-d"].Token; got != "token-d" {
		t.Fatalf("external uid-d update was lost on clear: %+v", afterClear.Accounts)
	}
}

func TestContextWindowIDStablePerConversationSeed(t *testing.T) {
	body := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	extract := func(seed string) string {
		t.Helper()
		out, err := chatBodyForProduct(body, productDesktop, Versions{}, seed)
		if err != nil {
			t.Fatal(err)
		}
		extra, _ := out["extra_vars"].(map[string]any)
		harness, _ := extra["harnessMetadata"].(string)
		var meta map[string]any
		if err := json.Unmarshal([]byte(harness), &meta); err != nil {
			t.Fatalf("harnessMetadata: %v", err)
		}
		id, _ := meta["contextWindowId"].(string)
		return id
	}
	first := extract("conv-1")
	again := extract("conv-1")
	other := extract("conv-2")
	if first == "" || first != again {
		t.Fatalf("contextWindowId not stable for same seed: %q vs %q", first, again)
	}
	if first == other {
		t.Fatalf("contextWindowId did not differ across seeds: %q", first)
	}
	shape := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !shape.MatchString(first) {
		t.Fatalf("contextWindowId = %q, want UUIDv7 shape", first)
	}
}

func TestChatContextWindowIDStableAcrossSameSession(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "u-ctx", realmIntl, map[string]any{"product": productDesktop})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	fake := &chatTestFake{body: ssePayload(chatChunk("ok", "stop"), "[DONE]")}
	provider.chatBaseURL = newChatTestServer(t, fake).URL

	request := func(sessionKey string) string {
		t.Helper()
		req := chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		req.SessionKey = sessionKey
		stream, err := provider.OpenChat(context.Background(), req)
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		drainChatFrames(t, stream)
		_ = stream.Close()
		calls := fake.snapshot()
		body := decodeChatBody(t, calls[len(calls)-1])
		extra, _ := body["extra_vars"].(map[string]any)
		harness, _ := extra["harnessMetadata"].(string)
		var meta map[string]any
		if err := json.Unmarshal([]byte(harness), &meta); err != nil {
			t.Fatalf("harnessMetadata: %v", err)
		}
		id, _ := meta["contextWindowId"].(string)
		return id
	}
	first := request("same-session")
	second := request("same-session")
	other := request("other-session")
	if first == "" || first != second {
		t.Fatalf("same session contextWindowId = %q then %q", first, second)
	}
	if first == other {
		t.Fatalf("different sessions shared contextWindowId %q", first)
	}
}

func TestDesktopChatCompatEnvOverridesPersistedSetting(t *testing.T) {
	old, had := os.LookupEnv("WB_DESKTOP_CHAT_COMPAT")
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("WB_DESKTOP_CHAT_COMPAT", old)
		} else {
			_ = os.Unsetenv("WB_DESKTOP_CHAT_COMPAT")
		}
	})
	_ = os.Unsetenv("WB_DESKTOP_CHAT_COMPAT")
	if !desktopChatCompatEffective(true) {
		t.Fatal("persisted true did not enable compat when env unset")
	}
	t.Setenv("WB_DESKTOP_CHAT_COMPAT", "0")
	if desktopChatCompatEffective(true) {
		t.Fatal("env 0 did not override persisted true")
	}
	headers := buildIdentityHeaders(IdentityOptions{
		Realm: realmIntl, Product: productDesktop, UID: "u-1", Token: "tok",
		DesktopCompat: true,
	})
	if headers.Get("X-Auth-Method") != "" || headers.Get("X-Stainless-Runtime") != "" {
		t.Fatalf("env 0 leaked compat headers: %v", headers)
	}
	t.Setenv("WB_DESKTOP_CHAT_COMPAT", "true")
	if desktopChatCompatEffective(true) {
		t.Fatal("only literal 1 should enable compat when env is set")
	}
	t.Setenv("WB_DESKTOP_CHAT_COMPAT", "1")
	if !desktopChatCompatEffective(false) {
		t.Fatal("env 1 did not enable compat")
	}
}

func TestOAuthLoginInjectsAndPersistsDeviceToken(t *testing.T) {
	provider := newOAuthTestProvider(t, realmCN)
	writeSettings(t, provider.AccountsDir(), map[string]any{
		"upstream": map[string]any{"device_token": "login-device-token"},
	})
	ResetDeviceTokenCache()
	upstream := &oauthUpstream{}
	fake := &oauthFake{handler: upstream.handler(t)}
	provider.oauthClient = fake

	start, err := provider.BeginOAuth(context.Background(), "CLI", "")
	if err != nil {
		t.Fatalf("BeginOAuth: %v", err)
	}
	if _, err := provider.PollOAuth(context.Background(), start.State); err != nil {
		t.Fatalf("pending PollOAuth: %v", err)
	}
	poll, err := provider.PollOAuth(context.Background(), start.State)
	if err != nil || poll.Status != "ok" {
		t.Fatalf("success PollOAuth = %+v, %v", poll, err)
	}
	calls := fake.snapshot()
	if len(calls) < 4 {
		t.Fatalf("OAuth calls = %d, want state/token/token/profile", len(calls))
	}
	for _, call := range calls {
		switch call.Path {
		case "/v2/plugin/auth/state", "/v2/plugin/auth/token":
			if got := call.Header.Get("X-Device-Token"); got != "login-device-token" {
				t.Fatalf("%s X-Device-Token = %q", call.Path, got)
			}
		case "/v2/plugin/login/account":
			if got := call.Header.Get("X-Device-Token"); got != "" {
				t.Fatalf("profile request leaked X-Device-Token = %q", got)
			}
		}
	}
	accounts, err := LoadAccounts(provider.AccountsDir())
	if err != nil || len(accounts) != 1 {
		t.Fatalf("LoadAccounts = %d, %v", len(accounts), err)
	}
	if got := authDeviceToken(accounts[0]); got != "login-device-token" {
		t.Fatalf("persisted deviceToken = %q", got)
	}
}

func TestOAuthLoginDeviceTokenRealmGateAndEnvOverride(t *testing.T) {
	// Intl is off by default: no token header.
	provider := newOAuthTestProvider(t, realmIntl)
	upstream := &oauthUpstream{tokenBody: `{"code":0,"data":{"accessToken":"` + testAccessToken(t) + `","refreshToken":"rt","expiresAt":4102444800000,"domain":"www.workbuddy.ai"}}`}
	fake := &oauthFake{handler: upstream.handler(t)}
	provider.oauthClient = fake
	start, err := provider.BeginOAuth(context.Background(), "CLI", "")
	if err != nil {
		t.Fatalf("BeginOAuth: %v", err)
	}
	calls := fake.snapshot()
	if got := calls[0].Header.Get("X-Device-Token"); got != "" {
		t.Fatalf("intl default sent device token %q", got)
	}
	if _, err := provider.PollOAuth(context.Background(), start.State); err != nil {
		t.Fatal(err)
	}
	// CN env override beats static config.
	cn := newOAuthTestProvider(t, realmCN)
	t.Setenv("CODEBUDDY_LOGIN_DEVICE_TOKEN", "env-login-token")
	writeSettings(t, cn.AccountsDir(), map[string]any{
		"upstream": map[string]any{"device_token": "static-login-token"},
	})
	ResetDeviceTokenCache()
	cnFake := &oauthFake{handler: upstream.handler(t)}
	cn.oauthClient = cnFake
	if _, err := cn.BeginOAuth(context.Background(), "CLI", ""); err != nil {
		t.Fatal(err)
	}
	if got := cnFake.snapshot()[0].Header.Get("X-Device-Token"); got != "env-login-token" {
		t.Fatalf("env login token = %q", got)
	}
}

func TestDesktopChatCompatTopLevelFallbackAndRealmSave(t *testing.T) {
	dir := t.TempDir()
	writePoolSettings(t, dir, map[string]any{"desktop_chat_compat": true})
	provider, _ := newPoolProvider(t, realmIntl, dir)
	if !provider.Config().DesktopChatCompat {
		t.Fatal("top-level desktop_chat_compat fallback not loaded")
	}
}

func TestDesktopChatCompatPersistedConfigSearchHeaders(t *testing.T) {
	dir := t.TempDir()
	provider, _ := newPoolProvider(t, realmIntl, dir)
	if err := provider.SaveSettings(context.Background(), map[string]any{"desktop_chat_compat": true}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	cfg := provider.Config()
	if !cfg.DesktopChatCompat {
		t.Fatal("desktop_chat_compat setting not loaded")
	}
	headers := provider.chatHeaders(Auth{UID: "u-1", AccessToken: "tok"}, productDesktop, "deepseek-v4.1-flash", "conv-1", "turn-1", "", "", cfg)
	if headers.Get("X-Auth-Method") != "bearer" || headers.Get("Origin") != "" {
		t.Fatalf("persisted compat headers = %v", headers)
	}
	if !strings.Contains(headers.Get("baggage"), "codebuddy.session_id=conv-1") {
		t.Fatalf("baggage = %q", headers.Get("baggage"))
	}
}
