// Package raccoon implements the Raccoon provider's configuration,
// account-file model, HTTP client, and token refresh.
package raccoon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

// Defaults and bounds match v1's Raccoon settings.
const (
	defaultTimeoutSeconds       = 60.0
	minTimeoutSeconds           = 1.0
	maxTimeoutSeconds           = 600.0
	defaultStreamTimeoutSeconds = 900.0
	minStreamTimeoutSeconds     = 1.0
	maxStreamTimeoutSeconds     = 3600.0
	defaultModelsTTLSeconds     = 600.0
	minModelsTTLSeconds         = 60.0
	maxModelsTTLSeconds         = 86400.0
	defaultMaxConcurrent        = 1
	minMaxConcurrent            = 1
	maxMaxConcurrent            = 10
	defaultSoftCooldownMaxSec   = 600.0
	minSoftCooldownMaxSeconds   = 0.0
	maxSoftCooldownMaxSeconds   = 86400.0
	defaultHourlyLimit          = 0
	maxHourlyLimit              = 50

	// defaultMinOutputTokens mirrors v1's min_output_tokens floor. It only
	// raises an output-token value the client already sent; it never invents
	// a max_tokens field.
	defaultMinOutputTokens = 2048
	maxMinOutputTokens     = 131072
)

// Config is the Raccoon provider settings stored under the "raccoon" key of
// the shared settings file.
type Config struct {
	Enabled              bool    `json:"enabled"`
	TimeoutSeconds       float64 `json:"timeout_seconds"`
	StreamTimeoutSeconds float64 `json:"stream_timeout_seconds"`
	ModelsTTLSeconds     float64 `json:"models_ttl_seconds"`
	MaxConcurrent        int     `json:"max_concurrent"`
	AutoClaimLogin       bool    `json:"auto_claim_login"`
	MediaEnabled         bool    `json:"media_enabled"`
	// MinOutputTokens floors an explicit max_tokens/max_completion_tokens,
	// matching v1's build_chat_body. 0 disables the floor.
	MinOutputTokens int `json:"min_output_tokens"`
	// StripTemperature removes temperature for thinking/reasoning models
	// (and for bodies that explicitly enable thinking), matching v1's
	// thinking-model protocol.
	StripTemperature bool   `json:"strip_temperature"`
	DailyActive      bool   `json:"daily_active"`
	DailyActiveModel string `json:"daily_active_model"`
	DailyActiveTime  string `json:"daily_active_time"`
	// SoftCooldownMaxSeconds bounds the repeated-429 account backoff.
	SoftCooldownMaxSeconds float64 `json:"soft_cooldown_max_seconds"`
	// HourlyLimit is the rolling 1-hour successful-call budget per account.
	// 0 disables the local guard. WB_RACCOON_HOURLY_LIMIT overrides it at
	// load time, matching upstream v2.9.4.
	HourlyLimit int `json:"hourly_limit"`

	// protocolDefaults distinguishes a zero-value Config (tests/embedders)
	// from a normalized settings document that explicitly set these fields.
	minOutputSet        bool
	stripTemperatureSet bool
	softCooldownMaxSet  bool
}

// effectiveMinOutputTokens applies the v1 default when a zero-value Config was
// constructed directly instead of loaded from settings.
func (c Config) effectiveMinOutputTokens() int {
	if !c.minOutputSet {
		return defaultMinOutputTokens
	}
	return c.MinOutputTokens
}

func (c Config) effectiveStripTemperature() bool {
	if !c.stripTemperatureSet {
		return true
	}
	return c.StripTemperature
}

func (c Config) effectiveSoftCooldownMaxSeconds() float64 {
	if !c.softCooldownMaxSet && c.SoftCooldownMaxSeconds <= 0 {
		return defaultSoftCooldownMaxSec
	}
	return c.SoftCooldownMaxSeconds
}

func defaultConfig() Config {
	return Config{
		Enabled:                false,
		TimeoutSeconds:         defaultTimeoutSeconds,
		StreamTimeoutSeconds:   defaultStreamTimeoutSeconds,
		ModelsTTLSeconds:       defaultModelsTTLSeconds,
		MaxConcurrent:          defaultMaxConcurrent,
		AutoClaimLogin:         false,
		MediaEnabled:           false,
		MinOutputTokens:        defaultMinOutputTokens,
		StripTemperature:       true,
		minOutputSet:           true,
		stripTemperatureSet:    true,
		DailyActive:            false,
		DailyActiveModel:       "",
		SoftCooldownMaxSeconds: defaultSoftCooldownMaxSec,
		softCooldownMaxSet:     true,
		HourlyLimit:            defaultHourlyLimit,
	}
}

