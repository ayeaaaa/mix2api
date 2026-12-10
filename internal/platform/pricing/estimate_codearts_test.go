package pricing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeCodeArtsEstimateSettings(t *testing.T, accounts string, enabled bool) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"codearts_pricing_estimate": enabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accounts, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func codeArtsEstimateSnapshot(t *testing.T) (*Snapshot, string) {
	t.Helper()
	accounts, usage := tempDirs(t)
	writeCodeArtsEstimateSettings(t, accounts, false)
	flat := Rates{InputCacheHit: 1, InputCacheMiss: 2, Output: 3}
	policies := []map[string]any{
		{"id": "p-flash", "model": "deepseek-v4.1-flash", "currency": "USD",
			"unit": 1_000_000, "usd_cny": 1, "flat": flat, "first_seen": 1},
		{"id": "p-kimi", "model": "kimi-k3", "currency": "USD",
			"unit": 1_000_000, "usd_cny": 1, "flat": flat, "first_seen": 1},
	}
	if err := appendJSONL(filepath.Join(usage, policiesName), policies); err != nil {
		t.Fatal(err)
	}
	if err := appendJSONL(filepath.Join(usage, timelineName), []map[string]any{
		{"at": 1, "policies": map[string]string{
			"deepseek-v4.1-flash": "p-flash",
			"kimi-k3":             "p-kimi",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := &Snapshot{
		Meta:        Meta{USDCNY: 1},
		Models:      map[string]Entry{},
		accountsDir: accounts, usageDir: usage,
	}
	return snapshot, accounts
}

func TestCodeArtsPricingEstimate(t *testing.T) {
	snapshot, accounts := codeArtsEstimateSnapshot(t)
	suffixed := map[string]any{
		"model": "deepseek-v4.1-flash-1017", "cost_policy": "codearts:unpriced",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	}

	// Default off: the CodeArts row stays unpriced, byte-for-byte.
	off := snapshot.CostForRow(suffixed)
	if off.Known || off.CNY != 0 || off.Source != "codearts:unpriced" {
		t.Fatalf("estimate off changed the unpriced row: %+v", off)
	}

	writeCodeArtsEstimateSettings(t, accounts, true)
	on := snapshot.CostForRow(suffixed)
	if !on.Known || on.CNY <= 0 || on.Policy != "p-flash" {
		t.Fatalf("estimate on did not price the suffixed id: %+v", on)
	}
	if on.Source != "p-flash" || on.ORID != "" {
		t.Fatalf("estimate on source = %+v", on)
	}
	want := (1000*2.0 + 500*3.0) / 1_000_000
	if diff := on.CNY - want; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("estimate cny = %v, want %v", on.CNY, want)
	}

	// A plain id resolves through the same timeline without a suffix strip.
	plain := map[string]any{
		"model": "kimi-k3", "cost_policy": "codearts:unpriced",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	}
	if cost := snapshot.CostForRow(plain); !cost.Known || cost.Policy != "p-kimi" {
		t.Fatalf("estimate did not price plain id: %+v", cost)
	}

	// Unknown models are never guessed even with the switch on.
	unknown := map[string]any{
		"model": "totally-unknown-model-xyz", "cost_policy": "codearts:unpriced",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	}
	if cost := snapshot.CostForRow(unknown); cost.Known || cost.CNY != 0 || cost.Source != "codearts:unpriced" {
		t.Fatalf("estimate guessed an unknown model: %+v", cost)
	}

	// The batch pricer sees the same switch.
	pricer := snapshot.NewRowPricer()
	if cost := pricer.CostForRow(suffixed); !cost.Known || cost.CNY != on.CNY {
		t.Fatalf("RowPricer estimate mismatch: %+v", cost)
	}

	// Switching back off restores the exact old behavior.
	writeCodeArtsEstimateSettings(t, accounts, false)
	offAgain := snapshot.CostForRow(suffixed)
	if offAgain.Known || offAgain.Source != "codearts:unpriced" {
		t.Fatalf("estimate off again did not restore unpriced: %+v", offAgain)
	}
}

func TestCodeArtsPricingEstimateDoesNotTouchWorkBuddyRows(t *testing.T) {
	snapshot, accounts := codeArtsEstimateSnapshot(t)
	writeCodeArtsEstimateSettings(t, accounts, true)
	snapshot.Models["deepseek-v4.1-flash"] = Entry{
		Currency: "USD", Unit: 1_000_000,
		Flat: Rates{InputCacheMiss: 2, Output: 3},
	}
	cost := snapshot.CostForRow(map[string]any{
		"model": "deepseek-v4.1-flash", "realm": "cn", "cost_policy": "wb",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	})
	if !cost.Known || cost.CNY <= 0 {
		t.Fatalf("workbuddy row price changed: %+v", cost)
	}
}

func TestCodeArtsPricingEstimateFingerprint(t *testing.T) {
	snapshot, accounts := codeArtsEstimateSnapshot(t)
	off := snapshot.Fingerprint()
	writeCodeArtsEstimateSettings(t, accounts, true)
	on := snapshot.Fingerprint()
	if off == on {
		t.Fatalf("estimate switch did not change the pricing fingerprint: %q", off)
	}
}
