package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// accountMonitorInterval matches the documented fixed 2-minute account
	// poll. Request failures are counted incrementally from usage records.
	accountMonitorInterval = 2 * time.Minute
	summaryMonitorInterval = time.Minute
	maxAccountEntries      = 10

	// Per-call bounds keep a stuck provider snapshot or analytics scan from
	// holding monitor shutdown open indefinitely.
	accountCheckTimeout = 10 * time.Second
	summaryCheckTimeout = 30 * time.Second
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

// errorWindow is a ring buffer with running totals. Appends are O(1) and each
// expired sample is evicted once, so the per-request cost is amortized O(1)
// instead of rescanning every record in the window on every request.
type errorWindow struct {
	samples []errorSample
	head    int
	total   int
	failed  int
}

func (w *errorWindow) add(sample errorSample, cutoff time.Time) (int, int) {
	for w.total > 0 {
		oldest := w.samples[w.head]
		if !oldest.at.Before(cutoff) {
			break
		}
		if oldest.failed {
			w.failed--
		}
		w.total--
		w.head = (w.head + 1) % len(w.samples)
	}
	if w.total == len(w.samples) {
		capacity := len(w.samples) * 2
		if capacity < 16 {
			capacity = 16
		}
		next := make([]errorSample, capacity)
		for i := 0; i < w.total; i++ {
			next[i] = w.samples[(w.head+i)%len(w.samples)]
		}
		w.samples = next
		w.head = 0
	}
	w.samples[(w.head+w.total)%len(w.samples)] = sample
	w.total++
	if sample.failed {
		w.failed++
	}
	return w.total, w.failed
}

func (w *errorWindow) counts() (int, int) {
	return w.total, w.failed
}

