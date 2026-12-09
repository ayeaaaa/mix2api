package workbuddy

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	historyScrubMinSegments     = 8
	historyScrubMinRepeats      = 8
	historyScrubMinSegmentRunes = 4
	historyScrubMaxSegmentRunes = 80
	historyScrubRepeatRatio     = 0.4
)

type historySegment struct {
	text string
	sep  string
}

// scrubRepeatedHistory collapses short repeated sentences in assistant history.
// User/tool messages are never touched, and tool_calls stay intact. The caller
// opts in through settings; the detector is deliberately conservative so normal
// lists and repeated code are not rewritten.
func scrubRepeatedHistory(messages []any) ([]any, bool) {
	if len(messages) == 0 {
		return messages, false
	}
	out := make([]any, len(messages))
	changed := false
	for index, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok || !strings.EqualFold(strings.TrimSpace(metaText(message["role"])), "assistant") {
			out[index] = raw
			continue
		}
		copied := cloneMap(message)
		if content, ok := copied["content"]; ok {
			if next, ok := scrubHistoryContent(content); ok {
				copied["content"] = next
				changed = true
			}
		}
		for _, key := range []string{"reasoning_content", "reasoning"} {
			text, ok := copied[key].(string)
			if !ok {
				continue
			}
			if next, ok := scrubRepeatedText(text); ok {
				copied[key] = next
				changed = true
			}
		}
		out[index] = copied
	}
	if !changed {
		return messages, false
	}
	return out, true
}

func scrubHistoryContent(content any) (any, bool) {
	switch typed := content.(type) {
	case string:
		return scrubRepeatedText(typed)
	case []any:
		out := make([]any, len(typed))
		changed := false
		for index, raw := range typed {
			part, ok := raw.(map[string]any)
			if !ok {
				out[index] = raw
				continue
			}
			text, ok := part["text"].(string)
			if !ok {
				out[index] = raw
				continue
			}
			next, ok := scrubRepeatedText(text)
			if !ok {
				out[index] = raw
				continue
			}
			copied := cloneMap(part)
			copied["text"] = next
			out[index] = copied
			changed = true
		}
		if changed {
			return out, true
		}
	}
	return content, false
}

func scrubRepeatedText(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.Contains(text, "```") || json.Valid([]byte(trimmed)) {
		return text, false
	}
	segments, tail := splitHistorySegments(text)
	counts := make(map[string]int)
	total := 0
	for _, segment := range segments {
		normalized := normalizeHistorySegment(segment.text)
		if !historySegmentCounts(normalized) {
			continue
		}
		total++
		counts[normalized]++
	}
	if total < historyScrubMinSegments {
		return text, false
	}
	maxCount := 0
	duplicates := 0
	for _, count := range counts {
		if count > maxCount {
			maxCount = count
		}
		if count > 1 {
			duplicates++
		}
	}
	if maxCount < historyScrubMinRepeats &&
		float64(duplicates)/float64(total) < historyScrubRepeatRatio {
		return text, false
	}

	var out strings.Builder
	seen := make(map[string]bool)
	removed := false
	for _, segment := range segments {
		normalized := normalizeHistorySegment(segment.text)
		if historySegmentCounts(normalized) {
			if seen[normalized] {
				removed = true
				continue
			}
			seen[normalized] = true
		}
		out.WriteString(segment.text)
		out.WriteString(segment.sep)
	}
	out.WriteString(tail)
	if !removed {
		return text, false
	}
	return out.String(), true
}

func splitHistorySegments(text string) ([]historySegment, string) {
	segments := make([]historySegment, 0, 8)
	var current strings.Builder
	for _, r := range text {
		if isHistorySeparator(r) {
			segments = append(segments, historySegment{text: current.String(), sep: string(r)})
			current.Reset()
			continue
		}
		current.WriteRune(r)
	}
	return segments, current.String()
}

func isHistorySeparator(r rune) bool {
	switch r {
	case ';', '；', '。', '.', '!', '?', '！', '？', '\n':
		return true
	default:
		return false
	}
}

func normalizeHistorySegment(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(text)), " "))
}

func historySegmentCounts(normalized string) bool {
	if normalized == "" {
		return false
	}
	runes := utf8.RuneCountInString(normalized)
	return runes >= historyScrubMinSegmentRunes && runes <= historyScrubMaxSegmentRunes
}
