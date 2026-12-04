package workbuddy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestNotificationAccountsExposeLiveStateWithoutSecrets(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "notify-healthy", realmIntl, map[string]any{
		"nickname": "Notify Healthy",
		"domain":   "notify.example.test",
		"credits": map[string]any{
			"remain": 42.5,
			"size":   120.0,
		},
	})
	writePoolAccount(t, dir, "notify-expired", realmIntl, map[string]any{
		"nickname": "Notify Expired",
	})
	writePoolAccount(t, dir, "notify-manual", realmIntl, map[string]any{
		"nickname": "Notify Manual",
	})
	writePoolAccount(t, dir, "notify-cooling", realmIntl, map[string]any{
		"nickname": "Notify Cooling",
	})

	provider, pool := newPoolProvider(t, realmIntl, dir)

	expired := pool.Get("notify-expired")
	if expired == nil {
		t.Fatal("notify-expired was not loaded")
	}
	expired.mu.Lock()
	refreshToken := expired.Auth.RefreshToken
	expired.tokenExpired = true
	expired.State.LastError = "token refresh failed for " + refreshToken
	expired.State.ErrCount = 2
	expired.mu.Unlock()

	if err := pool.Disable("notify-manual", "operator disabled"); err != nil {
		t.Fatalf("Disable notify-manual: %v", err)
	}

	cooling := pool.Get("notify-cooling")
	if cooling == nil {
		t.Fatal("notify-cooling was not loaded")
	}
	cooling.mu.Lock()
	cooling.State.CoolUntil = time.Now().Add(10 * time.Minute)
	cooling.mu.Unlock()

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatalf("NotificationAccounts: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("NotificationAccounts returned %d rows, want 4: %#v", len(rows), rows)
	}
	byUID := make(map[string]providers.NotificationAccount, len(rows))
	for _, row := range rows {
		byUID[row.UID] = row
	}

	healthy, ok := byUID["notify-healthy"]
	if !ok {
		t.Fatalf("healthy account missing: %#v", rows)
	}
	if healthy.Nickname != "Notify Healthy" {
		t.Fatalf("healthy nickname = %q", healthy.Nickname)
	}
	if healthy.Realm != realmIntl {
		t.Fatalf("healthy realm = %q", healthy.Realm)
	}
	if healthy.Domain != "notify.example.test" {
		t.Fatalf("healthy domain = %q", healthy.Domain)
	}
	if healthy.Disabled || healthy.ManualDisabled || healthy.Cooling {
		t.Fatalf("healthy flags = disabled:%v manual:%v cooling:%v",
			healthy.Disabled, healthy.ManualDisabled, healthy.Cooling)
	}
	if healthy.TokenExpired || !healthy.HasRefreshToken {
		t.Fatalf("healthy token state = expired:%v refresh:%v",
			healthy.TokenExpired, healthy.HasRefreshToken)
	}
	if healthy.ConsecutiveErrors != 0 || healthy.LastError != "" {
		t.Fatalf("healthy error state = %d/%q", healthy.ConsecutiveErrors, healthy.LastError)
	}
	if healthy.CreditsRemain != 42.5 || healthy.CreditsTotal != 120 {
		t.Fatalf("healthy credits = %v/%v", healthy.CreditsRemain, healthy.CreditsTotal)
	}

	expiredRow, ok := byUID["notify-expired"]
	if !ok {
		t.Fatalf("expired account missing: %#v", rows)
	}
	if !expiredRow.TokenExpired || !expiredRow.HasRefreshToken {
		t.Fatalf("expired token state = expired:%v refresh:%v",
			expiredRow.TokenExpired, expiredRow.HasRefreshToken)
	}
	if expiredRow.ConsecutiveErrors != 2 {
		t.Fatalf("expired consecutive errors = %d", expiredRow.ConsecutiveErrors)
	}
	if strings.Contains(expiredRow.LastError, refreshToken) {
		t.Fatalf("expired last error leaked refresh token: %q", expiredRow.LastError)
	}
	if !strings.Contains(expiredRow.LastError, "<redacted>") {
		t.Fatalf("expired last error was not redacted: %q", expiredRow.LastError)
	}

	manual, ok := byUID["notify-manual"]
	if !ok {
		t.Fatalf("manual account missing: %#v", rows)
	}
	if !manual.Disabled || !manual.ManualDisabled || manual.Cooling {
		t.Fatalf("manual flags = disabled:%v manual:%v cooling:%v",
			manual.Disabled, manual.ManualDisabled, manual.Cooling)
	}
	if manual.Reason != "operator disabled" || manual.LastError != "operator disabled" {
		t.Fatalf("manual reason/error = %q/%q", manual.Reason, manual.LastError)
	}

	cool, ok := byUID["notify-cooling"]
	if !ok {
		t.Fatalf("cooling account missing: %#v", rows)
	}
	if cool.Disabled || cool.ManualDisabled || !cool.Cooling {
		t.Fatalf("cooling flags = disabled:%v manual:%v cooling:%v",
			cool.Disabled, cool.ManualDisabled, cool.Cooling)
	}

	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal notification accounts: %v", err)
	}
	for _, secret := range []string{"access-notify-", "refresh-notify-"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("notification snapshot leaked %q: %s", secret, encoded)
		}
	}
}

