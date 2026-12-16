package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuthLastAuthErrorRoundTripTruncatesAndPreservesUnknowns(t *testing.T) {
	dir := t.TempDir()
	longMessage := strings.Repeat("错", 600)
	auth := Auth{
		UID:             "auth-roundtrip",
		AccessToken:     "access-roundtrip",
		RefreshToken:    "refresh-roundtrip",
		Realm:           realmIntl,
		LastAuthError:   longMessage,
		LastAuthErrorAt: 1700000000.25,
		Extra: map[string]json.RawMessage{
			"futureField": json.RawMessage(`{"keep":true}`),
		},
	}
	saved, err := SaveAccount(dir, auth)
	if err != nil {
		t.Fatalf("SaveAccount: %v", err)
	}
	if got := len([]rune(saved.LastAuthError)); got != 500 {
		t.Fatalf("saved lastAuthError runes = %d, want 500", got)
	}
	if saved.LastAuthErrorAt != 1700000000.25 {
		t.Fatalf("saved lastAuthErrorAt = %v", saved.LastAuthErrorAt)
	}

	path := filepath.Join(dir, "auth-roundtrip.json")
	rawData, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved account: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rawData, &raw); err != nil {
		t.Fatalf("decode saved account: %v", err)
	}
	for _, key := range []string{"lastAuthError", "lastAuthErrorAt", "futureField"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("saved account missing %q: %s", key, rawData)
		}
	}

	reloaded, err := LoadAccount(path)
	if err != nil {
		t.Fatalf("LoadAccount: %v", err)
	}
	if got := len([]rune(reloaded.LastAuthError)); got != 500 {
		t.Fatalf("loaded lastAuthError runes = %d, want 500", got)
	}
	if reloaded.LastAuthErrorAt != 1700000000.25 {
		t.Fatalf("loaded lastAuthErrorAt = %v", reloaded.LastAuthErrorAt)
	}
	if reloaded.Extra["futureField"] == nil {
		t.Fatalf("unknown field was not preserved: %v", reloaded.Extra)
	}

	// Older account files without the new fields default to empty/zero and
	// expose null in the panel view.
	oldPath := filepath.Join(dir, "auth-legacy.json")
	oldData := `{"uid":"auth-legacy","accessToken":"access-legacy","refreshToken":"refresh-legacy","realm":"intl","futureField":{"keep":true}}`
	if err := os.WriteFile(oldPath, []byte(oldData), 0o600); err != nil {
		t.Fatalf("write legacy account: %v", err)
	}
	legacy, err := LoadAccount(oldPath)
	if err != nil {
		t.Fatalf("LoadAccount legacy: %v", err)
	}
	if legacy.LastAuthError != "" || legacy.LastAuthErrorAt != 0 {
		t.Fatalf("legacy auth error fields = %q / %v", legacy.LastAuthError, legacy.LastAuthErrorAt)
	}
	view := (&Account{Auth: legacy}).View()
	if view.LastAuthError != nil || view.LastAuthErrorAt != nil {
		t.Fatalf("legacy view auth error fields = %#v / %#v, want nil/nil", view.LastAuthError, view.LastAuthErrorAt)
	}
	if legacy.Extra["futureField"] == nil {
		t.Fatalf("legacy unknown field was not preserved: %v", legacy.Extra)
	}
}

