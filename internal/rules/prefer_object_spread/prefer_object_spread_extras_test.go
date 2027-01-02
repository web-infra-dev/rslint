package prefer_object_spread

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// TestPreferObjectSpreadExtras locks in branches and edge shapes that the
// upstream test suite doesn't exercise. Each case carries an inline comment
// pointing at the specific branch / Dimension 4 row / tsgo AST quirk it
// covers, so future refactors can't silently regress them without breaking a
// named lock-in.
//
// Dimension 3 (autofix boundaries around side-effecting arguments) is N/A for
// this rule: upstream's fixer has no side-effect bail-out — it always
// autofixes every reported Object.assign call, so there is nothing to lock in
// beyond the comment-preservation cases already migrated in the upstream
// file. Declaration/container-form rows (class/function shape) are also N/A:
// this rule only ever matches a CallExpression callee, never a declaration.
func TestPreferObjectSpreadExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferObjectSpreadRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: numeric-literal key does not match "assign" ----
			{Code: `Object[0]({}, foo)`},
			// ---- Pre-filter / fast-path lock-in: ordinary calls passing object literals with unrelated globals ----
			{Code: `const href = window.location; foo({ a: 1 }, b); obj.bar({ a: 1 }); Object.keys({ a: 1 });`},
			{Code: `const fn = (x) => x; fn({ a: 1 });`},
			{Code: `const Object = { assign: () => ({}) }; Object.assign({}, foo);`},

			// ---- Branch lock-in: "Object" shadowed by a function parameter ----
			{Code: `function f(Object) { return Object.assign({}, a); }`},

			// ---- Branch lock-in: "Object" declared off via languageOptions.globals ----
			{Code: `Object.assign({}, foo)`, Globals: map[string]any{"Object": "off"}},

			// ---- Branch lock-in: "globalThis" declared off via languageOptions.globals ----
			{Code: `globalThis.Object.assign({}, foo)`, Globals: map[string]any{"globalThis": "off"}},

			// ---- Branch lock-in: "window" declared off via languageOptions.globals ----
			{Code: `window.Object.assign({}, foo)`, Globals: map[string]any{"window": "off"}},

			// ---- Branch lock-in: an undeclared host global is not assumed ----
			{Code: `window.Object.assign({}, foo)`},

			// ---- Branch lock-in: "window" shadowed by a function parameter ----
			{Code: `function f(window) { return window.Object.assign({}, a); }`, Globals: map[string]any{"window": "readonly"}},

			// ---- Member-name evaluation: a computed member name that cannot
			// be statically folded must not match ----
			{Code: `Object["as" + sign]({}, foo)`},
			// ---- Upstream ReferenceTracker resolves computed keys without a
			// variable scope ----
			{Code: `const key = "assign"; Object[key]({}, foo);`},
			{Code: `const opts = { method: "assign" }; function setMethod(o) { o.method = "is"; } setMethod(opts); const equal = Object[opts.method]({}, source);`},
			{Code: `let calls = 0; const key = "assign"; const copy = Object[(calls++, key)]({}, source);`},
			// ---- Pure literal-key evaluation also rejects side-effecting
			// subexpressions, getters, and prototype reads in computed keys so
			// autofixing the callee cannot drop side effects or trust prototypes ----
			{Code: `let calls = 0; const copy = Object[(calls++, "assign")]({}, source);`},
			{Code: `let key; const copy = Object[key = "assign"]({}, source);`},
			{Code: `const copy = Object[({ get method() { sideEffect(); return "assign"; } }).method]({}, source);`},
			{Code: `const copy = Object[([sideEffect(), "assign"])[1]]({}, source);`},
			{Code: `const copy = Object[({ a: sideEffect(), method: "assign" }).method]({}, source);`},
			{Code: `const copy = Object[({}).toString]({}, source);`},
			{Code: `const copy = Object[({}).missing ?? "assign"]({}, source);`},
			{Code: `const copy = Object[([, "assign"][0]) ?? "assign"]({}, source);`},
			{Code: `const copy = Object[({ __proto__: { method: "assign" } }).method]({}, source);`},
			{Code: `const copy = Object[({ __proto__: { a: sideEffect() }, method: "assign" }).method]({}, source);`},
			{Code: `const copy = Object[["assign"][[0]]]({}, source);`},
			// ---- Optional-chain computed keys still reject getters, side effects,
			// inherited properties, array holes, non-matching nullish results,
			// optional calls, and scoped variables ----
			{Code: `const copy = Object[({ get m() { return "assign"; } })?.m]({}, source);`},
			{Code: `const copy = Object[({ m: sideEffect(), n: "assign" })?.n]({}, source);`},
			{Code: `const copy = Object[sideEffect()?.m ?? "assign"]({}, source);`},
			{Code: `const copy = Object[null?.[sideEffect()] ?? "assign"]({}, source);`},
			{Code: `const copy = Object[({})?.toString]({}, source);`},
			{Code: `const copy = Object[([, "assign"])?.[0]]({}, source);`},
			{Code: `const copy = Object[(null)?.m]({}, source);`},
			{Code: `const copy = Object[(undefined)?.m]({}, source);`},
			{Code: `const copy = Object[(undefined)?.m ?? "assign"]({}, source);`},
			{Code: `const copy = Object[(() => "assign")?.()]({}, source);`},
			{Code: `const copy = Object[null?.().m ?? "assign"]({}, source);`},
			{Code: `const copy = Object[((null)?.m).n ?? "assign"]({}, source);`},
			{Code: `const o = { m: "assign" }; const copy = Object[o?.m]({}, source);`},
			{Code: `const x = null; const copy = Object[x?.m ?? "assign"]({}, source);`},

			// ---- Alias tracking: a computed destructured property name that
			// cannot be statically folded must not match ----
			{Code: `const { [key]: a } = Object; a({}, foo)`},

			// ---- Modified-global tracking: a bare write to the global
			// `Object` stops tracking every reference positioned after it
			// (calls before the write still match — see the invalid section) ----
			{Code: `Object = {}; Object.assign({}, foo);`},
			{Code: `Object ||= {}; Object.assign({}, foo);`},

			// ---- Modified-global tracking: same for a written global-object
			// entry name ----
			{Code: `window = {}; window.Object.assign({}, foo);`, Globals: map[string]any{"window": "writable"}},

			// ---- Modified-global tracking: an alias whose initializer reads
			// the global after it was modified must not match (capture-position
			// semantics; contrast with the capture-before-write invalid case) ----
			{Code: `Object = {}; const o = Object; o.assign({}, foo);`},

			// ---- Modified-global tracking: for-of assignment targets and
			// destructuring-assignment targets count as writes too ----
			{Code: `for (Object of xs); Object.assign({}, foo)`},
			{Code: `({ Object } = x); Object.assign({}, foo)`},

			// ---- Global-object tracking: an alias of something that is not a
			// global object must not match ----
			{Code: `const g = foo; g.Object.assign({}, x)`},

			// ---- Global-object tracking: destructuring `Object` off a
			// non-global source must not match ----
			{Code: `const { Object: O } = foo; O.assign({}, x)`},

			// ---- Branch lock-in: nested Object.assign whose own "Object" is
			// shadowed by an inner function parameter — the outer call still
			// matches, the inner one must not (scope boundary correctness) ----
			{Code: `(function (Object) { return Object.assign({}, x); })()`},

			// ---- Alias tracking: the last write before the call assigns a
			// non-Object value, so the alias no longer matches at that point ----
			{Code: `let o = Object; o = foo; o.assign({}, bar)`},

			// ---- Alias tracking: same for a reassigned Object.assign alias ----
			{Code: `let assign = Object.assign; assign = foo; assign({}, bar)`},

			// ---- Flow tracking: a local write positioned after the call does
			// not make the alias match at the call site ----
			{Code: `let o; o.assign({}, x); o = Object;`},

			// ---- Flow tracking: compound assignment is an opaque write ----
			{Code: `let o = foo; o = Object; o ||= bar; o.assign({}, x)`},

			// ---- Flow tracking: destructuring-assignment writes are opaque ----
			{Code: `let assign; ({ assign } = Object); assign({}, x)`},

			// ---- Cycle safety: mutually- and self-referential alias chains
			// must resolve to unknown instead of recursing forever ----
			{Code: `var a = b; var b = a; b.assign({}, x)`},
			{Code: `var a = a; a.assign({}, x)`},

			// ---- Nested destructuring: a default value means the bound value
			// cannot be tracked ----
			{Code: `const { Object: { assign } = {} } = globalThis; assign({}, x)`},

			// ---- Nested destructuring: a non-global root must not match ----
			{Code: `const { Object: { assign } } = foo; assign({}, x)`},

			// ---- Alias tracking: destructuring a property other than
			// "assign" off Object must not match ----
			{Code: `const {keys} = Object; keys({}, bar)`},

			// ---- Alias tracking: rest element in a destructure off Object
			// must not match (DotDotDotToken guard) ----
			{Code: `const {...rest} = Object; rest.assign({}, bar)`},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Dimension 4: parenthesized receiver, single and multi-level ----
			{
				Code:   `(Object).assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `((Object)).assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Dimension 4: TS non-null assertion on the receiver ----
			{
				Code:   `Object!.assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Dimension 4: TS type-expression wrapper on the receiver ----
			{
				Code:   `(Object as any).assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Dimension 4: optional chain forms ----
			{
				Code:   `Object?.assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `Object.assign?.({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Dimension 4 / element-access key forms: bracket string and
			// static-template-literal property name for "assign" ----
			{
				Code:   `Object['assign']({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   "Object[`assign`]({}, foo)",
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: globalThis.Object.assign reached through a
			// bracket access on the "Object" hop ----
			{
				Code:   `globalThis['Object'].assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: needsWrappingParens default arm for a
			// non-assignment BinaryExpression operator other than "+"/comma
			// (already covered upstream) — nullish-coalescing here ----
			{
				Code:   `let a = foo ?? Object.assign({}, bar)`,
				Output: []string{`let a = foo ?? ({ ...bar})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 16}},
			},

			// ---- Branch lock-in: needsSpreadParens must NOT double-wrap an
			// argument that is already parenthesized ----
			{
				Code:   `Object.assign({}, (a ? b : c))`,
				Output: []string{`({ ...(a ? b : c)})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: object argument's own trailing comma
			// (properties.length > 0 disjunct of the comma-dedup check, as
			// opposed to the properties.length === 0 disjunct already covered
			// upstream by the empty-object cases) ----
			{
				Code:   `Object.assign({ a: 1, }, b)`,
				Output: []string{`({a: 1, ...b})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Dimension 4: string-literal object-argument property key
			// (not just computed / identifier / numeric, already covered
			// upstream) ----
			{
				Code:   `Object.assign({}, { "foo-bar": 1 })`,
				Output: []string{`({ "foo-bar": 1})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Real-user: common props-merge pattern (default props
			// merged with an instance's own props) ----
			{
				Code:   `const props = Object.assign({}, defaultProps, this.props);`,
				Output: []string{`const props = { ...defaultProps, ...this.props};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 15}},
			},
			// ---- Pre-filter soundness: unicode-escaped global identifiers must not be skipped ----
			{
				// cspell:disable-next-line
				Code:   `\u004fbject.assign({}, foo);`,
				Output: []string{`({ ...foo});`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `global\u0054his.Object.assign({}, foo);`,
				Output: []string{`({ ...foo});`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				// cspell:disable-next-line
				Code:    `const w = win\u0064ow; w["Obje" + "ct"]["as" + "sign"]({}, foo);`,
				Globals: map[string]any{"window": "readonly"},
				Output:  []string{`const w = win\u0064ow; ({ ...foo});`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 24}},
			},

			// ---- Real-user: Object.assign nested as a call argument (legacy
			// React setState pattern), exercising the "parent is a
			// CallExpression" no-extra-parens branch with real member
			// expressions rather than bare identifiers ----
			{
				Code:   `this.setState(Object.assign({}, this.state, { loading: true }));`,
				Output: []string{`this.setState({ ...this.state, loading: true});`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 15}},
			},

			// ---- Branch lock-in: a multi-byte UTF-8 property name butts
			// directly against the object literal's closing brace — the
			// boundary walk must decode whole runes, not individual UTF-8
			// bytes, or it corrupts the fix into invalid UTF-8 ----
			{
				Code:   "Object.assign({}, {à})",
				Output: []string{"({ à})"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: a comment sits between the last property
			// and the object argument's own trailing comma — the
			// trailing-comma probe must skip comments (like the
			// separator-comma probe already does), not just whitespace, or
			// it leaves a stray double comma in the fix ----
			{
				Code:   "Object.assign({a: 1 /* x */,}, {b: 2})",
				Output: []string{"({a: 1 /* x */, b: 2})"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: TS assertion on the whole `Object.assign`
			// callee (not just the `Object` receiver, already covered above)
			// ----
			{
				Code:   `(Object.assign as any)({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Branch lock-in: needsWrappingParens for a
			// ComputedPropertyName parent — tsgo wraps a computed key's
			// expression in its own node, unlike a normal property value, so
			// it needs its own no-wrap case alongside PropertyAssignment ----
			{
				Code:   `const o = {[Object.assign({}, a)]: 1};`,
				Output: []string{`const o = {[{ ...a}]: 1};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 13}},
			},

			// ---- Alias tracking: `Object` receiver reached through a stable
			// `let` alias (ESLint's ReferenceTracker follows this; mirrors
			// isObjectReference's evaluator.ResolveIdentifierInitializer
			// path) ----
			{
				Code:   `let o = Object; o.assign({}, foo)`,
				Output: []string{`let o = Object; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 17}},
			},

			// ---- Alias tracking: `Object.assign` itself reached through a
			// stable `const` alias, including across a nested function scope
			// ----
			{
				Code:   `const assign = Object.assign; assign({}, foo)`,
				Output: []string{`const assign = Object.assign; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 31}},
			},
			{
				Code:   `function g() { const assign = Object.assign; return assign({}, foo); }`,
				Output: []string{`function g() { const assign = Object.assign; return { ...foo}; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 53}},
			},

			// ---- Alias tracking: `assign` destructured off `Object`, both
			// shorthand and renamed, and regardless of const/let/var ----
			{
				Code:   `const {assign} = Object; assign({}, foo)`,
				Output: []string{`const {assign} = Object; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 26}},
			},
			{
				Code:   `var {assign: a} = Object; a({}, foo)`,
				Output: []string{`var {assign: a} = Object; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 27}},
			},

			// ---- Alias tracking: trailing comma-operator sequence around
			// the Object.assign reference (`unwrapValue`'s comma-descent),
			// including a multi-comma chain ----
			{
				Code:   `(0, Object.assign)({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `(1, 2, Object.assign)({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `(0, Object).assign({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Member-name evaluation: computed member name folded by the
			// static string evaluator (`"as" + "sign"` and pure fresh literal
			// own data property reads), like ESLint's getStaticValue-based
			// ReferenceTracker ----
			{
				Code:   `Object["as" + "sign"]({}, foo)`,
				Output: []string{`({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `const copy = Object[["assign"][0]]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[({method:"assign"}).method]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[({m:"assign"})?.m]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[["assign"]?.[0]]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[(null)?.m ?? "assign"]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[(void 0)?.m ?? "assign"]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[(void 0)?.["m"] ?? "assign"]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[null?.a?.b ?? "assign"]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},
			{
				Code:   `const copy = Object[({ m: null })?.m?.n ?? "assign"]({}, source);`,
				Output: []string{`const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 14}},
			},

			// ---- Alias tracking: `Object` receiver reached through a
			// multi-hop alias chain (P -> O -> Object) ----
			{
				Code:   `const O = Object; const P = O; P.assign({}, foo)`,
				Output: []string{`const O = Object; const P = O; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 32}},
			},

			// ---- Alias tracking: `assign` destructured off `Object` via a
			// string-literal and a statically-folded computed property name ----
			{
				Code:   `const { "assign": a } = Object; a({}, foo)`,
				Output: []string{`const { "assign": a } = Object; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 33}},
			},
			{
				Code:   `const { ["as" + "sign"]: b } = Object; b({}, foo)`,
				Output: []string{`const { ["as" + "sign"]: b } = Object; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 40}},
			},
			{
				Code:   `const { [ ["assign"][0] ]: merge } = Object; const copy = merge({}, source);`,
				Output: []string{`const { [ ["assign"][0] ]: merge } = Object; const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 59}},
			},
			{
				Code:   `const { [ ({method:"assign"}).method ]: merge } = Object; const copy = merge({}, source);`,
				Output: []string{`const { [ ({method:"assign"}).method ]: merge } = Object; const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 72}},
			},
			{
				Code:   `const { [ ({m:"assign"})?.m ]: merge } = Object; const copy = merge({}, source);`,
				Output: []string{`const { [ ({m:"assign"})?.m ]: merge } = Object; const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 63}},
			},
			{
				Code:   `const { [ ["assign"]?.[0] ]: merge } = Object; const copy = merge({}, source);`,
				Output: []string{`const { [ ["assign"]?.[0] ]: merge } = Object; const copy = { ...source};`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 61}},
			},

			// ---- Global-object entries: window / self / global alongside the
			// globalThis case already covered above ----
			{
				Code:    `window.Object.assign({}, foo)`,
				Globals: map[string]any{"window": "readonly"},
				Output:  []string{`({ ...foo})`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:    `self.Object.assign({}, foo)`,
				Globals: map[string]any{"self": "readonly"},
				Output:  []string{`({ ...foo})`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:    `global.Object.assign({}, foo)`,
				Globals: map[string]any{"global": "readonly"},
				Output:  []string{`({ ...foo})`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Modified-global tracking: a write to a local binding that
			// shadows `Object` must NOT disable tracking of the real global ----
			{
				Code:   "function f(Object) { Object = {}; }\nObject.assign({}, foo)",
				Output: []string{"function f(Object) { Object = {}; }\n({ ...foo})"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 2, Column: 1}},
			},

			// ---- Global-object tracking: the global object itself reached
			// through a stable local alias ----
			{
				Code:   `const g = globalThis; g.Object.assign({}, foo)`,
				Output: []string{`const g = globalThis; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 23}},
			},

			// ---- Global-object tracking: `Object` destructured off a global
			// object, renamed and shorthand (the shorthand also shadows the
			// global `Object` name, so it must be tracked via the destructure
			// path, not isGlobalIdentifier) ----
			{
				Code:   `const { Object: O } = globalThis; O.assign({}, foo)`,
				Output: []string{`const { Object: O } = globalThis; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 35}},
			},
			{
				Code:   `const { Object } = globalThis; Object.assign({}, foo)`,
				Output: []string{`const { Object } = globalThis; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 32}},
			},

			// ---- __proto__ preservation: a source object literal with a
			// prototype-setting `__proto__:` property must be kept whole
			// behind a spread — unwrapping it into the merged literal would
			// set the result's prototype, which Object.assign never does for
			// a source (its `__proto__:` creates no own properties, so the
			// call copies nothing) ----
			{
				Code:   `Object.assign({}, { __proto__: proto })`,
				Output: []string{`({ ...{ __proto__: proto }})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `Object.assign({}, { "__proto__": proto })`,
				Output: []string{`({ ...{ "__proto__": proto }})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},
			{
				Code:   `Object.assign({}, { __proto__: a }, { b: 1 })`,
				Output: []string{`({ ...{ __proto__: a }, b: 1})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- __proto__ preservation: the FIRST argument keeps
			// unwrapping — its `__proto__:` sets the target's prototype in
			// the original call too, so the merged literal is equivalent ----
			{
				Code:   `Object.assign({ __proto__: base }, foo)`,
				Output: []string{`({__proto__: base, ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- __proto__ preservation: a computed `["__proto__"]` creates
			// an ordinary own property, not a prototype, so the literal still
			// unwraps ----
			{
				Code:   `Object.assign({}, { ["__proto__"]: proto })`,
				Output: []string{`({ ["__proto__"]: proto})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- needsWrappingParens: as the callee of an outer call the
			// fixed literal must be parenthesized (`{ ...foo }()` does not
			// parse), unlike the argument position covered above ----
			{
				Code:   `Object.assign({}, foo)()`,
				Output: []string{`({ ...foo})()`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Modified-global tracking is flow-sensitive: a call before
			// the bare write still matches; the call after it does not ----
			{
				Code:   `Object.assign({}, before); Object = {}; Object.assign({}, after);`,
				Output: []string{`({ ...before}); Object = {}; Object.assign({}, after);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 1}},
			},

			// ---- Modified-global tracking: an alias whose initializer read
			// the global BEFORE the write captured the pristine Object, so
			// the call still matches at runtime ----
			{
				Code:   `const o = Object; Object = {}; o.assign({}, foo);`,
				Output: []string{`const o = Object; Object = {}; ({ ...foo});`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 32}},
			},

			// ---- Flow tracking: a reassigned alias reports the calls made
			// while it held Object and only those ----
			{
				Code:   `let o = Object; o.assign({}, a); o = foo; o.assign({}, b);`,
				Output: []string{`let o = Object; ({ ...a}); o = foo; o.assign({}, b);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 17}},
			},

			// ---- Flow tracking: aliases established by a plain assignment
			// (not a declaration initializer) match too, for both the Object
			// receiver and Object.assign itself ----
			{
				Code:   `let o; o = Object; o.assign({}, x)`,
				Output: []string{`let o; o = Object; ({ ...x})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 20}},
			},
			{
				Code:   `let assign; assign = Object.assign; assign({}, x)`,
				Output: []string{`let assign; assign = Object.assign; ({ ...x})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 37}},
			},

			// ---- Nested destructuring: `assign` bound through a nested
			// pattern off a global object ----
			{
				Code:   `const { Object: { assign } } = globalThis; assign({}, x)`,
				Output: []string{`const { Object: { assign } } = globalThis; ({ ...x})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 44}},
			},

			// ---- Alias chains longer than the old 8-hop cap still resolve
			// (cycle detection replaced the fixed depth limit) ----
			{
				Code:   `const a = Object; const b = a; const c = b; const d = c; const e = d; const f = e; const g = f; const h = g; const i = h; const j = i; j.assign({}, foo)`,
				Output: []string{`const a = Object; const b = a; const c = b; const d = c; const e = d; const f = e; const g = f; const h = g; const i = h; const j = i; ({ ...foo})`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useSpreadMessage", Line: 1, Column: 136}},
			},
		},
	)
}

func TestPreferObjectSpreadEditDemand(t *testing.T) {
	t.Parallel()

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(
		`Object.assign({ first: 1 }, source, { last: 2 });`,
		"edit-demand.ts",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}

	run := func(demand rule.EditDemand) rule.RuleDiagnostic {
		t.Helper()

		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     PreferObjectSpreadRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return PreferObjectSpreadRule.Run(ctx, nil)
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
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(diagnostics))
		}
		return diagnostics[0]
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
	for demand, diagnostic := range map[rule.EditDemand]rule.RuleDiagnostic{
		rule.EditDemandNone:       diagnosticsOnly,
		rule.EditDemandAutofix:    autofixOnly,
		rule.EditDemandSuggestion: suggestionOnly,
	} {
		if got, want := withoutEdits(diagnostic), withoutEdits(allEdits); !reflect.DeepEqual(got, want) {
			t.Errorf("demand %d changed diagnostic identity:\ngot  %#v\nwant %#v", demand, got, want)
		}
	}
	if diagnosticsOnly.FixesPtr != nil || suggestionOnly.FixesPtr != nil {
		t.Fatal("non-autofix demand materialized fixes")
	}
	if autofixOnly.FixesPtr == nil || !reflect.DeepEqual(autofixOnly.FixesPtr, allEdits.FixesPtr) {
		t.Fatal("autofix and all-edits demands produced different fixes")
	}
	if fixes := *allEdits.FixesPtr; len(fixes) < 3 {
		t.Fatalf("fixes = %d, want at least 3", len(fixes))
	}
	for _, diagnostic := range []rule.RuleDiagnostic{diagnosticsOnly, autofixOnly, suggestionOnly, allEdits} {
		if diagnostic.Suggestions != nil {
			t.Fatal("autofix-only rule materialized suggestions")
		}
	}
}

func TestPreferObjectSpreadSourceOnlyComputedKeys(t *testing.T) {
	t.Parallel()

	lintSourceOnly := func(t *testing.T, fileName, code string) []rule.RuleDiagnostic {
		t.Helper()

		root := fixtures.GetRootDir()
		filePath := tspath.ResolvePath(root.Dir, fileName)
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{filePath},
			CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue, Module: core.ModuleKindESNext},
			Host:            host,
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots failed: %v", err)
		}
		if prog.CanProvideTypeChecker(prog.SourceFiles()[0]) {
			t.Fatal("expected a source-only Program with no TypeChecker")
		}

		var sawRuleRun bool
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     prog,
			File:        filePath,
			HasTypeInfo: false,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     PreferObjectSpreadRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						sawRuleRun = true
						if ctx.TypeChecker != nil {
							t.Error("expected nil TypeChecker in source-only mode")
						}
						if ctx.Refs == nil {
							t.Error("expected populated ctx.Refs in source-only mode")
						}
						return PreferObjectSpreadRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(diagnostic rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, diagnostic)
				},
			},
		})
		if !sawRuleRun {
			t.Fatal("rule did not run")
		}
		return diagnostics
	}

	safeCases := []struct {
		name string
		code string
	}{
		{
			name: "mutated-object-property",
			code: `
const source = { x: 1 };
const opts = { method: 'assign' };
function setMethod(o) { o.method = 'is'; }
setMethod(opts);
const equal = Object[opts.method]({}, source);
`,
		},
		{
			name: "sequence-with-local-key",
			code: `
const source = { x: 1 };
let calls = 0;
const key = 'assign';
const copy = Object[(calls++, key)]({}, source);
`,
		},
		{
			name: "sequence-with-literal-rhs",
			code: `
const source = { x: 1 };
let calls = 0;
const copy = Object[(calls++, 'assign')]({}, source);
`,
		},
		{
			name: "local-const-key",
			code: `
const source = { x: 1 };
const key = 'assign';
const copy = Object[key]({}, source);
`,
		},
		{
			name: "assignment-key",
			code: `
const source = { x: 1 };
let key;
const copy = Object[key = 'assign']({}, source);
`,
		},
		{
			name: "getter-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[({ get method() { sideEffect(); return 'assign'; } }).method]({}, source);
`,
		},
		{
			name: "array-element-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[([sideEffect(), 'assign'])[1]]({}, source);
`,
		},
		{
			name: "object-property-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[({ a: sideEffect(), method: 'assign' }).method]({}, source);
`,
		},
		{
			name: "object-proto-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[({ __proto__: { a: sideEffect() }, method: 'assign' }).method]({}, source);
`,
		},
		{
			name: "prototype-property-read",
			code: `
const source = { x: 1 };
const copy = Object[({}).toString]({}, source);
`,
		},
		{
			name: "missing-prototype-fallback",
			code: `
const source = { x: 1 };
const copy = Object[({}).missing ?? 'assign']({}, source);
`,
		},
		{
			name: "array-hole-prototype-fallback",
			code: `
const source = { x: 1 };
const copy = Object[([, 'assign'][0]) ?? 'assign']({}, source);
`,
		},
		{
			name: "destructured-getter-side-effect",
			code: `
const source = { x: 1 };
const { [ ({ get method() { sideEffect(); return 'assign'; } }).method ]: merge } = Object;
const copy = merge({}, source);
`,
		},
		{
			name: "optional-getter-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[({ get m() { return 'assign'; } })?.m]({}, source);
`,
		},
		{
			name: "optional-property-side-effect",
			code: `
const source = { x: 1 };
const copy = Object[({ m: sideEffect(), n: 'assign' })?.n]({}, source);
`,
		},
		{
			name: "optional-inherited-property",
			code: `
const source = { x: 1 };
const copy = Object[({})?.toString]({}, source);
`,
		},
		{
			name: "optional-array-hole",
			code: `
const source = { x: 1 };
const copy = Object[([, 'assign'])?.[0]]({}, source);
`,
		},
		{
			name: "optional-null-receiver",
			code: `
const source = { x: 1 };
const copy = Object[(null)?.m]({}, source);
`,
		},
		{
			name: "optional-undefined-receiver",
			code: `
const source = { x: 1 };
const copy = Object[(undefined)?.m]({}, source);
`,
		},
		{
			name: "optional-call",
			code: `
const source = { x: 1 };
const copy = Object[(() => 'assign')?.()]({}, source);
`,
		},
		{
			name: "optional-scoped-var",
			code: `
const source = { x: 1 };
const o = { m: 'assign' };
const copy = Object[o?.m]({}, source);
`,
		},
		{
			name: "optional-scoped-null-fallback",
			code: `
const source = { x: 1 };
const x = null;
const copy = Object[x?.m ?? 'assign']({}, source);
`,
		},
		{
			name: "optional-receiver-side-effect-fallback",
			code: `
const source = { x: 1 };
const copy = Object[sideEffect()?.m ?? 'assign']({}, source);
`,
		},
		{
			name: "optional-element-key-side-effect-fallback",
			code: `
const source = { x: 1 };
const copy = Object[null?.[sideEffect()] ?? 'assign']({}, source);
`,
		},
		{
			name: "optional-call-chain-fallback",
			code: `
const source = { x: 1 };
const copy = Object[null?.().m ?? 'assign']({}, source);
`,
		},
		{
			name: "optional-undefined-identifier-fallback",
			code: `
const source = { x: 1 };
const copy = Object[(undefined)?.m ?? 'assign']({}, source);
`,
		},
	}

	for _, tc := range safeCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			diagnostics := lintSourceOnly(t, tc.name+".js", tc.code)
			if len(diagnostics) != 0 {
				t.Fatalf("expected 0 diagnostics and 0 autofixes, got %#v", diagnostics)
			}
		})
	}

	positiveCases := []struct {
		name       string
		code       string
		wantFixed  string
		wantColumn int
	}{
		{
			name:       "pure-literal-computed-key",
			code:       `const copy = Object["as" + "sign"]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-array-element-computed-key",
			code:       `const copy = Object[["assign"][0]]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-object-property-computed-key",
			code:       `const copy = Object[({method:"assign"}).method]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-optional-object-property-computed-key",
			code:       `const copy = Object[({m:"assign"})?.m]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-optional-array-element-computed-key",
			code:       `const copy = Object[["assign"]?.[0]]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-optional-null-fallback-computed-key",
			code:       `const copy = Object[(null)?.m ?? "assign"]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-optional-void-fallback-computed-key",
			code:       `const copy = Object[(void 0)?.["m"] ?? "assign"]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-optional-nested-null-chain-fallback-computed-key",
			code:       `const copy = Object[null?.a?.b ?? "assign"]({}, source);`,
			wantFixed:  `const copy = { ...source};`,
			wantColumn: 14,
		},
		{
			name:       "pure-destructured-array-element-key",
			code:       `const { [ ["assign"][0] ]: merge } = Object; const copy = merge({}, source);`,
			wantFixed:  `const { [ ["assign"][0] ]: merge } = Object; const copy = { ...source};`,
			wantColumn: 59,
		},
		{
			name:       "pure-destructured-object-property-key",
			code:       `const { [ ({method:"assign"}).method ]: merge } = Object; const copy = merge({}, source);`,
			wantFixed:  `const { [ ({method:"assign"}).method ]: merge } = Object; const copy = { ...source};`,
			wantColumn: 72,
		},
	}

	for _, tc := range positiveCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			diagnostics := lintSourceOnly(t, tc.name+".js", tc.code)
			if len(diagnostics) != 1 || diagnostics[0].Message.Id != "useSpreadMessage" {
				t.Fatalf("diagnostics = %#v, want 1 useSpreadMessage", diagnostics)
			}
			gotColumn := diagnostics[0].Range.Pos() + 1
			if gotColumn != tc.wantColumn {
				t.Errorf("column = %d, want %d", gotColumn, tc.wantColumn)
			}
			if diagnostics[0].FixesPtr == nil || len(*diagnostics[0].FixesPtr) == 0 {
				t.Fatal("expected autofix for pure literal computed key")
			}
			fixed, _, applied := engine.ApplyRuleFixes(tc.code, diagnostics)
			if !applied || fixed != tc.wantFixed {
				t.Errorf("fixed = (%q, applied=%v), want (%q, applied=true)", fixed, applied, tc.wantFixed)
			}
		})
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

func TestPreferObjectSpreadSkipsLazyInlineGlobals(t *testing.T) {
	runCode := func(code string, loader *countingInlineGlobalsLoader) (listeners rule.RuleListeners, reports int) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/lazy.ts",
			PathKey:  "/lazy.ts",
		}, code, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		ctx := (rule.RuleContext{
			SourceFile: sf,
			Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader),
		}).WithReporter(PreferObjectSpreadRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			reports++
		})
		listeners = PreferObjectSpreadRule.Run(ctx, nil)
		if len(listeners) == 0 {
			return listeners, reports
		}
		var visit ast.Visitor
		visit = func(node *ast.Node) bool {
			if fn, ok := listeners[node.Kind]; ok {
				fn(node)
			}
			node.ForEachChild(visit)
			return false
		}
		visit(sf.AsNode())
		return listeners, reports
	}

	plainLoader := &countingInlineGlobalsLoader{}
	if listeners, reports := runCode("/* header */\nconst merged = merge({}, src);\n", plainLoader); listeners != nil || reports != 0 {
		t.Fatalf("plain file: got (listeners=%d, reports=%d), want (nil, 0)", len(listeners), reports)
	}
	if plainLoader.calls != 0 {
		t.Fatalf("plain file: LoadInlineGlobals called %d times, want 0", plainLoader.calls)
	}

	// Unrelated Object.* calls must not wake inline /* global */ parsing.
	keysLoader := &countingInlineGlobalsLoader{}
	if _, reports := runCode("/* global APP */\nObject.keys(APP);\nObject.keys({});\n", keysLoader); reports != 0 {
		t.Fatalf("Object.keys: got %d reports, want 0", reports)
	}
	if keysLoader.calls != 0 {
		t.Fatalf("Object.keys: LoadInlineGlobals called %d times, want 0", keysLoader.calls)
	}

	// Real Object.assign calls still consult inline /* global Object */ overrides.
	offLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{"Object": rule.GlobalAccessOff},
	}
	if _, reports := runCode("/* global Object: off */\nObject.assign({}, src);\n", offLoader); reports != 0 {
		t.Fatalf("Object: off: got %d reports, want 0", reports)
	}
	if offLoader.calls != 1 {
		t.Fatalf("Object: off: LoadInlineGlobals called %d times, want 1", offLoader.calls)
	}

	onLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{"Object": rule.GlobalAccessReadonly},
	}
	if _, reports := runCode("/* global Object */\nObject.assign({}, src);\n", onLoader); reports != 1 {
		t.Fatalf("Object: on: got %d reports, want 1", reports)
	}
	if onLoader.calls != 1 {
		t.Fatalf("Object: on: LoadInlineGlobals called %d times, want 1", onLoader.calls)
	}
}
