package usage

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestRollupAnalyticsMatchesColdScan(t *testing.T) {
	now := time.Now()
	rows := []map[string]any{
		row(float64(now.Add(-2*time.Hour).Unix()), "m", "intl", "a", 100, 10, map[string]any{"key": "k1", "credit": 1.5, "ttft_ms": 100}),
		row(float64(now.Add(-time.Hour).Unix()), "m", "cn", "b", 200, 20, map[string]any{"key": "k2", "error": true, "status": 429}),
		row(float64(now.Add(-30*time.Minute).Unix()), "m", "intl", "a", 50, 5, map[string]any{"key": ""}),
		row(float64(now.Add(-45*time.Minute).Unix()), "m", "codearts", "c", 40, 4, map[string]any{"requested_model": "codearts/m"}),
	}
	env := newTestEnv(t, rows)
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")

	cold := env.service()
	cold.Cache = nil
	coldPayload, err := cold.Analytics(context.Background(), AnalyticsOptions{Range: "today", Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}

	warm := env.service()
	warm.Cache = nil
	warm.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = warm.Rollup.Close() })
	warmPayload, err := warm.Analytics(context.Background(), AnalyticsOptions{Range: "today", Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}

	left, _ := json.Marshal(coldPayload)
	right, _ := json.Marshal(warmPayload)
	var leftValue, rightValue any
	if err := json.Unmarshal(left, &leftValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(right, &rightValue); err != nil {
		t.Fatal(err)
	}
	if !jsonEqualApprox(leftValue, rightValue) {
		t.Fatalf("rollup payload differs from cold scan\ncold=%s\nwarm=%s", left, right)
	}

	// A second service reading the same database must not need another log
	// fold; the table is already at the current offset.
	again := env.service()
	again.Cache = nil
	again.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = again.Rollup.Close() })
	againPayload, err := again.Analytics(context.Background(), AnalyticsOptions{Range: "today", Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	againJSON, _ := json.Marshal(againPayload)
	var againValue any
	if err := json.Unmarshal(againJSON, &againValue); err != nil {
		t.Fatal(err)
	}
	if !jsonEqualApprox(rightValue, againValue) {
		t.Fatalf("second rollup read differs\nfirst=%s\nagain=%s", right, againJSON)
	}
}

func TestRollupAnalyticsScopedAndIncremental(t *testing.T) {
	now := time.Now()
	env := newTestEnv(t, []map[string]any{
		// All fixtures must be in Today, including runs at 00:xx. Scoping
		// and the append offset are the contracts under test here.
		row(float64(now.Unix()), "m", "intl", "a", 100, 10, map[string]any{"key": "k1"}),
		row(float64(now.Unix()), "m", "cn", "b", 200, 20, map[string]any{"key": "k2"}),
	})
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")
	rollup := NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = rollup.Close() })
	warm := env.service()
	warm.Cache = nil
	warm.Rollup = rollup
	payload, err := warm.Analytics(context.Background(), AnalyticsOptions{Range: "today", Realm: "intl"})
	if err != nil {
		t.Fatal(err)
	}
	summary := mustMap(t, mustMap(t, payload["summary"])["window"])
	if mustNumber(t, summary["requests"]) != 1 || mustNumber(t, summary["total_tokens"]) != 110 {
		t.Fatalf("scoped rollup summary = %+v", summary)
	}

	// Append after the checkpoint; the next read must fold only the new row.
	if err := env.Store.Append(row(float64(now.Unix()), "m", "intl", "a", 30, 3, map[string]any{"key": "k1"})); err != nil {
		t.Fatal(err)
	}
	warm.resultCache = map[string]cachedResult{}
	payload, err = warm.Analytics(context.Background(), AnalyticsOptions{Range: "today", Realm: "intl"})
	if err != nil {
		t.Fatal(err)
	}
	summary = mustMap(t, mustMap(t, payload["summary"])["window"])
	if mustNumber(t, summary["requests"]) != 2 || mustNumber(t, summary["total_tokens"]) != 143 {
		t.Fatalf("incremental rollup summary = %+v", summary)
	}
}

func rollupModelRequests(t *testing.T, payload map[string]any) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, item := range payload["models"].([]map[string]any) {
		out[item["model"].(string)] = item["all_time"].(AnalyticsStat).Requests
	}
	return out
}

