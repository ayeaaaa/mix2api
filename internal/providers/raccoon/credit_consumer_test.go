package raccoon

import (
	"errors"
	"math"
	"testing"
	"time"
)

func mustRaccoonNumber(t *testing.T, value any, want float64) {
	t.Helper()
	got, ok := numericValue(value)
	if !ok || got != want {
		t.Fatalf("numeric value = %#v (%v, %v), want %v", value, got, ok, want)
	}
}

func TestAccountConsumeCreditUpdatesBalances(t *testing.T) {
	account := &Account{Credits: &CreditsSnapshot{
		Available: 20,
		Remain:    15,
		Amount:    100,
		Used:      5,
		TodayUsed: 2,
		WeekUsed:  8,
		Total:     120,
	}}
	account.ConsumeCredit(3.5)
	mustRaccoonNumber(t, account.Credits.Remain, 11.5)
	mustRaccoonNumber(t, account.Credits.Available, 16.5)
	mustRaccoonNumber(t, account.Credits.Used, 8.5)
	mustRaccoonNumber(t, account.Credits.TodayUsed, 5.5)
	mustRaccoonNumber(t, account.Credits.WeekUsed, 11.5)
	// Amount and Total are lifetime/top-up figures and stay untouched.
	mustRaccoonNumber(t, account.Credits.Amount, 100)
	mustRaccoonNumber(t, account.Credits.Total, 120)

	// Missing numeric Used initializes from the consumed amount; non-numeric
	// TodayUsed/WeekUsed stay untouched.
	partial := &Account{Credits: &CreditsSnapshot{Remain: 5, TodayUsed: "n/a"}}
	partial.ConsumeCredit(2)
	mustRaccoonNumber(t, partial.Credits.Remain, 3)
	mustRaccoonNumber(t, partial.Credits.Used, 2)
	if partial.Credits.TodayUsed != "n/a" || partial.Credits.WeekUsed != nil {
		t.Fatalf("non-numeric usage fields changed = %+v", partial.Credits)
	}

	// Balances clamp at zero and never become negative or non-finite.
	account.ConsumeCredit(1000)
	mustRaccoonNumber(t, account.Credits.Remain, 0)
	mustRaccoonNumber(t, account.Credits.Available, 0)
	mustRaccoonNumber(t, account.Credits.Used, 1008.5)

	before := *account.Credits
	for _, amount := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		account.ConsumeCredit(amount)
	}
	if account.Credits.Used != before.Used || account.Credits.Remain != before.Remain {
		t.Fatalf("invalid amounts changed credits: %+v -> %+v", before, account.Credits)
	}
	var nilAccount *Account
	nilAccount.ConsumeCredit(1)
	(&Account{}).ConsumeCredit(1)
}

func TestProviderConsumeAccountCreditAndSelection(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	writePoolAuth(t, dir, "u-credit", "", poolExpiry(now), nil)
	pool := mustPool(t, dir, Config{Enabled: true, MaxConcurrent: 1})
	provider := &Provider{pool: pool}

	account := pool.Get("u-credit")
	if account == nil {
		t.Fatal("account missing")
	}
	if provider.ConsumeAccountCredit("u-credit", 1) {
		t.Fatal("unknown credits reported applied")
	}
	if provider.ConsumeAccountCredit("missing", 1) {
		t.Fatal("unknown account reported applied")
	}

	account.Credits = &CreditsSnapshot{Available: 20, Remain: 20, Used: 0}
	account.ReserveCredits = 10
	if account.ReserveBlocked() {
		t.Fatal("reserve blocked before consume")
	}
	if !provider.ConsumeAccountCredit("u-credit", 15) {
		t.Fatal("ConsumeAccountCredit returned false for known balance")
	}
	mustRaccoonNumber(t, account.Credits.Remain, 5)
	mustRaccoonNumber(t, account.Credits.Available, 5)
	mustRaccoonNumber(t, account.Credits.Used, 15)
	if !account.ReserveBlocked() {
		t.Fatal("reserve did not see updated Remain")
	}
	state := account.selectionState(now, "")
	if !state.creditKnown || state.credit != 5 {
		t.Fatalf("selection state credit = %+v", state)
	}
	if _, err := pool.Pick("", "", nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("Pick after consume = %v, want ErrNoAccount", err)
	}
}
