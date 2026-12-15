package settings

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestCheckinPacingSettingsDefaultsSaveAndValidation(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{"future_group": map[string]any{"keep": true}}); err != nil {
		t.Fatal(err)
	}
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})

	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["checkin_delay_min"] != 3.0 || view["checkin_delay_max"] != 8.0 || view["checkin_jitter_minutes"] != 0 {
		t.Fatalf("default pacing = min:%#v max:%#v jitter:%#v",
			view["checkin_delay_min"], view["checkin_delay_max"], view["checkin_jitter_minutes"])
	}

	reply, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_min":      1.234,
		"checkin_delay_max":      9.876,
		"checkin_jitter_minutes": 12,
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply["checkin_delay_min"] != 1.23 || reply["checkin_delay_max"] != 9.88 || reply["checkin_jitter_minutes"] != 12 {
		t.Fatalf("saved pacing = %#v", reply)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["checkin_delay_min"] != 1.23 || view["checkin_delay_max"] != 9.88 || view["checkin_jitter_minutes"] != 12 {
		t.Fatalf("reloaded pacing = min:%#v max:%#v jitter:%#v",
			view["checkin_delay_min"], view["checkin_delay_max"], view["checkin_jitter_minutes"])
	}
	data, _ := store.Load()
	future, _ := data["future_group"].(map[string]any)
	if future["keep"] != true {
		t.Fatalf("unknown setting lost: %#v", data)
	}

	// Boundary values are accepted.
	if _, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_min":      0.0,
		"checkin_delay_max":      600.0,
		"checkin_jitter_minutes": 59,
	}); err != nil {
		t.Fatalf("boundary save: %v", err)
	}
	if _, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_min":      300.0,
		"checkin_delay_max":      300.0,
		"checkin_jitter_minutes": 0,
	}); err != nil {
		t.Fatalf("max-min boundary save: %v", err)
	}

	// Partial min update validates against the effective stored max and a
	// subsequent max below min is rejected.
	if _, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_min": 10.0,
	}); err != nil {
		t.Fatalf("raise min with matching default max: %v", err)
	}
	if _, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_max": 9.0,
	}); err == nil || !strings.Contains(err.Error(), "checkin_delay_max") {
		t.Fatalf("inverted partial save err = %v, want max>=min error", err)
	}

	// Invalid values are rejected and leave stored values untouched.
	for _, tc := range []struct {
		name  string
		patch map[string]any
	}{
		{"min bool", map[string]any{"checkin_delay_min": true}},
		{"min text", map[string]any{"checkin_delay_min": "abc"}},
		{"min negative", map[string]any{"checkin_delay_min": -1.0}},
		{"min over cap", map[string]any{"checkin_delay_min": 300.01}},
		{"max bool", map[string]any{"checkin_delay_max": false}},
		{"max over cap", map[string]any{"checkin_delay_max": 600.01}},
		{"max below min", map[string]any{"checkin_delay_min": 20.0, "checkin_delay_max": 10.0}},
		{"jitter over", map[string]any{"checkin_jitter_minutes": 60}},
		{"jitter negative", map[string]any{"checkin_jitter_minutes": -1}},
		{"jitter fraction", map[string]any{"checkin_jitter_minutes": 1.5}},
		{"jitter bool", map[string]any{"checkin_jitter_minutes": true}},
		{"jitter text", map[string]any{"checkin_jitter_minutes": "abc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.Save(context.Background(), tc.patch); err == nil {
				t.Fatalf("Save(%#v) accepted invalid pacing", tc.patch)
			}
		})
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["checkin_delay_min"] != 10.0 || view["checkin_delay_max"] != 300.0 || view["checkin_jitter_minutes"] != 0 {
		t.Fatalf("invalid patch changed stored pacing: min:%#v max:%#v jitter:%#v",
			view["checkin_delay_min"], view["checkin_delay_max"], view["checkin_jitter_minutes"])
	}
}

func TestCheckinPacingPartialMinRaisesMissingDefaultMax(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})
	if _, err := service.Save(context.Background(), map[string]any{
		"checkin_delay_min": 10.0,
	}); err != nil {
		t.Fatalf("Save lone min: %v", err)
	}
	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["checkin_delay_min"] != 10.0 || view["checkin_delay_max"] != 10.0 {
		t.Fatalf("view = min:%#v max:%#v, want 10/10", view["checkin_delay_min"], view["checkin_delay_max"])
	}
}

func TestCheckinPacingViewSanitizesStoredValues(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{
		"checkin_delay_min":      "bad",
		"checkin_delay_max":      600.0,
		"checkin_jitter_minutes": 60,
	}); err != nil {
		t.Fatal(err)
	}
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})
	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["checkin_delay_min"] != 3.0 || view["checkin_delay_max"] != 600.0 || view["checkin_jitter_minutes"] != 0 {
		t.Fatalf("sanitized view = min:%#v max:%#v jitter:%#v",
			view["checkin_delay_min"], view["checkin_delay_max"], view["checkin_jitter_minutes"])
	}
}
