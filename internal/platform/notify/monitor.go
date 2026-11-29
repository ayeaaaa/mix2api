package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// accountMonitorInterval matches the documented fixed 2-minute account
	// poll. Request failures are counted incrementally from usage records.
	accountMonitorInterval = 2 * time.Minute
	summaryMonitorInterval = time.Minute
	maxAccountEntries      = 10
)

// UsageAnalytics is the narrow usage-service view the summary monitor needs.
// *usage.Service implements it; tests can supply a deterministic fake.
type UsageAnalytics interface {
	Analytics(ctx context.Context, opts usage.AnalyticsOptions) (map[string]any, error)
}

// errorSample is one request counted in the global failure-rate window.
// Outcomes are resolved before the sample is stored, so client aborts can
// never enter the window.
type errorSample struct {
	at     time.Time
	failed bool
}

// accountFinding is one account and the reasons it belongs to an event batch.
type accountFinding struct {
	account  providers.NotificationAccount
	identity string
	reasons  []string
}

func (s *Service) now() time.Time {
	if s != nil && s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

// startMonitors starts the account and summary loops once. Run owns their
// lifetime; a second Run call does not start duplicate loops.
func (s *Service) startMonitors(ctx context.Context) {
	if s == nil || ctx == nil {
		return
	}
	s.runMu.Lock()
	if s.monitorStart {
		s.runMu.Unlock()
		return
	}
	s.monitorStart = true
	s.runMu.Unlock()
	go func() {
		s.CheckAccounts(ctx)
		ticker := time.NewTicker(accountMonitorInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.CheckAccounts(ctx)
			}
		}
	}()
	go func() {
		s.CheckSummaries(ctx)
		ticker := time.NewTicker(summaryMonitorInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.CheckSummaries(ctx)
			}
		}
	}()
}

// CheckAccounts runs one account monitor pass. The two-minute loop calls it;
// tests call it directly. Provider snapshots are local and side-effect-free, so
// recovery clears stale dedupe keys even while notifications are disabled.
func (s *Service) CheckAccounts(ctx context.Context) {
	if s == nil {
		return
	}
	cfg := s.currentConfig()
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	var offline, abnormal []accountFinding
	var lowCredits, exhausted []creditFinding
	for _, provider := range s.opts.Providers {
		source, ok := provider.(providers.NotificationAccountProvider)
		if !ok || source == nil {
			continue
		}
		accounts, err := source.NotificationAccounts(ctx)
		if err != nil {
			// A failed snapshot is not evidence of recovery; keep every
			// account's dedupe key untouched.
			id := ""
			if provider != nil {
				id = provider.ID()
			}
			s.logf("notify: account snapshot %s: %v", id, err)
			continue
		}
		for _, account := range accounts {
			identity := accountIdentity(account)
			if identity == "" {
				continue
			}
			offlineReasons := offlineReasons(account)
			if len(offlineReasons) > 0 {
				offline = append(offline, accountFinding{account: account, identity: identity, reasons: offlineReasons})
			} else {
				s.ClearDedupe(EventAccountOffline + ":" + identity)
			}
			abnormalReasons := abnormalReasons(account)
			if len(abnormalReasons) > 0 {
				abnormal = append(abnormal, accountFinding{account: account, identity: identity, reasons: abnormalReasons})
			} else {
				s.ClearDedupe(EventAccountAbnormal + ":" + identity)
			}
			low, out := s.creditFindings(account, identity, cfg)
			if low != nil {
				lowCredits = append(lowCredits, *low)
			}
			if out != nil {
				exhausted = append(exhausted, *out)
			}
		}
	}
	if len(offline) > 0 {
		s.notifyAccountBatch(cfg, EventAccountOffline, "warning", offline, now)
	}
	if len(abnormal) > 0 {
		s.notifyAccountBatch(cfg, EventAccountAbnormal, "warning", abnormal, now)
	}
	if len(lowCredits) > 0 {
		s.notifyCreditBatch(cfg, "low", lowCredits, now)
	}
	if len(exhausted) > 0 {
		s.notifyCreditBatch(cfg, "exhausted", exhausted, now)
	}
}

