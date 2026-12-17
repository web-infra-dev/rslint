package unicornutil

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

func TestArrayClassificationQueryOrder(t *testing.T) {
	for _, arrayFirst := range []bool{false, true} {
		name := "indexed-first"
		if arrayFirst {
			name = "array-first"
		}
		t.Run(name, func(t *testing.T) {
			testRule := rule.Rule{
				Name: "test/array-classification",
				Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
					return rule.RuleListeners{ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "value" || node.Parent.Kind != ast.KindCallExpression {
							return
						}
						var isArray, skipIndexed bool
						if arrayFirst {
							isArray = IsArray(ctx, node)
							skipIndexed = ShouldSkipKnownNonArrayReceiver(ctx, node)
						} else {
							skipIndexed = ShouldSkipKnownNonArrayReceiver(ctx, node)
							isArray = IsArray(ctx, node)
						}
						// A typed array is an indexed collection, but never a plain
						// array. Sharing a file cache must not mix those two answers.
						if isArray || skipIndexed || !IsKnownNonArray(ctx, node) || !IsIndexedCollection(ctx, node) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Typed array classification depends on query order."})
						}
					}}
				},
			}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
				[]rule_tester.ValidTestCase{
					{Code: "const value = new Uint8Array(); use(value);", FileName: "file.js"},
					{Code: "const value = Uint8Array.of(...input); use(value);", FileName: "file.js"},
					{Code: "const value = Float32Array.from(input); use(value);", FileName: "file.js"},
				}, nil)
		})
	}
}

func TestArrayFactoryReturnAnnotationsWithoutChecker(t *testing.T) {
	for _, test := range []struct {
		name, code, file string
		nonArray         bool
	}{
		{"object", "function make(): {length: number} { return {length: 0}; } const value = make(); check(value);", "case.ts", true},
		{"alias", "function make(): Set<number> { return new Set(); } const factory = make; const value = factory(); check(value);", "case.ts", true},
		{"arrow", "const make = (): {length: number} => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"jsdoc", "/** @returns {{length: number}} */ function make() { return {length: 0}; } const value = make(); check(value);", "case.js", true},
		{"jsdoc-arrow", "/** @returns {{length: number}} */ const make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"let-arrow", "let make = (): {length: number} => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"var-alias", "function make(): Set<number> { return new Set(); } var factory = make; const value = factory(); check(value);", "case.ts", true},
		{"callable-binding", "const make: () => {length: number} = () => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"jsdoc-callable", "/** @type {function(): {length: number}} */ const make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"jsdoc-callable-multiline", "/**\n * @type {function(number): {\n *   length: number\n * }}\n */ const make = n => ({length: n}); const value = make(0); check(value);", "case.js", true},
		{"jsdoc-callable-reference", "class Result { length = 0; }\n/** @type {function(): Result} */\nconst make = () => new Result(); const value = make(); check(value);", "case.js", true},
		{"jsdoc-callable-array", "/** @type {function(): number[]} */ const make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-typed-array", "/** @type {function(): Uint8Array} */ const make = () => new Uint8Array(); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-unknown", "/** @type {function(): any} */ const make = () => ({}); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-malformed", "/** @type {function} */ const make = () => ({}); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-let", "/** @type {() => {length: number}} */ let make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"jsdoc-var", "/** @returns {{length: number}} */ var make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"reassigned-function", "/** @returns {Set<number>} */ function make() { return new Set(); } make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"reassigned-let", "let make = (): Set<number> => new Set(); make = () => [1]; const value = make(); check(value);", "case.ts", false},
		{"reassigned-callable", "/** @type {function(): Set<number>} */ var make = () => new Set(); make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"destructuring-write", "/** @returns {Set<number>} */ function make() { return new Set(); } [make] = [() => [1]]; const value = make(); check(value);", "case.js", false},
		{"loop-write", "/** @returns {Set<number>} */ function make() { return new Set(); } for (make of [() => [1]]) {} const value = make(); check(value);", "case.js", false},
		{"array", "function make(): number[] { return []; } const value = make(); check(value);", "case.ts", false},
		{"typed-array", "function make(): Int8Array { return new Int8Array(); } const value = make(); check(value);", "case.ts", false},
		{"jsdoc-array", "/** @returns {number[]} */ function make() { return []; } const value = make(); check(value);", "case.js", false},
		{"unknown", "function make(): any { return {}; } const value = make(); check(value);", "case.ts", false},
		{"cycle", "const make = alias; const alias = make; const value = make(); check(value);", "case.ts", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRule := rule.Rule{Name: "test/factory-return", Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				ctx.TypeChecker = nil
				seen := false
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						callee := node.Expression()
						if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
							return
						}
						seen = true
						if IsKnownNonIndexedCollection(ctx, node.Arguments()[0]) != test.nonArray {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Incorrect factory return classification."})
						}
					},
					rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
						if !seen {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing classification input."})
						}
					},
				}
			}}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule, []rule_tester.ValidTestCase{{Code: test.code, FileName: test.file}}, nil)
		})
	}
}

