package raccoon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
)

const (
	// DefaultBaseURL is the production Raccoon API host used by v1.
	DefaultBaseURL = "https://xiaohuanxiong.com"

	// RefreshPath is the v1 token refresh endpoint.
	RefreshPath = "/api/web/auth/v1/refresh"

	// DefaultHTTPTimeout matches v1's 30-second token-refresh timeout.
	DefaultHTTPTimeout = 30 * time.Second

	// maxHTTPBodyBytes bounds response bodies so a broken upstream cannot
	// grow memory without limit.
	maxHTTPBodyBytes = 256 * 1024

	// maxMediaHTTPBodyBytes bounds image responses, which may carry a
	// multi-megabyte base64 payload. It still caps a broken upstream.
	maxMediaHTTPBodyBytes = 32 << 20

	// maxErrorMessageBytes caps upstream-derived reasons, matching v1.
	maxErrorMessageBytes = 500

	// DefaultUserAgent is the Raccoon desktop client identity sent upstream.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) RaccoonDesktop/1.1.0 Chrome/130.0.6723.118 Electron/33.2.0 Safari/537.36"
)

// raccoonUserAgent returns the desktop User-Agent, allowing
// WB_RACCOON_USER_AGENT to override it. Empty/whitespace overrides fall back
// to the upstream default.
func raccoonUserAgent() string {
	if value := strings.TrimSpace(os.Getenv("WB_RACCOON_USER_AGENT")); value != "" {
		return value
	}
	return DefaultUserAgent
}

func applyRaccoonUserAgent(headers http.Header) {
	if headers == nil {
		return
	}
	if strings.TrimSpace(headers.Get("User-Agent")) == "" {
		headers.Set("User-Agent", raccoonUserAgent())
	}
}

// ErrorKind classifies an upstream Raccoon failure.
type ErrorKind int

const (
	// KindTransient transient failures may be retried or failed over: network
	// errors, timeouts, malformed responses, and 5xx.
	KindTransient ErrorKind = iota
	// KindAuth means the account credentials were rejected and need re-login.
	KindAuth
	// KindBadRequest means the request itself was rejected.
	KindBadRequest
	// KindNotFound means the requested resource does not exist.
	KindNotFound
	// KindRateLimited means the upstream returned HTTP 429.
	KindRateLimited
	// KindUpstream means the upstream returned a 5xx response.
	KindUpstream
	// KindCreditExhausted means the account has no quota/credits left. It is
	// account-scoped, not a request validation error, and cools for the credit
	// window before another attempt. Keep 7 because chat.go defines
	// KindUnavailable as 6.
	KindCreditExhausted ErrorKind = 7
)

// APIError is a classified Raccoon HTTP failure. Message is always redacted:
// callers may surface it in logs or state reason strings.
type APIError struct {
	Kind    ErrorKind
	Status  int
	Message string
	// Code is the upstream business code when the response carried one (for
	// example the trusted-device 100002 "already bound" signal). It is never a
	// credential.
	Code string

	// RetryAfter and ResetAt carry rate-limit metadata for the generic API's
	// Retry-After and reset headers.
	RetryAfter time.Duration
	ResetAt    time.Time

	// Egress marks a failure charged to the proxy egress rather than the
	// account: a transport error or a 502/503/504.
	Egress bool
}

func (e *APIError) Error() string {
	if e == nil {
		return "raccoon: upstream error"
	}
	switch {
	case e.Status > 0 && e.Message != "":
		return fmt.Sprintf("raccoon: HTTP %d: %s", e.Status, e.Message)
	case e.Status > 0:
		return fmt.Sprintf("raccoon: HTTP %d", e.Status)
	case e.Message != "":
		return "raccoon: " + e.Message
	default:
		return "raccoon: upstream error"
	}
}

