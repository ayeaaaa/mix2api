package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// monitorProviderStub is a provider that contributes only account snapshots.
type monitorProviderStub struct {
	id       string
	realm    string
	accounts []providers.NotificationAccount
	calls    int
}

var _ providers.NotificationAccountProvider = (*monitorProviderStub)(nil)

func (p *monitorProviderStub) ID() string    { return p.id }
func (p *monitorProviderStub) Realm() string { return p.realm }
func (p *monitorProviderStub) Overview(context.Context, bool) (any, error) {
	return nil, nil
}
func (p *monitorProviderStub) Health(context.Context, bool) (providers.Health, error) {
	return providers.Health{"ok": true}, nil
}
func (p *monitorProviderStub) Models(context.Context, bool) ([]providers.Model, error) {
	return nil, nil
}
func (p *monitorProviderStub) OpenChat(context.Context, providers.ChatRequest) (providers.ChatStream, error) {
	return nil, errors.New("not implemented")
}
func (p *monitorProviderStub) Routes() []providers.Route { return nil }
func (p *monitorProviderStub) Jobs() []scheduler.Job     { return nil }

func (p *monitorProviderStub) NotificationAccounts(ctx context.Context) ([]providers.NotificationAccount, error) {
	p.calls++
	return append([]providers.NotificationAccount(nil), p.accounts...), nil
}

// monitorJobStub returns err from every Run unless success is true.
type monitorJobStub struct {
	name    string
	err     error
	success bool
	runs    int
}

func (j *monitorJobStub) Name() string {
	return j.name
}

func (j *monitorJobStub) Run(ctx context.Context) error {
	j.runs++
	if j.success {
		return nil
	}
	return j.err
}

type fakeUsageAnalytics struct {
	mu      sync.Mutex
	calls   []usage.AnalyticsOptions
	payload map[string]any
	err     error
}

func (f *fakeUsageAnalytics) Analytics(ctx context.Context, opts usage.AnalyticsOptions) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, opts)
	if f.err != nil {
		return nil, f.err
	}
	return f.payload, nil
}

func (f *fakeUsageAnalytics) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func enableMonitorNotifications(t *testing.T, svc *Service, extra map[string]any) {
	t.Helper()
	// Monitor tests enqueue and acknowledge events without starting a worker.
	// A configured webhook keeps HasEnabledChannel true; tests that exercise
	// delivery override the channel with their own receiver.
	patch := map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": "https://example.invalid/notify"},
		},
	}
	for key, value := range extra {
		patch[key] = value
	}
	if _, err := svc.Save(context.Background(), patch); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

func drainMonitorEvents(t *testing.T, svc *Service) []Event {
	t.Helper()
	queued := drainQueuedMonitorEvents(t, svc)
	events := make([]Event, 0, len(queued))
	for _, item := range queued {
		events = append(events, item.event)
	}
	// A drained queue in a unit test stands in for a successful worker send:
	// acknowledgement persists the monitor keys and summary period.
	acknowledgeQueuedMonitorEvents(t, svc, queued)
	return events
}

func drainQueuedMonitorEvents(t *testing.T, svc *Service) []queuedEvent {
	t.Helper()
	var events []queuedEvent
	for {
		select {
		case item := <-svc.queue:
			events = append(events, item)
		default:
			return events
		}
	}
}

// acknowledgeQueuedMonitorEvents simulates the worker's successful delivery
// acknowledgement without a live channel.
func acknowledgeQueuedMonitorEvents(t *testing.T, svc *Service, events []queuedEvent) {
	t.Helper()
	for _, item := range events {
		svc.ackMonitorClaim(item.claim)
	}
}

func monitorInflightHas(svc *Service, key string) bool {
	svc.inflightMu.Lock()
	defer svc.inflightMu.Unlock()
	return svc.inflight[key]
}

func monitorStateKeys(t *testing.T, svc *Service) map[string]int64 {
	t.Helper()
	svc.stateMu.Lock()
	defer svc.stateMu.Unlock()
	state := svc.stateLocked()
	out := make(map[string]int64, len(state.LastSent))
	for key, value := range state.LastSent {
		out[key] = value
	}
	return out
}

func monitorDeliveredCount(t *testing.T, svc *Service) int {
	t.Helper()
	svc.stateMu.Lock()
	defer svc.stateMu.Unlock()
	return len(svc.stateLocked().MonitorDelivered)
}

