package providers

import "testing"

func TestModelAllowed(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		model    string
		want     bool
	}{
		{name: "empty is unrestricted", patterns: nil, model: "glm-5.3", want: true},
		{name: "exact", patterns: []string{"glm-5.3"}, model: "GLM-5.3", want: true},
		{name: "prefix wildcard", patterns: []string{"deepseek*"}, model: "deepseek-v4.1-flash", want: true},
		{name: "suffix wildcard", patterns: []string{"*flash"}, model: "deepseek-v4.1-flash", want: true},
		{name: "question mark", patterns: []string{"glm-5.?"}, model: "glm-5.3", want: true},
		{name: "realm pattern", patterns: []string{"intl/*"}, model: "intl/glm-5.3", want: true},
		{name: "no match", patterns: []string{"deepseek*"}, model: "glm-5.3", want: false},
		{name: "blank model denied", patterns: []string{"*"}, model: " ", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ModelAllowed(tc.patterns, tc.model); got != tc.want {
				t.Fatalf("ModelAllowed(%v, %q) = %v, want %v", tc.patterns, tc.model, got, tc.want)
			}
		})
	}
}