// HTTPStatus maps the classified failure to the v1 chat error status. A
// transport/network failure has no upstream HTTP status and is a 503; every
// other upstream failure is a 502. Authentication failures are 502 because the
// client's API key is not the rejected credential.
func (e *APIError) HTTPStatus() int {
	if e == nil {
		return http.StatusBadGateway
	}
	switch e.Kind {
	case KindBadRequest:
		return http.StatusBadRequest
	case KindAuth:
		return http.StatusBadGateway
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindCreditExhausted:
		return http.StatusTooManyRequests
	case KindUnavailable:
		return http.StatusServiceUnavailable
	case KindTransient:
		if e.Status == 0 {
			return http.StatusServiceUnavailable
		}
		return http.StatusBadGateway
	case KindNotFound:
		// A provider-side missing resource is a conflict in the generic chat
		// contract, matching the v1 Raccoon admin mapping.
		return http.StatusConflict
	case KindUpstream:
		return http.StatusBadGateway
	default:
		return http.StatusBadGateway
	}
}

// SafeMessage returns the provider message without the internal prefix and
// HTTP status label. This is the exact v1 wire message.
func (e *APIError) SafeMessage() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Message)
}

// ErrorType returns the OpenAI error type for the classified failure.
func (e *APIError) ErrorType() string {
	if e != nil && (e.Kind == KindRateLimited || e.Kind == KindCreditExhausted) {
		return "rate_limit_error"
	}
	return "invalid_request_error"
}

// RetryDelay implements providers.RetryMetadata.
func (e *APIError) RetryDelay() time.Duration {
	if e == nil {
		return 0
	}
	return e.RetryAfter
}

// RetryReset implements providers.RetryMetadata.
func (e *APIError) RetryReset() time.Time {
	if e == nil {
		return time.Time{}
	}
	return e.ResetAt
}

// GatewayHint returns v1's optional explanation for a classified upstream
// failure. Only the credit-exhausted shape is needed by the selected oracle:
// v1 adds the daily-check-in hint when the upstream says credits are
// insufficient (HTTP 400/402), and leaves every other failure without a hint.
func (e *APIError) GatewayHint() string {
	if e == nil {
		return ""
	}
	if e.Kind == KindCreditExhausted {
		return "account credits exhausted at upstream; waiting for daily check-in to restore"
	}
	message := strings.ToLower(strings.TrimSpace(e.Message))
	if e.Status == http.StatusPaymentRequired ||
		(strings.Contains(message, "insufficient") && strings.Contains(message, "credit")) {
		return "account credits exhausted at upstream; waiting for daily check-in to restore"
	}
	return ""
}

// IsAuthError reports whether err is an authentication failure. A non-API
// error, such as a network or filesystem error, is never an auth failure.
func IsAuthError(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Kind == KindAuth
}

// IsTransientError reports whether err is a retryable upstream failure.
func IsTransientError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Kind {
	case KindTransient, KindRateLimited, KindUpstream:
		return true
	default:
		return false
	}
}

// HTTPClientOptions configures a Raccoon HTTP client. A zero timeout uses
// DefaultHTTPTimeout; an empty BaseURL uses WB_RACCOON_BASE_URL when set and
// DefaultBaseURL otherwise.
type HTTPClientOptions struct {
	BaseURL string
	Timeout time.Duration
}

// HTTPClient sends Raccoon JSON requests through the shared core transport.
// Each request selects its proxy slot explicitly; it never falls back to a
// second transport or the process proxy environment.
type HTTPClient struct {
	client  *transport.Client
	baseURL string
	timeout time.Duration
}

// NewHTTPClient returns a Raccoon API client. A nil transport client is
// replaced with a default core transport so tests can inject one and
// production code cannot accidentally create a different HTTP stack.
func NewHTTPClient(client *transport.Client, opts HTTPClientOptions) *HTTPClient {
	if client == nil {
		client = transport.NewClient(transport.ClientOptions{})
	}
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" {
		baseURL = defaultBaseURL()
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultHTTPTimeout
	}
	return &HTTPClient{
		client:  client,
		baseURL: strings.TrimRight(baseURL, "/"),
		timeout: timeout,
	}
}

func defaultBaseURL() string {
	if value := strings.TrimSpace(os.Getenv("WB_RACCOON_BASE_URL")); value != "" {
		return value
	}
	return DefaultBaseURL
}