func hasStateKeyPrefix(keys map[string]int64, prefix string) bool {
	for key := range keys {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func eventOfType(events []Event, eventType string) *Event {
	for i := range events {
		if events[i].Type == eventType {
			return &events[i]
		}
	}
	return nil
}

func TestMonitorAccountsBatchAndRecovery(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{
			{UID: "offline-a", Nickname: "alice", Realm: "intl", Disabled: true, Reason: "auth_failed"},
			{UID: "offline-b", Nickname: "bob", Realm: "intl", TokenExpired: true, HasRefreshToken: false},
			{UID: "manual-c", Nickname: "carol", Realm: "intl", Disabled: true, ManualDisabled: true},
			{UID: "abnormal-d", Nickname: "dave", Realm: "intl", Cooling: true, ConsecutiveErrors: 4, LastError: "rate limited"},
		},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	svc.CheckAccounts(context.Background())
	events := drainMonitorEvents(t, svc)
	if len(events) != 2 {
		t.Fatalf("events = %d, want one offline batch and one abnormal batch: %#v", len(events), events)
	}
	offline := eventOfType(events, EventAccountOffline)
	if offline == nil {
		t.Fatalf("offline event missing: %#v", events)
	}
	if got := intField(offline.Data["count"]); got != 2 {
		t.Fatalf("offline count = %v, want 2 (manual disable ignored)", offline.Data["count"])
	}
	if !strings.Contains(offline.Body, "offline-a") || !strings.Contains(offline.Body, "offline-b") {
		t.Fatalf("offline body does not list both accounts: %q", offline.Body)
	}
	if strings.Contains(offline.Body, "manual-c") {
		t.Fatalf("offline body includes a manual disable: %q", offline.Body)
	}
	abnormal := eventOfType(events, EventAccountAbnormal)
	if abnormal == nil {
		t.Fatalf("abnormal event missing: %#v", events)
	}
	if got := intField(abnormal.Data["count"]); got != 1 {
		t.Fatalf("abnormal count = %v, want 1", abnormal.Data["count"])
	}
	if offline.DedupeKey != "" || abnormal.DedupeKey != "" {
		// Monitor dedupe is claimed before the asynchronous queue; delivery
		// must not re-check the same key or the first batch would be dropped.
		t.Fatalf("monitor events must not set Delivery DedupeKey: %q %q", offline.DedupeKey, abnormal.DedupeKey)
	}

	keys := monitorStateKeys(t, svc)
	for _, prefix := range []string{"account_offline:workbuddy:intl:offline-a:", "account_offline:workbuddy:intl:offline-b:", "account_abnormal:workbuddy:intl:abnormal-d:"} {
		if !hasStateKeyPrefix(keys, prefix) {
			t.Fatalf("dedupe key %q missing: %#v", prefix, keys)
		}
	}

	// Recovery clears the per-account keys so a later failure alerts again.
	provider.accounts = []providers.NotificationAccount{
		{UID: "offline-a", Realm: "intl"},
		{UID: "offline-b", Realm: "intl", HasRefreshToken: true},
		{UID: "manual-c", Realm: "intl", ManualDisabled: true},
		{UID: "abnormal-d", Realm: "intl"},
	}
	svc.CheckAccounts(context.Background())
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("healthy scan emitted events: %#v", events)
	}
	keys = monitorStateKeys(t, svc)
	for _, prefix := range []string{"account_offline:workbuddy:intl:offline-a:", "account_offline:workbuddy:intl:offline-b:", "account_abnormal:workbuddy:intl:abnormal-d:"} {
		if hasStateKeyPrefix(keys, prefix) {
			t.Fatalf("dedupe key %q survived recovery: %#v", prefix, keys)
		}
	}

	provider.accounts = []providers.NotificationAccount{{UID: "offline-a", Realm: "intl", Disabled: true}}
	svc.CheckAccounts(context.Background())
	events = drainMonitorEvents(t, svc)
	if offline := eventOfType(events, EventAccountOffline); offline == nil || intField(offline.Data["count"]) != 1 {
		t.Fatalf("post-recovery failure did not alert: %#v", events)
	}
}

func TestMonitorLowCreditsUsesRemainRatio(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	provider := &monitorProviderStub{
		id: "codearts", realm: "cn",
		accounts: []providers.NotificationAccount{
			{UID: "low-a", Realm: "cn", CreditsRemain: 2, CreditsTotal: 100},
			{UID: "empty-b", Realm: "cn", CreditsRemain: 0, CreditsTotal: 100},
			{UID: "edge-c", Realm: "cn", CreditsRemain: 20, CreditsTotal: 200},
			{UID: "unknown-d", Realm: "cn", CreditsRemain: 0, CreditsTotal: 0},
			{UID: "low-e", Realm: "intl", CreditsRemain: 5, CreditsTotal: 100},
		},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	svc.CheckAccounts(context.Background())
	events := drainMonitorEvents(t, svc)
	if len(events) != 2 {
		t.Fatalf("events = %d, want low and exhausted batches: %#v", len(events), events)
	}
	var low, exhausted *Event
	for i := range events {
		if events[i].Type != EventLowCredits {
			t.Fatalf("unexpected event type %q", events[i].Type)
		}
		switch events[i].Data["level"] {
		case "low":
			low = &events[i]
		case "exhausted":
			exhausted = &events[i]
		}
	}
	if low == nil || intField(low.Data["count"]) != 2 {
		t.Fatalf("low credits event = %#v", low)
	}
	if exhausted == nil || intField(exhausted.Data["count"]) != 1 {
		t.Fatalf("exhausted credits event = %#v", exhausted)
	}
	if !strings.Contains(low.Body, "low-a") || !strings.Contains(low.Body, "low-e") {
		t.Fatalf("low body missing accounts: %q", low.Body)
	}
	if strings.Contains(low.Body, "edge-c") || strings.Contains(low.Body, "unknown-d") {
		t.Fatalf("low body includes threshold edge or unknown total: %q", low.Body)
	}

	keys := monitorStateKeys(t, svc)
	for _, prefix := range []string{"low_credits:codearts:cn:low-a:", "low_credits:codearts:cn:low-e:", "low_credits:codearts:cn:empty-b:"} {
		if !hasStateKeyPrefix(keys, prefix) {
			t.Fatalf("low credits dedupe %q missing: %#v", prefix, keys)
		}
	}

	// Raising one account above the threshold clears only that account.
	provider.accounts[0].CreditsRemain = 50
	svc.CheckAccounts(context.Background())
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("still-deduped low credits emitted: %#v", events)
	}
	keys = monitorStateKeys(t, svc)
	if hasStateKeyPrefix(keys, "low_credits:codearts:cn:low-a:") {
		t.Fatalf("recovered low credit key survived: %#v", keys)
	}
	if !hasStateKeyPrefix(keys, "low_credits:codearts:cn:low-e:") {
		t.Fatalf("unrelated low credit key was cleared: %#v", keys)
	}
}

func TestMonitorJobErrorsIgnoreCancellationAndBusy(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	job := &monitorJobStub{name: "codearts-checkin"}
	wrapped := svc.WrapJob("codearts", "intl", job)
	if wrapped == nil || wrapped.Name() != job.Name() {
		t.Fatalf("wrapped job = %#v", wrapped)
	}

	for _, ignored := range []error{
		context.Canceled,
		context.DeadlineExceeded,
		errors.New("workbuddy: scheduler cycle already running"),
	} {
		job.err = ignored
		if err := wrapped.Run(context.Background()); !errors.Is(err, ignored) && err.Error() != ignored.Error() {
			t.Fatalf("Run error = %v, want %v", err, ignored)
		}
		if events := drainMonitorEvents(t, svc); len(events) != 0 {
			t.Fatalf("ignored error %v emitted %#v", ignored, events)
		}
	}

	job.err = errors.New("check-in failed for acct-a")
	if err := wrapped.Run(context.Background()); err == nil {
		t.Fatal("failure was swallowed")
	}
	events := drainMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("failure events = %d, want 1", len(events))
	}
	event := events[0]
	if event.Type != EventJobFailed {
		t.Fatalf("event type = %q", event.Type)
	}
	if event.Data["provider"] != "codearts" || event.Data["realm"] != "intl" || event.Data["job"] != "codearts-checkin" {
		t.Fatalf("event data = %#v", event.Data)
	}
	if !strings.Contains(event.Body, "codearts") || !strings.Contains(event.Body, "codearts-checkin") || !strings.Contains(event.Body, "check-in failed") {
		t.Fatalf("event body = %q", event.Body)
	}

	// Repeated failures stay deduped; a success clears the key.
	_ = wrapped.Run(context.Background())
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("deduped failure emitted %#v", events)
	}
	job.success = true
	if err := wrapped.Run(context.Background()); err != nil {
		t.Fatalf("successful run returned %v", err)
	}
	if keys := monitorStateKeys(t, svc); hasStateKeyPrefix(keys, "job_failed:codearts:intl:codearts-checkin") {
		t.Fatalf("job dedupe survived recovery: %#v", keys)
	}
	job.success = false
	_ = wrapped.Run(context.Background())
	if events := drainMonitorEvents(t, svc); len(events) != 1 {
		t.Fatalf("post-recovery failure events = %d, want 1", len(events))
	}
}

