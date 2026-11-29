package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatal("DefaultConfig().Enabled = true, want false")
	}
	host, _ := os.Hostname()
	if host != "" && cfg.NodeName != host {
		t.Fatalf("NodeName = %q, want hostname %q", cfg.NodeName, host)
	}
	if cfg.Channels.Telegram.Enabled || cfg.Channels.Email.Enabled || cfg.Channels.Webhook.Enabled || cfg.Channels.PushPlus.Enabled {
		t.Fatal("channels must default to disabled")
	}
	if cfg.Channels.Email.Port != 587 || cfg.Channels.Email.TLS != "starttls" {
		t.Fatalf("email defaults = port %d tls %q, want 587/starttls", cfg.Channels.Email.Port, cfg.Channels.Email.TLS)
	}
	if !cfg.Events.AccountOffline.Enabled || cfg.Events.AccountOffline.DedupeMinutes != 30 {
		t.Fatalf("account offline defaults = %+v", cfg.Events.AccountOffline)
	}
	if !cfg.Events.JobFailed.Enabled || cfg.Events.JobFailed.DedupeMinutes != 24*60 {
		t.Fatalf("job failed defaults = %+v", cfg.Events.JobFailed)
	}
	if !cfg.Events.LowCredits.Enabled || cfg.Events.LowCredits.DedupeMinutes != 24*60 {
		t.Fatalf("low credits defaults = %+v", cfg.Events.LowCredits)
	}
	if !cfg.Events.RequestErrors.Enabled || cfg.Events.RequestErrors.DedupeMinutes != 15 {
		t.Fatalf("request errors defaults = %+v", cfg.Events.RequestErrors)
	}
	if cfg.Thresholds.LowCreditPercent != 10 || cfg.Thresholds.ErrorRatePercent != 20 ||
		cfg.Thresholds.MinRequests != 20 || cfg.Thresholds.WindowMinutes != 5 {
		t.Fatalf("threshold defaults = %+v", cfg.Thresholds)
	}
	if !cfg.Summaries.Daily.Enabled || cfg.Summaries.Daily.Time != "09:00" ||
		!cfg.Summaries.Weekly.Enabled || cfg.Summaries.Weekly.Time != "09:00" ||
		!cfg.Summaries.Monthly.Enabled || cfg.Summaries.Monthly.Time != "09:00" {
		t.Fatalf("summary defaults = %+v", cfg.Summaries)
	}
}

func TestConfigValidationEnabledChannels(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{
			name: "telegram token",
			mutate: func(c *Config) {
				c.Channels.Telegram.Enabled = true
				c.Channels.Telegram.ChatID = "123"
			},
			want: "telegram token is required",
		},
		{
			name: "telegram chat",
			mutate: func(c *Config) {
				c.Channels.Telegram.Enabled = true
				c.Channels.Telegram.Token = "tok"
			},
			want: "telegram chat_id is required",
		},
		{
			name: "email host",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.From = "from@example.com"
				c.Channels.Email.To = "to@example.com"
			},
			want: "email host is required",
		},
		{
			name: "email from",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.Host = "smtp.example.com"
				c.Channels.Email.To = "to@example.com"
			},
			want: "email from is required",
		},
		{
			name: "email to",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.Host = "smtp.example.com"
				c.Channels.Email.From = "from@example.com"
			},
			want: "email to is required",
		},
		{
			name: "email password",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.Host = "smtp.example.com"
				c.Channels.Email.From = "from@example.com"
				c.Channels.Email.To = "to@example.com"
				c.Channels.Email.Username = "mailer"
			},
			want: "email password is required",
		},
		{
			name: "email port",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.Host = "smtp.example.com"
				c.Channels.Email.From = "from@example.com"
				c.Channels.Email.To = "to@example.com"
				c.Channels.Email.Port = 70000
			},
			want: "email port must be between 1 and 65535",
		},
		{
			name: "email tls",
			mutate: func(c *Config) {
				c.Channels.Email.Enabled = true
				c.Channels.Email.Host = "smtp.example.com"
				c.Channels.Email.From = "from@example.com"
				c.Channels.Email.To = "to@example.com"
				c.Channels.Email.TLS = "implicit"
			},
			want: "email tls must be starttls, ssl or none",
		},
		{
			name: "webhook url",
			mutate: func(c *Config) {
				c.Channels.Webhook.Enabled = true
			},
			want: "webhook url is required",
		},
		{
			name: "webhook scheme",
			mutate: func(c *Config) {
				c.Channels.Webhook.Enabled = true
				c.Channels.Webhook.URL = "ftp://example.com/hook"
			},
			want: "webhook url must be http or https",
		},
		{
			name: "pushplus token",
			mutate: func(c *Config) {
				c.Channels.PushPlus.Enabled = true
			},
			want: "pushplus token is required",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := DefaultConfig()
			test.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate() error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestConfigValidationIgnoresDisabledChannels(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Channels.Telegram.Enabled = false
	cfg.Channels.Telegram.Token = ""
	cfg.Channels.Email.Enabled = false
	cfg.Channels.Email.Host = ""
	cfg.Channels.Webhook.Enabled = false
	cfg.Channels.PushPlus.Enabled = false
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for disabled channels", err)
	}
}

