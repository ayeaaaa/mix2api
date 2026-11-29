# mix2api 通知中心 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add the notification center described in the spec: four channels, account/job/credit/error events, and daily/weekly/monthly usage summaries.

**Architecture:** New `internal/platform/notify` owns config, channel adapters, queueing, dedupe and monitors. A provider-neutral `NotificationAccountProvider` supplies side-effect-free account snapshots. The scheduler and usage recorder feed events; the dashboard adds a Settings group that calls `/notifications/*`.

**Tech Stack:** Go standard library (`net/http`, `net/smtp`, `crypto/tls`, `crypto/hmac`), existing `config.Store`, `usage.Service`, provider registry, embedded dashboard JS.

**Spec:** `docs/superpowers/specs/2026-11-29-notification-center-design.md`

## Global Constraints

- No new third-party dependency.
- `accounts/notifications.json` and `accounts/notifications-state.json` are 0600.
- Secrets never appear in API responses, logs, or error messages; View returns masked fields only.
- All enabled channels receive all enabled events; account events from one poll are batched into one message.
- Ignore manual disables, client aborts, context cancellation, and scheduler routine busy errors.
- Account event scope: WorkBuddy (cn/intl) and CodeArts (mainland/intl).
- Summary windows use local time; missed periods send only the latest period once.
- Dashboard hash/oracle tests must be updated.

## Review Focus

- Empty/default config: notification service disabled, no outbound traffic.
- Secret save/clear/test round-trip: a token can be set, masked, preserved on unrelated saves, and explicitly cleared.
- Account recovery clears the dedupe key; a later failure alerts again.
- A burst of account failures produces one batched message per poll.
- Summary scheduling across a restart or missed period does not spam old summaries.
- `/notifications/*` is panel-gated and cannot be used without a session.
- Custom `site_icon`/dashboard behavior from v2.9.3 remains unchanged.

---

### Task 1: Provider-neutral account snapshots

**Files:**
- Create: `internal/providers/notify_status.go`
- Create: `internal/providers/workbuddy/notify_status.go`
- Create: `internal/providers/codearts/notify_status.go`
- Test: `internal/providers/workbuddy/notify_status_test.go`
- Test: `internal/providers/codearts/notify_status_test.go`

**Interfaces:**
- Adds `providers.NotificationAccount` and `providers.NotificationAccountProvider`.
- `NotificationAccounts(ctx) ([]NotificationAccount, error)` returns no secrets and performs no upstream I/O.

- [ ] **Step 1: Write the failing tests**

Test that WorkBuddy returns `UID`, `Nickname`, `Realm`, `ManualDisabled`, `TokenExpired`, `HasRefreshToken`, `LastError`, and `CreditsRemain/CreditsTotal` without exposing tokens. Test that CodeArts returns `Disabled`, `ManualDisabled`, `Reason`, `LastError`, and credit remain/amount.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/providers/workbuddy ./internal/providers/codearts -run Notification -count=1`
Expected: FAIL because the interface and methods do not exist.

- [ ] **Step 3: Implement the interface and both methods**

Add to `internal/providers/notify_status.go`:

```go
type NotificationAccount struct {
    UID, Nickname, Realm, Domain string
    Disabled, ManualDisabled, Cooling bool
    TokenExpired, HasRefreshToken bool
    ConsecutiveErrors int
    LastError, Reason string
    CreditsRemain, CreditsTotal float64
}

type NotificationAccountProvider interface {
    NotificationAccounts(ctx context.Context) ([]NotificationAccount, error)
}
```

WorkBuddy reads the live pool under account locks; use `State.ManualDisabled`, `State.Disabled`, `tokenExpired`, and `Auth.RefreshToken`. CodeArts reads `pool.List()` and maps its `AccountView` fields. Do not call `Overview`, `Credits`, or any method that refreshes upstream state.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/providers/workbuddy ./internal/providers/codearts -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/notify_status.go internal/providers/workbuddy/notify_status.go internal/providers/codearts/notify_status.go internal/providers/workbuddy/notify_status_test.go internal/providers/codearts/notify_status_test.go
git commit -m "feat(providers): add notification account snapshots"
```

### Task 2: Notification config, channels and delivery service

**Files:**
- Create: `internal/platform/notify/config.go`
- Create: `internal/platform/notify/channels.go`
- Create: `internal/platform/notify/service.go`
- Create: `internal/platform/notify/state.go`
- Test: `internal/platform/notify/config_test.go`
- Test: `internal/platform/notify/channels_test.go`
- Test: `internal/platform/notify/service_test.go`

