package notify

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	defaultQueueSize    = 128
	maxDeliveryAttempts = 3
	// A monitor event whose rule disables dedupe still keeps per-channel
	// success markers long enough for a later tick to skip channels that
	// already received it.
	monitorRetryCooldown = 15 * time.Minute
)

var channelOrder = []string{ChannelTelegram, ChannelEmail, ChannelWebhook, ChannelPushPlus}

// queuedEvent carries a notification, its bounded service-level retry attempt,
// the channel subset a retry should target, and an optional monitor claim. A
// nil channels map means every enabled channel; a nil claim means an ordinary
// Notify event.
type queuedEvent struct {
	event    Event
	attempt  int
	channels map[string]bool
	claim    *monitorClaim
}

// monitorClaim is the delivery acknowledgement contract for monitor-originated
// events. Dedupe keys and the summary period are persisted only after every
// enabled channel accepts the message; a permanent failure releases the claim
// so the next monitor tick retries, with per-channel success markers preventing
// duplicate sends to channels that already received it.
type monitorClaim struct {
	keys          []string
	summaryKind   string
	summaryPeriod string
}

func (c *monitorClaim) guardKeys() []string {
	if c == nil {
		return nil
	}
	out := append([]string(nil), c.keys...)
	if c.summaryKind != "" {
		out = append(out, "summary:"+c.summaryKind+":"+c.summaryPeriod)
	}
	return out
}

// Event is one notification request. DedupeKey is required for cooldown
// enforcement; an empty key always delivers.
type Event struct {
	Type      string
	Severity  string
	Title     string
	Body      string
	Data      map[string]any
	DedupeKey string
}

// Options configures the notification service.
type Options struct {
	// AccountsDir is used for the default config/state paths.
	AccountsDir string
	// ConfigPath overrides accounts/notifications.json.
	ConfigPath string
	// StatePath overrides accounts/notifications-state.json.
	StatePath string

	Now        func() time.Time
	Logger     func(string)
	QueueSize  int
	Client     *http.Client
	SMTPSend   SMTPSend
	RetryDelay time.Duration
	// RedactError optionally sanitizes scheduler job error text before it is
	// placed in a notification. Nil uses the built-in URL/bearer/credential
	// redactor.
	RedactError func(string) string

	// Providers supply side-effect-free account snapshots to the account
	// monitor. Providers that do not implement
	// providers.NotificationAccountProvider are ignored.
	Providers []providers.Provider
	// Usage supplies the previous local day/week/month windows for usage
	// summaries. Nil disables summaries.
	Usage UsageAnalytics
	// Language returns the instance default panel language. Notifications use
	// it for human-readable titles and bodies; machine fields stay unchanged.
	Language func() string

	// TelegramBaseURL and PushPlusURL are test seams; empty values use the
	// production endpoints.
	TelegramBaseURL string
	PushPlusURL     string
}

// Service owns notification configuration, queueing, dedupe and delivery.
type Service struct {
	opts       Options
	configPath string
	statePath  string
	queue      chan queuedEvent

	stateMu        sync.Mutex
	state          persistedState
	stateLoaded    bool
	lastDeliveries []DeliveryRecord

	configMu sync.Mutex
	// configCache avoids a file read on every usage record. Save refreshes it;
	// panel edits are the only supported mutation path.
	configCache atomic.Pointer[Config]

	monitorMu   sync.Mutex
	errorMu     sync.Mutex
	errorWindow errorWindow

	inflightMu sync.Mutex
	inflight   map[string]bool

	// afterEnqueue is a test seam for the monitor claim handoff. Production
	// services leave it nil.
	afterEnqueue func()

	monitorWG sync.WaitGroup

	runMu         sync.Mutex
	runCtx        context.Context
	workerStarted bool
	monitorStart  bool
}

