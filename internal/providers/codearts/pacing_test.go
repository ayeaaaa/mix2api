package codearts

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestCodeArtsCheckinAllShufflesAndDelaysBetweenCalls(t *testing.T) {
	fake := newCreditFake()
	provider, _ := newCreditsProvider(t, fake)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local)
	setCatalogNow(t, provider, now)
	for _, uid := range []string{"u1", "u2", "u3"} {
		addCreditsAccount(t, provider, uid)
		fake.setDelivery(uid, []any{})
	}
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	provider.pacingFloat64 = func() float64 { return 0.5 }
	provider.pacingIntN = func(int) int { return 0 }

	result, err := provider.CheckinAll(context.Background())
	if err != nil {
		t.Fatalf("CheckinAll: %v", err)
	}
	if len(result.Results) != 3 {
		t.Fatalf("results = %+v, want 3", result.Results)
	}
	if result.Results[0].UID != "u2" || result.Results[1].UID != "u3" || result.Results[2].UID != "u1" {
		t.Fatalf("shuffled order = %+v, want u2,u3,u1", result.Results)
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleeps = %v, want 2 delays between 3 calls", sleeps)
	}
	for _, delay := range sleeps {
		if delay != 1500*time.Millisecond {
			t.Fatalf("delay = %v, want 1.5s", delay)
		}
	}
}

func TestCodeArtsCheckinAllBusyAccountDoesNotDoubleDelay(t *testing.T) {
	fake := newCreditFake()
	provider, _ := newCreditsProvider(t, fake)
	setCatalogNow(t, provider, time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local))
	for _, uid := range []string{"a", "b", "c"} {
		addCreditsAccount(t, provider, uid)
		fake.setDelivery(uid, []any{})
	}
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	busy := provider.Pool().Get("b")
	busy.checkinMu.Lock()
	defer busy.checkinMu.Unlock()
	var sleeps []time.Duration
	provider.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	provider.pacingFloat64 = func() float64 { return 0.5 }
	// Preserve sorted a,b,c so the busy account sits between two active ones.
	provider.pacingIntN = func(n int) int { return n - 1 }

	result, err := provider.CheckinAll(context.Background())
	if err != nil {
		t.Fatalf("CheckinAll: %v", err)
	}
	if len(result.Results) != 3 || result.Results[1].UID != "b" ||
		result.Results[1].Message != creditCheckinBusyMessage {
		t.Fatalf("results = %+v, want busy b in the middle", result.Results)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 1.5s delay between a and c", sleeps)
	}
	if got := fake.callCount(creditDeliveryPath); got != 2 {
		t.Fatalf("delivery calls = %d, want 2 (busy b skipped)", got)
	}
}

func TestCodeArtsCheckinSingleUIDIsImmediate(t *testing.T) {
	fake := newCreditFake()
	provider, _ := newCreditsProvider(t, fake)
	setCatalogNow(t, provider, time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local))
	addCreditsAccount(t, provider, "u1")
	fake.setDelivery("u1", []any{})
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 10.0,
		checkinpacing.SettingKeyDelayMax: 20.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	if _, err := provider.Checkin(context.Background(), "u1"); err != nil {
		t.Fatalf("Checkin: %v", err)
	}
	if len(sleeps) != 0 {
		t.Fatalf("single uid checkin slept: %v", sleeps)
	}
}

func TestCodeArtsCheckinPendingSkipsDoneWithoutWaiting(t *testing.T) {
	fake := newCreditFake()
	provider, _ := newCreditsProvider(t, fake)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local)
	setCatalogNow(t, provider, now)
	for _, uid := range []string{"u1", "u2", "u3"} {
		addCreditsAccount(t, provider, uid)
		fake.setDelivery(uid, []any{})
	}
	done := provider.Pool().Get("u3")
	done.setCheckin(true, "ok", now)
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	provider.pacingFloat64 = func() float64 { return 0.5 }
	provider.pacingIntN = func(int) int { return 0 }

	result, err := provider.CheckinPending(context.Background())
	if err != nil {
		t.Fatalf("CheckinPending: %v", err)
	}
	if len(result.Results) != 2 {
		t.Fatalf("results = %+v, want only 2 pending", result.Results)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 1.5s delay", sleeps)
	}
}

