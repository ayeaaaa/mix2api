package workbuddy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestOpenAgenticSearchUsesPoolAndStreamsSSE(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		io.WriteString(w, "event: done\ndata: {\"synthesis\":{\"content\":\"ok [a](https://a.test/1)\"}}\n\n")
	}))
	defer server.Close()
	provider, pool := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmIntl,
	})
	provider.searchBaseURL = server.URL
	stream, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{
		Query: "weather", Realm: realmIntl,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Body)
	_ = stream.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != agenticSearchPath {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.HasPrefix(gotAuth, "Bearer token-u1") {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if !strings.Contains(string(body), "synthesis") {
		t.Fatalf("body = %q", body)
	}
	if len(pool.Accounts()) != 1 || pool.Accounts()[0].State.CoolUntil.After(time.Now()) {
		t.Fatalf("account cooled after success: %#v", pool.Accounts()[0].State)
	}
}

func TestOpenAgenticSearch429CoolsAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer server.Close()
	provider, pool := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmIntl,
	})
	provider.searchBaseURL = server.URL
	_, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
	if err == nil {
		t.Fatal("expected a 429 error")
	}
	account := pool.Accounts()[0]
	if !account.State.CoolUntil.After(time.Now()) {
		t.Fatalf("429 did not cool the account: %#v", account.State)
	}
	account.mu.RLock()
	active := account.State.ActiveConcurrent
	account.mu.RUnlock()
	if active != 0 {
		t.Fatalf("429 leaked admission slot: %d", active)
	}
}

func TestOpenAgenticSearch5xxDoesNotDisableAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failed", http.StatusBadGateway)
	}))
	defer server.Close()
	provider, pool := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmIntl,
	})
	provider.searchBaseURL = server.URL
	_, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
	if err == nil {
		t.Fatal("expected a 5xx error")
	}
	account := pool.Accounts()[0]
	if account.State.Disabled {
		t.Fatalf("5xx disabled the account: %#v", account.State)
	}
	if account.State.ErrCount != 1 {
		t.Fatalf("5xx error count = %d", account.State.ErrCount)
	}
	account.mu.RLock()
	active := account.State.ActiveConcurrent
	account.mu.RUnlock()
	if active != 0 {
		t.Fatalf("5xx leaked admission slot: %d", active)
	}
}

func TestAgenticExcludedAccounts(t *testing.T) {
	_, pool := newCatalogProvider(t, realmIntl, nil,
		map[string]any{"uid": "u1", "realm": realmIntl},
		map[string]any{"uid": "u2", "realm": realmIntl},
	)
	exclude := agenticExcludedAccounts(pool, []string{"u2"})
	if exclude["u1"] != true || exclude["u2"] {
		t.Fatalf("exclude = %#v", exclude)
	}
	if got := agenticExcludedAccounts(pool, nil); len(got) != 0 {
		t.Fatalf("empty allow-list excluded accounts: %#v", got)
	}
}

type searchDoerFunc func(ctx context.Context, req *http.Request, proxy string) (*http.Response, error)

func (f searchDoerFunc) Do(ctx context.Context, req *http.Request, proxy string) (*http.Response, error) {
	return f(ctx, req, proxy)
}

func searchSSEResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenAgenticSearchCancellationDoesNotBurnAccount(t *testing.T) {
	provider, pool := newCatalogProvider(t, realmIntl, nil,
		map[string]any{
			"uid":         "u1",
			"accessToken": "token-u1",
			"realm":       realmIntl,
			"expiresAt":   time.Now().Add(time.Hour).Unix(),
		},
		map[string]any{
			"uid":         "u2",
			"accessToken": "token-u2",
			"realm":       realmIntl,
			"expiresAt":   time.Now().Add(time.Hour).Unix(),
		},
	)
	var calls int32
	provider.searchBaseURL = "https://search.test"
	provider.searchDoer = searchDoerFunc(func(ctx context.Context, req *http.Request, proxy string) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := provider.OpenAgenticSearch(ctx, providers.AgenticSearchRequest{Query: "weather"}); err == nil {
		t.Fatal("expected a cancellation error")
	}
	for _, account := range pool.Accounts() {
		account.mu.RLock()
		errCount := account.State.ErrCount
		coolUntil := account.State.CoolUntil
		active := account.State.ActiveConcurrent
		account.mu.RUnlock()
		if errCount != 0 {
			t.Fatalf("cancelled search incremented ErrCount for %s: %d", account.UID(), errCount)
		}
		if !coolUntil.IsZero() {
			t.Fatalf("cancelled search cooled %s: %v", account.UID(), coolUntil)
		}
		if active != 0 {
			t.Fatalf("cancelled search leaked admission slot for %s: %d", account.UID(), active)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("cancelled search retried another account: calls = %d", got)
	}
}

func TestOpenAgenticSearchPreservesModelWindows(t *testing.T) {
	provider, pool := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmIntl,
		"expiresAt":   time.Now().Add(time.Hour).Unix(),
	})
	account := pool.Accounts()[0]
	if err := pool.NoteModelError(account, "model-x", "quota exhausted", time.Hour); err != nil {
		t.Fatal(err)
	}
	provider.searchBaseURL = "https://search.test"
	provider.searchDoer = searchDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return searchSSEResponse("event: done\ndata: {\"synthesis\":{\"content\":\"ok\"}}\n\n"), nil
	})
	stream, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Body.Close()
	if !account.modelCooling("model-x", time.Now()) {
		t.Fatal("search success cleared a per-model cooldown window")
	}
	if account.State.ErrCount != 0 || !account.State.CoolUntil.IsZero() {
		t.Fatalf("account state not cleared: %#v", account.State)
	}
}