// NewService returns a notification service. Configuration is loaded lazily so
// constructing the service cannot fail.
func NewService(opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = func(message string) { log.Print(message) }
	}
	if opts.Client == nil {
		opts.Client = defaultHTTPClient()
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.RetryDelay <= 0 {
		opts.RetryDelay = defaultRetryDelay
	}
	accountsDir := strings.TrimSpace(opts.AccountsDir)
	if accountsDir == "" {
		accountsDir = "accounts"
	}
	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		configPath = filepath.Join(accountsDir, "notifications.json")
	}
	statePath := strings.TrimSpace(opts.StatePath)
	if statePath == "" {
		statePath = filepath.Join(accountsDir, "notifications-state.json")
	}
	return &Service{
		opts:       opts,
		configPath: configPath,
		statePath:  statePath,
		queue:      make(chan queuedEvent, opts.QueueSize),
	}
}

func (s *Service) logf(format string, args ...any) {
	if s == nil || s.opts.Logger == nil {
		return
	}
	s.opts.Logger(fmt.Sprintf(format, args...))
}

// currentConfig returns the persisted configuration with defaults applied.
// It is unexported because it contains raw credentials; panel callers must use
// View(), which masks every secret.
func (s *Service) currentConfig() Config {
	if cached := s.configCache.Load(); cached != nil {
		return *cached
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return DefaultConfig()
	}
	s.configCache.Store(&cfg)
	return cfg
}

// language follows the instance's panel language. Per-browser overrides are
// intentionally not used because one outbound message has one language.
func (s *Service) language() string {
	if s == nil || s.opts.Language == nil {
		return "zh"
	}
	language := strings.TrimSpace(s.opts.Language())
	if language == "" {
		return "zh"
	}
	return notificationLanguage(language)
}

// View returns the masked panel view.
func (s *Service) View() map[string]any {
	return s.currentConfig().View()
}

// Save merges a panel patch into the persisted config and returns the masked
// view. Empty secrets keep their previous value; clear_* explicitly clears
// them.
func (s *Service) Save(ctx context.Context, patch map[string]any) (map[string]any, error) {
	if s == nil {
		return nil, errors.New("notify: service is nil")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return nil, fmt.Errorf("notify: load config: %w", err)
	}
	if err := applyPatch(&cfg, patch); err != nil {
		return nil, fmt.Errorf("notify: %w", err)
	}
	if err := saveConfig(s.configPath, &cfg); err != nil {
		return nil, err
	}
	s.configCache.Store(&cfg)
	view := cfg.View()
	s.maybeStartWorker()
	return view, nil
}

