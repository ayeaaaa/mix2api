package notify

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testMessage() Message {
	return Message{
		ID:       "msg-1",
		Event:    EventAccountOffline,
		Severity: "warning",
		Title:    "Account offline",
		Body:     "WorkBuddy account alice needs relogin",
		Node:     "node-a",
		TS:       time.Date(2026, 11, 29, 9, 30, 0, 0, time.Local),
		Data:     map[string]any{"account": "alice"},
	}
}

func TestTelegramChannelSendsExpectedRequest(t *testing.T) {
	var gotPath string
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	sender := &telegramSender{token: "bot-token", chatID: "chat-42", endpoint: server.URL, client: server.Client()}
	if err := sender.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotPath != "/botbot-token/sendMessage" {
		t.Fatalf("path = %q, want /botbot-token/sendMessage", gotPath)
	}
	if payload["chat_id"] != "chat-42" {
		t.Fatalf("chat_id = %#v", payload["chat_id"])
	}
	text, _ := payload["text"].(string)
	for _, want := range []string{"Account offline", "Event: account_offline", "Severity: warning", "WorkBuddy account alice needs relogin", "node-a"} {
		if !strings.Contains(text, want) {
			t.Fatalf("telegram text %q missing %q", text, want)
		}
	}
}

func TestTelegramChannelRetries5xxAndRedactsToken(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "upstream failure", http.StatusBadGateway)
	}))
	defer server.Close()

	sender := &telegramSender{
		token: "super-secret-token", chatID: "chat", endpoint: server.URL,
		client: server.Client(), retryDelay: time.Millisecond,
	}
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want 5xx error")
	}
	if attempts.Load() < 2 {
		t.Fatalf("attempts = %d, want retry", attempts.Load())
	}
	if strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("error leaked token: %v", err)
	}
}

func TestTelegramTransportErrorRedactsShortToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	endpoint := server.URL
	server.Close()

	sender := &telegramSender{token: "x7q", chatID: "chat", endpoint: endpoint, client: &http.Client{}, retryDelay: time.Millisecond}
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want transport error")
	}
	if strings.Contains(err.Error(), "x7q") {
		t.Fatalf("error leaked short token: %v", err)
	}
}

func TestTelegramChannelSuccessAfterTransientFailure(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "try later", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	sender := &telegramSender{token: "tok", chatID: "chat", endpoint: server.URL, client: server.Client(), retryDelay: time.Millisecond}
	if err := sender.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestWebhookChannelSignsPayload(t *testing.T) {
	secret := "webhook-signing-secret"
	fixed := time.Unix(1796000000, 0)
	var gotBody []byte
	var gotSignature, gotTimestamp, gotContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotSignature = r.Header.Get("X-Mix2API-Signature")
		gotTimestamp = r.Header.Get("X-Mix2API-Timestamp")
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	msg := testMessage()
	msg.TS = fixed
	sender := &webhookSender{url: server.URL, secret: secret, client: server.Client(), now: func() time.Time { return fixed }}
	if err := sender.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q", gotContentType)
	}
	if gotTimestamp != "1796000000" {
		t.Fatalf("timestamp header = %q", gotTimestamp)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(gotTimestamp))
	mac.Write([]byte("."))
	mac.Write(gotBody)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSignature != want {
		t.Fatalf("signature = %q, want %q (body %s)", gotSignature, want, gotBody)
	}

	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "event", "severity", "title", "message", "node", "ts", "data"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("webhook payload missing %q: %s", key, gotBody)
		}
	}
	if payload["id"] != "msg-1" || payload["event"] != EventAccountOffline || payload["title"] != "Account offline" {
		t.Fatalf("webhook payload = %#v", payload)
	}
	if payload["message"] != "WorkBuddy account alice needs relogin" {
		t.Fatalf("message = %#v, want body", payload["message"])
	}
	if payload["ts"] != float64(fixed.Unix()) {
		t.Fatalf("ts = %#v, want %d", payload["ts"], fixed.Unix())
	}
}

func TestWebhookChannelDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	sender := &webhookSender{url: redirect.URL, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want redirect error")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target hits = %d, want 0", targetHits.Load())
	}
}

