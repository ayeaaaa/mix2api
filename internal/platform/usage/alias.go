package usage

import (
	"encoding/json"
	"sort"
	"strings"
)

// MaxStatsModelAliases caps the statistics alias table. The upstream panel
// uses the same limit so a pasted table cannot grow without bound.
const MaxStatsModelAliases = 200

// MaxStatsModelAliasLength caps one alias or target name.
const MaxStatsModelAliasLength = 200

// NormalizeStatsModelAliases keeps only usable {alias: canonical} pairs. Keys
// are lowercased and trimmed because the lookup is case-insensitive; targets
// keep their original spelling. Bad entries are dropped, matching v1.
func NormalizeStatsModelAliases(raw map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range raw {
		alias := strings.ToLower(strings.TrimSpace(key))
		target := strings.TrimSpace(value)
		if alias == "" || target == "" {
			continue
		}
		if len(alias) > MaxStatsModelAliasLength || len(target) > MaxStatsModelAliasLength {
			continue
		}
		out[alias] = target
		if len(out) >= MaxStatsModelAliases {
			break
		}
	}
	return out
}

// NormalizeStatsModelAliasesAny accepts the settings.json shape (map[string]any)
// and returns the normalized table. Non-object values mean "no aliases".
func NormalizeStatsModelAliasesAny(raw any) map[string]string {
	switch typed := raw.(type) {
	case map[string]string:
		return NormalizeStatsModelAliases(typed)
	case map[string]any:
		out := make(map[string]string, len(typed))
		for key, value := range typed {
			if text, ok := value.(string); ok {
				out[key] = text
			}
		}
		return NormalizeStatsModelAliases(out)
	default:
		return map[string]string{}
	}
}

// statsAliasTable returns the live alias table once per fold. The function
// form lets the panel's saved settings take effect without a restart.
func (s *Service) statsAliasTable() map[string]string {
	if s == nil {
		return nil
	}
	if s.StatsModelAliasesFunc != nil {
		return NormalizeStatsModelAliases(s.StatsModelAliasesFunc())
	}
	return NormalizeStatsModelAliases(s.StatsModelAliases)
}

// statsAliasesFingerprint is stable across map iteration order and empty for
// the default table, so checkpoints written before aliases existed stay valid.
func statsAliasesFingerprint(table map[string]string) string {
	if len(table) == 0 {
		return ""
	}
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([][2]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, [2]string{key, table[key]})
	}
	encoded, err := json.Marshal(pairs)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func (s *Service) statsAliasesFingerprint() string {
	return statsAliasesFingerprint(s.statsAliasTable())
}

// canonicalModelWith folds one model id through the statistics alias table.
// Routing, log rows and billing never call this.
func canonicalModelWith(table map[string]string, model string) string {
	if model == "" || len(table) == 0 {
		return model
	}
	if target, ok := table[strings.ToLower(strings.TrimSpace(model))]; ok {
		return target
	}
	return model
}

// cacheStatsFingerprintOK rejects checkpoints built with another alias table.
// A checkpoint without the field is only valid while aliases stay empty, so
// turning aliases on never reuses pre-alias aggregates.
func (s *Service) cacheStatsFingerprintOK(entry map[string]any) bool {
	fingerprint := s.statsAliasesFingerprint()
	value, ok := entry["stats_fp"]
	if !ok {
		return fingerprint == ""
	}
	text, ok := value.(string)
	return ok && text == CacheFingerprint(fingerprint)
}