// TestIsKnownNonArrayUnicornDefaults covers the v80 isKnownNonArray policies:
// plain assignments and JSDoc declarations are read, JSDoc casts are not, and a
// call has a static value only through Object.freeze/preventExtensions/seal.
func TestIsKnownNonArrayUnicornDefaults(t *testing.T) {
	for _, test := range []struct {
		name, code, file string
		nonArray, skip   bool
	}{
		{"assignment", "let a; check((a = new Set()));", "case.js", true, false},
		{"assignment-array", "let a; check((a = []));", "case.js", false, false},
		{"compound-assignment", "let a; check((a += new Set()));", "case.js", false, false},
		{"logical", "check(new Map() || new Set());", "case.js", true, false},
		{"logical-unknown", "check(x || new Set());", "case.js", false, false},
		{"jsdoc-const", "/** @type {Set<number>} */ const s = x; check(s);", "case.js", true, false},
		{"jsdoc-let", "/** @type {Set<number>} */ let s; check(s);", "case.js", true, false},
		{"jsdoc-unknown", "/** @type {Foo} */ const s = new Set(); check(s);", "case.js", false, true},
		{"jsdoc-statement-list", "/** @type {Set<number>} */ var s, t; check(s);", "case.js", false, false},
		{"jsdoc-declarator-list", "var /** @type {Set<number>} */ s, t; check(s);", "case.js", true, false},
		// Unicorn ignores an ambiguous annotation and reads only the closest
		// attached comment; disable directives are transparent.
		{"jsdoc-duplicate-type", "/** @type {Set<number>}\n * @type {number[]} */ const s = [10, 2, 1]; check(s);", "case.js", false, false},
		{"jsdoc-duplicate-type-reversed", "/** @type {number[]}\n * @type {Set<number>} */ const s = { sort() {} }; check(s);", "case.js", true, true},
		{"jsdoc-duplicate-type-ts", "/** @type {number[]}\n * @type {Set<number>} */ const s = { sort() {} }; check(s);", "case.ts", true, true},
		{"jsdoc-hidden-by-comment", "/** @type {number[]} */\n// no longer an array\nconst s = { sort() {} }; check(s);", "case.js", true, true},
		{"jsdoc-hidden-by-block-comment", "/** @type {Set<number>} */\n/* now an array */\nconst s = [10, 2, 1]; check(s);", "case.js", false, false},
		{"jsdoc-hidden-by-comment-ts", "/** @type {Set<number>} */\n// now an array\nconst s = [10, 2, 1]; check(s);", "case.ts", false, false},
		{"jsdoc-closest", "/** @type {number[]} */\n/** @type {Set<number>} */\nconst s = x; check(s);", "case.js", true, false},
		{"jsdoc-directive", "/** @type {Set<number>} */\n// eslint-disable-next-line no-undef\nconst s = x; check(s);", "case.js", true, false},
		{"jsdoc-same-line", "foo(); /** @type {Set<number>} */ const s = x; check(s);", "case.js", true, false},
		{"jsdoc-no-type", "/** @deprecated */ const s = [10, 2, 1]; check(s);", "case.js", false, false},
		{"jsdoc-empty", "/** */ const s = [10, 2, 1]; check(s);", "case.js", false, false},
		{"jsdoc-param", "/** @param {Set<number>} s */ function f(s) { check(s); }", "case.js", true, false},
		{"jsdoc-param-duplicate", "/** @param {Set<number>} s\n * @param {number[]} s */ function f(s) { check(s); }", "case.js", false, false},
		{"jsdoc-param-other", "/** @param {Set<number>} t\n * @param {Set<number>} s */ function f(s, t) { check(s); }", "case.js", true, false},
		{"jsdoc-param-optional", "/** @param {Set<number>} [s] */ function f(s) { check(s); }", "case.js", true, false},
		{"jsdoc-param-hidden", "/** @param {Set<number>} s */\n// changed\nfunction f(s) { check(s); }", "case.js", false, false},
		{"jsdoc-param-inline", "function f(/** @type {Set<number>} */ s) { check(s); }", "case.js", true, false},
		{"jsdoc-param-inline-wins", "/** @param {number[]} s */ function f(/** @type {Set<number>} */ s) { check(s); }", "case.js", true, false},
		{"jsdoc-param-closure", "/** @param {function(): Set<number>} make */ function f(make) { check(make()); }", "case.js", true, false},
		{"jsdoc-param-closure-type", "/** @param {Set<number>} make */ function f(/** @type {function(): Set<number>} */ make) { check(make()); }", "case.js", true, false},
		{"jsdoc-returns", "/** @returns {Set<number>} */ function make() {} check(make());", "case.js", true, false},
		{"jsdoc-returns-ts", "/** @returns {Set<number>} */ function make() {} check(make());", "case.ts", true, true},
		{"jsdoc-returns-duplicate", "/** @returns {Set<number>}\n * @return {number[]} */ function make() {} check(make());", "case.js", false, false},
		{"jsdoc-returns-hidden", "/** @returns {Set<number>} */\n// changed\nfunction make() {} check(make());", "case.js", false, false},
		{"jsdoc-returns-statement", "/** @returns {Set<number>} */ const make = () => {}; check(make());", "case.js", true, false},
		{"jsdoc-returns-native", "function make(): Set<number> {} check(make());", "case.ts", true, true},
		{"jsdoc-callable-type", "/** @type {() => Set<number>} */ const make = x; check(make());", "case.js", true, false},
		{"jsdoc-callable-type-duplicate", "/** @type {() => Set<number>}\n * @type {() => number[]} */ const make = x; check(make());", "case.js", false, false},
		{"jsdoc-callable-param", "/** @param {() => Set<number>} make */ function f(make) { check(make()); }", "case.js", true, false},
		{"jsdoc-callable-param-optional", "/** @param {() => Set<number>} [make] */ function f(make) { check(make()); }", "case.js", false, false},
		{"jsdoc-cast", "check(/** @type {Set<number>} */ (x));", "case.js", false, false},
		{"jsdoc-cast-const", "const s = /** @type {Set<number>} */ (x); check(s);", "case.js", false, false},
		{"bigint", "check(BigInt(1));", "case.js", false, true},
		{"number", "check(Number(1));", "case.js", false, true},
		{"math", "check(Math.abs(1));", "case.js", false, true},
		{"object", "check(Object());", "case.js", false, true},
		{"local-call", "check(make(1));", "case.js", false, false},
		{"freeze-object", "check(Object.freeze({}));", "case.js", true, true},
		{"seal-string", "check(Object.seal('a'));", "case.js", true, true},
		{"prevent-extensions-array", "check(Object.preventExtensions([]));", "case.js", false, false},
		{"freeze-computed", "check(Object['freeze']({}));", "case.js", false, true},
		{"freeze-optional", "check(Object.freeze?.({}));", "case.js", false, true},
		{"freeze-arguments", "check(Object.freeze({}, {}));", "case.js", false, true},
		{"assign", "check(Object.assign({}));", "case.js", false, false},
		{"typescript-assignment", "let a: unknown; check((a = new Set()));", "case.ts", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRule := rule.Rule{Name: "test/known-non-array", Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				seen := false
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						callee := node.Expression()
						if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
							return
						}
						seen = true
						argument := node.Arguments()[0]
						if IsKnownNonArray(ctx, argument) != test.nonArray {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Incorrect known non-array classification."})
						}
						// Ports of older Unicorn versions keep their static-value policy.
						if ShouldSkipKnownNonArrayReceiver(ctx, argument) != test.skip {
							ctx.ReportNode(node, rule.RuleMessage{Id: "skip", Description: "Incorrect known non-array receiver skip."})
						}
					},
					rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
						if !seen {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing classification input."})
						}
					},
				}
			}}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule, []rule_tester.ValidTestCase{{Code: test.code, FileName: test.file}}, nil)
		})
	}
}