func TestCodeArtsCheckinAllCancelDuringPause(t *testing.T) {
	fake := newCreditFake()
	provider, _ := newCreditsProvider(t, fake)
	setCatalogNow(t, provider, time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local))
	for _, uid := range []string{"u1", "u2"} {
		addCreditsAccount(t, provider, uid)
		fake.setDelivery(uid, []any{})
	}
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	provider.pacingIntN = func(int) int { return 0 }
	started := make(chan struct{})
	provider.pacingSleep = func(ctx context.Context, _ time.Duration) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := provider.CheckinAll(ctx)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("checkin batch never reached the inter-account pause")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckinAll error = %v, want context.Canceled", err)
	}
	if got := fake.callCount(creditDeliveryPath); got != 1 {
		t.Fatalf("delivery calls after cancellation = %d, want 1", got)
	}
}

func TestCodeArtsKeepaliveShufflesAndDelaysOnlyDueRefreshes(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	fake, _ := newTokenRefreshFake(t)
	manager := newTokenTestManager(t, now)
	pool, dir := tokenTestPool(t,
		tokenTestAuth("u1", now.Add(-time.Minute)),
		tokenTestAuth("u2", now.Add(-time.Minute)),
		tokenTestAuth("u3", now.Add(-time.Minute)),
		tokenTestAuth("u4", now.Add(2*time.Hour)),
	)
	manager.pool = pool
	manager.store = config.New(filepath.Join(dir, "settings.json"))
	if _, err := manager.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	fake.payload = func(form url.Values) map[string]any {
		refresh := form.Get("refresh_token")
		uid := strings.TrimSuffix(strings.TrimPrefix(refresh, "refresh-"), "-old")
		return tokenTestPayload(uid, "refresh-"+uid+"-new", now.Add(time.Hour))
	}
	var sleeps []time.Duration
	manager.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	manager.pacingFloat64 = func() float64 { return 0.5 }
	manager.pacingIntN = func(int) int { return 0 }

	refreshed, err := manager.Keepalive(context.Background())
	if err != nil {
		t.Fatalf("Keepalive: %v", err)
	}
	if refreshed != 3 {
		t.Fatalf("refreshed = %d, want 3", refreshed)
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleeps = %v, want 2 delays between 3 due refreshes", sleeps)
	}
	for _, delay := range sleeps {
		if delay != 1500*time.Millisecond {
			t.Fatalf("delay = %v, want 1.5s", delay)
		}
	}
}

func TestCodeArtsCheckinJobHourlyJitter(t *testing.T) {
	fake := newCreditFake()
	provider, job, _ := newCheckinJobFixture(t, fake)
	enableCodeArtsAutoCheckin(t, provider, true)
	if _, err := provider.store.Merge(map[string]any{
		"schedule":                            map[string]any{"checkin": []any{9}},
		checkinpacing.SettingKeyJitterMinutes: 30,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.applySettings(); err != nil {
		t.Fatal(err)
	}

	var day time.Time
	var expected int
	for offset := 0; offset < 90; offset++ {
		candidate := time.Date(2026, 11, 1+offset, 0, 0, 0, 0, time.Local)
		h9 := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 9, 0, 0, 0, time.Local)
		expected = (&checkinpacing.JitterCache{}).Minute(h9, 30)
		if expected > 0 {
			day = candidate
			break
		}
	}
	if day.IsZero() {
		t.Fatal("could not find a deterministic jitter day")
	}
	at := func(hour, minute int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, time.Local)
	}
	setCatalogNow(t, provider, at(9, 0))
	if job.Due(at(9, 0)) {
		t.Fatal("job due at 09:00 before its jitter minute")
	}
	if got := job.NextRun(at(8, 0)); !got.Equal(at(9, expected)) {
		t.Fatalf("NextRun = %v, want %v", got, at(9, expected))
	}
	setCatalogNow(t, provider, at(9, expected))
	if !job.Due(at(9, expected)) {
		t.Fatalf("job not due at deterministic 09:%02d", expected)
	}

	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyJitterMinutes: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if !job.Due(at(9, 0)) {
		t.Fatal("job not due at 09:00 after jitter reset to 0")
	}

	// An explicit HH:MM checkin_time is not an hour slot and stays exact.
	if _, err := provider.store.Merge(map[string]any{
		"schedule":                            map[string]any{"checkin_time": "09:15"},
		checkinpacing.SettingKeyJitterMinutes: 30,
	}); err != nil {
		t.Fatal(err)
	}
	if job.Due(at(9, 14)) {
		t.Fatal("explicit 09:15 slot fired early")
	}
	if !job.Due(at(9, 15)) {
		t.Fatal("explicit 09:15 slot was jittered")
	}
	if got := job.NextRun(at(9, 0)); !got.Equal(at(9, 15)) {
		t.Fatalf("explicit slot NextRun = %v, want 09:15", got)
	}
}
