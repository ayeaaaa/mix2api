package checkinpacing

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

func TestDelayRangeFromSettingsDefaultsAndBounds(t *testing.T) {
	cases := []struct {
		name string
		data map[string]any
		want DelayRange
	}{
		{"defaults", map[string]any{}, DelayRange{Min: 3, Max: 8}},
		{"zero disables", map[string]any{
			SettingKeyDelayMin: 0.0, SettingKeyDelayMax: 0.0,
		}, DelayRange{Min: 0, Max: 0}},
		{"rounds two decimals", map[string]any{
			SettingKeyDelayMin: 1.234, SettingKeyDelayMax: 2.345,
		}, DelayRange{Min: 1.23, Max: 2.35}},
		{"missing max follows raised min", map[string]any{
			SettingKeyDelayMin: 10.0,
		}, DelayRange{Min: 10, Max: 10}},
		{"max below min clamps to min", map[string]any{
			SettingKeyDelayMin: 12.0, SettingKeyDelayMax: 4.0,
		}, DelayRange{Min: 12, Max: 12}},
		{"invalid min falls back", map[string]any{
			SettingKeyDelayMin: "bad", SettingKeyDelayMax: 5.0,
		}, DelayRange{Min: 3, Max: 5}},
		{"invalid max follows default floor", map[string]any{
			SettingKeyDelayMin: 1.0, SettingKeyDelayMax: true,
		}, DelayRange{Min: 1, Max: 8}},
		{"over cap falls back", map[string]any{
			SettingKeyDelayMin: 301.0, SettingKeyDelayMax: 601.0,
		}, DelayRange{Min: 3, Max: 8}},
		{"numeric strings accepted", map[string]any{
			SettingKeyDelayMin: " 1.5 ", SettingKeyDelayMax: json.Number("2.5"),
		}, DelayRange{Min: 1.5, Max: 2.5}},
		{"nan rejected", map[string]any{
			SettingKeyDelayMin: math.NaN(), SettingKeyDelayMax: math.Inf(1),
		}, DelayRange{Min: 3, Max: 8}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DelayRangeFromSettings(tc.data); got != tc.want {
				t.Fatalf("DelayRangeFromSettings(%#v) = %+v, want %+v", tc.data, got, tc.want)
			}
		})
	}
}

