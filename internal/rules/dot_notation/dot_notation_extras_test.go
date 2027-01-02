// TestDotNotationExtras locks in branches and edge shapes that the upstream
// test suite doesn't exercise. Each case carries an inline comment pointing
// at the specific branch / Dimension 4 row / tsgo AST quirk it covers, so
// future refactors can't silently regress them without breaking a named
// lock-in. See dot_notation_upstream_test.go for the migrated upstream suite.
package dot_notation

import (
	"reflect"
	"regexp"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestDotNotationExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &DotNotationRule, []rule_tester.ValidTestCase{
		// ---- Dimension 4: access/key forms - element access via a non-literal
		// computed expression (property access, not a literal) must not be
		// treated as a literal key. ----
		{Code: "a[Symbol.iterator];"},

		// ---- Dimension 4: access/key forms - numeric-looking string that
		// isn't a valid identifier (starts with a digit) stays as bracket
		// notation. ----
		{Code: "data['123abc'];"},

		// ---- N/A: Declaration/container forms (class/function shapes) don't
		// apply - this rule only inspects MemberExpression / bracket-access
		// nodes, never function or class declarations. ----

		// ---- N/A: Nesting/traversal boundaries don't apply - the rule has no
		// ancestor walk or scope-boundary logic; each MemberExpression is
		// judged independently of its container. ----

		// ---- N/A: Graceful-degradation shapes (SpreadAssignment inside an
		// object literal, RestElement in a binding pattern, empty class/
		// function bodies) don't apply - the rule never visits object
		// literals or binding patterns directly (the one destructuring
		// interaction, bare `let[`, is covered by Layer 1's `let.if()` /
		// `let?.true` cases). ----
	}, []rule_tester.InvalidTestCase{
		// ---- Dimension 4: receiver wrapper - multi-level parenthesized key,
		// `a[(('b'))]`. SkipParentheses must unwrap repeatedly. ----
		{
			Code:   "a[(('b'))];",
			Output: []string{"a.b;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 5}},
		},
		// ---- Dimension 4: receiver wrapper - multi-level parenthesized
		// object; raw source text (including parens) is preserved verbatim. ----
		{
			Code:   "((foo))['bar'];",
			Output: []string{"((foo)).bar;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 9}},
		},
		// ---- Dimension 4: receiver wrapper - TS non-null assertion on the
		// object (`X!.y`). tsgo represents `!` as an explicit
		// NonNullExpression node; the rule must read its raw source text
		// (including the `!`) rather than unwrap it like parens. ----
		{
			Code:   "a!['b'];",
			Output: []string{"a!.b;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 4}},
		},
		// ---- Dimension 4: receiver wrapper - TS `as` type-assertion on the
		// object. ----
		{
			Code:   "(x as any)['b'];",
			Output: []string{"(x as any).b;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 12}},
		},
		// ---- Dimension 4: receiver wrapper - TS `satisfies` on the object. ----
		{
			Code:   "(x satisfies object)['b'];",
			Output: []string{"(x satisfies object).b;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 22}},
		},
		// ---- Dimension 4: receiver wrapper - optional-chain object (`a?.b`)
		// feeding into a further bracket access; tsgo has no ChainExpression
		// wrapper, just a flag on each access node in the chain. ----
		{
			Code:   "a?.b['c'];",
			Output: []string{"a?.b.c;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 6}},
		},
		// ---- Locks in checkComputedProperty(): `typeof value === "number"`
		// exclusion from isDecimalInteger - a BigInt literal object must NOT
		// get the disambiguating space (only `number`-typed literals do). ----
		{
			Code:   "5n['prop'];",
			Output: []string{"5n.prop;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 4}},
		},
		// ---- Real-user: bracket-accessing an environment-style namespace
		// object (`process.env['NAME']`) is one of the most common
		// dot-notation false-negative shapes reported against upstream. ----
		{
			Code:   "process.env['NODE_ENV'];",
			Output: []string{"process.env.NODE_ENV;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 13}},
		},
		// ---- Real-user: chained optional-access on an API response object
		// (`response?.data?.['items']`) - a common shape once optional
		// chaining shipped, combining two independent optional accesses. ----
		{
			Code:   "response?.data?.['items'];",
			Output: []string{"response?.data?.items;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 18}},
		},
		// ---- Real-user: `obj['hasOwnProperty']`-style prototype-guard idiom.
		// Some codebases intentionally use bracket notation here to visually
		// flag "this is a lookup, not a real method call", but the rule
		// doesn't special-case Object.prototype member names - it still
		// reports/converts, matching upstream exactly. ----
		{
			Code:   "obj['hasOwnProperty'];",
			Output: []string{"obj.hasOwnProperty;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 5}},
		},
		// ---- Regression: a comment sitting between the object and the `[`
		// must not be mistaken for the bracket itself just because it
		// contains a literal '[' character. Locating the bracket via the
		// real token stream (skipping trivia) instead of a raw byte scan
		// keeps the comment intact in the fixed output, matching eslint. ----
		{
			Code:   "foo /* [ */ ['bar'];",
			Output: []string{"foo /* [ */ .bar;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 14}},
		},
		// ---- Regression: same class of bug in the dot->bracket direction -
		// a comment between the object and the `.` containing a literal '?'
		// must not be mistaken for an optional-chain operator. ----
		{
			Code:    "foo /* ? */ .while",
			Output:  []string{`foo /* ? */ ["while"]`},
			Options: map[string]interface{}{"allowKeywords": false},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useBrackets", Line: 1, Column: 14}},
		},
		// ---- Regression: a comment between the object and the `.`
		// containing a literal '.' must not be mistaken for the real
		// operator either. ----
		{
			Code:    "foo /* . */ .while",
			Output:  []string{`foo /* . */ ["while"]`},
			Options: map[string]interface{}{"allowKeywords": false},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useBrackets", Line: 1, Column: 14}},
		},
		// ---- Regression: a comment nested inside parens around the key
		// must suppress the autofix - it can't survive a `.bar` rewrite. The
		// diagnostic is still reported, but --fix leaves the code unchanged. ----
		{
			Code:   "foo[(/* keep */ 'bar')];",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 17}},
		},
		{
			Code:   "foo[( 'bar' /* keep */ )];",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 7}},
		},
		{
			Code:   "foo[ ( /* keep */ 'bar' ) ];",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 19}},
		},
		{
			Code:   "foo[(( /* keep */ 'bar' ))];",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 19}},
		},
		// ---- Regression: nested bracket accesses. Each fix replaces
		// only its own `['key']` bracket part (never the whole
		// ElementAccessExpression), so the two ranges don't overlap and both
		// convert in a single fix pass, preserving inter-access whitespace. ----
		{
			Code:   "a['b']  ['c'];",
			Output: []string{"a.b  .c;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useDot", Line: 1, Column: 10},
				{MessageId: "useDot", Line: 1, Column: 3},
			},
		},
		// ---- Regression: same single-pass requirement for a chain of
		// optional bracket accesses - `?.['b']` becomes `?.b` by replacing
		// only the `['b']` part (the untouched `?.` supplies the dot). ----
		{
			Code:   "a?.['b']?.['c'];",
			Output: []string{"a?.b?.c;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useDot", Line: 1, Column: 12},
				{MessageId: "useDot", Line: 1, Column: 5},
			},
		},
		// ---- Regression: same single-pass requirement in the
		// dot->bracket direction - each fix replaces only its own `.keyword`
		// operator + name part, never the whole PropertyAccessExpression. ----
		{
			Code:    "a.if.while;",
			Output:  []string{`a["if"]["while"];`},
			Options: map[string]interface{}{"allowKeywords": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useBrackets", Line: 1, Column: 6},
				{MessageId: "useBrackets", Line: 1, Column: 3},
			},
		},
		// ---- Regression: whitespace between an optional-chain `?.` and the
		// following `[` must be preserved verbatim, not collapsed into a
		// second (invalid) copy of the operator. ----
		{
			Code:   "obj?.  ['prop'];",
			Output: []string{"obj?.  prop;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 1, Column: 9}},
		},
		// ---- Regression: same whitespace-preservation requirement across a
		// newline between `?.` and `[`. ----
		{
			Code:   "obj?.\n['prop'];",
			Output: []string{"obj?.\nprop;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 2, Column: 2}},
		},
	})
}

// TestDotNotationAllowPatternSchema locks in the fail-fast behavior for an
// invalid allowPattern. Upstream constructs `new RegExp(allowPattern, "u")`
// while loading the rule, so an invalid pattern like `"("` throws before any
// linting happens. rslint's equivalent surface is config validation: the
// schema marks allowPattern with `format: "regex"`, so ValidateRuleOptions
// rejects the config up front instead of silently linting as if no pattern
// were configured.
func TestDotNotationAllowPatternSchema(t *testing.T) {
	invalid := []any{map[string]any{"allowPattern": "("}}
	if err := ruleschema.Validate(DotNotationRule.Schema, invalid); err == nil {
		t.Error("expected an invalid allowPattern regex to fail schema validation")
	}
	// Lookbehind is JS-legal but RE2-illegal; it must still validate, proving
	// the schema checks patterns with the ECMAScript engine, not Go's regexp.
	valid := []any{map[string]any{"allowPattern": "(?<=a)b"}}
	if err := ruleschema.Validate(DotNotationRule.Schema, valid); err != nil {
		t.Errorf("expected a valid allowPattern regex to pass schema validation, got: %v", err)
	}
}

func TestDotNotationEditDemand(t *testing.T) {
	t.Parallel()

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(
		`const first = object["property"];
const second = object.while;
const third = object[(/* keep */ "property")];
const fourth = object. /* keep */ while;`,
		"edit-demand.ts",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}

	options := []any{map[string]any{"allowKeywords": false}}
	run := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		t.Helper()

		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: lintprogram.NewFromCompiler(program),
			File:    sourceFile.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     DotNotationRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return DotNotationRule.Run(ctx, options)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(diagnostic rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, diagnostic)
				},
			},
		})
		if len(diagnostics) != 4 {
			t.Fatalf("demand %d: diagnostics = %d, want 4", demand, len(diagnostics))
		}
		return diagnostics
	}

	diagnosticsOnly := run(rule.EditDemandNone)
	autofixOnly := run(rule.EditDemandAutofix)
	suggestionOnly := run(rule.EditDemandSuggestion)
	allEdits := run(rule.EditDemandAll)

	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	for index := range allEdits {
		want := withoutEdits(allEdits[index])
		for demand, diagnostics := range map[rule.EditDemand][]rule.RuleDiagnostic{
			rule.EditDemandNone:       diagnosticsOnly,
			rule.EditDemandAutofix:    autofixOnly,
			rule.EditDemandSuggestion: suggestionOnly,
		} {
			if got := withoutEdits(diagnostics[index]); !reflect.DeepEqual(got, want) {
				t.Errorf("demand %d diagnostic %d changed:\ngot  %#v\nwant %#v", demand, index, got, want)
			}
		}
	}

	wantFixes := []bool{true, true, false, false}
	for index, wantFix := range wantFixes {
		if got := autofixOnly[index].FixesPtr != nil; got != wantFix {
			t.Errorf("autofix diagnostic %d fix presence = %t, want %t", index, got, wantFix)
		}
		if !reflect.DeepEqual(autofixOnly[index].FixesPtr, allEdits[index].FixesPtr) {
			t.Errorf("autofix and all-edits diagnostic %d produced different fixes", index)
		}
	}
	for _, diagnostics := range [][]rule.RuleDiagnostic{diagnosticsOnly, suggestionOnly} {
		for index, diagnostic := range diagnostics {
			if diagnostic.FixesPtr != nil {
				t.Errorf("non-autofix diagnostic %d materialized fixes", index)
			}
		}
	}
	for _, diagnostics := range [][]rule.RuleDiagnostic{diagnosticsOnly, autofixOnly, suggestionOnly, allEdits} {
		for index, diagnostic := range diagnostics {
			if diagnostic.Suggestions != nil {
				t.Errorf("autofix-only diagnostic %d materialized suggestions", index)
			}
		}
	}
}

