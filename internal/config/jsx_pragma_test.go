package config

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestExtractLanguageOptionsJSXPragma(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  map[string]any
		want rule.LanguageOptions
	}{
		{
			name: "parserOptions jsxPragma and jsxFragmentName",
			raw: map[string]any{
				"parserOptions": map[string]any{
					"jsxPragma":       "h",
					"jsxFragmentName": "Fragment",
				},
			},
			want: rule.LanguageOptions{
				JSXPragma:          "h",
				JSXPragmaSet:       true,
				JSXFragmentName:    "Fragment",
				JSXFragmentNameSet: true,
			},
		},
		{
			name: "parserOptions jsxPragma and jsxFragmentName null",
			raw: map[string]any{
				"parserOptions": map[string]any{
					"jsxPragma":       nil,
					"jsxFragmentName": nil,
				},
			},
			want: rule.LanguageOptions{
				JSXPragmaSet:       true,
				JSXFragmentNameSet: true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ExtractLanguageOptions(&LanguageOptions{Raw: tt.raw})
			if got != tt.want {
				t.Fatalf("ExtractLanguageOptions() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
