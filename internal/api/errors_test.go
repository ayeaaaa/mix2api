package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type hintTestError struct {
	hint string
}

func (e *hintTestError) Error() string       { return "upstream failed" }
func (e *hintTestError) HTTPStatus() int     { return http.StatusBadRequest }
func (e *hintTestError) ErrorType() string   { return "invalid_request_error" }
func (e *hintTestError) SafeMessage() string { return "insufficient credits; please top up" }
func (e *hintTestError) GatewayHint() string { return e.hint }

type poolBusyTestError struct{}

func (e *poolBusyTestError) Error() string       { return "gateway is at its concurrent chat limit" }
func (e *poolBusyTestError) HTTPStatus() int     { return http.StatusTooManyRequests }
func (e *poolBusyTestError) ErrorType() string   { return "rate_limit_error" }
func (e *poolBusyTestError) SafeMessage() string { return "gateway is at its concurrent chat limit" }
func (e *poolBusyTestError) ErrorCode() string   { return "pool_busy" }
func (e *poolBusyTestError) RetryDelay() time.Duration {
	return 5 * time.Second
}
func (e *poolBusyTestError) RetryReset() time.Time { return time.Now().Add(5 * time.Second) }

// TestPoolBusyWireEnvelope proves the v1 busy envelope: 429, Retry-After 5,
// rate_limit_error, and a string code of pool_busy (not the numeric status).
func TestPoolBusyWireEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	writeFailure(rec, &poolBusyTestError{})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (body=%s)", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
	var body struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error["code"] != "pool_busy" {
		t.Fatalf("error.code = %#v, want pool_busy", body.Error["code"])
	}
	if body.Error["type"] != "rate_limit_error" {
		t.Fatalf("error.type = %#v, want rate_limit_error", body.Error["type"])
	}
	if body.Error["retry_after"] != float64(5) {
		t.Fatalf("error.retry_after = %#v, want 5", body.Error["retry_after"])
	}
}

func TestWriteFailureAddsGatewayHintOnlyWhenSet(t *testing.T) {
	const want = "account credits exhausted at upstream; waiting for daily check-in to restore"
	rec := httptest.NewRecorder()
	writeFailure(rec, &hintTestError{hint: want})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	var body struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error["gateway_hint"] != want {
		t.Fatalf("gateway_hint = %#v, want %q", body.Error["gateway_hint"], want)
	}

	rec = httptest.NewRecorder()
	writeFailure(rec, &hintTestError{})
	body = struct {
		Error map[string]any `json:"error"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, present := body.Error["gateway_hint"]; present {
		t.Fatalf("empty hint was written: %#v", body.Error)
	}
}