func TestRollupAnalyticsAppliesStatsAliases(t *testing.T) {
	now := time.Now()
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Unix()), "deepseek-v4.1-flash-1017", "codearts", "a", 100, 10, map[string]any{"key": "k1"}),
		row(float64(now.Unix()), "deepseek-v4.1-flash", "cn", "b", 200, 20, map[string]any{"key": "k2"}),
	})
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")

	rollup := NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = rollup.Close() })
	warm := env.service()
	warm.Cache = nil
	warm.Rollup = rollup
	warm.StatsModelAliases = map[string]string{"deepseek-v4.1-flash-1017": "deepseek-v4.1-flash"}

	payload, err := warm.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requests := rollupModelRequests(t, payload)
	if requests["deepseek-v4.1-flash"] != 2 {
		t.Fatalf("rollup alias fold = %+v", requests)
	}
	if _, ok := requests["deepseek-v4.1-flash-1017"]; ok {
		t.Fatalf("rollup returned the raw alias id: %+v", requests)
	}
}

func writeEstimateSetting(t *testing.T, accounts string, enabled bool) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"codearts_pricing_estimate": enabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accounts, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func analyticsAllTimeCost(t *testing.T, payload map[string]any) float64 {
	t.Helper()
	return mustNumber(t, mustMap(t, payload["all_time"])["cost_cny"])
}

func writeJSONLines(t *testing.T, path string, rows []map[string]any) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	for _, row := range rows {
		if err := encoder.Encode(row); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRollupAnalyticsRepricesWhenEstimateToggles(t *testing.T) {
	now := time.Now()
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Unix()), "deepseek-v4.1-flash-1017", "codearts", "a", 1000, 500, map[string]any{
			"key": "k1", "cost_policy": "codearts:unpriced",
		}),
	})
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")
	writeEstimateSetting(t, env.Accounts, false)
	writeJSONLines(t, filepath.Join(env.Usage, "pricing-policies.jsonl"), []map[string]any{
		{"id": "p-flash", "model": "deepseek-v4.1-flash", "currency": "USD",
			"unit": 1_000_000, "usd_cny": 7, "first_seen": 1,
			"flat": map[string]any{"input_cache_miss": 2, "output": 3}},
	})
	writeJSONLines(t, filepath.Join(env.Usage, "pricing-timeline.jsonl"), []map[string]any{
		{"at": 1, "policies": map[string]string{"deepseek-v4.1-flash": "p-flash"}},
	})

	rollup := NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = rollup.Close() })
	warm := env.service()
	warm.Cache = nil
	warm.Rollup = rollup

	payload, err := warm.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cost := analyticsAllTimeCost(t, payload); cost != 0 {
		t.Fatalf("estimate off rollup cost = %v", cost)
	}

	// Toggle on: the persistent table was materialized with cost 0 and must be
	// rebuilt, not reused.
	writeEstimateSetting(t, env.Accounts, true)
	payload, err = warm.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cost := analyticsAllTimeCost(t, payload); cost <= 0 {
		t.Fatalf("estimate on did not reprice rollup rows: %v", cost)
	}

	// Toggle back off: the estimated cost must disappear again.
	writeEstimateSetting(t, env.Accounts, false)
	payload, err = warm.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cost := analyticsAllTimeCost(t, payload); cost != 0 {
		t.Fatalf("estimate off did not revert rollup rows: %v", cost)
	}
}

// jsonEqualApprox compares decoded JSON values while allowing for the
// non-associativity of float addition. Cold scans and rollups may sum the same
// costs in different group orders, so exact float equality is not meaningful.
func jsonEqualApprox(left, right any) bool {
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for key, value := range l {
			other, ok := r[key]
			if !ok || !jsonEqualApprox(value, other) {
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for i := range l {
			if !jsonEqualApprox(l[i], r[i]) {
				return false
			}
		}
		return true
	case float64:
		r, ok := right.(float64)
		if !ok {
			return false
		}
		scale := math.Max(1, math.Max(math.Abs(l), math.Abs(r)))
		return math.Abs(l-r) <= 1e-9*scale
	default:
		return reflect.DeepEqual(left, right)
	}
}
