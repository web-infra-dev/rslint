package id_match

// TestIdMatchExtrasTypescript locks in the names TypeScript adds to a file that
// ESLint's own AST and scope model have no place for: the standard library's
// types, the `const` of an `as const`, and the class constructor that tsgo
// spells with a keyword instead of a name. Its siblings are
// id_match_extras_dim4_test.go, id_match_extras_branches_test.go and
// id_match_extras_realuser_test.go.

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestIdMatchExtrasTypescript(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&IdMatchRule,
		[]rule_tester.ValidTestCase{
			// ---- A standard-library type is not the author's to name ----
			{
				Code:    `let x: Record<string, number>;`,
				Options: []any{`^x$`},
			},
			{
				Code:    `export = Record;`,
				Options: []any{`^x$`},
			},
			{
				Code:    `export default Record;`,
				Options: []any{`^x$`},
			},
			{
				Code:    `let x: ReadonlyArray<number>;`,
				Options: []any{`^x$`},
			},
			{
				Code:    `interface X extends Partial<Record<string, string>> {}`,
				Options: []any{`^(X|string)$`},
			},
			// TypeScript-ESLint seeds `Disposable` as a default global even in a
			// project with no standard libraries.
			{
				Code:     `type X = Disposable;`,
				Options:  []any{`^X$`},
				TSConfig: "tsconfig.noLib.json",
			},
			// ---- `as const` names no declaration ----
			{
				Code:    `const x = 1 as const;`,
				Options: []any{`^x$`},
			},
			// ---- A class constructor is checked like any other name ----
			{
				Code:    `class foo { constructor() {} }`,
				Options: []any{`^(foo|constructor)$`},
			},
			{
				Code:    `class foo { constructor() {} }`,
				Options: []any{`^foo$`, map[string]any{"onlyDeclarations": true}},
			},
			// ---- A catch parameter is not a variable declaration ----
			{
				Code:    `try {} catch (error_1) {}`,
				Options: []any{`^[^_]+$`, map[string]any{"onlyDeclarations": true}},
			},
			// ---- A string-literal-named constructor is a Literal to ESLint, not an identifier ----
			{
				Code:    `class foo { 'constructor'() {} }`,
				Options: []any{`^foo$`},
			},
			// ---- A string-literal-named constructor is a Literal to ESLint, not an identifier ----
			{
				Code:    `class foo { "constructor"() {} }`,
				Options: []any{`^foo$`},
			},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Only a bare export assignment has type meaning ----
			{
				Code:    `export = (Record);`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    11,
						EndLine:   1,
						EndColumn: 17,
					},
				},
			},
			{
				Code:    `export default ((Record));`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    18,
						EndLine:   1,
						EndColumn: 24,
					},
				},
			},
			{
				Code:    `export default (Record as unknown);`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    17,
						EndLine:   1,
						EndColumn: 23,
					},
				},
			},
			{
				Code:    `type X = Record.T;`,
				Options: []any{`^(X|T)$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^(X|T)$'.`,
						Line:      1,
						Column:    10,
						EndLine:   1,
						EndColumn: 16,
					},
				},
			},
			{
				Code:    `import X = Record;`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    12,
						EndLine:   1,
						EndColumn: 18,
					},
				},
			},
			{
				Code:    `export type { Record as X };`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    15,
						EndLine:   1,
						EndColumn: 21,
					},
				},
			},
			{
				Code:     `export default Record;`,
				FileName: "export-default-global.js",
				TSConfig: "tsconfig.allow-js.json",
				Options:  []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    16,
						EndLine:   1,
						EndColumn: 22,
					},
				},
			},
			{
				Code:     `export default Record;`,
				FileName: "export-default-global.jsx",
				TSConfig: "tsconfig.allow-js.json",
				Tsx:      true,
				Options:  []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    16,
						EndLine:   1,
						EndColumn: 22,
					},
				},
			},
			// ---- A class constructor is checked like any other name ----
			{
				Code:    `class foo { constructor() {} }`,
				Options: []any{`^foo$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'constructor' does not match the pattern '^foo$'.`,
						Line:      1,
						Column:    13,
						EndLine:   1,
						EndColumn: 24,
					},
				},
			},
			{
				Code:    `class foo { private constructor() {} }`,
				Options: []any{`^foo$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'constructor' does not match the pattern '^foo$'.`,
						Line:      1,
						Column:    21,
						EndLine:   1,
						EndColumn: 32,
					},
				},
			},
			{
				Code: `class foo {
  constructor(a: string);
  constructor(a?: string) {}
}`,
				Options: []any{`^(foo|a)$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'constructor' does not match the pattern '^(foo|a)$'.`,
						Line:      2,
						Column:    3,
						EndLine:   2,
						EndColumn: 14,
					},
					{
						MessageId: "notMatch",
						Message:   `Identifier 'constructor' does not match the pattern '^(foo|a)$'.`,
						Line:      3,
						Column:    3,
						EndLine:   3,
						EndColumn: 14,
					},
				},
			},
			// ---- A catch parameter is not a variable declaration ----
			{
				Code:    `try {} catch (error_1) {}`,
				Options: []any{`^[^_]+$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'error_1' does not match the pattern '^[^_]+$'.`,
						Line:      1,
						Column:    15,
						EndLine:   1,
						EndColumn: 22,
					},
				},
			},
			// ---- A type the file declares is the author's ----
			{
				Code: `interface Local_1 {}
let x: Local_1;`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Local_1' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    11,
						EndLine:   1,
						EndColumn: 18,
					},
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Local_1' does not match the pattern '^x$'.`,
						Line:      2,
						Column:    8,
						EndLine:   2,
						EndColumn: 15,
					},
				},
			},
			// ---- A type nothing declares is still the author's ----
			{
				Code:    `let x: Undeclared_1;`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Undeclared_1' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    8,
						EndLine:   1,
						EndColumn: 20,
					},
				},
			},
			// ---- Type-position names are not always global type references ----
			{
				Code:    `type X = [Record: string];`,
				Options: []any{`^(X|string)$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^(X|string)$'.`,
						Line:      1,
						Column:    11,
						EndLine:   1,
						EndColumn: 17,
					},
				},
			},
			{
				Code:    `type X = import("./m").Record;`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    24,
						EndLine:   1,
						EndColumn: 30,
					},
				},
			},
			{
				Code:    `type X = import("./m").Array.Record;`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Array' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    24,
						EndLine:   1,
						EndColumn: 29,
					},
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Record' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    30,
						EndLine:   1,
						EndColumn: 36,
					},
				},
			},
			// ---- A resolved import-type member still belongs to the imported module ----
			{
				Code:    `type X = import("./foo").T;`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'T' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    26,
						EndLine:   1,
						EndColumn: 27,
					},
				},
			},
			{
				Code:    `type X = typeof Partial;`,
				Options: []any{`^X$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Partial' does not match the pattern '^X$'.`,
						Line:      1,
						Column:    17,
						EndLine:   1,
						EndColumn: 24,
					},
				},
			},
			{
				Code:    `type X = { [Partial]: string };`,
				Options: []any{`^(X|string)$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Partial' does not match the pattern '^(X|string)$'.`,
						Line:      1,
						Column:    13,
						EndLine:   1,
						EndColumn: 20,
					},
				},
			},
			// ---- A type the file imports is the author's too ----
			{
				Code: `import type { Foo_1 } from './m';
let x: Foo_1;`,
				Options: []any{`^x$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Foo_1' does not match the pattern '^x$'.`,
						Line:      1,
						Column:    15,
						EndLine:   1,
						EndColumn: 20,
					},
					{
						MessageId: "notMatch",
						Message:   `Identifier 'Foo_1' does not match the pattern '^x$'.`,
						Line:      2,
						Column:    8,
						EndLine:   2,
						EndColumn: 13,
					},
				},
			},
			// ---- A direct binding identifier owns its TypeScript annotation in TSESTree ----
			{
				Code:    `function f(a_1: string) {}`,
				Options: []any{`^[^_]+$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'a_1' does not match the pattern '^[^_]+$'.`,
						Line:      1,
						Column:    12,
						EndLine:   1,
						EndColumn: 23,
					},
				},
			},
			// ---- A direct binding identifier owns its optional marker in TSESTree ----
			{
				Code:    `function f(a_1?) {}`,
				Options: []any{`^[^_]+$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'a_1' does not match the pattern '^[^_]+$'.`,
						Line:      1,
						Column:    12,
						EndLine:   1,
						EndColumn: 16,
					},
				},
			},
			// ---- A variable binding owns its definite marker and annotation in TSESTree ----
			{
				Code:    `let a_1!: number;`,
				Options: []any{`^[^_]+$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'a_1' does not match the pattern '^[^_]+$'.`,
						Line:      1,
						Column:    5,
						EndLine:   1,
						EndColumn: 17,
					},
				},
			},
			// ---- A rest parameter's Identifier remains the name alone in TSESTree ----
			{
				Code:    `function f(...a_1: string[]) {}`,
				Options: []any{`^[^_]+$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'a_1' does not match the pattern '^[^_]+$'.`,
						Line:      1,
						Column:    15,
						EndLine:   1,
						EndColumn: 18,
					},
				},
			},
			// ---- A name written in a JSDoc comment is not a name in the file ----
			{
				Code: `/** @typedef {{a_x: number}} T_x */
let w_x;`,
				Options:  []any{`^[^_]+$`},
				FileName: "jsdoc-id-match.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "notMatch",
						Message:   `Identifier 'w_x' does not match the pattern '^[^_]+$'.`,
						Line:      2,
						Column:    5,
						EndLine:   2,
						EndColumn: 8,
					},
				},
			},
		},
	)
}

