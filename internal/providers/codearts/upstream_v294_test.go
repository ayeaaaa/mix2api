package codearts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestCodeArtsCreditCooldownDefault(t *testing.T) {
	store := config.New(filepath.Join(t.TempDir(), "settings.json"))
	if got := LoadConfig(store).CreditCooldownSeconds; got != 600 {
		t.Fatalf("default credit_cooldown_seconds = %v, want 600", got)
	}
}

func TestCodeArtsCreditExhaustedExponentialBackoff(t *testing.T) {
	dir := t.TempDir()
	writeTestAuth(t, dir, "u1", "")
	now := time.Unix(1800000000, 0)
	p := newTestPool(t, dir, normalizeConfig(map[string]any{"enabled": true}))
	p.now = func() time.Time { return now }
	account := p.Get("u1")
	if account == nil {
		t.Fatal("u1 missing")
	}
	wantSeconds := []float64{600, 1200, 2400, 3600, 3600, 3600}
	for index, want := range wantSeconds {
		delay, err := p.NoteCreditExhausted(account, "积分已耗尽")
		if err != nil {
			t.Fatalf("NoteCreditExhausted #%d: %v", index+1, err)
		}
		if delay != time.Duration(want*float64(time.Second)) {
			t.Fatalf("credit cooldown #%d = %v, want %.0fs", index+1, delay, want)
		}
		account.mu.Lock()
		coolUntil := account.State.CoolUntil
		streak := account.State.CreditExhaustedStreak
		account.mu.Unlock()
		if got := coolUntil - float64(now.Unix()); got != want {
			t.Fatalf("cool_until #%d = %v, want %v", index+1, got, want)
		}
		if streak != index+1 {
			t.Fatalf("credit_exhausted_streak #%d = %d, want %d", index+1, streak, index+1)
		}
	}
	if err := p.NoteSuccess(account); err != nil {
		t.Fatal(err)
	}
	account.mu.Lock()
	streak := account.State.CreditExhaustedStreak
	account.mu.Unlock()
	if streak != 0 {
		t.Fatalf("NoteSuccess did not reset credit streak: %d", streak)
	}
}

func TestCodeArtsAllCreditsExhaustedReturns429WithRetryAfter(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error_msg":"积分已耗尽"}`)
	})
	_ = fake
	provider, accounts := newT5Provider(t, "u1", "u2", "u3", "u4", "u5")
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("OpenChat error = %T %v, want *APIError", err, err)
	}
	if apiErr.Kind != KindCreditExhausted || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("error = kind %v status %d, want credit-exhausted 429", apiErr.Kind, apiErr.HTTPStatus())
	}
	if apiErr.SafeMessage() != allCreditsExhaustedMessage {
		t.Fatalf("message = %q, want %q", apiErr.SafeMessage(), allCreditsExhaustedMessage)
	}
	if apiErr.RetryAfter <= 0 || apiErr.ResetAt.IsZero() {
		t.Fatalf("retry metadata = %v/%v, want positive", apiErr.RetryAfter, apiErr.ResetAt)
	}
	chatCalls := 0
	for _, capture := range fake.snapshot() {
		if capture.Path == chatCompletionsPath {
			chatCalls++
		}
	}
	if chatCalls != 4 {
		t.Fatalf("chat calls = %d, want 4 (credit probe cap)", chatCalls)
	}
	cooled := 0
	for uid, account := range accounts {
		account.mu.Lock()
		cooling := account.State.CoolUntil > float64(time.Now().Unix())
		account.mu.Unlock()
		if cooling {
			cooled++
		}
		if account.activeConcurrent != 0 {
			t.Fatalf("%s slot leak: %d", uid, account.activeConcurrent)
		}
	}
	if cooled != 4 {
		t.Fatalf("cooled accounts = %d, want 4 (probe cap; %v)", cooled, accounts)
	}
}