func TestOpenAgenticSearchCNDeviceTokenAndRequestedWith(t *testing.T) {
	resetDeviceTokenCache()
	t.Cleanup(resetDeviceTokenCache)
	provider, _ := newCatalogProvider(t, realmCN, map[string]any{
		"upstream": map[string]any{"device_token": "dev-cn"},
	}, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmCN,
		"expiresAt":   time.Now().Add(time.Hour).Unix(),
	})
	var gotDeviceToken, gotRequestedWith string
	provider.searchBaseURL = "https://search.test"
	provider.searchDoer = searchDoerFunc(func(_ context.Context, req *http.Request, _ string) (*http.Response, error) {
		gotDeviceToken = req.Header.Get("X-Device-Token")
		gotRequestedWith = req.Header.Get("X-Requested-With")
		return searchSSEResponse("event: done\ndata: {\"synthesis\":{\"content\":\"ok\"}}\n\n"), nil
	})
	stream, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Body.Close()
	if gotDeviceToken != "dev-cn" {
		t.Fatalf("X-Device-Token = %q", gotDeviceToken)
	}
	if gotRequestedWith != "XMLHttpRequest" {
		t.Fatalf("X-Requested-With = %q", gotRequestedWith)
	}
}

func TestOpenAgenticSearchHoldsAndReleasesAdmissionSlot(t *testing.T) {
	provider, pool := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "u1",
		"accessToken": "token-u1",
		"realm":       realmIntl,
		"expiresAt":   time.Now().Add(time.Hour).Unix(),
	})
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	provider.searchBaseURL = "https://search.test"
	provider.searchDoer = searchDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		started <- struct{}{}
		<-release
		return searchSSEResponse("event: done\ndata: {\"synthesis\":{\"content\":\"ok\"}}\n\n"), nil
	})
	type result struct {
		stream providers.AgenticSearchStream
		err    error
	}
	done := make(chan result, 1)
	go func() {
		stream, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
		done <- result{stream: stream, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("search did not reach the fake doer")
	}
	account := pool.Accounts()[0]
	account.mu.RLock()
	active := account.State.ActiveConcurrent
	account.mu.RUnlock()
	if active != 1 {
		t.Fatalf("ActiveConcurrent during search = %d, want 1", active)
	}
	close(release)
	outcome := <-done
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	account.mu.RLock()
	active = account.State.ActiveConcurrent
	account.mu.RUnlock()
	if active != 1 {
		t.Fatalf("admission slot released before stream close: %d", active)
	}
	_ = outcome.stream.Body.Close()
	account.mu.RLock()
	active = account.State.ActiveConcurrent
	account.mu.RUnlock()
	if active != 0 {
		t.Fatalf("admission slot not released on stream close: %d", active)
	}
}

func TestOpenAgenticSearchRefreshesTokenBeforeDispatch(t *testing.T) {
	now := fixedTokenNow()
	tokenFake := &tokenTestFake{body: tokenSuccessBody("new-access", "new-refresh", now.Add(time.Hour))}
	provider, _, _, _ := newTokenTestProvider(t, realmIntl, now, tokenFake,
		tokenTestAccountSpec{UID: "u1", Fields: map[string]any{
			"expiresAt":    now.Add(-time.Minute).Unix(),
			"refreshToken": "old-refresh",
		}},
	)
	var gotAuth string
	provider.searchBaseURL = "https://search.test"
	provider.searchDoer = searchDoerFunc(func(_ context.Context, req *http.Request, _ string) (*http.Response, error) {
		gotAuth = req.Header.Get("Authorization")
		return searchSSEResponse("event: done\ndata: {\"synthesis\":{\"content\":\"ok\"}}\n\n"), nil
	})
	stream, err := provider.OpenAgenticSearch(context.Background(), providers.AgenticSearchRequest{Query: "weather"})
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Body.Close()
	if calls := tokenFake.snapshot(); len(calls) != 1 {
		t.Fatalf("token refresh calls = %d, want 1", len(calls))
	}
	if gotAuth != "Bearer new-access" {
		t.Fatalf("search Authorization = %q, want refreshed token", gotAuth)
	}
}
