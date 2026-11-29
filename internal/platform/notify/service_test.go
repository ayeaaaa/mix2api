package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func saveWebhookConfig(t *testing.T, svc *Service, url string) map[string]any {
	t.Helper()
	view, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": url},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	return view
}

func TestServiceQueueDeliversAllEnabledChannels(t *testing.T) {
	var telegramHits, webhookHits, pushHits, emailHits atomic.Int32
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramHits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer telegram.Close()
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushHits.Add(1)
		_, _ = w.Write([]byte(`{"code":200}`))
	}))
	defer push.Close()

	dir := t.TempDir()
	svc := NewService(Options{
		AccountsDir:     dir,
		TelegramBaseURL: telegram.URL,
		PushPlusURL:     push.URL,
		RetryDelay:      time.Millisecond,
		SMTPSend: func(ctx context.Context, req SMTPRequest) error {
			emailHits.Add(1)
			return nil
		},
	})
	_, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-token", "chat_id": "chat"},
			"email": map[string]any{
				"enabled": true, "host": "smtp.example.com", "port": 587,
				"from": "from@example.com", "to": "to@example.com", "tls": "starttls",
			},
			"webhook":  map[string]any{"enabled": true, "url": webhook.URL},
			"pushplus": map[string]any{"enabled": true, "token": "push-token"},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	svc.Notify(Event{
		Type: EventAccountOffline, Severity: "warning",
		Title: "Account offline", Body: "two accounts need relogin",
		Data: map[string]any{"count": 2}, DedupeKey: "account:offline:batch",
	})
	waitFor(t, 2*time.Second, func() bool {
		return telegramHits.Load() == 1 && webhookHits.Load() == 1 && pushHits.Load() == 1 && emailHits.Load() == 1
	})
	waitFor(t, time.Second, func() bool {
		deliveries, _ := svc.Status()["last_deliveries"].([]map[string]any)
		return len(deliveries) == 4
	})
	deliveries := svc.Status()["last_deliveries"].([]map[string]any)
	for _, delivery := range deliveries {
		if delivery["ok"] != true {
			t.Fatalf("delivery = %#v", delivery)
		}
	}
}

func TestServiceDedupesEventsUntilCooldownExpires(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, Now: func() time.Time { return now }, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)

	event := Event{Type: EventAccountOffline, Severity: "warning", Title: "offline", Body: "uid", DedupeKey: "account:a:offline"}
	svc.deliver(context.Background(), event)
	svc.deliver(context.Background(), event)
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 while deduped", hits.Load())
	}

	now = now.Add(31 * time.Minute)
	svc.deliver(context.Background(), event)
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 after cooldown", hits.Load())
	}
}

func TestServiceDedupeSurvivesRestart(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	fixed := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	dir := t.TempDir()
	svc1 := NewService(Options{AccountsDir: dir, Now: func() time.Time { return fixed }, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc1, server.URL)
	event := Event{Type: EventJobFailed, Severity: "error", Title: "job failed", Body: "daily checkin", DedupeKey: "job:workbuddy:daily"}
	svc1.deliver(context.Background(), event)
	if hits.Load() != 1 {
		t.Fatalf("first hits = %d", hits.Load())
	}

	svc2 := NewService(Options{AccountsDir: dir, Now: func() time.Time { return fixed.Add(2 * time.Hour) }, RetryDelay: time.Millisecond})
	svc2.deliver(context.Background(), event)
	if hits.Load() != 1 {
		t.Fatalf("hits after restart = %d, want 1 while dedupe persisted", hits.Load())
	}
}

func TestServiceClearDedupeAllowsNextSend(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)
	event := Event{Type: EventAccountAbnormal, Severity: "warning", Title: "abnormal", Body: "cooling", DedupeKey: "account:b:abnormal"}
	svc.deliver(context.Background(), event)
	svc.ClearDedupe(event.DedupeKey)
	svc.deliver(context.Background(), event)
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 after clearing dedupe", hits.Load())
	}
}