// CheckSummaries runs one local-time summary pass. Only the latest completed
// period is eligible, so a restart cannot backfill a long history.
func (s *Service) CheckSummaries(ctx context.Context) {
	if s == nil {
		return
	}
	cfg := s.currentConfig()
	if !cfg.Enabled || !cfg.Events.UsageSummary.Enabled {
		return
	}
	if s.opts.Usage == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	summaries := []struct {
		kind     string
		title    string
		schedule SummaryConfig
	}{
		{"daily", "Daily usage summary", cfg.Summaries.Daily},
		{"weekly", "Weekly usage summary", cfg.Summaries.Weekly},
		{"monthly", "Monthly usage summary", cfg.Summaries.Monthly},
	}
	for _, summary := range summaries {
		period, due := summaryPeriod(summary.kind, now, summary.schedule)
		if !due {
			continue
		}
		if s.LastSummary(summary.kind) == period.Key {
			continue
		}
		payload, err := s.opts.Usage.Analytics(ctx, usage.AnalyticsOptions{
			Range: "custom", Since: &period.Start, Until: &period.End,
		})
		if err != nil {
			s.logf("notify: %s summary analytics: %v", summary.kind, err)
			continue
		}
		totals := analyticsTotals(payload)
		event := Event{
			Type:     EventUsageSummary,
			Severity: "info",
			Title:    summary.title,
			Body:     summaryBody(summary.kind, period.Key, totals),
			Data: map[string]any{
				"kind":         summary.kind,
				"period":       period.Key,
				"since":        period.Start.Format("2006-01-02 15:04:05"),
				"until":        period.End.Format("2006-01-02 15:04:05"),
				"requests":     totals.Succeeded + totals.Failed,
				"succeeded":    totals.Succeeded,
				"failed":       totals.Failed,
				"total_tokens": totals.Tokens,
				"credit":       totals.Credit,
				"cost_cny":     totals.Cost,
			},
		}
		if s.queueMonitored(event, nil, now, 0) {
			s.MarkSummary(summary.kind, period.Key)
		}
	}
}

// ObserveUsage updates the global failure window from one usage record. Only
// failed and upstream_aborted count as failures; client aborts are ignored
// entirely. The rate is evaluated on every record, without an extra poll.
func (s *Service) ObserveUsage(in usage.RecordInput) {
	if s == nil {
		return
	}
	cfg := s.currentConfig()
	if !cfg.Enabled || !cfg.Events.RequestErrors.Enabled {
		return
	}
	outcome := usageRecordOutcome(in)
	if outcome == "" || outcome == "client_aborted" {
		return
	}
	now := s.now()
	at := in.At
	if at.IsZero() {
		at = now
	}
	windowMinutes := cfg.Thresholds.WindowMinutes
	if windowMinutes < 1 {
		windowMinutes = 1
	}
	cutoff := now.Add(-time.Duration(windowMinutes) * time.Minute)
	if at.Before(cutoff) {
		return
	}
	s.errorMu.Lock()
	samples := s.errorSamples[:0]
	for _, sample := range s.errorSamples {
		if !sample.at.Before(cutoff) {
			samples = append(samples, sample)
		}
	}
	samples = append(samples, errorSample{at: at, failed: outcome == "failed" || outcome == "upstream_aborted"})
	s.errorSamples = samples
	total, failed := len(samples), 0
	for _, sample := range samples {
		if sample.failed {
			failed++
		}
	}
	s.errorMu.Unlock()

	if total == 0 || total < cfg.Thresholds.MinRequests || failed == 0 {
		return
	}
	rate := float64(failed) * 100 / float64(total)
	if rate < cfg.Thresholds.ErrorRatePercent {
		return
	}
	event := Event{
		Type:     EventRequestErrors,
		Severity: "error",
		Title:    "Gateway request failures",
		Body: fmt.Sprintf("Request failure rate is %.1f%% (%d/%d) within %d minutes.",
			rate, failed, total, windowMinutes),
		Data: map[string]any{
			"total":          total,
			"failed":         failed,
			"rate_percent":   rate,
			"window_minutes": windowMinutes,
		},
	}
	cooldown := time.Duration(cfg.Events.RequestErrors.DedupeMinutes) * time.Minute
	s.queueMonitored(event, []string{EventRequestErrors}, now, cooldown)
}

