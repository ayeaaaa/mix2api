package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// isLegacyCompletionsPath matches only the legacy text-completions aliases.
// /v1/chat/completions must keep the Chat Completions contract.
func isLegacyCompletionsPath(path string) bool {
	return path == "/completions" || path == "/v1/completions"
}

// legacyPromptMessages converts the legacy Completions `prompt` field into one
// user chat message. A string is used verbatim; an array of strings is joined
// with newlines. Token arrays are not tokenized by this gateway and are
// rejected instead of being guessed.
func legacyPromptMessages(raw json.RawMessage) ([]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New("prompt must be a string or array of strings")
	}
	var content string
	switch typed := value.(type) {
	case string:
		content = typed
	case []any:
		if len(typed) == 0 {
			return nil, errors.New("prompt is empty")
		}
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, errors.New("prompt must be a string or array of strings")
			}
			parts = append(parts, text)
		}
		content = strings.Join(parts, "\n")
	default:
		return nil, errors.New("prompt must be a string or array of strings")
	}
	encoded, err := json.Marshal(map[string]any{"role": "user", "content": content})
	if err != nil {
		return nil, errors.New("prompt is invalid")
	}
	return []json.RawMessage{encoded}, nil
}

// stripCompatibilityRequestFields removes request fields accepted as
// compatibility hints but never implemented as gateway persistence or cache
// state. Keeping them out of the provider payload protects upstreams that
// reject unknown Chat fields.
func stripCompatibilityRequestFields(payload map[string]json.RawMessage) {
	if payload == nil {
		return
	}
	delete(payload, "store")
	delete(payload, "prompt_cache_retention")
	delete(payload, "client_metadata")
}

// passiveServerToolTypes are client-declared server tools with no gateway
// executor when the optional WebTools service is absent/inactive. They are
// dropped instead of being forwarded to Chat upstreams that reject them.
var passiveServerToolTypes = map[string]bool{
	"web_search":                    true,
	"web_search_preview":            true,
	"web_search_preview_2025_03_11": true,
	"web_fetch":                     true,
}

func isPassiveServerToolType(value string) bool {
	return passiveServerToolTypes[strings.ToLower(strings.TrimSpace(value))]
}

func passiveToolChoiceValue(value any) bool {
	switch typed := value.(type) {
	case string:
		return isPassiveServerToolType(typed)
	case map[string]any:
		return isPassiveServerToolType(stringValue(typed["type"]))
	default:
		return false
	}
}

// stripPassiveChatServerTools removes passive server-tool declarations from a
// Chat payload while preserving ordinary function tools. It is called only
// after the optional local WebTools executor has declined the request.
func stripPassiveChatServerTools(payload map[string]json.RawMessage) {
	if payload == nil {
		return
	}
	raw, exists := payload["tools"]
	if !exists {
		return
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return
	}
	kept := make([]json.RawMessage, 0, len(tools))
	removed := false
	for _, item := range tools {
		var object map[string]json.RawMessage
		if json.Unmarshal(item, &object) == nil {
			var kind string
			if rawType, ok := object["type"]; ok {
				_ = json.Unmarshal(rawType, &kind)
			}
			if isPassiveServerToolType(kind) {
				removed = true
				continue
			}
		}
		kept = append(kept, item)
	}
	if !removed {
		return
	}
	if len(kept) == 0 {
		delete(payload, "tools")
		delete(payload, "tool_choice")
		return
	}
	if encoded, err := json.Marshal(kept); err == nil {
		payload["tools"] = encoded
	}
	if rawChoice, ok := payload["tool_choice"]; ok {
		var choice any
		decoder := json.NewDecoder(bytes.NewReader(rawChoice))
		decoder.UseNumber()
		if decoder.Decode(&choice) == nil && passiveToolChoiceValue(choice) {
			delete(payload, "tool_choice")
		}
	}
}

func legacyCompletionID(id string) string {
	if id == "" {
		return randomChatID("cmpl-")
	}
	if strings.HasPrefix(id, "chatcmpl-") {
		return "cmpl-" + strings.TrimPrefix(id, "chatcmpl-")
	}
	if strings.HasPrefix(id, "chatcmpl") {
		return "cmpl" + strings.TrimPrefix(id, "chatcmpl")
	}
	return id
}