// LoadConfig reads and clamps the Raccoon settings. Missing settings use v1
// defaults; malformed or non-finite values fall back to their defaults while
// missing sections or unreadable files yield the full defaults.
func LoadConfig(store *config.Store) Config {
	cfg := loadConfig(store)
	applyHourlyLimitEnv(&cfg)
	return cfg
}

func loadConfig(store *config.Store) Config {
	if store == nil {
		return defaultConfig()
	}
	settings, err := store.Load()
	if err != nil {
		return defaultConfig()
	}
	raw, _ := settings["raccoon"].(map[string]any)
	return normalizeConfig(raw)
}

func applyHourlyLimitEnv(cfg *Config) {
	if cfg == nil {
		return
	}
	raw := strings.TrimSpace(os.Getenv("WB_RACCOON_HOURLY_LIMIT"))
	if raw == "" {
		return
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || value > maxHourlyLimit {
		return
	}
	cfg.HourlyLimit = value
}

// SaveConfig merges the recognized keys in patch under the "raccoon" key,
// clamps the resulting values, and returns the stored configuration. Existing
// unknown keys in the settings file and its "raccoon" section are preserved.
func SaveConfig(store *config.Store, patch map[string]any) (Config, error) {
	if store == nil {
		return Config{}, errors.New("raccoon: config store is nil")
	}

	current := loadConfig(store)
	raw := configValues(current)
	for key, value := range patch {
		switch key {
		case "enabled", "timeout_seconds", "stream_timeout_seconds",
			"models_ttl_seconds", "max_concurrent", "auto_claim_login",
			"media_enabled", "min_output_tokens", "strip_temperature",
			"daily_active", "daily_active_model", "daily_active_time",
			"soft_cooldown_max_seconds", "hourly_limit":
			raw[key] = value
		}
	}
	merged := normalizeConfig(raw)

	if _, err := store.Merge(map[string]any{"raccoon": configValues(merged)}); err != nil {
		return Config{}, fmt.Errorf("raccoon: save config: %w", err)
	}
	return LoadConfig(store), nil
}

func configValues(cfg Config) map[string]any {
	return map[string]any{
		"enabled":                   cfg.Enabled,
		"timeout_seconds":           cfg.TimeoutSeconds,
		"stream_timeout_seconds":    cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":        cfg.ModelsTTLSeconds,
		"max_concurrent":            cfg.MaxConcurrent,
		"auto_claim_login":          cfg.AutoClaimLogin,
		"media_enabled":             cfg.MediaEnabled,
		"min_output_tokens":         cfg.MinOutputTokens,
		"strip_temperature":         cfg.StripTemperature,
		"daily_active":              cfg.DailyActive,
		"daily_active_model":        cfg.DailyActiveModel,
		"daily_active_time":         cfg.DailyActiveTime,
		"soft_cooldown_max_seconds": cfg.SoftCooldownMaxSeconds,
		"hourly_limit":              cfg.HourlyLimit,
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
	cfg.AutoClaimLogin = isTrue(raw["auto_claim_login"])
	cfg.MediaEnabled = isTrue(raw["media_enabled"])
	cfg.MinOutputTokens = boundedInt(
		raw["min_output_tokens"], defaultMinOutputTokens, 0, maxMinOutputTokens,
	)
	cfg.minOutputSet = true
	cfg.StripTemperature = raw["strip_temperature"] != false
	cfg.stripTemperatureSet = true
	cfg.DailyActive = isTrue(raw["daily_active"])
	cfg.DailyActiveModel = strings.TrimSpace(pointsText(raw["daily_active_model"]))
	cfg.DailyActiveTime = normalizeClockTime(raw["daily_active_time"])
	cfg.SoftCooldownMaxSeconds = boundedFloat(
		raw["soft_cooldown_max_seconds"], defaultSoftCooldownMaxSec,
		minSoftCooldownMaxSeconds, maxSoftCooldownMaxSeconds,
	)
	cfg.softCooldownMaxSet = true
	cfg.HourlyLimit = boundedInt(raw["hourly_limit"], defaultHourlyLimit, 0, maxHourlyLimit)
	return cfg
}

// normalizeClockTime accepts H:MM or HH:MM and stores HH:MM. Anything else
// (including an empty value) means "no explicit time, keep the window schedule".
func normalizeClockTime(value any) string {
	text := strings.TrimSpace(pointsText(value))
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
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}
