// Package workbuddy implements the WorkBuddy international and China
// providers. One Provider instance serves exactly one realm.
package workbuddy

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

// WorkBuddy settings live under "workbuddy" as a per-realm object:
//
//	{"workbuddy":{"intl":{...},"cn":{...}}}
//
// v1 stored identity_versions, identity.private_data, auto_switch_product(s),
// account_max_concurrent, and the upstream header/idle timeouts as top-level
// keys. Those keys are still read as fallbacks when the nested realm object
// does not define the corresponding key. SaveConfig only writes the nested
// realm object, so saving the intl realm can never clobber the cn realm.
//
// Unknown top-level keys, unknown "workbuddy" keys, and unknown per-realm keys
// are preserved by config.Store.Merge.
const (
	realmIntl = "intl"
	realmCN   = "cn"

	defaultTimeoutSeconds       = 120.0
	minTimeoutSeconds           = 1.0
	maxTimeoutSeconds           = 600.0
	defaultStreamTimeoutSeconds = 300.0
	minStreamTimeoutSeconds     = 1.0
	maxStreamTimeoutSeconds     = 3600.0
	defaultBodyTimeoutSeconds   = 300
	minBodyTimeoutSeconds       = 1
	maxBodyTimeoutSeconds       = 86400
	defaultModelsTTLSeconds     = 300.0
	minModelsTTLSeconds         = 60.0
	maxModelsTTLSeconds         = 86400.0

	// v1's gateway defaults to 32 in-flight chat slots (WB_MAX_CONCURRENT_CHAT).
	defaultMaxConcurrent = 32
	minMaxConcurrent     = 1
	maxMaxConcurrent     = 1024

	// v1's account cap is 0 (unlimited) by default and caps at 10.
	defaultAccountMaxConcurrent = 0
	minAccountMaxConcurrent     = 0
	maxAccountMaxConcurrent     = 10
)

// Config is the WorkBuddy provider settings for one realm. IdentityVersions
// holds only panel overrides; Config.Versions resolves them against the
// verified v1 defaults.
type Config struct {
	Enabled                  bool           `json:"enabled"`
	Realm                    string         `json:"realm"`
	TimeoutSeconds           float64        `json:"timeout_seconds"`
	StreamTimeoutSeconds     float64        `json:"stream_timeout_seconds"`
	BodyTimeoutSeconds       int            `json:"body_timeout_seconds"`
	BodyTimeoutByEffort      map[string]int `json:"body_timeout_by_effort"`
	BodyTimeoutByModel       map[string]int `json:"body_timeout_by_model"`
	BodyTimeoutByModelEffort map[string]int `json:"body_timeout_by_model_effort"`
	ModelsTTLSeconds         float64        `json:"models_ttl_seconds"`
	// MaxConcurrent is the provider-wide chat ceiling. Provider.OpenChat holds
	// one permit for the full stream lifetime, while the pool independently
	// enforces the per-account cap.
	MaxConcurrent        int  `json:"max_concurrent"`
	AccountMaxConcurrent int  `json:"account_max_concurrent"`
	AutoSwitchProduct    bool `json:"auto_switch_product"`

	// CatalogRemoteEnabled gates every automatic /v3/config fetch (request
	// driven, startup/daily background). When false the provider replays the
	// last archived successful response and keeps its live model IDs, so the
	// intl free-model alias does not regress to the paid -sg build. Manual
	// panel refresh is never gated.
	CatalogRemoteEnabled bool `json:"catalog_remote_enabled"`

	// RealmFallbackEnabled is v1's realm_fallback_enabled switch: an intl
	// request that is rate-limited or has no usable intl account may be replayed
	// on the cn exit. It is independent from AutoSwitchProduct, which changes a
	// single account's wire identity, not which realm serves the request.
	RealmFallbackEnabled bool `json:"realm_fallback_enabled"`

	// RealmFallbackChain is the opt-in ordered exit list used after the primary
	// exit fails. It is independent of RealmFallbackEnabled so deployments can
	// keep the legacy intl→cn switch while adopting an explicit chain. Empty
	// means off; invalid realms are dropped and duplicates keep their first
	// position. The provider's own realm is kept in storage/view so the full
	// chain round-trips; runtime target selection skips it.
	RealmFallbackChain []string `json:"realm_fallback_chain"`

	// Restricted403RotateMax mirrors v1's default 0: an account-level 403/11140
	// parks the account and stops the request instead of rotating the same
	// device fingerprint through the rest of the pool. Operators may raise it
	// to allow that many rotations.
	Restricted403RotateMax int `json:"restricted_403_rotate_max"`

	AutoSwitchProducts []string `json:"auto_switch_products"`
	IdentityVersions   Versions `json:"identity_versions"`
	PrivateData        string   `json:"private_data"`
	DesktopChatCompat  bool     `json:"desktop_chat_compat"`
}

