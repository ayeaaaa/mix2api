package usage

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func aliasTestRows(now float64) []map[string]any {
	return []map[string]any{
		row(now, "deepseek-v4.1-flash-1017", "codearts", "acct-a", 100, 10, nil),
		row(now-1, "deepseek-v4.1-flash", "cn", "acct-b", 200, 20, nil),
		row(now-2, "GLM-5.2", "codearts", "acct-c", 30, 3, nil),
		row(now-3, "glm-5.2", "cn", "acct-d", 40, 4, nil),
	}
}

func analyticsModelRequests(t *testing.T, payload map[string]any) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, item := range payload["models"].([]map[string]any) {
		out[item["model"].(string)] = item["all_time"].(AnalyticsStat).Requests
	}
	return out
}

func TestStatsAliasAggregation(t *testing.T) {
	now := float64(time.Now().Unix())
	env := newTestEnv(t, aliasTestRows(now))
	service := env.service()
	service.StatsModelAliases = map[string]string{
		"deepseek-v4.1-flash-1017": "deepseek-v4.1-flash",
		"glm-5.2":                  "glm-5.2",
	}

	analytics, err := service.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requests := analyticsModelRequests(t, analytics)
	if requests["deepseek-v4.1-flash"] != 2 {
		t.Fatalf("aliased model requests = %+v", requests)
	}
	if _, ok := requests["deepseek-v4.1-flash-1017"]; ok {
		t.Fatalf("alias id leaked into analytics: %+v", requests)
	}
	if requests["glm-5.2"] != 2 {
		t.Fatalf("case-folded alias requests = %+v", requests)
	}
	if _, ok := requests["GLM-5.2"]; ok {
		t.Fatalf("case variant leaked into analytics: %+v", requests)
	}

	snapshot, err := service.Snapshot(context.Background(), SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byModel := snapshot["by_model"].(map[string]ModelBucket)
	if byModel["deepseek-v4.1-flash"].Requests != 2 {
		t.Fatalf("snapshot alias fold = %+v", byModel)
	}
	if _, ok := byModel["deepseek-v4.1-flash-1017"]; ok {
		t.Fatalf("snapshot kept alias id: %+v", byModel)
	}
	if byModel["glm-5.2"].Requests != 2 {
		t.Fatalf("snapshot case alias fold = %+v", byModel)
	}

	perf, err := service.Perf(context.Background(), PerfOptions{Sample: 100})
	if err != nil {
		t.Fatal(err)
	}
	perfByModel := mustMap(t, perf["by_model"])
	if mustNumber(t, mustMap(t, perfByModel["deepseek-v4.1-flash"])["requests"]) != 2 {
		t.Fatalf("perf alias fold = %+v", perfByModel)
	}
	if _, ok := perfByModel["deepseek-v4.1-flash-1017"]; ok {
		t.Fatalf("perf kept alias id: %+v", perfByModel)
	}
	if mustNumber(t, mustMap(t, perfByModel["glm-5.2"])["requests"]) != 2 {
		t.Fatalf("perf case alias fold = %+v", perfByModel)
	}
}

func TestStatsAliasRecentKeepsOriginalModel(t *testing.T) {
	now := float64(time.Now().Unix())
	env := newTestEnv(t, aliasTestRows(now))
	service := env.service()
	service.StatsModelAliases = map[string]string{
		"deepseek-v4.1-flash-1017": "deepseek-v4.1-flash",
	}
	page, err := service.Recent(context.Background(), RecentOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range page.Rows {
		seen[item["model"].(string)] = true
	}
	if !seen["deepseek-v4.1-flash-1017"] {
		t.Fatalf("recent rows lost the original model id: %+v", seen)
	}
}

func TestStatsAliasDefaultEmptyKeepsIdsSeparate(t *testing.T) {
	now := float64(time.Now().Unix())
	env := newTestEnv(t, aliasTestRows(now))
	analytics, err := env.service().Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requests := analyticsModelRequests(t, analytics)
	for _, model := range []string{"deepseek-v4.1-flash-1017", "deepseek-v4.1-flash", "GLM-5.2", "glm-5.2"} {
		if requests[model] != 1 {
			t.Fatalf("default empty alias table changed grouping: %+v", requests)
		}
	}
}

func TestStatsAliasNormalizeEdges(t *testing.T) {
	got := NormalizeStatsModelAliases(map[string]string{
		" A ":  "B",
		"x":    "",
		"same": "same",
	})
	want := map[string]string{"a": "B", "same": "same"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalize = %+v, want %+v", got, want)
	}
	if got := NormalizeStatsModelAliasesAny("not-a-map"); len(got) != 0 {
		t.Fatalf("non-map normalize = %+v", got)
	}
}

func TestStatsAliasByAccountModels(t *testing.T) {
	now := float64(time.Now().Unix())
	env := newTestEnv(t, []map[string]any{
		row(now, "deepseek-v4.1-flash-1017", "codearts", "a", 10, 1, nil),
		row(now, "deepseek-v4.1-flash", "cn", "a", 20, 2, nil),
	})
	t.Setenv("WB_USAGE_CACHE", "1")
	table := map[string]string{}
	service := env.service()
	service.StatsModelAliasesFunc = func() map[string]string { return table }

	payload, err := service.ByAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	models := payload["accounts"].([]map[string]any)[0]["models"].([][]any)
	if len(models) != 2 {
		t.Fatalf("raw by-account models = %+v", models)
	}
	entries := env.Cache.Entries("by_account")
	if len(entries) == 0 || entries[0]["stats_fp"] == "" {
		t.Fatalf("by-account checkpoint missing stats_fp: %#v", entries)
	}

	table["deepseek-v4.1-flash-1017"] = "deepseek-v4.1-flash"
	payload, err = service.ByAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	models = payload["accounts"].([]map[string]any)[0]["models"].([][]any)
	if len(models) != 1 || models[0][0] != "deepseek-v4.1-flash" || mustNumber(t, models[0][1]) != 2 {
		t.Fatalf("aliased by-account models = %+v", models)
	}
}

func TestStatsAliasChangeInvalidatesCachedAggregates(t *testing.T) {
	now := float64(time.Now().Unix())
	env := newTestEnv(t, aliasTestRows(now))
	// newTestEnv disables the cache; re-enable it after the fixture so the
	// persistent checkpoint/adoption path is exercised, not just the
	// in-memory result-cache key.
	t.Setenv("WB_USAGE_CACHE", "1")
	table := map[string]string{}
	service := env.service()
	service.StatsModelAliasesFunc = func() map[string]string { return table }

	before, err := service.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if requests := analyticsModelRequests(t, before); requests["deepseek-v4.1-flash-1017"] != 1 {
		t.Fatalf("pre-alias analytics = %+v", requests)
	}
	entries := env.Cache.Entries("analytics")
	if len(entries) == 0 {
		t.Fatal("cache-enabled analytics did not write a checkpoint")
	}
	if entries[0]["stats_fp"] == "" {
		t.Fatalf("checkpoint missing stats_fp: %#v", entries[0])
	}

	table["deepseek-v4.1-flash-1017"] = "deepseek-v4.1-flash"
	after, err := service.Analytics(context.Background(), AnalyticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requests := analyticsModelRequests(t, after)
	if requests["deepseek-v4.1-flash"] != 2 {
		t.Fatalf("alias change reused the old checkpoint: %+v", requests)
	}
	if _, ok := requests["deepseek-v4.1-flash-1017"]; ok {
		t.Fatalf("alias change kept the old model row: %+v", requests)
	}
}