func TestIsValidIdentifierMatchesASCIIPattern(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	cases := []string{
		"",
		"a",
		"Z",
		"_",
		"$",
		"$foo_123",
		"0",
		"1abc",
		"foo-bar",
		"foo bar",
		"foo\nbar",
		"foo\x00bar",
		"ñ",
		"中文",
		"café",
		"a.b",
	}
	for _, input := range cases {
		if got, want := isValidIdentifier(input), re.MatchString(input); got != want {
			t.Errorf("isValidIdentifier(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestDotNotationOptionsCache(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	fc1 := rule.NewFileCache()
	fc1.Options = optionCache
	fc2 := rule.NewFileCache()
	fc2.Options = optionCache

	if got := getCompiledOptions(rule.RuleContext{}.WithFileCache(fc1), nil); got != defaultCompiledOptions {
		t.Fatal("expected empty options to return defaultCompiledOptions")
	}

	opts := []any{map[string]any{"allowKeywords": false, "allowPattern": `^[a-z]+_[a-z]+$`}}
	first := getCompiledOptions(rule.RuleContext{}.WithFileCache(fc1), opts)
	second := getCompiledOptions(rule.RuleContext{}.WithFileCache(fc2), opts)
	if first != second {
		t.Fatal("expected CachedByOptions to reuse compiled dot-notation options across files")
	}
	if first.allowKeywords || first.matcher.allowRE == nil {
		t.Fatalf("unexpected compiled options: %+v", first)
	}
}
