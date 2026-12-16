package settings

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/reasoningrules"
)

func TestModelReasoningEffortsSettings(t *testing.T) {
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
	empty, ok := view["model_reasoning_efforts"].(map[string]any)
	if !ok || len(empty) != 0 {
		t.Fatalf("default model_reasoning_efforts = %#v", view["model_reasoning_efforts"])
	}

	reply, err := service.Save(context.Background(), map[string]any{
		"model_reasoning_efforts": map[string]any{
			" Model ": map[string]any{"effort": " HIGH ", "override": true},
			"other":   map[string]any{"effort": "low"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model": map[string]any{"effort": "high", "override": true},
		"other": map[string]any{"effort": "low", "override": false},
	}
	if got := reply["model_reasoning_efforts"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("saved model_reasoning_efforts = %#v, want %#v", got, want)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["model_reasoning_efforts"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("reloaded model_reasoning_efforts = %#v, want %#v", got, want)
	}

	// Unknown settings keys survive a rule save.
	data, _ := store.Load()
	future, _ := data["future_group"].(map[string]any)
	if future["keep"] != true {
		t.Fatalf("unknown setting lost: %#v", data)
	}

	// Empty effort deletes the rule and keeps the other one.
	reply, err = service.Save(context.Background(), map[string]any{
		"model_reasoning_efforts": map[string]any{
			"MODEL": map[string]any{"effort": ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAfterDelete := map[string]any{
		"other": map[string]any{"effort": "low", "override": false},
	}
	if got := reply["model_reasoning_efforts"]; !reflect.DeepEqual(got, wantAfterDelete) {
		t.Fatalf("deleted model_reasoning_efforts = %#v, want %#v", got, wantAfterDelete)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["model_reasoning_efforts"]; !reflect.DeepEqual(got, wantAfterDelete) {
		t.Fatalf("reloaded deleted model_reasoning_efforts = %#v, want %#v", got, wantAfterDelete)
	}
	data, _ = store.Load()
	storedMap, _ := data["model_reasoning_efforts"].(map[string]any)
	if _, exists := storedMap["model"]; exists {
		t.Fatalf("deleted rule remained in stored settings: %#v", storedMap)
	}

	// Invalid patches return an error and leave the stored rules untouched.
	for _, tc := range []struct {
		name string
		raw  any
		want string
	}{
		{"non-object", []any{}, "must be an object"},
		{"empty model", map[string]any{"  ": map[string]any{"effort": "low"}}, "nonempty model IDs"},
		{"extra key", map[string]any{"m": map[string]any{"effort": "low", "x": 1}}, "effort and optional override"},
		{"invalid effort", map[string]any{"m": map[string]any{"effort": "off"}}, "unsupported model reasoning effort"},
		{"non-bool override", map[string]any{"m": map[string]any{"effort": "low", "override": "yes"}}, "must be a string"},
		{"duplicate normalized", map[string]any{
			"m":   map[string]any{"effort": "low"},
			" M ": map[string]any{"effort": "high"},
		}, "duplicate model reasoning rule: m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.Save(context.Background(), map[string]any{
				"model_reasoning_efforts": tc.raw,
			}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Save(%#v) err = %v, want substring %q", tc.raw, err, tc.want)
			}
		})
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["model_reasoning_efforts"]; !reflect.DeepEqual(got, wantAfterDelete) {
		t.Fatalf("invalid patch changed rules: %#v", got)
	}
}

func TestModelReasoningEffortsIgnoresMalformedStoredEntries(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{
		reasoningrules.SettingKey: map[string]any{
			"good":         map[string]any{"effort": "high"},
			"bad-effort":   map[string]any{"effort": "off"},
			"bad-override": map[string]any{"effort": "low", "override": "yes"},
			"bad-rule":     "low",
			"empty":        map[string]any{"effort": ""},
		},
	}); err != nil {
		t.Fatal(err)
	}
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})

	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"good": map[string]any{"effort": "high", "override": false},
	}
	if got := view["model_reasoning_efforts"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("view = %#v, want %#v", got, want)
	}

	// Saving a rule rewrites the normalized map and drops malformed entries.
	if _, err := service.Save(context.Background(), map[string]any{
		"model_reasoning_efforts": map[string]any{
			"another": map[string]any{"effort": "low"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	data, _ := store.Load()
	stored, _ := data[reasoningrules.SettingKey].(map[string]any)
	if len(stored) != 2 {
		t.Fatalf("stored rules = %#v", stored)
	}
	if _, exists := stored["bad-effort"]; exists {
		t.Fatalf("malformed stored rule survived save: %#v", stored)
	}
}