// DoJSON sends one JSON request and returns the decoded object. RedactValues
// are the account's secrets; they and any encoded bearer/named token fields
// are removed from every returned error. Response bodies are bounded.
func (c *HTTPClient) DoJSON(
	ctx context.Context,
	method, path string,
	headers http.Header,
	body []byte,
	proxyURL string,
	redactValues ...string,
) (map[string]any, error) {
	return c.doJSON(ctx, method, path, headers, body, proxyURL, c.timeout, maxHTTPBodyBytes, redactValues...)
}

// DoMediaJSON is DoJSON for image responses. It uses a longer timeout and a
// larger body cap because generated images are returned as base64 or long
// signed URLs. Error classification and redaction stay identical.
func (c *HTTPClient) DoMediaJSON(
	ctx context.Context,
	method, path string,
	headers http.Header,
	body []byte,
	proxyURL string,
	timeout time.Duration,
	redactValues ...string,
) (map[string]any, error) {
	if timeout <= 0 {
		timeout = c.timeout
	}
	return c.doJSON(ctx, method, path, headers, body, proxyURL, timeout, maxMediaHTTPBodyBytes, redactValues...)
}

func (c *HTTPClient) doJSON(
	ctx context.Context,
	method, path string,
	headers http.Header,
	body []byte,
	proxyURL string,
	timeout time.Duration,
	maxBytes int64,
	redactValues ...string,
) (map[string]any, error) {
	if c == nil {
		return nil, errors.New("raccoon: http client is nil")
	}
	if ctx == nil {
		return nil, errors.New("raccoon: nil context")
	}
	if c.client == nil {
		return nil, errors.New("raccoon: http transport is nil")
	}
	if maxBytes <= 0 {
		maxBytes = maxHTTPBodyBytes
	}

	requestCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	request, err := http.NewRequestWithContext(requestCtx, method, c.resolve(path), bytes.NewReader(body))
	if err != nil {
		return nil, &APIError{Kind: KindTransient, Message: "raccoon: build request failed"}
	}
	if headers != nil {
		request.Header = headers.Clone()
	}
	applyRaccoonUserAgent(request.Header)
	if request.Header.Get("Accept") == "" {
		request.Header.Set("Accept", "application/json")
	}
	if len(body) > 0 && request.Header.Get("Content-Type") == "" {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := c.client.Do(requestCtx, request, proxyURL)
	if err != nil {
		if uid := transport.AccountUID(requestCtx); uid != "" && c.client != nil {
			c.client.DropAccountIdle(uid)
		}
		// Only caller cancellation is propagated; deadlines and transport
		// failures are transient upstream conditions, matching v1.
		if ctxErr := ctx.Err(); ctxErr == context.Canceled {
			return nil, ctxErr
		}
		return nil, &APIError{
			Kind:    KindTransient,
			Message: redactText("raccoon: cannot reach upstream: "+err.Error(), redactValues...),
			Egress:  true,
		}
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBytes))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr == context.Canceled {
			return nil, ctxErr
		}
		return nil, &APIError{
			Kind:    KindTransient,
			Status:  response.StatusCode,
			Message: redactText("raccoon: read response failed: "+err.Error(), redactValues...),
		}
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, newAPIError(response.StatusCode, raw, redactValues...)
	}

	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return nil, &APIError{
			Kind:    KindTransient,
			Status:  response.StatusCode,
			Message: fmt.Sprintf("raccoon: non-JSON response (HTTP %d)", response.StatusCode),
		}
	}
	return payload, nil
}

// accountContext attaches the account's current UID so the shared HTTP client
// selects that account's isolated keep-alive transport.
func accountContext(ctx context.Context, account *Account) context.Context {
	if account == nil {
		return ctx
	}
	uid, _ := account.currentUID()
	return transport.WithAccountUID(ctx, uid)
}

func (c *HTTPClient) resolve(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return c.baseURL + "/" + strings.TrimLeft(path, "/")
}