func TestMonitorErrorWindowCountsOnlyServerFailures(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"thresholds": map[string]any{
			"min_requests":       4,
			"error_rate_percent": 50,
			"window_minutes":     5,
		},
	})

	observe := func(outcome string, err bool) {
		svc.ObserveUsage(usage.RecordInput{Outcome: outcome, Error: err})
	}
	observe("completed", false)
	observe("failed", true)
	observe("upstream_aborted", true)
	observe("client_aborted", false)
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("event before minimum request count: %#v", events)
	}
	observe("completed", false)
	events := drainMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want one error-rate event", len(events))
	}
	event := events[0]
	if event.Type != EventRequestErrors {
		t.Fatalf("event type = %q", event.Type)
	}
	if got := intField(event.Data["total"]); got != 4 {
		t.Fatalf("total = %v, want 4 (client_aborted excluded)", event.Data["total"])
	}
	if got := intField(event.Data["failed"]); got != 2 {
		t.Fatalf("failed = %v, want 2", event.Data["failed"])
	}

	// Already inside the 15-minute dedupe window.
	observe("failed", true)
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("deduped error-rate event emitted: %#v", events)
	}

	now = now.Add(16 * time.Minute)
	for _, outcome := range []string{"failed", "completed", "completed", "completed", "failed"} {
		observe(outcome, outcome == "failed")
	}
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("event before 50%% of fresh window: %#v", events)
	}
	observe("failed", true)
	events = drainMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("events after cooldown = %d, want 1", len(events))
	}
	if got := intField(events[0].Data["total"]); got != 6 {
		t.Fatalf("fresh window total = %v, want 6", events[0].Data["total"])
	}
	if got := intField(events[0].Data["failed"]); got != 3 {
		t.Fatalf("fresh window failed = %v, want 3", events[0].Data["failed"])
	}
}

