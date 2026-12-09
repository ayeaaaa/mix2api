package workbuddy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
