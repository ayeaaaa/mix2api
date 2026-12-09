package codearts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestCodeArtsStreamRejected covers the two positions the upstream's opaque
// "The request param is invalid" rejection can appear in:
//
//   - as the first SSE data event, the request itself is wrong and stays 400;
//   - after content has streamed, the upstream gave up mid-flight and the
//     client must be told to retry with 429 UPSTREAM_STREAM_REJECTED.
func TestCodeArtsStreamRejected(t *testing.T) {
	t.Run("first frame stays a 400", func(t *testing.T) {
		fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			t5WriteSSEFrames(w, t5DataFrame(`{"error_code":"invalid_param","error_msg":"The request param is invalid, Please check it"}`))
		})
		provider, accounts := newT5Provider(t, "u1")
		_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Kind != KindBadRequest || apiErr.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("first-frame rejection = %v, want 400", err)
		}
		if fake.callCount() != 1 {
			t.Fatalf("first-frame calls = %d, want 1 (no failover)", fake.callCount())
		}
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("slot leak after first-frame rejection: %d", accounts["u1"].activeConcurrent)
		}
		if accounts["u1"].State.CoolUntil != 0 {
			t.Fatalf("first-frame rejection cooled the account: %v", accounts["u1"].State.CoolUntil)
		}
	})

	t.Run("mid stream becomes retryable 429", func(t *testing.T) {
		newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
			t5WriteSSEFrames(w,
				t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`),
				t5DataFrame(`{"error_code":"invalid_param","error_msg":"The request param is invalid, Please check it"}`),
			)
		})
		provider, accounts := newT5Provider(t, "u1")
		stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
			"model":    "GLM-5.2",
			"messages": t5Messages(t5UserMessage("hi")),
		}, ""))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		first, err := stream.Next()
		if err != nil || t5Delta(first)["content"] != "partial" {
			t.Fatalf("first frame = %q, err %v", first, err)
		}
		_, err = stream.Next()
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("mid-stream rejection = %v, want *APIError", err)
		}
		if apiErr.Kind != KindRateLimited || apiErr.HTTPStatus() != http.StatusTooManyRequests {
			t.Fatalf("mid-stream mapping = kind %v status %d, want 429", apiErr.Kind, apiErr.HTTPStatus())
		}
		if got := apiErr.ErrorCode(); got != "UPSTREAM_STREAM_REJECTED" {
			t.Fatalf("mid-stream code = %q, want UPSTREAM_STREAM_REJECTED", got)
		}
		if !strings.Contains(apiErr.SafeMessage(), "param is invalid") {
			t.Fatalf("mid-stream message = %q", apiErr.SafeMessage())
		}
		if accounts["u1"].activeConcurrent != 0 {
			t.Fatalf("slot leak after mid-stream rejection: %d", accounts["u1"].activeConcurrent)
		}
		if accounts["u1"].State.CoolUntil == 0 {
			t.Fatal("mid-stream rejection did not record a soft cooldown")
		}
		if apiErr.RetryAfter <= 0 || apiErr.ResetAt.IsZero() {
			t.Fatalf("mid-stream retry metadata = %v/%v", apiErr.RetryAfter, apiErr.ResetAt)
		}
		if _, err := stream.Next(); !errors.Is(err, io.EOF) {
			t.Fatalf("Next after rejection = %v, want io.EOF", err)
		}
	})
}
