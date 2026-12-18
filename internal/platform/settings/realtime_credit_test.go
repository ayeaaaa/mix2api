package settings

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestRealtimeCreditDeductSettingDefaultsSaveAndValidation(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})

	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["realtime_credit_deduct"] != true {
		t.Fatalf("default realtime_credit_deduct = %#v, want true", view["realtime_credit_deduct"])
	}

	reply, err := service.Save(context.Background(), map[string]any{"realtime_credit_deduct": false})
	if err != nil {
		t.Fatal(err)
	}
	if reply["realtime_credit_deduct"] != false {
		t.Fatalf("save reply = %#v, want false", reply["realtime_credit_deduct"])
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["realtime_credit_deduct"] != false {
		t.Fatalf("stored realtime_credit_deduct = %#v, want false", view["realtime_credit_deduct"])
	}

	reply, err = service.Save(context.Background(), map[string]any{"realtime_credit_deduct": true})
	if err != nil {
		t.Fatal(err)
	}
	if reply["realtime_credit_deduct"] != true {
		t.Fatalf("save reply = %#v, want true", reply["realtime_credit_deduct"])
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["realtime_credit_deduct"] != true {
		t.Fatalf("stored realtime_credit_deduct = %#v, want true", view["realtime_credit_deduct"])
	}

	for _, raw := range []any{"false", 1, nil, []any{true}} {
		if _, err := service.Save(context.Background(), map[string]any{"realtime_credit_deduct": raw}); err == nil || !strings.Contains(err.Error(), "realtime_credit_deduct must be true or false") {
			t.Fatalf("Save(%#v) error = %v, want bool validation error", raw, err)
		}
	}
	view, err = service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["realtime_credit_deduct"] != true {
		t.Fatalf("invalid saves changed realtime_credit_deduct = %#v", view["realtime_credit_deduct"])
	}
}

func TestRealtimeCreditDeductInvalidStoredValueDefaultsTrue(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{"realtime_credit_deduct": "broken"}); err != nil {
		t.Fatal(err)
	}
	service := New(Service{Store: store, AccountsDir: dir, UsageDir: filepath.Join(dir, "usage")})
	view, err := service.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view["realtime_credit_deduct"] != true {
		t.Fatalf("invalid stored realtime_credit_deduct = %#v, want true", view["realtime_credit_deduct"])
	}
}