func TestTokenRefresh401PersistsLastAuthErrorAndSuccessClears(t *testing.T) {
	now := fixedTokenNow()
	fake := &tokenTestFake{status: http.StatusUnauthorized, body: `{"msg":"rejected"}`}
	provider, pool, dir, _ := newTokenTestProvider(t, realmIntl, now, fake,
		tokenTestAccountSpec{UID: "auth401", Fields: map[string]any{
			"expiresAt": now.Add(-time.Minute).Unix(),
		}},
	)
	account := pool.Get("auth401")
	if err := provider.EnsureToken(context.Background(), account); err == nil {
		t.Fatal("401 refresh returned nil error")
	}

	account.mu.RLock()
	authErr := account.Auth.LastAuthError
	authAt := account.Auth.LastAuthErrorAt
	stateErr := account.State.LastError
	account.mu.RUnlock()
	if !strings.Contains(authErr, "401") {
		t.Fatalf("lastAuthError = %q, want HTTP 401 context", authErr)
	}
	if authAt != float64(now.Unix()) {
		t.Fatalf("lastAuthErrorAt = %v, want %v", authAt, float64(now.Unix()))
	}
	if stateErr == "" || stateErr != authErr {
		t.Fatalf("state lastError = %q, want preserved auth error %q", stateErr, authErr)
	}

	path := filepath.Join(dir, "auth401.json")
	reloaded, err := LoadAccount(path)
	if err != nil {
		t.Fatalf("LoadAccount: %v", err)
	}
	if reloaded.LastAuthError != authErr || reloaded.LastAuthErrorAt != authAt {
		t.Fatalf("persisted auth error = %q / %v, want %q / %v",
			reloaded.LastAuthError, reloaded.LastAuthErrorAt, authErr, authAt)
	}
	view := account.viewAt(now)
	if view.LastAuthError != authErr {
		t.Fatalf("view lastAuthError = %#v, want %q", view.LastAuthError, authErr)
	}
	if got, ok := view.LastAuthErrorAt.(int64); !ok || got != now.Unix() {
		t.Fatalf("view lastAuthErrorAt = %#v, want %d", view.LastAuthErrorAt, now.Unix())
	}
	if view.LastErrorDetail != nil {
		t.Fatalf("lastErrorDetail = %#v, want preserved null", view.LastErrorDetail)
	}

	fake.mu.Lock()
	fake.status = http.StatusOK
	fake.body = tokenSuccessBody("new-access", "new-refresh", now.Add(time.Hour))
	fake.mu.Unlock()
	if err := provider.ForceRefresh(context.Background(), account); err != nil {
		t.Fatalf("ForceRefresh success: %v", err)
	}
	account.mu.RLock()
	clearedErr := account.Auth.LastAuthError
	clearedAt := account.Auth.LastAuthErrorAt
	account.mu.RUnlock()
	if clearedErr != "" || clearedAt != 0 {
		t.Fatalf("successful refresh did not clear auth error: %q / %v", clearedErr, clearedAt)
	}
	reloaded, err = LoadAccount(path)
	if err != nil {
		t.Fatalf("LoadAccount after success: %v", err)
	}
	if reloaded.LastAuthError != "" || reloaded.LastAuthErrorAt != 0 {
		t.Fatalf("persisted auth error was not cleared: %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
	}
	view = account.viewAt(now)
	if view.LastAuthError != nil || view.LastAuthErrorAt != nil {
		t.Fatalf("view auth error after success = %#v / %#v, want nil/nil", view.LastAuthError, view.LastAuthErrorAt)
	}
}

func TestTokenRefreshRevokedInvalidGrantPersistsLastAuthError(t *testing.T) {
	now := fixedTokenNow()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "400 invalid_grant", status: http.StatusBadRequest, body: `{"error":"invalid_grant","error_description":"refresh token revoked"}`},
		{name: "200 invalid_grant", status: http.StatusOK, body: `{"error":"invalid_grant","error_description":"refresh_token_revoked"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &tokenTestFake{status: tc.status, body: tc.body}
			provider, pool, dir, _ := newTokenTestProvider(t, realmIntl, now, fake,
				tokenTestAccountSpec{UID: "revoked", Fields: map[string]any{
					"expiresAt": now.Add(-time.Minute).Unix(),
				}},
			)
			account := pool.Get("revoked")
			if err := provider.EnsureToken(context.Background(), account); err == nil {
				t.Fatal("revoked refresh returned nil error")
			}
			account.mu.RLock()
			authErr := account.Auth.LastAuthError
			authAt := account.Auth.LastAuthErrorAt
			expired := account.tokenExpired
			account.mu.RUnlock()
			if !strings.Contains(strings.ToLower(authErr), "invalid_grant") &&
				!strings.Contains(strings.ToLower(authErr), "revoked") {
				t.Fatalf("lastAuthError = %q, want revoked/invalid_grant context", authErr)
			}
			if authAt != float64(now.Unix()) {
				t.Fatalf("lastAuthErrorAt = %v, want %v", authAt, float64(now.Unix()))
			}
			if !expired {
				t.Fatal("revoked refresh did not mark token expired")
			}
			reloaded, err := LoadAccount(filepath.Join(dir, "revoked.json"))
			if err != nil {
				t.Fatalf("LoadAccount: %v", err)
			}
			if reloaded.LastAuthError != authErr || reloaded.LastAuthErrorAt != authAt {
				t.Fatalf("persisted revoked auth error = %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
			}
		})
	}
}

func TestPoolNoteSuccessClearsPersistedLastAuthError(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "recover-auth", realmIntl, map[string]any{
		"lastAuthError":   "登录已过期 (HTTP 401)",
		"lastAuthErrorAt": float64(fixedTokenNow().Unix()),
	})
	_, pool := newPoolProvider(t, realmIntl, dir)
	account := pool.Get("recover-auth")
	if account == nil {
		t.Fatal("recover-auth account missing")
	}
	if err := pool.NoteSuccess(account, "test-model"); err != nil {
		t.Fatalf("NoteSuccess: %v", err)
	}
	account.mu.RLock()
	authErr := account.Auth.LastAuthError
	authAt := account.Auth.LastAuthErrorAt
	account.mu.RUnlock()
	if authErr != "" || authAt != 0 {
		t.Fatalf("NoteSuccess did not clear auth error: %q / %v", authErr, authAt)
	}
	reloaded, err := LoadAccount(filepath.Join(dir, "recover-auth.json"))
	if err != nil {
		t.Fatalf("LoadAccount: %v", err)
	}
	if reloaded.LastAuthError != "" || reloaded.LastAuthErrorAt != 0 {
		t.Fatalf("NoteSuccess did not persist cleared auth error: %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
	}
}

func TestRecordAccountAuthErrorIgnoresStaleCredentialSnapshot(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "stale-clean", realmIntl, nil)
	writePoolAccount(t, dir, "stale-overwrite", realmIntl, nil)
	provider, pool := newPoolProvider(t, realmIntl, dir)

	t.Run("stale 401 after credential change does not create error", func(t *testing.T) {
		account := pool.Get("stale-clean")
		stale := tokenAccountSnapshotOf(account)
		if err := pool.mutateAccount("stale-clean", func(a *Account) {
			a.Auth.AccessToken = "new-access-clean"
			a.Auth.RefreshToken = "new-refresh-clean"
		}); err != nil {
			t.Fatalf("mutateAccount: %v", err)
		}
		provider.recordAccountAuthError(account, stale, "stale credential HTTP 401")
		account.mu.RLock()
		authErr := account.Auth.LastAuthError
		authAt := account.Auth.LastAuthErrorAt
		account.mu.RUnlock()
		if authErr != "" || authAt != 0 {
			t.Fatalf("stale snapshot wrote auth error: %q / %v", authErr, authAt)
		}
		reloaded, err := LoadAccount(filepath.Join(dir, "stale-clean.json"))
		if err != nil {
			t.Fatalf("LoadAccount: %v", err)
		}
		if reloaded.LastAuthError != "" || reloaded.LastAuthErrorAt != 0 {
			t.Fatalf("stale snapshot persisted auth error: %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
		}
	})

	t.Run("stale 401 does not overwrite newer credential diagnostic", func(t *testing.T) {
		account := pool.Get("stale-overwrite")
		stale := tokenAccountSnapshotOf(account)
		if err := pool.mutateAccount("stale-overwrite", func(a *Account) {
			a.Auth.AccessToken = "new-access-overwrite"
			a.Auth.RefreshToken = "new-refresh-overwrite"
		}); err != nil {
			t.Fatalf("mutateAccount: %v", err)
		}
		fresh := tokenAccountSnapshotOf(account)
		provider.recordAccountAuthError(account, fresh, "new credential HTTP 401")
		account.mu.RLock()
		wantErr := account.Auth.LastAuthError
		wantAt := account.Auth.LastAuthErrorAt
		account.mu.RUnlock()
		if wantErr != "new credential HTTP 401" || wantAt <= 0 {
			t.Fatalf("fresh snapshot diagnostic = %q / %v", wantErr, wantAt)
		}
		provider.recordAccountAuthError(account, stale, "stale credential HTTP 401")
		account.mu.RLock()
		gotErr := account.Auth.LastAuthError
		gotAt := account.Auth.LastAuthErrorAt
		account.mu.RUnlock()
		if gotErr != wantErr || gotAt != wantAt {
			t.Fatalf("stale snapshot overwrote diagnostic: %q / %v, want %q / %v", gotErr, gotAt, wantErr, wantAt)
		}
		reloaded, err := LoadAccount(filepath.Join(dir, "stale-overwrite.json"))
		if err != nil {
			t.Fatalf("LoadAccount: %v", err)
		}
		if reloaded.LastAuthError != wantErr || reloaded.LastAuthErrorAt != wantAt {
			t.Fatalf("stale snapshot overwrote persisted diagnostic: %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
		}
	})
}

func TestRoutesAccountsExposeLastAuthErrorAndClearOnRecovery(t *testing.T) {
	f := newWBRoutesFixture(t)
	wbRouteAddAccount(t, f.intl, "uid-auth-view", realmIntl, nil)
	f.intl.tokenBaseURL = f.server.URL

	rec := f.do(http.MethodGet, "/accounts?realm=intl", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial accounts status=%d body=%s", rec.Code, rec.Body)
	}
	row := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["accounts"])[0]
	if value, exists := row["lastAuthError"]; !exists || value != nil {
		t.Fatalf("initial lastAuthError = %#v (exists=%v), want nil", value, exists)
	}
	if value, exists := row["lastAuthErrorAt"]; !exists || value != nil {
		t.Fatalf("initial lastAuthErrorAt = %#v (exists=%v), want nil", value, exists)
	}

	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tokenRefreshPath {
			return http.StatusUnauthorized, map[string]any{"msg": "rejected"}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}
	rec = f.do(http.MethodPost, "/accounts/refresh", map[string]any{"uid": "uid-auth-view", "realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh 401 status=%d body=%s", rec.Code, rec.Body)
	}
	refreshRows := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(refreshRows) != 1 || refreshRows[0]["ok"] != false || wbRouteText(refreshRows[0]["error"]) == "" {
		t.Fatalf("refresh 401 results = %#v", refreshRows)
	}

	rec = f.do(http.MethodGet, "/accounts?realm=intl", nil)
	row = wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["accounts"])[0]
	authErr, ok := row["lastAuthError"].(string)
	if !ok || !strings.Contains(authErr, "401") {
		t.Fatalf("lastAuthError = %#v, want 401 string", row["lastAuthError"])
	}
	authAt, ok := row["lastAuthErrorAt"].(json.Number)
	if !ok {
		t.Fatalf("lastAuthErrorAt = %#v, want numeric epoch", row["lastAuthErrorAt"])
	}
	if got, err := authAt.Int64(); err != nil || got <= 0 {
		t.Fatalf("lastAuthErrorAt = %v (%v), want positive epoch", authAt, err)
	}
	reloaded, err := LoadAccount(filepath.Join(f.dir, "uid-auth-view.json"))
	if err != nil {
		t.Fatalf("LoadAccount: %v", err)
	}
	if reloaded.LastAuthError != authErr || reloaded.LastAuthErrorAt <= 0 {
		t.Fatalf("persisted auth error = %q / %v", reloaded.LastAuthError, reloaded.LastAuthErrorAt)
	}

	token := wbRouteToken(t, "uid-auth-view", realmIntl)
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tokenRefreshPath {
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"accessToken": token, "refreshToken": "rotated-view", "expiresAt": 4102444800000,
			}}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}
	rec = f.do(http.MethodPost, "/accounts/refresh", map[string]any{"uid": "uid-auth-view", "realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh recovery status=%d body=%s", rec.Code, rec.Body)
	}
	rec = f.do(http.MethodGet, "/accounts?realm=intl", nil)
	row = wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["accounts"])[0]
	if row["lastAuthError"] != nil || row["lastAuthErrorAt"] != nil {
		t.Fatalf("recovered auth fields = %#v / %#v, want nil/nil", row["lastAuthError"], row["lastAuthErrorAt"])
	}
}
