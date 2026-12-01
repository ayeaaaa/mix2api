package workbuddy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// 11-128 / "unapproved channel" rescue. The upstream rejects some client
// system prompts and tool descriptions even though the same conversation
// succeeds after the gateway rewrites them. The rescue runs inside one
// account's request slot, with its own stage budget, so it never consumes
// failover attempts or records account errors.
const (
	rescueStageSplit   = 1 // split_system: fold system text into the first user turn
	rescueStageStrip   = 2 // strip_system: drop client system text, keep one neutral system
	rescueStageNeutral = 3 // neutral_minimal: stage 2 plus shortened tool descriptions

	rescueNeutralSystemPrompt = "You are a helpful AI assistant."
	rescueContextPrefix       = "[Context]\n"
	rescueToolDescriptionMax  = 120
	rescueCacheTTL            = 30 * time.Minute
	rescueCacheMaxEntries     = 1024
)

type rescueCacheEntry struct {
	stage int
	at    time.Time
}

var rescueCache = struct {
	sync.Mutex
	entries map[string]rescueCacheEntry
}{
	entries: make(map[string]rescueCacheEntry),
}

// resetRescueCache clears the fingerprint cache (same-package tests).
func resetRescueCache() {
	rescueCache.Lock()
	rescueCache.entries = make(map[string]rescueCacheEntry)
	rescueCache.Unlock()
}

func rescueCacheGet(key string) (int, bool) {
	if key == "" {
		return 0, false
	}
	rescueCache.Lock()
	defer rescueCache.Unlock()
	entry, ok := rescueCache.entries[key]
	if !ok {
		return 0, false
	}
	if time.Since(entry.at) > rescueCacheTTL {
		delete(rescueCache.entries, key)
		return 0, false
	}
	return entry.stage, true
}

func rescueCachePut(key string, stage int) {
	if key == "" || stage < rescueStageSplit || stage > rescueStageNeutral {
		return
	}
	rescueCache.Lock()
	defer rescueCache.Unlock()
	if len(rescueCache.entries) >= rescueCacheMaxEntries {
		for existing, entry := range rescueCache.entries {
			if time.Since(entry.at) > rescueCacheTTL {
				delete(rescueCache.entries, existing)
			}
		}
		// Still full: drop one arbitrary entry so the map stays bounded.
		for existing := range rescueCache.entries {
			if len(rescueCache.entries) < rescueCacheMaxEntries {
				break
			}
			delete(rescueCache.entries, existing)
		}
	}
	rescueCache.entries[key] = rescueCacheEntry{stage: stage, at: time.Now()}
}

func rescueCacheDelete(key string) {
	if key == "" {
		return
	}
	rescueCache.Lock()
	delete(rescueCache.entries, key)
	rescueCache.Unlock()
}

// rescueKey fingerprints the inputs the rescue stages rewrite. Empty system
// and tools still participate so a prompt-mode change cannot reuse a stale
// stage.
func rescueKey(realm, model, promptMode string, messages []any, tools any) string {
	material := []any{
		realm,
		model,
		promptMode,
		rescueSystemBlob(messages),
		rescueToolsBlob(tools),
	}
	raw, _ := json.Marshal(material)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func rescueSystemBlob(messages []any) string {
	chunks := make([]string, 0, 2)
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(metaText(message["role"])))
		if role != "system" && role != "developer" {
			continue
		}
		if text := rescueContentText(message["content"]); text != "" {
			chunks = append(chunks, text)
		}
	}
	return strings.Join(chunks, "\n\n")
}

func rescueToolsBlob(tools any) string {
	if tools == nil {
		return ""
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return ""
	}
	return string(raw)
}

// rescueContentText flattens a message content value into deterministic text.
func rescueContentText(content any) string {
	switch typed := content.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			switch part := item.(type) {
			case string:
				parts = append(parts, part)
			case map[string]any:
				if text, ok := part["text"].(string); ok {
					parts = append(parts, text)
					continue
				}
				encoded, _ := json.Marshal(part)
				parts = append(parts, string(encoded))
			default:
				encoded, _ := json.Marshal(part)
				parts = append(parts, string(encoded))
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		encoded, _ := json.Marshal(typed)
		return string(encoded)
	default:
		encoded, _ := json.Marshal(typed)
		return string(encoded)
	}
}

// rescueApply returns a deep copy of body rewritten for one stage. The input
// body is never mutated: the caller keeps the original for the next account
// attempt and for the fallback retry.
func rescueApply(body map[string]any, stage int) map[string]any {
	if body == nil || stage < rescueStageSplit || stage > rescueStageNeutral {
		return cloneMap(body)
	}
	out, _ := cloneJSONValue(body).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	messages, _ := out["messages"].([]any)
	out["messages"] = rescueMessages(messages, stage)
	if stage == rescueStageNeutral {
		if tools, exists := out["tools"]; exists {
			out["tools"] = rescueTools(tools)
		}
	}
	return out
}