func TestNotificationAccountsExpiresOldTransientError(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "old-error", realmIntl, map[string]any{"nickname": "Old Error"})
	provider, pool := newPoolProvider(t, realmIntl, dir)
	account := pool.Get("old-error")
	if account == nil {
		t.Fatal("old-error missing")
	}
	account.mu.Lock()
	account.State.ErrCount = 1
	account.State.LastError = "WorkBuddy upstream network request failed"
	account.State.LastErrorAt = time.Now().Add(-11 * time.Minute)
	account.mu.Unlock()

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0].ConsecutiveErrors != 0 || rows[0].LastError != "" {
		t.Fatalf("old transient error not expired: %#v", rows[0])
	}
}

func TestNotificationAccountsKeepsRecentErrorAndCooling(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "recent-error", realmIntl, map[string]any{"nickname": "Recent"})
	writePoolAccount(t, dir, "cooling-error", realmIntl, map[string]any{"nickname": "Cooling"})
	provider, pool := newPoolProvider(t, realmIntl, dir)
	now := time.Now()
	recent := pool.Get("recent-error")
	recent.mu.Lock()
	recent.State.ErrCount = 1
	recent.State.LastError = "upstream 500"
	recent.State.LastErrorAt = now.Add(-time.Minute)
	recent.mu.Unlock()
	cooling := pool.Get("cooling-error")
	cooling.mu.Lock()
	cooling.State.ErrCount = 1
	cooling.State.LastError = "upstream 500"
	cooling.State.LastErrorAt = now.Add(-11 * time.Minute)
	cooling.State.CoolUntil = now.Add(5 * time.Minute)
	cooling.mu.Unlock()

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byUID := map[string]providers.NotificationAccount{}
	for _, row := range rows {
		byUID[row.UID] = row
	}
	if got := byUID["recent-error"]; got.ConsecutiveErrors != 1 || got.LastError == "" {
		t.Fatalf("recent error lost: %#v", got)
	}
	if got := byUID["cooling-error"]; !got.Cooling || got.ConsecutiveErrors != 1 || got.LastError == "" {
		t.Fatalf("cooling error cleared: %#v", got)
	}
}

func TestNotificationAccountsKeepsTokenTerminalError(t *testing.T) {
	dir := t.TempDir()
	writePoolAccount(t, dir, "token-terminal", realmIntl, map[string]any{"nickname": "Token Terminal"})
	provider, pool := newPoolProvider(t, realmIntl, dir)
	account := pool.Get("token-terminal")
	if account == nil {
		t.Fatal("token-terminal missing")
	}
	account.mu.Lock()
	account.tokenExpired = true
	account.State.ErrCount = 1
	account.State.LastError = "workbuddy: token refresh failed: expired"
	account.State.LastErrorAt = time.Now().Add(-11 * time.Minute)
	account.mu.Unlock()

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	row := rows[0]
	if !row.TokenExpired || row.ConsecutiveErrors != 1 || row.LastError == "" {
		t.Fatalf("token terminal state was expired as transient: %#v", row)
	}
}
