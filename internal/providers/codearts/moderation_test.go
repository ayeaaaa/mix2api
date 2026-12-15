package codearts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func assertCodeArtsContentBlocked(t *testing.T, err error, accounts map[string]*Account, fake *t5Fake) *APIError {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %T %v, want *APIError", err, err)
	}
	if apiErr.Kind != KindContentBlocked || apiErr.HTTPStatus() != http.StatusForbidden {
		t.Fatalf("error kind/status = %v/%d, want content-blocked/403", apiErr.Kind, apiErr.HTTPStatus())
	}
	if strings.Contains(apiErr.SafeMessage(), "PRIVATE") || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("moderation error leaked upstream message: %q", apiErr.SafeMessage())
	}
	if fake.callCount() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no account rotation)", fake.callCount())
	}
	for uid, account := range accounts {
		if account.activeConcurrent != 0 {
			t.Fatalf("account %s slot leaked: %d", uid, account.activeConcurrent)
		}
		if account.State.CoolUntil != 0 || account.State.ErrCount != 0 || account.State.LastError != "" {
			t.Fatalf("account %s was penalized: %+v", uid, account.State)
		}
	}
	return apiErr
}

func TestCodeArtsModerationFirstResponse(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{
			name:        "http 403 full code",
			status:      http.StatusForbidden,
			contentType: "application/json",
			body:        `{"error_code":"InferHub.ModelArts.81011.403","message":"PRIVATE"}`,
		},
		{
			name:        "http 400 nested numeric code",
			status:      http.StatusBadRequest,
			contentType: "application/json",
			body:        `{"error":{"code":81011,"message":"PRIVATE"}}`,
		},
		{
			name:        "http 200 sse string code",
			status:      http.StatusOK,
			contentType: "text/event-stream",
			body:        "data: {\"code\":\"81011\",\"message\":\"PRIVATE\"}\n\n",
		},
		{
			name:        "http 200 sse nested full code",
			status:      http.StatusOK,
			contentType: "text/event-stream",
			body:        "data: {\"error\":{\"error_code\":\"InferHub.ModelArts.81011.403\"}}\n\n",
		},
		{
			name:        "http 200 raw json body",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"error":{"code":81011}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			provider, accounts := newT5Provider(t, "u1", "u2")
			_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.2",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			apiErr := assertCodeArtsContentBlocked(t, err, accounts, fake)
			if got := apiErr.ErrorCode(); got != "81011" {
				t.Fatalf("error code = %q, want 81011", got)
			}
		})
	}
}

func TestCodeArtsModerationMidStreamIsTerminalWithoutCooldown(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSSEFrames(w,
			t5DataFrame(`{"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`),
			t5DataFrame(`{"error_code":"81011","message":"PRIVATE"}`),
		)
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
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
	assertCodeArtsContentBlocked(t, err, accounts, fake)
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after moderation block = %v, want io.EOF", err)
	}
}

func TestCodeArtsModerationCodeMatchingIsExact(t *testing.T) {
	full := "InferHub.ModelArts.81011.403"
	for _, code := range []string{"1810112", "81011.403", full + "x", "permission_denied", "181011"} {
		frame := []byte(`{"code":"` + code + `","message":"PRIVATE"}`)
		apiErr := embeddedChatError(frame, testAuth("u1"))
		if apiErr == nil {
			t.Fatalf("embeddedChatError(%s) = nil", code)
		}
		if apiErr.Kind == KindContentBlocked {
			t.Fatalf("similar code %q triggered moderation", code)
		}
	}
	// The marker in human-readable text is not a moderation code.
	messageOnly := embeddedChatError([]byte(`{"code":"permission_denied","message":"`+full+`"}`), testAuth("u1"))
	if messageOnly == nil || messageOnly.Kind == KindContentBlocked {
		t.Fatalf("message text triggered moderation: %#v", messageOnly)
	}
	// Unrelated statuses keep their existing auth classification.
	if apiErr := classifyChatHTTP(http.StatusUnauthorized, []byte(`{"code":81011}`), testAuth("u1")); apiErr.Kind != KindAuth {
		t.Fatalf("401 code 81011 kind = %v, want auth", apiErr.Kind)
	}
	if apiErr := classifyChatHTTP(http.StatusForbidden, []byte(`{"code":"1810112"}`), testAuth("u1")); apiErr.Kind != KindAuth {
		t.Fatalf("403 similar code kind = %v, want auth", apiErr.Kind)
	}
	// All supported positive spellings match, top-level and nested.
	for _, payload := range []string{
		`{"code":"` + full + `"}`,
		`{"error_code":"81011"}`,
		`{"code":81011}`,
		`{"error":{"code":81011}}`,
		`{"error":{"error_code":"` + full + `"}}`,
	} {
		apiErr := embeddedChatError([]byte(payload), testAuth("u1"))
		if apiErr == nil || apiErr.Kind != KindContentBlocked || apiErr.HTTPStatus() != http.StatusForbidden {
			t.Fatalf("payload %s = %#v, want content-blocked 403", payload, apiErr)
		}
	}
}
