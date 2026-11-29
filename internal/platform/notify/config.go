// Package notify implements the notification center: persisted configuration,
// channel adapters, event queueing, dedupe and delivery status. It is a
// standalone platform package; API handlers and runtime monitors are wired by
// the application layer.
package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
)

const (
	ChannelTelegram = "telegram"
	ChannelEmail    = "email"
	ChannelWebhook  = "webhook"
	ChannelPushPlus = "pushplus"

	EventAccountOffline  = "account_offline"
	EventJobFailed       = "job_failed"
	EventLowCredits      = "low_credits"
	EventRequestErrors   = "request_errors"
	EventAccountAbnormal = "account_abnormal"
	EventUsageSummary    = "usage_summary"

	defaultEmailPort  = 587
	defaultClock      = "09:00"
	summaryClockRunes = 5
)

// Config is the root notification configuration persisted at
// accounts/notifications.json.
type Config struct {
	Enabled    bool       `json:"enabled"`
	NodeName   string     `json:"node_name"`
	Channels   Channels   `json:"channels"`
	Events     Events     `json:"events"`
	Thresholds Thresholds `json:"thresholds"`
	Summaries  Summaries  `json:"summaries"`
}

// Channels groups the four delivery channels.
type Channels struct {
	Telegram TelegramChannel `json:"telegram"`
	Email    EmailChannel    `json:"email"`
	Webhook  WebhookChannel  `json:"webhook"`
	PushPlus PushPlusChannel `json:"pushplus"`
}

// TelegramChannel carries bot credentials and the destination chat.
type TelegramChannel struct {
	Enabled bool   `json:"enabled"`
	Token   string `json:"token,omitempty"`
	ChatID  string `json:"chat_id"`
}

// EmailChannel carries SMTP delivery settings.
type EmailChannel struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	TLS      string `json:"tls"`
}

// WebhookChannel carries the destination URL and optional HMAC secret.
type WebhookChannel struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
	Secret  string `json:"secret,omitempty"`
}

// PushPlusChannel carries the PushPlus token and optional topic.
type PushPlusChannel struct {
	Enabled bool   `json:"enabled"`
	Token   string `json:"token,omitempty"`
	Topic   string `json:"topic"`
}

// EventConfig controls one event class. DedupeMinutes is the persistent
// cooldown for events carrying a DedupeKey; zero disables dedupe.
type EventConfig struct {
	Enabled       bool `json:"enabled"`
	DedupeMinutes int  `json:"dedupe_minutes"`
}

// UnmarshalJSON accepts both the object form and a bare boolean, so older or
// hand-written config files can write {"account_offline": true}.
func (e *EventConfig) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		type plain EventConfig
		value := plain(*e)
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return err
		}
		*e = EventConfig(value)
		return nil
	}
	var enabled bool
	if err := json.Unmarshal(trimmed, &enabled); err != nil {
		return err
	}
	e.Enabled = enabled
	return nil
}

// Events groups event toggles and cooldowns.
type Events struct {
	AccountOffline  EventConfig `json:"account_offline"`
	JobFailed       EventConfig `json:"job_failed"`
	LowCredits      EventConfig `json:"low_credits"`
	RequestErrors   EventConfig `json:"request_errors"`
	AccountAbnormal EventConfig `json:"account_abnormal"`
	UsageSummary    EventConfig `json:"usage_summary"`
}

// For returns the settings for an event type.
func (e Events) For(eventType string) (EventConfig, bool) {
	switch eventType {
	case EventAccountOffline:
		return e.AccountOffline, true
	case EventJobFailed:
		return e.JobFailed, true
	case EventLowCredits:
		return e.LowCredits, true
	case EventRequestErrors:
		return e.RequestErrors, true
	case EventAccountAbnormal:
		return e.AccountAbnormal, true
	case EventUsageSummary:
		return e.UsageSummary, true
	default:
		return EventConfig{}, false
	}
}

// Thresholds carries the tunable detection thresholds.
type Thresholds struct {
	LowCreditPercent float64 `json:"low_credit_percent"`
	ErrorRatePercent float64 `json:"error_rate_percent"`
	MinRequests      int     `json:"min_requests"`
	WindowMinutes    int     `json:"window_minutes"`
}

// Summaries groups the daily/weekly/monthly schedules.
type Summaries struct {
	Daily   SummaryConfig `json:"daily"`
	Weekly  SummaryConfig `json:"weekly"`
	Monthly SummaryConfig `json:"monthly"`
}