func TestMonitorSummaryPeriodsArePreviousLocalPeriods(t *testing.T) {
	local := func(year int, month time.Month, day, hour, minute int) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 0, time.Local)
	}

	daily, due := summaryPeriod("daily", local(2026, 11, 29, 10, 0), SummaryConfig{Enabled: true, Time: "09:00"})
	if !due {
		t.Fatal("daily summary is not due after 09:00")
	}
	if want := local(2026, 11, 28, 0, 0); !daily.Start.Equal(want) {
		t.Fatalf("daily start = %v, want %v", daily.Start, want)
	}
	if want := local(2026, 11, 29, 0, 0); !daily.End.Equal(want) {
		t.Fatalf("daily end = %v, want %v", daily.End, want)
	}
	if daily.Key != "2026-11-28" {
		t.Fatalf("daily key = %q", daily.Key)
	}
	if daily.Start.Location() != time.Local {
		t.Fatalf("daily window location = %v", daily.Start.Location())
	}
	if _, due := summaryPeriod("daily", local(2026, 11, 29, 8, 59), SummaryConfig{Enabled: true, Time: "09:00"}); due {
		t.Fatal("daily summary is due before its clock")
	}

	weekly, due := summaryPeriod("weekly", local(2026, 12, 2, 10, 0), SummaryConfig{Enabled: true, Time: "09:00"})
	if !due {
		t.Fatal("weekly summary is not due on Wednesday")
	}
	if want := local(2026, 11, 23, 0, 0); !weekly.Start.Equal(want) {
		t.Fatalf("weekly start = %v, want previous Monday %v", weekly.Start, want)
	}
	if want := local(2026, 11, 30, 0, 0); !weekly.End.Equal(want) {
		t.Fatalf("weekly end = %v, want current Monday %v", weekly.End, want)
	}
	if weekly.Key != "2026-11-23" {
		t.Fatalf("weekly key = %q", weekly.Key)
	}
	if _, due := summaryPeriod("weekly", local(2026, 11, 30, 8, 0), SummaryConfig{Enabled: true, Time: "09:00"}); due {
		t.Fatal("weekly summary is due before Monday 09:00")
	}
	if _, due := summaryPeriod("weekly", local(2026, 11, 30, 9, 0), SummaryConfig{Enabled: true, Time: "09:00"}); !due {
		t.Fatal("weekly summary is not due at Monday 09:00")
	}

	monthly, due := summaryPeriod("monthly", local(2026, 11, 29, 10, 0), SummaryConfig{Enabled: true, Time: "09:00"})
	if !due {
		t.Fatal("monthly summary is not due after the first")
	}
	if want := local(2026, 10, 1, 0, 0); !monthly.Start.Equal(want) {
		t.Fatalf("monthly start = %v, want %v", monthly.Start, want)
	}
	if want := local(2026, 11, 1, 0, 0); !monthly.End.Equal(want) {
		t.Fatalf("monthly end = %v, want %v", monthly.End, want)
	}
	if monthly.Key != "2026-10" {
		t.Fatalf("monthly key = %q", monthly.Key)
	}
	if _, due := summaryPeriod("monthly", local(2026, 11, 1, 8, 0), SummaryConfig{Enabled: true, Time: "09:00"}); due {
		t.Fatal("monthly summary is due before 09:00 on the first")
	}
	if _, due := summaryPeriod("monthly", local(2026, 11, 1, 9, 0), SummaryConfig{Enabled: true, Time: "09:00"}); !due {
		t.Fatal("monthly summary is not due at 09:00 on the first")
	}
}

func TestMonitorSummariesSendLatestDuePeriodOnly(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	analytics := &fakeUsageAnalytics{payload: map[string]any{
		"summary": map[string]any{
			"window": map[string]any{
				"requests": int64(3), "errors": int64(1), "total_tokens": int64(1234),
				"credit": 2.5, "cost_cny": 0.75,
			},
		},
	}}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Usage:       analytics,
		QueueSize:   16,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	svc.CheckSummaries(context.Background())
	events := drainMonitorEvents(t, svc)
	if len(events) != 3 {
		t.Fatalf("events = %d, want daily weekly monthly: %#v", len(events), events)
	}
	periods := map[string]string{}
	for _, event := range events {
		if event.Type != EventUsageSummary {
			t.Fatalf("event type = %q", event.Type)
		}
		kind, _ := event.Data["kind"].(string)
		period, _ := event.Data["period"].(string)
		periods[kind] = period
		if got := intField(event.Data["requests"]); got != 4 {
			t.Fatalf("%s requests = %v, want 4", kind, event.Data["requests"])
		}
		if got := intField(event.Data["failed"]); got != 1 {
			t.Fatalf("%s failed = %v, want 1", kind, event.Data["failed"])
		}
		if got := intField(event.Data["succeeded"]); got != 3 {
			t.Fatalf("%s succeeded = %v, want 3", kind, event.Data["succeeded"])
		}
	}
	wantPeriods := map[string]string{"daily": "2026-11-28", "weekly": "2026-11-16", "monthly": "2026-10"}
	for kind, want := range wantPeriods {
		if periods[kind] != want {
			t.Fatalf("%s period = %q, want %q (periods=%#v)", kind, periods[kind], want, periods)
		}
	}
	if got := svc.LastSummary("daily"); got != "2026-11-28" {
		t.Fatalf("daily last summary = %q", got)
	}
	if got := svc.LastSummary("weekly"); got != "2026-11-16" {
		t.Fatalf("weekly last summary = %q", got)
	}
	if got := svc.LastSummary("monthly"); got != "2026-10" {
		t.Fatalf("monthly last summary = %q", got)
	}
	if got := analytics.callCount(); got != 3 {
		t.Fatalf("analytics calls = %d, want 3", got)
	}

	// The same tick must not resend the already-marked periods.
	svc.CheckSummaries(context.Background())
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("marked summaries resent: %#v", events)
	}

	// A missed month must catch up with only the latest completed period.
	now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	svc.CheckSummaries(context.Background())
	events = drainMonitorEvents(t, svc)
	periods = map[string]string{}
	for _, event := range events {
		kind, _ := event.Data["kind"].(string)
		period, _ := event.Data["period"].(string)
		periods[kind] = period
	}
	wantPeriods = map[string]string{"daily": "2026-11-30", "weekly": "2026-11-23", "monthly": "2026-11"}
	for kind, want := range wantPeriods {
		if periods[kind] != want {
			t.Fatalf("advanced %s period = %q, want %q (periods=%#v)", kind, periods[kind], want, periods)
		}
	}
	if got := svc.LastSummary("monthly"); got != "2026-11" {
		t.Fatalf("advanced monthly last summary = %q", got)
	}
}

