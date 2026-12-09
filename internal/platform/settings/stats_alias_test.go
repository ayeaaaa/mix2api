package settings

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestStatsModelAliasesAndCodeArtsEstimateSettings(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})

	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	aliases, ok := view["stats_model_aliases"].(map[string]string)
	if !ok || len(aliases) != 0 {
		t.Fatalf("default stats_model_aliases = %#v", view["stats_model_aliases"])
	}
	if view["codearts_pricing_estimate"] != false {
		t.Fatalf("default codearts_pricing_estimate = %#v", view["codearts_pricing_estimate"])
	}

	reply, err := service.Save(context.Background(), map[string]any{
		"stats_model_aliases": map[string]any{
			" A ":  "B",
			"x":    "",
			"bad":  3,
			"same": "same",
		},
		"codearts_pricing_estimate": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "B", "same": "same"}
	if got := reply["stats_model_aliases"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("saved aliases = %#v, want %#v", got, want)
	}
	if reply["codearts_pricing_estimate"] != true {
		t.Fatalf("saved estimate = %#v", reply["codearts_pricing_estimate"])
	}

	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["stats_model_aliases"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("reloaded aliases = %#v, want %#v", got, want)
	}
	if view["codearts_pricing_estimate"] != true {
		t.Fatalf("reloaded estimate = %#v", view["codearts_pricing_estimate"])
	}

	// The table is replaced, not deep-merged: removing an alias must stick.
	if _, err := service.Save(context.Background(), map[string]any{
		"stats_model_aliases": map[string]any{"a": "B"},
	}); err != nil {
		t.Fatal(err)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["stats_model_aliases"]; !reflect.DeepEqual(got, map[string]string{"a": "B"}) {
		t.Fatalf("removed alias survived: %#v", got)
	}
	if _, err := service.Save(context.Background(), map[string]any{
		"stats_model_aliases": map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := view["stats_model_aliases"].(map[string]string); len(got) != 0 {
		t.Fatalf("empty table did not clear aliases: %#v", got)
	}

	if _, err := service.Save(context.Background(), map[string]any{
		"stats_model_aliases": []any{},
	}); err == nil {
		t.Fatal("non-object stats_model_aliases was accepted")
	}
	if _, err := service.Save(context.Background(), map[string]any{
		"codearts_pricing_estimate": "yes",
	}); err == nil {
		t.Fatal("non-bool codearts_pricing_estimate was accepted")
	}
}