func TestIdMatchUniqueNameCacheParityAndGating(t *testing.T) {
	// Verify per-file unique-name regex caching preserves exact reporting when
	// the same valid or invalid identifier recurs across reportable and
	// non-reportable positions (calls, destructuring keys, globals, properties,
	// private identifiers, and constructors).
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&IdMatchRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `
fooBar();
const validOne = validTwo + validOne + validTwo;
class validClass {
	constructor() {}
	#validField = 1;
	validMethod(validOne: number) { return validOne + this.#validField; }
}
`,
				Options: []any{`^[a-z]+([A-Z][a-z0-9]*)*$`},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// `bad_name` appears first in a call (ignored), then in a declaration
				// (reported), then in a call again (ignored), then in a read (reported).
				// `other_bad` appears first in a declaration (reported), then as a
				// destructuring source key (ignored), then as a renamed binding (reported).
				Code: `
bad_name();
const bad_name = 1;
bad_name(other_bad);
const { other_bad: bad_alias } = obj;
const repeated = bad_name + bad_alias;
`,
				Options: []any{`^[a-z]+([A-Z][a-z0-9]*)*$`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notMatch", Line: 3, Column: 7},
					{MessageId: "notMatch", Line: 5, Column: 20},
					{MessageId: "notMatch", Line: 6, Column: 18},
					{MessageId: "notMatch", Line: 6, Column: 29},
				},
			},
		},
	)

	// Verify escaped constructor keyword (which triggers TS1260 under RuleTester)
	// still reports via utils.ConstructorKeywordRange when parsed directly.
	const escapedSrc = `class foo { constr\u0075ctor() {} }`
	escapedSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/escaped_ctor_id_match.ts",
		PathKey:  "/escaped_ctor_id_match.ts",
	}, escapedSrc, core.ScriptKindTS)
	var ctorDiags []rule.RuleDiagnostic
	escapedCtx := (rule.RuleContext{SourceFile: escapedSF}).WithReporter("id-match", rule.SeverityError, func(d rule.RuleDiagnostic) {
		ctorDiags = append(ctorDiags, d)
	})
	escapedListeners := IdMatchRule.Run(escapedCtx, []any{`^foo$`})
	var visitEscaped func(*ast.Node)
	visitEscaped = func(n *ast.Node) {
		if fn := escapedListeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(func(child *ast.Node) bool {
			visitEscaped(child)
			return false
		})
	}
	visitEscaped(escapedSF.AsNode())
	if len(ctorDiags) != 1 || escapedSrc[ctorDiags[0].Range.Pos():ctorDiags[0].Range.End()] != `constr\u0075ctor` {
		t.Fatalf("escaped constructor diagnostics = %+v, want 1 diagnostic on constr\\u0075ctor", ctorDiags)
	}

	// Verify constructor listener omission and option caching.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/ctor_gating.ts",
		PathKey:  "/ctor_gating.ts",
	}, `class foo { constructor() {} }`, core.ScriptKindTS)
	optCache := new(rule.OptionCache)
	ctx := (rule.RuleContext{SourceFile: sf}).
		WithFileCache(&rule.FileCache{Options: optCache}).
		WithReporter("id-match", rule.SeverityError, func(rule.RuleDiagnostic) {})

	gatingCases := []struct {
		name            string
		opts            []any
		wantConstructor bool
	}{
		{name: "default_omits_constructor", opts: nil, wantConstructor: false},
		{name: "matching_pattern_omits_constructor", opts: []any{`^constructor$`}, wantConstructor: false},
		{name: "only_declarations_omits_constructor", opts: []any{`^foo$`, map[string]any{"onlyDeclarations": true}}, wantConstructor: false},
		{name: "mismatching_pattern_registers_constructor", opts: []any{`^foo$`}, wantConstructor: true},
	}
	for _, tc := range gatingCases {
		t.Run(tc.name, func(t *testing.T) {
			listeners := IdMatchRule.Run(ctx, tc.opts)
			_, hasCtor := listeners[ast.KindConstructor]
			if hasCtor != tc.wantConstructor {
				t.Fatalf("has KindConstructor = %t, want %t", hasCtor, tc.wantConstructor)
			}
		})
	}
}

