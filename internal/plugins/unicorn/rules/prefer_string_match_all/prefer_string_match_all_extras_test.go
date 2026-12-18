package prefer_string_match_all_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_match_all"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferStringMatchAllExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&prefer_string_match_all.PreferStringMatchAllRule,
		[]rule_tester.ValidTestCase{
			// Exported and ambient declarations must not be rewritten.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nexport let match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "export const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nexport { match };",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nexport { regexp };",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\ndeclare let match: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace Foo {\n\texport const regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\texport let match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			// TypeScript type query outside the loop would break if `let match;` is removed.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\ntype M = typeof match;",
				FileName: "file.ts",
			},
			// Switch cases are not block statement lists.
			{
				Code:     "switch (x) {\n\tcase 1:\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.js",
			},
			// Delayed scopes in tsgo (object methods/accessors, parameter defaults, class elements).
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ method() { return match; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ get value() { return match; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ set value(v) { log(match, v); } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ method(v = match) { return v; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(class { [match[0]]() {} });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tfunction read() { return match; }\n}",
				FileName: "file.js",
			},
			// All write-reference forms to `match` inside loop body.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t[match] = other;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t({ match = fallback } = other);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tfor (match of other) {}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tmatch++;\n}",
				FileName: "file.js",
			},
			// Forward declarations / TDZ and mutable aliases feeding string or flags.
			{
				Code:     "const string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconst regexp = /foo/g;",
				FileName: "file.js",
			},
			{
				Code:     "function run() {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}\nconst string = 'foo foo';",
				FileName: "file.js",
			},
			{
				Code:     "var raw = 'foo foo';\nglobalThis.raw = 123;\nconst string = raw;\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let raw = 'foo foo';\nconst string = raw;\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "var flags = 'g';\nglobalThis.flags = '';\nconst regexp = new RegExp('foo', flags);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let flags = 'g';\nconst regexp = new RegExp('foo', flags);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Shadowed RegExp, non-`new` RegExp, TS assertions, and invalid patterns.
			{
				Code:     "const RegExp = CustomRegExp;\nconst regexp = new RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new globalThis.RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g as RegExp;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (regexp as RegExp).exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string as string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = new RegExp('[', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', 'gg');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(undefined, 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// ES2025 empty inline modifier groups must still be skipped.
			{
				Code:     "const regexp = new RegExp('(?i:)', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('(?i:foo|)', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Raw astral character optional under `u` flag can match empty.
			{
				Code:     "const regexp = /😀?/gu;\nconst string = '😀';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Crossing a `with` scope can shadow the outer `string` binding.
			{
				Code:     "const string = 'foo foo';\nwith (obj) {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.js",
			},
			// `using` declarations are not `let` or `const`.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nusing match = null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			// Parenthesized optional chain callee breaks direct member call.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (regexp?.exec)(string)) !== null) {}",
				FileName: "file.js",
			},
			// Redeclared `let regexp` mutated in body.
			{
				Code:     "let regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tregexp = /bar/g;\n}",
				FileName: "file.js",
			},
			// Tagged template `String.raw` reads a member property in the `const` initializer.
			{
				Code:     "const regexp = /foo/g;\nconst string = String.raw`foo foo`;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
		},
		[]rule_tester.InvalidTestCase{
			// `let regexp` declared in the same scope and only used in condition.
			{
				Code:     "let regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"let regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Multi-declarator `const` containing `regexp` and `string`.
			{
				Code:     "const regexp = /foo/g, string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g, string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(3, 1, 5, 2)},
			},
			// Static const expressions for pattern, flags, and string.
			{
				Code:     "const pattern = 'foo';\nconst flags = 'g';\nconst regexp = new RegExp(pattern, flags);\nconst string = 'foo' + 'foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const pattern = 'foo';\nconst flags = 'g';\nconst regexp = new RegExp(pattern, flags);\nconst string = 'foo' + 'foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 1, 8, 2)},
			},
			// `new RegExp(/foo/i, 'g')` and static template literal.
			{
				Code:     "const regexp = new RegExp(/foo/i, 'g');\nconst string = `foo${'foo'}`;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp(/foo/i, 'g');\nconst string = `foo${'foo'}`;\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Primitive coercion in `new RegExp` and empty static string.
			{
				Code:     "const regexp = new RegExp(null, 'g');\nconst string = '';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp(null, 'g');\nconst string = '';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Global + sticky (`gy`) preserves behavior with `matchAll`.
			{
				Code:     "const regexp = /foo/gy;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/gy;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Raw astral optional without `u` flag cannot match empty (high surrogate unquantified).
			{
				Code:     "const regexp = /😀?/g;\nconst string = '😀';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /😀?/g;\nconst string = '😀';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Class static block and TypeScript namespace block.
			{
				Code:     "class A {\n\tstatic {\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}",
				FileName: "file.js",
				Output:   []string{"class A {\n\tstatic {\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tfor (const match of string.matchAll(regexp)) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 3, 8, 4)},
			},
			{
				Code:     "namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}",
				FileName: "file.ts",
				Output:   []string{"namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tfor (const match of string.matchAll(regexp)) {\n\t\tconsole.log(match);\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 2, 7, 3)},
			},
			// Synchronously evaluated object method computed key and class extends clause.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ [match[0]]() {} });\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tobjects.push({ [match[0]]() {} });\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tclasses.push(class extends Base(match) {});\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tclasses.push(class extends Base(match) {});\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Shadowed `match` inside nested closure does not capture the loop binding.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push((match) => match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tcallbacks.push((match) => match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Parenthesized operands, single-statement body, and ASI.
			{
				Code:     "const regexp = (/foo/g)\nconst string = 'foo foo'\nlet match\nwhile (((match) = (regexp).exec((string))) !== (null)) console.log(match)",
				FileName: "file.js",
				Output:   []string{"const regexp = (/foo/g)\nconst string = 'foo foo'\nfor (const match of string.matchAll(regexp)) console.log(match)"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 74)},
			},
			// Leading comment before `let match;` is preserved while comment inside type annotation withholds autofix.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\n// before\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\n// before\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 5, 50)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match: /* keep */ RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Definite assignment assertion on `let match!: ...;`.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match!: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Global lib name collisions in script files (`status`, `name`).
			{
				Code:     "const status = /foo/g;\nconst name = 'foo foo';\nlet match;\nwhile ((match = status.exec(name)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.ts",
				Output:   []string{"const status = /foo/g;\nconst name = 'foo foo';\nfor (const match of name.matchAll(status)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet status;\nwhile ((status = regexp.exec(string)) !== null) {\n\tconsole.log(status);\n}",
				FileName: "file.ts",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const status of string.matchAll(regexp)) {\n\tconsole.log(status);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
		},
	)
}

func TestPreferStringMatchAllEditDemand(t *testing.T) {
	r := prefer_string_match_all.PreferStringMatchAllRule
	cases := []struct {
		name    string
		code    string
		wantFix bool
	}{
		{
			name:    "fixable loop",
			code:    "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
			wantFix: true,
		},
		{
			name:    "comment-blocked loop",
			code:    "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match; // Keep this\nwhile ((match = regexp.exec(string)) !== null) {}",
			wantFix: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(tc.code, "edit-demand.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}

			diagnostics := make(map[rule.EditDemand]rule.RuleDiagnostic, 4)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var got []rule.RuleDiagnostic
				linter.LintSingleFile(linter.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program),
					File:    file.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:     r.Name,
							Severity: rule.SeverityError,
							Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{
						Demand: demand,
						Report: func(d rule.RuleDiagnostic) { got = append(got, d) },
					},
				})
				if len(got) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}

			baseline, all := diagnostics[rule.EditDemandNone], diagnostics[rule.EditDemandAll]
			for demand, diagnostic := range diagnostics {
				if diagnostic.Range != baseline.Range || !reflect.DeepEqual(diagnostic.Message, baseline.Message) ||
					diagnostic.Severity != baseline.Severity || diagnostic.RuleName != baseline.RuleName {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
				wantFix := tc.wantFix && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				if (diagnostic.FixesPtr != nil) != wantFix || diagnostic.Suggestions != nil {
					t.Errorf("demand %d produced unexpected edit categories: fixes=%v suggestions=%v", demand, diagnostic.FixesPtr != nil, diagnostic.Suggestions != nil)
				}
				if wantFix && !reflect.DeepEqual(diagnostic.FixesPtr, all.FixesPtr) {
					t.Errorf("demand %d changed fixes", demand)
				}
			}
		})
	}
}

func TestPreferStringMatchAllNilRefsSafe(t *testing.T) {
	r := prefer_string_match_all.PreferStringMatchAllRule
	program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(
		"const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
		"nil-refs.js",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = program
	listeners := r.Run(rule.RuleContext{SourceFile: file}, nil)
	fn := listeners[ast.KindWhileStatement]
	if fn == nil {
		t.Fatal("expected WhileStatement listener")
	}
	for _, stmt := range file.Statements.Nodes {
		if stmt.Kind == ast.KindWhileStatement {
			fn(stmt)
		}
	}
}