func TestServicePartialFailureRetriesOnlyFailedChannelOnNextEvent(t *testing.T) {
	var telegramAttempts, telegramSuccess, webhookHits atomic.Int32
	var telegramReady atomic.Bool
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramAttempts.Add(1)
		if !telegramReady.Load() {
			http.Error(w, "temporary failure", http.StatusInternalServerError)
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

	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, TelegramBaseURL: telegram.URL, RetryDelay: time.Millisecond})
	if _, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-token", "chat_id": "chat"},
			"webhook":  map[string]any{"enabled": true, "url": webhook.URL},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	event := Event{Type: EventAccountOffline, Severity: "warning", Title: "offline", Body: "account a", DedupeKey: "account:a:offline"}

	svc.deliver(context.Background(), event)
	if webhookHits.Load() != 1 {
		t.Fatalf("webhook hits after first event = %d, want 1", webhookHits.Load())
	}
	if telegramAttempts.Load() != int32(maxSendAttempts) {
		t.Fatalf("telegram attempts after first event = %d, want %d", telegramAttempts.Load(), maxSendAttempts)
	}

	telegramReady.Store(true)
	svc.deliver(context.Background(), event)
	if webhookHits.Load() != 1 {
		t.Fatalf("webhook hits after second event = %d, want 1 (deduped)", webhookHits.Load())
	}
	if telegramSuccess.Load() != 1 {
		t.Fatalf("telegram successes after second event = %d, want 1 (failed channel retried)", telegramSuccess.Load())
	}
}

func TestServiceRetriesFailedEventAtServiceLevel(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "still down", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	svc.Notify(Event{Type: EventRequestErrors, Severity: "error", Title: "error rate", Body: "20%"})

	// Three bounded service attempts, each with the channel's three HTTP
	// attempts. Hard-coded so the test fails loudly if retry policy changes.
	const wantAttempts = int32(9)
	waitFor(t, 3*time.Second, func() bool { return attempts.Load() >= wantAttempts })
	time.Sleep(50 * time.Millisecond)
	if got := attempts.Load(); got != wantAttempts {
		t.Fatalf("attempts = %d, want bounded %d", got, wantAttempts)
	}
}

func TestServiceRetryWithoutDedupeKeyOnlyRetriesFailedChannel(t *testing.T) {
	var telegramAttempts, webhookHits atomic.Int32
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramAttempts.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer telegram.Close()
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()

	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, TelegramBaseURL: telegram.URL, RetryDelay: time.Millisecond})
	if _, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-token", "chat_id": "chat"},
			"webhook":  map[string]any{"enabled": true, "url": webhook.URL},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	svc.Notify(Event{Type: EventRequestErrors, Severity: "error", Title: "error rate", Body: "20%"})

	waitFor(t, 3*time.Second, func() bool { return telegramAttempts.Load() >= int32(3*maxSendAttempts) })
	if got := webhookHits.Load(); got != 1 {
		t.Fatalf("webhook hits = %d, want 1 (successful channel not retried)", got)
	}
}

func TestServiceWebhookTransportErrorRedactsURLSecrets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	endpoint := server.URL + "/services/secret-path-token?token=secret-query-token"
	server.Close()

	var logsMu sync.Mutex
	var logs []string
	dir := t.TempDir()
	svc := NewService(Options{
		AccountsDir: dir, RetryDelay: time.Millisecond,
		Logger: func(message string) {
			logsMu.Lock()
			logs = append(logs, message)
			logsMu.Unlock()
		},
	})
	_, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": endpoint},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	svc.deliver(context.Background(), Event{Type: EventRequestErrors, Title: "error rate", Body: "20%"})

	deliveries, _ := svc.Status()["last_deliveries"].([]map[string]any)
	if len(deliveries) == 0 {
		t.Fatal("no delivery records")
	}
	errorText, _ := deliveries[0]["error"].(string)
	logsMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logsMu.Unlock()
	for _, leaked := range []string{"secret-path-token", "secret-query-token", endpoint} {
		if strings.Contains(errorText, leaked) {
			t.Fatalf("Status error leaked %q: %s", leaked, errorText)
		}
		if strings.Contains(joinedLogs, leaked) {
			t.Fatalf("log leaked %q:\n%s", leaked, joinedLogs)
		}
	}
}