// monitorBlockingProvider blocks until its call context is canceled, then
// pauses briefly before returning, making monitor-loop shutdown observable.
type monitorBlockingProvider struct {
	*monitorProviderStub
	started chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func (p *monitorBlockingProvider) NotificationAccounts(ctx context.Context) ([]providers.NotificationAccount, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	time.Sleep(100 * time.Millisecond)
	close(p.stopped)
	return nil, ctx.Err()
}

func TestMonitorSummariesRespectDisabledSchedules(t *testing.T) {
	for _, disabled := range []string{"daily", "weekly", "monthly"} {
		t.Run(disabled, func(t *testing.T) {
			now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
			analytics := &fakeUsageAnalytics{payload: map[string]any{
				"summary": map[string]any{"window": map[string]any{"requests": int64(1), "errors": int64(0)}},
			}}
			svc := NewService(Options{
				AccountsDir: t.TempDir(),
				Usage:       analytics,
				QueueSize:   8,
				Now:         func() time.Time { return now },
			})
			enableMonitorNotifications(t, svc, map[string]any{
				"summaries": map[string]any{
					disabled: map[string]any{"enabled": false},
				},
			})

			svc.CheckSummaries(context.Background())
			events := drainMonitorEvents(t, svc)
			if len(events) != 2 {
				t.Fatalf("events = %d, want the two enabled summaries: %#v", len(events), events)
			}
			for _, event := range events {
				if kind, _ := event.Data["kind"].(string); kind == disabled {
					t.Fatalf("disabled %s summary was sent: %#v", disabled, event)
				}
			}
			if got := analytics.callCount(); got != 2 {
				t.Fatalf("analytics calls = %d, want 2 for enabled summaries", got)
			}
		})
	}
}

func TestMonitorAccountBatchOnlyQueuesNewFindings(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{
			{UID: "acct-b", Realm: "intl", Disabled: true},
			{UID: "acct-c", Realm: "intl", Disabled: true},
		},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	// B was already delivered recently; C is a brand-new failure in the same
	// poll and must not be dropped with B's cooldown.
	svc.markDedupeKeys([]string{"account_offline:workbuddy:intl:acct-b:auto_disabled"}, now)
	svc.CheckAccounts(context.Background())
	events := drainQueuedMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want one event for the new account", len(events))
	}
	event := events[0].event
	if got := intField(event.Data["count"]); got != 1 {
		t.Fatalf("batch count = %v, want 1", event.Data["count"])
	}
	if !strings.Contains(event.Body, "acct-c") || strings.Contains(event.Body, "acct-b") {
		t.Fatalf("batch body = %q, want only acct-c", event.Body)
	}
	if events[0].claim == nil {
		t.Fatal("monitor event has no delivery claim")
	}
	wantKey := "account_offline:workbuddy:intl:acct-c:auto_disabled"
	if len(events[0].claim.keys) != 1 || events[0].claim.keys[0] != wantKey {
		t.Fatalf("claim keys = %#v, want [%s]", events[0].claim.keys, wantKey)
	}
}

func TestMonitorDeliveryFailureRetriesNextCheck(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	var attempts atomic.Int32
	var healthy atomic.Bool
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if !healthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "acct-a", Realm: "intl", Disabled: true}},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		QueueSize:   8,
		RetryDelay:  time.Millisecond,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": receiver.URL},
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.startWorker(ctx)

	key := "account_offline:workbuddy:intl:acct-a:auto_disabled"
	svc.CheckAccounts(context.Background())
	waitFor(t, 3*time.Second, func() bool { return attempts.Load() >= 9 })
	waitFor(t, 2*time.Second, func() bool { return !monitorInflightHas(svc, key) })
	if keys := monitorStateKeys(t, svc); len(keys) != 0 {
		t.Fatalf("failed delivery persisted dedupe keys: %#v", keys)
	}

	healthy.Store(true)
	now = now.Add(16 * time.Minute)
	svc.CheckAccounts(context.Background())
	waitFor(t, 3*time.Second, func() bool { return attempts.Load() >= 10 })
	waitFor(t, 2*time.Second, func() bool {
		return hasStateKeyPrefix(monitorStateKeys(t, svc), "account_offline:workbuddy:intl:acct-a:")
	})
}

func TestMonitorRunWaitsForMonitorLoops(t *testing.T) {
	provider := &monitorBlockingProvider{
		monitorProviderStub: &monitorProviderStub{id: "workbuddy", realm: "intl"},
		started:             make(chan struct{}),
		stopped:             make(chan struct{}),
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		Now:         func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local) },
	})
	enableMonitorNotifications(t, svc, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("account monitor did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	select {
	case <-provider.stopped:
	default:
		t.Fatal("Run returned before the monitor goroutine exited")
	}
}

