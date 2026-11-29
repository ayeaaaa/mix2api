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
)

const defaultQueueSize = 128

var channelOrder = []string{ChannelTelegram, ChannelEmail, ChannelWebhook, ChannelPushPlus}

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
	queue      chan Event

	stateMu        sync.Mutex
	state          persistedState
	stateLoaded    bool
	lastDeliveries []DeliveryRecord

	configMu sync.Mutex

	runMu         sync.Mutex
	runCtx        context.Context
	workerStarted bool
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
		queue:      make(chan Event, opts.QueueSize),
	}
}

func (s *Service) logf(format string, args ...any) {
	if s == nil || s.opts.Logger == nil {
		return
	}
	s.opts.Logger(fmt.Sprintf(format, args...))
}

// CurrentConfig returns the persisted configuration with defaults applied.
func (s *Service) CurrentConfig() Config {
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return DefaultConfig()
	}
	return cfg
}

// View returns the masked panel view.
func (s *Service) View() map[string]any {
	return s.CurrentConfig().View()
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
	message := Message{
		ID:       newMessageID(now),
		Event:    "test",
		Severity: "info",
		Title:    "Test notification",
		Body:     fmt.Sprintf("This is a test notification from %s.", cfg.NodeName),
		Node:     cfg.NodeName,
		TS:       now,
		Data:     map[string]any{"channel": name},
	}
	var failures []error
	for _, target := range names {
		sender := s.senderFor(cfg, target)
		if sender == nil {
			failures = append(failures, fmt.Errorf("notify: channel %s is not configured", target))
			continue
		}
		if err := sender.Send(ctx, message); err != nil {
			failures = append(failures, fmt.Errorf("notify: %s test failed: %s", target, redactConfigError(cfg, err)))
		}
	}
	return errors.Join(failures...)
}

// Notify enqueues an event without blocking. Events are dropped when the
// service is disabled, the event class is disabled, or the queue is full.
func (s *Service) Notify(event Event) {
	if s == nil || strings.TrimSpace(event.Type) == "" {
		return
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return
	}
	if !cfg.Enabled {
		return
	}
	rule, ok := cfg.Events.For(event.Type)
	if !ok || !rule.Enabled {
		return
	}
	select {
	case s.queue <- event:
	default:
		s.logf("notify: event queue full, dropping %s", event.Type)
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
	if s.CurrentConfig().Enabled {
		s.startWorker(ctx)
	}
	<-ctx.Done()
}

func (s *Service) maybeStartWorker() {
	if s == nil {
		return
	}
	s.runMu.Lock()
	ctx := s.runCtx
	started := s.workerStarted
	s.runMu.Unlock()
	if ctx != nil && !started && s.CurrentConfig().Enabled {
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
			case event := <-s.queue:
				s.deliver(ctx, event)
			}
		}
	}()
}

// deliver sends one event to every enabled channel. Channel failures are
// recorded and never block the remaining channels.
func (s *Service) deliver(ctx context.Context, event Event) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		s.logf("notify: load config: %v", err)
		return
	}
	if !cfg.Enabled {
		return
	}
	rule, ok := cfg.Events.For(event.Type)
	if !ok {
		s.logf("notify: unknown event type %q", event.Type)
		return
	}
	if !rule.Enabled {
		return
	}
	now := s.opts.Now()
	cooldown := time.Duration(rule.DedupeMinutes) * time.Minute
	if event.DedupeKey != "" && cooldown > 0 {
		s.stateMu.Lock()
		state := s.stateLocked()
		lastUnix, found := state.LastSent[event.DedupeKey]
		s.stateMu.Unlock()
		if found {
			last := time.Unix(lastUnix, 0)
			if now.Before(last) || now.Sub(last) < cooldown {
				return
			}
		}
	}

	names := make([]string, 0, len(channelOrder))
	for _, name := range channelOrder {
		if cfg.channelEnabled(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		s.logf("notify: no enabled channels for %s", event.Type)
		return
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
	}
	records := make([]DeliveryRecord, 0, len(names))
	delivered := false
	for _, name := range names {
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
			s.logf("notify: channel %s is not configured", name)
			continue
		}
		if err := sender.Send(ctx, message); err != nil {
			record.Error = redactConfigError(cfg, err)
			records = append(records, record)
			s.logf("notify: %s delivery failed for %s: %s", name, event.Type, record.Error)
			continue
		}
		record.OK = true
		records = append(records, record)
		delivered = true
	}

	s.stateMu.Lock()
	s.lastDeliveries = append(s.lastDeliveries, records...)
	if len(s.lastDeliveries) > maxLastDeliveries {
		s.lastDeliveries = append([]DeliveryRecord(nil), s.lastDeliveries[len(s.lastDeliveries)-maxLastDeliveries:]...)
	}
	var saveErr error
	if delivered && event.DedupeKey != "" && cooldown > 0 {
		state := s.stateLocked()
		state.LastSent[event.DedupeKey] = now.Unix()
		saveErr = saveState(s.statePath, *state)
	}
	s.stateMu.Unlock()
	if saveErr != nil {
		s.logf("notify: save state: %v", saveErr)
	}
}

func (s *Service) senderFor(cfg Config, name string) channelSender {
	switch name {
	case ChannelTelegram:
		return &telegramSender{
			token: cfg.Channels.Telegram.Token, chatID: cfg.Channels.Telegram.ChatID,
			endpoint: s.opts.TelegramBaseURL, client: s.opts.Client, retryDelay: s.opts.RetryDelay,
		}
	case ChannelEmail:
		return newEmailSender(cfg.Channels.Email, s.opts.SMTPSend)
	case ChannelWebhook:
		return &webhookSender{
			url: cfg.Channels.Webhook.URL, secret: cfg.Channels.Webhook.Secret,
			client: s.opts.Client, now: s.opts.Now, retryDelay: s.opts.RetryDelay,
		}
	case ChannelPushPlus:
		return &pushplusSender{
			token: cfg.Channels.PushPlus.Token, topic: cfg.Channels.PushPlus.Topic,
			url: s.opts.PushPlusURL, client: s.opts.Client, retryDelay: s.opts.RetryDelay,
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

func redactConfigError(cfg Config, err error) string {
	if err == nil {
		return ""
	}
	return redactText(err.Error(),
		cfg.Channels.Telegram.Token,
		cfg.Channels.Email.Password,
		cfg.Channels.Webhook.Secret,
		cfg.Channels.PushPlus.Token,
	)
}

// Status returns the runtime view used by GET /notifications/status.
func (s *Service) Status() map[string]any {
	if s == nil {
		return map[string]any{"enabled": false, "queue_len": 0, "last_deliveries": []map[string]any{}}
	}
	cfg := s.CurrentConfig()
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
	delete(state.LastSent, key)
	err := saveState(s.statePath, *state)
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