func TestServiceOneChannelFailureDoesNotBlockAnother(t *testing.T) {
	var webhookHits atomic.Int32
	var logsMu sync.Mutex
	var logs []string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer telegram.Close()
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()

	dir := t.TempDir()
	svc := NewService(Options{
		AccountsDir: dir, TelegramBaseURL: telegram.URL, RetryDelay: time.Millisecond,
		Logger: func(message string) {
			logsMu.Lock()
			logs = append(logs, message)
			logsMu.Unlock()
		},
	})
	_, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "telegram-secret-token", "chat_id": "chat"},
			"webhook":  map[string]any{"enabled": true, "url": webhook.URL},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	svc.deliver(context.Background(), Event{Type: EventRequestErrors, Severity: "error", Title: "high error rate", Body: "20%", DedupeKey: "errors:global"})
	if webhookHits.Load() != 1 {
		t.Fatalf("webhook hits = %d, want 1 after telegram failure", webhookHits.Load())
	}
	status := svc.Status()
	deliveries, _ := status["last_deliveries"].([]map[string]any)
	if len(deliveries) != 2 {
		t.Fatalf("deliveries = %#v", deliveries)
	}
	var telegramOK, webhookOK bool
	for _, delivery := range deliveries {
		switch delivery["channel"] {
		case ChannelTelegram:
			telegramOK, _ = delivery["ok"].(bool)
			if errText, _ := delivery["error"].(string); strings.Contains(errText, "telegram-secret-token") {
				t.Fatalf("telegram delivery leaked token: %#v", delivery)
			}
		case ChannelWebhook:
			webhookOK, _ = delivery["ok"].(bool)
		}
	}
	if telegramOK || !webhookOK {
		t.Fatalf("delivery statuses = %#v, want telegram fail and webhook ok", deliveries)
	}
	logsMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logsMu.Unlock()
	if strings.Contains(joinedLogs, "telegram-secret-token") {
		t.Fatalf("logs leaked token:\n%s", joinedLogs)
	}
}

func TestServiceTestUsesSavedConfig(t *testing.T) {
	var telegramHits, webhookHits atomic.Int32
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramHits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer telegram.Close()
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()

	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, TelegramBaseURL: telegram.URL, RetryDelay: time.Millisecond})
	_, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "tg-token", "chat_id": "chat"},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := svc.Test(context.Background(), ChannelTelegram); err != nil {
		t.Fatalf("Test telegram: %v", err)
	}
	if telegramHits.Load() != 1 {
		t.Fatalf("telegram hits = %d", telegramHits.Load())
	}
	if err := svc.Test(context.Background(), ChannelWebhook); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("Test disabled webhook error = %v", err)
	}

	_, err = svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{"webhook": map[string]any{"enabled": true, "url": webhook.URL}},
	})
	if err != nil {
		t.Fatalf("Save webhook: %v", err)
	}
	if err := svc.Test(context.Background(), "all"); err != nil {
		t.Fatalf("Test all: %v", err)
	}
	if telegramHits.Load() != 2 || webhookHits.Load() != 1 {
		t.Fatalf("all test hits: telegram=%d webhook=%d", telegramHits.Load(), webhookHits.Load())
	}
}

func TestServiceTestUsesInjectedSMTP(t *testing.T) {
	dir := t.TempDir()
	var captured SMTPRequest
	svc := NewService(Options{
		AccountsDir: dir,
		Language:    func() string { return "en" },
		SMTPSend: func(ctx context.Context, req SMTPRequest) error {
			captured = req
			return nil
		},
	})
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"email": map[string]any{
				"enabled": true, "host": "smtp.example.com", "port": 587,
				"username": "mailer", "password": "secret-password",
				"from": "from@example.com", "to": "to@example.com", "tls": "starttls",
			},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := svc.Test(context.Background(), ChannelEmail); err != nil {
		t.Fatalf("Test email: %v", err)
	}
	if captured.Host != "smtp.example.com" || captured.Password != "secret-password" {
		t.Fatalf("SMTP request = %#v", captured)
	}
	if !strings.Contains(string(captured.Data), "Test notification") {
		t.Fatalf("test email data = %s", captured.Data)
	}
}