// Versions returns the effective identity version set: stored overrides first,
// verified defaults for every field the panel left empty.
func (c Config) Versions() Versions {
	return c.IdentityVersions.withDefaults()
}

var defaultAutoSwitchProducts = []string{"workbuddy", "vscode", "cli"}

// saveConfigMu serializes SaveConfig's load-modify-merge cycle. Store.Merge is
// atomic on its own, but SaveConfig also reads the normalized config first;
// without this lock two saves of different keys could both read the old value
// and the later Merge would clobber the earlier key with stale values.
var saveConfigMu sync.Mutex

// saveConfigReadHook is a test seam invoked after LoadConfig and before the
// patch is applied, while saveConfigMu is held.
var saveConfigReadHook func()

func defaultConfig(realm string) Config {
	return Config{
		Enabled:                  true,
		Realm:                    realm,
		TimeoutSeconds:           defaultTimeoutSeconds,
		StreamTimeoutSeconds:     defaultStreamTimeoutSeconds,
		BodyTimeoutSeconds:       defaultBodyTimeoutSeconds,
		BodyTimeoutByEffort:      map[string]int{},
		BodyTimeoutByModel:       map[string]int{},
		BodyTimeoutByModelEffort: map[string]int{},
		ModelsTTLSeconds:         defaultModelsTTLSeconds,
		MaxConcurrent:            defaultMaxConcurrent,
		AccountMaxConcurrent:     defaultAccountMaxConcurrent,
		AutoSwitchProduct:        false,
		CatalogRemoteEnabled:     true,
		RealmFallbackEnabled:     false,
		RealmFallbackChain:       nil,
		Restricted403RotateMax:   0,
		AutoSwitchProducts:       append([]string(nil), defaultAutoSwitchProducts...),
		IdentityVersions:         Versions{},
		PrivateData:              "auto",
	}
}

func normalizeRealm(realm string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(realm)) {
	case realmIntl:
		return realmIntl, true
	case realmCN:
		return realmCN, true
	default:
		return "", false
	}
}

// normalizeFallbackRealm accepts every exit a WorkBuddy realm may fall back
// to. Raccoon is a cross-provider target, so it is not a WorkBuddy realm and
// never goes through normalizeRealm.
func normalizeFallbackRealm(realm string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(realm))
	if normalized == "raccoon" {
		return "raccoon", true
	}
	return normalizeRealm(normalized)
}

func realmOrDefault(realm string) string {
	if normalized, ok := normalizeRealm(realm); ok {
		return normalized
	}
	return realmIntl
}

// LoadConfig reads and clamps the WorkBuddy settings for realm. Missing
// settings use v1 defaults; malformed or non-finite numeric values fall back
// to their defaults while missing sections or unreadable files yield the full
// defaults.
func LoadConfig(store *config.Store, realm string) Config {
	realm = realmOrDefault(realm)
	if store == nil {
		return defaultConfig(realm)
	}
	settings, err := store.Load()
	if err != nil {
		return defaultConfig(realm)
	}
	return normalizeConfig(rawRealmSettings(settings, realm), realm)
}

