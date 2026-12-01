package usage

import (
	"context"
	"testing"
	"time"
)

func TestKeyCreditsSumsLedgerByKey(t *testing.T) {
	now := time.Now()
	rows := []map[string]any{
		row(float64(now.Unix()), "m", "intl", "acct-a", 10, 2, map[string]any{"key": "k1", "credit": 1.5}),
		row(float64(now.Unix()), "m", "intl", "", 5, 0, map[string]any{"key": "k1", "credit": 0.25, "error": true}),
		row(float64(now.AddDate(0, 0, -1).Unix()), "m", "intl", "acct-a", 7, 1, map[string]any{"key": "k1", "credit": 2.0}),
		row(float64(now.Unix()), "m", "intl", "acct-b", 9, 1, map[string]any{"key": "k2", "credit": 4.0}),
		row(float64(now.Unix()), "m", "intl", "acct-c", 9, 1, map[string]any{"key": "k1"}),
	}
	env := newTestEnv(t, rows)
	env.Now = now
	service := env.service()
	got, err := service.KeyCredits(context.Background(), "k1")
	if err != nil {
		t.Fatal(err)
	}
	if got != 3.75 {
		t.Fatalf("k1 credits = %v, want 3.75 (all-time, including failed rows)", got)
	}
	got, err = service.KeyCredits(context.Background(), "k2")
	if err != nil || got != 4 {
		t.Fatalf("k2 credits = %v, %v", got, err)
	}
	if got, err = service.KeyCredits(context.Background(), "missing"); err != nil || got != 0 {
		t.Fatalf("missing key = %v, %v", got, err)
	}
}