// Test sends a fixed test message to one channel, or all enabled channels when
// channel is empty or "all". It always uses the persisted config.
func (s *Service) Test(ctx context.Context, channel string) error {
	if s == nil {
		return errors.New("notify: service is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return fmt.Errorf("notify: load config: %w", err)
	}
	name := strings.ToLower(strings.TrimSpace(channel))
	var names []string
	if name == "" || name == "all" {
		for _, candidate := range channelOrder {
			if cfg.channelEnabled(candidate) {
				names = append(names, candidate)
			}
		}
		if len(names) == 0 {
			return errors.New("notify: no enabled channels")
		}
	} else {
		switch name {
		case ChannelTelegram, ChannelEmail, ChannelWebhook, ChannelPushPlus:
		default:
			return fmt.Errorf("notify: unknown channel %q", name)
		}
		if !cfg.channelEnabled(name) {
			return fmt.Errorf("notify: channel %s is not enabled", name)
		}
		names = []string{name}
	}
	now := s.opts.Now()
	language := s.language()
	message := Message{
		ID:       newMessageID(now),
		Event:    "test",
		Severity: "info",
		Title:    localizedText(language, "通知测试", "Test notification", "通知測試"),
		Body:     fmt.Sprintf(localizedText(language, "这是一条来自 %s 的测试通知。", "This is a test notification from %s.", "這是一則來自 %s 的測試通知。"), cfg.NodeName),
		Node:     cfg.NodeName,
		TS:       now,
		Data:     map[string]any{"channel": name},
		Language: language,
	}
	var failures []error
	testCtx, cancel := context.WithTimeout(ctx, testSendTimeout)
	defer cancel()
	for _, target := range names {
		sender := s.senderForAttempts(cfg, target, 1)
		if sender == nil {
			failures = append(failures, fmt.Errorf("notify: channel %s is not configured", target))
			continue
		}
		if err := sender.Send(testCtx, message); err != nil {
			failures = append(failures, fmt.Errorf("notify: %s test failed: %s", target, redactConfigError(cfg, err)))
		}
	}
	return errors.Join(failures...)
}

// Notify enqueues an event without blocking. Events are dropped when the
// service is disabled, the event class is disabled, or the queue is full.
func (s *Service) Notify(event Event) {
	_ = s.enqueue(event)
}

// enqueue is the shared enqueue primitive. Monitors use its boolean result to
// decide whether to claim their persistent dedupe key.
func (s *Service) enqueue(event Event) bool {
	return s.enqueueClaimed(event, nil)
}

func (s *Service) enqueueClaimed(event Event, claim *monitorClaim) bool {
	if s == nil || strings.TrimSpace(event.Type) == "" {
		return false
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return false
	}
	if !cfg.Enabled {
		return false
	}
	rule, ok := cfg.Events.For(event.Type)
	if !ok || !rule.Enabled {
		return false
	}
	select {
	case s.queue <- queuedEvent{event: event, claim: claim}:
		if s.afterEnqueue != nil {
			s.afterEnqueue()
		}
		return true
	default:
		s.logf("notify: event queue full, dropping %s", event.Type)
		return false
	}
}

// Run starts the delivery worker when notifications are enabled and blocks
// until ctx is canceled. Enabling notifications later through Save also starts
// the worker if Run has already been called.
func (s *Service) Run(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.runMu.Lock()
	s.runCtx = ctx
	s.runMu.Unlock()
	if s.currentConfig().Enabled {
		s.startWorker(ctx)
	}
	s.startMonitors(ctx)
	<-ctx.Done()
	s.monitorWG.Wait()
}

func (s *Service) maybeStartWorker() {
	if s == nil {
		return
	}
	s.runMu.Lock()
	ctx := s.runCtx
	started := s.workerStarted
	s.runMu.Unlock()
	cfg := s.currentConfig()
	if ctx != nil && !started && cfg.Enabled && cfg.HasEnabledChannel() {
		s.startWorker(ctx)
	}
}

func (s *Service) startWorker(ctx context.Context) {
	if ctx == nil {
		return
	}
	s.runMu.Lock()
	if s.workerStarted {
		s.runMu.Unlock()
		return
	}
	s.workerStarted = true
	s.runMu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-s.queue:
				s.processJob(ctx, job)
			}
		}
	}()
}

// processJob delivers one event and schedules up to maxDeliveryAttempts
// bounded retries when any channel failed. Successful channels are marked
// deduped per channel, so retries only reach channels that have not succeeded.
// A monitor claim is acknowledged only after every enabled channel accepted
// the message and released when every attempt failed.
func (s *Service) processJob(ctx context.Context, job queuedEvent) {
	outcome := s.deliverChannels(ctx, job.event, job.channels, job.event.DedupeKey, job.claim)
	if outcome.complete {
		s.ackMonitorClaim(job.claim)
	} else if !outcome.failed || job.attempt+1 >= maxDeliveryAttempts {
		s.releaseMonitorClaim(job.claim)
	}
	if !outcome.failed || job.attempt+1 >= maxDeliveryAttempts {
		return
	}
	retryChannels := make(map[string]bool, len(outcome.failedChannels))
	for _, name := range outcome.failedChannels {
		retryChannels[name] = true
	}
	delay := time.Duration(job.attempt+1) * s.opts.RetryDelay
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			s.releaseMonitorClaim(job.claim)
			return
		case <-timer.C:
		}
		retry := queuedEvent{event: job.event, attempt: job.attempt + 1, channels: retryChannels, claim: job.claim}
		select {
		case s.queue <- retry:
		default:
			s.logf("notify: retry queue full, dropping %s", job.event.Type)
			s.releaseMonitorClaim(job.claim)
		}
	}()
}

// deliveryOutcome separates "at least one channel accepted" from "every enabled
// channel is satisfied". Monitor claims are acknowledged only for the latter;
// successful channels are marked per channel so a later retry does not send
// duplicates to them.
type deliveryOutcome struct {
	failed         bool
	failedChannels []string
	complete       bool
}

// deliver sends one event to every enabled channel that is not already inside
// its own dedupe window.
func (s *Service) deliver(ctx context.Context, event Event) bool {
	return s.deliverChannels(ctx, event, nil, event.DedupeKey, nil).failed
}