func rescueMessages(messages []any, stage int) []any {
	if len(messages) == 0 {
		return []any{map[string]any{"role": "system", "content": rescueNeutralSystemPrompt}}
	}
	context := ""
	if stage == rescueStageSplit {
		context = rescueSystemBlob(messages)
	}
	out := make([]any, 0, len(messages)+1)
	insertedSystem := false
	userPrefixed := false
	userStripped := false
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		role := strings.ToLower(strings.TrimSpace(metaText(message["role"])))
		if role == "system" || role == "developer" {
			if !insertedSystem {
				out = append(out, map[string]any{"role": "system", "content": rescueNeutralSystemPrompt})
				insertedSystem = true
			}
			continue
		}
		if stage == rescueStageNeutral && !userStripped && role == "user" {
			message = rescueStripContext(message)
			userStripped = true
		}
		if stage == rescueStageSplit && !userPrefixed && role == "user" {
			message = rescuePrependContext(message, context)
			userPrefixed = true
		}
		out = append(out, message)
	}
	if !insertedSystem {
		out = append([]any{map[string]any{"role": "system", "content": rescueNeutralSystemPrompt}}, out...)
	}
	return out
}

func rescuePrependContext(message map[string]any, context string) map[string]any {
	context = strings.TrimSpace(context)
	if context == "" {
		return message
	}
	prefix := rescueContextPrefix + context + "\n\n"
	copied := cloneMap(message)
	switch content := copied["content"].(type) {
	case string:
		copied["content"] = prefix + content
	case []any:
		parts := make([]any, 0, len(content)+1)
		parts = append(parts, map[string]any{"type": "text", "text": prefix})
		parts = append(parts, content...)
		copied["content"] = parts
	default:
		if content == nil {
			copied["content"] = strings.TrimSuffix(prefix, "\n\n")
		} else {
			copied["content"] = prefix + rescueContentText(content)
		}
	}
	return copied
}

func rescueStripContext(message map[string]any) map[string]any {
	copied := cloneMap(message)
	switch content := copied["content"].(type) {
	case string:
		if strings.HasPrefix(content, rescueContextPrefix) {
			if index := strings.Index(content, "\n\n"); index >= 0 {
				copied["content"] = content[index+2:]
			}
		}
	case []any:
		if len(content) > 0 {
			if first, ok := content[0].(map[string]any); ok {
				text, _ := first["text"].(string)
				if strings.HasPrefix(text, rescueContextPrefix) {
					rest := strings.TrimPrefix(text, rescueContextPrefix)
					if index := strings.Index(rest, "\n\n"); index >= 0 {
						rest = rest[index+2:]
					}
					parts := make([]any, 0, len(content))
					if rest != "" {
						copiedFirst := cloneMap(first)
						copiedFirst["text"] = rest
						parts = append(parts, copiedFirst)
					}
					parts = append(parts, content[1:]...)
					copied["content"] = parts
				}
			}
		}
	}
	return copied
}

func rescueTools(tools any) any {
	list, ok := tools.([]any)
	if !ok {
		return tools
	}
	out := make([]any, 0, len(list))
	for _, raw := range list {
		tool, ok := raw.(map[string]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		copied := cloneMap(tool)
		if function, ok := copied["function"].(map[string]any); ok {
			patched := cloneMap(function)
			patched["description"] = rescueTruncateDescription(patched["description"])
			copied["function"] = patched
		} else {
			copied["description"] = rescueTruncateDescription(copied["description"])
		}
		out = append(out, copied)
	}
	return out
}

func rescueTruncateDescription(value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	runes := []rune(text)
	if len(runes) <= rescueToolDescriptionMax {
		return text
	}
	return string(runes[:rescueToolDescriptionMax]) + "..."
}

// rescueableError reports whether err is the upstream's 11-128 /
// unapproved-channel rejection, for either the 400 or 403 wire status.
func rescueableError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	if apiErr.Kind != KindInvalid && apiErr.Kind != KindContentRejected {
		return false
	}
	if apiErr.Rescueable {
		return true
	}
	message := strings.ToLower(apiErr.SafeMessage())
	return strings.Contains(message, "11-128") || strings.Contains(message, "unapproved channel")
}

// chatBodyHasRescueMarker scans the raw upstream error body for the rescue
// markers. The human message field often carries a localized sentence, so the
// JSON code field is the reliable signal.
func chatBodyHasRescueMarker(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "11-128") || strings.Contains(lower, "unapproved channel")
}

// promptModeFromSettings reads the panel's prompt mode. Only custom/append
// are meaningful here; anything else (including a missing or malformed
// section) is passthrough, matching the API layer's fail-open default.
func promptModeFromSettings(settings map[string]any) string {
	raw, _ := settings["prompt"].(map[string]any)
	if raw == nil {
		return "passthrough"
	}
	value, _ := raw["mode"].(string)
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "custom":
		return "custom"
	case "append":
		return "append"
	default:
		return "passthrough"
	}
}