// configForRealm is the provider-owned cached loader. The panel reads and
// writes the same settings file that chat requests consult every turn, so the
// cache key is the file identity (path, mtime, size), not a timer. A missing
// file and a changed file both force a reload; unchanged turns reuse cfg.
func (p *Provider) configForRealm() Config {
	if p == nil {
		return Config{}
	}
	realm := realmOrDefault(p.realm)
	if p.store == nil || strings.TrimSpace(p.store.Path) == "" {
		return defaultConfig(realm)
	}
	path := p.store.Path
	info, statErr := os.Stat(path)
	exists := statErr == nil
	var modTime time.Time
	var size int64
	if exists {
		modTime = info.ModTime()
		size = info.Size()
	}

	p.configMu.Lock()
	if p.configCached && p.configPath == path && p.configExists == exists &&
		(!exists || (p.configModTime.Equal(modTime) && p.configSize == size)) {
		cfg := p.configCacheCfg
		p.configMu.Unlock()
		return cfg
	}
	p.configMu.Unlock()

	if p.configLoadHook != nil {
		p.configLoadHook()
	}
	cfg := LoadConfig(p.store, realm)

	// Stat again after parsing: if the file changed during the read, recording
	// the newer identity is safe (the next call may reload once), while
	// recording the older one could serve stale settings indefinitely.
	if info, err := os.Stat(path); err == nil {
		modTime = info.ModTime()
		size = info.Size()
		exists = true
	} else {
		exists = false
	}
	p.configMu.Lock()
	p.configPath = path
	p.configModTime = modTime
	p.configSize = size
	p.configExists = exists
	p.configCached = true
	p.configCacheCfg = cfg
	p.configMu.Unlock()
	return cfg
}

// rawRealmSettings returns the nested per-realm object, with v1 top-level keys
// filled in only where the nested object does not define the same key.
func rawRealmSettings(settings map[string]any, realm string) map[string]any {
	raw := map[string]any{}
	if section, ok := settings["workbuddy"].(map[string]any); ok {
		if nested, ok := section[realm].(map[string]any); ok {
			for key, value := range nested {
				raw[key] = value
			}
		}
	}

	inherit := func(key string, value any, exists bool) {
		if !exists {
			return
		}
		if _, set := raw[key]; !set {
			raw[key] = value
		}
	}

	value, exists := settings["account_max_concurrent"]
	inherit("account_max_concurrent", value, exists)
	value, exists = settings["auto_switch_product"]
	inherit("auto_switch_product", value, exists)
	value, exists = settings["auto_switch_products"]
	inherit("auto_switch_products", value, exists)
	value, exists = settings["catalog_remote_enabled"]
	inherit("catalog_remote_enabled", value, exists)
	value, exists = settings["desktop_chat_compat"]
	inherit("desktop_chat_compat", value, exists)
	value, exists = settings["realm_fallback_enabled"]
	inherit("realm_fallback_enabled", value, exists)
	value, exists = settings["realm_fallback_chain"]
	inherit("realm_fallback_chain", value, exists)
	value, exists = settings["restricted_403_rotate_max"]
	inherit("restricted_403_rotate_max", value, exists)
	value, exists = settings["identity_versions"]
	inherit("identity_versions", value, exists)

	if identity, ok := settings["identity"].(map[string]any); ok {
		value, exists = identity["private_data"]
		inherit("private_data", value, exists)
	}
	if upstream, ok := settings["upstream"].(map[string]any); ok {
		value, exists = upstream["header_timeout_seconds"]
		inherit("timeout_seconds", value, exists)
		value, exists = upstream["idle_timeout_seconds"]
		inherit("stream_timeout_seconds", value, exists)
		value, exists = upstream["body_timeout_seconds"]
		inherit("body_timeout_seconds", value, exists)
		for _, key := range bodyTimeoutMapKeys {
			value, exists = upstream[key]
			inherit(key, value, exists)
		}
	}
	return raw
}