// SummaryConfig is one local-time summary schedule.
type SummaryConfig struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"`
}

// DefaultConfig returns the safe defaults: notifications off, channels empty,
// every event enabled with the documented cooldowns, and 09:00 summaries.
func DefaultConfig() Config {
	return Config{
		Enabled:  false,
		NodeName: defaultNodeName(),
		Channels: Channels{
			Email: EmailChannel{Port: defaultEmailPort, TLS: "starttls"},
		},
		Events: Events{
			AccountOffline:  EventConfig{Enabled: true, DedupeMinutes: 30},
			JobFailed:       EventConfig{Enabled: true, DedupeMinutes: 24 * 60},
			LowCredits:      EventConfig{Enabled: true, DedupeMinutes: 24 * 60},
			RequestErrors:   EventConfig{Enabled: true, DedupeMinutes: 15},
			AccountAbnormal: EventConfig{Enabled: true, DedupeMinutes: 30},
			UsageSummary:    EventConfig{Enabled: true, DedupeMinutes: 0},
		},
		Thresholds: Thresholds{
			LowCreditPercent: 10,
			ErrorRatePercent: 20,
			MinRequests:      20,
			WindowMinutes:    5,
		},
		Summaries: Summaries{
			Daily:   SummaryConfig{Enabled: true, Time: defaultClock},
			Weekly:  SummaryConfig{Enabled: true, Time: defaultClock},
			Monthly: SummaryConfig{Enabled: true, Time: defaultClock},
		},
	}
}

func defaultNodeName() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "mix2api"
	}
	return strings.TrimSpace(host)
}

// Validate checks the fields required by enabled channels and the format of
// all user-provided values. Disabled channels are never validated.
func (c Config) Validate() error {
	if c.Channels.Telegram.Enabled {
		if strings.TrimSpace(c.Channels.Telegram.Token) == "" {
			return errors.New("telegram token is required when enabled")
		}
		if strings.TrimSpace(c.Channels.Telegram.ChatID) == "" {
			return errors.New("telegram chat_id is required when enabled")
		}
	}
	if c.Channels.Email.Enabled {
		if strings.TrimSpace(c.Channels.Email.Host) == "" {
			return errors.New("email host is required when enabled")
		}
		if c.Channels.Email.Port < 1 || c.Channels.Email.Port > 65535 {
			return errors.New("email port must be between 1 and 65535")
		}
		switch strings.ToLower(strings.TrimSpace(c.Channels.Email.TLS)) {
		case "starttls", "ssl", "none":
		default:
			return errors.New("email tls must be starttls, ssl or none")
		}
		if strings.TrimSpace(c.Channels.Email.From) == "" {
			return errors.New("email from is required when enabled")
		}
		if _, err := mail.ParseAddress(strings.TrimSpace(c.Channels.Email.From)); err != nil {
			return errors.New("email from must be a valid address")
		}
		if strings.TrimSpace(c.Channels.Email.Username) != "" && strings.TrimSpace(c.Channels.Email.Password) == "" {
			return errors.New("email password is required when username is set")
		}
		recipients := parseRecipients(c.Channels.Email.To)
		if len(recipients) == 0 {
			return errors.New("email to is required when enabled")
		}
		for _, recipient := range recipients {
			if _, err := mail.ParseAddress(recipient); err != nil {
				return fmt.Errorf("email to contains an invalid address: %s", recipient)
			}
		}
	}
	if c.Channels.Webhook.Enabled {
		raw := strings.TrimSpace(c.Channels.Webhook.URL)
		if raw == "" {
			return errors.New("webhook url is required when enabled")
		}
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("webhook url must be http or https")
		}
	}
	if c.Channels.PushPlus.Enabled && strings.TrimSpace(c.Channels.PushPlus.Token) == "" {
		return errors.New("pushplus token is required when enabled")
	}
	for name, summary := range map[string]SummaryConfig{
		"daily": c.Summaries.Daily, "weekly": c.Summaries.Weekly, "monthly": c.Summaries.Monthly,
	} {
		if _, err := parseClock(summary.Time); err != nil {
			return fmt.Errorf("%s summary time must be HH:MM", name)
		}
	}
	return nil
}

