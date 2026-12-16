package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
)

func usageRetentionTestService(t *testing.T, rows []map[string]any, now time.Time) *usage.Service {
	t.Helper()
	dir := t.TempDir()
	usageDir := filepath.Join(dir, "usage")
	if err := os.MkdirAll(usageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := usage.Paths{
		Dir:           usageDir,
		Log:           filepath.Join(usageDir, "usage.jsonl"),
		LimitEvents:   filepath.Join(usageDir, "limit-events.jsonl"),
		EstimateDaily: filepath.Join(usageDir, "estimate-daily.json"),
		RecentIndex:   filepath.Join(usageDir, "usage-recent-index.json"),
	}
	store := usage.New(paths)
	for _, row := range rows {
		if err := store.Append(row); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WB_PRICING_FILE", filepath.Join(dir, "missing-pricing.json"))
	t.Setenv("WB_USAGE_CACHE", "0")
	service := usage.NewService(store, nil, usage.NewCache(usageDir))
	service.Now = func() time.Time { return now }
	service.StartedAt = now.Add(-time.Hour)
	return service
}

func performMethod(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeUsageBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	decoder := json.NewDecoder(strings.NewReader(recorder.Body.String()))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode body: %v (%s)", err, recorder.Body.String())
	}
	return body
}

func TestUsageRetentionAndPruneRoutes(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	oldAt := now.Add(-72 * time.Hour).Unix()
	rows := []map[string]any{
		{"id": "old-1", "at": oldAt, "model": "m", "realm": "intl", "account": "a", "key": "k1", "outcome": "completed", "prompt_tokens": 10, "completion_tokens": 1, "total_tokens": 11},
		{"id": "old-2", "at": oldAt + 60, "model": "m", "realm": "intl", "account": "a", "key": "k1", "outcome": "completed", "prompt_tokens": 20, "completion_tokens": 2, "total_tokens": 22},
		{"id": "new-1", "at": now.Unix(), "model": "m", "realm": "intl", "account": "a", "key": "k1", "outcome": "completed", "prompt_tokens": 30, "completion_tokens": 3, "total_tokens": 33},
	}
	service := usageRetentionTestService(t, rows, now)
	retention := usage.RetentionSettings{Days: 1, MaxRows: 0}
	recentMax := 2
	service.RecentMaxRowsFunc = func() int { return recentMax }
	service.RetentionSettingsFunc = func() usage.RetentionSettings { return retention }

	mux := http.NewServeMux()
	NewUsageHandlers(service, nil).Register(mux)

	// GET /usage/retention returns settings and safe last-prune defaults.
	rec := performMethod(t, mux, http.MethodGet, "/usage/retention")
	if rec.Code != http.StatusOK {
		t.Fatalf("retention status = %d body=%s", rec.Code, rec.Body)
	}
	body := decodeUsageBody(t, rec)
	if body["recent_max_rows"].(json.Number).String() != "2" ||
		body["retention_days"].(json.Number).String() != "1" ||
		body["retention_max_rows"].(json.Number).String() != "0" {
		t.Fatalf("retention status body = %#v", body)
	}
	if _, ok := body["last_prune"]; !ok {
		t.Fatalf("retention status missing last_prune: %#v", body)
	}

	// GET /usage/recent applies the configured cap and exposes it.
	rec = performMethod(t, mux, http.MethodGet, "/usage/recent?limit=10&page=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("recent = %d body=%s", rec.Code, rec.Body)
	}
	recent := decodeUsageBody(t, rec)
	if recent["limit"].(json.Number).String() != "2" || recent["recent_max_rows"].(json.Number).String() != "2" {
		t.Fatalf("recent metadata = %#v", recent)
	}
	if got := len(recent["rows"].([]any)); got != 2 {
		t.Fatalf("recent rows = %d, want 2", got)
	}

	// POST /usage/prune executes retention and records last status.
	rec = performMethod(t, mux, http.MethodPost, "/usage/prune")
	if rec.Code != http.StatusOK {
		t.Fatalf("prune = %d body=%s", rec.Code, rec.Body)
	}
	pruned := decodeUsageBody(t, rec)
	if pruned["skipped"] != false || pruned["pruned"].(json.Number).String() != "2" ||
		pruned["kept"].(json.Number).String() != "1" {
		t.Fatalf("prune body = %#v", pruned)
	}
	if _, err := os.Stat(usage.PrunedLogPath(service.Store.Paths.Log)); err != nil {
		t.Fatalf("prune archive missing: %v", err)
	}
	rec = performMethod(t, mux, http.MethodGet, "/usage/retention")
	body = decodeUsageBody(t, rec)
	last, _ := body["last_prune"].(map[string]any)
	if last == nil || last["pruned"].(json.Number).String() != "2" {
		t.Fatalf("retention status after prune = %#v", body)
	}

	// POST with default disabled settings is a no-op returning skipped.
	retention = usage.RetentionSettings{}
	rec = performMethod(t, mux, http.MethodPost, "/usage/prune")
	if rec.Code != http.StatusOK {
		t.Fatalf("noop prune = %d body=%s", rec.Code, rec.Body)
	}
	noop := decodeUsageBody(t, rec)
	if noop["skipped"] != true || noop["pruned"].(json.Number).String() != "0" {
		t.Fatalf("noop prune body = %#v", noop)
	}

	// Methods are enforced.
	if rec := performMethod(t, mux, http.MethodGet, "/usage/prune"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /usage/prune = %d", rec.Code)
	}
	if rec := performMethod(t, mux, http.MethodPost, "/usage/retention"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /usage/retention = %d", rec.Code)
	}
}

func TestUsageSettingsDriveRetentionAndRecentAPIs(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	service := usageRetentionTestService(t, []map[string]any{
		{"id": "old", "at": now.Add(-72 * time.Hour).Unix(), "model": "m", "realm": "intl", "key": "k1"},
		{"id": "new", "at": now.Unix(), "model": "m", "realm": "intl", "key": "k1"},
	}, now)

	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	settingsService := settings.New(settings.Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})
	server := New(ServerOptions{
		Usage:      service,
		Settings:   settingsService,
		PanelAuth:  passThroughAuth,
		APIKeyAuth: passThroughAuth,
	})

	rec := doRequest(server, http.MethodPost, "/settings/save", `{"usage":{"recent_max_rows":1,"retention_days":1,"retention_max_rows":0}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings save = %d body=%s", rec.Code, rec.Body)
	}
	rec = doRequest(server, http.MethodGet, "/usage/retention", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retention = %d body=%s", rec.Code, rec.Body)
	}
	body := decodeUsageBody(t, rec)
	if body["recent_max_rows"].(json.Number).String() != "1" || body["retention_days"].(json.Number).String() != "1" {
		t.Fatalf("retention settings not wired = %#v", body)
	}
	rec = doRequest(server, http.MethodGet, "/usage/recent?limit=10", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recent = %d body=%s", rec.Code, rec.Body)
	}
	recent := decodeUsageBody(t, rec)
	if recent["limit"].(json.Number).String() != "1" || len(recent["rows"].([]any)) != 1 {
		t.Fatalf("recent cap not wired = %#v", recent)
	}
	rec = doRequest(server, http.MethodPost, "/usage/prune", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("prune = %d body=%s", rec.Code, rec.Body)
	}
	pruned := decodeUsageBody(t, rec)
	if pruned["skipped"] != false || pruned["pruned"].(json.Number).String() != "1" {
		t.Fatalf("prune result = %#v", pruned)
	}
	_ = context.Background()
}
