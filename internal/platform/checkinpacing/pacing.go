// Package checkinpacing is the platform-facing name for the shared check-in
// pacing settings and helpers. The implementation lives in
// internal/core/checkinpacing so provider outlets can import it without
// crossing the provider→platform boundary.
package checkinpacing

import (
	"context"
	"time"

	corepacing "github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

const (
	SettingKeyDelayMin      = corepacing.SettingKeyDelayMin
	SettingKeyDelayMax      = corepacing.SettingKeyDelayMax
	SettingKeyJitterMinutes = corepacing.SettingKeyJitterMinutes

	DefaultDelayMin      = corepacing.DefaultDelayMin
	DefaultDelayMax      = corepacing.DefaultDelayMax
	MaxDelayMin          = corepacing.MaxDelayMin
	MaxDelayMax          = corepacing.MaxDelayMax
	DefaultJitterMinutes = corepacing.DefaultJitterMinutes
	MaxJitterMinutes     = corepacing.MaxJitterMinutes
)

type DelayRange = corepacing.DelayRange
type PacerOptions = corepacing.PacerOptions
type Pacer = corepacing.Pacer
type JitterCache = corepacing.JitterCache

func ParseDelay(value any, cap float64) (float64, bool) {
	return corepacing.ParseDelay(value, cap)
}

func DelayRangeFromSettings(data map[string]any) DelayRange {
	return corepacing.DelayRangeFromSettings(data)
}

func ValidateDelayMin(value any) (float64, error) {
	return corepacing.ValidateDelayMin(value)
}

func ValidateDelayMax(value any) (float64, error) {
	return corepacing.ValidateDelayMax(value)
}

func ValidateDelayRange(r DelayRange) error {
	return corepacing.ValidateDelayRange(r)
}

func ParseJitter(value any) (int, bool) {
	return corepacing.ParseJitter(value)
}

func JitterMinutesFromSettings(data map[string]any) int {
	return corepacing.JitterMinutesFromSettings(data)
}

func ValidateJitterMinutes(value any) (int, error) {
	return corepacing.ValidateJitterMinutes(value)
}

func Sleep(ctx context.Context, delay time.Duration) error {
	return corepacing.Sleep(ctx, delay)
}

func NewPacer(opts PacerOptions) *Pacer {
	return corepacing.NewPacer(opts)
}
