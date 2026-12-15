package settings

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestUsageRetentionSettingsDefaultsSaveAndValidation(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{
		"future_group": map[string]any{"keep": true},
		"usage": map[string]any{
			"hour_keep_hours":  24,
			"day_keep_days":    14,
			"future_usage_key": "keep",
		},
	}); err != nil {
		t.Fatal(err)
	}
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})

	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	usageView, _ := view["usage"].(map[string]any)
	if usageView["hour_keep_hours"] != 24 || usageView["day_keep_days"] != 14 {
		t.Fatalf("existing usage view = %#v", usageView)
	}
	if usageView["recent_max_rows"] != 1000 || usageView["retention_days"] != 0 || usageView["retention_max_rows"] != 0 {
		t.Fatalf("usage retention defaults = %#v", usageView)
	}
	if usageView["future_usage_key"] != "keep" {
		t.Fatalf("unknown usage key lost = %#v", usageView)
	}
	if service.UsageRecentMaxRows() != 1000 {
		t.Fatalf("UsageRecentMaxRows default = %d", service.UsageRecentMaxRows())
	}
	if retention := service.UsageRetention(); retention.Days != 0 || retention.MaxRows != 0 {
		t.Fatalf("UsageRetention default = %+v", retention)
	}

	reply, err := service.Save(context.Background(), map[string]any{
		"usage": map[string]any{
			"recent_max_rows":    2500,
			"retention_days":     30,
			"retention_max_rows": 5000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	replyUsage, _ := reply["usage"].(map[string]any)
	if replyUsage["recent_max_rows"] != 2500 || replyUsage["retention_days"] != 30 || replyUsage["retention_max_rows"] != 5000 {
		t.Fatalf("saved usage reply = %#v", replyUsage)
	}
	if replyUsage["hour_keep_hours"] != 24 || replyUsage["day_keep_days"] != 14 || replyUsage["future_usage_key"] != "keep" {
		t.Fatalf("save reply lost usage keys = %#v", replyUsage)
	}
	if service.UsageRecentMaxRows() != 2500 {
		t.Fatalf("UsageRecentMaxRows = %d", service.UsageRecentMaxRows())
	}
	if retention := service.UsageRetention(); retention.Days != 30 || retention.MaxRows != 5000 {
		t.Fatalf("UsageRetention = %+v", retention)
	}

	// Boundary values are accepted.
	if _, err := service.Save(context.Background(), map[string]any{
		"usage": map[string]any{
			"recent_max_rows":    100000,
			"retention_days":     3650,
			"retention_max_rows": 2000000,
		},
	}); err != nil {
		t.Fatalf("max boundary save: %v", err)
	}
	if _, err := service.Save(context.Background(), map[string]any{
		"usage": map[string]any{
			"recent_max_rows":    0,
			"retention_days":     0,
			"retention_max_rows": 0,
		},
	}); err != nil {
		t.Fatalf("zero boundary save: %v", err)
	}

	// Partial saves preserve existing usage keys.
	if _, err := service.Save(context.Background(), map[string]any{
		"usage": map[string]any{"retention_days": 7},
	}); err != nil {
		t.Fatal(err)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	usageView, _ = view["usage"].(map[string]any)
	if usageView["hour_keep_hours"] != 24 || usageView["day_keep_days"] != 14 || usageView["future_usage_key"] != "keep" || usageView["retention_days"] != 7 {
		t.Fatalf("partial save lost usage keys = %#v", usageView)
	}
	data, _ := store.Load()
	future, _ := data["future_group"].(map[string]any)
	if future["keep"] != true {
		t.Fatalf("unknown top-level key lost: %#v", data)
	}

	for _, tc := range []struct {
		name  string
		patch map[string]any
	}{
		{"recent negative", map[string]any{"usage": map[string]any{"recent_max_rows": -1}}},
		{"recent over cap", map[string]any{"usage": map[string]any{"recent_max_rows": 100001}}},
		{"recent fraction", map[string]any{"usage": map[string]any{"recent_max_rows": 1.5}}},
		{"recent bool", map[string]any{"usage": map[string]any{"recent_max_rows": true}}},
		{"recent text", map[string]any{"usage": map[string]any{"recent_max_rows": "abc"}}},
		{"days negative", map[string]any{"usage": map[string]any{"retention_days": -1}}},
		{"days over cap", map[string]any{"usage": map[string]any{"retention_days": 3651}}},
		{"days fraction", map[string]any{"usage": map[string]any{"retention_days": 1.5}}},
		{"days bool", map[string]any{"usage": map[string]any{"retention_days": false}}},
		{"rows negative", map[string]any{"usage": map[string]any{"retention_max_rows": -1}}},
		{"rows over cap", map[string]any{"usage": map[string]any{"retention_max_rows": 2000001}}},
		{"rows fraction", map[string]any{"usage": map[string]any{"retention_max_rows": 1.5}}},
		{"rows text", map[string]any{"usage": map[string]any{"retention_max_rows": "abc"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.Save(context.Background(), tc.patch); err == nil {
				t.Fatalf("Save(%#v) accepted invalid usage retention", tc.patch)
			} else if !strings.Contains(err.Error(), "recent_max_rows") &&
				!strings.Contains(err.Error(), "retention_days") &&
				!strings.Contains(err.Error(), "retention_max_rows") {
				t.Fatalf("error %q does not name the invalid key", err)
			}
		})
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	usageView, _ = view["usage"].(map[string]any)
	if usageView["recent_max_rows"] != 0 || usageView["retention_days"] != 7 || usageView["retention_max_rows"] != 0 {
		t.Fatalf("invalid patch changed stored usage settings = %#v", usageView)
	}
}

func TestUsageRetentionDefaultsWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})
	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	usageView, _ := view["usage"].(map[string]any)
	if usageView["recent_max_rows"] != 1000 || usageView["retention_days"] != 0 || usageView["retention_max_rows"] != 0 {
		t.Fatalf("absent usage defaults = %#v", usageView)
	}
}