func TestWebhookChannelRetries5xxThenSucceeds(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sender := &webhookSender{url: server.URL, client: server.Client(), retryDelay: time.Millisecond}
	if err := sender.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestWebhookChannelRedactsSecretOnTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close()

	sender := &webhookSender{url: url, secret: "webhook-secret-value", client: &http.Client{}, retryDelay: time.Millisecond}
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want transport error")
	}
	if strings.Contains(err.Error(), "webhook-secret-value") {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestPushPlusChannelSendsExpectedRequest(t *testing.T) {
	var gotPath string
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"code":200,"msg":"ok"}`))
	}))
	defer server.Close()

	sender := &pushplusSender{token: "push-token", topic: "ops", url: server.URL, client: server.Client()}
	if err := sender.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotPath != "/send" {
		t.Fatalf("path = %q, want /send", gotPath)
	}
	if payload["token"] != "push-token" || payload["topic"] != "ops" {
		t.Fatalf("payload = %#v", payload)
	}
	if payload["title"] != "Account offline" {
		t.Fatalf("title = %#v", payload["title"])
	}
	content, _ := payload["content"].(string)
	if !strings.Contains(content, "WorkBuddy account alice needs relogin") {
		t.Fatalf("content = %q", content)
	}
}

func TestPushPlusChannelReportsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":500,"msg":"bad token for push-secret"}`))
	}))
	defer server.Close()

	sender := &pushplusSender{token: "push-secret", url: server.URL, client: server.Client(), retryDelay: time.Millisecond}
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want API error")
	}
	if strings.Contains(err.Error(), "push-secret") {
		t.Fatalf("error leaked token: %v", err)
	}
}

func TestEmailChannelBuildsEnvelopeAndHeaders(t *testing.T) {
	tests := []struct {
		name string
		tls  string
		port int
	}{
		{name: "starttls", tls: "starttls", port: 587},
		{name: "ssl", tls: "ssl", port: 465},
		{name: "none", tls: "none", port: 25},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var captured SMTPRequest
			cfg := EmailChannel{
				Host: "smtp.example.com", Port: test.port, Username: "mailer",
				Password: "smtp-password", From: "Mix2API <from@example.com>",
				To: "one@example.com, two@example.com", TLS: test.tls,
			}
			sender := newEmailSender(cfg, func(ctx context.Context, req SMTPRequest) error {
				captured = req
				return nil
			})
			if err := sender.Send(context.Background(), testMessage()); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if captured.TLS != test.tls {
				t.Fatalf("TLS = %q, want %q", captured.TLS, test.tls)
			}
			if captured.Addr != fmt.Sprintf("smtp.example.com:%d", test.port) {
				t.Fatalf("Addr = %q", captured.Addr)
			}
			if captured.Host != "smtp.example.com" || captured.Username != "mailer" || captured.Password != "smtp-password" {
				t.Fatalf("SMTP auth = %#v", captured)
			}
			if captured.From != "from@example.com" {
				t.Fatalf("From = %q", captured.From)
			}
			if len(captured.To) != 2 || captured.To[0] != "one@example.com" || captured.To[1] != "two@example.com" {
				t.Fatalf("To = %#v", captured.To)
			}
			headers := string(captured.Data)
			for _, want := range []string{
				"From: Mix2API <from@example.com>",
				"To: one@example.com, two@example.com",
				"Subject: [warning] Account offline",
				"MIME-Version: 1.0",
				"Content-Type: text/plain; charset=UTF-8",
				"WorkBuddy account alice needs relogin",
			} {
				if !strings.Contains(headers, want) {
					t.Fatalf("email data missing %q:\n%s", want, headers)
				}
			}
		})
	}
}

func TestEmailChannelRedactsPasswordOnError(t *testing.T) {
	cfg := EmailChannel{
		Host: "smtp.example.com", Port: 587, Username: "mailer", Password: "email-super-secret",
		From: "from@example.com", To: "to@example.com", TLS: "starttls",
	}
	sender := newEmailSender(cfg, func(ctx context.Context, req SMTPRequest) error {
		return fmt.Errorf("auth rejected for %s", req.Password)
	})
	err := sender.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send() = nil, want error")
	}
	if strings.Contains(err.Error(), "email-super-secret") {
		t.Fatalf("error leaked password: %v", err)
	}
}

func TestEmailChannelSanitizesHeaderInjection(t *testing.T) {
	cfg := EmailChannel{
		Host: "smtp.example.com", Port: 587, From: "from@example.com",
		To: "to@example.com", TLS: "none",
	}
	var captured SMTPRequest
	sender := newEmailSender(cfg, func(ctx context.Context, req SMTPRequest) error {
		captured = req
		return nil
	})
	msg := testMessage()
	msg.Title = "hello\r\nBcc: evil@example.com"
	if err := sender.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	headers := strings.SplitN(string(captured.Data), "\r\n\r\n", 2)[0]
	for _, line := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Fatalf("header injection was not sanitized:\n%s", captured.Data)
		}
	}
	if !strings.Contains(headers, "Subject: [warning] hello  Bcc: evil@example.com") {
		t.Fatalf("subject was not flattened:\n%s", headers)
	}
}

