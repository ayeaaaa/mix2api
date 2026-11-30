package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
)

const (
	defaultTelegramEndpoint = "https://api.telegram.org"
	defaultPushPlusEndpoint = "https://www.pushplus.plus/send"
	defaultHTTPTimeout      = 20 * time.Second
	defaultRetryDelay       = 100 * time.Millisecond
	maxSendAttempts         = 3
	maxResponseBody         = 1 << 20
)

// smtpDefaultTimeout bounds every SMTP connection even when the caller's
// context has no deadline. It is a variable so the timeout path can be tested
// without waiting 20 seconds.
var smtpDefaultTimeout = defaultHTTPTimeout

// testSendTimeout bounds a panel test-send across every targeted channel. It is
// intentionally shorter than a production delivery budget: a misconfigured or
// blackholed endpoint must not hold the HTTP request open for minutes.
var testSendTimeout = 15 * time.Second

// Message is the channel-neutral payload rendered by every adapter.
type Message struct {
	ID       string
	Event    string
	Severity string
	Title    string
	Body     string
	Node     string
	TS       time.Time
	Data     map[string]any
	// Language selects the human-readable labels. Empty keeps the legacy
	// English rendering; "zh" and "zh-Hant" render Chinese labels.
	Language string
}

type channelSender interface {
	Send(context.Context, Message) error
}

// SMTPSend is the injectable transport used by the email adapter. The default
// implementation speaks SMTP directly; tests replace it to inspect the
// envelope without a network server.
type SMTPSend func(context.Context, SMTPRequest) error

// SMTPRequest is the fully rendered SMTP envelope and MIME message.
type SMTPRequest struct {
	Addr     string
	Host     string
	TLS      string
	From     string
	To       []string
	Username string
	Password string
	Data     []byte
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultHTTPTimeout,
		// Webhook redirects are explicitly forbidden; applying the same rule to
		// every channel avoids credential leakage through a redirect target.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func noRedirectClient(client *http.Client) *http.Client {
	if client == nil {
		return defaultHTTPClient()
	}
	if client.CheckRedirect != nil {
		return client
	}
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

// redactText removes every non-empty secret, including short test credentials,
// then delegates URL userinfo masking to the shared secrets helper.
func redactText(text string, values ...string) string {
	for _, value := range values {
		if value != "" {
			text = strings.ReplaceAll(text, value, "<redacted>")
		}
	}
	return secrets.Redact(text, values...)
}

func formatMessageText(msg Message) string {
	lang := notificationLanguage(msg.Language)
	eventLabel, severityLabelText, nodeLabel, timeLabel := "Event", "Severity", "Node", "Time"
	colon := ": "
	openTitle, closeTitle := "", ""
	if lang != "en" {
		eventLabel, severityLabelText, nodeLabel, timeLabel = "事件", "级别", "节点", "时间"
		colon = "："
		openTitle, closeTitle = "【", "】"
		if lang == "zh-Hant" {
			severityLabelText, nodeLabel, timeLabel = "級別", "節點", "時間"
		}
	}
	lines := make([]string, 0, 9)
	if msg.Title != "" {
		lines = append(lines, openTitle+msg.Title+closeTitle)
	}
	if msg.Event != "" {
		lines = append(lines, eventLabel+colon+msg.Event)
	}
	if msg.Severity != "" {
		lines = append(lines, severityLabelText+colon+localizedSeverity(lang, msg.Severity))
	}
	hasMeta := len(lines) > 0
	if msg.Body != "" {
		if hasMeta {
			lines = append(lines, "────────────────")
		}
		lines = append(lines, msg.Body)
	}
	if msg.Node != "" || !msg.TS.IsZero() {
		if hasMeta || msg.Body != "" {
			lines = append(lines, "────────────────")
		}
		if msg.Node != "" {
			lines = append(lines, nodeLabel+colon+msg.Node)
		}
		if !msg.TS.IsZero() {
			lines = append(lines, timeLabel+colon+msg.TS.Format("2006-01-02 15:04:05"))
		}
	}
	return strings.Join(lines, "\n")
}

// notificationLanguage normalizes a configured panel language for outbound
// text. An empty value keeps the legacy English rendering used by direct
// callers/tests.
func notificationLanguage(language string) string {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "zh", "zh-hant", "zh_hant":
		if strings.Contains(strings.ToLower(language), "hant") {
			return "zh-Hant"
		}
		return "zh"
	case "en":
		return "en"
	default:
		return "en"
	}
}

