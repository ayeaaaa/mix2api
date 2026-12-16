package workbuddy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func TestJobsCheckinBusyAccountDoesNotDoubleDelay(t *testing.T) {
	f := newJobsFixture(t)
	for _, uid := range []string{"a", "b", "c"} {
		f.addTaskAccount(t, uid, true, true, false)
	}
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	busy := f.cn.Pool().Get("b")
	busy.taskMu.Lock()
	defer busy.taskMu.Unlock()
	var sleeps []time.Duration
	for _, provider := range []*Provider{f.intl, f.cn} {
		provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
		provider.tasksRandFloat = func() float64 { return 0.5 }
		provider.tasksRandInt = func(n int) int { return n - 1 }
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("RunForce: %v", err)
	}
	if report.Succeeded != 2 || report.Skipped != 1 {
		t.Fatalf("report = %+v, want 2 succeeded and 1 busy skipped", report)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 1.5s delay between a and c", sleeps)
	}
	if got := f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin"); got != 2 {
		t.Fatalf("checkin posts = %d, want 2 (busy b skipped)", got)
	}
}

func TestJobsHourlyJitterDeterministicAndSettingReset(t *testing.T) {
	f := newJobsFixture(t)
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyJitterMinutes: 30,
	}); err != nil {
		t.Fatal(err)
	}
	jobs := jobsByName(t, f.intl)
	checkin := jobs["workbuddy-checkin"]
	keepalive := jobs["workbuddy-keepalive"]
	daily := jobs["workbuddy-daily-activity"]

	var day time.Time
	var expected9, expected22 int
	for offset := 0; offset < 90; offset++ {
		candidate := time.Date(2026, 11, 1+offset, 0, 0, 0, 0, time.Local)
		h9 := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 9, 0, 0, 0, time.Local)
		h22 := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 22, 0, 0, 0, time.Local)
		expected9 = (&checkinpacing.JitterCache{}).Minute(h9, 30)
		expected22 = (&checkinpacing.JitterCache{}).Minute(h22, 30)
		if expected9 > 0 && expected22 > 0 {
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

	if checkin.Due(at(9, 0)) {
		t.Fatal("checkin due at 09:00 before its jitter minute")
	}
	if checkin.Due(at(9, expected9-1)) {
		t.Fatal("checkin due one minute before its jitter minute")
	}
	if !checkin.Due(at(9, expected9)) {
		t.Fatalf("checkin not due at deterministic 09:%02d", expected9)
	}
	if got := checkin.NextRun(at(8, 0)); !got.Equal(at(9, expected9)) {
		t.Fatalf("checkin NextRun = %v, want %v", got, at(9, expected9))
	}
	if keepalive.Due(at(22, 0)) {
		t.Fatal("keepalive due at 22:00 before its jitter minute")
	}
	if !keepalive.Due(at(22, expected22)) {
		t.Fatalf("keepalive not due at deterministic 22:%02d", expected22)
	}
	if got := keepalive.NextRun(at(8, 0)); !got.Equal(at(22, expected22)) {
		t.Fatalf("keepalive NextRun = %v, want %v", got, at(22, expected22))
	}
	if got := daily.NextRun(at(8, 0)); !got.Equal(at(9, 0)) {
		t.Fatalf("daily activity NextRun = %v, want unjittered 09:00", got)
	}

	// Setting changes clear the per-day/hour cache: jitter 0 returns to the
	// exact hour and the same job is due at 09:00.
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyJitterMinutes: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if !checkin.Due(at(9, 0)) {
		t.Fatal("checkin not due at 09:00 after jitter reset to 0")
	}
	if got := checkin.NextRun(at(8, 0)); !got.Equal(at(9, 0)) {
		t.Fatalf("checkin NextRun after reset = %v, want 09:00", got)
	}
	if got := keepalive.NextRun(at(8, 0)); !got.Equal(at(22, 0)) {
		t.Fatalf("keepalive NextRun after reset = %v, want 22:00", got)
	}
}