func TestEmailChannelRequiresSTARTTLSSupport(t *testing.T) {
	// A fake sender cannot exercise the real protocol; this asserts the
	// normalized TLS mode reaches the injected sender unchanged.
	cfg := EmailChannel{Host: "smtp.example.com", Port: 587, From: "a@example.com", To: "b@example.com"}
	var got string
	sender := newEmailSender(cfg, func(ctx context.Context, req SMTPRequest) error {
		got = req.TLS
		return nil
	})
	if err := sender.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "starttls" {
		t.Fatalf("TLS = %q, want starttls default", got)
	}
}

func TestDefaultSMTPSendAcceptsMessageWhenQUITFails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		writer := bufio.NewWriter(conn)
		send := func(line string) {
			_, _ = writer.WriteString(line + "\r\n")
			_ = writer.Flush()
		}
		send("220 localhost ESMTP")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			command := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(command, "EHLO"), strings.HasPrefix(command, "HELO"):
				send("250-localhost")
				send("250 OK")
			case strings.HasPrefix(command, "MAIL FROM:"), strings.HasPrefix(command, "RCPT TO:"):
				send("250 OK")
			case command == "DATA":
				send("354 End data with <CR><LF>.<CR><LF>")
				for {
					dataLine, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if strings.TrimRight(dataLine, "\r\n") == "." {
						break
					}
				}
				send("250 OK")
			case command == "QUIT":
				send("500 QUIT failed")
				return
			default:
				send("250 OK")
			}
		}
	}()

	err = defaultSMTPSend(context.Background(), SMTPRequest{
		Addr: listener.Addr().String(),
		Host: "127.0.0.1",
		TLS:  "none",
		From: "from@example.com",
		To:   []string{"to@example.com"},
		Data: []byte("Subject: test\r\n\r\nhello\r\n"),
	})
	if err != nil {
		t.Fatalf("defaultSMTPSend() = %v after message accepted, want nil", err)
	}
}

func TestDefaultSMTPSendAlwaysUsesDeadline(t *testing.T) {
	oldTimeout := smtpDefaultTimeout
	smtpDefaultTimeout = 150 * time.Millisecond
	defer func() { smtpDefaultTimeout = oldTimeout }()

	for _, mode := range []string{"none", "ssl"} {
		t.Run(mode, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				// Stall long enough that only a finite socket deadline can
				// unblock the SMTP client in this test.
				time.Sleep(2 * time.Second)
			}()

			start := time.Now()
			err = defaultSMTPSend(context.Background(), SMTPRequest{
				Addr: listener.Addr().String(),
				Host: "127.0.0.1",
				TLS:  mode,
			})
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("defaultSMTPSend() = nil, want timeout error")
			}
			if elapsed > time.Second {
				t.Fatalf("defaultSMTPSend blocked for %v, want deadline under 1s", elapsed)
			}
		})
	}
}

func TestNotificationTraditionalChineseCopy(t *testing.T) {
	msg := testMessage()
	msg.Language = "zh-Hant"
	msg.Title = "帳號離線"
	msg.Severity = "error"
	text := formatMessageText(msg)
	for _, want := range []string{
		"事件：" + EventAccountOffline,
		"級別：錯誤",
		"節點：node-a",
		"時間：2026-11-29 09:30:00",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("zh-Hant message = %q, want %q", text, want)
		}
	}
	for _, unwanted := range []string{"级别", "错误", "节点", "时间"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("zh-Hant message contains simplified label %q: %q", unwanted, text)
		}
	}
	if got := localizedSeverity("zh-Hant", "error"); got != "錯誤" {
		t.Fatalf("zh-Hant severity = %q, want 錯誤", got)
	}
	if got := summaryTitle("daily", "zh-Hant"); got != "每日用量彙總" {
		t.Fatalf("zh-Hant daily title = %q", got)
	}
	body := summaryBody("daily", "2026-11-28", usageTotals{Succeeded: 1, Failed: 2, Tokens: 3, Credit: 4.5, Cost: 6.7}, "zh-Hant")
	if !strings.Contains(body, "週期：") || !strings.Contains(body, "請求：") || !strings.Contains(body, "失敗") ||
		strings.Contains(body, "周期") || strings.Contains(body, "请求") {
		t.Fatalf("zh-Hant summary body = %q", body)
	}
	if got := joinedReasons([]string{"need_relogin", "auto_disabled", "cooling", "consecutive_errors"}, "zh-Hant"); got != "需要重新登入, 自動停用, 冷卻中, 連續錯誤" {
		t.Fatalf("zh-Hant reasons = %q", got)
	}
}