**Interfaces:**
- `notify.Config`, `notify.DefaultConfig()`
- `notify.NewService(notify.Options) *notify.Service`
- `(*Service).View() map[string]any`
- `(*Service).Save(ctx, patch map[string]any) (map[string]any, error)`
- `(*Service).Test(ctx, channel string) error`
- `(*Service).Notify(Event)`
- `(*Service).Run(ctx)`
- `notify.Event{Type, Severity, Title, Body string; Data map[string]any; DedupeKey string}`

- [ ] **Step 1: Write the failing config and channel tests**

Assert defaults, validation for enabled channels with missing fields, secret masking (`token_set`, `*_hint`), `clear_*` handling, and `notifications.json` mode 0600. Use `httptest.Server` fakes for Telegram, webhook and PushPlus; assert URL, JSON shape, HMAC header, and 2xx/5xx behavior. For email, inject a `smtpSend` function and assert envelope/headers including TLS mode.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/platform/notify -run 'Config|Channel' -count=1`
Expected: FAIL because the package does not exist.

- [ ] **Step 3: Implement config and channel adapters**

Use a struct like:

```go
type Config struct {
    Enabled bool
    NodeName string
    Channels Channels
    Events Events
    Thresholds Thresholds
    Summaries Summaries
}
```

`config.go` validates required fields only for enabled channels, clamps thresholds, and writes JSON atomically via `config.Store` or a local atomic writer. `channels.go` implements `telegramSender`, `emailSender`, `webhookSender`, `pushplusSender`; each returns a redacted error. Telegram uses `https://api.telegram.org/bot<token>/sendMessage`; webhook uses a `http.Client` with redirects disabled; PushPlus uses `https://www.pushplus.plus/send`; email supports `starttls`, `ssl`, `none`.

- [ ] **Step 4: Write the failing service tests**

Test dedupe, queue delivery, one channel failure not blocking another, last-delivery status, and `Test` using saved config. Test that `View` never contains raw secrets and that saving an empty secret preserves the previous value.

- [ ] **Step 5: Run the service tests to verify they fail**

Run: `go test ./internal/platform/notify -run Service -count=1`
Expected: FAIL.

- [ ] **Step 6: Implement the service**

`Service` has a buffered event queue and one worker. `Notify` drops with a log when the queue is full. `deliver` builds a message, iterates enabled channels, applies per-event cooldown using `notifications-state.json`, sends, records a bounded `last_deliveries` list, and logs redacted failures. `Test` selects one enabled channel and sends a fixed test message. `Run` starts the worker only when `Enabled`.

- [ ] **Step 7: Run all notify tests**