// SaveConfig merges the recognized keys in patch under
// "workbuddy".<realm>, clamps the resulting values, and returns the stored
// configuration. Unknown keys in the settings file and its workbuddy sections
// are preserved.
func SaveConfig(store *config.Store, realm string, patch map[string]any) (Config, error) {
	normalized, ok := normalizeRealm(realm)
	if !ok {
		return Config{}, fmt.Errorf("workbuddy: invalid realm %q", realm)
	}
	if store == nil {
		return Config{}, errors.New("workbuddy: config store is nil")
	}

	saveConfigMu.Lock()
	defer saveConfigMu.Unlock()

	current := LoadConfig(store, normalized)
	if saveConfigReadHook != nil {
		saveConfigReadHook()
	}
	raw := configValues(current)
	for key, value := range patch {
		switch key {
		case "body_timeout_seconds":
			seconds, err := validateBodyTimeoutSeconds(key, value)
			if err != nil {
				return Config{}, fmt.Errorf("workbuddy: %w", err)
			}
			raw[key] = seconds
		case "body_timeout_by_effort", "body_timeout_by_model", "body_timeout_by_model_effort":
			values, err := validateBodyTimeoutMap(key, value)
			if err != nil {
				return Config{}, fmt.Errorf("workbuddy: %w", err)
			}
			raw[key] = values
		case "enabled", "timeout_seconds", "stream_timeout_seconds",
			"models_ttl_seconds", "max_concurrent", "account_max_concurrent",
			"auto_switch_product", "catalog_remote_enabled", "realm_fallback_enabled",
			"realm_fallback_chain", "restricted_403_rotate_max", "auto_switch_products",
			"identity_versions", "private_data", "desktop_chat_compat":
			raw[key] = value
		}
	}
	merged := normalizeConfig(raw, normalized)

	stored := map[string]any{
		"workbuddy": map[string]any{normalized: configValues(merged)},
	}
	if _, present := patch["realm_fallback_chain"]; present {
		// The chain is a single global setting shared by both realm
		// contributors. Keep the top-level key authoritative so the intl and
		// cn SettingsView payloads cannot overwrite each other with a
		// realm-filtered copy.
		stored["realm_fallback_chain"] = append([]string(nil), merged.RealmFallbackChain...)
	}
	if _, err := store.Merge(stored); err != nil {
		return Config{}, fmt.Errorf("workbuddy: save config: %w", err)
	}
	return LoadConfig(store, normalized), nil
}

func configValues(cfg Config) map[string]any {
	return map[string]any{
		"enabled":                      cfg.Enabled,
		"realm":                        cfg.Realm,
		"timeout_seconds":              cfg.TimeoutSeconds,
		"stream_timeout_seconds":       cfg.StreamTimeoutSeconds,
		"body_timeout_seconds":         cfg.BodyTimeoutSeconds,
		"body_timeout_by_effort":       cloneTimeoutMap(cfg.BodyTimeoutByEffort),
		"body_timeout_by_model":        cloneTimeoutMap(cfg.BodyTimeoutByModel),
		"body_timeout_by_model_effort": cloneTimeoutMap(cfg.BodyTimeoutByModelEffort),
		"models_ttl_seconds":           cfg.ModelsTTLSeconds,
		"max_concurrent":               cfg.MaxConcurrent,
		"account_max_concurrent":       cfg.AccountMaxConcurrent,
		"auto_switch_product":          cfg.AutoSwitchProduct,
		"catalog_remote_enabled":       cfg.CatalogRemoteEnabled,
		"realm_fallback_enabled":       cfg.RealmFallbackEnabled,
		"realm_fallback_chain":         append([]string(nil), cfg.RealmFallbackChain...),
		"restricted_403_rotate_max":    cfg.Restricted403RotateMax,
		"auto_switch_products":         cfg.AutoSwitchProducts,
		"identity_versions":            versionsValues(cfg.IdentityVersions),
		"private_data":                 cfg.PrivateData,
		"desktop_chat_compat":          cfg.DesktopChatCompat,
	}
}