func parseTestSource(code string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)
}

func parseTestJavaScript(code string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.js",
		PathKey:  "/test.js",
	}, code, core.ScriptKindJS)
}

func findTestNode(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if utils.TrimmedNodeText(sourceFile, node) == text {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(sourceFile.AsNode())
	if found == nil {
		t.Fatalf("missing node with text %q", text)
	}
	return found
}

func findTestCall(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if ast.IsCallExpression(node) && utils.TrimmedNodeText(sourceFile, node) == text {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(sourceFile.AsNode())
	if found == nil {
		t.Fatalf("missing call with text %q", text)
	}
	return found
}

func TestIsStaticPrimitiveArgument(t *testing.T) {
	sourceFile := parseTestSource(`
consume("value");
consume(1);
consume(null);
consume({});
consume(value);
`)
	evaluator := staticeval.NewStaticStringEvaluatorWithoutScope()

	for _, test := range []struct {
		text string
		want bool
	}{
		{text: `"value"`, want: true},
		{text: "1", want: true},
		{text: "null", want: true},
		{text: "{}", want: false},
		{text: "value", want: false},
	} {
		node := findTestNode(t, sourceFile, test.text)
		if got := IsStaticPrimitiveArgument(evaluator, node); got != test.want {
			t.Fatalf("IsStaticPrimitiveArgument(%q) = %v, want %v", test.text, got, test.want)
		}
	}

	if IsStaticPrimitiveArgument(evaluator, nil) {
		t.Fatal("nil expression must not be treated as a static primitive")
	}
	if IsStaticPrimitiveArgument(nil, findTestNode(t, sourceFile, "1")) {
		t.Fatal("nil evaluator must not treat an expression as a static primitive")
	}
}

func TestPlainParameterIdentifierAndIsSameIdentifier(t *testing.T) {
	sourceFile := parseTestSource(`
array.flatMap((value?: unknown) => ((value)));
array.flatMap((value = []) => value);
array.flatMap((...values) => values);
array.flatMap(([value]) => value);
array.flatMap((asserted: unknown) => asserted!);
`)

	typedArrow := findTestNode(t, sourceFile, "(value?: unknown) => ((value))")
	typedParameter := typedArrow.Parameters()[0]
	identifier := PlainParameterIdentifier(typedParameter)
	if identifier == nil || identifier.Text() != "value" {
		t.Fatal("typed optional parameter should expose its identifier")
	}
	if !IsSameIdentifier(identifier, typedArrow.Body()) {
		t.Fatal("parenthesized body identifier should match the parameter")
	}

	for _, parameterText := range []string{"value = []", "...values", "[value]"} {
		parameter := findTestNode(t, sourceFile, parameterText)
		if got := PlainParameterIdentifier(parameter); got != nil {
			t.Fatalf("PlainParameterIdentifier(%q) = %q, want nil",
				parameterText, got.Text())
		}
	}

	assertedArrow := findTestNode(t, sourceFile, "(asserted: unknown) => asserted!")
	if IsSameIdentifier(
		PlainParameterIdentifier(assertedArrow.Parameters()[0]),
		assertedArrow.Body(),
	) {
		t.Fatal("TypeScript assertion wrappers must not be transparent")
	}
}

func TestNodeMatchesPathNestedBoundaries(t *testing.T) {
	tests := []struct {
		text, path string
		want       bool
	}{
		{text: "utils.deep.flat", path: "utils.deep.flat", want: true},
		{text: "utils.deep.flat", path: "utils..deep.flat"},
		{text: "(utils.deep).flat", path: "utils.deep.flat", want: true},
		{text: "utils?.deep.flat", path: "utils.deep.flat"},
		{text: "utils.deep?.flat", path: "utils.deep.flat"},
		{text: `utils["deep"].flat`, path: "utils.deep.flat"},
		{text: "(utils)", path: "\uFEFF utils\u00A0", want: true},
		{text: "utils", path: "utils.deep"},
		{text: "utils", path: ""},
		{text: "utils.deep", path: "utils"},
		{text: "utils()", path: "utils"},
		{text: "utils()", path: "utils.deep"},
		{text: "utils as unknown", path: "utils"},
		{text: "this", path: "this", want: true},
		{text: "this", path: "this.deep"},
		{text: "super", path: "super", want: true},
		{text: "super", path: "super.deep"},
		{text: "import.meta", path: "import.meta", want: true},
		{text: "import.meta", path: "import"},
		{text: "import.meta.last", path: "import.meta.last", want: true},
	}
	for _, test := range tests {
		sourceFile := parseTestSource(test.text + ";")
		if test.text == "super" {
			sourceFile = parseTestSource("class A extends B { method() { super.call(); } }")
		}
		node := findTestNode(t, sourceFile, test.text)
		if got := NodeMatchesPath(node, test.path); got != test.want {
			t.Fatalf("NodeMatchesPath(%q, %q) = %v, want %v", test.text, test.path, got, test.want)
		}
	}
}

func TestJSDocWrappersAreTransparentInMemberPaths(t *testing.T) {
	sourceFile := parseTestJavaScript(`
(/** @type {any} */ utils).deep.flat(value);
(/** @type {typeof Array} */ Array).prototype.concat.apply([], value);
`)

	flattenCall := findTestCall(
		t,
		sourceFile,
		`(/** @type {any} */ utils).deep.flat(value)`,
	)
	if !NodeMatchesPath(flattenCall.AsCallExpression().Expression, "utils.deep.flat") {
		t.Fatal("JSDoc wrapper in a configured-function path should be transparent")
	}

	applyCall := findTestCall(
		t,
		sourceFile,
		`(/** @type {typeof Array} */ Array).prototype.concat.apply([], value)`,
	)
	twoArguments := 2
	matched, ok := MatchDotMethodCall(applyCall, DotMethodCallOptions{
		Method:          "apply",
		ArgumentsLength: &twoArguments,
	})
	if !ok || !IsArrayPrototypeProperty(matched.Object, "concat") {
		t.Fatal("JSDoc wrapper in Array.prototype.concat should be transparent")
	}
}

func TestShouldAddParenthesesToMemberExpressionObject(t *testing.T) {
	tests := []struct {
		name string
		code string
		want bool
	}{
		{name: "identifier", code: "consume(value)", want: false},
		{name: "call", code: "consume(getValue())", want: false},
		{name: "dynamic import", code: "consume(import('value'))", want: true},
		{name: "function expression", code: "consume(function(){})", want: false},
		{name: "new with arguments", code: "consume(new Value())", want: false},
		{name: "new without arguments", code: "consume(new Value)", want: true},
		{name: "decimal integer", code: "consume(1)", want: true},
		{name: "decimal fraction", code: "consume(1.5)", want: false},
		{name: "hex integer", code: "consume(0x1)", want: false},
		{name: "object", code: "consume({value: 1})", want: true},
		{name: "class", code: "consume(class {})", want: true},
		{name: "arrow", code: "consume(value => value)", want: true},
		{name: "conditional", code: "consume(flag ? left : right)", want: true},
		{name: "update", code: "consume(++value)", want: true},
		{name: "string", code: `consume("value")`, want: false},
		{name: "regular expression", code: "consume(/value/)", want: false},
		{name: "bigint", code: "consume(1n)", want: false},
		{name: "template", code: "consume(`value`)", want: false},
		{name: "boolean", code: "consume(true)", want: false},
		{name: "null", code: "consume(null)", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseTestSource(test.code)
			call := findTestCall(t, sourceFile, test.code)
			if !ast.IsCallExpression(call) || len(call.Arguments()) != 1 {
				t.Fatalf("%q is not a one-argument call", test.code)
			}
			if got := ShouldAddParenthesesToMemberExpressionObject(
				sourceFile,
				call.Arguments()[0],
			); got != test.want {
				t.Fatalf("ShouldAddParenthesesToMemberExpressionObject(%q) = %v, want %v",
					test.code, got, test.want)
			}
		})
	}
	for _, test := range []struct {
		code string
		call string
		want bool
	}{
		{`target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`!target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, false},
		{`const f = () => target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`if (target({pattern: /x/}.pattern)) {}`, `target({pattern: /x/}.pattern)`, false},
		{`target(function() {});`, `target(function() {})`, true},
		{`target(import("x"));`, `target(import("x"))`, false},
		{`target((value as RegExp)!);`, `target((value as RegExp)!)`, false},
	} {
		t.Run(test.code, func(t *testing.T) {
			source := parseTestSource(test.code)
			call := findTestCall(t, source, test.call)
			if got := ShouldAddParenthesesToMemberExpressionObjectAt(source, utils.ESTreeRuntimeExpression(call.Arguments()[0]), call.Expression()); got != test.want {
				t.Fatalf("parentheses at replacement position = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSpaceAroundKeywordFixesUsesESTreeTokenClasses(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		target     string
		javascript bool
		wantFixes  int
		wantOutput string
	}{
		{
			name:       "TypeScript as after",
			code:       "const result = consume(value)as unknown;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) as unknown;",
		},
		{
			name:       "TypeScript satisfies after",
			code:       "const result = consume(value)satisfies unknown;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) satisfies unknown;",
		},
		{
			name:       "ECMAScript keyword after",
			code:       "const result = consume(value)instanceof Array;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) instanceof Array;",
		},
		{
			name:       "contextual of before",
			code:       "for (const item of[].concat(value)) {}",
			target:     "[].concat(value)",
			wantFixes:  1,
			wantOutput: "for (const item of [].concat(value)) {}",
		},
		{
			name:       "contextual await before",
			code:       "async function consume() { await[].concat(value); }",
			target:     "[].concat(value)",
			wantFixes:  1,
			wantOutput: "async function consume() { await [].concat(value); }",
		},
		{
			name:       "JSDoc type cast inside parentheses",
			code:       "function clock(){return(/** @type {number} */ (consume(value)));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @type {number} */ (consume(value)));}",
		},
		{
			name:       "JSDoc type cast between keywords",
			code:       "function clock(){return(/** @type {number} */ (consume(value)))in {};}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  2,
			wantOutput: "function clock(){return (/** @type {number} */ (consume(value))) in {};}",
		},
		{
			name:       "JSDoc satisfies cast inside parentheses",
			code:       "function clock(){return(/** @satisfies {number} */ (consume(value)));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @satisfies {number} */ (consume(value)));}",
		},
		{
			name:       "nested JSDoc casts",
			code:       "function clock(){return(/** @type {number} */ (/** @satisfies {number} */ (consume(value))));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @type {number} */ (/** @satisfies {number} */ (consume(value))));}",
		},
		{
			name:       "existing JSDoc keyword spacing",
			code:       "function clock(){return (/** @type {number} */ (consume(value))) in {};}",
			target:     "consume(value)",
			javascript: true,
		},
		{
			name:   "authored TypeScript as is a boundary",
			code:   "function clock(){return(consume(value) as number);}",
			target: "consume(value)",
		},
		{
			name:   "authored TypeScript satisfies is a boundary",
			code:   "function clock(){return(consume(value) satisfies number);}",
			target: "consume(value)",
		},
		{
			name:   "authored TypeScript non-null assertion is a boundary",
			code:   "function clock(){return(consume(value)!);}",
			target: "consume(value)",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseTestSource(test.code)
			if test.javascript {
				sourceFile = parseTestJavaScript(test.code)
			}
			node := findTestCall(t, sourceFile, test.target)
			fixes := SpaceAroundKeywordFixes(sourceFile, node)
			if len(fixes) != test.wantFixes {
				t.Fatalf("SpaceAroundKeywordFixes(%q) returned %d fixes, want %d",
					test.code, len(fixes), test.wantFixes)
			}
			for _, fix := range fixes {
				if fix.Text != " " {
					t.Fatalf("SpaceAroundKeywordFixes(%q) inserted %q, want one space",
						test.code, fix.Text)
				}
			}
			output := test.code
			for i := len(fixes) - 1; i >= 0; i-- {
				fix := fixes[i]
				output = output[:fix.Range.Pos()] + fix.Text + output[fix.Range.End():]
			}
			wantOutput := test.wantOutput
			if wantOutput == "" {
				wantOutput = test.code
			}
			if output != wantOutput {
				t.Fatalf("SpaceAroundKeywordFixes(%q) produced %q, want %q", test.code, output, wantOutput)
			}
		})
	}
}

func TestNeedsSemicolonBeforeExpressionBoundary(t *testing.T) {
	for _, test := range []struct {
		previous string
		want     bool
	}{
		{"const value = function() {}", true},
		{"const value = () => {}", true},
		{"const value = class {}", true},
		{"value = {}", true},
		{"value++", true},
		{"value--", true},
		{"function value() {}", false},
		{"class Value {}", false},
		{"{}", false},
	} {
		t.Run(test.previous, func(t *testing.T) {
			source := parseTestJavaScript(test.previous + "\n1.0.toString()")
			node := findTestNode(t, source, "1.0")
			if got := NeedsSemicolonBefore(source, node, "(1)"); got != test.want {
				t.Fatalf("NeedsSemicolonBefore numeric receiver = %v, want %v", got, test.want)
			}
		})
	}
	for _, code := range []string{
		"if (ready) 1.0.toString()", "while (ready) 1.0.toString()",
		"result = 1.0.toString()", "consume(1.0.toString())", "(1.0).toString()",
	} {
		source := parseTestJavaScript(code)
		if NeedsSemicolonBefore(source, findTestNode(t, source, "1.0"), "(1)") {
			t.Errorf("unexpected statement separator in %q", code)
		}
	}
}

func TestNeedsSemicolonAfterStatement(t *testing.T) {
	for _, test := range []struct {
		code               string
		want, sameLineWant bool
	}{
		{"value++", true, true},
		{"var value = {}", true, true},
		{"export default value", true, true},
		{"function f() { return", true, true},
		{"function f() { throw value", true, true},
		{"do {} while (ready)", true, true},
		{"while (ready) { break", false, true},
		{"while (ready) { continue", false, true},
		{"outer: while (ready) { break outer", true, true},
		{"debugger", false, true},
		{"while (ready) {}", false, false},
		{"function f() {}", false, false},
		{"value++;", false, false},
	} {
		source := parseTestJavaScript(test.code)
		last, ok := utils.TokenBeforePosition(source, len(test.code))
		if !ok {
			t.Fatalf("missing last token in %q", test.code)
		}
		for _, following := range []string{"[0]", "(value)", "/regexp/", "`template`", "+1", "-1", "<T>value"} {
			if got := NeedsSemicolonAfter(source, last, following, false); got != test.want {
				t.Errorf("NeedsSemicolonAfter(%q, %q) = %t, want %t", test.code, following, got, test.want)
			}
		}
		if got := NeedsSemicolonAfter(source, last, "value", true); got != test.sameLineWant {
			t.Errorf("same-line separator after %q = %t, want %t", test.code, got, test.sameLineWant)
		}
		if NeedsSemicolonAfter(source, last, "value", false) {
			t.Errorf("unexpected separator before a new line after %q", test.code)
		}
		for _, following := range []string{"", ";", "}"} {
			for _, sameLine := range []bool{false, true} {
				if NeedsSemicolonAfter(source, last, following, sameLine) {
					t.Errorf("unexpected separator before %q after %q", following, test.code)
				}
			}
		}
	}
}

func TestNeedsSemicolonBeforeTypeScriptBoundary(t *testing.T) {
	for _, test := range []struct {
		previous string
		want     bool
	}{
		{"value<string>", true},
		{"value<Array<string>>", true},
		{"value<Map<string, Array<number>>>", true},
		{"new Foo<string>", true},
		{"value!", true},
		{"value!.property!", true},
		{"value<string>;", false},
		{"value!;", false},
		{"type Value = Box<string>", false},
		{"interface Value<T> {}", false},
		{"function value<T>() {}", false},
	} {
		t.Run(test.previous, func(t *testing.T) {
			source := parseTestSource(test.previous + "\n1.0.toString()")
			node := findTestNode(t, source, "1.0")
			for _, replacement := range []string{"(1)", "<number>1"} {
				if got := NeedsSemicolonBefore(source, node, replacement); got != test.want {
					t.Errorf("NeedsSemicolonBefore(%q) = %v, want %v", replacement, got, test.want)
				}
			}
		})
	}
}

func TestIsSameReference(t *testing.T) {
	for _, test := range []struct {
		left, right string
		want        bool
	}{
		{`a["b" + "c"]`, `a.bc`, true},
		{`a[1 + 1]`, `a[2]`, true},
		{`a[key]`, `a[key]`, true},
		{`a[key]`, `a.other`, false},
		{`a.b`, `a["b" as string]`, false},
		{`a?.b`, `(a as Box).b`, true},
		{`a.#b`, `a.#b`, true},
		{`a.#b`, `a.b`, false},
		{`a()`, `a()`, false},
		{`this.a`, `this.a`, true},
		{`a[unknown + "b"]`, `a[unknown + "b"]`, false},
	} {
		t.Run(test.left+"/"+test.right, func(t *testing.T) {
			source := parseTestSource("const left = " + test.left + "; const right = " + test.right + ";")
			left := source.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			right := source.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			if got := IsSameReference(left, right); got != test.want {
				t.Fatalf("IsSameReference = %v, want %v", got, test.want)
			}
		})
	}
	if IsSameReference(nil, nil) {
		t.Fatal("nil references must not match")
	}
}

func TestIsSameComparisonOperand(t *testing.T) {
	for _, test := range []struct {
		left, right string
		want        bool
	}{
		{`a.b`, `a["b" as string]`, true},
		{`a["b" + "c"]`, `(a as Box).bc`, true},
		{`a[key as string]`, `a[key]`, true},
		{`fn<number>`, `fn<string>`, true},
		{`(fn<number>).value`, `fn.value`, true},
		{"`a\\u0062`", `"ab"`, true},
		{"`ab`", `"cd"`, false},
		{`a.#value`, `a["#value"]`, false},
		{`a[key]`, `a[other]`, false},
		{`get()`, `get()`, false},
	} {
		t.Run(test.left+"/"+test.right, func(t *testing.T) {
			source := parseTestSource("const left = " + test.left + "; const right = " + test.right + ";")
			left := source.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			right := source.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			if got := IsSameComparisonOperand(left, right); got != test.want {
				t.Fatalf("IsSameComparisonOperand = %v, want %v", got, test.want)
			}
		})
	}
	if IsSameComparisonOperand(nil, nil) {
		t.Fatal("nil operands must not match")
	}
}