// accountFinding is one account and the reasons it belongs to an event batch.
type accountFinding struct {
	account  providers.NotificationAccount
	identity string
	provider string
	realm    string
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
	s.monitorWG.Add(2)
	go func() {
		defer s.monitorWG.Done()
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
		defer s.monitorWG.Done()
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
	if !cfg.Enabled || !cfg.HasEnabledChannel() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
	}
	now := s.now()
	var offline, abnormal []accountFinding
	var lowCredits, exhausted []creditFinding
	for _, provider := range s.opts.Providers {
		source, ok := provider.(providers.NotificationAccountProvider)
		if !ok || source == nil {
			continue
		}
		providerID, providerRealm := "", ""
		if provider != nil {
			providerID = strings.TrimSpace(provider.ID())
			providerRealm = strings.TrimSpace(provider.Realm())
		}
		if err := ctx.Err(); err != nil {
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, accountCheckTimeout)
		accounts, err := source.NotificationAccounts(callCtx)
		cancel()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return
		}
		if err != nil {
			// A failed snapshot is not evidence of recovery; keep every
			// account's dedupe key untouched.
			s.logf("notify: account snapshot %s: %v", providerID, err)
			continue
		}
		for _, account := range accounts {
			identity := accountIdentity(providerID, providerRealm, account)
			if identity == "" {
				continue
			}
			offlineReasons := offlineReasons(account)
			if len(offlineReasons) > 0 {
				offline = append(offline, accountFinding{
					account: account, identity: identity, provider: providerID,
					realm: providerRealm, reasons: offlineReasons,
				})
			} else {
				s.ClearDedupe(EventAccountOffline + ":" + identity)
			}
			abnormalReasons := abnormalReasons(account)
			if len(abnormalReasons) > 0 {
				abnormal = append(abnormal, accountFinding{
					account: account, identity: identity, provider: providerID,
					realm: providerRealm, reasons: abnormalReasons,
				})
			} else {
				s.ClearDedupe(EventAccountAbnormal + ":" + identity)
			}
			low, out := s.creditFindings(providerID, providerRealm, account, identity, cfg)
			if low != nil {
				lowCredits = append(lowCredits, *low)
			}
			if out != nil {
				exhausted = append(exhausted, *out)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return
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
// period is eligible, so a restart cannot backfill a long history. Period
// markers are written only when at least one channel accepts the summary.
func (s *Service) CheckSummaries(ctx context.Context) {
	if s == nil {
		return
	}
	cfg := s.currentConfig()
	if !cfg.Enabled || !cfg.Events.UsageSummary.Enabled || !cfg.HasEnabledChannel() {
		return
	}
	if s.opts.Usage == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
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
		if err := ctx.Err(); err != nil {
			return
		}
		if !summary.schedule.Enabled {
			continue
		}
		period, due := summaryPeriod(summary.kind, now, summary.schedule)
		if !due {
			continue
		}
		if s.LastSummary(summary.kind) == period.Key {
			continue
		}
		claim := &monitorClaim{summaryKind: summary.kind, summaryPeriod: period.Key}
		if s.monitorClaimBlocked(claim, now, 0) {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, summaryCheckTimeout)
		payload, err := s.opts.Usage.Analytics(callCtx, usage.AnalyticsOptions{
			Range: "custom", Since: &period.Start, Until: &period.End,
		})
		cancel()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return
		}
		if err != nil {
			s.logf("notify: %s summary analytics: %v", summary.kind, err)
			continue
		}
		totals := analyticsTotals(payload)
		language := s.language()
		event := Event{
			Type:     EventUsageSummary,
			Severity: "info",
			Title:    summaryTitle(summary.kind, language),
			Body:     summaryBody(summary.kind, period.Key, totals, language),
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
		s.queueMonitorEvent(event, claim, now, 0)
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
	if !cfg.Enabled || !cfg.Events.RequestErrors.Enabled || !cfg.HasEnabledChannel() {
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
	total, failed := s.errorWindow.add(errorSample{at: at, failed: outcome == "failed" || outcome == "upstream_aborted"}, cutoff)
	s.errorMu.Unlock()

	if total == 0 || total < cfg.Thresholds.MinRequests || failed == 0 {
		return
	}
	rate := float64(failed) * 100 / float64(total)
	if rate < cfg.Thresholds.ErrorRatePercent {
		return
	}
	language := s.language()
	event := Event{
		Type:     EventRequestErrors,
		Severity: "error",
		Title:    localizedText(language, "网关请求大量失败", "Gateway request failures", "閘道請求大量失敗"),
		Body: fmt.Sprintf(localizedText(language,
			"请求失败率 %.1f%%（%d/%d），窗口 %d 分钟。",
			"Request failure rate is %.1f%% (%d/%d) within %d minutes.",
			"請求失敗率 %.1f%%（%d/%d），視窗 %d 分鐘。"),
			rate, failed, total, windowMinutes),
		Data: map[string]any{
			"total":          total,
			"failed":         failed,
			"rate_percent":   rate,
			"window_minutes": windowMinutes,
		},
	}
	cooldown := time.Duration(cfg.Events.RequestErrors.DedupeMinutes) * time.Minute
	s.queueMonitorEvent(event, &monitorClaim{keys: []string{EventRequestErrors}}, now, cooldown)
}

// errorWindowCounts returns the current request window totals. Tests use it to
// verify eviction and counting semantics without waiting for an event.
func (s *Service) errorWindowCounts() (int, int) {
	if s == nil {
		return 0, 0
	}
	s.errorMu.Lock()
	defer s.errorMu.Unlock()
	return s.errorWindow.counts()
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
	if !cfg.Enabled || !cfg.Events.JobFailed.Enabled || !cfg.HasEnabledChannel() {
		return err
	}
	name := j.Name()
	if strings.TrimSpace(name) == "" {
		name = "<unnamed>"
	}
	message := truncateText(sanitizeJobError(j.service, err.Error()), 300)
	language := j.service.language()
	body := fmt.Sprintf(localizedText(language,
		"定时任务 %s（提供商 %s，区域 %s）失败：%s",
		"Scheduled job %s (provider %s, realm %s) failed: %s",
		"定時任務 %s（提供商 %s，區域 %s）失敗：%s"),
		name, j.provider, j.realm, message)
	event := Event{
		Type:     EventJobFailed,
		Severity: "error",
		Title:    localizedText(language, "定时任务失败", "Scheduled job failed", "定時任務失敗"),
		Body:     body,
		Data: map[string]any{
			"provider": j.provider,
			"realm":    j.realm,
			"job":      name,
			"error":    message,
		},
	}
	cooldown := time.Duration(cfg.Events.JobFailed.DedupeMinutes) * time.Minute
	j.service.queueMonitorEvent(event, &monitorClaim{keys: []string{key}}, j.service.now(), cooldown)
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
	return false
}

var (
	jobURLPattern        = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>]+`)
	jobBearerPattern     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{4,}`)
	jobCredentialPattern = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|token|secret|password)\s*[:=]\s*[^\s,;]+`)
)

// sanitizeJobError removes URLs, bearer credentials and key=value secrets from
// provider/scheduler error text before it reaches a notification body or the
// status API. Options.RedactError can add provider-specific values.
func sanitizeJobError(service *Service, text string) string {
	if service != nil && service.opts.RedactError != nil {
		text = service.opts.RedactError(text)
	}
	text = jobURLPattern.ReplaceAllString(text, "<redacted-url>")
	text = secrets.Redact(text)
	text = jobBearerPattern.ReplaceAllString(text, "${1}<redacted>")
	return jobCredentialPattern.ReplaceAllString(text, "$1=<redacted>")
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

// consecutiveErrorAlertThreshold keeps one transient failure from being
// reported as a "consecutive error". The provider's own cooldown threshold is
// three, so two is the last chance to warn before the account is parked.
const consecutiveErrorAlertThreshold = 2

func abnormalReasons(account providers.NotificationAccount) []string {
	if account.ManualDisabled {
		return nil
	}
	var reasons []string
	if account.Cooling {
		reasons = append(reasons, "cooling")
	}
	// A token refresh clears LastError but intentionally leaves the v1
	// err_count scheduler history in place. Without an active error message,
	// that counter is stale and must not keep alerting while the panel shows
	// the account as healthy. A single transient failure is also not
	// "consecutive" and must not page the operator every dedupe window.
	if account.ConsecutiveErrors >= consecutiveErrorAlertThreshold && strings.TrimSpace(account.LastError) != "" {
		reasons = append(reasons, "consecutive_errors")
	}
	return uniqueSorted(reasons)
}

func accountIdentity(providerID, providerRealm string, account providers.NotificationAccount) string {
	providerID = strings.TrimSpace(providerID)
	providerRealm = strings.TrimSpace(providerRealm)
	subject := strings.TrimSpace(account.UID)
	if subject == "" {
		subject = strings.Trim(strings.TrimSpace(account.Realm)+"/"+strings.TrimSpace(account.Nickname), "/")
	}
	if subject == "" {
		subject = "account"
	}
	return providerID + ":" + providerRealm + ":" + subject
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
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()

	fresh := make([]accountFinding, 0, len(findings))
	for _, finding := range findings {
		key := eventType + ":" + finding.identity + ":" + strings.Join(finding.reasons, "+")
		if s.monitorClaimBlocked(&monitorClaim{keys: []string{key}}, now, cooldown) {
			continue
		}
		fresh = append(fresh, finding)
	}
	if len(fresh) == 0 {
		return
	}
	sort.SliceStable(fresh, func(i, k int) bool { return fresh[i].identity < fresh[k].identity })
	language := s.language()
	label := localizedText(language, "需要重新登录或已被自动停用", "needs re-login or was disabled automatically", "需要重新登入或已被自動停用")
	title := localizedText(language, "账号掉线", "Account offline", "帳號離線")
	if eventType == EventAccountAbnormal {
		label = localizedText(language, "正在冷却或连续报错", "is cooling down or has consecutive errors", "正在冷卻或連續報錯")
		title = localizedText(language, "账号异常", "Account abnormal", "帳號異常")
	}
	accounts := make([]map[string]any, 0, minInt(len(fresh), maxAccountEntries))
	lines := make([]string, 0, minInt(len(fresh), maxAccountEntries))
	keys := make([]string, 0, len(fresh))
	for i, finding := range fresh {
		keys = append(keys, eventType+":"+finding.identity+":"+strings.Join(finding.reasons, "+"))
		if i >= maxAccountEntries {
			continue
		}
		entry := map[string]any{
			"uid":      accountUID(finding),
			"nickname": finding.account.Nickname,
			"provider": finding.provider,
			"realm":    finding.realm,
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
		lines = append(lines, fmt.Sprintf("- %s (%s/%s): %s", accountUID(finding), finding.provider,
			finding.realm, joinedReasons(finding.reasons, language)))
	}
	if extra := len(fresh) - len(lines); extra > 0 {
		lines = append(lines, fmt.Sprintf(localizedText(language, "... 另有 %d 个账号", "... and %d more accounts", "... 另有 %d 個帳號"), extra))
	}
	body := fmt.Sprintf(localizedText(language, "%d 个账号%s：\n%s", "%d account(s) %s:\n%s", "%d 個帳號%s：\n%s"), len(fresh), label, strings.Join(lines, "\n"))
	event := Event{
		Type:     eventType,
		Severity: severity,
		Title:    title,
		Body:     body,
		Data: map[string]any{
			"count":    len(fresh),
			"accounts": accounts,
		},
	}
	s.queueMonitorClaimLocked(event, &monitorClaim{keys: keys}, now, cooldown)
}

func accountUID(finding accountFinding) string {
	if uid := strings.TrimSpace(finding.account.UID); uid != "" {
		return uid
	}
	return finding.identity
}

type creditFinding struct {
	account  providers.NotificationAccount
	identity string
	provider string
	realm    string
	remain   float64
	total    float64
	percent  float64
}

// creditFindings classifies one account and clears both dedupe keys once its
// balance recovers above the configured percentage. A missing/zero total is
// unknown, not exhausted, and is skipped entirely.
func (s *Service) creditFindings(providerID, providerRealm string, account providers.NotificationAccount, identity string, cfg Config) (*creditFinding, *creditFinding) {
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
	finding := creditFinding{
		account: account, identity: identity, provider: providerID, realm: providerRealm,
		remain: remain, total: total, percent: percent,
	}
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
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()

	fresh := make([]creditFinding, 0, len(findings))
	for _, finding := range findings {
		key := EventLowCredits + ":" + finding.identity + ":" + level
		if s.monitorClaimBlocked(&monitorClaim{keys: []string{key}}, now, cooldown) {
			continue
		}
		fresh = append(fresh, finding)
	}
	if len(fresh) == 0 {
		return
	}
	sort.SliceStable(fresh, func(i, k int) bool { return fresh[i].identity < fresh[k].identity })
	language := s.language()
	severity := "warning"
	title := localizedText(language, "账号积分不足", "Low account credits", "帳號積分不足")
	label := localizedText(language, "积分不足", "low credits", "積分不足")
	if level == "exhausted" {
		severity = "error"
		title = localizedText(language, "账号积分已耗尽", "Account credits exhausted", "帳號積分已耗盡")
		label = localizedText(language, "积分已耗尽", "exhausted credits", "積分已耗盡")
	}
	accounts := make([]map[string]any, 0, minInt(len(fresh), maxAccountEntries))
	lines := make([]string, 0, minInt(len(fresh), maxAccountEntries))
	keys := make([]string, 0, len(fresh))
	for i, finding := range fresh {
		keys = append(keys, EventLowCredits+":"+finding.identity+":"+level)
		if i >= maxAccountEntries {
			continue
		}
		accounts = append(accounts, map[string]any{
			"uid": creditUID(finding), "nickname": finding.account.Nickname,
			"provider": finding.provider, "realm": finding.realm,
			"remain": finding.remain, "total": finding.total, "percent": finding.percent, "level": level,
		})
		lines = append(lines, fmt.Sprintf("- %s (%s/%s): %.1f/%.1f (%.1f%%)", creditUID(finding),
			finding.provider, finding.realm, finding.remain, finding.total, finding.percent))
	}
	if extra := len(fresh) - len(lines); extra > 0 {
		lines = append(lines, fmt.Sprintf(localizedText(language, "... 另有 %d 个账号", "... and %d more accounts", "... 另有 %d 個帳號"), extra))
	}
	body := fmt.Sprintf(localizedText(language, "%d 个账号%s：\n%s", "%d account(s) have %s:\n%s", "%d 個帳號%s：\n%s"), len(fresh), label, strings.Join(lines, "\n"))
	event := Event{
		Type:     EventLowCredits,
		Severity: severity,
		Title:    title,
		Body:     body,
		Data: map[string]any{
			"level":    level,
			"count":    len(fresh),
			"accounts": accounts,
		},
	}
	s.queueMonitorClaimLocked(event, &monitorClaim{keys: keys}, now, cooldown)
}

func creditUID(finding creditFinding) string {
	if uid := strings.TrimSpace(finding.account.UID); uid != "" {
		return uid
	}
	return finding.identity
}

// queueMonitorEvent queues one monitor-originated event with a delivery
// acknowledgement claim.
func (s *Service) queueMonitorEvent(event Event, claim *monitorClaim, now time.Time, cooldown time.Duration) bool {
	if s == nil {
		return false
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	return s.queueMonitorClaimLocked(event, claim, now, cooldown)
}

// queueMonitorClaimLocked assumes monitorMu is held. The claim is registered
// as inflight before the queue accepts the event, so a fast worker cannot
// dequeue, acknowledge and release it between the enqueue and the claim. If
// the queue rejects the event the provisional claim is released again; the
// worker acknowledges a successful claim after every enabled channel accepts.
func (s *Service) queueMonitorClaimLocked(event Event, claim *monitorClaim, now time.Time, cooldown time.Duration) bool {
	if s.monitorClaimBlocked(claim, now, cooldown) {
		return false
	}
	s.claimInflight(claim)
	s.markMonitorAttempt(claim.guardKeys(), now)
	if !s.enqueueClaimed(event, claim) {
		s.clearMonitorAttempt(claim.guardKeys())
		s.releaseMonitorClaim(claim)
		return false
	}
	return true
}

// monitorClaimBlocked reports whether a claim is already inflight or inside its
// persisted cooldown. The inflight check is intentionally separate from the
// state-file check so an event that is queued but not yet delivered cannot be
// duplicated by the next monitor tick.
func (s *Service) monitorClaimBlocked(claim *monitorClaim, now time.Time, cooldown time.Duration) bool {
	if claim == nil {
		return false
	}
	s.inflightMu.Lock()
	for _, key := range claim.guardKeys() {
		if s.inflight[key] {
			s.inflightMu.Unlock()
			return true
		}
	}
	s.inflightMu.Unlock()
	if s.monitorAttemptFresh(claim.guardKeys(), now) {
		return true
	}
	return len(claim.keys) > 0 && cooldown > 0 && s.dedupeKeysFresh(claim.keys, now, cooldown)
}

// monitorAttemptFresh reports whether a monitor claim was attempted recently.
// The marker is written before enqueue and cleared only after a successful
// delivery, so a permanently failing channel cannot cause a tick-by-tick
// analytics scan or outbound retry storm.
func (s *Service) monitorAttemptFresh(keys []string, now time.Time) bool {
	if s == nil || len(keys) == 0 {
		return false
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	state := s.stateLocked()
	for _, key := range keys {
		if lastUnix, ok := state.MonitorAttempted[key]; ok && freshDedupe(lastUnix, now, monitorRetryCooldown) {
			return true
		}
	}
	return false
}

func (s *Service) markMonitorAttempt(keys []string, now time.Time) {
	if s == nil || len(keys) == 0 {
		return
	}
	s.stateMu.Lock()
	state := s.stateLocked()
	for _, key := range keys {
		if strings.TrimSpace(key) != "" {
			state.MonitorAttempted[key] = now.Unix()
		}
	}
	// Keep the map bounded; attempt markers older than a few cooldowns carry
	// no useful suppression information.
	cutoff := now.Add(-4 * monitorRetryCooldown)
	for key, lastUnix := range state.MonitorAttempted {
		if time.Unix(lastUnix, 0).Before(cutoff) {
			delete(state.MonitorAttempted, key)
		}
	}
	err := saveState(s.statePath, *state)
	s.stateMu.Unlock()
	if err != nil {
		s.logf("notify: save monitor attempt: %v", err)
	}
}

func (s *Service) clearMonitorAttempt(keys []string) {
	if s == nil || len(keys) == 0 {
		return
	}
	s.stateMu.Lock()
	state := s.stateLocked()
	removed := false
	for _, key := range keys {
		if _, ok := state.MonitorAttempted[key]; ok {
			delete(state.MonitorAttempted, key)
			removed = true
		}
	}
	if removed {
		if err := saveState(s.statePath, *state); err != nil {
			s.logf("notify: save monitor attempt clear: %v", err)
		}
	}
	s.stateMu.Unlock()
}

func (s *Service) claimInflight(claim *monitorClaim) {
	if s == nil || claim == nil {
		return
	}
	s.inflightMu.Lock()
	if s.inflight == nil {
		s.inflight = map[string]bool{}
	}
	for _, key := range claim.guardKeys() {
		s.inflight[key] = true
	}
	s.inflightMu.Unlock()
}

func (s *Service) releaseMonitorClaim(claim *monitorClaim) {
	if s == nil || claim == nil {
		return
	}
	s.inflightMu.Lock()
	for _, key := range claim.guardKeys() {
		delete(s.inflight, key)
	}
	s.inflightMu.Unlock()
}

// ackMonitorClaim persists the monitor keys and summary marker only after the
// worker observed a successful delivery to every enabled channel. Per-channel
// retry markers are no longer needed once the global cooldown key is durable.
func (s *Service) ackMonitorClaim(claim *monitorClaim) {
	if s == nil || claim == nil {
		return
	}
	now := s.now()
	guardKeys := claim.guardKeys()
	s.stateMu.Lock()
	state := s.stateLocked()
	for stored := range state.MonitorDelivered {
		for _, key := range guardKeys {
			if strings.HasPrefix(stored, key+"\x00") {
				delete(state.MonitorDelivered, stored)
				break
			}
		}
	}
	for _, key := range guardKeys {
		delete(state.MonitorAttempted, key)
	}
	for _, key := range claim.keys {
		if strings.TrimSpace(key) != "" {
			state.LastSent[key] = now.Unix()
		}
	}
	if claim.summaryKind != "" {
		state.Summaries[claim.summaryKind] = claim.summaryPeriod
	}
	err := saveState(s.statePath, *state)
	s.stateMu.Unlock()
	if err != nil {
		s.logf("notify: save state: %v", err)
	}
	s.releaseMonitorClaim(claim)
}

// dedupeKeysFresh reports whether any monitor key was claimed within cooldown.
// Exact keys and per-channel markers written by ordinary event delivery count,
// so a manual service restart cannot immediately resend the same event.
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

func summaryTitle(kind, language string) string {
	en := map[string]string{"daily": "Daily usage summary", "weekly": "Weekly usage summary", "monthly": "Monthly usage summary"}
	zh := map[string]string{"daily": "每日用量汇总", "weekly": "每周用量汇总", "monthly": "每月用量汇总"}
	hant := map[string]string{"daily": "每日用量彙總", "weekly": "每週用量彙總", "monthly": "每月用量彙總"}
	switch language {
	case "zh":
		if title := zh[kind]; title != "" {
			return title
		}
		return kind + " 用量汇总"
	case "zh-Hant":
		if title := hant[kind]; title != "" {
			return title
		}
		return kind + " 用量彙總"
	}
	if title := en[kind]; title != "" {
		return title
	}
	return kind + " usage summary"
}

func summaryBody(kind, period string, totals usageTotals, language string) string {
	requests := totals.Succeeded + totals.Failed
	tokens := compactTokens(totals.Tokens, language)
	switch language {
	case "zh":
		return fmt.Sprintf("周期：%s\n请求：%d（成功 %d，失败 %d）\nTokens：%s\n积分：%.2f\n费用：¥%.2f",
			period, requests, totals.Succeeded, totals.Failed, tokens, totals.Credit, totals.Cost)
	case "zh-Hant":
		return fmt.Sprintf("週期：%s\n請求：%d（成功 %d，失敗 %d）\nTokens：%s\n積分：%.2f\n費用：¥%.2f",
			period, requests, totals.Succeeded, totals.Failed, tokens, totals.Credit, totals.Cost)
	default:
		return fmt.Sprintf("Period: %s\nRequests: %d (%d succeeded, %d failed)\nTokens: %s\nCredit: %.2f\nCost: ¥%.2f",
			period, requests, totals.Succeeded, totals.Failed, tokens, totals.Credit, totals.Cost)
	}
}

// compactTokens keeps usage summaries readable at a glance: Chinese uses
// 万/亿, while English uses K/M/B. Values below the smallest unit stay exact.
func compactTokens(value int64, language string) string {
	if value < 0 {
		value = 0
	}
	switch language {
	case "zh", "zh-Hant":
		wan, yi := "万", "亿"
		if language == "zh-Hant" {
			wan, yi = "萬", "億"
		}
		if value >= 100_000_000 {
			return compactNumber(float64(value)/100_000_000, 2) + " " + yi
		}
		if value >= 10_000 {
			return compactNumber(float64(value)/10_000, 2) + " " + wan
		}
	default:
		if value >= 1_000_000_000 {
			return compactNumber(float64(value)/1_000_000_000, 2) + "B"
		}
		if value >= 1_000_000 {
			return compactNumber(float64(value)/1_000_000, 2) + "M"
		}
		if value >= 1_000 {
			return compactNumber(float64(value)/1_000, 2) + "K"
		}
	}
	return groupedInteger(value)
}

func compactNumber(value float64, maxDecimals int) string {
	text := strconv.FormatFloat(value, 'f', maxDecimals, 64)
	text = strings.TrimRight(text, "0")
	text = strings.TrimRight(text, ".")
	return text
}

func groupedInteger(value int64) string {
	text := strconv.FormatInt(value, 10)
	if len(text) <= 3 {
		return text
	}
	var builder strings.Builder
	first := len(text) % 3
	if first > 0 {
		builder.WriteString(text[:first])
	}
	for i := first; i < len(text); i += 3 {
		if builder.Len() > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(text[i : i+3])
	}
	return builder.String()
}

func joinedReasons(reasons []string, language string) string {
	zh := map[string]string{
		"need_relogin":       "需要重新登录",
		"auto_disabled":      "自动停用",
		"cooling":            "冷却中",
		"consecutive_errors": "连续错误",
	}
	hant := map[string]string{
		"need_relogin":       "需要重新登入",
		"auto_disabled":      "自動停用",
		"cooling":            "冷卻中",
		"consecutive_errors": "連續錯誤",
	}
	out := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		label := ""
		switch language {
		case "zh":
			label = zh[reason]
		case "zh-Hant":
			label = hant[reason]
		}
		if label != "" {
			out = append(out, label)
		} else {
			out = append(out, reason)
		}
	}
	return strings.Join(out, ", ")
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