// View returns the panel-visible configuration. Secret fields are replaced by
// a set flag and a fixed mask; raw values never leave this method.
func (c Config) View() map[string]any {
	return map[string]any{
		"enabled":   c.Enabled,
		"node_name": c.NodeName,
		"channels": map[string]any{
			"telegram": map[string]any{
				"enabled":    c.Channels.Telegram.Enabled,
				"chat_id":    c.Channels.Telegram.ChatID,
				"token_set":  c.Channels.Telegram.Token != "",
				"token_hint": secretHint(c.Channels.Telegram.Token),
			},
			"email": map[string]any{
				"enabled":       c.Channels.Email.Enabled,
				"host":          c.Channels.Email.Host,
				"port":          c.Channels.Email.Port,
				"username":      c.Channels.Email.Username,
				"from":          c.Channels.Email.From,
				"to":            c.Channels.Email.To,
				"tls":           c.Channels.Email.TLS,
				"password_set":  c.Channels.Email.Password != "",
				"password_hint": secretHint(c.Channels.Email.Password),
			},
			"webhook": map[string]any{
				"enabled":     c.Channels.Webhook.Enabled,
				"url_set":     c.Channels.Webhook.URL != "",
				"url_hint":    webhookURLHint(c.Channels.Webhook.URL),
				"secret_set":  c.Channels.Webhook.Secret != "",
				"secret_hint": secretHint(c.Channels.Webhook.Secret),
			},
			"pushplus": map[string]any{
				"enabled":    c.Channels.PushPlus.Enabled,
				"topic":      c.Channels.PushPlus.Topic,
				"token_set":  c.Channels.PushPlus.Token != "",
				"token_hint": secretHint(c.Channels.PushPlus.Token),
			},
		},
		"events": map[string]any{
			"account_offline":  eventView(c.Events.AccountOffline),
			"job_failed":       eventView(c.Events.JobFailed),
			"low_credits":      eventView(c.Events.LowCredits),
			"request_errors":   eventView(c.Events.RequestErrors),
			"account_abnormal": eventView(c.Events.AccountAbnormal),
			"usage_summary":    eventView(c.Events.UsageSummary),
		},
		"thresholds": map[string]any{
			"low_credit_percent": c.Thresholds.LowCreditPercent,
			"error_rate_percent": c.Thresholds.ErrorRatePercent,
			"min_requests":       c.Thresholds.MinRequests,
			"window_minutes":     c.Thresholds.WindowMinutes,
		},
		"summaries": map[string]any{
			"daily":   map[string]any{"enabled": c.Summaries.Daily.Enabled, "time": c.Summaries.Daily.Time},
			"weekly":  map[string]any{"enabled": c.Summaries.Weekly.Enabled, "time": c.Summaries.Weekly.Time},
			"monthly": map[string]any{"enabled": c.Summaries.Monthly.Enabled, "time": c.Summaries.Monthly.Time},
		},
	}
}

func eventView(cfg EventConfig) map[string]any {
	return map[string]any{"enabled": cfg.Enabled, "dedupe_minutes": cfg.DedupeMinutes}
}

func secretHint(secret string) string {
	if secret == "" {
		return ""
	}
	return "********"
}

// webhookURLHint exposes only the scheme and host of a webhook URL. Paths,
// queries and userinfo are commonly bearer tokens (Slack/Discord-style), so
// they never leave the panel view.
func webhookURLHint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "********"
	}
	scheme := parsed.Scheme
	if scheme == "" {
		scheme = "https"
	}
	return scheme + "://" + parsed.Host + "/..."
}

func parseRecipients(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if value := strings.TrimSpace(field); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func parseClock(value string) (int, error) {
	value = strings.TrimSpace(value)
	if len(value) != summaryClockRunes || value[2] != ':' {
		return 0, errors.New("invalid clock")
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	if value[0] < '0' || value[0] > '9' || value[1] < '0' || value[1] > '9' ||
		value[3] < '0' || value[3] > '9' || value[4] < '0' || value[4] > '9' {
		return 0, errors.New("invalid clock")
	}
	if hour > 23 || minute > 59 {
		return 0, errors.New("invalid clock")
	}
	return hour*60 + minute, nil
}

// loadConfig reads path into DefaultConfig so files written by older versions
// keep new defaults. A missing file is not an error.
func loadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			normalizeConfig(&cfg)
			return cfg, nil
		}
		return cfg, fmt.Errorf("notify: read config: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("notify: decode config: %w", err)
	}
	if looksLikeWorkBuddyAccount(data) {
		return cfg, fmt.Errorf("notify: config path %s is a WorkBuddy account file", filepath.Base(path))
	}
	normalizeConfig(&cfg)
	return cfg, nil
}

