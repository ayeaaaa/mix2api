package pricing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeRaccoonEstimateSettings(t *testing.T, accounts string, enabled bool) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"raccoon_pricing_estimate": enabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accounts, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func raccoonEstimateSnapshot(t *testing.T) (*Snapshot, string) {
	t.Helper()
	accounts, usage := tempDirs(t)
	writeRaccoonEstimateSettings(t, accounts, false)
	flat := Rates{InputCacheHit: 1, InputCacheMiss: 2, Output: 3}
	policies := []map[string]any{
		{"id": "p-kimi", "model": "kimi-k3", "currency": "USD",
			"unit": 1_000_000, "usd_cny": 1, "flat": flat, "first_seen": 1},
	}
	if err := appendJSONL(filepath.Join(usage, policiesName), policies); err != nil {
		t.Fatal(err)
	}
	if err := appendJSONL(filepath.Join(usage, timelineName), []map[string]any{
		{"at": 1, "policies": map[string]string{"kimi-k3": "p-kimi"}},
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

func TestRaccoonPricingEstimate(t *testing.T) {
	snapshot, accounts := raccoonEstimateSnapshot(t)
	row := map[string]any{
		"model": "sn-kimi-k3", "cost_policy": "raccoon:unpriced",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	}

	// Default off: the Raccoon row stays unpriced byte-for-byte.
	off := snapshot.CostForRow(row)
	if off.Known || off.CNY != 0 || off.Source != "raccoon:unpriced" {
		t.Fatalf("estimate off changed the unpriced row: %+v", off)
	}

	writeRaccoonEstimateSettings(t, accounts, true)
	on := snapshot.CostForRow(row)
	if !on.Known || on.CNY <= 0 || on.Policy != "p-kimi" {
		t.Fatalf("estimate on did not price the Raccoon id: %+v", on)
	}
	want := (1000*2.0 + 500*3.0) / 1_000_000
	if diff := on.CNY - want; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("estimate cny = %v, want %v", on.CNY, want)
	}

	// Unknown models are never guessed even with the switch on.
	unknown := map[string]any{
		"model": "sn-totally-unknown", "cost_policy": "raccoon:unpriced",
		"at": 100, "prompt_tokens": 1000, "completion_tokens": 500,
	}
	if cost := snapshot.CostForRow(unknown); cost.Known || cost.Source != "raccoon:unpriced" {
		t.Fatalf("estimate guessed an unknown model: %+v", cost)
	}

	// The batch pricer sees the same switch.
	pricer := snapshot.NewRowPricer()
	if cost := pricer.CostForRow(row); !cost.Known || cost.CNY != on.CNY {
		t.Fatalf("RowPricer estimate mismatch: %+v", cost)
	}

	// The CodeArts switch is independent and does not price Raccoon rows.
	writeRaccoonEstimateSettings(t, accounts, false)
	offAgain := snapshot.CostForRow(row)
	if offAgain.Known || offAgain.Source != "raccoon:unpriced" {
		t.Fatalf("estimate off again did not restore unpriced: %+v", offAgain)
	}
}

func TestRaccoonPricingEstimateFingerprint(t *testing.T) {
	snapshot, accounts := raccoonEstimateSnapshot(t)
	off := snapshot.Fingerprint()
	writeRaccoonEstimateSettings(t, accounts, true)
	on := snapshot.Fingerprint()
	if off == on {
		t.Fatalf("raccoon estimate switch did not change the pricing fingerprint: %q", off)
	}
}
