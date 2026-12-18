package workbuddy

import (
	"math"
	"testing"
)

func TestProviderConsumeAccountCredit(t *testing.T) {
	provider, pool, _ := newCreditsPool(t, realmIntl, map[string]map[string]any{
		"u1": {},
		"u2": {},
	})
	if err := pool.SetCredits("u1", &CreditSnapshot{Remain: 10, Used: 2, Size: 12}); err != nil {
		t.Fatal(err)
	}
	account := pool.Get("u1")
	if account == nil {
		t.Fatal("account u1 missing")
	}

	if !provider.ConsumeAccountCredit("u1", 1.25) {
		t.Fatal("ConsumeAccountCredit returned false for a known balance")
	}
	if account.Credits == nil || account.Credits.Remain != 8.75 || account.Credits.Used != 3.25 {
		t.Fatalf("credits after consume = %+v", account.Credits)
	}

	// Unknown account and unknown balance both report false so callers do not
	// mark the usage row credit_applied.
	if provider.ConsumeAccountCredit("missing", 1) {
		t.Fatal("unknown account reported applied")
	}
	if provider.ConsumeAccountCredit("u2", 1) {
		t.Fatal("account without cached credits reported applied")
	}
	if account.Credits.Remain != 8.75 {
		t.Fatalf("failed consumes changed remain = %v", account.Credits.Remain)
	}

	// Invalid amounts and clamping never produce negative/non-finite values.
	for _, amount := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if provider.ConsumeAccountCredit("u1", amount) {
			t.Fatalf("invalid amount %v reported applied", amount)
		}
	}
	if !provider.ConsumeAccountCredit("u1", 100) {
		t.Fatal("large consume should apply and clamp")
	}
	if account.Credits.Remain != 0 || account.Credits.Used != 103.25 {
		t.Fatalf("clamped credits = %+v", account.Credits)
	}
}
