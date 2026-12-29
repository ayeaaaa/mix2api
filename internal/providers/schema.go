package providers

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var schemaNumericKeys = []string{
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
	"multipleOf", "minLength", "maxLength", "minItems", "maxItems",
	"minProperties", "maxProperties",
}

var schemaBooleanKeys = []string{"uniqueItems", "deprecated", "readOnly", "writeOnly"}
var schemaStringKeys = []string{"description", "title", "format", "pattern"}

// HardenSchemaKeywords coerces the keyword value shapes that the upstream Go
// validator rejects with code 11129. The existing schema normalizers repair
// type/properties/required/items; this final pass handles numeric and boolean
// strings, string keywords, enum/examples lists, additionalProperties, and
// null-valued keywords. It is idempotent.
func HardenSchemaKeywords(schema map[string]any) {
	if schema == nil {
		return
	}
	for _, key := range schemaNumericKeys {
		if value, ok := schema[key]; ok {
			if number, valid := schemaNumber(value); valid {
				schema[key] = number
			} else {
				delete(schema, key)
			}
		}
	}
	for _, key := range schemaBooleanKeys {
		if value, ok := schema[key]; ok {
			if flag, valid := schemaBool(value); valid {
				schema[key] = flag
			} else {
				delete(schema, key)
			}
		}
	}
	for _, key := range schemaStringKeys {
		value, ok := schema[key]
		if !ok {
			continue
		}
		if value == nil {
			delete(schema, key)
		} else if _, ok := value.(string); !ok {
			schema[key] = fmt.Sprint(value)
		}
	}
	if value, ok := schema["pattern"]; ok {
		text, isString := value.(string)
		if !isString {
			text = fmt.Sprint(value)
		}
		if normalized, valid := NormalizeSchemaPattern(text); valid {
			schema["pattern"] = normalized
		} else {
			delete(schema, "pattern")
		}
	}
	if value, ok := schema["additionalProperties"]; ok {
		if nested, ok := value.(map[string]any); ok {
			HardenSchemaKeywords(nested)
		} else if flag, valid := schemaBool(value); valid {
			schema["additionalProperties"] = flag
		} else {
			delete(schema, "additionalProperties")
		}
	}
	if value, ok := schema["enum"]; ok {
		if _, valid := value.([]any); !valid {
			delete(schema, "enum")
		}
	}
	if value, ok := schema["examples"]; ok {
		if _, valid := value.([]any); !valid {
			delete(schema, "examples")
		}
	}
	for key, value := range schema {
		if value == nil {
			delete(schema, key)
		}
	}
}

func schemaNumber(value any) (any, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return nil, false
		}
		return schemaNumberValue(number), true
	case float64:
		return schemaNumberValue(typed), true
	case float32:
		return schemaNumberValue(float64(typed)), true
	case int:
		return typed, true
	case int64:
		return typed, true
	case int32:
		return int64(typed), true
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, false
		}
		return schemaNumberValue(number), true
	default:
		return nil, false
	}
}

func schemaNumberValue(number float64) any {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil
	}
	if number == math.Trunc(number) && number >= math.MinInt64 && number <= math.MaxInt64 {
		return int64(number)
	}
	return number
}

// NormalizeSchemaPattern translates ECMA-262 JSON Schema \uXXXX escapes and
// surrogate pairs into Go RE2 \x{...} syntax, preserving escaped backslashes
// and \Q...\E literals. Patterns that RE2 cannot compile (lookarounds,
// backreferences, atomic groups, etc.) are reported invalid so callers can
// drop the constraint instead of letting upstream reject the whole request
// with 400 / 11133 / 400001.
func NormalizeSchemaPattern(pattern string) (string, bool) {
	var b strings.Builder
	b.Grow(len(pattern))
	for i := 0; i < len(pattern); {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			if pattern[i+1] == '\\' {
				b.WriteString(`\\`)
				i += 2
				continue
			}
			if pattern[i+1] == 'Q' {
				end := strings.Index(pattern[i+2:], `\E`)
				if end < 0 {
					b.WriteString(pattern[i:])
					break
				}
				b.WriteString(pattern[i : i+2+end+2])
				i += 2 + end + 2
				continue
			}
			if pattern[i+1] == 'u' {
				if hi, ok := schemaParseHex4(pattern[i+2:]); ok {
					if hi >= 0xD800 && hi <= 0xDBFF && i+12 <= len(pattern) && pattern[i+6] == '\\' && pattern[i+7] == 'u' {
						if lo, ok2 := schemaParseHex4(pattern[i+8:]); ok2 && lo >= 0xDC00 && lo <= 0xDFFF {
							cp := 0x10000 + ((hi - 0xD800) << 10) + (lo - 0xDC00)
							b.WriteString(`\x{`)
							b.WriteString(strings.ToUpper(strconv.FormatUint(cp, 16)))
							b.WriteByte('}')
							i += 12
							continue
						}
					}
					b.WriteString(`\x{`)
					b.WriteString(strings.ToUpper(pattern[i+2 : i+6]))
					b.WriteByte('}')
					i += 6
					continue
				}
			}
		}
		r, size := utf8.DecodeRuneInString(pattern[i:])
		if r >= 0xD800 && r <= 0xDFFF {
			b.WriteString(`\x{`)
			b.WriteString(strings.ToUpper(strconv.FormatInt(int64(r), 16)))
			b.WriteByte('}')
			i += size
			continue
		}
		b.WriteString(pattern[i : i+size])
		i += size
	}
	out := b.String()
	if _, err := regexp.Compile(out); err != nil {
		return "", false
	}
	return out, true
}

func schemaParseHex4(s string) (uint64, bool) {
	if len(s) < 4 {
		return 0, false
	}
	for i := 0; i < 4; i++ {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s[:4], 16, 32)
	return v, err == nil
}

func schemaBool(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}