// deliverChannels is the internal delivery primitive. A non-nil only map
// limits this attempt to the named channels (used by retries); a non-nil claim
// also persists per-channel success so a later monitor tick retries only the
// channels that have not received the event.
func (s *Service) deliverChannels(ctx context.Context, event Event, only map[string]bool, dedupeKey string, claim *monitorClaim) deliveryOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return deliveryOutcome{}
	}
	if !cfg.Enabled {
		return deliveryOutcome{}
	}
	rule, ok := cfg.Events.For(event.Type)
	if !ok {
		s.logf("notify: unknown event type %q", event.Type)
		return deliveryOutcome{}
	}
	if !rule.Enabled {
		return deliveryOutcome{}
	}
	now := s.opts.Now()
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	var lastSent, monitorDelivered map[string]int64
	if (dedupeKey != "" && cooldown > 0) || claim != nil {
		s.stateMu.Lock()
		state := s.stateLocked()
		if dedupeKey != "" && cooldown > 0 {
			lastSent = make(map[string]int64, len(state.LastSent))
			for key, value := range state.LastSent {
				lastSent[key] = value
			}
		}
		if claim != nil {
			monitorDelivered = make(map[string]int64, len(state.MonitorDelivered))
			for key, value := range state.MonitorDelivered {
				monitorDelivered[key] = value
			}
		}
		s.stateMu.Unlock()
	}
	monitorCooldown := cooldown
	if claim != nil && monitorCooldown <= 0 {
		monitorCooldown = monitorRetryCooldown
	}

	names := make([]string, 0, len(channelOrder))
	for _, name := range channelOrder {
		if only != nil && !only[name] {
			continue
		}
		if cfg.channelEnabled(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		s.logf("notify: no enabled channels for %s", event.Type)
		return deliveryOutcome{}
	}
	severity := event.Severity
	if severity == "" {
		severity = "info"
	}
	data := event.Data
	if data == nil {
		data = map[string]any{}
	}
	message := Message{
		ID:       newMessageID(now),
		Event:    event.Type,
		Severity: severity,
		Title:    event.Title,
		Body:     event.Body,
		Node:     cfg.NodeName,
		TS:       now,
		Data:     data,
		Language: s.language(),
	}
	records := make([]DeliveryRecord, 0, len(names))
	sentChannels := make([]string, 0, len(names))
	failedChannels := make([]string, 0, len(names))
	for _, name := range names {
		if dedupeFresh(lastSent, dedupeKey, name, now, cooldown) {
			continue
		}
		if claim != nil && monitorChannelFresh(monitorDelivered, claim.guardKeys(), name, now, monitorCooldown) {
			continue
		}
		sender := s.senderFor(cfg, name)
		record := DeliveryRecord{
			At:       now,
			Event:    event.Type,
			Title:    event.Title,
			Severity: severity,
			Channel:  name,
		}
		if sender == nil {
			record.Error = "channel is not configured"
			records = append(records, record)
			failedChannels = append(failedChannels, name)
			s.logf("notify: channel %s is not configured", name)
			continue
		}
		if err := sender.Send(ctx, message); err != nil {
			record.Error = redactConfigError(cfg, err)
			records = append(records, record)
			failedChannels = append(failedChannels, name)
			s.logf("notify: %s delivery failed for %s: %s", name, event.Type, record.Error)
			continue
		}
		record.OK = true
		records = append(records, record)
		sentChannels = append(sentChannels, name)
	}

	s.stateMu.Lock()
	s.lastDeliveries = append(s.lastDeliveries, records...)
	if len(s.lastDeliveries) > maxLastDeliveries {
		s.lastDeliveries = append([]DeliveryRecord(nil), s.lastDeliveries[len(s.lastDeliveries)-maxLastDeliveries:]...)
	}
	var saveErr error
	if len(sentChannels) > 0 && ((dedupeKey != "" && cooldown > 0) || claim != nil) {
		state := s.stateLocked()
		if dedupeKey != "" && cooldown > 0 {
			for _, name := range sentChannels {
				state.LastSent[channelDedupeKey(dedupeKey, name)] = now.Unix()
			}
		}
		if claim != nil {
			for _, key := range claim.guardKeys() {
				for _, name := range sentChannels {
					state.MonitorDelivered[monitorDeliveredKey(key, name)] = now.Unix()
				}
			}
		}
		saveErr = saveState(s.statePath, *state)
	}
	s.stateMu.Unlock()
	if saveErr != nil {
		s.logf("notify: save state: %v", saveErr)
	}
	return deliveryOutcome{
		failed:         len(failedChannels) > 0,
		failedChannels: failedChannels,
		complete:       len(failedChannels) == 0,
	}
}

