// Package codearts implements the Huawei Cloud CodeArts provider's
// configuration, persisted account credentials, and runtime state.
package codearts

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

// saveConfigMu serializes SaveConfig's load-modify-merge cycle. The core store
// makes each Merge atomic, but SaveConfig also reads the normalized config
// first; without this lock two saves of different keys could both read the old
// value and the later Merge would clobber the earlier key with stale values.
var saveConfigMu sync.Mutex

// saveConfigReadHook is a test seam invoked after LoadConfig and before the
// patch is applied, while saveConfigMu is held.
var saveConfigReadHook func()

// Defaults and bounds match v1.6.5's CodeArts settings.
const (
	defaultTimeoutSeconds       = 30.0
	minTimeoutSeconds           = 1.0
	maxTimeoutSeconds           = 600.0
	defaultStreamTimeoutSeconds = 600.0
	minStreamTimeoutSeconds     = 1.0
	maxStreamTimeoutSeconds     = 3600.0
	defaultModelsTTLSeconds     = 300.0
	minModelsTTLSeconds         = 60.0
	maxModelsTTLSeconds         = 86400.0
	defaultMaxConcurrent        = 1
	minMaxConcurrent            = 1
	maxMaxConcurrent            = 20
	defaultCheckinRetryMinutes  = 30
	maxCheckinRetryMinutes      = 120
)

// Config is the CodeArts provider settings stored under the "codearts" key of
// the shared settings file.
type Config struct {
	Enabled                 bool    `json:"enabled"`
	TimeoutSeconds          float64 `json:"timeout_seconds"`
	StreamTimeoutSeconds    float64 `json:"stream_timeout_seconds"`
	ModelsTTLSeconds        float64 `json:"models_ttl_seconds"`
	MaxConcurrent           int     `json:"max_concurrent"`
	BenefitAutoClaim        bool    `json:"benefit_auto_claim"`
	CreditsAutoClaim        bool    `json:"credits_auto_claim"`
	CreditsExpiringPriority bool    `json:"credits_expiring_priority"`
	CheckinTime             string  `json:"checkin_time"`
	CheckinRetryMinutes     int     `json:"checkin_retry_minutes"`

	// Cooldown parameters. soft/err/threshold mirror the v1 constants so an
	// unconfigured install behaves exactly as before; credit/auth default to
	// 0 = off, keeping the credit park and terminal-auth paths. 0 means "no
	// cooldown" for the duration fields.
	SoftCooldownSeconds    float64 `json:"soft_cooldown_seconds"`
	ErrCooldownSeconds     float64 `json:"err_cooldown_seconds"`
	ErrThreshold           int     `json:"err_threshold"`
	CreditCooldownSeconds  float64 `json:"credit_cooldown_seconds"`
	AuthCooldownSeconds    float64 `json:"auth_cooldown_seconds"`
	AuthCooldownMaxSeconds float64 `json:"auth_cooldown_max_seconds"`
}

func defaultConfig() Config {
	return Config{
		Enabled:                 false,
		TimeoutSeconds:          defaultTimeoutSeconds,
		StreamTimeoutSeconds:    defaultStreamTimeoutSeconds,
		ModelsTTLSeconds:        defaultModelsTTLSeconds,
		MaxConcurrent:           defaultMaxConcurrent,
		BenefitAutoClaim:        true,
		CreditsAutoClaim:        true,
		CreditsExpiringPriority: true,
		CheckinRetryMinutes:     defaultCheckinRetryMinutes,
		SoftCooldownSeconds:     60,
		ErrCooldownSeconds:      600,
		ErrThreshold:            3,
		CreditCooldownSeconds:   600,
		AuthCooldownMaxSeconds:  1800,
	}
}

// LoadConfig reads the mainland CodeArts settings.
func LoadConfig(store *config.Store) Config {
	return LoadConfigForStation(store, Mainland)
}