func TestMonitorHonorsCanceledContext(t *testing.T) {
	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "acct-a", Realm: "intl", Disabled: true}},
	}
	analytics := &fakeUsageAnalytics{payload: map[string]any{"summary": map[string]any{"window": map[string]any{}}}}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		Usage:       analytics,
		Now:         func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local) },
	})
	enableMonitorNotifications(t, svc, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.CheckAccounts(ctx)
	if provider.calls != 0 {
		t.Fatalf("canceled account check called provider %d times", provider.calls)
	}
	svc.CheckSummaries(ctx)
	if got := analytics.callCount(); got != 0 {
		t.Fatalf("canceled summary check called analytics %d times", got)
	}
}

func TestMonitorSummaryMarkerWaitsForDelivery(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	var attempts atomic.Int32
	var healthy atomic.Bool
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if !healthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	analytics := &fakeUsageAnalytics{payload: map[string]any{
		"summary": map[string]any{"window": map[string]any{"requests": int64(1), "errors": int64(0)}},
	}}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Usage:       analytics,
		QueueSize:   8,
		RetryDelay:  time.Millisecond,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": receiver.URL},
		},
		"summaries": map[string]any{
			"weekly":  map[string]any{"enabled": false},
			"monthly": map[string]any{"enabled": false},
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.startWorker(ctx)

	svc.CheckSummaries(context.Background())
	waitFor(t, 3*time.Second, func() bool { return attempts.Load() >= 9 })
	waitFor(t, 2*time.Second, func() bool { return !monitorInflightHas(svc, "summary:daily:2026-11-28") })
	if got := svc.LastSummary("daily"); got != "" {
		t.Fatalf("failed summary persisted marker %q", got)
	}

	healthy.Store(true)
	now = now.Add(16 * time.Minute)
	svc.CheckSummaries(context.Background())
	waitFor(t, 3*time.Second, func() bool { return attempts.Load() >= 10 })
	waitFor(t, 2*time.Second, func() bool { return svc.LastSummary("daily") == "2026-11-28" })
	if got := analytics.callCount(); got != 2 {
		t.Fatalf("analytics calls = %d, want retry to re-run the window", got)
	}
}

func TestMonitorAccountIdentityIncludesProviderAndRealm(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	first := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "shared", Realm: "intl", Disabled: true}},
	}
	second := &monitorProviderStub{
		id: "codearts", realm: "cn",
		accounts: []providers.NotificationAccount{{UID: "shared", Realm: "cn", Disabled: true}},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{first, second},
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	svc.CheckAccounts(context.Background())
	events := drainQueuedMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want one batched offline event", len(events))
	}
	if got := intField(events[0].event.Data["count"]); got != 2 {
		t.Fatalf("batch count = %v, want 2 distinct providers", events[0].event.Data["count"])
	}
	accounts, _ := events[0].event.Data["accounts"].([]map[string]any)
	if len(accounts) != 2 {
		t.Fatalf("accounts = %#v", events[0].event.Data["accounts"])
	}
	providersSeen := map[string]bool{}
	for _, account := range accounts {
		providerID, _ := account["provider"].(string)
		realm, _ := account["realm"].(string)
		providersSeen[providerID+"/"+realm] = true
	}
	if !providersSeen["workbuddy/intl"] || !providersSeen["codearts/cn"] {
		t.Fatalf("event accounts lack provider identity: %#v", accounts)
	}
	if events[0].claim == nil {
		t.Fatal("monitor event has no delivery claim")
	}
	keys := map[string]bool{}
	for _, key := range events[0].claim.keys {
		keys[key] = true
	}
	if !keys["account_offline:workbuddy:intl:shared:auto_disabled"] ||
		!keys["account_offline:codearts:cn:shared:auto_disabled"] {
		t.Fatalf("claim keys do not separate providers: %#v", events[0].claim.keys)
	}
}

func TestMonitorClaimRegisteredBeforeEnqueueFastAck(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	svc := NewService(Options{AccountsDir: t.TempDir(), QueueSize: 1, Now: func() time.Time { return now }})
	enableMonitorNotifications(t, svc, nil)
	svc.queue = make(chan queuedEvent, 1)
	acked := make(chan struct{})
	svc.afterEnqueue = func() { <-acked }
	go func() {
		item := <-svc.queue
		svc.ackMonitorClaim(item.claim)
		close(acked)
	}()

	claim := &monitorClaim{keys: []string{"monitor:fast-ack"}}
	event := Event{Type: EventAccountOffline, Severity: "warning", Title: "offline", Body: "fast ack"}
	if !svc.queueMonitorClaimLocked(event, claim, now, 0) {
		t.Fatal("queueMonitorClaimLocked returned false")
	}
	if monitorInflightHas(svc, "monitor:fast-ack") {
		t.Fatal("fast worker acknowledgement left a permanently inflight claim")
	}
}