// WrapJob wraps a provider job so failures become notifications. Job identity
// includes provider ID, realm and job name, which keeps CodeArts mainland and
// international check-ins distinct. Context cancellation, deadlines and
// routine scheduler busy errors are ignored.
func (s *Service) WrapJob(providerID, realm string, job scheduler.Job) scheduler.Job {
	if job == nil {
		return nil
	}
	if s == nil {
		return job
	}
	return &watchedJob{
		service:  s,
		provider: strings.TrimSpace(providerID),
		realm:    strings.TrimSpace(realm),
		job:      job,
	}
}

type watchedJob struct {
	service  *Service
	provider string
	realm    string
	job      scheduler.Job
}

func (j *watchedJob) Name() string {
	if j == nil || j.job == nil {
		return ""
	}
	return j.job.Name()
}

func (j *watchedJob) Run(ctx context.Context) error {
	if j == nil || j.job == nil {
		return nil
	}
	err := j.job.Run(ctx)
	key := j.dedupeKey()
	if err == nil {
		j.service.ClearDedupe(key)
		return nil
	}
	if ignoreJobError(ctx, err) {
		return err
	}
	cfg := j.service.currentConfig()
	if !cfg.Enabled || !cfg.Events.JobFailed.Enabled {
		return err
	}
	name := j.Name()
	if strings.TrimSpace(name) == "" {
		name = "<unnamed>"
	}
	body := fmt.Sprintf("Scheduled job %s (provider %s, realm %s) failed: %s",
		name, j.provider, j.realm, truncateText(err.Error(), 300))
	event := Event{
		Type:     EventJobFailed,
		Severity: "error",
		Title:    "Scheduled job failed",
		Body:     body,
		Data: map[string]any{
			"provider": j.provider,
			"realm":    j.realm,
			"job":      name,
			"error":    truncateText(err.Error(), 300),
		},
	}
	cooldown := time.Duration(cfg.Events.JobFailed.DedupeMinutes) * time.Minute
	j.service.queueMonitored(event, []string{key}, j.service.now(), cooldown)
	return err
}

func (j *watchedJob) dedupeKey() string {
	if j == nil {
		return ""
	}
	name := j.Name()
	if strings.TrimSpace(name) == "" {
		name = "<unnamed>"
	}
	return EventJobFailed + ":" + j.provider + ":" + j.realm + ":" + name
}