// LoadConfigForStation reads and clamps one station's CodeArts settings.
// Missing settings use v1 defaults; malformed or non-finite numeric values
// fall back to their defaults while missing sections or unreadable files yield
// the full defaults.
func LoadConfigForStation(store *config.Store, station Station) Config {
	if store == nil {
		return defaultConfig()
	}
	station = stationOrDefault(station)
	settings, err := store.Load()
	if err != nil {
		return defaultConfig()
	}
	raw, _ := settings[station.SettingsKey].(map[string]any)
	return normalizeConfig(raw)
}

// SaveConfig merges the recognized keys in patch under the mainland
// "codearts" key.
func SaveConfig(store *config.Store, patch map[string]any) (Config, error) {
	return SaveConfigForStation(store, Mainland, patch)
}

// SaveConfigForStation merges the recognized keys in patch under the station's
// settings key, clamps the resulting values, and returns the stored
// configuration. Existing unknown keys in the settings file and its station
// section are preserved.
func SaveConfigForStation(store *config.Store, station Station, patch map[string]any) (Config, error) {
	if store == nil {
		return Config{}, errors.New("codearts: config store is nil")
	}
	station = stationOrDefault(station)

	saveConfigMu.Lock()
	defer saveConfigMu.Unlock()

	current := LoadConfigForStation(store, station)
	if saveConfigReadHook != nil {
		saveConfigReadHook()
	}
	raw := configValues(current)
	for key, value := range patch {
		switch key {
		case "enabled", "timeout_seconds", "stream_timeout_seconds",
			"models_ttl_seconds", "max_concurrent", "benefit_auto_claim",
			"credits_auto_claim", "credits_expiring_priority", "checkin_time",
			"checkin_retry_minutes",
			"soft_cooldown_seconds", "err_cooldown_seconds", "err_threshold",
			"credit_cooldown_seconds", "auth_cooldown_seconds",
			"auth_cooldown_max_seconds":
			raw[key] = value
		}
	}
	merged := normalizeConfig(raw)

	if _, err := store.Merge(map[string]any{station.SettingsKey: configValues(merged)}); err != nil {
		return Config{}, fmt.Errorf("codearts: save config: %w", err)
	}
	return LoadConfigForStation(store, station), nil
}

func configValues(cfg Config) map[string]any {
	return map[string]any{
		"enabled":                   cfg.Enabled,
		"timeout_seconds":           cfg.TimeoutSeconds,
		"stream_timeout_seconds":    cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":        cfg.ModelsTTLSeconds,
		"max_concurrent":            cfg.MaxConcurrent,
		"benefit_auto_claim":        cfg.BenefitAutoClaim,
		"credits_auto_claim":        cfg.CreditsAutoClaim,
		"credits_expiring_priority": cfg.CreditsExpiringPriority,
		"checkin_time":              cfg.CheckinTime,
		"checkin_retry_minutes":     cfg.CheckinRetryMinutes,

		"soft_cooldown_seconds":     cfg.SoftCooldownSeconds,
		"err_cooldown_seconds":      cfg.ErrCooldownSeconds,
		"err_threshold":             cfg.ErrThreshold,
		"credit_cooldown_seconds":   cfg.CreditCooldownSeconds,
		"auth_cooldown_seconds":     cfg.AuthCooldownSeconds,
		"auth_cooldown_max_seconds": cfg.AuthCooldownMaxSeconds,
	}
}