func TestMonitorPartialChannelFailureRetriesLaterTick(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	var telegramAttempts, telegramSuccess, webhookHits atomic.Int32
	var telegramHealthy atomic.Bool
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramAttempts.Add(1)
		if !telegramHealthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		telegramSuccess.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer telegram.Close()
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()

	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "acct-a", Realm: "intl", Disabled: true}},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(), Providers: []providers.Provider{provider},
		QueueSize: 8, RetryDelay: time.Millisecond, TelegramBaseURL: telegram.URL,
		Now: func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-token", "chat_id": "chat"},
			"webhook":  map[string]any{"enabled": true, "url": webhook.URL},
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.startWorker(ctx)

	key := "account_offline:workbuddy:intl:acct-a:auto_disabled"
	svc.CheckAccounts(context.Background())
	waitFor(t, 3*time.Second, func() bool { return telegramAttempts.Load() >= int32(maxDeliveryAttempts*maxSendAttempts) })
	waitFor(t, 2*time.Second, func() bool { return !monitorInflightHas(svc, key) })
	if got := webhookHits.Load(); got != 1 {
		t.Fatalf("webhook hits = %d, want 1 successful delivery", got)
	}
	if keys := monitorStateKeys(t, svc); keys[key] != 0 {
		t.Fatalf("partial delivery persisted the global claim key: %#v", keys)
	}
	if got := monitorDeliveredCount(t, svc); got != 1 {
		t.Fatalf("per-channel monitor markers = %d, want one for the successful webhook", got)
	}

	telegramHealthy.Store(true)
	now = now.Add(16 * time.Minute)
	svc.CheckAccounts(context.Background())
	waitFor(t, 3*time.Second, func() bool { return telegramSuccess.Load() >= 1 })
	waitFor(t, 2*time.Second, func() bool { return monitorStateKeys(t, svc)[key] != 0 })
	if got := webhookHits.Load(); got != 1 {
		t.Fatalf("webhook hits after retry = %d, want 1 (already successful)", got)
	}
	if got := monitorDeliveredCount(t, svc); got != 0 {
		t.Fatalf("per-channel monitor markers after full acknowledgement = %d, want 0", got)
	}
}

func TestMonitorClearDedupeRemovesPerChannelMarkers(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	svc := NewService(Options{AccountsDir: t.TempDir(), Now: func() time.Time { return now }})
	key := "job_failed:workbuddy:intl:checkin"
	svc.stateMu.Lock()
	state := svc.stateLocked()
	state.LastSent[key] = now.Unix()
	state.MonitorDelivered[monitorDeliveredKey(key, ChannelWebhook)] = now.Unix()
	state.MonitorDelivered[monitorDeliveredKey("other:key", ChannelWebhook)] = now.Unix()
	svc.stateMu.Unlock()

	svc.ClearDedupe(key)
	if got := monitorDeliveredCount(t, svc); got != 1 {
		t.Fatalf("monitor markers after ClearDedupe = %d, want only the unrelated key", got)
	}
	if keys := monitorStateKeys(t, svc); keys[key] != 0 {
		t.Fatalf("global dedupe key survived ClearDedupe: %#v", keys)
	}
}

func TestMonitorJobErrorRedactsSecrets(t *testing.T) {
	svc := NewService(Options{
		AccountsDir: t.TempDir(), QueueSize: 4,
		Now: func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local) },
	})
	enableMonitorNotifications(t, svc, nil)
	job := &monitorJobStub{
		name: "checkin",
		err:  errors.New("POST https://alice:hunter2@example.com/hook/secret-path?token=query-secret failed: Bearer bearer-secret-123456"),
	}
	if err := svc.WrapJob("workbuddy", "intl", job).Run(context.Background()); err == nil {
		t.Fatal("job error was swallowed")
	}
	events := drainMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want one job failure", len(events))
	}
	texts := []string{events[0].Body}
	if value, ok := events[0].Data["error"].(string); ok {
		texts = append(texts, value)
	}
	for _, text := range texts {
		for _, leaked := range []string{"hunter2", "secret-path", "query-secret", "bearer-secret-123456"} {
			if strings.Contains(text, leaked) {
				t.Fatalf("job error leaked %q: %s", leaked, text)
			}
		}
	}
}

func TestMonitorJobUpstreamBusyStillNotifies(t *testing.T) {
	svc := NewService(Options{
		AccountsDir: t.TempDir(), QueueSize: 4,
		Now: func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local) },
	})
	enableMonitorNotifications(t, svc, nil)

	busy := svc.WrapJob("codearts", "intl", &monitorJobStub{
		name: "checkin-busy", err: errors.New("job codearts checkin failed: upstream busy"),
	})
	if err := busy.Run(context.Background()); err == nil {
		t.Fatal("busy job error was swallowed")
	}
	events := drainMonitorEvents(t, svc)
	if len(events) != 1 || !strings.Contains(events[0].Body, "upstream busy") {
		t.Fatalf("upstream busy job did not notify: %#v", events)
	}

	routine := svc.WrapJob("codearts", "intl", &monitorJobStub{
		name: "scheduler-routine", err: errors.New("scheduler cycle already running"),
	})
	if err := routine.Run(context.Background()); err == nil {
		t.Fatal("scheduler routine error was swallowed")
	}
	if events := drainMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("scheduler routine error emitted notifications: %#v", events)
	}
}

func TestMonitorErrorWindowEvictsExpiredBuckets(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	svc := NewService(Options{
		AccountsDir: t.TempDir(), QueueSize: 8,
		Now: func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"thresholds": map[string]any{
			"min_requests":       1_000_000,
			"error_rate_percent": 1,
			"window_minutes":     5,
		},
	})
	for i := 0; i < 3; i++ {
		svc.ObserveUsage(usage.RecordInput{Outcome: "completed", At: now})
	}
	for i := 0; i < 2; i++ {
		svc.ObserveUsage(usage.RecordInput{Outcome: "failed", Error: true, At: now})
	}
	if total, failed := svc.errorWindowCounts(); total != 5 || failed != 2 {
		t.Fatalf("window counts = %d/%d, want 5/2", total, failed)
	}
	now = now.Add(5*time.Minute + time.Nanosecond)
	svc.ObserveUsage(usage.RecordInput{Outcome: "completed", At: now})
	if total, failed := svc.errorWindowCounts(); total != 1 || failed != 0 {
		t.Fatalf("expired window counts = %d/%d, want 1/0", total, failed)
	}
}

