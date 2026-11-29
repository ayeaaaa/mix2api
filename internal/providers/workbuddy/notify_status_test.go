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