// localizedText picks a human-readable string. The optional hant argument is
// the Traditional Chinese variant; when omitted, zh-Hant falls back to zh.
func localizedText(language, zh, en string, hant ...string) string {
	switch language {
	case "zh":
		return zh
	case "zh-Hant":
		if len(hant) > 0 && strings.TrimSpace(hant[0]) != "" {
			return hant[0]
		}
		return zh
	default:
		return en
	}
}

func localizedSeverity(language, severity string) string {
	if language != "zh" && language != "zh-Hant" {
		return severity
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "info":
		return "提示"
	case "warning":
		return "警告"
	case "error":
		if language == "zh-Hant" {
			return "錯誤"
		}
		return "错误"
	default:
		return severity
	}
}

// postJSONBody POSTs a JSON body with retries for 429/5xx and transient
// transport errors. Errors never include response bodies and every supplied
// secret is redacted from transport error text.
func postJSONBody(ctx context.Context, client *http.Client, endpoint string, body []byte, headers map[string]string, name string, retryDelay time.Duration, attempts int, redactions ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = defaultHTTPClient()
	}
	if retryDelay <= 0 {
		retryDelay = defaultRetryDelay
	}
	if attempts <= 0 {
		attempts = maxSendAttempts
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("%s: build request: %s", name, redactText(err.Error(), redactions...))
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := client.Do(request)
		if err != nil {
			lastErr = fmt.Errorf("%s: request failed: %s", name, redactText(err.Error(), redactions...))
		} else {
			responseBody, _ := io.ReadAll(io.LimitReader(response.Body, maxResponseBody))
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return responseBody, nil
			}
			lastErr = fmt.Errorf("%s: HTTP %d", name, response.StatusCode)
			if response.StatusCode != http.StatusTooManyRequests && response.StatusCode < 500 {
				return nil, lastErr
			}
		}
		if attempt == attempts {
			break
		}
		timer := time.NewTimer(time.Duration(attempt) * retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

type telegramSender struct {
	token      string
	chatID     string
	endpoint   string
	client     *http.Client
	retryDelay time.Duration
	attempts   int
}

func (s *telegramSender) Send(ctx context.Context, msg Message) error {
	endpoint := strings.TrimRight(strings.TrimSpace(s.endpoint), "/")
	if endpoint == "" {
		endpoint = defaultTelegramEndpoint
	}
	requestURL := endpoint + "/bot" + s.token + "/sendMessage"
	payload := map[string]any{
		"chat_id":                  s.chatID,
		"text":                     formatMessageText(msg),
		"disable_web_page_preview": true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("telegram: encode request: %w", err)
	}
	response, err := postJSONBody(ctx, s.client, requestURL, body, map[string]string{"Content-Type": "application/json"}, "telegram", s.retryDelay, s.attempts, s.token)
	if err != nil {
		return err
	}
	var result struct {
		OK    *bool  `json:"ok"`
		Error string `json:"description"`
	}
	if len(bytes.TrimSpace(response)) > 0 && json.Unmarshal(response, &result) == nil && result.OK != nil && !*result.OK {
		return errors.New("telegram: API rejected message")
	}
	return nil
}

type webhookPayload struct {
	ID       string         `json:"id"`
	Event    string         `json:"event"`
	Severity string         `json:"severity"`
	Title    string         `json:"title"`
	Message  string         `json:"message"`
	Node     string         `json:"node"`
	TS       int64          `json:"ts"`
	Data     map[string]any `json:"data"`
}

type webhookSender struct {
	url        string
	secret     string
	client     *http.Client
	now        func() time.Time
	retryDelay time.Duration
	attempts   int
}

func (s *webhookSender) Send(ctx context.Context, msg Message) error {
	ts := msg.TS
	if ts.IsZero() {
		if s.now != nil {
			ts = s.now()
		} else {
			ts = time.Now()
		}
	}
	payload := webhookPayload{
		ID:       msg.ID,
		Event:    msg.Event,
		Severity: msg.Severity,
		Title:    msg.Title,
		Message:  msg.Body,
		Node:     msg.Node,
		TS:       ts.Unix(),
		Data:     msg.Data,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("webhook: encode request: %w", err)
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if s.secret != "" {
		timestamp := strconv.FormatInt(ts.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(s.secret))
		mac.Write([]byte(timestamp))
		mac.Write([]byte("."))
		mac.Write(body)
		headers["X-Mix2API-Timestamp"] = timestamp
		headers["X-Mix2API-Signature"] = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	_, err = postJSONBody(ctx, noRedirectClient(s.client), s.url, body, headers, "webhook", s.retryDelay, s.attempts, s.url, s.secret)
	return err
}

type pushplusPayload struct {
	Token    string `json:"token"`
	Title    string `json:"title"`
	Content  string `json:"content"`
	Template string `json:"template"`
	Topic    string `json:"topic,omitempty"`
}

type pushplusSender struct {
	token      string
	topic      string
	url        string
	client     *http.Client
	retryDelay time.Duration
	attempts   int
}

func (s *pushplusSender) Send(ctx context.Context, msg Message) error {
	endpoint := strings.TrimSpace(s.url)
	if endpoint == "" {
		endpoint = defaultPushPlusEndpoint
	}
	if !strings.HasSuffix(endpoint, "/send") {
		endpoint = strings.TrimRight(endpoint, "/") + "/send"
	}
	payload := pushplusPayload{
		Token:    s.token,
		Title:    msg.Title,
		Content:  formatMessageText(msg),
		Template: "txt",
		Topic:    s.topic,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("pushplus: encode request: %w", err)
	}
	response, err := postJSONBody(ctx, s.client, endpoint, body, map[string]string{"Content-Type": "application/json"}, "pushplus", s.retryDelay, s.attempts, s.token)
	if err != nil {
		return err
	}
	var result struct {
		Code int `json:"code"`
	}
	if len(bytes.TrimSpace(response)) > 0 && json.Unmarshal(response, &result) == nil && result.Code != 0 && result.Code != 200 {
		return fmt.Errorf("pushplus: API error code %d", result.Code)
	}
	return nil
}

type emailSender struct {
	cfg  EmailChannel
	send SMTPSend
}

func newEmailSender(cfg EmailChannel, send SMTPSend) *emailSender {
	if strings.TrimSpace(cfg.TLS) == "" {
		cfg.TLS = "starttls"
	}
	if send == nil {
		send = defaultSMTPSend
	}
	return &emailSender{cfg: cfg, send: send}
}

func (s *emailSender) Send(ctx context.Context, msg Message) error {
	request, err := buildSMTPRequest(s.cfg, msg)
	if err != nil {
		return err
	}
	if err := s.send(ctx, request); err != nil {
		return fmt.Errorf("email: send: %s", redactText(err.Error(), s.cfg.Password))
	}
	return nil
}

func buildSMTPRequest(cfg EmailChannel, msg Message) (SMTPRequest, error) {
	from, err := mail.ParseAddress(strings.TrimSpace(cfg.From))
	if err != nil {
		return SMTPRequest{}, errors.New("email: invalid from address")
	}
	recipients := parseRecipients(cfg.To)
	if len(recipients) == 0 {
		return SMTPRequest{}, errors.New("email: no recipients")
	}
	envelopeTo := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		parsed, err := mail.ParseAddress(recipient)
		if err != nil {
			return SMTPRequest{}, errors.New("email: invalid recipient address")
		}
		envelopeTo = append(envelopeTo, parsed.Address)
	}
	ts := msg.TS
	if ts.IsZero() {
		ts = time.Now()
	}
	subject := msg.Title
	if msg.Severity != "" {
		subject = "[" + localizedSeverity(notificationLanguage(msg.Language), msg.Severity) + "] " + msg.Title
	}
	var builder strings.Builder
	builder.WriteString("From: " + headerSafe(cfg.From) + "\r\n")
	builder.WriteString("To: " + headerSafe(strings.Join(recipients, ", ")) + "\r\n")
	builder.WriteString("Subject: " + headerSafe(subject) + "\r\n")
	builder.WriteString("Date: " + ts.Format(time.RFC1123Z) + "\r\n")
	builder.WriteString("MIME-Version: 1.0\r\n")
	builder.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	builder.WriteString("Content-Transfer-Encoding: 8bit\r\n")
	builder.WriteString("\r\n")
	builder.WriteString(strings.ReplaceAll(formatMessageText(msg), "\n", "\r\n"))
	builder.WriteString("\r\n")

	host := strings.TrimSpace(cfg.Host)
	return SMTPRequest{
		Addr:     net.JoinHostPort(host, strconv.Itoa(cfg.Port)),
		Host:     host,
		TLS:      strings.ToLower(strings.TrimSpace(cfg.TLS)),
		From:     from.Address,
		To:       envelopeTo,
		Username: cfg.Username,
		Password: cfg.Password,
		Data:     []byte(builder.String()),
	}, nil
}

func headerSafe(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.TrimSpace(value)
}

// smtpDeadline bounds every SMTP socket operation, preferring an earlier
// caller deadline when one is present.
func smtpDeadline(ctx context.Context, timeout time.Duration) time.Time {
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline
	}
	return deadline
}

// defaultSMTPSend implements the three supported TLS modes:
//   - starttls: plaintext connection upgraded with STARTTLS before auth.
//   - ssl: implicit TLS from the first byte.
//   - none: plaintext SMTP (intended for local relays).
func defaultSMTPSend(ctx context.Context, req SMTPRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	timeout := smtpDefaultTimeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	switch strings.ToLower(req.TLS) {
	case "ssl":
		rawConn, dialErr := dialer.DialContext(ctx, "tcp", req.Addr)
		if dialErr != nil {
			return dialErr
		}
		_ = rawConn.SetDeadline(smtpDeadline(ctx, timeout))
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: req.Host,
			MinVersion: tls.VersionTLS12,
		})
		if handshakeErr := tlsConn.HandshakeContext(ctx); handshakeErr != nil {
			_ = rawConn.Close()
			return handshakeErr
		}
		conn = tlsConn
	default:
		conn, err = dialer.DialContext(ctx, "tcp", req.Addr)
		if err != nil {
			return err
		}
		_ = conn.SetDeadline(smtpDeadline(ctx, timeout))
	}
	if err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, req.Host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer client.Close()

	if strings.EqualFold(req.TLS, "starttls") {
		if supported, _ := client.Extension("STARTTLS"); !supported {
			return errors.New("server does not support STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{ServerName: req.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if req.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", req.Username, req.Password, req.Host)); err != nil {
			return err
		}
	}
	if err := client.Mail(req.From); err != nil {
		return err
	}
	for _, recipient := range req.To {
		if err := client.Rcpt(recipient); err != nil {
			return err
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(req.Data); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	// The message has been accepted once the DATA terminator is acknowledged.
	// A failure during QUIT tears down an otherwise successful transaction and
	// must not be reported as a delivery failure; the deferred Close still
	// releases the connection.
	_ = client.Quit()
	return nil
}