func BenchmarkObserveUsageSlidingWindow(b *testing.B) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	current := now
	svc := NewService(Options{
		AccountsDir: b.TempDir(), QueueSize: 8, Now: func() time.Time { return current },
	})
	if _, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"events": map[string]any{
			"request_errors": map[string]any{"enabled": true, "dedupe_minutes": 15},
		},
		"thresholds": map[string]any{
			"min_requests":       1_000_000_000,
			"error_rate_percent": 1,
			"window_minutes":     5,
		},
	}); err != nil {
		b.Fatalf("Save: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		current = now.Add(time.Duration(i) * time.Millisecond)
		svc.ObserveUsage(usage.RecordInput{Outcome: "completed", At: current})
	}
}

func intField(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return -1
	}
}

func TestMonitorSkipsSummaryAnalyticsWhenNoChannel(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "acct-a", Realm: "intl", Disabled: true}},
	}
	analytics := &fakeUsageAnalytics{payload: map[string]any{
		"summary": map[string]any{"window": map[string]any{"requests": int64(1)}},
	}}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		Usage:       analytics,
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	if _, err := svc.Save(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	svc.CheckSummaries(context.Background())
	svc.CheckAccounts(context.Background())
	svc.ObserveUsage(usage.RecordInput{Outcome: "failed", Error: true, At: now})
	if got := analytics.callCount(); got != 0 {
		t.Fatalf("analytics calls = %d, want 0 with no enabled channel", got)
	}
	if got := provider.calls; got != 0 {
		t.Fatalf("provider snapshot calls = %d, want 0 with no enabled channel", got)
	}
	if total, failed := svc.errorWindowCounts(); total != 0 || failed != 0 {
		t.Fatalf("error window = %d/%d, want 0/0 with no enabled channel", failed, total)
	}
	if events := drainQueuedMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("queued events = %d, want 0", len(events))
	}
}

func TestMonitorAttemptBackoffPreventsTickStorm(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	analytics := &fakeUsageAnalytics{payload: map[string]any{
		"summary": map[string]any{"window": map[string]any{"requests": int64(1)}},
	}}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Usage:       analytics,
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, map[string]any{
		"summaries": map[string]any{
			"weekly":  map[string]any{"enabled": false},
			"monthly": map[string]any{"enabled": false},
		},
	})

	svc.CheckSummaries(context.Background())
	if got := analytics.callCount(); got != 1 {
		t.Fatalf("first analytics calls = %d, want 1", got)
	}
	events := drainQueuedMonitorEvents(t, svc)
	if len(events) != 1 {
		t.Fatalf("queued events = %d, want 1", len(events))
	}
	// Simulate a failed delivery: the claim is released, but the attempt marker
	// must keep the next tick from scanning analytics again.
	for _, event := range events {
		svc.releaseMonitorClaim(event.claim)
	}

	now = now.Add(time.Minute)
	svc.CheckSummaries(context.Background())
	if got := analytics.callCount(); got != 1 {
		t.Fatalf("analytics calls after one minute = %d, want 1 (backoff)", got)
	}
	if events := drainQueuedMonitorEvents(t, svc); len(events) != 0 {
		t.Fatalf("queued events during backoff = %d, want 0", len(events))
	}

	now = now.Add(16 * time.Minute)
	svc.CheckSummaries(context.Background())
	if got := analytics.callCount(); got != 2 {
		t.Fatalf("analytics calls after backoff = %d, want 2", got)
	}
}

func TestMonitorAccountAbnormalIgnoresStaleErrorCount(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	provider := &monitorProviderStub{
		id: "codearts", realm: "codearts",
		accounts: []providers.NotificationAccount{
			{UID: "stale-count", Realm: "codearts", ConsecutiveErrors: 1},
			{UID: "single-transient", Realm: "codearts", ConsecutiveErrors: 1, LastError: "upstream network failed"},
			{UID: "active-error", Realm: "codearts", ConsecutiveErrors: 2, LastError: "upstream 500"},
		},
	}
	svc := NewService(Options{
		AccountsDir: t.TempDir(),
		Providers:   []providers.Provider{provider},
		QueueSize:   8,
		Now:         func() time.Time { return now },
	})
	enableMonitorNotifications(t, svc, nil)

	svc.CheckAccounts(context.Background())
	events := drainMonitorEvents(t, svc)
	abnormal := eventOfType(events, EventAccountAbnormal)
	if abnormal == nil {
		t.Fatalf("abnormal event missing: %#v", events)
	}
	if got := intField(abnormal.Data["count"]); got != 1 {
		t.Fatalf("abnormal count = %v, want only the active error", got)
	}
	if !strings.Contains(abnormal.Body, "active-error") {
		t.Fatalf("active error missing from body: %q", abnormal.Body)
	}
	if strings.Contains(abnormal.Body, "stale-count") {
		t.Fatalf("cleared error count still alerted: %q", abnormal.Body)
	}
	if strings.Contains(abnormal.Body, "single-transient") {
		t.Fatalf("single transient error still alerted: %q", abnormal.Body)
	}
}