func TestServiceSaveMasksSecretsAndFileMode(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	view, err := svc.Save(context.Background(), map[string]any{
		"enabled":   true,
		"node_name": "node-a",
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-secret-token", "chat_id": "chat-1"},
			"email": map[string]any{
				"enabled": true, "host": "smtp.example.com", "port": 465,
				"username": "mailer", "password": "smtp-secret-password",
				"from": "from@example.com", "to": "to@example.com", "tls": "ssl",
			},
			"webhook":  map[string]any{"enabled": true, "url": "https://hooks.example.com/services/T000/B000/secret-url-token", "secret": "webhook-secret-value"},
			"pushplus": map[string]any{"enabled": true, "token": "push-secret-token", "topic": "ops"},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	rawView, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"tg-secret-token", "smtp-secret-password", "webhook-secret-value", "push-secret-token", "secret-url-token"} {
		if bytes.Contains(rawView, []byte(secret)) {
			t.Fatalf("View leaked secret %q: %s", secret, rawView)
		}
	}
	for _, key := range []string{"token", "password", "secret"} {
		if bytes.Contains(rawView, []byte(`"`+key+`":`)) {
			t.Fatalf("View contains raw secret field %q: %s", key, rawView)
		}
	}
	channels, ok := view["channels"].(map[string]any)
	if !ok {
		t.Fatalf("channels = %#v", view["channels"])
	}
	telegram := channels["telegram"].(map[string]any)
	if telegram["token_set"] != true {
		t.Fatalf("telegram token_set = %#v", telegram["token_set"])
	}
	if hint, _ := telegram["token_hint"].(string); hint == "" {
		t.Fatal("telegram token_hint is empty")
	}
	email := channels["email"].(map[string]any)
	if email["password_set"] != true || email["password_hint"] == "" {
		t.Fatalf("email password mask = %#v", email)
	}
	webhook := channels["webhook"].(map[string]any)
	if webhook["secret_set"] != true || webhook["secret_hint"] == "" {
		t.Fatalf("webhook secret mask = %#v", webhook)
	}
	if webhook["url_set"] != true {
		t.Fatalf("webhook url_set = %#v", webhook["url_set"])
	}
	if hint, _ := webhook["url_hint"].(string); hint == "" || strings.Contains(hint, "secret-url-token") {
		t.Fatalf("webhook url_hint = %q", hint)
	}
	pushplus := channels["pushplus"].(map[string]any)
	if pushplus["token_set"] != true || pushplus["token_hint"] == "" {
		t.Fatalf("pushplus token mask = %#v", pushplus)
	}

	path := filepath.Join(dir, "notifications.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat notifications.json: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestServiceViewMasksWebhookURLSecrets(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	rawURL := "https://user:pass@hooks.slack.com/services/T000/B000/SECRETPATH?token=querysecret"
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": rawURL},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	view := svc.View()
	rawView, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"SECRETPATH", "querysecret", "user:pass", rawURL} {
		if bytes.Contains(rawView, []byte(leaked)) {
			t.Fatalf("View leaked webhook URL fragment %q: %s", leaked, rawView)
		}
	}
	webhook := view["channels"].(map[string]any)["webhook"].(map[string]any)
	if webhook["url_set"] != true {
		t.Fatalf("url_set = %#v", webhook["url_set"])
	}
	hint, _ := webhook["url_hint"].(string)
	if !strings.Contains(hint, "hooks.slack.com") {
		t.Fatalf("url_hint = %q, want host hint", hint)
	}
}

func TestServiceSaveKeepsEmptySecretAndClearsExplicitly(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "first-secret", "chat_id": "chat-1"},
		},
	}); err != nil {
		t.Fatalf("first Save: %v", err)
	}

	view, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"token": "", "chat_id": "chat-2"},
		},
	})
	if err != nil {
		t.Fatalf("empty secret Save: %v", err)
	}
	telegram := view["channels"].(map[string]any)["telegram"].(map[string]any)
	if telegram["token_set"] != true || telegram["chat_id"] != "chat-2" {
		t.Fatalf("empty secret did not preserve token: %#v", telegram)
	}

	view, err = svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": false, "clear_token": true},
		},
	})
	if err != nil {
		t.Fatalf("clear Save: %v", err)
	}
	telegram = view["channels"].(map[string]any)["telegram"].(map[string]any)
	if telegram["token_set"] != false || telegram["token_hint"] != "" {
		t.Fatalf("clear_token did not clear token: %#v", telegram)
	}

	// The cleared credential must now fail validation when the channel is enabled.
	_, err = svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{"telegram": map[string]any{"enabled": true}},
	})
	if err == nil || !strings.Contains(err.Error(), "telegram token is required") {
		t.Fatalf("Save after clear error = %v", err)
	}
}

