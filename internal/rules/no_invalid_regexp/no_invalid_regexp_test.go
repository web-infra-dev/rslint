// cspell:ignore dgimsuy dgimsvy dgimuvy giig Cpmn Ougr Tnsa Vith
package no_invalid_regexp

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoInvalidRegexpRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoInvalidRegexpRule,
		// Valid cases
		[]rule_tester.ValidTestCase{
			{Code: `RegExp('.')`},
			{Code: `new RegExp('.')`},
			{Code: `new RegExp('.', 'im')`},
			{Code: `new RegExp('.', 'gmi')`},
			{Code: `new RegExp('.', 'dgimsuy')`},
			{Code: `new RegExp(pattern, 'g')`}, // non-literal pattern, skip
			{Code: `new RegExp('.', flags)`},   // non-literal flags, skip
			{Code: `RegExp('')`},               // empty pattern is valid
			{Code: `RegExp('a|b')`},            // alternation
			{Code: `new RegExp('\\\\d+')`},     // escaped digits
			{Code: `new RegExp('[abc]')`},      // character class
			{Code: `new RegExp('(?:a)')`},      // non-capturing group
			{Code: `new RegExp('(?i:a)')`},     // modifier group
			{Code: `new RegExp('(?i-m:a)')`},   // modifier group turning one on and one off
			{Code: `new RegExp('(?-ims:a)')`},  // modifier group turning three off
			{Code: `RegExp('a{1,2}')`},         // quantifier
			// Annex B lets a lookahead be quantified, and a `{` that no bound
			// closes stands for itself.
			{Code: `RegExp('(?=a)*')`},
			{Code: `RegExp('^{')`},
			{Code: `new RegExp('.', 'v')`}, // v flag alone is valid
			{Code: `new RegExp('.', 'u')`}, // u flag alone is valid
			// No arguments
			{Code: `RegExp()`},
			{Code: `new RegExp`},
			// Non-string pattern types — skip pattern validation
			{Code: "RegExp(`pattern`)"},        // template literal
			{Code: `RegExp(pattern)`},          // variable
			{Code: `RegExp('[' + '')`},         // binary expression
			{Code: `RegExp(cond ? '[' : '.')`}, // conditional
			{Code: `RegExp(123)`},              // number
			{Code: `RegExp(null)`},             // null
			{Code: `RegExp(undefined)`},        // undefined
			{Code: `RegExp(/abc/)`},            // regex literal
			// Non-RegExp callee — should not match
			{Code: `global.RegExp('.', 'z')`}, // member expression
			{Code: `window.RegExp('.', 'z')`}, // member expression
			{Code: `this.RegExp('.', 'z')`},   // member expression
			{Code: `foo.RegExp('.', 'z')`},    // member expression
			{Code: `regexp('.', 'z')`},        // case sensitivity
			// Non-literal flags — skip flag validation
			{Code: "new RegExp('.', `g`)"},       // template literal flags
			{Code: `new RegExp('.', 'g' + 'i')`}, // binary expression flags
			// Non-literal pattern + non-literal flags — skip both
			{Code: `new RegExp(pattern, flags)`},
			// Non-literal pattern + valid flags
			{Code: `new RegExp(foo, 'gi')`},
			{Code: `new RegExp(pattern, '')`},
			// Empty flags string
			{Code: `new RegExp('.', '')`},
			// All valid flags without u (with v)
			{Code: `new RegExp('.', 'dgimsvy')`},
			// Each individual valid flag
			{Code: `new RegExp('.', 'd')`},
			{Code: `new RegExp('.', 'g')`},
			{Code: `new RegExp('.', 'i')`},
			{Code: `new RegExp('.', 'm')`},
			{Code: `new RegExp('.', 's')`},
			{Code: `new RegExp('.', 'y')`},
			// allowConstructorFlags as array with multi-char string
			{
				Code:    `new RegExp('.', 'az')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"az"}}},
			},
			// allowConstructorFlags as array with single-char strings
			{
				Code:    `new RegExp('.', 'az')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"a", "z"}}},
			},
			// allowConstructorFlags: standard flag in list (no-op)
			{
				Code:    `new RegExp('.', 'g')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"u"}}},
			},
			// allowConstructorFlags: multiple custom flags
			{
				Code:    `new RegExp('.', 'agz')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"a", "z"}}},
			},
			// allowConstructorFlags: case sensitive
			{
				Code:    `new RegExp('.', 'A')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"A"}}},
			},
			// allowConstructorFlags: empty array (no effect)
			{
				Code:    `new RegExp('.', 'g')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{}}},
			},
			// Dynamic flags: valid in at least one flag mode
			{Code: `new RegExp('abc', flags)`},
			{Code: `new RegExp('\\a', flags)`},             // valid in non-u mode only
			{Code: `new RegExp('(?=a)*', flags)`},          // Annex B valid in non-u mode only
			{Code: `new RegExp('[\\q{a}]', flags)`},        // valid in non-u/v mode
			{Code: `new RegExp('[\\u{0}-\\u{1}]', flags)`}, // valid in u/v mode only
			{Code: `new RegExp('[\\u{0}-\\u{1}]', 'u')`},   // confirm u-mode validity
			// Locally shadowed RegExp or disabled global must not be reported
			{Code: `function f(RegExp) { return RegExp("["); }`},
			{Code: `const RegExp = myRegExp; new RegExp("[");`},
			{Code: `class RegExp {} new RegExp("[");`},
			{Code: `/* global RegExp: off */ RegExp("[");`},
			{
				Code:    `new RegExp("[");`,
				Globals: map[string]any{"RegExp": "off"},
			},
			// === Skipped: regexp2 engine limitations (FP — valid in ESLint but regexp2 rejects) ===
			// Unicode property long names
			{Code: `new RegExp('\\p{Letter}', 'u')`, Skip: true},
			// Unicode Script= syntax
			{Code: `new RegExp('\\p{Script=Nandinagari}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Cpmn}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Cypro_Minoan}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Old_Uyghur}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Ougr}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Tangsa}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Tnsa}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Toto}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Vith}', 'u')`, Skip: true},
			{Code: `new RegExp('\\p{Script=Vithkuqi}', 'u')`, Skip: true},
			// v-flag set notation
			{Code: `new RegExp('[A--B]', 'v')`, Skip: true},
			{Code: `new RegExp('[A--[0-9]]', 'v')`, Skip: true},
			{Code: `new RegExp('[\\p{Basic_Emoji}--\\q{a|bc|def}]', 'v')`, Skip: true},
			{Code: `new RegExp('[A--B]', flags)`, Skip: true},
			// Surrogate pair named capture groups
			{Code: `new RegExp('(?<\\ud835\\udc9c>.)', 'g')`, Skip: true},
			{Code: `new RegExp('(?<\\u{1d49c}>.)', 'g')`, Skip: true},
		},
		// Invalid cases
		[]rule_tester.InvalidTestCase{
			// === Flag validation: invalid flags ===
			{
				Code: `RegExp('.', 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'x');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Case-sensitive: uppercase flags are invalid
			{
				Code: `new RegExp('.', 'G');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'I');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// All invalid flags
			{
				Code: `new RegExp('.', 'abc');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Mixed valid + invalid
			{
				Code: `new RegExp('.', 'gz');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'gia');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Flag validation: duplicate flags ===
			{
				Code: `new RegExp('.', 'aa');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'gg');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Duplicate each standard flag
			{
				Code: `new RegExp('.', 'dd');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'ii');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'mm');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'ss');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'uu');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'vv');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('.', 'yy');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Multiple duplicates
			{
				Code: `new RegExp('.', 'giig');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Mixed invalid + duplicate
			{
				Code: `new RegExp('.', 'ggz');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Flag validation: u+v mutually exclusive ===
			{
				Code: `RegExp('.', 'uv');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// u+v in longer string
			{
				Code: `new RegExp('.', 'dgimuvy');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// u+v with other valid flags
			{
				Code: `new RegExp('.', 'guv');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Pattern validation ===
			{
				Code: `RegExp('[');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `RegExp('(');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('\\');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Pattern with valid flags — still validate pattern
			{
				Code: `RegExp('[', 'g', 'extra');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Non-literal flags + invalid pattern ===
			{
				Code: `new RegExp('[', flags);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Non-literal pattern + flag errors ===
			{
				Code: `RegExp(foo, 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp(foo, 'gg');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `RegExp(foo, 'uv');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Template literal pattern + invalid flags
			{
				Code: "RegExp(`test`, 'z');",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Binary expression pattern + invalid flags
			{
				Code: `RegExp('a' + 'b', 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Parenthesized callee ===
			{
				Code: `(RegExp)('.', 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Nesting / composition ===
			// Inside function call
			{
				Code: `foo(new RegExp('['));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 5},
				},
			},
			// Inside conditional
			{
				Code: `cond ? new RegExp('[') : null;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 8},
				},
			},
			// Inside array
			{
				Code: `[RegExp('[')];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 2},
				},
			},
			// Inside object
			{
				Code: `({ re: RegExp('[') });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 8},
				},
			},
			// Inside arrow function
			{
				Code: `const fn = () => RegExp('.', 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 18},
				},
			},
			// Nested RegExp: inner is invalid
			{
				Code: `RegExp(RegExp('['));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 8},
				},
			},
			// In template literal expression
			{
				Code: "`${RegExp('[')}`",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 4},
				},
			},
			// IIFE
			{
				Code: `(function() { RegExp('.', 'z'); })();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 15},
				},
			},
			// Class method
			{
				Code: `class C { m() { new RegExp('['); } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 17},
				},
			},
			// Default parameter
			{
				Code: `function f(x = new RegExp('[')) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 16},
				},
			},
			// For loop init
			{
				Code: `for (let r = new RegExp('[');;) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 14},
				},
			},
			// Assignment
			{
				Code: `let r = new RegExp('.', 'z');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 9},
				},
			},
			// Return statement
			{
				Code: `function g() { return new RegExp('['); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 23},
				},
			},
			// Logical expression
			{
				Code: `true && new RegExp('.', 'zz');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 9},
				},
			},
			// === allowConstructorFlags: still-invalid cases ===
			{
				Code:    `new RegExp('.', 'z')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"a"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Case-sensitive: "A" allowed but "a" used
			{
				Code:    `RegExp('.', 'a')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"A"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Duplicate custom flag with allowConstructorFlags
			{
				Code:    `new RegExp('.', 'aa')`,
				Options: []any{map[string]interface{}{"allowConstructorFlags": []interface{}{"a"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Invalid escape in unicode mode
			{
				Code: `new RegExp('\\a', 'u');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// A quantifier repeating an assertion. Without `u` a `\p` is a `p`,
			// which leaves the `^` an anchor with a `?` after it.
			{
				Code: `new RegExp('\\p^?');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('^*');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('\\b{1}');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('(?=a)*', 'u');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// === Skipped: regexp2 engine limitations (FN — invalid in ESLint but regexp2 misses) ===
			// v-flag specific parsing
			{
				Code: `new RegExp('[[]', 'v');`,
				Skip: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('[[]\\u{0}*', 'v');`,
				Skip: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Duplicate named capture groups outside alternatives
			{
				Code: `new RegExp('(?<k>a)(?<k>b)');`,
				Skip: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Inline modifier validation
			{
				Code: `new RegExp('(?ii:foo)');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('(?-ii:foo)');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('(?i-i:foo)');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('(?-:foo)');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new RegExp('(?-u:foo)');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Trailing backslash
			{
				Code: `new RegExp('\\');`,
				Skip: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Shadowing in a sibling block does not shadow the global RegExp outside it
			{
				Code: `function f() { { const RegExp = myRegExp; } return RegExp('['); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 52},
				},
			},
			// Confirm [\u{0}-\u{1}] is invalid in non-u mode (out-of-order range `}-\u`).
			{
				Code: `new RegExp('[\\u{0}-\\u{1}]', '');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			// Explicitly declared readonly global RegExp is still checked
			{
				Code: `/* global RegExp: readonly */ RegExp('[');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 31},
				},
			},
			// Unicode-escaped RegExp identifier must not be bypassed by pre-filter
			{
				Code: `\u0052egExp('[');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
			{
				Code: `new Reg\u{45}xp('[');`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "regexMessage", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestValidatePatternUnknownFlagsShortCircuitAndDedup(t *testing.T) {
	tests := []struct {
		name      string
		pattern   string
		wantCalls []string
		wantError bool
	}{
		{
			name:      "valid in all modes short-circuits after non-unicode",
			pattern:   `abc`,
			wantCalls: []string{""},
		},
		{
			name:      "non-u-only escape short-circuits after non-unicode",
			pattern:   `\a`,
			wantCalls: []string{""},
		},
		{
			name:      "v-style q escape valid in non-u short-circuits after non-unicode",
			pattern:   `[\q{a}]`,
			wantCalls: []string{""},
		},
		{
			name:      "u-only unicode escape range falls through to u and succeeds",
			pattern:   `[\u{0}-\u{1}]`,
			wantCalls: []string{"", "u"},
		},
		{
			name:      "invalid in all modes deduplicates v against u and returns non-unicode error",
			pattern:   `[`,
			wantCalls: []string{"", "u"},
			wantError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			got := validatePatternUnknownFlagsWith(tc.pattern, func(pattern, compileFlags string) string {
				calls = append(calls, compileFlags)
				return validateWithCompileFlags(pattern, compileFlags)
			})
			if !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("compileFlags calls = %q, want %q", calls, tc.wantCalls)
			}
			if tc.wantError {
				want := validatePattern(tc.pattern, "")
				if got == "" || got != want {
					t.Fatalf("got error %q, want %q", got, want)
				}
			} else if got != "" {
				t.Fatalf("unexpected error: %q", got)
			}
		})
	}
}

func TestNoInvalidRegexpPreFilter(t *testing.T) {
	noRegExp := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/plain.ts",
		PathKey:  "/plain.ts",
	}, "const x = foo(1, 2); const m = new Map();", core.ScriptKindTS)
	if listeners := NoInvalidRegexpRule.Run(rule.RuleContext{SourceFile: noRegExp}, nil); listeners != nil {
		t.Fatalf("file without RegExp returned %d listeners, want nil", len(listeners))
	}

	escaped := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/escaped.ts",
		PathKey:  "/escaped.ts",
	}, `\u0052egExp('[');`, core.ScriptKindTS)
	if listeners := NoInvalidRegexpRule.Run(rule.RuleContext{SourceFile: escaped}, nil); len(listeners) != 2 {
		t.Fatalf("file with escaped RegExp returned %d listeners, want 2", len(listeners))
	}
}

type countingInlineGlobalsLoader struct {
	calls     int
	overrides map[string]rule.GlobalAccess
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	l.calls++
	return l.overrides, nil
}

func TestNoInvalidRegexpSkipsLazyInlineGlobalsWithoutRegExp(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no-regexp.ts",
		PathKey:  "/no-regexp.ts",
	}, "/* license header */\nconst x = foo(1, 2);\n", core.ScriptKindTS)
	loader := &countingInlineGlobalsLoader{}
	globals := rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader)
	if listeners := NoInvalidRegexpRule.Run(rule.RuleContext{
		SourceFile: sf,
		Globals:    globals,
	}, nil); listeners != nil {
		t.Fatalf("expected nil listeners, got %d", len(listeners))
	}
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times, want 0", loader.calls)
	}

	// File containing RegExp must still consult lazy inline globals.
	withRegExp := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/with-regexp.ts",
		PathKey:  "/with-regexp.ts",
	}, "/* global RegExp: off */\nRegExp('[');\n", core.ScriptKindTS)
	offLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{"RegExp": rule.GlobalAccessOff},
	}
	offGlobals := rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, offLoader)
	if listeners := NoInvalidRegexpRule.Run(rule.RuleContext{
		SourceFile: withRegExp,
		Globals:    offGlobals,
	}, nil); listeners != nil {
		t.Fatalf("expected nil listeners when RegExp global is off, got %d", len(listeners))
	}
	if offLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times for file with RegExp, want 1", offLoader.calls)
	}

	onLoader := &countingInlineGlobalsLoader{}
	onGlobals := rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, onLoader)
	if listeners := NoInvalidRegexpRule.Run(rule.RuleContext{
		SourceFile: withRegExp,
		Globals:    onGlobals,
	}, nil); len(listeners) != 2 {
		t.Fatalf("expected 2 listeners when RegExp global is active, got %d", len(listeners))
	}
	if onLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times for active RegExp, want 1", onLoader.calls)
	}
}
