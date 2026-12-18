package usage

import (
	"math"
	"strings"
)

const maxRealtimeCredit = 5000.0

// ApplyCreditToAccount applies one completed chat row's upstream-reported
// credit to the cached account balance through consume. It is the single Go
// hook for realtime deduction: switchable, idempotent, bounded, and never
// raises into the request path. It returns true only when consume reported
// success and the RecordInput was marked credit_applied.
func ApplyCreditToAccount(in *RecordInput, consume func(float64) bool, enabled bool) bool {
	if in == nil || in.CreditApplied || !enabled || consume == nil {
		return false
	}
	if in.Error || in.Status >= 400 {
		return false
	}
	outcome := strings.TrimSpace(in.Outcome)
	if outcome != "" && outcome != "completed" {
		return false
	}
	kind := strings.TrimSpace(in.Kind)
	if kind != "" && kind != "chat" {
		return false
	}
	amount, ok := realtimeCreditAmount(in.Usage)
	if !ok {
		return false
	}
	applied := false
	func() {
		defer func() { _ = recover() }()
		applied = consume(amount)
	}()
	if !applied {
		return false
	}
	in.CreditApplied = true
	if strings.TrimSpace(in.CreditSource) == "" {
		in.CreditSource = "upstream_response"
	}
	return true
}

func realtimeCreditAmount(usage map[string]any) (float64, bool) {
	if usage == nil {
		return 0, false
	}
	amount, ok := numericValue(usage["credit"])
	if !ok || math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 || amount > maxRealtimeCredit {
		return 0, false
	}
	return amount, true
}
