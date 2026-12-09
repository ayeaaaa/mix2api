package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type sseTestError struct {
	code    string
	delay   time.Duration
	resetAt time.Time
}

func (e *sseTestError) Error() string             { return "stream rejected" }
func (e *sseTestError) HTTPStatus() int           { return http.StatusTooManyRequests }
func (e *sseTestError) ErrorType() string         { return "rate_limit_error" }
func (e *sseTestError) SafeMessage() string       { return "upstream rejected the stream" }
func (e *sseTestError) ErrorCode() string         { return e.code }
func (e *sseTestError) RetryDelay() time.Duration { return e.delay }
func (e *sseTestError) RetryReset() time.Time     { return e.resetAt }

func TestWriteSSEErrorUsesProviderCodeAndRetryMetadata(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := newSSEWriter(recorder)
	reset := time.Now().Add(60 * time.Second).UTC().Truncate(time.Second)
	writeSSEError(writer, &sseTestError{
		code: "UPSTREAM_STREAM_REJECTED", delay: 60 * time.Second, resetAt: reset,
	})
	body := recorder.Body.String()
	if !strings.Contains(body, `"code":"UPSTREAM_STREAM_REJECTED"`) {
		t.Fatalf("SSE error did not carry provider code: %s", body)
	}
	if !strings.Contains(body, `"type":"rate_limit_error"`) {
		t.Fatalf("SSE error did not carry provider type: %s", body)
	}
	if !strings.Contains(body, `"retry_after":60`) {
		t.Fatalf("SSE error did not carry retry_after: %s", body)
	}
	payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), "data:"))
	var envelope struct {
		Error struct {
			Code       string `json:"code"`
			RetryAfter int64  `json:"retry_after"`
			ResetAt    string `json:"reset_at"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		t.Fatalf("decode SSE error: %v (%s)", err, body)
	}
	if envelope.Error.Code != "UPSTREAM_STREAM_REJECTED" || envelope.Error.RetryAfter != 60 {
		t.Fatalf("SSE error envelope = %#v", envelope.Error)
	}
	if envelope.Error.ResetAt != reset.Format(time.RFC3339) {
		t.Fatalf("reset_at = %q, want %q", envelope.Error.ResetAt, reset.Format(time.RFC3339))
	}
}

func TestWriteSSEErrorFallsBackToGenericCode(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := newSSEWriter(recorder)
	writeSSEError(writer, localFailure(http.StatusBadGateway, "stream died"))
	body := recorder.Body.String()
	if !strings.Contains(body, `"code":"upstream_stream_error"`) {
		t.Fatalf("generic SSE error code missing: %s", body)
	}
}
