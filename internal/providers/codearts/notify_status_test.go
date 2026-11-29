package codearts

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func TestNotificationAccountsExposeLiveStateWithoutSecrets(t *testing.T) {
	dir := t.TempDir()
	writeTestAuth(t, dir, "notify-healthy", "")
	writeTestAuth(t, dir, "notify-cooling", "")
	writeTestAuth(t, dir, "notify-manual", "")

	store := config.New(filepath.Join(dir, "settings.json"))
	provider, err := NewWithStation(store, Mainland)
	if err != nil {
		t.Fatalf("NewWithStation: %v", err)
	}
	pool := provider.Pool()

	healthy := pool.Get("notify-healthy")
	if healthy == nil {
		t.Fatal("notify-healthy was not loaded")
	}
	healthy.SetInfo(accountInfo(25.5, 0))
	healthy.mu.Lock()
	secret := healthy.Auth.SecretAccessKey
	healthy.State.ErrCount = 3
	healthy.State.LastError = "quota call failed with " + secret
	healthy.mu.Unlock()

	cooling := pool.Get("notify-cooling")
	if cooling == nil {
		t.Fatal("notify-cooling was not loaded")
	}
	cooling.SetInfo(accountInfo(10, 0))
	cooling.mu.Lock()
	cooling.State.CoolUntil = unixSeconds(time.Now().Add(10 * time.Minute))
	cooling.mu.Unlock()

	if err := pool.Disable("notify-manual", "operator disabled"); err != nil {
		t.Fatalf("Disable notify-manual: %v", err)
	}

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatalf("NotificationAccounts: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("NotificationAccounts returned %d rows, want 3: %#v", len(rows), rows)
	}
	byUID := make(map[string]providers.NotificationAccount, len(rows))
	for _, row := range rows {
		byUID[row.UID] = row
	}

	healthyRow, ok := byUID["notify-healthy"]
	if !ok {
		t.Fatalf("healthy account missing: %#v", rows)
	}
	if healthyRow.Nickname != "User notify-healthy" {
		t.Fatalf("healthy nickname = %q", healthyRow.Nickname)
	}
	if healthyRow.Realm != ProviderRealm {
		t.Fatalf("healthy realm = %q", healthyRow.Realm)
	}
	if healthyRow.Disabled || healthyRow.ManualDisabled || healthyRow.Cooling {
		t.Fatalf("healthy flags = disabled:%v manual:%v cooling:%v",
			healthyRow.Disabled, healthyRow.ManualDisabled, healthyRow.Cooling)
	}
	if healthyRow.ConsecutiveErrors != 3 {
		t.Fatalf("healthy consecutive errors = %d", healthyRow.ConsecutiveErrors)
	}
	if strings.Contains(healthyRow.LastError, secret) {
		t.Fatalf("healthy last error leaked secret: %q", healthyRow.LastError)
	}
	if !strings.Contains(healthyRow.LastError, "<redacted>") {
		t.Fatalf("healthy last error was not redacted: %q", healthyRow.LastError)
	}
	if healthyRow.CreditsRemain != 25.5 || healthyRow.CreditsTotal != 100 {
		t.Fatalf("healthy credits = %v/%v", healthyRow.CreditsRemain, healthyRow.CreditsTotal)
	}

	coolingRow, ok := byUID["notify-cooling"]
	if !ok {
		t.Fatalf("cooling account missing: %#v", rows)
	}
	if coolingRow.Disabled || coolingRow.ManualDisabled || !coolingRow.Cooling {
		t.Fatalf("cooling flags = disabled:%v manual:%v cooling:%v",
			coolingRow.Disabled, coolingRow.ManualDisabled, coolingRow.Cooling)
	}
	if coolingRow.CreditsRemain != 10 || coolingRow.CreditsTotal != 100 {
		t.Fatalf("cooling credits = %v/%v", coolingRow.CreditsRemain, coolingRow.CreditsTotal)
	}

	manualRow, ok := byUID["notify-manual"]
	if !ok {
		t.Fatalf("manual account missing: %#v", rows)
	}
	if !manualRow.Disabled || !manualRow.ManualDisabled {
		t.Fatalf("manual flags = disabled:%v manual:%v",
			manualRow.Disabled, manualRow.ManualDisabled)
	}
	if manualRow.Reason != "operator disabled" || manualRow.LastError != "operator disabled" {
		t.Fatalf("manual reason/error = %q/%q", manualRow.Reason, manualRow.LastError)
	}

	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal notification accounts: %v", err)
	}
	for _, secret := range []string{
		"cloud-token-notify-",
		"secret-key-notify-",
		"refresh-token-notify-",
		"AK-notify-",
	} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("notification snapshot leaked %q: %s", secret, encoded)
		}
	}
}

func TestNotificationAccountsUseStationRealm(t *testing.T) {
	dir := t.TempDir()
	path, err := AuthPathForStation(dir, International, "notify-intl")
	if err != nil {
		t.Fatalf("AuthPathForStation: %v", err)
	}
	auth := Auth{
		UserID:        "notify-intl",
		UserName:      "Notify Intl",
		Station:       International.ID,
		SecurityToken: "security-notify-intl",
		Expiration:    time.Now().Add(time.Hour),
	}
	if err := SaveAuthForStation(path, auth, International); err != nil {
		t.Fatalf("SaveAuthForStation: %v", err)
	}

	store := config.New(filepath.Join(dir, "settings.json"))
	provider, err := NewWithStation(store, International)
	if err != nil {
		t.Fatalf("NewWithStation: %v", err)
	}

	rows, err := provider.NotificationAccounts(context.Background())
	if err != nil {
		t.Fatalf("NotificationAccounts: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("NotificationAccounts returned %d rows, want 1: %#v", len(rows), rows)
	}
	if rows[0].UID != "notify-intl" || rows[0].Realm != International.Realm {
		t.Fatalf("intl notification account = %#v", rows[0])
	}
}