// dedupeFresh reports whether the event was already delivered to channel
// within cooldown. The exact event key is accepted as a legacy all-channel
// marker; new writes use a per-channel key.
func dedupeFresh(lastSent map[string]int64, eventKey, channel string, now time.Time, cooldown time.Duration) bool {
	if eventKey == "" || cooldown <= 0 {
		return false
	}
	if lastUnix, found := lastSent[eventKey]; found && freshDedupe(lastUnix, now, cooldown) {
		return true
	}
	lastUnix, found := lastSent[channelDedupeKey(eventKey, channel)]
	return found && freshDedupe(lastUnix, now, cooldown)
}

func monitorDeliveredKey(claimKey, channel string) string {
	return claimKey + "\x00" + channel
}

// monitorChannelFresh reports whether channel already received a monitor event
// covering every supplied claim key. A batch must be complete for the channel
// before it is skipped on a later tick.
func monitorChannelFresh(delivered map[string]int64, keys []string, channel string, now time.Time, cooldown time.Duration) bool {
	if len(keys) == 0 || cooldown <= 0 {
		return false
	}
	for _, key := range keys {
		lastUnix, found := delivered[monitorDeliveredKey(key, channel)]
		if !found || !freshDedupe(lastUnix, now, cooldown) {
			return false
		}
	}
	return true
}

func freshDedupe(lastUnix int64, now time.Time, cooldown time.Duration) bool {
	last := time.Unix(lastUnix, 0)
	return now.Before(last) || now.Sub(last) < cooldown
}

func channelDedupeKey(eventKey, channel string) string {
	return eventKey + "\x00" + channel
}

func (s *Service) senderFor(cfg Config, name string) channelSender {
	return s.senderForAttempts(cfg, name, 0)
}

// senderForAttempts builds a channel sender. attempts <= 0 uses the channel's
// production retry policy; panel test sends pass 1 for a single attempt.
func (s *Service) senderForAttempts(cfg Config, name string, attempts int) channelSender {
	switch name {
	case ChannelTelegram:
		return &telegramSender{
			token: cfg.Channels.Telegram.Token, chatID: cfg.Channels.Telegram.ChatID,
			endpoint: s.opts.TelegramBaseURL, client: s.opts.Client, retryDelay: s.opts.RetryDelay,
			attempts: attempts,
		}
	case ChannelEmail:
		return newEmailSender(cfg.Channels.Email, s.opts.SMTPSend)
	case ChannelWebhook:
		return &webhookSender{
			url: cfg.Channels.Webhook.URL, secret: cfg.Channels.Webhook.Secret,
			client: s.opts.Client, now: s.opts.Now, retryDelay: s.opts.RetryDelay,
			attempts: attempts,
		}
	case ChannelPushPlus:
		return &pushplusSender{
			token: cfg.Channels.PushPlus.Token, topic: cfg.Channels.PushPlus.Topic,
			url: s.opts.PushPlusURL, client: s.opts.Client, retryDelay: s.opts.RetryDelay,
			attempts: attempts,
		}
	default:
		return nil
	}
}

func (c Config) channelEnabled(name string) bool {
	switch name {
	case ChannelTelegram:
		return c.Channels.Telegram.Enabled
	case ChannelEmail:
		return c.Channels.Email.Enabled
	case ChannelWebhook:
		return c.Channels.Webhook.Enabled
	case ChannelPushPlus:
		return c.Channels.PushPlus.Enabled
	default:
		return false
	}
}