// ignoreJobError reports errors that describe routine scheduling conditions
// rather than a real job failure.
func ignoreJobError(ctx context.Context, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range []string{
		"already running",
		"already in progress",
		"scheduler busy",
		"scheduler cycle busy",
		"cycle is busy",
		"job is busy",
		"routine busy",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	if message == "busy" {
		return true
	}
	if strings.Contains(message, "busy") &&
		(strings.Contains(message, "scheduler") || strings.Contains(message, "job") || strings.Contains(message, "cycle")) {
		return true
	}
	return false
}

func offlineReasons(account providers.NotificationAccount) []string {
	if account.ManualDisabled {
		return nil
	}
	var reasons []string
	if account.TokenExpired && !account.HasRefreshToken {
		reasons = append(reasons, "need_relogin")
	}
	if account.Disabled {
		reasons = append(reasons, "auto_disabled")
	}
	return uniqueSorted(reasons)
}

func abnormalReasons(account providers.NotificationAccount) []string {
	if account.ManualDisabled {
		return nil
	}
	var reasons []string
	if account.Cooling {
		reasons = append(reasons, "cooling")
	}
	if account.ConsecutiveErrors > 0 {
		reasons = append(reasons, "consecutive_errors")
	}
	return uniqueSorted(reasons)
}

func accountIdentity(account providers.NotificationAccount) string {
	if uid := strings.TrimSpace(account.UID); uid != "" {
		return uid
	}
	fallback := strings.TrimSpace(account.Realm) + "/" + strings.TrimSpace(account.Nickname)
	fallback = strings.Trim(fallback, "/")
	if fallback != "" {
		return fallback
	}
	return "account"
}

func uniqueSorted(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	sort.Strings(values)
	out := values[:0]
	for _, value := range values {
		if len(out) == 0 || out[len(out)-1] != value {
			out = append(out, value)
		}
	}
	return out
}

func (s *Service) notifyAccountBatch(cfg Config, eventType, severity string, findings []accountFinding, now time.Time) {
	rule, ok := cfg.Events.For(eventType)
	if !ok || !rule.Enabled || len(findings) == 0 {
		return
	}
	sort.SliceStable(findings, func(i, k int) bool { return findings[i].identity < findings[k].identity })
	label := "needs re-login or was disabled automatically"
	title := "Account offline"
	if eventType == EventAccountAbnormal {
		label = "is cooling down or has consecutive errors"
		title = "Account abnormal"
	}
	accounts := make([]map[string]any, 0, minInt(len(findings), maxAccountEntries))
	lines := make([]string, 0, minInt(len(findings), maxAccountEntries))
	keys := make([]string, 0, len(findings))
	for i, finding := range findings {
		keys = append(keys, eventType+":"+finding.identity+":"+strings.Join(finding.reasons, "+"))
		if i >= maxAccountEntries {
			continue
		}
		entry := map[string]any{
			"uid":      finding.identity,
			"nickname": finding.account.Nickname,
			"realm":    finding.account.Realm,
			"domain":   finding.account.Domain,
			"reasons":  finding.reasons,
		}
		if message := strings.TrimSpace(finding.account.LastError); message != "" {
			entry["last_error"] = truncateText(message, 200)
		}
		if reason := strings.TrimSpace(finding.account.Reason); reason != "" {
			entry["reason"] = truncateText(reason, 200)
		}
		accounts = append(accounts, entry)
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", finding.identity, finding.account.Realm,
			strings.Join(finding.reasons, ", ")))
	}
	if extra := len(findings) - len(lines); extra > 0 {
		lines = append(lines, fmt.Sprintf("... and %d more accounts", extra))
	}
	body := fmt.Sprintf("%d account(s) %s:\n%s", len(findings), label, strings.Join(lines, "\n"))
	event := Event{
		Type:     eventType,
		Severity: severity,
		Title:    title,
		Body:     body,
		Data: map[string]any{
			"count":    len(findings),
			"accounts": accounts,
		},
	}
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	s.queueMonitored(event, keys, now, cooldown)
}

type creditFinding struct {
	account  providers.NotificationAccount
	identity string
	remain   float64
	total    float64
	percent  float64
}

// creditFindings classifies one account and clears both dedupe keys once its
// balance recovers above the configured percentage. A missing/zero total is
// unknown, not exhausted, and is skipped entirely.
func (s *Service) creditFindings(account providers.NotificationAccount, identity string, cfg Config) (*creditFinding, *creditFinding) {
	if account.ManualDisabled {
		return nil, nil
	}
	total := account.CreditsTotal
	if total <= 0 {
		return nil, nil
	}
	remain := account.CreditsRemain
	percent := remain * 100 / total
	if remain > 0 && percent >= cfg.Thresholds.LowCreditPercent {
		s.ClearDedupe(EventLowCredits + ":" + identity + ":low")
		s.ClearDedupe(EventLowCredits + ":" + identity + ":exhausted")
		return nil, nil
	}
	rule, ok := cfg.Events.For(EventLowCredits)
	if !ok || !rule.Enabled {
		return nil, nil
	}
	finding := creditFinding{account: account, identity: identity, remain: remain, total: total, percent: percent}
	if remain <= 0 {
		return nil, &finding
	}
	return &finding, nil
}

