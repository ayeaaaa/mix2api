package codearts

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	codeArtsModerationCodeFull = "InferHub.ModelArts.81011.403"
	codeArtsModerationCode     = "81011"
	codeArtsModerationMessage  = "CodeArts content blocked by upstream moderation"
)

// moderationCodeMatches accepts only the exact moderation codes the upstream
// uses. Similar strings such as "1810112" or "81011.403" stay ordinary errors.
func moderationCodeMatches(value any) bool {
	switch typed := value.(type) {
	case string:
		text := strings.TrimSpace(typed)
		return text == codeArtsModerationCodeFull || text == codeArtsModerationCode
	case json.Number:
		if number, err := typed.Int64(); err == nil && number == 81011 {
			return true
		}
		if number, err := typed.Float64(); err == nil && number == 81011 {
			return true
		}
	case float64:
		return typed == 81011
	case float32:
		return typed == 81011
	case int:
		return typed == 81011
	case int64:
		return typed == 81011
	}
	return false
}

func moderationCodeFromPayload(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	envelopes := []map[string]any{payload}
	if nested, ok := payload["error"].(map[string]any); ok && nested != nil {
		envelopes = append(envelopes, nested)
	}
	for _, envelope := range envelopes {
		for _, key := range []string{"error_code", "code"} {
			if value, ok := envelope[key]; ok && moderationCodeMatches(value) {
				return true
			}
		}
	}
	return false
}

func moderationCodeFromRaw(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return false
	}
	return moderationCodeFromPayload(payload)
}

func newContentBlockedError(auth Auth) *APIError {
	apiErr := newChatError(KindContentBlocked, http.StatusForbidden, codeArtsModerationMessage, auth)
	apiErr.Code = codeArtsModerationCode
	return apiErr
}

func isCodeArtsContentBlocked(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr != nil && apiErr.Kind == KindContentBlocked
}
