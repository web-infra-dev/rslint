package utils

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
)

func TestSpaceAroundKeywordFixes(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		target     string
		kind       core.ScriptKind
		wantFixes  int
		wantOutput string
	}{
		{
			name:       "return keyword before",
			code:       "function f(){return(value);}",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "function f(){return (value);}",
		},
		{
			name:       "throw keyword before",
			code:       "function f(){throw(value);}",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "function f(){throw (value);}",
		},
		{
			name:       "yield keyword before",
			code:       "function* f(){yield(value);}",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "function* f(){yield (value);}",
		},
		{
			name:       "contextual await before",
			code:       "async function f(){await[value];}",
			target:     "[value]",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "async function f(){await [value];}",
		},
		{
			name:       "contextual of before",
			code:       "for (const x of[value]) {}",
			target:     "[value]",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "for (const x of [value]) {}",
		},
		{
			name:       "in keyword after",
			code:       "const ok = (value)in obj;",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "const ok = (value) in obj;",
		},
		{
			name:       "TypeScript as and satisfies after",
			code:       "const x = (value)as unknown;",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  1,
			wantOutput: "const x = (value) as unknown;",
		},
		{
			name:       "both sides around JSDoc cast",
			code:       "function f(){return(/** @type {number} */ (value))in {};}",
			target:     "value",
			kind:       core.ScriptKindJS,
			wantFixes:  2,
			wantOutput: "function f(){return (/** @type {number} */ (value)) in {};}",
		},
		{
			name:       "authored TS cast stops outer walk",
			code:       "function f(){return(value as number);}",
			target:     "value",
			kind:       core.ScriptKindTS,
			wantFixes:  0,
			wantOutput: "function f(){return(value as number);}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, tt.kind)
			node := findFirstNodeWithText(t, sf, tt.target)
			fixes := SpaceAroundKeywordFixes(sf, node)
			if len(fixes) != tt.wantFixes {
				t.Fatalf("SpaceAroundKeywordFixes(%q) returned %d fixes, want %d", tt.code, len(fixes), tt.wantFixes)
			}
			out := tt.code
			for i := len(fixes) - 1; i >= 0; i-- {
				out = out[:fixes[i].Range.Pos()] + fixes[i].Text + out[fixes[i].Range.End():]
			}
			if out != tt.wantOutput {
				t.Fatalf("SpaceAroundKeywordFixes(%q) -> %q, want %q", tt.code, out, tt.wantOutput)
			}
		})
	}

	if fixes := SpaceAroundKeywordFixes(nil, nil); len(fixes) != 0 {
		t.Fatalf("SpaceAroundKeywordFixes(nil, nil) = %v, want nil", fixes)
	}
}

func TestReturnOrThrowParenthesesFixes(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		target     string
		operand    string
		wantFixes  int
		wantOutput string
	}{
		{
			name:       "multiline return with semicolon",
			code:       "function f() {\n\treturn !\n\t\tfoo;\n}",
			target:     "!\n\t\tfoo",
			operand:    "foo",
			wantFixes:  2,
			wantOutput: "function f() {\n\treturn ( !\n\t\tfoo);\n}",
		},
		{
			name:       "multiline throw without semicolon",
			code:       "function f() {\n\tthrow !\n\t\terr\n}",
			target:     "!\n\t\terr",
			operand:    "err",
			wantFixes:  2,
			wantOutput: "function f() {\n\tthrow ( !\n\t\terr)\n}",
		},
		{
			name:      "same-line return needs no parens",
			code:      "function f() { return !foo; }",
			target:    "!foo",
			operand:   "foo",
			wantFixes: 0,
		},
		{
			name:      "non-return parent ignored",
			code:      "const x = !\nfoo;",
			target:    "!\nfoo",
			operand:   "foo",
			wantFixes: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			node := findFirstNodeWithText(t, sf, tt.target)
			operandStart := strings.Index(tt.code, tt.operand)
			fixes := ReturnOrThrowParenthesesFixes(sf, node, operandStart)
			if len(fixes) != tt.wantFixes {
				t.Fatalf("ReturnOrThrowParenthesesFixes(%q) returned %d fixes, want %d", tt.code, len(fixes), tt.wantFixes)
			}
			if tt.wantOutput != "" {
				out := tt.code
				for i := len(fixes) - 1; i >= 0; i-- {
					out = out[:fixes[i].Range.Pos()] + fixes[i].Text + out[fixes[i].Range.End():]
				}
				if out != tt.wantOutput {
					t.Fatalf("ReturnOrThrowParenthesesFixes(%q) -> %q, want %q", tt.code, out, tt.wantOutput)
				}
			}
		})
	}

	if fixes := ReturnOrThrowParenthesesFixes(nil, nil, 0); len(fixes) != 0 {
		t.Fatalf("ReturnOrThrowParenthesesFixes(nil, nil, 0) = %v, want nil", fixes)
	}
}
