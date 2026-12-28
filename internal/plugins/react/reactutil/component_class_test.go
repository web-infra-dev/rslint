package reactutil

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// Expectations were checked with eslint-plugin-react 7.37.5 and ESLint 9.39.5.
func TestIsExplicitReactComponent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		want       []bool
	}{
		{name: "class declaration", code: `/** @extends React.Component */ class C {}`, want: []bool{true}},
		{name: "class expression", code: `/** @extends React.Component */ const C = class {};`, want: []bool{true}},
		{name: "parenthesized class expression", code: `/** @extends React.Component */ const C = (class {});`, want: []bool{true}},
		{name: "exported class", code: `/** @extends React.Component */ export class C {}`, want: []bool{true}},
		{name: "exported class expression", code: `/** @extends React.Component */ export const C = class {};`, want: []bool{false}},
		{name: "comment inside export", code: `export /** @extends React.Component */ const C = class {};`, want: []bool{true}},
		{name: "default export", code: `/** @extends React.Component */ export default (class {});`, want: []bool{true}},
		{name: "nested class", code: `/** @extends React.Component */ class Outer { C = class {}; }`, want: []bool{true, false}},
		{name: "function declaration", code: `/** @extends React.Component */ function C() {}`, want: []bool{true}},
		{name: "function expression", code: `/** @extends React.Component */ const C = function() {};`, want: []bool{true}},
		{name: "arrow function", code: `/** @extends React.Component */ const C = () => null;`, want: []bool{true}},
		{name: "intervening ordinary comment", code: `/** @extends React.Component */ const /* ordinary */ C = function() {};`, want: []bool{false}},
		{name: "intervening export comment", code: `/** @extends React.Component */ export /* ordinary */ const C = () => null;`, want: []bool{false}},
		{name: "object property function", code: `const Box = { /** @extends React.Component */ C: function() {} };`, want: []bool{true}},
		{name: "object method", code: `const Box = { /** @extends React.Component */ C() {} };`, want: []bool{true}},
		{name: "object getter", code: `const Box = { /** @extends React.Component */ get C() {} };`, want: []bool{true}},
		{name: "object setter", code: `const Box = { /** @extends React.Component */ set C(value) {} };`, want: []bool{true}},
		{name: "object literal comment", code: `const Box = /** @extends React.Component */ { C: class {} };`, want: []bool{true}},
		{name: "assignment comment", code: `const Box = {}; /** @extends React.Component */ Box.C = class {};`, want: []bool{true}},
		{name: "same-line local declaration", code: `function outer() { /** @extends React.Component */ const C = () => null; }`, want: []bool{false, true}},
		{name: "braced name", code: `/** @extends {React.Component} */ class C {}`, want: []bool{false}},
		{name: "generic name", code: `/** @extends React.Component<Props> */ class C {}`, want: []bool{false}},
		{name: "description", code: `/** @extends React.Component description */ class C {}`, want: []bool{false}},
		{name: "description before valid tag", code: `/** @extends Other nonsense
 * @augments React.Component */ class C {}`, want: []bool{false}},
		{name: "braces before valid tag", code: `/** @extends {Other}
 * @augments React.Component */ class C {}`, want: []bool{true}},
		{name: "multiline tag", code: `/** @extends
 * React.Component */ class C {}`, want: []bool{true}},
		{name: "augments pure component", code: `/** @augments React.PureComponent */ class C {}`, want: []bool{true}},
		{name: "multiple comments", code: `/** @extends React.Component */
/** ordinary */ class C {}`, want: []bool{false}},
		{name: "line comment", code: `/** @extends React.Component */
// ordinary
class C {}`, want: []bool{false}},
		{name: "blank line", code: `/** @extends React.Component */

class C {}`, want: []bool{false}},
		{name: "adjacent line", code: `/** @extends React.Component */
class C {}`, want: []bool{true}},
		// Unterminated JSDoc comments: componentJSDoc re-parses the comment
		// followed by `\nconst component = 0;`; without a closing `*/` the
		// synthetic declaration is swallowed into the comment, leaving zero
		// statements. Must return false without panicking.
		{name: "unterminated jsdoc on object method", code: "const Box = { /** @extends React.Component\n C() {} };", want: []bool{}},
		{name: "unterminated jsdoc before class", code: "/** @extends React.Component\nclass C {}", want: []bool{}},
		{name: "unterminated jsdoc inside object literal before recovered method", code: "const Box = { a: 1, /** @extends React.Component", want: []bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, script := range []struct {
				name string
				kind core.ScriptKind
			}{
				{"typescript", core.ScriptKindTSX}, {"javascript", core.ScriptKindJSX},
			} {
				t.Run(script.name, func(t *testing.T) {
					sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/component.tsx", PathKey: "/component.tsx"}, tc.code, script.kind)
					var got []bool
					var visit func(*ast.Node) bool
					visit = func(node *ast.Node) bool {
						switch node.Kind {
						case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
							got = append(got, IsExplicitReactComponent(node))
						}
						node.ForEachChild(visit)
						return false
					}
					visit(sf.AsNode())
					if !slices.Equal(got, tc.want) {
						t.Fatalf("IsExplicitReactComponent() = %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

func TestComponentJSDocUnterminatedCommentNoPanic(t *testing.T) {
	t.Parallel()
	// Exercise componentJSDoc directly with an unterminated `/**` comment that
	// swallows the appended synthetic statement so fragment.Statements.Nodes is
	// empty; must return nil cleanly instead of panicking.
	for _, code := range []string{
		"const x = { /** @extends React.Component",
		"/** @extends React.Component\n",
	} {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/unterminated.tsx", PathKey: "/unterminated.tsx"}, code, core.ScriptKindTSX)
		doc, _ := componentJSDoc(sf.AsNode(), 0, sf)
		if doc != nil {
			t.Fatalf("componentJSDoc(%q) = %v, want nil", code, doc)
		}
	}
}

func TestExtendsReactComponent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, pragma string
		kind               core.ScriptKind
		want               []bool
	}{
		{"ordinary bases", `class A extends Component {} class B extends React.PureComponent {} class C extends Other {}`, "", core.ScriptKindTSX, []bool{true, true, false}},
		{"JSDoc base cast", `class C extends (/** @type {any} */ (React.Component)) {}`, "", core.ScriptKindJSX, []bool{true}},
		{"JSDoc receiver cast", `class C extends (/** @type {any} */ (Custom)).Component {}`, "Custom", core.ScriptKindJSX, []bool{true}},
		{"JSDoc dynamic key cast", `class C extends React[/** @type {string} */ (Component)] {}`, "", core.ScriptKindJSX, []bool{false}},
		{"private base", `class React { static #Component; static make() { return class C extends React.#Component {}; } }`, "", core.ScriptKindTSX, []bool{false, false}},
		{"authored TypeScript cast", `class C extends (React.Component as any) {}`, "", core.ScriptKindTSX, []bool{false}},
		{"literal base key", `class C extends React['Component'] {}`, "", core.ScriptKindJSX, []bool{true}},
		{"template base keys", "class A extends React[`Component`] {} class B extends React[`PureComponent`] {}", "", core.ScriptKindJSX, []bool{true, true}},
		{"dynamic base keys", `const Component = 'Other'; const PureComponent = 'Other'; class A extends React[Component] {} class B extends React[PureComponent] {}`, "", core.ScriptKindJSX, []bool{false, false}},
		{"parenthesized literal key", `class C extends React[('Component')] {}`, "", core.ScriptKindJSX, []bool{true}},
		{"JSDoc literal key cast", `class C extends React[/** @type {string} */ ('Component')] {}`, "", core.ScriptKindJSX, []bool{true}},
		{"asserted literal key", `class C extends React['Component' as const] {}`, "", core.ScriptKindTSX, []bool{true}},
		{"custom pragma literal key", `class A extends Preact['Component'] {} class B extends React['Component'] {}`, "Preact", core.ScriptKindJSX, []bool{true, false}},
		{"other literal key", `class C extends React['Other'] {}`, "", core.ScriptKindJSX, []bool{false}},
		{"interpolated template key", "class C extends React[`${Component}`] {}", "", core.ScriptKindJSX, []bool{false}},
		{"optional literal base", `class C extends (React?.['Component']) {}`, "", core.ScriptKindJSX, []bool{false}},
		{"optional base with JSDoc", `class C extends (/** @type {any} */ (React?.Component)) {}`, "", core.ScriptKindJSX, []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/component.tsx", PathKey: "/component.tsx"}, tc.code, tc.kind)
			var got []bool
			utils.VisitDescendants(source.AsNode(), func(node *ast.Node) bool {
				if ast.IsClassLike(node) {
					got = append(got, ExtendsReactComponent(node, tc.pragma))
				}
				return true
			})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtendsReactComponent() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExtendsReactPureComponent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, pragma string
		kind               core.ScriptKind
		want               []bool
	}{
		{"ordinary bases", `class A extends PureComponent {} class B extends React.PureComponent {} class C extends Component {} class D extends React.Component {}`, "", core.ScriptKindTSX, []bool{true, true, false, false}},
		{"parenthesized base vs receiver", `class A extends (React.PureComponent) {} class B extends (React).PureComponent {}`, "", core.ScriptKindTSX, []bool{true, false}},
		{"JSDoc base cast", `class C extends (/** @type {any} */ (React.PureComponent)) {}`, "", core.ScriptKindJSX, []bool{true}},
		{"JSDoc receiver cast stays rejected", `class C extends (/** @type {any} */ (Custom)).PureComponent {}`, "Custom", core.ScriptKindJSX, []bool{false}},
		{"authored TypeScript cast", `class C extends (React.PureComponent as any) {}`, "", core.ScriptKindTSX, []bool{false}},
		{"optional chain base", `class A extends (React?.PureComponent) {}`, "", core.ScriptKindTSX, []bool{false}},
		{"optional chain base with JSDoc", `class A extends (/** @type {any} */ (React?.PureComponent)) {}`, "", core.ScriptKindJSX, []bool{false}},
		{"bracket literal base stays rejected", "class A extends React['PureComponent'] {} class B extends React[`PureComponent`] {}", "", core.ScriptKindJSX, []bool{false, false}},
		{"private base", `class React { static #PureComponent; static make() { return class C extends React.#PureComponent {}; } }`, "", core.ScriptKindTSX, []bool{false, false}},
		{"custom pragma", `class A extends Preact.PureComponent {} class B extends React.PureComponent {}`, "Preact", core.ScriptKindTSX, []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/pure_component.tsx", PathKey: "/pure_component.tsx"}, tc.code, tc.kind)
			var got []bool
			utils.VisitDescendants(source.AsNode(), func(node *ast.Node) bool {
				if ast.IsClassLike(node) {
					got = append(got, ExtendsReactPureComponent(node, tc.pragma))
				}
				return true
			})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtendsReactPureComponent() = %v, want %v", got, tc.want)
			}
		})
	}
}