func TestJitterMinutesFromSettings(t *testing.T) {
	cases := []struct {
		raw  any
		want int
	}{
		{nil, 0},
		{0, 0},
		{59, 59},
		{60, 0},
		{-1, 0},
		{12.5, 0},
		{12.0, 12},
		{"7", 7},
		{"7.0", 0},
		{json.Number("9"), 9},
		{true, 0},
		{"bad", 0},
	}
	for _, tc := range cases {
		data := map[string]any{}
		if tc.raw != nil {
			data[SettingKeyJitterMinutes] = tc.raw
		}
		if got := JitterMinutesFromSettings(data); got != tc.want {
			t.Fatalf("JitterMinutesFromSettings(%#v) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestValidateDelayAndJitter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   any
		want    float64
		wantErr bool
	}{
		{"min zero", 0.0, 0, false},
		{"min cap", 300.0, 300, false},
		{"min rounds", 3.14159, 3.14, false},
		{"min string", "2.5", 2.5, false},
		{"min negative", -0.1, 0, true},
		{"min over cap", 300.01, 0, true},
		{"min bool", true, 0, true},
		{"min nil", nil, 0, true},
		{"min text", "abc", 0, true},
		{"min nan", math.NaN(), 0, true},
		{"min inf", math.Inf(1), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateDelayMin(tc.value)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateDelayMin(%#v) err = %v, wantErr %v", tc.value, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("ValidateDelayMin(%#v) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		value   any
		want    float64
		wantErr bool
	}{
		{"max zero", 0.0, 0, false},
		{"max cap", 600.0, 600, false},
		{"max rounds", 8.129, 8.13, false},
		{"max negative", -1.0, 0, true},
		{"max over cap", 600.01, 0, true},
		{"max bool", false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateDelayMax(tc.value)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateDelayMax(%#v) err = %v, wantErr %v", tc.value, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("ValidateDelayMax(%#v) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		value   any
		want    int
		wantErr bool
	}{
		{"jitter zero", 0, 0, false},
		{"jitter cap", 59, 59, false},
		{"jitter float whole", 5.0, 5, false},
		{"jitter json number", json.Number("12"), 12, false},
		{"jitter string", "7", 7, false},
		{"jitter over", 60, 0, true},
		{"jitter negative", -1, 0, true},
		{"jitter fraction", 1.5, 0, true},
		{"jitter bool", true, 0, true},
		{"jitter nil", nil, 0, true},
		{"jitter decimal string", "7.0", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateJitterMinutes(tc.value)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateJitterMinutes(%#v) err = %v, wantErr %v", tc.value, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("ValidateJitterMinutes(%#v) = %d, want %d", tc.value, got, tc.want)
			}
		})
	}
}

func TestValidateDelayRangeOrder(t *testing.T) {
	if err := ValidateDelayRange(DelayRange{Min: 3, Max: 8}); err != nil {
		t.Fatalf("valid range err = %v", err)
	}
	if err := ValidateDelayRange(DelayRange{Min: 0, Max: 0}); err != nil {
		t.Fatalf("zero range err = %v", err)
	}
	if err := ValidateDelayRange(DelayRange{Min: 9, Max: 8}); err == nil {
		t.Fatal("max < min accepted")
	}
}

func TestPacerSampleBoundsAndZero(t *testing.T) {
	sample := func(f float64) time.Duration {
		return NewPacer(PacerOptions{Float64: func() float64 { return f }}).Sample(DelayRange{Min: 3, Max: 8})
	}
	if got := sample(0); got != 3*time.Second {
		t.Fatalf("sample(0) = %v, want 3s", got)
	}
	if got := sample(1); got != 8*time.Second {
		t.Fatalf("sample(1) = %v, want 8s", got)
	}
	if got := sample(0.5); got != 5500*time.Millisecond {
		t.Fatalf("sample(0.5) = %v, want 5.5s", got)
	}
	p := NewPacer(PacerOptions{})
	if got := p.Sample(DelayRange{Min: 0, Max: 0}); got != 0 {
		t.Fatalf("zero range sample = %v, want 0", got)
	}
	if got := p.Sample(DelayRange{Min: 5, Max: 5}); got != 5*time.Second {
		t.Fatalf("equal range sample = %v, want 5s", got)
	}
	for i := 0; i < 200; i++ {
		got := p.Sample(DelayRange{Min: 3, Max: 8})
		if got < 3*time.Second || got > 8*time.Second {
			t.Fatalf("random sample %v out of [3s,8s]", got)
		}
	}
}

func TestPacerShuffle(t *testing.T) {
	items := []int{0, 1, 2, 3, 4}
	p := NewPacer(PacerOptions{IntN: func(int) int { return 0 }})
	p.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
	want := []int{1, 2, 3, 4, 0}
	for i := range want {
		if items[i] != want[i] {
			t.Fatalf("shuffled = %v, want %v", items, want)
		}
	}
	single := []int{7}
	p.Shuffle(1, func(i, j int) { single[i], single[j] = single[j], single[i] })
	if single[0] != 7 {
		t.Fatalf("single item changed: %v", single)
	}
}

func TestPacerPauseRespectsContext(t *testing.T) {
	var slept []time.Duration
	p := NewPacer(PacerOptions{
		Float64: func() float64 { return 0.5 },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	})
	if err := p.Pause(context.Background(), DelayRange{Min: 1, Max: 2}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if len(slept) != 1 || slept[0] != 1500*time.Millisecond {
		t.Fatalf("slept = %v, want [1.5s]", slept)
	}
	wantErr := errors.New("boom")
	p = NewPacer(PacerOptions{
		Float64: func() float64 { return 0 },
		Sleep:   func(context.Context, time.Duration) error { return wantErr },
	})
	if err := p.Pause(context.Background(), DelayRange{Min: 1, Max: 2}); !errors.Is(err, wantErr) {
		t.Fatalf("Pause error = %v, want %v", err, wantErr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewPacer(PacerOptions{}).Pause(ctx, DelayRange{Min: 10, Max: 20}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Pause error = %v, want context.Canceled", err)
	}
}

func TestJitterCacheDeterministicBoundsAndClear(t *testing.T) {
	now := time.Date(2026, 11, 9, 9, 0, 0, 0, time.Local)
	cache := &JitterCache{}
	first := cache.Minute(now, 30)
	if first < 0 || first > 30 {
		t.Fatalf("minute = %d, want 0..30", first)
	}
	if got := cache.Minute(now, 30); got != first {
		t.Fatalf("cached minute changed: %d -> %d", first, got)
	}
	if len(cache.entries) != 1 {
		t.Fatalf("cache entries = %d, want 1", len(cache.entries))
	}
	if other := (&JitterCache{}).Minute(now, 30); other != first {
		t.Fatalf("deterministic minute = %d, fresh cache = %d", first, other)
	}
	if got := cache.Minute(now, 0); got != 0 {
		t.Fatalf("zero jitter minute = %d, want 0", got)
	}
	if len(cache.entries) != 0 {
		t.Fatalf("zero jitter kept cache entries: %d", len(cache.entries))
	}
	cache.Minute(now, 30)
	cache.Clear()
	if len(cache.entries) != 0 {
		t.Fatalf("Clear left %d entries", len(cache.entries))
	}
	if got := cache.Minute(now, 30); got != first {
		t.Fatalf("minute after Clear = %d, want %d", got, first)
	}
	changed := cache.Minute(now, 10)
	if changed < 0 || changed > 10 {
		t.Fatalf("changed jitter minute = %d, want 0..10", changed)
	}
	if len(cache.entries) != 1 {
		t.Fatalf("changed jitter kept %d entries, want 1", len(cache.entries))
	}
	// Another day replaces the per-day cache rather than growing forever.
	nextDay := now.Add(24 * time.Hour)
	cache.Minute(nextDay, 10)
	if len(cache.entries) != 1 {
		t.Fatalf("next day cache entries = %d, want 1", len(cache.entries))
	}
	if got := cache.Minute(now, 59); got < 0 || got > 59 {
		t.Fatalf("clamped jitter minute = %d, want 0..59", got)
	}
	if got := cache.Minute(now, 500); got < 0 || got > 59 {
		t.Fatalf("over-cap jitter minute = %d, want 0..59", got)
	}
}