func (s *Service) notifyCreditBatch(cfg Config, level string, findings []creditFinding, now time.Time) {
	rule, ok := cfg.Events.For(EventLowCredits)
	if !ok || !rule.Enabled || len(findings) == 0 {
		return
	}
	sort.SliceStable(findings, func(i, k int) bool { return findings[i].identity < findings[k].identity })
	severity := "warning"
	title := "Low account credits"
	label := "low credits"
	if level == "exhausted" {
		severity = "error"
		title = "Account credits exhausted"
		label = "exhausted credits"
	}
	accounts := make([]map[string]any, 0, minInt(len(findings), maxAccountEntries))
	lines := make([]string, 0, minInt(len(findings), maxAccountEntries))
	keys := make([]string, 0, len(findings))
	for i, finding := range findings {
		keys = append(keys, EventLowCredits+":"+finding.identity+":"+level)
		if i >= maxAccountEntries {
			continue
		}
		accounts = append(accounts, map[string]any{
			"uid": finding.identity, "nickname": finding.account.Nickname, "realm": finding.account.Realm,
			"remain": finding.remain, "total": finding.total, "percent": finding.percent, "level": level,
		})
		lines = append(lines, fmt.Sprintf("- %s (%s): %.1f/%.1f (%.1f%%)",
			finding.identity, finding.account.Realm, finding.remain, finding.total, finding.percent))
	}
	if extra := len(findings) - len(lines); extra > 0 {
		lines = append(lines, fmt.Sprintf("... and %d more accounts", extra))
	}
	body := fmt.Sprintf("%d account(s) have %s:\n%s", len(findings), label, strings.Join(lines, "\n"))
	event := Event{
		Type:     EventLowCredits,
		Severity: severity,
		Title:    title,
		Body:     body,
		Data: map[string]any{
			"level":    level,
			"count":    len(findings),
			"accounts": accounts,
		},
	}
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	s.queueMonitored(event, keys, now, cooldown)
}

