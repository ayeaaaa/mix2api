package workbuddy

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// modelPromotion is one active modelPromotions[] discount from /v3/config.
// The desktop app uses this table for the "Free now" badges on models whose
// list price has not been replaced in models[] yet. The catalog only needs the
// effective credit value; badge copy is presentation.
type modelPromotion struct {
	Credits  string
	Priority int64
}

// applyActiveModelPromotions overlays active upstream promotions on the
// merged catalogue. It is applied after mergeCatalog because the bundled
// snapshot can carry an older paid price and mergeCatalog deliberately keeps
// that price over a live x0.00 placeholder (v1 issue #774). An explicit active
// promotion is the evidence that the zero is intentional, not a placeholder.
func applyActiveModelPromotions(entries []catalogEntry, payload map[string]any, now time.Time) []catalogEntry {
	promotions := activeModelPromotions(payload, now)
	if len(promotions) == 0 {
		return entries
	}
	for i := range entries {
		promotion, ok := promotions[entries[i].ID]
		if !ok {
			continue
		}
		if entries[i].Meta == nil {
			entries[i].Meta = map[string]any{}
		}
		entries[i].Meta["credits"] = promotion.Credits
	}
	return entries
}

// activeModelPromotions returns the strongest active promotion for each model
// at now. A payload without modelPromotions or a malformed entry is ignored.
func activeModelPromotions(payload map[string]any, now time.Time) map[string]modelPromotion {
	if payload == nil {
		return nil
	}
	root := payload
	if data, ok := payload["data"].(map[string]any); ok {
		root = data
	}
	rawEntries, ok := anyList(root["modelPromotions"])
	if !ok {
		return nil
	}
	out := make(map[string]modelPromotion)
	for _, raw := range rawEntries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if enabled, ok := entry["enabled"].(bool); ok && !enabled {
			continue
		}
		if !promotionActive(entry["schedule"], now) {
			continue
		}
		discount, ok := metaMap(entry["discount"])
		if !ok {
			continue
		}
		credits, ok := promotionCredits(discount)
		if !ok {
			continue
		}
		priority := metaInt(entry["priority"])
		modelIDs, ok := anyList(entry["modelIds"])
		if !ok {
			continue
		}
		for _, rawModelID := range modelIDs {
			modelID := strings.TrimSpace(metaText(rawModelID))
			if modelID == "" {
				continue
			}
			if existing, exists := out[modelID]; exists && existing.Priority > priority {
				continue
			}
			out[modelID] = modelPromotion{Credits: credits, Priority: priority}
		}
	}
	return out
}

func promotionActive(raw any, now time.Time) bool {
	schedule, ok := metaMap(raw)
	if !ok {
		return true
	}
	location := time.UTC
	if name := strings.TrimSpace(metaText(schedule["timezone"])); name != "" {
		if loaded, err := time.LoadLocation(name); err == nil {
			location = loaded
		}
	}
	if from, ok := parsePromotionTime(schedule["validFrom"], location); ok && now.Before(from) {
		return false
	}
	if until, ok := parsePromotionTime(schedule["validUntil"], location); ok && !now.Before(until) {
		return false
	}
	return true
}

func parsePromotionTime(raw any, location *time.Location) (time.Time, bool) {
	text := strings.TrimSpace(metaText(raw))
	if text == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339, text); err == nil {
		return parsed, true
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.ParseInLocation(layout, text, location); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func promotionCredits(discount map[string]any) (string, bool) {
	if mode := strings.ToLower(strings.TrimSpace(metaText(discount["displayMode"]))); mode != "" && mode != "replace" {
		return "", false
	}
	if factor, ok := numberValue(discount["factor"]); ok && factor == 0 {
		return "x0.00", true
	}
	raw := strings.ToLower(strings.TrimSpace(metaText(discount["discountedCredits"])))
	raw = strings.TrimPrefix(raw, "x")
	raw = strings.TrimSuffix(raw, "x")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return "", false
	}
	if value == 0 {
		return "x0.00", true
	}
	return "x" + raw, true
}