// legacyCompletionFromChat rewrites one aggregated chat.completion into the
// legacy text_completion envelope: choices[].text instead of message.
func legacyCompletionFromChat(completion map[string]any) map[string]any {
	if completion == nil {
		return nil
	}
	rawChoices, _ := completion["choices"].([]any)
	choices := make([]any, 0, len(rawChoices))
	for position, rawChoice := range rawChoices {
		choice, _ := rawChoice.(map[string]any)
		text := ""
		if message, ok := choice["message"].(map[string]any); ok {
			text = contentAsText(message["content"])
		}
		finish := any("stop")
		if value, exists := choice["finish_reason"]; exists && value != nil {
			finish = value
		}
		index := position
		if value, ok := intValue(choice["index"]); ok {
			index = value
		}
		choices = append(choices, map[string]any{
			"text":          text,
			"index":         index,
			"logprobs":      nil,
			"finish_reason": finish,
		})
	}
	created := any(time.Now().Unix())
	if value, exists := completion["created"]; exists && value != nil {
		created = value
	}
	legacy := map[string]any{
		"id":      legacyCompletionID(stringValue(completion["id"])),
		"object":  "text_completion",
		"created": created,
		"model":   completion["model"],
		"choices": choices,
	}
	if usage, exists := completion["usage"]; exists && usage != nil {
		legacy["usage"] = usage
	}
	if fingerprint, exists := completion["system_fingerprint"]; exists && fingerprint != nil {
		legacy["system_fingerprint"] = fingerprint
	}
	return legacy
}

// legacyCompletionStreamFrame rewrites one normalized chat.completion.chunk SSE
// frame into a legacy text_completion chunk. Empty role-only chunks are
// dropped; error frames and non-chunk payloads pass through unchanged.
func legacyCompletionStreamFrame(frame []byte) []byte {
	if len(frame) == 0 {
		return frame
	}
	data := ssePayload(frame)
	if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "[DONE]" {
		return frame
	}
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.UseNumber()
	var chunk map[string]any
	if err := decoder.Decode(&chunk); err != nil || chunk == nil {
		return frame
	}
	if chunk["error"] != nil {
		return frame
	}
	rawChoices, ok := chunk["choices"].([]any)
	if !ok {
		return frame
	}
	usage, hasUsage := chunk["usage"]
	hasUsage = hasUsage && usage != nil
	choices := make([]any, 0, len(rawChoices))
	meaningful := false
	for position, rawChoice := range rawChoices {
		choice, _ := rawChoice.(map[string]any)
		if choice == nil {
			continue
		}
		text := ""
		if delta, ok := choice["delta"].(map[string]any); ok {
			if piece, ok := delta["content"].(string); ok {
				text = piece
			}
		} else if message, ok := choice["message"].(map[string]any); ok {
			text = contentAsText(message["content"])
		}
		if existing, ok := choice["text"].(string); ok && existing != "" {
			text = existing
		}
		index := position
		if value, ok := intValue(choice["index"]); ok {
			index = value
		}
		var finish any
		if value, exists := choice["finish_reason"]; exists {
			finish = value
		}
		if strings.TrimSpace(stringValue(finish)) != "" {
			meaningful = true
		}
		if text != "" {
			meaningful = true
		}
		var logprobs any
		if value, exists := choice["logprobs"]; exists {
			logprobs = value
		}
		choices = append(choices, map[string]any{
			"text":          text,
			"index":         index,
			"logprobs":      logprobs,
			"finish_reason": finish,
		})
	}
	if !meaningful && !hasUsage {
		return nil
	}
	created := any(time.Now().Unix())
	if value, exists := chunk["created"]; exists && value != nil {
		created = value
	}
	payload := map[string]any{
		"id":      legacyCompletionID(stringValue(chunk["id"])),
		"object":  "text_completion",
		"created": created,
		"choices": choices,
	}
	if model, exists := chunk["model"]; exists && model != nil {
		payload["model"] = model
	}
	if hasUsage {
		payload["usage"] = usage
	}
	if fingerprint, exists := chunk["system_fingerprint"]; exists && fingerprint != nil {
		payload["system_fingerprint"] = fingerprint
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return frame
	}
	return []byte("data: " + string(encoded) + "\n\n")
}