// queueMonitored gates a monitor-originated event with a monitor-owned dedupe
// key and queues it without a delivery DedupeKey. The key is claimed before the
// asynchronous worker sends, so a persistent condition cannot fill the queue.
func (s *Service) queueMonitored(event Event, keys []string, now time.Time, cooldown time.Duration) bool {
	if s == nil {
		return false
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	if cooldown > 0 && len(keys) > 0 && s.dedupeKeysFresh(keys, now, cooldown) {
		return false
	}
	if !s.enqueue(event) {
		return false
	}
	if len(keys) > 0 {
		s.markDedupeKeys(keys, now)
	}
	return true
}

// dedupeKeysFresh reports whether any monitor key was claimed within cooldown.
// Per-channel markers written by the delivery worker also count so a manual
// service restart cannot immediately resend the same event.
func (s *Service) dedupeKeysFresh(keys []string, now time.Time, cooldown time.Duration) bool {
	if s == nil || cooldown <= 0 || len(keys) == 0 {
		return false
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	state := s.stateLocked()
	for _, key := range keys {
		if lastUnix, ok := state.LastSent[key]; ok && freshDedupe(lastUnix, now, cooldown) {
			return true
		}
		prefix := key + "\x00"
		for stored, lastUnix := range state.LastSent {
			if strings.HasPrefix(stored, prefix) && freshDedupe(lastUnix, now, cooldown) {
				return true
			}
		}
	}
	return false
}

func (s *Service) markDedupeKeys(keys []string, now time.Time) {
	s.stateMu.Lock()
	state := s.stateLocked()
	for _, key := range keys {
		if strings.TrimSpace(key) != "" {
			state.LastSent[key] = now.Unix()
		}
	}
	err := saveState(s.statePath, *state)
	s.stateMu.Unlock()
	if err != nil {
		s.logf("notify: save state: %v", err)
	}
}

// summaryWindow is one resolved previous local period.
type summaryWindow struct {
	Kind  string
	Key   string
	Start time.Time
	End   time.Time
}

// summaryPeriod resolves the latest completed local period and whether its
// scheduled local clock has arrived. A missed week or month always resolves to
// the immediately preceding period only.
func summaryPeriod(kind string, now time.Time, schedule SummaryConfig) (summaryWindow, bool) {
	minutes, err := parseClock(schedule.Time)
	if err != nil {
		return summaryWindow{}, false
	}
	local := now.In(time.Local)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	offset := time.Duration(minutes) * time.Minute
	switch kind {
	case "daily":
		scheduled := midnight.Add(offset)
		if local.Before(scheduled) {
			return summaryWindow{}, false
		}
		start := midnight.AddDate(0, 0, -1)
		return summaryWindow{Kind: kind, Key: start.Format("2006-01-02"), Start: start, End: midnight}, true
	case "weekly":
		weekdayOffset := (int(local.Weekday()) + 6) % 7
		weekStart := midnight.AddDate(0, 0, -weekdayOffset)
		scheduled := weekStart.Add(offset)
		if local.Before(scheduled) {
			return summaryWindow{}, false
		}
		start := weekStart.AddDate(0, 0, -7)
		return summaryWindow{Kind: kind, Key: start.Format("2006-01-02"), Start: start, End: weekStart}, true
	case "monthly":
		monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, time.Local)
		scheduled := monthStart.Add(offset)
		if local.Before(scheduled) {
			return summaryWindow{}, false
		}
		start := monthStart.AddDate(0, -1, 0)
		return summaryWindow{Kind: kind, Key: start.Format("2006-01"), Start: start, End: monthStart}, true
	default:
		return summaryWindow{}, false
	}
}

type usageTotals struct {
	Succeeded int64
	Failed    int64
	Tokens    int64
	Credit    float64
	Cost      float64
}

func analyticsTotals(payload map[string]any) usageTotals {
	var totals usageTotals
	if payload == nil {
		return totals
	}
	summary, _ := payload["summary"].(map[string]any)
	if summary == nil {
		return totals
	}
	switch window := summary["window"].(type) {
	case usage.AnalyticsStat:
		totals.Succeeded = window.Requests
		totals.Failed = window.Errors
		totals.Tokens = window.TotalTokens
		totals.Credit = window.Credit
		totals.Cost = window.CostCNY
	case map[string]any:
		totals.Succeeded = anyInt64(window["requests"])
		totals.Failed = anyInt64(window["errors"])
		totals.Tokens = anyInt64(window["total_tokens"])
		totals.Credit = anyFloat64(window["credit"])
		totals.Cost = anyFloat64(window["cost_cny"])
	}
	return totals
}

func summaryBody(kind, period string, totals usageTotals) string {
	requests := totals.Succeeded + totals.Failed
	label := map[string]string{"daily": "Daily", "weekly": "Weekly", "monthly": "Monthly"}[kind]
	if label == "" {
		label = kind
	}
	return fmt.Sprintf("%s usage summary %s: %d requests (%d succeeded, %d failed), %d tokens, credit %.2f, cost CNY %.2f.",
		label, period, requests, totals.Succeeded, totals.Failed,
		totals.Tokens, totals.Credit, totals.Cost)
}

func usageRecordOutcome(in usage.RecordInput) string {
	outcome := strings.TrimSpace(in.Outcome)
	if outcome == "" {
		if in.Error || in.Status >= 400 {
			return "failed"
		}
		return "completed"
	}
	return outcome
}

func truncateText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}

func anyInt64(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int32:
		return int64(typed)
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return parsed
		}
	}
	return 0
}

func anyFloat64(value any) float64 {
	switch typed := value.(type) {
	case int:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case float64:
		return typed
	case json.Number:
		parsed, err := typed.Float64()
		if err == nil {
			return parsed
		}
	}
	return 0
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}