func normalizeConfig(raw map[string]any, realm string) Config {
	cfg := defaultConfig(realm)
	if raw == nil {
		return cfg
	}
	cfg.Enabled = boolOrDefault(raw["enabled"], true)
	cfg.TimeoutSeconds = timeoutSecondsValue(
		raw["timeout_seconds"], defaultTimeoutSeconds, minTimeoutSeconds, maxTimeoutSeconds,
	)
	cfg.StreamTimeoutSeconds = timeoutSecondsValue(
		raw["stream_timeout_seconds"], defaultStreamTimeoutSeconds,
		minStreamTimeoutSeconds, maxStreamTimeoutSeconds,
	)
	cfg.BodyTimeoutSeconds = bodyTimeoutSecondsValue(raw["body_timeout_seconds"], defaultBodyTimeoutSeconds)
	cfg.BodyTimeoutByEffort = bodyTimeoutMapValue("body_timeout_by_effort", raw["body_timeout_by_effort"])
	cfg.BodyTimeoutByModel = bodyTimeoutMapValue("body_timeout_by_model", raw["body_timeout_by_model"])
	cfg.BodyTimeoutByModelEffort = bodyTimeoutMapValue("body_timeout_by_model_effort", raw["body_timeout_by_model_effort"])
	cfg.ModelsTTLSeconds = boundedFloat(
		raw["models_ttl_seconds"], defaultModelsTTLSeconds,
		minModelsTTLSeconds, maxModelsTTLSeconds,
	)
	cfg.MaxConcurrent = boundedInt(
		raw["max_concurrent"], defaultMaxConcurrent, minMaxConcurrent, maxMaxConcurrent,
	)
	cfg.AccountMaxConcurrent = accountMaxConcurrentValue(raw["account_max_concurrent"])
	cfg.AutoSwitchProduct = isTrue(raw["auto_switch_product"])
	cfg.CatalogRemoteEnabled = boolOrDefault(raw["catalog_remote_enabled"], true)
	cfg.RealmFallbackEnabled = isTrue(raw["realm_fallback_enabled"])
	cfg.RealmFallbackChain = realmFallbackChainValue(raw["realm_fallback_chain"])
	cfg.Restricted403RotateMax = boundedInt(raw["restricted_403_rotate_max"], 0, 0, 100)
	cfg.AutoSwitchProducts = autoSwitchProductsValue(raw["auto_switch_products"])
	if value, exists := raw["identity_versions"]; exists {
		cfg.IdentityVersions = versionsFromAny(value)
	}
	cfg.PrivateData = privateDataValue(raw["private_data"])
	cfg.DesktopChatCompat = isTrue(raw["desktop_chat_compat"])
	return cfg
}

func boolOrDefault(value any, def bool) bool {
	if boolean, ok := value.(bool); ok {
		return boolean
	}
	return def
}

func isTrue(value any) bool {
	enabled, ok := value.(bool)
	return ok && enabled
}

func privateDataValue(value any) string {
	if boolean, ok := value.(bool); ok {
		// v1 uses `raw.get("private_data") or "auto"`: True becomes "true",
		// while False is falsy and falls back to "auto".
		if boolean {
			return "true"
		}
		return "auto"
	}
	text := strings.ToLower(strings.TrimSpace(stringValue(value)))
	switch text {
	case "true", "false":
		return text
	default:
		return "auto"
	}
}

func autoSwitchProductsValue(value any) []string {
	out := make([]string, 0, len(defaultAutoSwitchProducts))
	seen := make(map[string]bool)
	add := func(text string) {
		if text != "workbuddy" && text != "vscode" && text != "cli" {
			return
		}
		if !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	switch values := value.(type) {
	case []any:
		for _, item := range values {
			add(strings.TrimSpace(stringValue(item)))
		}
	case []string:
		for _, item := range values {
			add(strings.TrimSpace(item))
		}
	case string:
		// v1 treats a non-list value as "use the default list".
		for _, item := range defaultAutoSwitchProducts {
			add(item)
		}
	case nil:
		for _, item := range defaultAutoSwitchProducts {
			add(item)
		}
	default:
		for _, item := range defaultAutoSwitchProducts {
			add(item)
		}
	}
	return out
}

// realmFallbackChainValue normalizes an ordered exit list. The provider's own
// realm is deliberately kept so the settings projection can round-trip a
// reverse chain; runtime target selection skips it. Invalid names are ignored
// and duplicates keep their first position. A string is accepted as a
// comma/whitespace-separated list for hand-edited settings.
func realmFallbackChainValue(value any) []string {
	var values []any
	switch typed := value.(type) {
	case []any:
		values = typed
	case []string:
		values = make([]any, 0, len(typed))
		for _, item := range typed {
			values = append(values, item)
		}
	case string:
		fields := strings.FieldsFunc(typed, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		})
		values = make([]any, 0, len(fields))
		for _, item := range fields {
			values = append(values, item)
		}
	default:
		return nil
	}

	out := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, item := range values {
		normalized, ok := normalizeFallbackRealm(stringValue(item))
		if !ok || seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func stringValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case int:
		return strconv.Itoa(v)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	default:
		return ""
	}
}