func TestServiceTestFollowsPanelLanguage(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	svc := NewService(Options{
		AccountsDir:     t.TempDir(),
		TelegramBaseURL: server.URL,
		Language:        func() string { return "zh" },
	})
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "test-token", "chat_id": "chat"},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := svc.Test(context.Background(), ChannelTelegram); err != nil {
		t.Fatalf("Test: %v", err)
	}
	text := string(body)
	for _, want := range []string{"通知测试", "事件: test", "这是一条来自"} {
		if !strings.Contains(text, want) {
			t.Fatalf("telegram test body = %s, want %q", text, want)
		}
	}
}

func TestServiceTestErrorRedactsToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid token secret-test-token", http.StatusUnauthorized)
	}))
	defer server.Close()
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, TelegramBaseURL: server.URL, RetryDelay: time.Millisecond})
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "secret-test-token", "chat_id": "chat"},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	err := svc.Test(context.Background(), ChannelTelegram)
	if err == nil {
		t.Fatal("Test() = nil, want error")
	}
	if strings.Contains(err.Error(), "secret-test-token") {
		t.Fatalf("error leaked token: %v", err)
	}
}

func TestServiceDefaultConfigProducesNoOutboundTraffic(t *testing.T) {
	var httpHits, smtpHits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	provider := &monitorProviderStub{
		id: "workbuddy", realm: "intl",
		accounts: []providers.NotificationAccount{{UID: "offline-a", Realm: "intl", Disabled: true}},
	}
	analytics := &fakeUsageAnalytics{payload: map[string]any{"summary": map[string]any{"window": map[string]any{}}}}
	dir := t.TempDir()
	svc := NewService(Options{
		AccountsDir:     dir,
		Providers:       []providers.Provider{provider},
		Usage:           analytics,
		TelegramBaseURL: receiver.URL,
		PushPlusURL:     receiver.URL,
		SMTPSend: func(context.Context, SMTPRequest) error {
			smtpHits.Add(1)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.Run(ctx)
	svc.CheckAccounts(context.Background())
	svc.CheckSummaries(context.Background())

	if got := httpHits.Load(); got != 0 {
		t.Fatalf("default config made %d HTTP requests", got)
	}
	if got := smtpHits.Load(); got != 0 {
		t.Fatalf("default config made %d SMTP sends", got)
	}
	if got := analytics.callCount(); got != 0 {
		t.Fatalf("default config made %d analytics calls", got)
	}
	if got := svc.Status()["queue_len"]; got != 0 {
		t.Fatalf("default config queue_len = %#v, want 0", got)
	}
	for _, name := range []string{"notifications.json", "notifications-state.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("default config wrote %s (err=%v)", name, err)
		}
	}
}

func TestServiceTestSendUsesSingleAttempt(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	svc := NewService(Options{AccountsDir: t.TempDir(), RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)
	if err := svc.Test(context.Background(), ChannelWebhook); err == nil {
		t.Fatal("Test() = nil, want error")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("test send attempts = %d, want 1", got)
	}
}

func TestServiceTestSendHonorsShortDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer server.Close()
	svc := NewService(Options{AccountsDir: t.TempDir(), RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)

	old := testSendTimeout
	testSendTimeout = 100 * time.Millisecond
	defer func() { testSendTimeout = old }()
	start := time.Now()
	err := svc.Test(context.Background(), ChannelWebhook)
	if err == nil {
		t.Fatal("Test() = nil, want deadline error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Test() blocked for %v, want prompt deadline", elapsed)
	}
}

func TestServiceNotifiesDisabledConfigIntoNoQueue(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	svc.Notify(Event{Type: EventAccountOffline, Title: "offline"})
	if got := svc.Status()["queue_len"]; got != 0 {
		t.Fatalf("queue_len = %#v, want 0", got)
	}
}

func TestServiceQueueFullDropsWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, QueueSize: 1})
	saveWebhookConfig(t, svc, "https://example.com/hook")
	svc.Notify(Event{Type: EventAccountOffline, Title: "one", DedupeKey: "one"})
	svc.Notify(Event{Type: EventAccountOffline, Title: "two", DedupeKey: "two"})
	if got := svc.Status()["queue_len"]; got != 1 {
		t.Fatalf("queue_len = %#v, want 1", got)
	}
}