func newAPIError(status int, body []byte, redactValues ...string) *APIError {
	message := errorMessage(body, redactValues...)
	code := errorCode(body)
	combined := strings.TrimSpace(code + " " + string(body) + " " + message)
	if risk := riskControlCode(combined); risk != "" && (status == 0 || status == http.StatusForbidden || status == http.StatusTooManyRequests) {
		code = risk
	}
	kind := classifyHTTPError(status, string(body), message, code)
	return &APIError{
		Kind:    kind,
		Status:  status,
		Message: message,
		Code:    code,
		Egress:  status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout,
	}
}

// errorCode extracts a non-zero upstream business code for callers that need
// to distinguish protocol states (for example 100002 already-bound). It never
// returns message text, so it cannot leak a credential.
func errorCode(body []byte) string {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return ""
	}
	for _, container := range []map[string]any{
		payload,
		mapValue(payload["error"]),
		mapValue(payload["data"]),
	} {
		if container == nil {
			continue
		}
		if code := errorCodeValue(container); code != "" {
			return code
		}
	}
	return ""
}

func mapValue(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func errorCodeValue(payload map[string]any) string {
	for _, key := range []string{"code", "error_code"} {
		raw, ok := payload[key]
		if !ok || zeroErrorCode(raw) {
			continue
		}
		switch value := raw.(type) {
		case string:
			return strings.TrimSpace(value)
		case json.Number:
			return value.String()
		case float64:
			return strconv.FormatFloat(value, 'f', -1, 64)
		default:
			return fmt.Sprint(value)
		}
	}
	return ""
}

// errorMessage extracts the most useful upstream message and redacts it. It
// never returns the raw body unless no structured message exists, and even
// then the body is bounded and redacted.
func errorMessage(body []byte, redactValues ...string) string {
	var payload any
	_ = json.Unmarshal(body, &payload)

	message := ""
	if object, ok := payload.(map[string]any); ok {
		for _, key := range []string{"message", "error_msg", "error_description", "error"} {
			switch value := object[key].(type) {
			case string:
				message = strings.TrimSpace(value)
			case map[string]any:
				for _, nestedKey := range []string{"message", "error_msg"} {
					if nested, ok := value[nestedKey].(string); ok {
						message = strings.TrimSpace(nested)
						if message != "" {
							break
						}
					}
				}
			}
			if message != "" {
				break
			}
		}
		if message == "" {
			if data, ok := object["data"].(map[string]any); ok {
				if nested, ok := data["message"].(string); ok {
					message = strings.TrimSpace(nested)
				}
			}
		}
		if message == "" {
			for _, key := range []string{"code", "error_code"} {
				if code, ok := object[key]; ok && !zeroErrorCode(code) {
					message = fmt.Sprintf("%s=%v", key, code)
					break
				}
			}
		}
	}

	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	// Redact before capping so a truncated token prefix cannot survive.
	message = redactText(message, redactValues...)
	return truncateUTF8(message, maxErrorMessageBytes)
}

func zeroErrorCode(code any) bool {
	switch value := code.(type) {
	case nil:
		return true
	case string:
		value = strings.TrimSpace(value)
		return value == "" || value == "0"
	case json.Number:
		return value.String() == "0"
	case float64:
		return value == 0
	case int:
		return value == 0
	case int64:
		return value == 0
	default:
		return false
	}
}

func truncateUTF8(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	text = text[:limit]
	for len(text) > 0 && !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

var (
	bearerSecretPattern = regexp.MustCompile(`(?i)\bbearer\s+[^\s,;"']+`)
	namedSecretPattern  = regexp.MustCompile(`(?i)(["']?(?:authorization_code|error_code|access_token|refresh_token|authorization|code)["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|[^\s,;"'&}]+)`)
	jwtSecretPattern    = regexp.MustCompile(`[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
)

// redactText removes known secret values plus common token-shaped fields and
// bearer/JWT forms. It is deliberately conservative: over-redacting an error
// is preferable to leaking a credential into a log or state reason.
func redactText(text string, values ...string) string {
	text = secrets.Redact(text, values...)
	text = bearerSecretPattern.ReplaceAllString(text, "Bearer <redacted>")
	text = namedSecretPattern.ReplaceAllString(text, "$1<redacted>")
	text = jwtSecretPattern.ReplaceAllString(text, "<redacted-jwt>")
	return text
}
