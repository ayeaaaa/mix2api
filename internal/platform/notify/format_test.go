package notify

import "testing"

func TestCompactTokens(t *testing.T) {
	tests := []struct {
		value int64
		lang  string
		want  string
	}{
		{value: 999, lang: "zh", want: "999"},
		{value: 456789, lang: "zh", want: "45.68 万"},
		{value: 12_345_678, lang: "zh", want: "1234.57 万"},
		{value: 123_456_789, lang: "zh", want: "1.23 亿"},
		{value: 456789, lang: "zh-Hant", want: "45.68 萬"},
		{value: 123_456_789, lang: "zh-Hant", want: "1.23 億"},
		{value: 456789, lang: "en", want: "456.79K"},
		{value: 12_345_678, lang: "en", want: "12.35M"},
		{value: 123_456_789, lang: "en", want: "123.46M"},
		{value: 1_234_567_890, lang: "en", want: "1.23B"},
	}
	for _, tc := range tests {
		if got := compactTokens(tc.value, tc.lang); got != tc.want {
			t.Errorf("compactTokens(%d, %q) = %q, want %q", tc.value, tc.lang, got, tc.want)
		}
	}
}