func TestIdMatchNilDerefGuards(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/nil_guards.ts",
		PathKey:  "/nil_guards.ts",
	}, `bad_prop`, core.ScriptKindTS)
	compiled := compileOptions(idMatchOptions{pattern: `^[a-z]+$`, properties: true})
	var reported int
	r := &idMatch{
		ctx: (rule.RuleContext{SourceFile: sf}).WithReporter("id-match", rule.SeverityError, func(rule.RuleDiagnostic) {
			reported++
		}),
		opts:    compiled.opts,
		pattern: compiled.pattern,
	}

	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	propIdent := factory.NewIdentifier("bad_prop")

	// PropertyAccessExpression with nil Expression -> MemberExpressionParts returns nil object.
	nilObjPAE := factory.NewPropertyAccessExpression(nil, nil, propIdent, ast.NodeFlagsNone)
	r.checkMemberAccess(propIdent, "bad_prop", nilObjPAE)

	// ElementAccessExpression with nil Expression and nil ArgumentExpression.
	nilObjEAE := factory.NewElementAccessExpression(nil, nil, nil, ast.NodeFlagsNone)
	r.checkMemberAccess(propIdent, "bad_prop", nilObjEAE)
	if name, ok := memberPropertyName(nilObjEAE); ok || name != "" {
		t.Fatalf("memberPropertyName(nil arg) = (%q, %t), want (\"\", false)", name, ok)
	}

	// Assignment with nil Left/Right wrapped around a member access.
	assignNilSides := factory.NewBinaryExpression(nil, nil, nil, factory.NewToken(ast.KindEqualsToken), nil)
	nilObjPAE.Parent = assignNilSides
	r.checkMemberAccess(propIdent, "bad_prop", nilObjPAE)

	// ParenthesizedExpression with nil inner Expression must not panic across
	// member-access, role-description, property-value, and computed-key helpers.
	emptyParen := factory.NewParenthesizedExpression(nil)
	nilParenPAE := factory.NewPropertyAccessExpression(emptyParen, nil, propIdent, ast.NodeFlagsNone)
	r.checkMemberAccess(propIdent, "bad_prop", nilParenPAE)

	nilParenProp := factory.NewPropertyAssignment(nil, propIdent, nil, nil, emptyParen)
	nilParenProp.Parent = factory.NewObjectLiteralExpression(factory.NewNodeList([]*ast.Node{nilParenProp}), false)
	if val, isAP := objectLiteralValue(nilParenProp); val != "" || isAP {
		t.Fatalf("objectLiteralValue(emptyParen init) = (%q, %t), want (\"\", false)", val, isAP)
	}
	if _, ok := objectLiteralRoles(propIdent, nilParenProp); !ok {
		t.Fatal("objectLiteralRoles(emptyParen init) should still classify key role without panicking")
	}
	if _, ok := objectLiteralRoles(factory.NewIdentifier("other"), nilParenProp); ok {
		t.Fatal("objectLiteralRoles(emptyParen init, non-matching node) = true, want false")
	}

	nilParenShorthand := factory.NewShorthandPropertyAssignment(nil, propIdent, nil, nil, factory.NewToken(ast.KindEqualsToken), emptyParen)
	nilParenShorthand.Parent = factory.NewObjectLiteralExpression(factory.NewNodeList([]*ast.Node{nilParenShorthand}), false)
	if _, ok := objectLiteralRoles(factory.NewIdentifier("other"), nilParenShorthand); ok {
		t.Fatal("objectLiteralRoles(shorthand emptyParen default) = true, want false")
	}

	nilParenComputedKey := factory.NewComputedPropertyName(emptyParen)
	if got := propertyKeyName(nilParenComputedKey); got != "" {
		t.Fatalf("propertyKeyName(emptyParen) = %q, want \"\"", got)
	}

	// PropertyAssignment with nil Initializer.
	nilInitProp := factory.NewPropertyAssignment(nil, propIdent, nil, nil, nil)
	if val, isAP := objectLiteralValue(nilInitProp); val != "" || isAP {
		t.Fatalf("objectLiteralValue(nil init) = (%q, %t), want (\"\", false)", val, isAP)
	}

	if reported != 0 {
		t.Fatalf("reported = %d on detached synthetic nodes, want 0", reported)
	}
}
