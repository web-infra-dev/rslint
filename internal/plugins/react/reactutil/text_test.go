package reactutil

import "testing"

func TestApplyData(t *testing.T) {
	tests := []struct {
		name     string
		template string
		data     map[string]string
		want     string
	}{
		{
			name:     "nil data returns template verbatim",
			template: "Hello {{name}}",
			data:     nil,
			want:     "Hello {{name}}",
		},
		{
			name:     "empty data returns template verbatim",
			template: "Hello {{name}}",
			data:     map[string]string{},
			want:     "Hello {{name}}",
		},
		{
			name:     "no placeholders returns template verbatim",
			template: "plain text",
			data:     map[string]string{"a": "1", "b": "2"},
			want:     "plain text",
		},
		{
			name:     "single key with repeated occurrences",
			template: "{{x}} + {{x}} = 2{{x}}",
			data:     map[string]string{"x": "a"},
			want:     "a + a = 2a",
		},
		{
			name:     "single key self-referential replacement does not re-interpolate",
			template: "{{a}}",
			data:     map[string]string{"a": "{{a}}{{a}}"},
			want:     "{{a}}{{a}}",
		},
		{
			name:     "unknown placeholders stay untouched",
			template: "{{known}} and {{unknown}}",
			data:     map[string]string{"known": "ok", "unused": "ignored"},
			want:     "ok and {{unknown}}",
		},
		{
			name:     "empty replacement value",
			template: "prefix-{{val}}-suffix",
			data:     map[string]string{"val": "", "other": "x"},
			want:     "prefix--suffix",
		},
		{
			name:     "cross-referencing placeholders do not double-interpolate",
			template: "Handler function for {{propKey}} prop key must be a camelCase name beginning with '{{handlerPrefix}}' only",
			data: map[string]string{
				"propKey":       "onClick",
				"handlerPrefix": "{{propKey}}",
			},
			want: "Handler function for onClick prop key must be a camelCase name beginning with '{{propKey}}' only",
		},
		{
			name:     "cyclic placeholder values stay single-pass",
			template: "{{a}} {{b}} {{c}}",
			data: map[string]string{
				"a": "{{b}}",
				"b": "{{c}}",
				"c": "{{a}}",
			},
			want: "{{b}} {{c}} {{a}}",
		},
		{
			name:     "overlapping placeholder prefixes resolve deterministically",
			template: "{{a}}b}} {{b}}",
			data: map[string]string{
				"a":    "1",
				"a}}b": "2",
				"b":    "3",
			},
			want: "1b}} 3",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for iter := range 200 {
				if got := ApplyData(tc.template, tc.data); got != tc.want {
					t.Fatalf("iteration %d: ApplyData(%q, %v) = %q, want %q", iter, tc.template, tc.data, got, tc.want)
				}
			}
		})
	}
}