Run: `go test ./internal/platform/notify -count=1`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/platform/notify
git commit -m "feat(notify): add notification config and channel delivery"
```

### Task 3: Notification API and runtime event sources

**Files:**
- Create: `internal/api/notifications.go`
- Create: `internal/api/notifications_test.go`
- Modify: `internal/api/platform.go`
- Modify: `internal/api/server.go` (mount + prefix gate)
- Modify: `internal/app/platform.go`
- Modify: `internal/platform/usage/recorder.go` or `internal/app/platform.go` hook
- Modify: `internal/providers/base.go` only if the new interface needs a doc comment
- Test: `tests/dashboard/contract_test.go` for new route markers
- Test: `internal/platform/notify/monitor_test.go`

**Interfaces:**
- `*notify.Service` added to `PlatformServices` and `Platform`.
- `GET /notifications/settings`, `POST /notifications/save`, `POST /notifications/test`, `GET /notifications/status`.
- `Platform` wraps provider jobs and passes usage records into `ObserveUsage`.

- [ ] **Step 1: Write failing API tests**

Assert unauthenticated `/notifications/*` returns the existing auth envelope, authenticated `GET` returns defaults, `POST /save` masks secrets, and `POST /test` with an enabled fake channel returns success.

- [ ] **Step 2: Run the API tests to verify they fail**

Run: `go test ./internal/api -run Notification -count=1`
Expected: FAIL because the routes do not exist.

- [ ] **Step 3: Implement API handlers and mount them**

`NotificationHandlers` mirrors the settings handler pattern: panel gate, JSON body limit, method guard, safe error envelope. Add `/notifications` to `platformPanelPrefixes` and mount the handler group in `mountPlatformRoutes`.

- [ ] **Step 4: Write failing monitor tests**

Use a fake `providers.Provider` implementing `NotificationAccountProvider`, and a fake usage service. Assert:
- offline transitions generate one batched event and recovery clears dedupe;
- low credits use `remain/size` and `remain/amount`;
- scheduler job errors ignore context cancellation and busy errors;
- `failed`/`upstream_aborted` count toward the error window but `client_aborted` does not;
- summary periods resolve to the previous local day/week/month.

- [ ] **Step 5: Run the monitor tests to verify they fail**

Run: `go test ./internal/platform/notify -run Monitor -count=1`
Expected: FAIL.

- [ ] **Step 6: Implement monitors and composition**

Add `Options.Providers`, `Options.Usage`, `Options.Now` to notify. Implement:
- account loop (2-minute tick) using `NotificationAccountProvider`;
- usage window in `ObserveUsage`;
- `WrapJob(providerID, realm string, job scheduler.Job) scheduler.Job` ignoring cancellation/busy;
- summary loop with local day/week/month boundaries and persisted last periods.

In `BuildPlatform`, construct the service before the scheduler, wrap every provider job, and hook `recorder.AfterRecord` to call `ObserveUsage` alongside `guard.Apply`. Start `notifications.Run` from `Platform.Start`. Store config at `accounts/notifications.json` and state at `accounts/notifications-state.json`.

- [ ] **Step 7: Run API, notify and app tests**

Run: `go test ./internal/api ./internal/platform/notify ./internal/app -count=1`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/api/notifications.go internal/api/notifications_test.go internal/api/platform.go internal/api/server.go internal/app/platform.go internal/platform/notify internal/platform/usage/recorder.go tests/dashboard/contract_test.go
git commit -m "feat(notify): wire notification API and event monitors"
```

### Task 4: Dashboard notification settings UI and release artifacts

**Files:**
- Modify: `internal/web/dashboard.html`
- Create: `tests/dashboard/node/_test_notifications.js`
- Modify: `tests/dashboard/node/run.js`
- Modify: `tests/dashboard/contract_test.go`
- Modify: `tests/oracle/dashboard.md`
- Modify: `CHANGELOG.md`
- Modify: `internal/web/assets.go` hash

**Interfaces:**
- Adds Settings group `notifications` and the `通知` section.
- JavaScript functions: `loadNotificationSettings`, `saveNotificationSettings`, `testNotificationChannel`, `resetNotificationSettings`.

- [ ] **Step 1: Write the failing Node suite**

Use the shared DOM stub and fetch fake to assert:
- the static section and group button exist;
- `loadNotificationSettings()` fills channel toggles, event toggles, thresholds and schedules;
- save sends `/notifications/save` without raw secret values when inputs are blank;
- test sends `/notifications/test` for the selected channel;
- the section is assigned to `NEXT_SETTINGS_GROUPS.notifications`.

- [ ] **Step 2: Run the Node suite to verify it fails**

Run: `DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_notifications.js`
Expected: FAIL because the section, group and functions do not exist.

- [ ] **Step 3: Add the section, group and JS**

Add the settings group between automation and stability. Build the section with:
- master switch and node name;
- four channel cards with enable checkboxes, fields, mask placeholders, clear buttons and test buttons;
- event switches and threshold inputs;
- daily/weekly/monthly toggles and times;
- save/reset/status.

Reuse existing settings styles. Add Chinese, English and Hant translation entries for all user-visible labels. Wire `loadNotificationSettings()` at the end of `loadSettings`.

- [ ] **Step 4: Run the Node suite and dashboard tests**

Run: `DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/run.js`
Expected: all suites pass, including the new notification suite.

- [ ] **Step 5: Update hash, oracle and changelog**

Compute `sha256sum`/`wc -c` for `internal/web/dashboard.html`; update `DashboardSHA256`, `tests/oracle/dashboard.md`, and add an Unreleased changelog entry describing the notification center, channels, event types and summary schedule.

- [ ] **Step 6: Run full verification**

Run:

```sh
make check
make race
DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/run.js
```

Expected: all pass.

- [ ] **Step 7: Commit**

```bash
git add internal/web/dashboard.html internal/web/assets.go tests/dashboard/node/_test_notifications.js tests/dashboard/node/run.js tests/dashboard/contract_test.go tests/oracle/dashboard.md CHANGELOG.md
git commit -m "feat(settings): add notification center UI"
```