// saveConfig normalizes, validates and atomically writes the config at 0600.
func saveConfig(path string, cfg *Config) error {
	if err := ensureNotWorkBuddyAccount(path); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	normalizeConfig(cfg)
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("notify: encode config: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("notify: create config directory: %w", err)
	}
	if err := secrets.WritePrivate(path, data); err != nil {
		return fmt.Errorf("notify: write config: %w", err)
	}
	return nil
}

func normalizeConfig(cfg *Config) {
	if cfg == nil {
		return
	}
	cfg.NodeName = strings.TrimSpace(cfg.NodeName)
	if cfg.NodeName == "" {
		cfg.NodeName = defaultNodeName()
	}
	cfg.Channels.Telegram.Token = strings.TrimSpace(cfg.Channels.Telegram.Token)
	cfg.Channels.Telegram.ChatID = strings.TrimSpace(cfg.Channels.Telegram.ChatID)
	cfg.Channels.Email.Host = strings.TrimSpace(cfg.Channels.Email.Host)
	cfg.Channels.Email.Username = strings.TrimSpace(cfg.Channels.Email.Username)
	cfg.Channels.Email.From = strings.TrimSpace(cfg.Channels.Email.From)
	cfg.Channels.Email.To = strings.TrimSpace(cfg.Channels.Email.To)
	cfg.Channels.Email.TLS = strings.ToLower(strings.TrimSpace(cfg.Channels.Email.TLS))
	if cfg.Channels.Email.TLS == "" {
		cfg.Channels.Email.TLS = "starttls"
	}
	if cfg.Channels.Email.Port == 0 {
		cfg.Channels.Email.Port = defaultEmailPort
	}
	cfg.Channels.Webhook.URL = strings.TrimSpace(cfg.Channels.Webhook.URL)
	cfg.Channels.PushPlus.Token = strings.TrimSpace(cfg.Channels.PushPlus.Token)
	cfg.Channels.PushPlus.Topic = strings.TrimSpace(cfg.Channels.PushPlus.Topic)

	clampFloat(&cfg.Thresholds.LowCreditPercent, 0, 100)
	clampFloat(&cfg.Thresholds.ErrorRatePercent, 0, 100)
	if cfg.Thresholds.MinRequests < 0 {
		cfg.Thresholds.MinRequests = 0
	}
	if cfg.Thresholds.WindowMinutes < 1 {
		cfg.Thresholds.WindowMinutes = 1
	}
	if cfg.Thresholds.WindowMinutes > 1440 {
		cfg.Thresholds.WindowMinutes = 1440
	}
	for _, event := range []*EventConfig{
		&cfg.Events.AccountOffline, &cfg.Events.JobFailed, &cfg.Events.LowCredits,
		&cfg.Events.RequestErrors, &cfg.Events.AccountAbnormal, &cfg.Events.UsageSummary,
	} {
		if event.DedupeMinutes < 0 {
			event.DedupeMinutes = 0
		}
	}
	for _, summary := range []*SummaryConfig{&cfg.Summaries.Daily, &cfg.Summaries.Weekly, &cfg.Summaries.Monthly} {
		summary.Time = strings.TrimSpace(summary.Time)
		if summary.Time == "" {
			summary.Time = defaultClock
		}
	}
}

func clampFloat(value *float64, minimum, maximum float64) {
	if *value < minimum {
		*value = minimum
	}
	if *value > maximum {
		*value = maximum
	}
}

// applyPatch mutates cfg with a panel-shaped patch. Unknown keys are ignored so
// newer dashboards can save against older servers without losing the request.
func applyPatch(cfg *Config, patch map[string]any) error {
	if cfg == nil || patch == nil {
		return nil
	}
	if raw, ok := patch["enabled"]; ok {
		value, err := patchBool(raw, "enabled")
		if err != nil {
			return err
		}
		cfg.Enabled = value
	}
	if raw, ok := patch["node_name"]; ok {
		value, ok := raw.(string)
		if !ok {
			return errors.New("node_name must be a string")
		}
		cfg.NodeName = value
	}

	if raw, ok := patch["channels"]; ok {
		channels, ok := raw.(map[string]any)
		if !ok {
			return errors.New("channels must be an object")
		}
		if err := applyChannelsPatch(&cfg.Channels, channels); err != nil {
			return err
		}
	}
	for _, channel := range []string{ChannelTelegram, ChannelEmail, ChannelWebhook, ChannelPushPlus} {
		if raw, ok := patch[channel]; ok {
			object, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("%s must be an object", channel)
			}
			if err := applyChannelPatch(&cfg.Channels, channel, object); err != nil {
				return err
			}
		}
	}

	if raw, ok := patch["events"]; ok {
		events, ok := raw.(map[string]any)
		if !ok {
			return errors.New("events must be an object")
		}
		if err := applyEventsPatch(&cfg.Events, events); err != nil {
			return err
		}
	}
	if raw, ok := patch["thresholds"]; ok {
		thresholds, ok := raw.(map[string]any)
		if !ok {
			return errors.New("thresholds must be an object")
		}
		if err := applyThresholdsPatch(&cfg.Thresholds, thresholds); err != nil {
			return err
		}
	}
	for _, key := range []string{"low_credit_percent", "error_rate_percent", "min_requests", "window_minutes"} {
		if raw, ok := patch[key]; ok {
			if err := applyThresholdField(&cfg.Thresholds, key, raw); err != nil {
				return err
			}
		}
	}
	if raw, ok := patch["summaries"]; ok {
		summaries, ok := raw.(map[string]any)
		if !ok {
			return errors.New("summaries must be an object")
		}
		if err := applySummariesPatch(&cfg.Summaries, summaries); err != nil {
			return err
		}
	}
	return nil
}

