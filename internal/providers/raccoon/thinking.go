package raccoon

import (
	"encoding/json"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func isRaccoonOffLevel(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "none", "disabled", "false":
		return true
	}
	return false
}

// raccoonThinkingSpec resolves the model's can_disable and raw levels from the
// selected account's catalog, the shared catalog, then the known fallback set.
func (p *Pool) raccoonThinkingSpec(account *Account, model string) (bool, []string) {
	key := strings.ToLower(strings.TrimSpace(model))
	canDisable := !raccoonNoDisableModels[key]
	rawLevels := []string{}
	inspect := func(models []providers.Model) bool {
		foundMeta := false
		for _, item := range models {
			id, _ := item["id"].(string)
			if strings.ToLower(strings.TrimSpace(id)) != key {
				continue
			}
			if value, ok := item["reasoning_can_disable"].(bool); ok {
				canDisable = value
				foundMeta = true
			}
			if levels := catalogStringList(item["reasoning_raw_levels"]); len(levels) > 0 {
				rawLevels = make([]string, 0, len(levels))
				for _, level := range levels {
					rawLevels = append(rawLevels, strings.ToLower(strings.TrimSpace(level)))
				}
				foundMeta = true
			}
			break
		}
		return foundMeta
	}
	if account != nil {
		account.mu.Lock()
		models := cloneModels(account.Models)
		account.mu.Unlock()
		if inspect(models) {
			return canDisable, rawLevels
		}
	}
	if p != nil {
		p.catalogMu.Lock()
		shared := cloneModels(p.catalog.models)
		p.catalogMu.Unlock()
		inspect(shared)
	}
	return canDisable, rawLevels
}

func rawJSONString(value json.RawMessage) (string, bool) {
	if len(value) == 0 {
		return "", false
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return "", false
	}
	return text, true
}

// applyRaccoonThinkingLevel maps standard reasoning_effort / reasoning /
// thinking fields (or an explicit raccoon_thinking_level) to the private
// raccoon_thinking_level field, including the high -> level_4 and max ->
// level_5 mapping for catalogs exposing both levels. Models whose catalog
// marks can_disable=false fall back to their lowest non-off level instead of
// forwarding off/none/disabled.
func (p *Pool) applyRaccoonThinkingLevel(account *Account, model string, body map[string]json.RawMessage) {
	if body == nil {
		return
	}
	canDisable, rawLevels := p.raccoonThinkingSpec(account, model)
	explicit := false
	if raw, exists := body["raccoon_thinking_level"]; exists {
		if text, ok := rawJSONString(raw); ok {
			trimmed := strings.TrimSpace(text)
			if trimmed != "" {
				if isRaccoonOffLevel(trimmed) && !canDisable {
					body["raccoon_thinking_level"] = mustRawJSON(lowestRaccoonThinkingLevel(rawLevels))
				} else {
					body["raccoon_thinking_level"] = mustRawJSON(trimmed)
				}
				explicit = true
			} else {
				delete(body, "raccoon_thinking_level")
			}
		} else {
			delete(body, "raccoon_thinking_level")
		}
	}
	if !explicit {
		effort := ""
		if text, ok := rawJSONString(body["reasoning_effort"]); ok {
			effort = strings.TrimSpace(text)
		}
		if effort == "" {
			if text, ok := rawJSONString(body["reasoningEffort"]); ok {
				effort = strings.TrimSpace(text)
			}
		}
		if effort == "" {
			if raw, ok := body["reasoning"]; ok {
				var nested map[string]any
				if json.Unmarshal(raw, &nested) == nil {
					if text, ok := nested["effort"].(string); ok {
						effort = strings.TrimSpace(text)
					}
				}
			}
		}
		if effort == "" {
			if raw, ok := body["thinking"]; ok {
				var nested map[string]any
				if json.Unmarshal(raw, &nested) == nil {
					if text, ok := nested["type"].(string); ok {
						switch strings.ToLower(strings.TrimSpace(text)) {
						case "disabled":
							effort = "off"
						case "enabled":
							effort = "medium"
						}
					}
				}
			}
		}
		if effort != "" {
			key := strings.ToLower(strings.TrimSpace(effort))
			mapped := ""
			if key == "high" && containsCatalogTag(rawLevels, "level_4") && containsCatalogTag(rawLevels, "level_5") {
				mapped = "level_4"
			} else {
				mapped = raccoonEffortToLevel[key]
			}
			if mapped != "" {
				if mapped == "off" && !canDisable {
					mapped = lowestRaccoonThinkingLevel(rawLevels)
				}
				body["raccoon_thinking_level"] = mustRawJSON(mapped)
			}
		}
	}
	for _, key := range []string{"reasoning_effort", "reasoningEffort", "reasoning", "thinking"} {
		delete(body, key)
	}
}
