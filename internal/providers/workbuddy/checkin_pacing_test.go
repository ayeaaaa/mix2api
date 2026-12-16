package workbuddy

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func newWorkBuddyPacingProvider(t *testing.T, now time.Time, uids ...string) (*Provider, *taskTestUpstream) {
	t.Helper()
	dir := t.TempDir()
	for _, uid := range uids {
		writeTaskAccount(t, dir, uid, realmCN, nil)
	}
	var checkinPosts int
	fake, server := newTaskTestUpstream(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case creditsCheckinPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"today_checked_in": false,
			}}
		case creditsSummaryPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"IsPaidUser": false, "Packages": []any{},
			}}
		case "/v2/billing/meter/daily-checkin":
			checkinPosts++
			return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	})
	provider, _ := setupTaskProvider(t, realmCN, dir, server.URL)
	provider.tasksNow = func() time.Time { return now }
	return provider, fake
}

func TestWorkBuddyCheckinAllShufflesAndDelaysBetweenCalls(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local)
	provider, fake := newWorkBuddyPacingProvider(t, now, "a", "b", "c", "d")
	// d already completed today locally: it must be skipped without a pause.
	account := provider.Pool().Get("d")
	account.mu.Lock()
	account.Auth.LastCheckin = now.Format(tasksTimeLayout)
	account.mu.Unlock()
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	provider.tasksRandFloat = func() float64 { return 0.5 }
	provider.tasksRandInt = func(int) int { return 0 }

	results, err := provider.CheckinAll(context.Background())
	if err != nil {
		t.Fatalf("CheckinAll: %v", err)
	}
	if len(results) != 4 {
		t.Fatalf("results = %+v, want 4", results)
	}
	if results[0].UID == "a" {
		t.Fatalf("pending accounts were not shuffled: %+v", results)
	}
	posts := 0
	for _, call := range fake.snapshot() {
		if call.Path == "/v2/billing/meter/daily-checkin" {
			posts++
		}
	}
	if posts != 3 {
		t.Fatalf("checkin posts = %d, want 3", posts)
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

func TestWorkBuddyCheckinAllBusyAccountDoesNotDoubleDelay(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local)
	provider, fake := newWorkBuddyPacingProvider(t, now, "a", "b", "c")
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	busy := provider.Pool().Get("b")
	busy.taskMu.Lock()
	defer busy.taskMu.Unlock()
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	provider.tasksRandFloat = func() float64 { return 0.5 }
	// Preserve the sorted order a,b,c so the busy account sits between two
	// active accounts.
	provider.tasksRandInt = func(n int) int { return n - 1 }

	results, err := provider.CheckinAll(context.Background())
	if err != nil {
		t.Fatalf("CheckinAll: %v", err)
	}
	if len(results) != 3 || !results[1].Busy {
		t.Fatalf("results = %+v, want busy middle account", results)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 1.5s delay between a and c", sleeps)
	}
	posts := 0
	for _, call := range fake.snapshot() {
		if call.Path == "/v2/billing/meter/daily-checkin" {
			posts++
		}
	}
	if posts != 2 {
		t.Fatalf("checkin posts = %d, want 2 (busy b skipped)", posts)
	}
}

func TestWorkBuddyCheckinSingleUIDIsImmediate(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local)
	provider, _ := newWorkBuddyPacingProvider(t, now, "a", "b")
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 10.0,
		checkinpacing.SettingKeyDelayMax: 20.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	if _, err := provider.Checkin(context.Background(), "a"); err != nil {
		t.Fatalf("Checkin: %v", err)
	}
	if len(sleeps) != 0 {
		t.Fatalf("single uid checkin slept: %v", sleeps)
	}
}

func TestWorkBuddyCheckinAllCancelDuringPause(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local)
	provider, fake := newWorkBuddyPacingProvider(t, now, "a", "b")
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	provider.tasksRandInt = func(int) int { return 0 }
	started := make(chan struct{})
	provider.tasksSleepContext = func(ctx context.Context, _ time.Duration) error {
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
	posts := 0
	for _, call := range fake.snapshot() {
		if call.Path == "/v2/billing/meter/daily-checkin" {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("checkin posts after cancellation = %d, want 1", posts)
	}
}

func TestWorkBuddyKeepaliveShufflesAndDelaysOnlyDueRefreshes(t *testing.T) {
	now := fixedTokenNow()
	fake := &tokenTestFake{body: tokenSuccessBody("new-access", "new-refresh", now.Add(time.Hour))}
	provider, _, dir, _ := newTokenTestProvider(t, realmCN, now, fake,
		tokenTestAccountSpec{UID: "a-due", Fields: map[string]any{"expiresAt": now.Add(-time.Minute).Unix()}},
		tokenTestAccountSpec{UID: "b-due", Fields: map[string]any{"expiresAt": now.Add(-time.Minute).Unix()}},
		tokenTestAccountSpec{UID: "c-due", Fields: map[string]any{"expiresAt": now.Add(-time.Minute).Unix()}},
		tokenTestAccountSpec{UID: "z-future", Fields: map[string]any{"expiresAt": now.Add(49 * time.Hour).Unix()}},
	)
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	provider.store = store
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	provider.tasksRandFloat = func() float64 { return 0.5 }
	provider.tasksRandInt = func(int) int { return 0 }

	result, err := provider.Keepalive(context.Background())
	if err != nil {
		t.Fatalf("Keepalive: %v", err)
	}
	if result.Refreshed != 3 {
		t.Fatalf("refreshed = %d, want 3", result.Refreshed)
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