func applyChannelsPatch(channels *Channels, patch map[string]any) error {
	for name, raw := range patch {
		if name != ChannelTelegram && name != ChannelEmail && name != ChannelWebhook && name != ChannelPushPlus {
			continue
		}
		object, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", name)
		}
		if err := applyChannelPatch(channels, name, object); err != nil {
			return err
		}
	}
	return nil
}

func applyChannelPatch(channels *Channels, name string, patch map[string]any) error {
	switch name {
	case ChannelTelegram:
		return applyTelegramPatch(&channels.Telegram, patch)
	case ChannelEmail:
		return applyEmailPatch(&channels.Email, patch)
	case ChannelWebhook:
		return applyWebhookPatch(&channels.Webhook, patch)
	case ChannelPushPlus:
		return applyPushPlusPatch(&channels.PushPlus, patch)
	default:
		return nil
	}
}

func applyTelegramPatch(dst *TelegramChannel, patch map[string]any) error {
	if raw, ok := patch["enabled"]; ok {
		value, err := patchBool(raw, "telegram.enabled")
		if err != nil {
			return err
		}
		dst.Enabled = value
	}
	if raw, ok := patch["chat_id"]; ok {
		value, ok := raw.(string)
		if !ok {
			return errors.New("telegram.chat_id must be a string")
		}
		dst.ChatID = strings.TrimSpace(value)
	}
	return applySecretPatch(patch, "token", "clear_token", &dst.Token, true)
}

func applyEmailPatch(dst *EmailChannel, patch map[string]any) error {
	stringFields := map[string]*string{
		"host": &dst.Host, "username": &dst.Username, "from": &dst.From, "to": &dst.To, "tls": &dst.TLS,
	}
	for key, target := range stringFields {
		if raw, ok := patch[key]; ok {
			value, ok := raw.(string)
			if !ok {
				return fmt.Errorf("email.%s must be a string", key)
			}
			*target = strings.TrimSpace(value)
		}
	}
	if raw, ok := patch["enabled"]; ok {
		value, err := patchBool(raw, "email.enabled")
		if err != nil {
			return err
		}
		dst.Enabled = value
	}
	if raw, ok := patch["port"]; ok {
		value, err := patchInt(raw, "email.port")
		if err != nil {
			return err
		}
		dst.Port = value
	}
	return applySecretPatch(patch, "password", "clear_password", &dst.Password, false)
}

func applyWebhookPatch(dst *WebhookChannel, patch map[string]any) error {
	if raw, ok := patch["enabled"]; ok {
		value, err := patchBool(raw, "webhook.enabled")
		if err != nil {
			return err
		}
		dst.Enabled = value
	}
	if err := applySecretPatch(patch, "url", "clear_url", &dst.URL, true); err != nil {
		return err
	}
	return applySecretPatch(patch, "secret", "clear_secret", &dst.Secret, true)
}

func applyPushPlusPatch(dst *PushPlusChannel, patch map[string]any) error {
	if raw, ok := patch["enabled"]; ok {
		value, err := patchBool(raw, "pushplus.enabled")
		if err != nil {
			return err
		}
		dst.Enabled = value
	}
	if raw, ok := patch["topic"]; ok {
		value, ok := raw.(string)
		if !ok {
			return errors.New("pushplus.topic must be a string")
		}
		dst.Topic = strings.TrimSpace(value)
	}
	return applySecretPatch(patch, "token", "clear_token", &dst.Token, true)
}