func TestServiceSaveClampsThresholdsAndNormalizesSummaries(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	view, err := svc.Save(context.Background(), map[string]any{
		"thresholds": map[string]any{
			"low_credit_percent": 150,
			"error_rate_percent": -20,
			"min_requests":       -3,
			"window_minutes":     99999,
		},
		"summaries": map[string]any{
			"daily": map[string]any{"enabled": false, "time": ""},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	thresholds := view["thresholds"].(map[string]any)
	if thresholds["low_credit_percent"] != float64(100) {
		t.Fatalf("low_credit_percent = %#v", thresholds["low_credit_percent"])
	}
	if thresholds["error_rate_percent"] != float64(0) {
		t.Fatalf("error_rate_percent = %#v", thresholds["error_rate_percent"])
	}
	if thresholds["min_requests"] != 0 {
		t.Fatalf("min_requests = %#v", thresholds["min_requests"])
	}
	if thresholds["window_minutes"] != 1440 {
		t.Fatalf("window_minutes = %#v", thresholds["window_minutes"])
	}
	daily := view["summaries"].(map[string]any)["daily"].(map[string]any)
	if daily["enabled"] != false || daily["time"] != "09:00" {
		t.Fatalf("daily summary = %#v", daily)
	}
}

func TestServiceSaveRejectsInvalidSummaryTime(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	_, err := svc.Save(context.Background(), map[string]any{
		"summaries": map[string]any{
			"weekly": map[string]any{"time": "25:99"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "summary time must be HH:MM") {
		t.Fatalf("Save error = %v, want invalid summary time", err)
	}
}

func TestServiceSavePreservesUnrelatedConfig(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	if _, err := svc.Save(context.Background(), map[string]any{
		"node_name": "node-one",
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": "https://example.com/hook", "secret": "abc-secret"},
		},
	}); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	view, err := svc.Save(context.Background(), map[string]any{"enabled": true})
	if err != nil {
		t.Fatalf("second Save: %v", err)
	}
	if view["node_name"] != "node-one" || view["enabled"] != true {
		t.Fatalf("unrelated save lost config: %#v", view)
	}
	webhook := view["channels"].(map[string]any)["webhook"].(map[string]any)
	if webhook["url_set"] != true || webhook["secret_set"] != true {
		t.Fatalf("unrelated save lost webhook: %#v", webhook)
	}
}

func TestServiceLoadsLegacyPartialConfigWithDefaults(t *testing.T) {
	dir := t.TempDir()
	body := []byte(`{"enabled":true,"events":{"account_offline":false},"channels":{"webhook":{"enabled":true,"url":"https://example.com/hook"}}}`)
	if err := os.WriteFile(filepath.Join(dir, "notifications.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(Options{AccountsDir: dir})
	view := svc.View()
	if view["enabled"] != true {
		t.Fatalf("enabled = %#v", view["enabled"])
	}
	events := view["events"].(map[string]any)
	accountOffline := events["account_offline"].(map[string]any)
	if accountOffline["enabled"] != false {
		t.Fatalf("boolean event config not loaded: %#v", accountOffline)
	}
	if accountOffline["dedupe_minutes"] != 30 {
		t.Fatalf("boolean event config lost default dedupe: %#v", accountOffline)
	}
	thresholds := view["thresholds"].(map[string]any)
	if thresholds["low_credit_percent"] != float64(10) {
		t.Fatalf("default thresholds not applied: %#v", thresholds)
	}
}

func TestServiceSaveViewRoundTripPreservesSecrets(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	_, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": false, "token": "roundtrip-secret", "chat_id": "chat"},
			"email": map[string]any{
				"enabled": false, "host": "smtp.example.com", "port": 587,
				"username": "mailer", "password": "roundtrip-password",
				"from": "from@example.com", "to": "to@example.com", "tls": "starttls",
			},
			"webhook": map[string]any{"enabled": false, "url": "https://hooks.example.com/services/roundtrip-url-token"},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	view := svc.View()
	if _, err := svc.Save(context.Background(), view); err != nil {
		t.Fatalf("Save(View): %v", err)
	}
	view = svc.View()
	telegram := view["channels"].(map[string]any)["telegram"].(map[string]any)
	email := view["channels"].(map[string]any)["email"].(map[string]any)
	webhook := view["channels"].(map[string]any)["webhook"].(map[string]any)
	if telegram["token_set"] != true || email["password_set"] != true || webhook["url_set"] != true {
		t.Fatalf("round-trip lost secrets: telegram=%#v email=%#v webhook=%#v", telegram, email, webhook)
	}
}

func TestNotifyRefusesToUseWorkBuddyAccountFile(t *testing.T) {
	dir := t.TempDir()
	account := []byte(`{"uid":"notifications","accessToken":"account-secret","refreshToken":"refresh-secret"}`)
	configPath := filepath.Join(dir, "notifications.json")
	if err := os.WriteFile(configPath, account, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(configPath); err == nil {
		t.Fatal("loadConfig accepted a WorkBuddy account file")
	}
	if err := saveConfig(configPath, &Config{}); err == nil {
		t.Fatal("saveConfig overwrote a WorkBuddy account file")
	}
	if got, _ := os.ReadFile(configPath); !bytes.Equal(got, account) {
		t.Fatalf("config save modified account file: %s", got)
	}

	statePath := filepath.Join(dir, "notifications-state.json")
	if err := os.WriteFile(statePath, account, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(statePath); err == nil {
		t.Fatal("loadState accepted a WorkBuddy account file")
	}
	if err := saveState(statePath, newPersistedState()); err == nil {
		t.Fatal("saveState overwrote a WorkBuddy account file")
	}
	if got, _ := os.ReadFile(statePath); !bytes.Equal(got, account) {
		t.Fatalf("state save modified account file: %s", got)
	}
}

func TestServiceConcurrentSavesAreSerialized(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	const saves = 16
	var wg sync.WaitGroup
	errs := make(chan error, saves)
	for i := 0; i < saves; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, err := svc.Save(context.Background(), map[string]any{
				"node_name": "node-" + strconv.Itoa(index),
				"channels": map[string]any{
					"webhook": map[string]any{"enabled": true, "url": "https://example.com/hook"},
				},
			})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Save: %v", err)
		}
	}
	if _, err := loadConfig(filepath.Join(dir, "notifications.json")); err != nil {
		t.Fatalf("config after concurrent saves: %v", err)
	}
}
