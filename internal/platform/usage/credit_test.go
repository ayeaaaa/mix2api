package usage

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestApplyCreditToAccountEligibility(t *testing.T) {
	valid := func() RecordInput {
		return RecordInput{
			Model: "m", Realm: "intl", Account: "u1", Kind: "chat",
			Outcome: "completed", Usage: map[string]any{"credit": 1.25},
		}
	}

	cases := []struct {
		name    string
		mutate  func(*RecordInput)
		enabled bool
		want    bool
	}{
		{"valid chat", func(*RecordInput) {}, true, true},
		{"disabled", func(*RecordInput) {}, false, false},
		{"error row", func(in *RecordInput) { in.Error = true }, true, false},
		{"status failure", func(in *RecordInput) { in.Status = 429 }, true, false},
		{"failed outcome", func(in *RecordInput) { in.Outcome = "failed" }, true, false},
		{"cancelled outcome", func(in *RecordInput) { in.Outcome = "cancelled" }, true, false},
		{"media image", func(in *RecordInput) { in.Kind = "image" }, true, false},
		{"media video", func(in *RecordInput) { in.Kind = "video" }, true, false},
		{"zero credit", func(in *RecordInput) { in.Usage["credit"] = 0.0 }, true, false},
		{"negative credit", func(in *RecordInput) { in.Usage["credit"] = -1.0 }, true, false},
		{"nan credit", func(in *RecordInput) { in.Usage["credit"] = math.NaN() }, true, false},
		{"inf credit", func(in *RecordInput) { in.Usage["credit"] = math.Inf(1) }, true, false},
		{"over cap", func(in *RecordInput) { in.Usage["credit"] = 5000.01 }, true, false},
		{"at cap", func(in *RecordInput) { in.Usage["credit"] = 5000.0 }, true, true},
		{"missing credit", func(in *RecordInput) { delete(in.Usage, "credit") }, true, false},
		{"non numeric credit", func(in *RecordInput) { in.Usage["credit"] = "not-a-number" }, true, false},
		{"nil usage", func(in *RecordInput) { in.Usage = nil }, true, false},
		{"already applied", func(in *RecordInput) { in.CreditApplied = true }, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := valid()
			tc.mutate(&in)
			calls := 0
			got := ApplyCreditToAccount(&in, func(amount float64) bool {
				calls++
				return true
			}, tc.enabled)
			if got != tc.want {
				t.Fatalf("ApplyCreditToAccount = %v, want %v", got, tc.want)
			}
			if tc.want {
				if calls != 1 || !in.CreditApplied || in.CreditSource != "upstream_response" {
					t.Fatalf("applied state = calls:%d applied:%v source:%q", calls, in.CreditApplied, in.CreditSource)
				}
			} else if calls != 0 {
				t.Fatalf("unexpected consume calls = %d", calls)
			} else if tc.name != "already applied" && (in.CreditApplied || in.CreditSource != "") {
				t.Fatalf("unexpected mutation = applied:%v source:%q", in.CreditApplied, in.CreditSource)
			}
		})
	}
}

func TestApplyCreditToAccountIdempotentAndSafe(t *testing.T) {
	in := RecordInput{
		Kind: "chat", Outcome: "completed", CreditSource: "custom",
		Usage: map[string]any{"credit": 2.5},
	}
	calls := 0
	if !ApplyCreditToAccount(&in, func(amount float64) bool {
		calls++
		if amount != 2.5 {
			t.Fatalf("amount = %v, want 2.5", amount)
		}
		return true
	}, true) {
		t.Fatal("first apply failed")
	}
	if in.CreditSource != "custom" {
		t.Fatalf("source overwritten = %q", in.CreditSource)
	}
	if ApplyCreditToAccount(&in, func(float64) bool {
		calls++
		return true
	}, true) {
		t.Fatal("second apply on same RecordInput succeeded")
	}
	if calls != 1 {
		t.Fatalf("consume calls = %d, want 1", calls)
	}

	// A consumer that returns false leaves the row unmarked.
	rejected := RecordInput{Kind: "chat", Outcome: "completed", Usage: map[string]any{"credit": 1.0}}
	if ApplyCreditToAccount(&rejected, func(float64) bool { return false }, true) {
		t.Fatal("rejected consume was marked applied")
	}
	if rejected.CreditApplied || rejected.CreditSource != "" {
		t.Fatalf("rejected row mutated = %+v", rejected)
	}

	// A panicking consumer never escapes into the request path.
	panicking := RecordInput{Kind: "chat", Outcome: "completed", Usage: map[string]any{"credit": 1.0}}
	if ApplyCreditToAccount(&panicking, func(float64) bool { panic("boom") }, true) {
		t.Fatal("panicking consume was marked applied")
	}
	if panicking.CreditApplied || panicking.CreditSource != "" {
		t.Fatalf("panicking row mutated = %+v", panicking)
	}
}

func TestRecorderCreditAppliedFields(t *testing.T) {
	env := newTestEnv(t, nil)
	recorder := &Recorder{Store: env.Store}
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.Local)

	if err := recorder.Record(context.Background(), RecordInput{
		At: at, Model: "m", Realm: "intl", Account: "a", Outcome: "completed",
		Usage:         map[string]any{"credit": 1.25},
		CreditApplied: true,
	}); err != nil {
		t.Fatal(err)
	}
	row := readLastRow(t, env.Store)
	if row["credit_applied"] != true || row["credit_source"] != "upstream_response" {
		t.Fatalf("applied row = %+v", row)
	}

	if err := recorder.Record(context.Background(), RecordInput{
		At: at, Model: "m", Realm: "intl", Account: "a", Outcome: "completed",
		Usage:         map[string]any{"credit": 1.25},
		CreditApplied: true, CreditSource: "custom_source",
	}); err != nil {
		t.Fatal(err)
	}
	row = readLastRow(t, env.Store)
	if row["credit_applied"] != true || row["credit_source"] != "custom_source" {
		t.Fatalf("custom-source row = %+v", row)
	}

	if err := recorder.Record(context.Background(), RecordInput{
		At: at, Model: "m", Realm: "intl", Account: "a", Outcome: "completed",
		Usage: map[string]any{"credit": 1.25}, CreditSource: "ignored_without_applied",
	}); err != nil {
		t.Fatal(err)
	}
	row = readLastRow(t, env.Store)
	if _, ok := row["credit_applied"]; ok {
		t.Fatalf("unapplied row has credit_applied = %+v", row)
	}
	if _, ok := row["credit_source"]; ok {
		t.Fatalf("unapplied row has credit_source = %+v", row)
	}
}