// applySecretPatch honors the panel contract: an empty string keeps the
// previous secret, while clear_* with a true value removes it.
func applySecretPatch(patch map[string]any, valueKey, clearKey string, target *string, trim bool) error {
	if raw, ok := patch[valueKey]; ok {
		value, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", valueKey)
		}
		if trim {
			value = strings.TrimSpace(value)
		}
		if value != "" {
			*target = value
		}
	}
	if raw, ok := patch[clearKey]; ok {
		clear, err := patchBool(raw, clearKey)
		if err != nil {
			return err
		}
		if clear {
			*target = ""
		}
	}
	return nil
}

func applyEventsPatch(events *Events, patch map[string]any) error {
	targets := map[string]*EventConfig{
		EventAccountOffline:  &events.AccountOffline,
		EventJobFailed:       &events.JobFailed,
		EventLowCredits:      &events.LowCredits,
		EventRequestErrors:   &events.RequestErrors,
		EventAccountAbnormal: &events.AccountAbnormal,
		EventUsageSummary:    &events.UsageSummary,
	}
	for name, raw := range patch {
		target, ok := targets[name]
		if !ok {
			continue
		}
		switch value := raw.(type) {
		case bool:
			target.Enabled = value
		case map[string]any:
			if enabledRaw, ok := value["enabled"]; ok {
				enabled, err := patchBool(enabledRaw, name+".enabled")
				if err != nil {
					return err
				}
				target.Enabled = enabled
			}
			if dedupeRaw, ok := value["dedupe_minutes"]; ok {
				minutes, err := patchInt(dedupeRaw, name+".dedupe_minutes")
				if err != nil {
					return err
				}
				if minutes < 0 {
					minutes = 0
				}
				target.DedupeMinutes = minutes
			}
		default:
			return fmt.Errorf("%s must be true/false or an object", name)
		}
	}
	return nil
}

func applyThresholdsPatch(thresholds *Thresholds, patch map[string]any) error {
	for key, raw := range patch {
		if err := applyThresholdField(thresholds, key, raw); err != nil {
			return err
		}
	}
	return nil
}

func applyThresholdField(thresholds *Thresholds, key string, raw any) error {
	switch key {
	case "low_credit_percent":
		value, err := patchFloat(raw, "low_credit_percent")
		if err != nil {
			return err
		}
		thresholds.LowCreditPercent = value
	case "error_rate_percent":
		value, err := patchFloat(raw, "error_rate_percent")
		if err != nil {
			return err
		}
		thresholds.ErrorRatePercent = value
	case "min_requests":
		value, err := patchInt(raw, "min_requests")
		if err != nil {
			return err
		}
		thresholds.MinRequests = value
	case "window_minutes":
		value, err := patchInt(raw, "window_minutes")
		if err != nil {
			return err
		}
		thresholds.WindowMinutes = value
	}
	return nil
}

func applySummariesPatch(summaries *Summaries, patch map[string]any) error {
	targets := map[string]*SummaryConfig{
		"daily": &summaries.Daily, "weekly": &summaries.Weekly, "monthly": &summaries.Monthly,
	}
	for name, raw := range patch {
		target, ok := targets[name]
		if !ok {
			continue
		}
		object, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s summary must be an object", name)
		}
		if enabledRaw, ok := object["enabled"]; ok {
			enabled, err := patchBool(enabledRaw, name+".enabled")
			if err != nil {
				return err
			}
			target.Enabled = enabled
		}
		if timeRaw, ok := object["time"]; ok {
			value, ok := timeRaw.(string)
			if !ok {
				return fmt.Errorf("%s.time must be a string", name)
			}
			target.Time = strings.TrimSpace(value)
		}
	}
	return nil
}

func patchBool(raw any, name string) (bool, error) {
	value, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return value, nil
}

func patchInt(raw any, name string) (int, error) {
	switch value := raw.(type) {
	case int:
		return value, nil
	case int32:
		return int(value), nil
	case int64:
		return int(value), nil
	case float64:
		if value != float64(int(value)) {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		return int(value), nil
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("%s must be an integer", name)
	}
}

func patchFloat(raw any, name string) (float64, error) {
	switch value := raw.(type) {
	case float64:
		return value, nil
	case float32:
		return float64(value), nil
	case int:
		return float64(value), nil
	case int64:
		return float64(value), nil
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return 0, fmt.Errorf("%s must be a number", name)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("%s must be a number", name)
	}
}