// HasEnabledChannel reports whether at least one delivery channel is enabled.
// Monitors use it to avoid analytics scans and queue churn when no channel can
// possibly receive an event.
func (c Config) HasEnabledChannel() bool {
	for _, name := range channelOrder {
		if c.channelEnabled(name) {
			return true
		}
	}
	return false
}

func redactConfigError(cfg Config, err error) string {
	if err == nil {
		return ""
	}
	return redactText(err.Error(),
		cfg.Channels.Telegram.Token,
		cfg.Channels.Email.Password,
		cfg.Channels.Webhook.URL,
		cfg.Channels.Webhook.Secret,
		cfg.Channels.PushPlus.Token,
	)
}

// Status returns the runtime view used by GET /notifications/status.
func (s *Service) Status() map[string]any {
	if s == nil {
		return map[string]any{"enabled": false, "queue_len": 0, "last_deliveries": []map[string]any{}}
	}
	cfg := s.currentConfig()
	s.stateMu.Lock()
	deliveries := append([]DeliveryRecord(nil), s.lastDeliveries...)
	s.stateMu.Unlock()
	records := make([]map[string]any, 0, len(deliveries))
	for _, delivery := range deliveries {
		records = append(records, map[string]any{
			"at":       delivery.At.Format("2006-01-02 15:04:05"),
			"event":    delivery.Event,
			"title":    delivery.Title,
			"severity": delivery.Severity,
			"channel":  delivery.Channel,
			"ok":       delivery.OK,
			"error":    delivery.Error,
		})
	}
	return map[string]any{
		"enabled":   cfg.Enabled,
		"queue_len": len(s.queue),
		"channels": map[string]any{
			ChannelTelegram: cfg.Channels.Telegram.Enabled,
			ChannelEmail:    cfg.Channels.Email.Enabled,
			ChannelWebhook:  cfg.Channels.Webhook.Enabled,
			ChannelPushPlus: cfg.Channels.PushPlus.Enabled,
		},
		"last_deliveries": records,
	}
}

// ClearDedupe removes a persisted dedupe key. Monitors call it when an account
// or job recovers so a later failure can alert immediately.
func (s *Service) ClearDedupe(key string) {
	if s == nil || strings.TrimSpace(key) == "" {
		return
	}
	s.stateMu.Lock()
	state := s.stateLocked()
	prefixes := []string{key + "\x00", key + ":"}
	removed := false
	for stored := range state.LastSent {
		if stored == key {
			delete(state.LastSent, stored)
			removed = true
			continue
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(stored, prefix) {
				delete(state.LastSent, stored)
				removed = true
				break
			}
		}
	}
	for stored := range state.MonitorDelivered {
		for _, prefix := range prefixes {
			if strings.HasPrefix(stored, prefix) {
				delete(state.MonitorDelivered, stored)
				removed = true
				break
			}
		}
	}
	for stored := range state.MonitorAttempted {
		if stored == key {
			delete(state.MonitorAttempted, stored)
			removed = true
			continue
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(stored, prefix) {
				delete(state.MonitorAttempted, stored)
				removed = true
				break
			}
		}
	}
	var err error
	if removed {
		err = saveState(s.statePath, *state)
	}
	s.stateMu.Unlock()
	if err != nil {
		s.logf("notify: save state: %v", err)
	}
}

// LastSummary returns the last period marker stored for a summary kind.
func (s *Service) LastSummary(kind string) string {
	if s == nil {
		return ""
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.stateLocked().Summaries[kind]
}

// MarkSummary records the last sent period for a summary kind.
func (s *Service) MarkSummary(kind, period string) {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	state := s.stateLocked()
	state.Summaries[kind] = period
	err := saveState(s.statePath, *state)
	s.stateMu.Unlock()
	if err != nil {
		s.logf("notify: save state: %v", err)
	}
}

func (s *Service) stateLocked() *persistedState {
	if !s.stateLoaded {
		state, err := loadState(s.statePath)
		if err != nil {
			s.logf("notify: load state: %v", err)
			state = newPersistedState()
		}
		s.state = state
		s.stateLoaded = true
	}
	return &s.state
}

var messageSequence atomic.Uint64

func newMessageID(now time.Time) string {
	return fmt.Sprintf("%d-%d", now.UnixNano(), messageSequence.Add(1))
}