var bodyTimeoutMapKeys = []string{
	"body_timeout_by_effort",
	"body_timeout_by_model",
	"body_timeout_by_model_effort",
}

func cloneTimeoutMap(source map[string]int) map[string]int {
	out := make(map[string]int, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// BodyTimeoutConfigured reports whether streaming should switch from the
// legacy idle timeout to the resolved body timeout. A saved default 300 with
// no override maps keeps old installs on idle_timeout_seconds.
func (c Config) BodyTimeoutConfigured() bool {
	return c.BodyTimeoutSeconds != defaultBodyTimeoutSeconds ||
		len(c.BodyTimeoutByEffort) > 0 ||
		len(c.BodyTimeoutByModel) > 0 ||
		len(c.BodyTimeoutByModelEffort) > 0
}

// ResolveBodyTimeout returns the effective body timeout in seconds. Priority:
// model|effort > model > effort > global > 300. Model and effort matching is
// case-insensitive and model variants also try stripping -sg/-cn suffixes.
func (c Config) ResolveBodyTimeout(model, effort string) int {
	base := c.BodyTimeoutSeconds
	if base < minBodyTimeoutSeconds || base > maxBodyTimeoutSeconds {
		base = defaultBodyTimeoutSeconds
	}
	model = strings.TrimSpace(model)
	effort = strings.ToLower(strings.TrimSpace(effort))
	variants := []string{model}
	lower := strings.ToLower(model)
	for _, suffix := range []string{"-sg", "-cn"} {
		if strings.HasSuffix(lower, suffix) {
			variants = append(variants, model[:len(model)-len(suffix)])
		}
	}
	if effort != "" {
		for _, name := range variants {
			for key, value := range c.BodyTimeoutByModelEffort {
				parts := strings.SplitN(key, "|", 2)
				if len(parts) != 2 {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(parts[0]), name) &&
					strings.EqualFold(strings.TrimSpace(parts[1]), effort) {
					return value
				}
			}
		}
	}
	for _, name := range variants {
		for key, value := range c.BodyTimeoutByModel {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return value
			}
		}
	}
	if effort != "" {
		for key, value := range c.BodyTimeoutByEffort {
			if strings.EqualFold(strings.TrimSpace(key), effort) {
				return value
			}
		}
	}
	return base
}

func bodyTimeoutDuration(cfg Config, model, effort string) time.Duration {
	seconds := cfg.ResolveBodyTimeout(model, effort)
	if seconds < minBodyTimeoutSeconds || seconds > maxBodyTimeoutSeconds {
		seconds = defaultBodyTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

func validateBodyTimeoutSeconds(name string, value any) (int, error) {
	seconds, ok := strictWholeNumber(value)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer between 1 and 86400", name)
	}
	if seconds < minBodyTimeoutSeconds || seconds > maxBodyTimeoutSeconds {
		return 0, fmt.Errorf("%s must be between 1 and 86400", name)
	}
	return seconds, nil
}

func validateBodyTimeoutMap(name string, value any) (map[string]int, error) {
	entries, ok := bodyTimeoutMapEntries(value)
	if !ok {
		return nil, fmt.Errorf("%s must be an object", name)
	}
	out := make(map[string]int, len(entries))
	for key, raw := range entries {
		trimmed := strings.TrimSpace(key)
		if !bodyTimeoutMapKeyValid(name, trimmed) {
			if name == "body_timeout_by_model_effort" {
				return nil, fmt.Errorf("%s keys must be non-empty model|effort pairs", name)
			}
			return nil, fmt.Errorf("%s keys must be non-empty strings", name)
		}
		seconds, ok := strictWholeNumber(raw)
		if !ok {
			return nil, fmt.Errorf("%s[%q] must be an integer between 1 and 86400", name, key)
		}
		if seconds < minBodyTimeoutSeconds || seconds > maxBodyTimeoutSeconds {
			return nil, fmt.Errorf("%s[%q] must be between 1 and 86400", name, key)
		}
		out[trimmed] = seconds
	}
	return out, nil
}

func bodyTimeoutMapEntries(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		return typed, true
	case map[string]int:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = item
		}
		return out, true
	case map[string]float64:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func bodyTimeoutSecondsValue(value any, def int) int {
	seconds, ok := strictWholeNumber(value)
	if !ok {
		return def
	}
	if seconds < minBodyTimeoutSeconds {
		return minBodyTimeoutSeconds
	}
	if seconds > maxBodyTimeoutSeconds {
		return maxBodyTimeoutSeconds
	}
	return seconds
}

func bodyTimeoutMapValue(mapName string, value any) map[string]int {
	out := map[string]int{}
	entries, ok := bodyTimeoutMapEntries(value)
	if !ok {
		return out
	}
	for key, raw := range entries {
		name := strings.TrimSpace(key)
		if !bodyTimeoutMapKeyValid(mapName, name) {
			continue
		}
		seconds, ok := strictWholeNumber(raw)
		if !ok || seconds < minBodyTimeoutSeconds || seconds > maxBodyTimeoutSeconds {
			continue
		}
		out[name] = seconds
	}
	return out
}

func bodyTimeoutMapKeyValid(mapName, key string) bool {
	if strings.TrimSpace(key) == "" {
		return false
	}
	if mapName != "body_timeout_by_model_effort" {
		return true
	}
	parts := strings.Split(key, "|")
	if len(parts) != 2 {
		return false
	}
	return strings.TrimSpace(parts[0]) != "" && strings.TrimSpace(parts[1]) != ""
}

// strictWholeNumber accepts integer values and whole-valued finite numeric
// values (JSON may decode an integer as float64/json.Number), but rejects
// booleans, strings, fractions, NaN/Inf and non-numeric types.
func strictWholeNumber(value any) (int, bool) {
	switch typed := value.(type) {
	case bool, string, nil:
		return 0, false
	case int:
		return typed, true
	case int8:
		return int(typed), true
	case int16:
		return int(typed), true
	case int32:
		return int(typed), true
	case int64:
		if int64(int(typed)) != typed {
			return 0, false
		}
		return int(typed), true
	case uint:
		if uint64(typed) > uint64(^uint(0)>>1) {
			return 0, false
		}
		return int(typed), true
	case uint8:
		return int(typed), true
	case uint16:
		return int(typed), true
	case uint32:
		if uint64(typed) > uint64(^uint(0)>>1) {
			return 0, false
		}
		return int(typed), true
	case uint64:
		if typed > uint64(^uint(0)>>1) {
			return 0, false
		}
		return int(typed), true
	case json.Number:
		if number, err := typed.Int64(); err == nil {
			if int64(int(number)) != number {
				return 0, false
			}
			return int(number), true
		}
		number, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return wholeFloatToInt(number)
	case float64:
		return wholeFloatToInt(typed)
	case float32:
		return wholeFloatToInt(float64(typed))
	default:
		return 0, false
	}
}

func wholeFloatToInt(number float64) (int, bool) {
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < -9e18 || number > 9e18 {
		return 0, false
	}
	return int(number), true
}

// timeoutSecondsValue applies v1 upstream_config's type guard before clamping.
// Booleans, strings, and other non-numeric values use the default instead of
// being coerced (v1 Python bool is a subclass of int, but upstream_config
// explicitly rejects it). Unlike v1's integer-only reader, v2 accepts finite
// numeric values including fractional floats because the Config fields are
// float64; numeric strings are deliberately rejected rather than silently
// parsed.
func timeoutSecondsValue(value any, def, low, high float64) float64 {
	number, ok := timeoutNumericValue(value)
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

func timeoutNumericValue(value any) (float64, bool) {
	switch value.(type) {
	case bool, string, nil:
		return 0, false
	default:
		return numericValue(value)
	}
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

// accountMaxConcurrentValue follows v1's safe defaults: a boolean or
// non-number reads as 0 (unlimited), negative values clamp to 0, and oversized
// values clamp to 10 so a hand-edited value can never silently remove the cap.
func accountMaxConcurrentValue(value any) int {
	if _, isBoolean := value.(bool); isBoolean {
		return defaultAccountMaxConcurrent
	}
	number, ok := numericValue(value)
	if !ok {
		return defaultAccountMaxConcurrent
	}
	if number < float64(minAccountMaxConcurrent) {
		return minAccountMaxConcurrent
	}
	if number > float64(maxAccountMaxConcurrent) {
		return maxAccountMaxConcurrent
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
