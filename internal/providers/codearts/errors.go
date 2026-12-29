package codearts

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ErrorKind classifies a CodeArts chat failure. The kind drives failover and
// account bookkeeping; HTTPStatus maps it to the client-visible v1 status.
type ErrorKind int

const (
	// KindBadRequest is a request validation failure. It is never retried on
	// another account because the request, not the account, is at fault.
	KindBadRequest ErrorKind = iota

	// KindAuth means the upstream rejected the account credentials. The
	// account is disabled (terminal) and the request may fail over.
	KindAuth

	// KindRateLimited is an upstream HTTP 429 or an equivalent throttling
	// event. The account is cooled softly and the request may fail over.
	KindRateLimited

	// KindConcurrency is CodeArts' 400 "too many concurrent sessions" answer.
	// It is retried once on the same account, then cooled and failed over.
	KindConcurrency

	// KindCreditExhausted is the account-level "credits are empty" 400. The
	// account is parked and the request fails over to another account.
	KindCreditExhausted

	// KindUnavailable means no local account could serve the request, or the
	// upstream could not be reached. v1 maps these chat failures to 502.
	KindUnavailable

	// KindRealmDisabled is the disabled-realm gate used by non-chat surfaces
	// such as /v1/models. It keeps v1's exact 503 status while chat's local
	// unavailable failures keep their v1 502 mapping.
	KindRealmDisabled

	// KindUpstream is any other upstream failure.
	KindUpstream

	// KindServer is an upstream HTTP 5xx. Unlike KindUpstream, the upstream
	// status is passed through to the client instead of being flattened to
	// 502, and OpenChat retries it exactly once without cooling the account.
	KindServer

	// KindContentBlocked is a terminal upstream moderation rejection (81011).
	// The request itself is blocked for every credential, so it is never
	// retried, rotated, or charged to the account.
	KindContentBlocked
)

// APIError is a classified CodeArts failure. Message is already redacted and
// bounded, so it is safe to persist as a state reason or return to a client.
type APIError struct {
	Kind       ErrorKind
	Status     int
	Message    string
	RetryAfter time.Duration
	ResetAt    time.Time

	// Code optionally replaces the numeric HTTP status in the wire envelope
	// (for example UPSTREAM_STREAM_REJECTED).
	Code string

	// Egress marks a failure charged to the proxy egress rather than the
	// account: a transport error from the shared HTTP client or a 502/503/504.
	Egress bool
}

// Error is the internal logging form. The API layer uses SafeMessage for the
// wire response and never writes this string to a client.
func (e *APIError) Error() string {
	if e == nil {
		return "codearts: upstream error"
	}
	switch {
	case e.Status > 0 && e.Message != "":
		return fmt.Sprintf("codearts: HTTP %d: %s", e.Status, e.Message)
	case e.Status > 0:
		return fmt.Sprintf("codearts: HTTP %d", e.Status)
	case e.Message != "":
		return "codearts: " + e.Message
	default:
		return "codearts: upstream error"
	}
}

// HTTPStatus maps the kind to the v1 chat error status. Authentication
// failures are 502 because the client's API key is not the rejected
// credential. Concurrency is a 429 like v1's CodeArts mapping. Local
// no-account/unreachable failures are 502 like v1's generic CodeArtsError
// mapping; only the non-chat disabled-realm gate uses 503.
func (e *APIError) HTTPStatus() int {
	if e == nil {
		return http.StatusBadGateway
	}
	switch e.Kind {
	case KindBadRequest:
		return http.StatusBadRequest
	case KindCreditExhausted:
		return http.StatusTooManyRequests
	case KindContentBlocked:
		return http.StatusForbidden
	case KindRateLimited, KindConcurrency:
		return http.StatusTooManyRequests
	case KindRealmDisabled:
		return http.StatusServiceUnavailable
	case KindServer:
		// Pass a real upstream 5xx through unchanged; a malformed status still
		// falls back to the generic gateway status.
		if e.Status >= 500 && e.Status <= 599 {
			return e.Status
		}
		return http.StatusBadGateway
	default:
		return http.StatusBadGateway
	}
}

// ErrorType returns the OpenAI error type for the kind.
func (e *APIError) ErrorType() string {
	if e == nil {
		return "invalid_request_error"
	}
	switch e.Kind {
	case KindRateLimited, KindConcurrency, KindCreditExhausted:
		return "rate_limit_error"
	case KindServer:
		return "server_error"
	default:
		return "invalid_request_error"
	}
}

// ErrorCode implements providers.ErrorCoder. An empty value keeps the
// envelope's numeric `error.code` shape.
func (e *APIError) ErrorCode() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Code)
}

// SafeMessage returns the redacted client-facing message without the internal
// prefix or status label.
func (e *APIError) SafeMessage() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Message)
}

// newChatError builds a redacted, bounded APIError for one account.
func newChatError(kind ErrorKind, status int, message string, auth Auth) *APIError {
	return &APIError{
		Kind:    kind,
		Status:  status,
		Message: redactChatMessage(message, auth),
	}
}

// redactChatMessage removes every known credential, masks proxy userinfo, and
// caps the text at v1's 500-rune error budget.
func redactChatMessage(message string, auth Auth) string {
	values := codeartsSecretValues(auth)
	message = redactText(message, values)
	message = maskProxyURL(message)
	message = truncateRunes(message, 500)
	return strings.TrimSpace(message)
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
