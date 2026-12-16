package raccoon

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func TestRaccoonDailyActiveBatchShufflesAndDelaysBetweenCalls(t *testing.T) {
	fixture := newPointsFixture(t, "u1", "u2", "u3")
	clearDailyGrantBills(fixture.fake)
	if _, err := fixture.p.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	fixture.p.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	fixture.p.pacingFloat64 = func() float64 { return 0.5 }
	fixture.p.pacingIntN = func(int) int { return 0 }

	summary, err := fixture.p.DailyActive(context.Background(), "", false)
	if err != nil {
		t.Fatalf("DailyActive batch: %v", err)
	}
	if len(summary.Results) != 3 || summary.Checked != 3 {
		t.Fatalf("summary = %+v, want 3 checked", summary)
	}
	if summary.Results[0].UID != "u2" || summary.Results[1].UID != "u3" || summary.Results[2].UID != "u1" {
		t.Fatalf("shuffled order = %+v, want u2,u3,u1", summary.Results)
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

func TestRaccoonDailyActiveSingleUIDIsImmediate(t *testing.T) {
	fixture := newPointsFixture(t, "solo")
	clearDailyGrantBills(fixture.fake)
	if _, err := fixture.p.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 10.0,
		checkinpacing.SettingKeyDelayMax: 20.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	fixture.p.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	if _, err := fixture.p.DailyActive(context.Background(), "solo", false); err != nil {
		t.Fatalf("DailyActive single: %v", err)
	}
	if len(sleeps) != 0 {
		t.Fatalf("single uid daily active slept: %v", sleeps)
	}
}

func TestRaccoonDailyActiveBatchSkipsDisabledWithoutWaiting(t *testing.T) {
	fixture := newPointsFixture(t, "u1", "u2", "u3", "u-off")
	if err := fixture.p.Disable("u-off", "test"); err != nil {
		t.Fatal(err)
	}
	clearDailyGrantBills(fixture.fake)
	if _, err := fixture.p.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	fixture.p.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	fixture.p.pacingFloat64 = func() float64 { return 0.5 }
	fixture.p.pacingIntN = func(int) int { return 0 }

	summary, err := fixture.p.DailyActive(context.Background(), "", false)
	if err != nil {
		t.Fatalf("DailyActive batch: %v", err)
	}
	if len(summary.Results) != 4 || summary.Checked != 3 {
		t.Fatalf("summary = %+v, want 4 results and 3 checked", summary)
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleeps = %v, want 2 delays between 3 active calls (disabled skipped)", sleeps)
	}
}

func TestRaccoonDailyActiveBatchCancelDuringPause(t *testing.T) {
	fixture := newPointsFixture(t, "u1", "u2")
	clearDailyGrantBills(fixture.fake)
	if _, err := fixture.p.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	fixture.p.pacingIntN = func(int) int { return 0 }
	started := make(chan struct{})
	fixture.p.pacingSleep = func(ctx context.Context, _ time.Duration) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := fixture.p.DailyActive(ctx, "", false)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("daily active batch never reached the inter-account pause")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("DailyActive error = %v, want context.Canceled", err)
	}
	if fixture.fake.settingCalls != 1 {
		t.Fatalf("setting calls after cancellation = %d, want 1", fixture.fake.settingCalls)
	}
}

func TestRaccoonKeepaliveShufflesAndDelaysDueRefreshes(t *testing.T) {
	f := newRoutesFixtureFor(t, "pu-keep1", -10*time.Second)
	f.importFlat(t, f.uid, f.token, map[string]any{"refresh_token": "refresh-" + f.uid})
	for _, uid := range []string{"pu-keep2", "pu-keep3"} {
		token := makeUnsignedJWTNoT(uid, f.now.Add(-10*time.Second))
		f.fake.allow(token)
		rec := f.do(http.MethodPost, "/raccoon/accounts/import", map[string]any{
			"access_token":    token,
			"refresh_token":   "refresh-" + uid,
			"office_identity": "personal",
			"office_org_name": "Keep " + uid,
		}, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("import %s status=%d body=%s", uid, rec.Code, rec.Body)
		}
	}
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	f.p.pool.pacingSleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	f.p.pool.pacingFloat64 = func() float64 { return 0.5 }
	f.p.pool.pacingIntN = func(int) int { return 0 }

	result, err := f.p.keepalive(context.Background())
	if err != nil {
		t.Fatalf("keepalive: %v", err)
	}
	if got := routeInt(result["refreshed"]); got != 3 {
		t.Fatalf("refreshed = %d, want 3; result=%#v", got, result)
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleeps = %v, want 2 delays between 3 due refreshes", sleeps)
	}
	for _, delay := range sleeps {
		if delay != 1500*time.Millisecond {
			t.Fatalf("delay = %v, want 1.5s", delay)
		}
	}
	errorsList, _ := result["errors"].([]string)
	if len(errorsList) != 0 {
		t.Fatalf("keepalive errors = %v", errorsList)
	}
}

func TestRaccoonDailyActiveJobFixedHourJitter(t *testing.T) {
	oldRandom := dailyActiveRandomMinute
	dailyActiveRandomMinute = func() int { return 30 }
	t.Cleanup(func() { dailyActiveRandomMinute = oldRandom })

	fixture := newRoutesFixture(t)
	fixture.importFlat(t, fixture.uid, fixture.token, nil)
	if _, err := SaveConfig(fixture.store, map[string]any{
		"enabled": true, "daily_active": true, "daily_active_time": "09:00",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Merge(map[string]any{
		checkinpacing.SettingKeyJitterMinutes: 30,
	}); err != nil {
		t.Fatal(err)
	}
	var day time.Time
	var expected int
	for offset := 0; offset < 90; offset++ {
		candidate := time.Date(fixture.now.Year(), fixture.now.Month(), fixture.now.Day()+offset, 0, 0, 0, 0, fixture.now.Location())
		h9 := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 9, 0, 0, 0, candidate.Location())
		expected = (&checkinpacing.JitterCache{}).Minute(h9, 30)
		if expected > 0 {
			day = candidate
			break
		}
	}
	if day.IsZero() {
		t.Fatal("could not find a deterministic jitter day")
	}
	job := &dailyActiveJob{provider: fixture.p}
	fixture.now = time.Date(day.Year(), day.Month(), day.Day(), 9, 0, 0, 0, day.Location())
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if points, _ := fixture.p.pool.Get(fixture.uid).View().DailyActive.(map[string]any); len(points) != 0 {
		t.Fatalf("daily_active ran at 09:00 before jitter minute %d: %#v", expected, points)
	}
	fixture.now = time.Date(day.Year(), day.Month(), day.Day(), 9, expected, 0, 0, day.Location())
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, _ := fixture.p.pool.Get(fixture.uid).View().DailyActive.(map[string]any)
	if state["ok"] != true || testInt(state["points"]) != 300 {
		t.Fatalf("daily_active at 09:%02d = %#v", expected, state)
	}
}
