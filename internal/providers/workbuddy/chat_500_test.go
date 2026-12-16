package workbuddy

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type scheduled500Refresh struct {
	delay time.Duration
	fn    func()
}

func install500ScheduleHook(provider *Provider) *[]scheduled500Refresh {
	var mu sync.Mutex
	var calls []scheduled500Refresh
	provider.token500After = func(delay time.Duration, fn func()) {
		mu.Lock()
		calls = append(calls, scheduled500Refresh{delay: delay, fn: fn})
		mu.Unlock()
	}
	return &calls
}

func TestChat500NoBusinessCodeRotatesWithoutAccountPenaltyAndSchedulesRefresh(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "a-500", realmIntl, map[string]any{
		"product":   productDesktop,
		"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
	})
	writeChatAccount(t, dir, "b-500", realmIntl, map[string]any{
		"product":   productDesktop,
		"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	calls := install500ScheduleHook(provider)
	fake := &chatTestFake{respond: func(r *http.Request, _ []byte) (int, http.Header, []byte) {
		if strings.Contains(r.Header.Get("Authorization"), "access-a-500") {
			return 500, http.Header{"Content-Type": []string{"application/json"}},
				[]byte(`{"error":{"message":"upstream exploded"}}`)
		}
		return 200, http.Header{"Content-Type": []string{"text/event-stream"}},
			[]byte(ssePayload(chatChunk("ok", "stop"), "[DONE]"))
	}}
	provider.chatBaseURL = newChatTestServer(t, fake).URL

	stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()

	if got := len(fake.snapshot()); got != 2 {
		t.Fatalf("calls = %d, want rotation from a-500 to b-500", got)
	}
	account := accountByUID(t, provider.Pool(), "a-500")
	account.mu.RLock()
	state := account.State
	tokenExpired := account.tokenExpired
	account.mu.RUnlock()
	if state.ErrCount != 0 || !state.CoolUntil.IsZero() || state.LastError != "" || tokenExpired {
		t.Fatalf("500 without business code penalized account: state=%+v tokenExpired=%v", state, tokenExpired)
	}
	if got := len(*calls); got != 1 {
		t.Fatalf("scheduled refreshes = %d, want 1", got)
	}
	if (*calls)[0].delay != 60*time.Second {
		t.Fatalf("refresh delay = %v, want 60s", (*calls)[0].delay)
	}
	if provider.schedule500TokenRefresh(account) {
		t.Fatal("second schedule inside the dedup window was accepted")
	}
	if got := len(*calls); got != 1 {
		t.Fatalf("duplicate 500 scheduled another refresh: %d", got)
	}
}

func TestChat500WithBusinessCodeKeepsErrorAccounting(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "top-level code", body: `{"code":11129,"message":"business failure"}`},
		{name: "nested code", body: `{"error":{"code":"11129","message":"business failure"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeChatAccount(t, dir, "a-500-code", realmIntl, map[string]any{
				"product":   productDesktop,
				"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
			})
			writeChatAccount(t, dir, "b-500-code", realmIntl, map[string]any{
				"product":   productDesktop,
				"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
			})
			provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
			calls := install500ScheduleHook(provider)
			fake := &chatTestFake{respond: func(r *http.Request, _ []byte) (int, http.Header, []byte) {
				if strings.Contains(r.Header.Get("Authorization"), "access-a-500-code") {
					return 500, http.Header{"Content-Type": []string{"application/json"}}, []byte(tc.body)
				}
				return 200, http.Header{"Content-Type": []string{"text/event-stream"}},
					[]byte(ssePayload(chatChunk("ok", "stop"), "[DONE]"))
			}}
			provider.chatBaseURL = newChatTestServer(t, fake).URL

			stream, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
				"model":    "deepseek-v4.1-flash",
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}))
			if err != nil {
				t.Fatalf("OpenChat: %v", err)
			}
			defer stream.Close()

			account := accountByUID(t, provider.Pool(), "a-500-code")
			account.mu.RLock()
			state := account.State
			account.mu.RUnlock()
			if state.ErrCount == 0 || state.LastError == "" {
				t.Fatalf("500 with business code did not record account error: %+v", state)
			}
			if got := len(*calls); got != 0 {
				t.Fatalf("500 with business code scheduled refresh: %d", got)
			}
		})
	}
}

func TestSchedule500TokenRefreshDedupWindow(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	writeChatAccount(t, dir, "dedup-500", realmIntl, map[string]any{
		"product":   productDesktop,
		"expiresAt": now.Add(4 * time.Hour).Unix(),
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	provider.tokenNow = func() time.Time { return now }
	calls := install500ScheduleHook(provider)
	account := accountByUID(t, provider.Pool(), "dedup-500")

	if !provider.schedule500TokenRefresh(account) {
		t.Fatal("first schedule was skipped")
	}
	if provider.schedule500TokenRefresh(account) {
		t.Fatal("duplicate schedule inside window was accepted")
	}
	if got := len(*calls); got != 1 {
		t.Fatalf("scheduled callbacks = %d, want 1", got)
	}
	now = now.Add(59 * time.Second)
	if provider.schedule500TokenRefresh(account) {
		t.Fatal("schedule before 60 seconds was accepted")
	}
	now = now.Add(1 * time.Second)
	if !provider.schedule500TokenRefresh(account) {
		t.Fatal("schedule after 60 seconds was skipped")
	}
	if got := len(*calls); got != 2 {
		t.Fatalf("scheduled callbacks after window = %d, want 2", got)
	}
}

func TestSchedule500TokenRefreshRechecksEligibilityAtCallback(t *testing.T) {
	now := fixedTokenNow()
	cases := []struct {
		name   string
		mutate func(t *testing.T, provider *Provider, pool *Pool, account *Account)
	}{
		{
			name: "revoked during delay",
			mutate: func(t *testing.T, provider *Provider, pool *Pool, account *Account) {
				account.mu.Lock()
				account.Auth.LastAuthError = "workbuddy: token refresh rejected (refresh token revoked / invalid_grant); sign in again"
				account.mu.Unlock()
			},
		},
		{
			name: "removed during delay",
			mutate: func(t *testing.T, provider *Provider, pool *Pool, account *Account) {
				if err := pool.Remove(account.UID()); err != nil {
					t.Fatalf("Remove: %v", err)
				}
			},
		},
		{
			name: "refresh token cleared during delay",
			mutate: func(t *testing.T, provider *Provider, pool *Pool, account *Account) {
				account.mu.Lock()
				account.Auth.RefreshToken = ""
				account.mu.Unlock()
			},
		},
		{
			name: "credential replaced during delay",
			mutate: func(t *testing.T, provider *Provider, pool *Pool, account *Account) {
				account.mu.Lock()
				account.Auth.AccessToken = "replaced-access"
				account.Auth.RefreshToken = "replaced-refresh"
				account.mu.Unlock()
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &tokenTestFake{body: tokenSuccessBody("refreshed-access", "refreshed-refresh", now.Add(time.Hour))}
			provider, pool, _, _ := newTokenTestProvider(t, realmIntl, now, fake,
				tokenTestAccountSpec{UID: "delayed-500", Fields: map[string]any{
					"product":   productDesktop,
					"expiresAt": now.Add(4 * time.Hour).Unix(),
				}},
			)
			calls := install500ScheduleHook(provider)
			account := pool.Get("delayed-500")
			if !provider.schedule500TokenRefresh(account) {
				t.Fatal("schedule was skipped")
			}
			if got := len(*calls); got != 1 {
				t.Fatalf("scheduled callbacks = %d, want 1", got)
			}
			tc.mutate(t, provider, pool, account)
			(*calls)[0].fn()
			if got := len(fake.snapshot()); got != 0 {
				t.Fatalf("callback refreshed an ineligible account: %d calls", got)
			}
			account.mu.RLock()
			access := account.Auth.AccessToken
			refresh := account.Auth.RefreshToken
			account.mu.RUnlock()
			if strings.Contains(access, "refreshed") || strings.Contains(refresh, "refreshed") {
				t.Fatalf("callback applied a refresh: %q/%q", access, refresh)
			}
		})
	}
}

func TestSchedule500TokenRefreshSkipsNonRefreshableAccounts(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		realm  string
		fields map[string]any
	}{
		{
			name:  "api key",
			realm: realmCN,
			fields: map[string]any{
				"accessToken":  "ck_static.secret",
				"refreshToken": "refresh-api-key",
				"apiKey":       true,
				"product":      productDesktop,
				"expiresAt":    now.Add(4 * time.Hour).Unix(),
			},
		},
		{
			name: "missing refresh token",
			fields: map[string]any{
				"refreshToken": "",
				"product":      productDesktop,
				"expiresAt":    now.Add(4 * time.Hour).Unix(),
			},
		},
		{
			name: "revoked last auth error",
			fields: map[string]any{
				"lastAuthError":   "workbuddy: token refresh rejected (refresh token revoked / invalid_grant); sign in again",
				"lastAuthErrorAt": now.Unix(),
				"product":         productDesktop,
				"expiresAt":       now.Add(4 * time.Hour).Unix(),
			},
		},
		{
			name: "revoked extra flag",
			fields: map[string]any{
				"refreshRevoked": true,
				"product":        productDesktop,
				"expiresAt":      now.Add(4 * time.Hour).Unix(),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			realm := tc.realm
			if realm == "" {
				realm = realmIntl
			}
			dir := t.TempDir()
			writeChatAccount(t, dir, "skip-500", realm, tc.fields)
			provider := setupChatProvider(t, realm, dir, map[string]any{})
			provider.tokenNow = func() time.Time { return now }
			calls := install500ScheduleHook(provider)
			account := accountByUID(t, provider.Pool(), "skip-500")
			if provider.schedule500TokenRefresh(account) {
				t.Fatal("non-refreshable account was scheduled")
			}
			if got := len(*calls); got != 0 {
				t.Fatalf("scheduled callbacks = %d, want 0", got)
			}
		})
	}
	if provider, _ := setupChatProviderNilAccount(t); provider.schedule500TokenRefresh(nil) {
		t.Fatal("nil account was scheduled")
	}
}

func setupChatProviderNilAccount(t *testing.T) (*Provider, *Pool) {
	t.Helper()
	dir := t.TempDir()
	writeChatAccount(t, dir, "nil-500", realmIntl, map[string]any{
		"product":   productDesktop,
		"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	return provider, provider.Pool()
}

func TestSchedule500TokenRefreshCallbackPersistsSuccessAndRevoked(t *testing.T) {
	now := fixedTokenNow()
	t.Run("success persists rotated token", func(t *testing.T) {
		fake := &tokenTestFake{body: tokenSuccessBody("new-access", "new-refresh", now.Add(time.Hour))}
		provider, pool, dir, _ := newTokenTestProvider(t, realmIntl, now, fake,
			tokenTestAccountSpec{UID: "ok-500", Fields: map[string]any{
				"product":   productDesktop,
				"expiresAt": now.Add(4 * time.Hour).Unix(),
			}},
		)
		calls := install500ScheduleHook(provider)
		account := pool.Get("ok-500")
		if !provider.schedule500TokenRefresh(account) {
			t.Fatal("schedule was skipped")
		}
		if got := len(*calls); got != 1 {
			t.Fatalf("scheduled callbacks = %d, want 1", got)
		}
		(*calls)[0].fn()
		if got := len(fake.snapshot()); got != 1 {
			t.Fatalf("refresh calls = %d, want 1", got)
		}
		account.mu.RLock()
		access := account.Auth.AccessToken
		refresh := account.Auth.RefreshToken
		account.mu.RUnlock()
		if access != "new-access" || refresh != "new-refresh" {
			t.Fatalf("refreshed token = %q/%q", access, refresh)
		}
		reloaded, err := LoadAccount(filepath.Join(dir, "ok-500.json"))
		if err != nil {
			t.Fatalf("LoadAccount: %v", err)
		}
		if reloaded.AccessToken != "new-access" || reloaded.RefreshToken != "new-refresh" {
			t.Fatalf("persisted token = %q/%q", reloaded.AccessToken, reloaded.RefreshToken)
		}
	})

	t.Run("revoked persists auth error", func(t *testing.T) {
		fake := &tokenTestFake{status: http.StatusBadRequest,
			body: `{"error":"invalid_grant","error_description":"refresh token revoked"}`}
		provider, pool, dir, _ := newTokenTestProvider(t, realmIntl, now, fake,
			tokenTestAccountSpec{UID: "revoked-500", Fields: map[string]any{
				"product":   productDesktop,
				"expiresAt": now.Add(4 * time.Hour).Unix(),
			}},
		)
		calls := install500ScheduleHook(provider)
		account := pool.Get("revoked-500")
		if !provider.schedule500TokenRefresh(account) {
			t.Fatal("schedule was skipped")
		}
		(*calls)[0].fn()
		account.mu.RLock()
		authErr := account.Auth.LastAuthError
		expired := account.tokenExpired
		account.mu.RUnlock()
		if !strings.Contains(strings.ToLower(authErr), "invalid_grant") || !expired {
			t.Fatalf("revoked refresh state: authErr=%q expired=%v", authErr, expired)
		}
		reloaded, err := LoadAccount(filepath.Join(dir, "revoked-500.json"))
		if err != nil {
			t.Fatalf("LoadAccount: %v", err)
		}
		if reloaded.LastAuthError != authErr || reloaded.LastAuthErrorAt != float64(now.Unix()) {
			t.Fatalf("persisted revoked auth error = %q/%v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
		}
		if provider.schedule500TokenRefresh(account) {
			t.Fatal("revoked account was scheduled again")
		}
	})
}

func TestChat500NoBusinessCodeStillFailsWhenEveryAccountFails(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "only-500", realmIntl, map[string]any{
		"product":   productDesktop,
		"expiresAt": time.Now().Add(4 * time.Hour).Unix(),
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	calls := install500ScheduleHook(provider)
	fake := &chatTestFake{respond: func(*http.Request, []byte) (int, http.Header, []byte) {
		return 500, http.Header{"Content-Type": []string{"application/json"}},
			[]byte(`{"error":{"message":"upstream down"}}`)
	}}
	provider.chatBaseURL = newChatTestServer(t, fake).URL
	_, err := provider.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err == nil {
		t.Fatal("OpenChat unexpectedly succeeded")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus() != http.StatusBadGateway {
		t.Fatalf("error = %v, want 502", err)
	}
	if got := len(*calls); got != 1 {
		t.Fatalf("single-account 500 scheduled %d refreshes, want 1", got)
	}
	account := accountByUID(t, provider.Pool(), "only-500")
	account.mu.RLock()
	state := account.State
	account.mu.RUnlock()
	if state.ErrCount != 0 || !state.CoolUntil.IsZero() {
		t.Fatalf("single-account 500 penalized account: %+v", state)
	}
}