func normalizeConfig(raw map[string]any) Config {
	cfg := defaultConfig()
	if raw == nil {
		return cfg
	}
	cfg.Enabled = isTrue(raw["enabled"])
	cfg.TimeoutSeconds = boundedFloat(
		raw["timeout_seconds"], defaultTimeoutSeconds, minTimeoutSeconds, maxTimeoutSeconds,
	)
	cfg.StreamTimeoutSeconds = boundedFloat(
		raw["stream_timeout_seconds"], defaultStreamTimeoutSeconds,
		minStreamTimeoutSeconds, maxStreamTimeoutSeconds,
	)
	cfg.ModelsTTLSeconds = boundedFloat(
		raw["models_ttl_seconds"], defaultModelsTTLSeconds,
		minModelsTTLSeconds, maxModelsTTLSeconds,
	)
	cfg.MaxConcurrent = boundedInt(
		raw["max_concurrent"], defaultMaxConcurrent, minMaxConcurrent, maxMaxConcurrent,
	)
	cfg.BenefitAutoClaim = defaultOn(raw["benefit_auto_claim"])
	cfg.CreditsAutoClaim = defaultOn(raw["credits_auto_claim"])
	cfg.CreditsExpiringPriority = defaultOn(raw["credits_expiring_priority"])
	cfg.CheckinTime = normalizeClockTime(raw["checkin_time"])
	cfg.CheckinRetryMinutes = boundedInt(raw["checkin_retry_minutes"],
		defaultCheckinRetryMinutes, 0, maxCheckinRetryMinutes)
	cfg.SoftCooldownSeconds = boundedFloat(raw["soft_cooldown_seconds"], 60, 0, 3600)
	cfg.ErrCooldownSeconds = boundedFloat(raw["err_cooldown_seconds"], 600, 0, 86400)
	cfg.ErrThreshold = boundedInt(raw["err_threshold"], 3, 1, 100)
	cfg.CreditCooldownSeconds = boundedFloat(raw["credit_cooldown_seconds"], 600, 0, 86400)
	cfg.AuthCooldownSeconds = boundedFloat(raw["auth_cooldown_seconds"], 0, 0, 3600)
	cfg.AuthCooldownMaxSeconds = boundedFloat(raw["auth_cooldown_max_seconds"], 1800, 0, 86400)
	return cfg
}

// normalizeClockTime accepts H:MM or HH:MM and stores HH:MM. Anything else
// (including an empty value) means "no explicit time, use the fallback".
func normalizeClockTime(value any) string {
	text := strings.TrimSpace(modelText(value))
	if text == "" {
		return ""
	}
	parts := strings.Split(strings.ReplaceAll(text, "：", ":"), ":")
	if len(parts) != 2 {
		return ""
	}
	hour, errHour := strconv.Atoi(strings.TrimSpace(parts[0]))
	minute, errMinute := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errHour != nil || errMinute != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

func isTrue(value any) bool {
	enabled, ok := value.(bool)
	return ok && enabled
}

// defaultOn matches v1's `value is not False`: a switch is off only when the
// stored value is the literal JSON false. A missing key, null, a string, or a
// number keeps the default-on behavior.
func defaultOn(value any) bool {
	return value != false
}

// boundedFloat mirrors v1 clamping: non-numeric, NaN, and infinite values use
// the default, while finite values outside the bounds are clamped.
func boundedFloat(value any, def, low, high float64) float64 {
	number, ok := numericValue(value)
	if !ok {
		return def
	}
	if number < low {
		return low
	}
	if number > high {
		return high
	}
	return number
}

// boundedInt mirrors v1's int() conversion: finite values are truncated toward
// zero and then clamped. Invalid or non-finite values use the default.
func boundedInt(value any, def, low, high int) int {
	number, ok := numericValue(value)
	if !ok {
		return def
	}
	if number < float64(low) {
		return low
	}
	if number > float64(high) {
		return high
	}
	return int(number)
}

func numericValue(value any) (float64, bool) {
	var number float64
	switch v := value.(type) {
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		number = parsed
	case float64:
		number = v
	case float32:
		number = float64(v)
	case int:
		number = float64(v)
	case int8:
		number = float64(v)
	case int16:
		number = float64(v)
	case int32:
		number = float64(v)
	case int64:
		number = float64(v)
	case uint:
		number = float64(v)
	case uint8:
		number = float64(v)
	case uint16:
		number = float64(v)
	case uint32:
		number = float64(v)
	case uint64:
		number = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	case bool:
		// v1 used Python float()/int(), which accept booleans.
		if v {
			number = 1
		}
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}
