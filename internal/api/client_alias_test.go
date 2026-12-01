package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/keys"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
)

func aliasTestServer(t *testing.T, enabled bool) *Server {
	t.Helper()
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{"claude_aliases_enabled": enabled}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	return &Server{settings: settings.New(settings.Service{Store: store, AccountsDir: dir})}
}

func TestClaudeAliasTarget(t *testing.T) {
	cases := map[string]string{
		"claude-opus-4-5":      "deepseek-v4-pro",
		"claude-sonnet-4-5":    "deepseek-v4.1-flash",
		"claude-haiku-4-5":     "deepseek-v4.1-flash",
		"deepseek-v4-pro":      "",
		"claude-unknown-model": "",
	}
	for model, want := range cases {
		if got := claudeAliasTarget(model); got != want {
			t.Errorf("claudeAliasTarget(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestApplyClientModelAlias(t *testing.T) {
	ref := modelRef{Raw: "claude-sonnet-4-5", Upstream: "claude-sonnet-4-5", Canonical: "claude-sonnet-4-5"}
	got := aliasTestServer(t, true).applyClientModelAlias(ref)
	if got.Upstream != "deepseek-v4.1-flash" || got.Canonical != "deepseek-v4.1-flash" {
		t.Fatalf("alias target = %#v", got)
	}
	if got.Client != "claude-sonnet-4-5" || !got.Alias || got.Requested() != "deepseek-v4.1-flash" {
		t.Fatalf("alias metadata = %#v requested=%q", got, got.Requested())
	}
	disabled := aliasTestServer(t, false).applyClientModelAlias(ref)
	if disabled.Alias || disabled.Upstream != "claude-sonnet-4-5" {
		t.Fatalf("disabled alias changed ref: %#v", disabled)
	}
	qualified := aliasTestServer(t, true).applyClientModelAlias(modelRef{
		Raw: "intl/claude-opus-4-5", Exit: "intl", Upstream: "claude-opus-4-5",
		Canonical: "intl/claude-opus-4-5", Qualified: true,
	})
	if qualified.Upstream != "deepseek-v4-pro" || qualified.Canonical != "intl/deepseek-v4-pro" {
		t.Fatalf("qualified alias = %#v", qualified)
	}
	if qualified.Requested() != "intl/deepseek-v4-pro" {
		t.Fatalf("qualified requested = %q", qualified.Requested())
	}
}

func TestKeyAllowListAcceptsClaudeAlias(t *testing.T) {
	server := aliasTestServer(t, true)
	entry := &keys.Entry{Models: []string{"claude-sonnet-4-5"}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r = r.WithContext(context.WithValue(r.Context(), keyEntryContextKey{}, entry))
	ref := modelRef{
		Raw:       "claude-sonnet-4-5",
		Client:    "claude-sonnet-4-5",
		Canonical: "deepseek-v4.1-flash",
		Upstream:  "deepseek-v4.1-flash",
		Alias:     true,
	}
	if failure := server.keyModelFailureForRef(r, ref); failure != nil {
		t.Fatalf("alias rejected: %#v", failure)
	}
}