func TestServiceDisabledEventNotQueued(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, QueueSize: 4})
	if _, err := svc.Save(context.Background(), map[string]any{
		"enabled": true,
		"channels": map[string]any{
			"webhook": map[string]any{"enabled": true, "url": "https://example.com/hook"},
		},
		"events": map[string]any{
			"account_offline": map[string]any{"enabled": false},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	svc.Notify(Event{Type: EventAccountOffline, Title: "offline", DedupeKey: "one"})
	if got := svc.Status()["queue_len"]; got != 0 {
		t.Fatalf("queue_len = %#v, want 0 for disabled event", got)
	}
}

func TestServiceSummaryMarksPersist(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	svc.MarkSummary("daily", "2026-11-28")
	restarted := NewService(Options{AccountsDir: dir})
	if got := restarted.LastSummary("daily"); got != "2026-11-28" {
		t.Fatalf("LastSummary = %q", got)
	}
}

func TestServiceStateFileMode(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)
	svc.deliver(context.Background(), Event{Type: EventAccountOffline, Title: "offline", DedupeKey: "account:a"})
	info, err := os.Stat(filepath.Join(dir, "notifications-state.json"))
	if err != nil {
		t.Fatalf("stat notifications-state.json: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestServiceLastDeliveriesAreBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir, RetryDelay: time.Millisecond})
	saveWebhookConfig(t, svc, server.URL)
	for i := 0; i < maxLastDeliveries+5; i++ {
		svc.deliver(context.Background(), Event{
			Type: EventAccountOffline, Title: "offline",
			DedupeKey: "account:" + strconv.Itoa(i),
		})
	}
	deliveries, _ := svc.Status()["last_deliveries"].([]map[string]any)
	if len(deliveries) != maxLastDeliveries {
		t.Fatalf("last_deliveries = %d, want %d", len(deliveries), maxLastDeliveries)
	}
}

func TestServiceStatusIsJSONSafe(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Options{AccountsDir: dir})
	status := svc.Status()
	if _, err := json.Marshal(status); err != nil {
		t.Fatalf("Status is not JSON marshalable: %v", err)
	}
	if status["enabled"] != false {
		t.Fatalf("enabled = %#v", status["enabled"])
	}
}

func TestServiceTestFollowsTraditionalChinese(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	svc := NewService(Options{
		AccountsDir:     t.TempDir(),
		TelegramBaseURL: server.URL,
		Language:        func() string { return "zh-Hant" },
	})
	if _, err := svc.Save(context.Background(), map[string]any{
		"channels": map[string]any{
			"telegram": map[string]any{"enabled": true, "token": "test-token", "chat_id": "chat"},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := svc.Test(context.Background(), ChannelTelegram); err != nil {
		t.Fatalf("Test: %v", err)
	}
	text := string(body)
	for _, want := range []string{"通知測試", "事件: test", "這是一則來自"} {
		if !strings.Contains(text, want) {
			t.Fatalf("zh-Hant telegram test body = %s, want %q", text, want)
		}
	}
	if strings.Contains(text, "通知测试") || strings.Contains(text, "这是一条来自") {
		t.Fatalf("zh-Hant telegram test body contains simplified copy: %s", text)
	}
}
