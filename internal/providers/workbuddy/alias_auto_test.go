package workbuddy

import (
	"context"
	"net/http"
	"testing"
)

func TestProviderIntlModelAliasAutoFollowsLiveCatalog(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "auto")
	dir := t.TempDir()
	writeChatAccount(t, dir, "alias-auto", realmIntl, map[string]any{
		"product": productDesktop, "platform": "CLI",
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})

	// Review Focus 5: no live state yet — keep the legacy -sg fallback so a
	// cold process never sends an id the live catalog may not have.
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash-sg" {
		t.Fatalf("cold-start alias = %q, want -sg fallback", got)
	}

	// Review Focus 1: live catalog advertises the original (case-insensitive),
	// even when it is paid again — presence, not price, drives the decision.
	provider.setLiveModelIDs([]string{"DeepSeek-V4.1-FLASH", "hy3"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("live original alias = %q, want original", got)
	}

	// Review Focus 2: original absent, only -sg exists — fall back.
	provider.setLiveModelIDs([]string{"deepseek-v4.1-flash-sg"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash-sg" {
		t.Fatalf("-sg-only alias = %q, want -sg", got)
	}

	// Unrelated models pass through untouched.
	if got := provider.resolveIntlModelAlias("glm-5.3"); got != "glm-5.3" {
		t.Fatalf("unrelated alias = %q", got)
	}

	// Force mode ignores the live set entirely.
	t.Setenv("WB_INTL_MODEL_ALIAS", "1")
	provider.setLiveModelIDs([]string{"deepseek-v4.1-flash"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash-sg" {
		t.Fatalf("forced alias = %q, want -sg", got)
	}

	// Disabled mode ignores the live set entirely.
	t.Setenv("WB_INTL_MODEL_ALIAS", "0")
	provider.setLiveModelIDs([]string{"deepseek-v4.1-flash-sg"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("disabled alias = %q, want original", got)
	}
}

func TestProviderIntlModelAliasAutoNeverRewritesCN(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "auto")
	dir := t.TempDir()
	writeChatAccount(t, dir, "alias-cn", realmCN, map[string]any{
		"product": productDesktop, "platform": "CLI",
	})
	provider := setupChatProvider(t, realmCN, dir, map[string]any{})
	provider.setLiveModelIDs([]string{"deepseek-v4.1-flash-sg"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("cn alias = %q, want original", got)
	}
}

func TestCatalogRemoteFetchFeedsAutoAlias(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "auto")
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "alias-remote",
		"accessToken": "token-alias-remote",
		"realm":       realmIntl,
	})
	payload := catalogPayload([]string{"deepseek-v4.1-flash", "deepseek-v4.1-flash-sg", "hy3"}, map[string]map[string]any{
		"deepseek-v4.1-flash":    {"credits": "x0.00"},
		"deepseek-v4.1-flash-sg": {"credits": "x0.11"},
		"hy3":                    {"credits": "x0.00"},
	}, nil)
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, payload), nil
	})

	if _, err := provider.Models(context.Background(), true); err != nil {
		t.Fatalf("Models: %v", err)
	}
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("remote-fed alias = %q, want original", got)
	}
	if got := provider.resolveIntlModelAlias("glm-5.3"); got != "glm-5.3" {
		t.Fatalf("unrelated alias = %q", got)
	}
}

func TestCatalogRemoteDelistedBaseFallsBackToSG(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "auto")
	provider, _ := newCatalogProvider(t, realmIntl, nil, map[string]any{
		"uid":         "delisted-remote",
		"accessToken": "token-delisted-remote",
		"realm":       realmIntl,
	})
	payload := catalogPayload([]string{"deepseek-v4.1-flash-sg", "hy3"}, map[string]map[string]any{
		"deepseek-v4.1-flash-sg": {"credits": "x0.11"},
		"hy3":                    {"credits": "x0.00"},
	}, nil)
	provider.catalogDoer = catalogDoerFunc(func(context.Context, *http.Request, string) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, payload), nil
	})

	if _, err := provider.Models(context.Background(), true); err != nil {
		t.Fatalf("Models: %v", err)
	}
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash-sg" {
		t.Fatalf("delisted base alias = %q, want -sg", got)
	}
}

func TestUnsetEnvDefaultsToAuto(t *testing.T) {
	t.Setenv("WB_INTL_MODEL_ALIAS", "")
	dir := t.TempDir()
	writeChatAccount(t, dir, "alias-default", realmIntl, map[string]any{
		"product": productDesktop, "platform": "CLI",
	})
	provider := setupChatProvider(t, realmIntl, dir, map[string]any{})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash-sg" {
		t.Fatalf("unset-env cold alias = %q, want -sg (auto fallback)", got)
	}
	provider.setLiveModelIDs([]string{"deepseek-v4.1-flash"})
	if got := provider.resolveIntlModelAlias("deepseek-v4.1-flash"); got != "deepseek-v4.1-flash" {
		t.Fatalf("unset-env live alias = %q, want original (auto)", got)
	}
}
