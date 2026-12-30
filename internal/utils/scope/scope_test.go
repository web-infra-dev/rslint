// TestBuild* lock in the shape of the scope tree the shared model produces —
// which scopes exist, what nests inside what, and which scope owns each
// binding. Rules read those three things and nothing else, so a regression
// here is a regression in every consumer.
package scope

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func build(t *testing.T, source string) *Manager {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)
	return Build(sourceFile, Options{})
}

// lookup finds the innermost scope declaring `name` starting from the scope
// created at index `scopeIndex`, mirroring how a rule resolves outward.
func lookup(m *Manager, scopeIndex int, name string) *Variable {
	for current := m.Scopes[scopeIndex]; current != nil; current = current.Parent {
		if declarations := current.Declarations(name); len(declarations) > 0 {
			return declarations[0]
		}
	}
	return nil
}

func assertKinds(t *testing.T, m *Manager, want []Kind) {
	t.Helper()
	if len(m.Scopes) != len(want) {
		t.Fatalf("got %d scopes, want %d", len(m.Scopes), len(want))
	}
	for i, kind := range want {
		if m.Scopes[i].Kind != kind {
			t.Errorf("scope %d has kind %d, want %d", i, m.Scopes[i].Kind, kind)
		}
	}
}

func assertDeclares(t *testing.T, s *Scope, name string, kind DefKind) {
	t.Helper()
	declarations := s.Declarations(name)
	if len(declarations) == 0 {
		t.Fatalf("scope does not declare %q", name)
	}
	if declarations[0].Kind != kind {
		t.Errorf("%q has def kind %d, want %d", name, declarations[0].Kind, kind)
	}
}

func TestBuildHoistsVarToTheVariableScope(t *testing.T) {
	m := build(t, `
function outer() {
  if (cond) { var hoisted = 1; let blockOnly = 2; }
}
`)
	assertKinds(t, m, []Kind{KindGlobal, KindFunction, KindBlock})

	assertDeclares(t, m.Scopes[0], "outer", DefFunctionName)
	// `var` lands in the function scope even though it is written in a block.
	assertDeclares(t, m.Scopes[1], "hoisted", DefVariable)
	if got := len(m.Scopes[1].Declarations("hoisted")); got != 1 {
		t.Fatalf("function scope has %d definitions of hoisted, want 1", got)
	}
	assertDeclares(t, m.Scopes[2], "blockOnly", DefVariable)
	if len(m.Scopes[2].Declarations("hoisted")) != 0 {
		t.Error("var declaration should not also live in the block scope")
	}
	if m.Scopes[2].VariableScope() != m.Scopes[1] {
		t.Error("block scope's variable scope should be the enclosing function")
	}
}

func TestBuildHoistsFunctionsThroughScopeLessStatements(t *testing.T) {
	m := build(t, `
function outer() {
  if (condition) function fromIf() {}
  label: function fromLabel() {}
  while (condition) function fromWhile() {}
  do function fromDo() {} while (condition);
  for (; condition;) function fromFor() {}
  for (let index = 0; condition;) function inFor() {}
  if (condition) { function blockOnly() {} }
}
`)
	outer := m.Scopes[1]
	for _, name := range []string{"fromIf", "fromLabel", "fromWhile", "fromDo", "fromFor"} {
		assertDeclares(t, outer, name, DefFunctionName)
	}
	if len(outer.Declarations("inFor")) != 0 {
		t.Error("a let-initialized for loop should keep its function binding in the loop scope")
	}
	if len(outer.Declarations("blockOnly")) != 0 {
		t.Error("a braced body should keep its function binding in the block scope")
	}

	var forScope, blockScope *Scope
	for _, candidate := range m.Scopes {
		if candidate.Block == nil {
			continue
		}
		switch candidate.Block.Kind {
		case ast.KindForStatement:
			if len(candidate.Declarations("inFor")) != 0 {
				forScope = candidate
			}
		case ast.KindBlock:
			if len(candidate.Declarations("blockOnly")) != 0 {
				blockScope = candidate
			}
		}
	}
	if forScope == nil {
		t.Error("let-initialized loop scope does not declare inFor")
	}
	if blockScope == nil {
		t.Error("braced block scope does not declare blockOnly")
	}
}

func TestBuildDottedNamespaceSegmentsDoNotDeclareVariables(t *testing.T) {
	m := build(t, `
let A = [];
namespace A.B { export const value = 1; }
`)
	declarations := m.Global.Declarations("A")
	if len(declarations) != 1 || declarations[0].Kind != DefVariable {
		t.Fatalf("global A definitions = %#v, want only the variable", declarations)
	}
	for _, candidate := range m.Scopes {
		if len(candidate.Declarations("B")) != 0 {
			t.Fatalf("scope %v unexpectedly declares dotted namespace segment B", candidate.Kind)
		}
	}
	assertKinds(t, m, []Kind{KindGlobal, KindModule})
	assertDeclares(t, m.Scopes[1], "value", DefVariable)
}

func TestBuildKeepsExplicitNestedNamespaces(t *testing.T) {
	m := build(t, `namespace A { namespace B { namespace C { const value = 1; } } }`)
	assertKinds(t, m, []Kind{KindGlobal, KindModule, KindModule, KindModule})
	assertDeclares(t, m.Scopes[1], "B", DefNamespaceName)
	assertDeclares(t, m.Scopes[2], "C", DefNamespaceName)
	assertDeclares(t, m.Scopes[3], "value", DefVariable)
}

func TestBuildWithBodyHasItsOwnEnvironment(t *testing.T) {
	m := build(t, `with (object) { function inner() {} }`)
	assertKinds(t, m, []Kind{KindGlobal, KindWith, KindBlock, KindFunction})
	assertDeclares(t, m.Scopes[2], "inner", DefFunctionName)
	if m.Scopes[1].VariableScope() != m.Global {
		t.Fatal("with must not introduce a var hoisting target")
	}
}

func TestAcquireUsesTheESTreePosition(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		code    string
		kind    Kind
		binding string
	}{
		{"parameter default", `function f(x = probe()) { const local = 1; }`, KindFunction, "local"},
		{"named function", `const f = function named(local) { probe(); };`, KindFunction, "local"},
		{"method key", `class C<Local> { [probe()](Local) {} }`, KindClass, "Local"},
		{"method decorator", `class C<Local> { @probe() method(Local) {} }`, KindClass, "Local"},
		{"parameter decorator", `class C { method(@probe() x, local) {} }`, KindFunction, "local"},
		{"class decorator", `@probe() class C<Local> {}`, KindClass, "Local"},
		{"field initializer", `class C { field = probe(); }`, KindClassFieldInitializer, ""},
		{"switch discriminant", `switch (probe()) { case 0: const local = 1; }`, KindBlock, "local"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			m := build(t, testCase.code)
			var call *ast.Node
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindCallExpression && node.AsCallExpression().Expression.Kind == ast.KindIdentifier && node.AsCallExpression().Expression.Text() == "probe" {
					call = node
				}
				return node.ForEachChild(visit)
			}
			m.SourceFile.AsNode().ForEachChild(visit)
			if call == nil {
				t.Fatal("missing probe call")
			}
			acquired := m.Acquire(call)
			if acquired.Kind != testCase.kind {
				t.Fatalf("kind = %v, want %v", acquired.Kind, testCase.kind)
			}
			if testCase.binding != "" && len(acquired.Declarations(testCase.binding)) == 0 {
				t.Fatalf("missing declaration %q", testCase.binding)
			}
			if m.Acquire(call) != acquired {
				t.Fatal("cached acquisition changed")
			}
		})
	}
}

func TestBuildFunctionExpressionNameGetsItsOwnScope(t *testing.T) {
	m := build(t, `var alias = function named(param) { return named; };`)
	assertKinds(t, m, []Kind{KindGlobal, KindFunctionExprName, KindFunction})

	assertDeclares(t, m.Scopes[0], "alias", DefVariable)
	assertDeclares(t, m.Scopes[1], "named", DefFnExprName)
	assertDeclares(t, m.Scopes[2], "param", DefParameter)
	// The name is reachable from the body but not from the enclosing scope.
	if lookup(m, 2, "named") == nil {
		t.Error("function body should see the function expression's own name")
	}
	if len(m.Scopes[0].Declarations("named")) != 0 {
		t.Error("function expression name must not leak to the enclosing scope")
	}
}

func TestBuildClassScopeHoldsInnerNameAndTypeParameters(t *testing.T) {
	m := build(t, `class Box<T> extends Base { method(value: T) {} }`)
	assertKinds(t, m, []Kind{KindGlobal, KindClass, KindFunction})

	assertDeclares(t, m.Scopes[0], "Box", DefClassName)
	assertDeclares(t, m.Scopes[1], "Box", DefClassInnerName)
	assertDeclares(t, m.Scopes[1], "T", DefTypeParameter)
	assertDeclares(t, m.Scopes[2], "value", DefParameter)
	if lookup(m, 2, "T") == nil {
		t.Error("method scope should see the class type parameter")
	}
}

func TestBuildCatchClauseNestsABlockScope(t *testing.T) {
	m := build(t, `try {} catch (err) { let inner = err; }`)
	// The try block, the catch clause, and the catch body are separate scopes.
	assertKinds(t, m, []Kind{KindGlobal, KindBlock, KindCatch, KindBlock})

	assertDeclares(t, m.Scopes[2], "err", DefCatch)
	assertDeclares(t, m.Scopes[3], "inner", DefVariable)
	if lookup(m, 3, "err") == nil {
		t.Error("catch body should resolve the catch parameter")
	}
}

func TestBuildTypeScriptDeclarationKinds(t *testing.T) {
	m := build(t, `
import type { Imported } from './m';
interface Shape {}
type Alias = Shape;
enum Level { Low }
namespace Space {}
`)
	global := m.Scopes[0]
	assertDeclares(t, global, "Imported", DefImport)
	assertDeclares(t, global, "Shape", DefType)
	assertDeclares(t, global, "Alias", DefType)
	assertDeclares(t, global, "Level", DefEnumName)
	assertDeclares(t, global, "Space", DefNamespaceName)

	if !global.Declarations("Imported")[0].IsTypeOnlyImport {
		t.Error("`import type` binding should be flagged type-only")
	}
	if global.Declarations("Shape")[0].IsValueBinding {
		t.Error("an interface should not be a value binding")
	}
}

func TestBuildGlobalAugmentationIsMarked(t *testing.T) {
	m := build(t, `declare global { var injected: string; }`)
	assertKinds(t, m, []Kind{KindGlobal, KindModule})
	if m.Scopes[0].GlobalAugmentation {
		t.Error("the file scope is not an augmentation")
	}
	if !m.Scopes[1].GlobalAugmentation {
		t.Error("`declare global` scope should be marked as an augmentation")
	}
}

func TestBuildMergesDeclarationsByNameInOrder(t *testing.T) {
	m := build(t, `
enum Merged { A }
namespace Merged {}
`)
	declarations := m.Scopes[0].Declarations("Merged")
	if len(declarations) != 2 {
		t.Fatalf("got %d declarations of Merged, want 2", len(declarations))
	}
	if declarations[0].Kind != DefEnumName || declarations[1].Kind != DefNamespaceName {
		t.Errorf("declarations should be returned in source order, got %d then %d",
			declarations[0].Kind, declarations[1].Kind)
	}
}

func TestBuildEmptySourceFileHasOnlyTheGlobalScope(t *testing.T) {
	m := build(t, ``)
	assertKinds(t, m, []Kind{KindGlobal})
	if m.Global != m.Scopes[0] {
		t.Error("Global should be the first created scope")
	}
	if m.Global.VariableScope() != m.Global {
		t.Error("the global scope is its own variable scope")
	}
}

func buildWithReferences(t *testing.T, source string) *Manager {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.tsx",
		PathKey:  "/test.tsx",
	}, source, core.ScriptKindTSX)
	return Build(sourceFile, Options{CollectReferences: true})
}

// referencedNames lists every reference in source order as
// "name->resolvedDeclarationKind", using "?" when the name resolves to nothing
// in this file.
func referencedNames(m *Manager) []string {
	out := make([]string, 0, len(m.References))
	for _, ref := range m.References {
		name := ref.Identifier.Text()
		if resolved := ref.Resolved(); resolved != nil {
			out = append(out, name+"->declared")
		} else {
			out = append(out, name+"->?")
		}
	}
	return out
}

func assertReferences(t *testing.T, source string, want ...string) {
	t.Helper()
	got := referencedNames(buildWithReferences(t, source))
	if len(got) != len(want) {
		t.Fatalf("%s\n got %v\nwant %v", source, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s\n got %v\nwant %v", source, got, want)
			return
		}
	}
}

func TestBuildCollectsReferencesOnlyWhenAsked(t *testing.T) {
	if refs := build(t, `var a = 1; a;`).References; len(refs) != 0 {
		t.Errorf("references collected without Options.CollectReferences: %d", len(refs))
	}
	if refs := buildWithReferences(t, `var a = 1; a;`).References; len(refs) != 1 {
		t.Errorf("got %d references, want 1", len(refs))
	}
}

func TestBuildFiltersCollectedReferencesWithoutChangingResolution(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, `const kept = 1, skipped = 2; kept; skipped; missing;`, core.ScriptKindTS)
	m := Build(sourceFile, Options{
		CollectReferences: true,
		ReferenceNames:    map[string]struct{}{"kept": {}, "missing": {}},
	})
	got := referencedNames(m)
	want := []string{"kept->declared", "missing->?"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestBuildReferenceIdentifierPositions(t *testing.T) {
	// Declaration names are not references; eslint-scope models them as
	// `init: true` references that every consumer filters out.
	assertReferences(t, `var a = b;`, "b->?")
	// Only the object of a member access, never the member name.
	assertReferences(t, `a.b.c;`, "a->?")
	assertReferences(t, `a[b];`, "a->?", "b->?")
	// Object literal keys are not bindings, but shorthand values are.
	assertReferences(t, `({ a: 1 });`)
	assertReferences(t, `({ a });`, "a->?")
	assertReferences(t, `({ [a]: 1 });`, "a->?")
	// Labels are not bindings.
	assertReferences(t, `outer: while (x) { break outer; }`, "x->?")
	// Import specifiers declare; export specifiers reference their local name.
	assertReferences(t, `import { a as b } from './m';`)
	assertReferences(t, `const a = 1; export { a as b };`, "a->declared")
	// Type positions reference too.
	assertReferences(t, `let x: Foo;`, "Foo->?")
	assertReferences(t, `let x: typeof Foo.Bar;`, "Foo->?")
	// ...but an `import(...)` type names another module's exports.
	assertReferences(t, `type T = typeof import('./m').a.b;`)
	assertReferences(t, `export as namespace Missing;`, "Missing->?")
	assertReferences(t, `const Present = {}; export as namespace Present;`, "Present->declared")
	assertReferences(t, `interface TypeOnly {}; export as namespace TypeOnly;`, "TypeOnly->?")
	// JSX: a lower-case tag is an intrinsic element, not a binding.
	assertReferences(t, `<div />;`)
	assertReferences(t, `<App />;`, "App->?")
	assertReferences(t, `<ns.Widget />;`, "ns->?")
	assertReferences(t, `<App></App>;`, "App->?", "App->?")
	assertReferences(t, `<ns.Widget></ns.Widget>;`, "ns->?", "ns->?")
	// TSESTree visits both pieces of a namespaced TSX tag, but never the
	// pieces of a namespaced attribute.
	assertReferences(t, `<foo:bar />;`, "foo->?", "bar->?")
	assertReferences(t, `const foo = 1, bar = 2; <foo:bar />;`, "foo->declared", "bar->declared")
	assertReferences(t, `<Component foo:bar="value" />;`, "Component->?")
	assertReferences(t, `<foo:bar></foo:bar>;`, "foo->?", "bar->?", "foo->?", "bar->?")
}

func TestBuildJsxReferencesExcludeEspreeClosingTags(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.jsx",
		PathKey:  "/test.jsx",
	}, `<App></App>; <ns.Widget></ns.Widget>; <foo:bar></foo:bar>;`, core.ScriptKindJSX)
	m := Build(sourceFile, Options{CollectReferences: true})
	got := referencedNames(m)
	want := []string{"App->?", "ns->?"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestIsJsxComponentNameMatchesJavaScriptCodeUnitCasing(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{name: "snake_case", want: false},
		{name: "snake_case-tag", want: false},
		{name: "Snake_case-tag", want: true},
		{name: "é_snake", want: false},
		{name: "ß_snake", want: false},
		{name: "ﬁ_snake", want: false},
		{name: "ı_snake", want: false},
		{name: "ǅ_snake", want: false},
		{name: "É_snake", want: true},
		{name: "中_snake", want: true},
		// JavaScript indexes the first high surrogate, whose uppercase mapping
		// is unchanged, rather than the astral letter as a whole.
		{name: "𐐨_snake", want: true},
		{name: "this", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsJsxComponentName(test.name); got != test.want {
				t.Errorf("IsJsxComponentName(%q) = %v, want %v", test.name, got, test.want)
			}
		})
	}
}

func TestBuildResolvesReferencesThroughTheScopeChain(t *testing.T) {
	m := buildWithReferences(t, `
const outer = 1;
function f(param) {
  return outer + param + missing;
}
`)
	if len(m.References) != 3 {
		t.Fatalf("got %d references, want 3", len(m.References))
	}
	outer, param, missing := m.References[0], m.References[1], m.References[2]

	if got := outer.Resolved(); got == nil || got.Kind != DefVariable || got.Scope != m.Global {
		t.Errorf("`outer` should resolve to the global const, got %+v", got)
	}
	if got := param.Resolved(); got == nil || got.Kind != DefParameter {
		t.Errorf("`param` should resolve to the parameter, got %+v", got)
	}
	if missing.Resolved() != nil {
		t.Error("`missing` is declared nowhere in this file and must stay unresolved")
	}
	// Every reference in the body is evaluated in the function scope.
	if outer.From != param.From || outer.From.Kind != KindFunction {
		t.Errorf("references should come from the function scope, got %d", outer.From.Kind)
	}
}

func TestBuildClassInitializerScopes(t *testing.T) {
	m := buildWithReferences(t, `class C { field = 1; static staticField = 2; static { let inBlock; } }`)
	assertKinds(t, m, []Kind{
		KindGlobal, KindClass,
		KindClassFieldInitializer, KindClassFieldInitializer, KindClassStaticBlock,
	})

	// Both field initializers and static blocks are execution contexts, so they
	// are variable scopes in their own right.
	for _, i := range []int{2, 3, 4} {
		if m.Scopes[i].VariableScope() != m.Scopes[i] {
			t.Errorf("scope %d should be its own variable scope", i)
		}
	}
	// The class scope is not — `var` inside it hoists to the file scope.
	if m.Scopes[1].VariableScope() != m.Global {
		t.Error("a class scope is not a variable scope")
	}
	assertDeclares(t, m.Scopes[4], "inBlock", DefVariable)
}

func TestBuildGlobalAugmentationBindsNothing(t *testing.T) {
	// `declare global { ... }` reopens the global scope; it does not declare a
	// namespace named `global`.
	m := buildWithReferences(t, `global.foo = true; declare global { var injected: string; }`)
	if len(m.Global.Declarations("global")) != 0 {
		t.Error("`declare global` must not bind the name `global`")
	}
	if got := referencedNames(m); len(got) != 1 || got[0] != "global->?" {
		t.Errorf("got %v, want [global->?]", got)
	}
}

func findReference(t *testing.T, m *Manager, name string) *Reference {
	t.Helper()
	for _, ref := range m.References {
		if ref.Identifier.Text() == name {
			return ref
		}
	}
	t.Fatalf("reference %q not found", name)
	return nil
}

func TestBuildTypeDeclarationReferences(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		declaration string
		kinds       []Kind
		owner       int
	}{
		{"alias", `type T = typeof value;`, []Kind{KindGlobal}, 0},
		{"interface", `interface T { value: typeof value }`, []Kind{KindGlobal}, 0},
		{"generic alias", `type T<U> = typeof value;`, []Kind{KindGlobal, KindType}, 1},
		{"generic interface", `interface T<U> { value: typeof value }`, []Kind{KindGlobal, KindType}, 1},
		{"function type", `type T = () => typeof value;`, []Kind{KindGlobal, KindFunctionType}, 1},
		{"mapped type", `type T = { [K in keyof typeof value]: K };`, []Kind{KindGlobal, KindType}, 1},
		{"conditional check", `type T = typeof value extends unknown ? 1 : 2;`, []Kind{KindGlobal, KindType}, 1},
		{"conditional extends", `type T = unknown extends typeof value ? 1 : 2;`, []Kind{KindGlobal, KindType}, 1},
		{"conditional true", `type T = unknown extends unknown ? typeof value : 2;`, []Kind{KindGlobal, KindType}, 1},
		{"conditional false", `type T = unknown extends unknown ? 1 : typeof value;`, []Kind{KindGlobal, KindType}, 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			m := buildWithReferences(t, `declare const value: unknown; `+testCase.declaration)
			assertKinds(t, m, testCase.kinds)
			assertDeclares(t, m.Global, "T", DefType)
			reference := findReference(t, m, "value")
			if reference.From != m.Scopes[testCase.owner] {
				t.Errorf("value reference belongs to kind %d, want kind %d", reference.From.Kind, m.Scopes[testCase.owner].Kind)
			}
			if reference.Resolved() != m.Global.Declarations("value")[0] {
				t.Error("value reference should resolve to the outer declaration")
			}
		})
	}
}

func TestBuildKeepsTheFirstFunctionOverloadAsTheBindingAnchor(t *testing.T) {
	m := buildWithReferences(t, `function f(x: string): void; f(); function f(x: any) {}`)
	declarations := m.Global.Declarations("f")
	if len(declarations) != 2 {
		t.Fatalf("got %d f definitions, want the overload and implementation", len(declarations))
	}
	if declarations[0].DefNode.Body() != nil {
		t.Fatal("the first overload signature should be the binding anchor")
	}

	ref := findReference(t, m, "f")
	if ref.Resolved() != declarations[0] {
		t.Fatal("the call should resolve to the overload binding")
	}
	if got := ref.ResolvedIdentifier(); got != declarations[0].ID {
		t.Fatalf("resolved identifier = %p, want first overload identifier %p", got, declarations[0].ID)
	}
}

func TestBuildInferBindingsCrossFunctionAndMappedTypes(t *testing.T) {
	for _, pattern := range []string{
		`() => infer U`,
		`new () => infer U`,
		`(x: infer U) => void`,
		`{ method(): infer U }`,
		`{ [K in keyof X]: infer U }`,
		`() => { [K in keyof X]: () => infer U }`,
		`(X extends string ? never : infer U)`,
	} {
		t.Run(pattern, func(t *testing.T) {
			m := buildWithReferences(t, `type Result<X> = X extends `+pattern+` ? U : U; type U = string;`)
			var references []*Reference
			for _, ref := range m.References {
				if ref.Identifier.Text() == "U" {
					references = append(references, ref)
				}
			}
			if len(references) != 2 {
				t.Fatalf("got %d U references, want true and false branches", len(references))
			}
			inferred := references[0].Resolved()
			if inferred == nil || inferred.Kind != DefTypeParameter || inferred.Scope.Block.Kind != ast.KindConditionalType {
				t.Fatal("true branch should resolve U in the enclosing conditional type")
			}
			if references[1].Resolved() != m.Global.Declarations("U")[0] {
				t.Fatal("false branch should resolve the outer U")
			}
		})
	}

	t.Run("nested conditional owns its bindings", func(t *testing.T) {
		m := buildWithReferences(t, `type Result<X> = X extends (X extends () => infer U ? U : never) ? U : never; type U = string;`)
		var owners []DefKind
		for _, ref := range m.References {
			if ref.Identifier.Text() == "U" {
				if ref.Resolved() == nil {
					t.Fatal("U should resolve")
				}
				owners = append(owners, ref.Resolved().Kind)
			}
		}
		if len(owners) != 2 || owners[0] != DefTypeParameter || owners[1] != DefType {
			t.Fatalf("got U declaration kinds %v, want inner inference then outer alias", owners)
		}
	})
}

func TestBuildAssignmentPatternAssertionReferences(t *testing.T) {
	for _, tc := range []struct {
		code    string
		pattern bool
	}{
		{`let a; ([(a as U) = a] = []); class U {}`, true},
		{`let a; for ([a as U] of []) {} class U {}`, true},
		{`let a; (a as U) = a; class U {}`, false},
		{`let a; ([a = value as U] = []); class U {}`, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := buildWithReferences(t, tc.code)
			ref := findReference(t, m, "U")
			if ref.IsValueReference() != tc.pattern || ref.IsTypeReference() == tc.pattern {
				t.Fatal("assertion reference has the wrong value/type space")
			}
			if (m.PatternTargets[ref.Identifier] != nil) != tc.pattern {
				t.Fatal("only pattern assertions should retain their assignment target")
			}
		})
	}
}

func TestBuildMarksBodylessFunctionsInAmbientContexts(t *testing.T) {
	m := build(t, `declare namespace N { function f(): void }`)
	for _, s := range m.Scopes {
		if declarations := s.Declarations("f"); len(declarations) > 0 {
			if !declarations[0].DeclareModifier {
				t.Fatal("function nested in a declare namespace should be ambient")
			}
			return
		}
	}
	t.Fatal("ambient function declaration not found")
}

func TestBuildKeepsReferenceSpacesIndependent(t *testing.T) {
	t.Run("type query is a value reference", func(t *testing.T) {
		ref := findReference(t, buildWithReferences(t, `const x = 1 as typeof x;`), "x")
		if !ref.IsValueReference() {
			t.Fatal("typeof query must retain its value-space reference")
		}
	})

	t.Run("default export identifier is dual", func(t *testing.T) {
		for _, source := range []string{
			`export default T; type T = number;`,
			`export default ((T)); type T = number;`,
		} {
			ref := findReference(t, buildWithReferences(t, source), "T")
			if !ref.IsValueReference() || !ref.IsTypeReference() {
				t.Fatalf("%s: export default identifier spaces = value:%v type:%v, want both", source, ref.IsValueReference(), ref.IsTypeReference())
			}
			if ref.Resolved() == nil || ref.Resolved().Kind != DefType {
				t.Fatalf("%s: dual default-export reference should resolve to a type-only binding", source)
			}
		}
	})

	t.Run("type predicate parameter is a value reference", func(t *testing.T) {
		ref := findReference(t, buildWithReferences(t, `function f(): x is string { return true; } const x = 1;`), "x")
		if !ref.IsValueReference() || ref.IsTypeReference() {
			t.Fatalf("type predicate spaces = value:%v type:%v, want value-only", ref.IsValueReference(), ref.IsTypeReference())
		}
		if ref.Resolved() == nil || ref.Resolved().Kind != DefVariable {
			t.Fatal("type predicate parameter should resolve to the value binding")
		}
	})
}

func TestClassifyReferenceSpacesKeepsESLintAndTypeScriptMeaningsIndependent(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		eslint     ReferenceSpace
		typescript ast.SemanticMeaning
	}{
		{
			name:       "direct export assignment",
			source:     `export default Subject; interface Subject {}`,
			eslint:     ReferenceDual,
			typescript: ast.SemanticMeaningAll,
		},
		{
			name:       "parenthesized export assignment",
			source:     `export default ((Subject)); interface Subject {}`,
			eslint:     ReferenceDual,
			typescript: ast.SemanticMeaningValue,
		},
		{
			name:       "direct type reference",
			source:     `type T = Subject; interface Subject {}`,
			eslint:     ReferenceType,
			typescript: ast.SemanticMeaningType,
		},
		{
			name:       "qualified type root",
			source:     `type T = Subject.Member; declare namespace Subject { interface Member {} }`,
			eslint:     ReferenceType,
			typescript: ast.SemanticMeaningNamespace,
		},
		{
			name:       "interface heritage root",
			source:     `interface I extends Subject.Member {} declare namespace Subject { interface Member {} }`,
			eslint:     ReferenceType,
			typescript: ast.SemanticMeaningNamespace,
		},
		{
			name:       "class implements root",
			source:     `class C implements Subject.Member {} declare namespace Subject { interface Member {} }`,
			eslint:     ReferenceType,
			typescript: ast.SemanticMeaningNamespace,
		},
		{
			name:       "class extends root",
			source:     `class C extends Subject.Base {} declare namespace Subject { class Base {} }`,
			eslint:     ReferenceValue,
			typescript: ast.SemanticMeaningValue,
		},
		{
			name:       "import equals root",
			source:     `import Alias = Subject.Member; declare namespace Subject { interface Member {} }`,
			eslint:     ReferenceValue,
			typescript: ast.SemanticMeaningNamespace,
		},
		{
			name:       "type query operand",
			source:     `type T = typeof Subject; declare const Subject: unknown;`,
			eslint:     ReferenceValue,
			typescript: ast.SemanticMeaningValue,
		},
		{
			name:       "computed type key",
			source:     `type T = { [Subject]: unknown }; declare const Subject: unique symbol;`,
			eslint:     ReferenceValue,
			typescript: ast.SemanticMeaningValue,
		},
		{
			name:       "type-only export specifier",
			source:     `interface Subject {} export type { Subject };`,
			eslint:     ReferenceType,
			typescript: ast.SemanticMeaningType | ast.SemanticMeaningNamespace,
		},
		{
			name:       "regular export specifier",
			source:     `interface Subject {} export { Subject };`,
			eslint:     ReferenceDual,
			typescript: ast.SemanticMeaningAll,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reference := findReference(t, buildWithReferences(t, test.source), "Subject")
			spaces := ClassifyReferenceSpaces(reference.Identifier)
			if spaces.ESLint != test.eslint {
				t.Errorf("ESLint space = %v, want %v", spaces.ESLint, test.eslint)
			}
			if spaces.TypeScript != test.typescript {
				t.Errorf("TypeScript meaning = %v, want %v", spaces.TypeScript, test.typescript)
			}
		})
	}
}

func TestIsReferenceIdentifierRejectsReExportAndImportTypeNames(t *testing.T) {
	for _, source := range []string{
		`export { Subject } from "mod";`,
		`type T = import("mod").Subject;`,
	} {
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.ts",
			PathKey:  "/test.ts",
		}, source, core.ScriptKindTS)
		for _, identifier := range identifiersWithText(sourceFile.AsNode(), "Subject") {
			if IsReferenceIdentifier(identifier) {
				t.Errorf("%s: Subject unexpectedly classified as a local reference", source)
			}
		}
	}
}

func TestIsReferenceIdentifierMatchesTypeScriptParserEdges(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		identifier string
		want       bool
	}{
		{name: "type query this", source: `type T = typeof this;`, identifier: "this"},
		{name: "qualified type query this", source: `type T = typeof this.member;`, identifier: "this"},
		{name: "namespace export", source: `export as namespace Missing;`, identifier: "Missing", want: true},
		{name: "import type source", source: `type T = import(Missing).Box;`, identifier: "Missing"},
		{name: "import type qualifier", source: `type T = typeof import("pkg").Missing;`, identifier: "Missing"},
		{name: "import type attributes", source: `type T = import("pkg", { with: { type: Missing } }).Box;`, identifier: "Missing"},
		{name: "import type argument", source: `type T = import("pkg").Box<Missing>;`, identifier: "Missing", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, test.source, core.ScriptKindTS)
			identifiers := identifiersWithText(sourceFile.AsNode(), test.identifier)
			if len(identifiers) != 1 {
				t.Fatalf("found %d %q identifiers, want 1", len(identifiers), test.identifier)
			}
			if got := IsReferenceIdentifier(identifiers[0]); got != test.want {
				t.Errorf("IsReferenceIdentifier(%q) = %t, want %t", test.identifier, got, test.want)
			}
		})
	}
}

func TestIsReferenceIdentifierInFileParity(t *testing.T) {
	if IsReferenceIdentifierInFile(nil, nil) {
		t.Fatal("IsReferenceIdentifierInFile(nil, nil) = true, want false")
	}

	t.Run("ImportType syntax edges", func(t *testing.T) {
		tests := []struct {
			name       string
			source     string
			identifier string
			want       bool
		}{
			{name: "import type argument", source: `type T = import(Missing).Box;`, identifier: "Missing", want: false},
			{name: "import type attributes", source: `type T = import("pkg", { with: { type: Missing } }).Box;`, identifier: "Missing", want: false},
			{name: "import type qualifier", source: `type T = typeof import("pkg").Missing;`, identifier: "Missing", want: false},
			{name: "import type nested qualifier", source: `type T = import("pkg").Deep.Missing;`, identifier: "Missing", want: false},
			{name: "import type type-argument", source: `type T = import("pkg").Box<Missing>;`, identifier: "Missing", want: true},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/test.ts",
					PathKey:  "/test.ts",
				}, test.source, core.ScriptKindTS)
				if IsReferenceIdentifierInFile(sf, nil) {
					t.Fatal("IsReferenceIdentifierInFile(sf, nil) = true, want false")
				}
				ids := identifiersWithText(sf.AsNode(), test.identifier)
				if len(ids) != 1 {
					t.Fatalf("found %d %q identifiers, want 1", len(ids), test.identifier)
				}
				got := IsReferenceIdentifierInFile(sf, ids[0])
				want := IsReferenceIdentifier(ids[0])
				if got != test.want || got != want {
					t.Errorf("IsReferenceIdentifierInFile(%q) = %t (IsReferenceIdentifier=%t), want %t", test.identifier, got, want, test.want)
				}
				if nilGot := IsReferenceIdentifierInFile(nil, ids[0]); nilGot != want {
					t.Errorf("IsReferenceIdentifierInFile(nil, %q) = %t, want %t", test.identifier, nilGot, want)
				}
			})
		}
	})

	t.Run("non-ImportType file parity", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/plain.tsx",
			PathKey:  "/plain.tsx",
		}, `
import { Dep } from "./dep";
type Alias<T> = { field: T; ref: Dep };
const local = Dep.member;
export { local as renamed };
export const View = () => <Comp prop={local}><div /></Comp>;
`, core.ScriptKindTSX)
		checked := 0
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindIdentifier {
				checked++
				got := IsReferenceIdentifierInFile(sf, node)
				want := IsReferenceIdentifier(node)
				if got != want {
					t.Errorf("identifier %q at %d: IsReferenceIdentifierInFile=%t, IsReferenceIdentifier=%t",
						node.Text(), node.Pos(), got, want)
				}
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if checked == 0 {
			t.Fatal("expected at least one identifier")
		}
	})

	t.Run("JSDoc import type parity", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jsdoc.js",
			PathKey:  "/jsdoc.js",
		}, `
/** @type {import("pkg").Foo} */
const a = 1;
/** @type {import("pkg").Box<Bar>} */
const b = a;
`, core.ScriptKindJS)
		sawFoo := false
		sawBar := false
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindIdentifier {
				got := IsReferenceIdentifierInFile(sf, node)
				want := IsReferenceIdentifier(node)
				if got != want {
					t.Errorf("JSDoc/AST identifier %q at %d: IsReferenceIdentifierInFile=%t, IsReferenceIdentifier=%t",
						node.Text(), node.Pos(), got, want)
				}
				switch node.Text() {
				case "Foo":
					sawFoo = true
					if got {
						t.Errorf("JSDoc ImportType qualifier Foo unexpectedly classified as a reference")
					}
				case "Bar":
					sawBar = true
					if !got {
						t.Errorf("JSDoc ImportType type argument Bar unexpectedly excluded as a reference")
					}
				}
			}
			return ast.ForEachChildAndJSDoc(node, sf, visit)
		}
		ast.ForEachChildAndJSDoc(sf.AsNode(), sf, visit)
		if !sawFoo || !sawBar {
			t.Fatalf("expected to visit JSDoc identifiers Foo (%t) and Bar (%t)", sawFoo, sawBar)
		}
	})
}

func TestIsTypeScriptJsxThisReference(t *testing.T) {
	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		source     string
		want       []bool
	}{
		{name: "self closing TSX", fileName: "/test.tsx", scriptKind: core.ScriptKindTSX, source: `<this />`, want: []bool{true}},
		{name: "paired TSX", fileName: "/test.tsx", scriptKind: core.ScriptKindTSX, source: `<this></this>`, want: []bool{true, true}},
		{name: "member TSX", fileName: "/test.tsx", scriptKind: core.ScriptKindTSX, source: `<this.Member />`, want: []bool{false}},
		{name: "expression TSX", fileName: "/test.tsx", scriptKind: core.ScriptKindTSX, source: `const value = this;`, want: []bool{false}},
		{name: "Espree JSX", fileName: "/test.jsx", scriptKind: core.ScriptKindJSX, source: `<this />`, want: []bool{false}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(test.fileName),
				PathKey:  tspath.PathKey(test.fileName),
			}, test.source, test.scriptKind)
			var got []bool
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindThisKeyword {
					got = append(got, IsTypeScriptJsxThisReference(node))
				}
				return node.ForEachChild(visit)
			}
			sourceFile.AsNode().ForEachChild(visit)
			if len(got) != len(test.want) {
				t.Fatalf("found %d this nodes, want %d", len(got), len(test.want))
			}
			for i := range test.want {
				if got[i] != test.want[i] {
					t.Errorf("this node %d = %t, want %t", i, got[i], test.want[i])
				}
			}
		})
	}
}

func identifiersWithText(root *ast.Node, text string) []*ast.Node {
	var identifiers []*ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIdentifier && node.Text() == text {
			identifiers = append(identifiers, node)
		}
		node.ForEachChild(visit)
		return false
	}
	root.ForEachChild(visit)
	return identifiers
}

func TestBuildFunctionTypeScopeKeepsComputedMethodKeyOutside(t *testing.T) {
	m := buildWithReferences(t, `interface I { [key](arg: Later): Result } declare const key: unique symbol; interface Later {} interface Result {}`)
	key := findReference(t, m, "key")
	if key.From == nil || key.From.Kind == KindFunctionType {
		t.Fatal("computed method key must be evaluated outside the function-type scope")
	}
	for _, name := range []string{"Later", "Result"} {
		ref := findReference(t, m, name)
		if ref.From == nil || ref.From.Kind != KindFunctionType {
			t.Fatalf("%s reference scope = %v, want KindFunctionType", name, ref.From)
		}
	}
}

func TestResolvedIdentifierSkipsAnonymousMergedDefinitions(t *testing.T) {
	m := buildWithReferences(t, `enum E { b = a, "a" = 1, a = 2 }`)
	ref := findReference(t, m, "a")
	if ref.Resolved() == nil || !ref.Resolved().Anonymous {
		t.Fatal("the first resolved definition should remain the string-literal member")
	}
	identifier := ref.ResolvedIdentifier()
	if identifier == nil || identifier.Kind != ast.KindIdentifier || identifier.Text() != "a" {
		t.Fatalf("resolved identifier = %#v, want the later named enum member", identifier)
	}
}

func TestResolveValueAtRespectsEvaluationScopesAndParameterDefaults(t *testing.T) {
	findProbe := func(t *testing.T, sf *ast.SourceFile) *ast.Node {
		t.Helper()
		var target *ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindCallExpression &&
				node.AsCallExpression().Expression.Kind == ast.KindIdentifier &&
				node.AsCallExpression().Expression.Text() == "probe" {
				target = node
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if target == nil {
			t.Fatal("missing probe() call")
		}
		return target
	}

	for _, tc := range []struct {
		name     string
		code     string
		lookup   string
		wantKind DefKind
		wantLine int
	}{
		{
			name:     "parameter default skips body const",
			code:     "import React from 'react';\nexport function render(view = probe()) {\n  const React = {};\n  return view;\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "parameter default with same-named type parameter still skips body const",
			code:     "import React from 'react';\nexport function render<React>(view = probe()) {\n  const React = {};\n  return view;\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "nested arrow in parameter default skips body const",
			code:     "import React from 'react';\nexport function render(make = () => probe()) {\n  const React = {};\n  return make();\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "parameter shadows outer binding inside default",
			code:     "import React from 'react';\nexport function render(React: any, view = probe()) {\n  return view;\n}\n",
			lookup:   "React",
			wantKind: DefParameter,
			wantLine: 2,
		},
		{
			name:     "named function expression shadows outer binding",
			code:     "import React from 'react';\nexport const f = function React() { return probe(); };\n",
			lookup:   "React",
			wantKind: DefFnExprName,
			wantLine: 2,
		},
		{
			name:     "class decorator evaluates outside class scope",
			code:     "import React from 'react';\nexport const C = @dec(probe()) class React {};\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "parameter decorator evaluates outside method scope",
			code:     "import React from 'react';\nexport class C {\n  m(@dec(probe()) React: any) { return React; }\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "switch discriminant evaluates outside switch block",
			code:     "import React from 'react';\nexport function f() {\n  switch (probe()) {\n    case 0: const React = {}; break;\n  }\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
		{
			name:     "type-only local binding does not shadow value lookup",
			code:     "import React from 'react';\nexport function f() {\n  type React = {};\n  return probe();\n}\n",
			lookup:   "React",
			wantKind: DefImport,
			wantLine: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := build(t, tc.code)
			probe := findProbe(t, m.SourceFile)
			decls := m.ResolveValueAt(probe, tc.lookup)
			if len(decls) == 0 {
				t.Fatalf("ResolveValueAt(%q) returned nil", tc.lookup)
			}
			if decls[0].Kind != tc.wantKind {
				t.Fatalf("resolved kind = %v, want %v", decls[0].Kind, tc.wantKind)
			}
		})
	}
}

func TestImplicitArgumentsBindingInOrdinaryFunctions(t *testing.T) {
	t.Run("ordinary functions shadow outer arguments", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
		}{
			{"function declaration", `var arguments = ['outer']; function count() { return arguments.length; }`},
			{"function expression", `var arguments = ['outer']; const f = function() { return arguments.length; };`},
			{"arrow inside ordinary function", `var arguments = ['outer']; function f() { return () => arguments.length; }`},
			{"method", `var arguments = ['outer']; class C { m() { return arguments.length; } }`},
			{"getter", `var arguments = ['outer']; const o = { get x() { return arguments.length; } };`},
			{"setter", `var arguments = ['outer']; const o = { set x(v) { console.log(arguments); } };`},
			{"constructor", `var arguments = ['outer']; class C { constructor() { console.log(arguments); } }`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m := buildWithReferences(t, tc.code)
				ref := findReference(t, m, "arguments")
				if len(ref.Declarations) != 0 {
					t.Fatalf("expected implicit arguments to shadow outer declaration, got %#v", ref.Declarations)
				}
				if !ref.IsImplicitBinding() {
					t.Fatal("expected ref.IsImplicitBinding() == true")
				}
			})
		}
	})

	t.Run("lexical scopes without own arguments still resolve to outer variable", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
		}{
			{"top-level arrow", `var arguments = ['outer']; const count = () => arguments.length;`},
			{"class field initializer", `var arguments = ['outer']; class C { x = arguments; }`},
			{"class static block", `var arguments = ['outer']; class C { static { console.log(arguments); } }`},
			{"computed method key", `var arguments = ['outer']; class C { [arguments[0]]() {} }`},
			{"type-space reference inside function", `type arguments = number; function f() { const x: arguments = 1; return x; }`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m := buildWithReferences(t, tc.code)
				ref := findReference(t, m, "arguments")
				if len(ref.Declarations) == 0 {
					t.Fatal("expected reference to resolve to outer declaration")
				}
				if ref.IsImplicitBinding() {
					t.Fatal("expected ref.IsImplicitBinding() == false")
				}
			})
		}
	})

	t.Run("explicit local arguments declaration wins over implicit binding", func(t *testing.T) {
		for _, code := range []string{
			`function f(arguments) { return arguments; }`,
			`function f() { var arguments = 1; return arguments; }`,
		} {
			m := buildWithReferences(t, code)
			ref := findReference(t, m, "arguments")
			if len(ref.Declarations) == 0 || ref.Declarations[0].Scope == m.Global {
				t.Fatalf("expected explicit local binding in %q, got %#v", code, ref.Declarations)
			}
			if ref.IsImplicitBinding() {
				t.Fatalf("expected IsImplicitBinding == false for explicit local binding in %q", code)
			}
		}
	})
}

func TestCatchTypeAnnotationAndComputedEnumMemberReferences(t *testing.T) {
	t.Run("catch clause type annotation resolves outer type alias", func(t *testing.T) {
		m := buildWithReferences(t, `type MyUnknown = unknown; try {} catch (e: MyUnknown) { console.log(e); }`)
		ref := findReference(t, m, "MyUnknown")
		if len(ref.Declarations) == 0 || ref.Declarations[0].Kind != DefType {
			t.Fatalf("expected MyUnknown to resolve to DefType, got %#v", ref.Declarations)
		}
	})

	t.Run("computed enum member name resolves outer value", func(t *testing.T) {
		m := buildWithReferences(t, "const s = 'a'; enum E { [`${s}`] = 1 }")
		ref := findReference(t, m, "s")
		if len(ref.Declarations) == 0 || ref.Declarations[0].Kind != DefVariable {
			t.Fatalf("expected s to resolve to DefVariable, got %#v", ref.Declarations)
		}
	})

	t.Run("parameter annotation skips body type alias when parameter shares name", func(t *testing.T) {
		m := buildWithReferences(t, `type T = string; export function f(T: number, y: T) { type T = number; return [T, y]; }`)
		var typeRef *Reference
		for _, ref := range m.References {
			if ref.Identifier.Text() == "T" && ref.IsTypeReference() {
				typeRef = ref
				break
			}
		}
		if typeRef == nil || len(typeRef.Declarations) == 0 || typeRef.Declarations[0].Scope != m.Global {
			t.Fatalf("expected y: T to resolve to outer global type T, got %#v", typeRef)
		}
	})

	t.Run("EvaluationScope and ResolveValueFromScope respect lexical scope and header visibility", func(t *testing.T) {
		findProbe := func(sf *ast.SourceFile) *ast.Node {
			var found *ast.Node
			var visit func(*ast.Node) bool
			visit = func(n *ast.Node) bool {
				if n.Kind == ast.KindStringLiteral && n.Text() == "probe" {
					found = n
					return true
				}
				return n.ForEachChild(visit)
			}
			sf.AsNode().ForEachChild(visit)
			return found
		}

		m := build(t, `const React = 1; export function f(x = "probe") { const React = 2; return [x, React]; }`)
		probe := findProbe(m.SourceFile)
		evalScope := m.EvaluationScope(probe)
		if evalScope == nil || evalScope.Kind != KindFunction {
			t.Fatalf("expected KindFunction evaluation scope, got %#v", evalScope)
		}
		decls := m.ResolveValueFromScope(evalScope, probe.Pos(), "React")
		if len(decls) == 0 || decls[0].Scope != m.Global {
			t.Fatalf("expected param-default ResolveValueFromScope to resolve outer global React, got %#v", decls)
		}

		mCond := build(t, `type T<X> = X extends infer React ? React : "probe";`)
		condProbe := findProbe(mCond.SourceFile)
		if s := mCond.EvaluationScope(condProbe); s != nil && len(s.Declarations("React")) > 0 {
			t.Fatalf("expected ConditionalType.FalseType EvaluationScope to skip infer scope, got %#v", s)
		}

		mSpace := build(t, `import { Model } from './model'; export function f(Model: number) { return "probe"; }`)
		spaceProbe := findProbe(mSpace.SourceFile)
		spaceScope := mSpace.EvaluationScope(spaceProbe)
		if decls := mSpace.ResolveFromScope(spaceScope, spaceProbe.Pos(), "Model", ReferenceType); len(decls) == 0 || decls[0].Scope != mSpace.Global || decls[0].Kind != DefImport {
			t.Fatalf("expected ReferenceType lookup to skip value-only parameter and resolve import, got %#v", decls)
		}
		if decls := mSpace.ResolveFromScope(spaceScope, spaceProbe.Pos(), "Model", ReferenceValue); len(decls) == 0 || decls[0].Scope != spaceScope || decls[0].Kind != DefParameter {
			t.Fatalf("expected ReferenceValue lookup to resolve inner parameter, got %#v", decls)
		}

		// `getScope` acquires a method signature's own scope for its computed
		// key, but scope-manager evaluates that key in the enclosing scope.
		mSig := build(t, `type Shape = { ["probe"]<React>(): void };`)
		sigProbe := findProbe(mSig.SourceFile)
		if s := mSig.Acquire(sigProbe); s == nil || len(s.Declarations("React")) == 0 {
			t.Fatalf("expected Acquire on a computed signature key to return the signature scope, got %#v", s)
		}
		if s := mSig.EvaluationScope(sigProbe); s == nil || len(s.Declarations("React")) > 0 {
			t.Fatalf("expected EvaluationScope on a computed signature key to skip the signature scope, got %#v", s)
		}
	})
}

func TestBuildPrunesJSDocCommentSyntaxInJSFiles(t *testing.T) {
	buildJS := func(t *testing.T, code string) *Manager {
		t.Helper()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.js",
			PathKey:  "/test.js",
		}, code, core.ScriptKindJS)
		return Build(sf, Options{CollectReferences: true})
	}

	hasDecl := func(m *Manager, name string) bool {
		for _, s := range m.Scopes {
			if len(s.Declarations(name)) > 0 {
				return true
			}
		}
		return false
	}
	hasRef := func(m *Manager, name string) bool {
		for _, ref := range m.References {
			if ref.Identifier.Text() == name {
				return true
			}
		}
		return false
	}

	t.Run("JSDoc template, extends, implements, type, param, returns, this, typedef, callback, import, overload", func(t *testing.T) {
		m := buildJS(t, `
import { Foo, Bar } from "./deps";

/**
 * @template {Foo} T, U
 * @extends {Set<T>}
 * @implements {Bar}
 */
export class C extends (Set) {
  /** @type {Foo} */
  prop = 1;
  /** @satisfies {Bar} */
  fn = () => {};
  /**
   * @overload
   * @template M
   * @param {Foo} x
   * @returns {M}
   */
  /** @template M */
  m(x) { return x; }
}

/** @template F */
export function f(x) { return x; }

/**
 * @overload
 * @template O
 * @param {Foo} a
 * @returns {Bar}
 */
/**
 * @param {(inner: Foo) => Bar} a
 * @returns {Bar}
 * @this {Foo}
 */
export function g(a) { return a; }

/** @typedef {Foo} SimpleAlias */
/** @typedef {number} Dotted.Alias */
/**
 * @callback Cb
 * @param {Foo} arg
 * @returns {Bar}
 */
/** @import { Imported } from "./mod" */

const bar = 1;
/** @type {Foo} */
export const typed = 1;
/** @satisfies {Foo} */
export const satisfied = bar;
export const cast = /** @type {Foo} */ (bar);
export const stacked = /** @type {Foo} @satisfies {Bar} */ (bar);
export const arr = [
  /** @typedef {number} ArrDotted.Alias */
  bar,
];
`)
		for _, forbiddenDecl := range []string{"T", "U", "M", "F", "O", "inner", "SimpleAlias", "Dotted", "Cb", "arg", "Imported", "ArrDotted"} {
			if hasDecl(m, forbiddenDecl) {
				t.Errorf("unexpected JSDoc-synthesized declaration %q in scope tree", forbiddenDecl)
			}
		}
		for _, forbiddenRef := range []string{"T", "U", "M", "F", "O", "Foo", "Bar"} {
			if hasRef(m, forbiddenRef) {
				t.Errorf("unexpected JSDoc-synthesized reference %q in scope tree", forbiddenRef)
			}
		}
		if !hasRef(m, "Set") {
			t.Error("expected authored heritage expression Set to remain referenced")
		}
		if !hasRef(m, "bar") {
			t.Error("expected authored runtime expression bar inside JSDoc casts to remain referenced")
		}
	})

	t.Run("JSDoc satisfies on export default preserves dual reference space", func(t *testing.T) {
		m := buildJS(t, `
import { Foo } from "./deps";
const val = 1;
/** @satisfies {Foo} */
export default val;
`)
		if hasRef(m, "Foo") {
			t.Fatal("expected JSDoc @satisfies type Foo to be ignored")
		}
		ref := findReference(t, m, "val")
		if !ref.IsValueReference() || !ref.IsTypeReference() {
			t.Fatalf("expected dual reference space for export default val, got value=%v type=%v", ref.IsValueReference(), ref.IsTypeReference())
		}
	})

	t.Run("source-authored TypeScript JSDoc nullable and non-nullable types remain referenced", func(t *testing.T) {
		m := buildWithReferences(t, `type Foo = number; type Bar = string; export type Mixed = ?Foo | !Bar | *;`)
		for _, name := range []string{"Foo", "Bar"} {
			ref := findReference(t, m, name)
			if ref.Resolved() == nil || ref.Resolved().Kind != DefType {
				t.Fatalf("expected %s to resolve to DefType, got %#v", name, ref.Declarations)
			}
		}
	})
}

func TestSmallScopeInlineAndMapPromotion(t *testing.T) {
	t.Run("unique small scope avoids map and returns capped single-element slice", func(t *testing.T) {
		m := build(t, `function f(a, b, c) { const d = 1; const e = 2; return a + b + c + d + e; }`)
		fnScope := m.Scopes[1]
		if fnScope.byName != nil {
			t.Fatalf("expected small unique-name scope (%d vars) to defer byName map", len(fnScope.Vars))
		}
		decls := fnScope.Declarations("b")
		if len(decls) != 1 || decls[0].Name != "b" {
			t.Fatalf("Declarations(b) = %#v, want [b]", decls)
		}
		if cap(decls) != 1 {
			t.Fatalf("cap(Declarations(b)) = %d, want 1 so append cannot overwrite Vars", cap(decls))
		}
		// Appending to the returned slice must not clobber adjacent entries in Vars.
		_ = append(decls, &Variable{Name: "mutated"})
		if fnScope.Vars[2].Name != "c" {
			t.Fatalf("Vars[2] corrupted after append: got %q, want %q", fnScope.Vars[2].Name, "c")
		}
		if got := fnScope.Declarations("missing"); got != nil {
			t.Fatalf("Declarations(missing) = %#v, want nil", got)
		}
	})

	t.Run("small scope with duplicate names materializes map in declaration order", func(t *testing.T) {
		m := build(t, `function f() { var x = 1; var x = 2; }`)
		fnScope := m.Scopes[1]
		if fnScope.byName == nil {
			t.Fatal("expected duplicate-name small scope to materialize byName map")
		}
		decls := fnScope.Declarations("x")
		if len(decls) != 2 || decls[0].ID.Pos() >= decls[1].ID.Pos() {
			t.Fatalf("Declarations(x) = %#v, want 2 declarations in order", decls)
		}
	})

	t.Run("large scope promotes to map and preserves all lookups", func(t *testing.T) {
		m := build(t, `function f(v0, v1, v2, v3, v4, v5, v6, v7, v8) { return v0 + v8; }`)
		fnScope := m.Scopes[1]
		if fnScope.byName == nil {
			t.Fatalf("expected scope with %d vars (> %d) to build byName map", len(fnScope.Vars), smallScopeMapThreshold)
		}
		for _, name := range []string{"v0", "v4", "v8"} {
			if decls := fnScope.Declarations(name); len(decls) != 1 || decls[0].Name != name {
				t.Fatalf("Declarations(%q) = %#v, want single match", name, decls)
			}
		}
	})

	t.Run("manual Scope.Add transitions cleanly across duplicates and threshold", func(t *testing.T) {
		s := &Scope{Kind: KindBlock}
		for i := range smallScopeMapThreshold {
			name := string(rune('a' + i))
			s.Add(&Variable{Name: name})
			if s.byName != nil {
				t.Fatalf("unexpected map allocation at %d unique vars", i+1)
			}
			if got := s.Declarations(name); len(got) != 1 || got[0].Name != name {
				t.Fatalf("Declarations(%q) = %#v", name, got)
			}
		}
		s.Add(&Variable{Name: "overflow"})
		if s.byName == nil {
			t.Fatal("expected map allocation after exceeding smallScopeMapThreshold")
		}
		if got := s.Declarations("overflow"); len(got) != 1 {
			t.Fatalf("Declarations(overflow) = %#v", got)
		}

		dup := &Scope{Kind: KindBlock}
		dup.Add(&Variable{Name: "x"})
		if dup.byName != nil {
			t.Fatal("unexpected map allocation at 1 var")
		}
		dup.Add(&Variable{Name: "x"})
		if dup.byName == nil || len(dup.Declarations("x")) != 2 {
			t.Fatalf("expected map promotion on duplicate Add, got byName=%v decls=%v", dup.byName, dup.Declarations("x"))
		}
	})

	t.Run("nested expression scopes resolve outer and inner bindings", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/nested.ts",
			PathKey:  "/nested.ts",
		}, `
const outer = 1;
type M<A> = { [K in keyof A]: (x: K) => [A, K, typeof outer] };
const f = (a: number) => [outer, (b: number) => a + b + outer, a];
`, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		outerVar := m.Global.Declarations("outer")[0]
		resolvedOuter := 0
		for _, ref := range m.References {
			if ref.Identifier.Text() == "outer" && ref.Resolved() == outerVar {
				resolvedOuter++
			}
			if ref.Identifier.Text() == "a" {
				if ref.Resolved() == nil || ref.Resolved().Scope.Kind != KindFunction {
					t.Fatalf("reference to a resolved to %#v, want arrow parameter", ref.Resolved())
				}
			}
		}
		if resolvedOuter != 3 {
			t.Fatalf("resolved outer refs = %d, want 3", resolvedOuter)
		}
	})
}

func TestBuildDirectExpressionAndLeafTraversal(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/direct.tsx",
		PathKey:  "/direct.tsx",
	}, `
import { Base, Comp, Dec, Key, Tag, TypeArg, Val } from './deps';

interface Sub extends Base<TypeArg> {
  plainProp: string | number | boolean | bigint | symbol | null | undefined | void | unknown | never | any | object;
  [Key]: (arg: TypeArg) => this;
  [idx: string]: Val;
}

type TupleAndPred = [label: TypeArg, ...Val[], TypeArg?];
type Guard = (input: unknown) => input is TypeArg;
type Lit = "a" | 1 | -2 | true | false | null;
type Q = typeof Val;

@Dec
class Impl extends Base {
  #priv = 1;
  method(@Dec param = Val) {
    const num = 1 + 2n;
    const str = "s" + `+"`plain`"+` + `+"`a${Val}b`"+`;
    const tagged = Tag<TypeArg>`+"`x${Val}y`"+`;
    const re = /abc/gi;
    const arr = [, ...[Val], this.#priv, new.target, import.meta];
    const obj = { plain: Val, [Key]: () => param, Val };
    const asserted = (Val as TypeArg) satisfies TypeArg;
    const cond = true ? arr[0] : (false ? null : obj.plain);
    loop: for (let i = 0; i < 1; i++) {
      if (i === 0) { continue loop; }
      break loop;
      debugger;
      ;
    }
    return <>
      <Comp<TypeArg> attr="lit" flag ns:attr="v" {...obj} onClick={() => tagged}>
        plain text {cond} {str} {num} {re} {asserted}
      </Comp>
    </>;
  }
}
export type { Sub, TupleAndPred, Guard, Lit, Q };
export { Impl };
`, core.ScriptKindTSX)
	m := Build(sf, Options{CollectReferences: true})

	counts := make(map[string]int)
	for _, ref := range m.References {
		if ref.Resolved() == nil {
			continue
		}
		counts[ref.Identifier.Text()]++
	}
	for name, minCount := range map[string]int{
		"Base":    2,
		"Comp":    2, // opening and closing tags in TSX
		"Dec":     2, // class decorator + parameter decorator
		"Key":     2, // computed property signature + computed property assignment
		"Tag":     1,
		"TypeArg": 8,
		"Val":     8,
		"param":   1,
	} {
		if counts[name] < minCount {
			t.Errorf("resolved references to %q = %d, want at least %d (all=%v)", name, counts[name], minCount, counts)
		}
	}
	for _, nonRef := range []string{"plainProp", "label", "plain", "attr", "flag", "loop", "target", "meta"} {
		for _, ref := range m.References {
			if ref.Identifier.Text() == nonRef {
				t.Errorf("unexpected reference recorded for non-binding identifier %q", nonRef)
			}
		}
	}
	// Ensure nested arrow scopes inside computed properties and JSX attributes were created.
	arrowScopes := 0
	for _, s := range m.Scopes {
		if s.Kind == KindFunction && s.Block != nil && s.Block.Kind == ast.KindArrowFunction {
			arrowScopes++
		}
	}
	if arrowScopes != 2 {
		t.Fatalf("arrow scopes = %d, want 2", arrowScopes)
	}

	// Verify angle-bracket TypeAssertionExpression preserves Type-before-Expression order in TS files.
	tsSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/assert.ts",
		PathKey:  "/assert.ts",
	}, `type T = number; const v = 1; export const out = <T>v;`, core.ScriptKindTS)
	tsMgr := Build(tsSF, Options{CollectReferences: true})
	if len(tsMgr.References) != 2 || tsMgr.References[0].Identifier.Text() != "T" || tsMgr.References[1].Identifier.Text() != "v" {
		t.Fatalf("angle-bracket assertion refs = %v, want [T, v]", tsMgr.References)
	}
}

func TestScopeBodyPosCacheAndFallback(t *testing.T) {
	t.Run("body at offset zero encodes as non-zero cache entry", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/zero.ts",
			PathKey:  "/zero.ts",
		}, `function f(a = x) { const x = 1; return a + x; }`, core.ScriptKindTS)
		fnDecl := sf.Statements.Nodes[0]
		body := fnDecl.Body()
		body.Loc = core.NewTextRange(0, body.End())
		m := Build(sf, Options{CollectReferences: true})
		fnScope := m.Scopes[1]
		if fnScope.bodyPos != 1 {
			t.Fatalf("bodyPos = %d, want 1 for body.Pos()==0", fnScope.bodyPos)
		}
		if !fnScope.hasImplicitArguments() {
			t.Fatal("expected function with body at offset 0 to have implicit arguments")
		}
		xDecls := fnScope.Declarations("x")
		if len(xDecls) != 1 {
			t.Fatalf("expected 1 x declaration in function scope, got %d", len(xDecls))
		}
		if !fnScope.bindsAt(0, true, false, xDecls) {
			t.Fatal("expected pos 0 (at body start) to bind body declaration x")
		}
		if fnScope.bindsAt(-1, true, false, xDecls) {
			t.Fatal("expected pos -1 (before body start) not to bind body declaration x")
		}
	})

	t.Run("bodyless overload sets scopeNoBody and disables implicit arguments", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/overload.ts",
			PathKey:  "/overload.ts",
		}, `function f(a: number): void; function f(a: number) { return arguments[0] + a; }`, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		overloadScope := m.Scopes[1]
		implScope := m.Scopes[2]
		if overloadScope.bodyPos != scopeNoBody {
			t.Fatalf("overload bodyPos = %d, want %d", overloadScope.bodyPos, scopeNoBody)
		}
		if overloadScope.hasImplicitArguments() {
			t.Fatal("bodyless overload must not provide implicit arguments")
		}
		if !overloadScope.bindsAt(0, true, false, overloadScope.Declarations("a")) {
			t.Fatal("overload scope should bind its parameter")
		}
		if implScope.bodyPos <= 0 || !implScope.hasImplicitArguments() {
			t.Fatalf("implementation scope bodyPos = %d, hasImplicitArguments = %v", implScope.bodyPos, implScope.hasImplicitArguments())
		}
	})

	t.Run("manual zero-value Scope falls back to Block.Body()", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/manual.ts",
			PathKey:  "/manual.ts",
		}, `function f(a = x) { const x = 1; } function g(a: number): void; const h = () => {};`, core.ScriptKindTS)
		fnWithBody := sf.Statements.Nodes[0]
		fnBodyless := sf.Statements.Nodes[1]
		arrowFn := sf.Statements.Nodes[2].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer

		built := Build(sf, Options{})
		manualWithBody := &Scope{Kind: KindFunction, Block: fnWithBody, Vars: built.Scopes[1].Vars}
		if manualWithBody.bodyPos != 0 {
			t.Fatalf("manual scope bodyPos = %d, want 0", manualWithBody.bodyPos)
		}
		if !manualWithBody.hasImplicitArguments() {
			t.Fatal("manual function scope with body should report implicit arguments")
		}
		xDecls := manualWithBody.Declarations("x")
		headerPos := fnWithBody.Parameters()[0].Initializer().Pos()
		if manualWithBody.bindsAt(headerPos, true, false, xDecls) {
			t.Fatal("manual scope fallback must not bind body var inside parameter initializer")
		}
		if !manualWithBody.bindsAt(fnWithBody.Body().Pos(), true, false, xDecls) {
			t.Fatal("manual scope fallback should bind body var inside body")
		}

		manualBodyless := &Scope{Kind: KindFunction, Block: fnBodyless}
		if manualBodyless.hasImplicitArguments() {
			t.Fatal("manual bodyless function scope must not report implicit arguments")
		}

		manualArrow := &Scope{Kind: KindFunction, Block: arrowFn}
		if manualArrow.hasImplicitArguments() {
			t.Fatal("manual arrow function scope must not report implicit arguments")
		}
	})
}

func BenchmarkBuild(b *testing.B) {
	var large strings.Builder
	large.WriteString("import { depA, depB, depC } from './deps';\n")
	for i := range 40 {
		large.WriteString("export class Service")
		large.WriteRune(rune('A' + i%26))
		large.WriteString(" extends depA {\n")
		large.WriteString("  value = depB;\n")
		large.WriteString("  compute(a, b, { c = depC }) {\n")
		large.WriteString("    let total = a + b + c;\n")
		large.WriteString("    if (total > 0) { var hoisted = total * 2; total += hoisted; }\n")
		large.WriteString("    for (let j = 0; j < 10; j++) { total += j + this.value; }\n")
		large.WriteString("    const fn = (x) => x + total;\n")
		large.WriteString("    return fn(a);\n")
		large.WriteString("  }\n")
		large.WriteString("}\n")
	}

	var smallScopes strings.Builder
	smallScopes.WriteString("import { helper, logger } from './util';\n")
	for i := range 80 {
		smallScopes.WriteString("export const fn")
		smallScopes.WriteRune(rune('A' + i%26))
		smallScopes.WriteRune(rune('0' + i/26))
		smallScopes.WriteString(" = (item: { id: string; count: number }) => {\n")
		smallScopes.WriteString("  const key = item.id;\n")
		smallScopes.WriteString("  if (item.count > 0) {\n")
		smallScopes.WriteString("    const next = helper(key, item.count + 1);\n")
		smallScopes.WriteString("    try { return next.value; } catch (err) { logger(err, key); }\n")
		smallScopes.WriteString("  }\n")
		smallScopes.WriteString("  return key;\n")
		smallScopes.WriteString("};\n")
	}

	var largeTSX strings.Builder
	largeTSX.WriteString("import React, { useCallback, useEffect, useMemo, useState } from 'react';\n")
	largeTSX.WriteString("import { formatValue, trackEvent, type BaseProps } from './shared';\n")
	largeTSX.WriteString("type PrimitiveMap = { a: string; b: number; c: boolean; d: bigint; e: symbol; f: null; g: undefined; h: void; i: unknown; j: never; k: object };\n")
	for i := range 30 {
		suffix := string([]rune{rune('A' + i%26), rune('0' + i/26)})
		largeTSX.WriteString("export interface CardProps" + suffix + " extends BaseProps {\n")
		largeTSX.WriteString("  title: string;\n")
		largeTSX.WriteString("  count: number;\n")
		largeTSX.WriteString("  active?: boolean;\n")
		largeTSX.WriteString("  meta?: Record<string, string | number | boolean | null | undefined>;\n")
		largeTSX.WriteString("  onSelect: (id: string, index: number) => void;\n")
		largeTSX.WriteString("}\n")
		largeTSX.WriteString("export const Card" + suffix + " = (props: CardProps" + suffix + ") => {\n")
		largeTSX.WriteString("  const { title, count = 0, active = false, meta, onSelect } = props;\n")
		largeTSX.WriteString("  const [open, setOpen] = useState<boolean>(false);\n")
		largeTSX.WriteString("  const label = useMemo(() => {\n")
		largeTSX.WriteString("    const total = count * 2 + 10 - 1;\n")
		largeTSX.WriteString("    const flag = active && total > 0 && title !== '';\n")
		largeTSX.WriteString("    const tag = flag ? `item-${title}-${total}` : 'empty';\n")
		largeTSX.WriteString("    const matched = /^[a-z0-9-]+$/i.test(tag);\n")
		largeTSX.WriteString("    return matched ? formatValue(tag, 1, 2, true, false, null) : 'fallback';\n")
		largeTSX.WriteString("  }, [title, count, active]);\n")
		largeTSX.WriteString("  const handleClick = useCallback((idx: number) => {\n")
		largeTSX.WriteString("    setOpen((prev) => !prev);\n")
		largeTSX.WriteString("    onSelect(label, idx + 1);\n")
		largeTSX.WriteString("    trackEvent('click', { id: label, open: !open, ratio: 0.5, extra: meta?.key ?? 'none' });\n")
		largeTSX.WriteString("  }, [label, open, meta, onSelect]);\n")
		largeTSX.WriteString("  useEffect(() => {\n")
		largeTSX.WriteString("    if (!active) { return; }\n")
		largeTSX.WriteString("    for (let k = 0; k < 4; k++) {\n")
		largeTSX.WriteString("      if (k === 2) { continue; }\n")
		largeTSX.WriteString("      if (k > 3) { break; }\n")
		largeTSX.WriteString("      trackEvent('view', { step: k, label });\n")
		largeTSX.WriteString("    }\n")
		largeTSX.WriteString("  }, [active, label]);\n")
		largeTSX.WriteString("  return (\n")
		largeTSX.WriteString("    <>\n")
		largeTSX.WriteString("      <section className=\"card\" data-active=\"true\" aria-label=\"card-section\">\n")
		largeTSX.WriteString("        <h2 className=\"card-title\">{title} ({count})</h2>\n")
		largeTSX.WriteString("        <p className=\"card-body\">Summary text: {label}</p>\n")
		largeTSX.WriteString("        <button type=\"button\" disabled={!active} onClick={() => handleClick(0)}>Select</button>\n")
		largeTSX.WriteString("      </section>\n")
		largeTSX.WriteString("    </>\n")
		largeTSX.WriteString("  );\n")
		largeTSX.WriteString("};\n")
	}

	cases := []struct {
		name string
		code string
		kind core.ScriptKind
		opts Options
	}{
		{name: "reexport", code: `export { x, y } from './example';`, kind: core.ScriptKindTS, opts: Options{CollectReferences: true}},
		{name: "identity", code: `export const id = x => x;`, kind: core.ScriptKindTS, opts: Options{CollectReferences: true}},
		{name: "classes", code: large.String(), kind: core.ScriptKindTS, opts: Options{CollectReferences: true}},
		{name: "small_scopes", code: smallScopes.String(), kind: core.ScriptKindTS, opts: Options{CollectReferences: true}},
		{name: "large_tsx", code: largeTSX.String(), kind: core.ScriptKindTSX, opts: Options{CollectReferences: true}},
		{name: "large_tsx_decls_only", code: largeTSX.String(), kind: core.ScriptKindTSX, opts: Options{CollectReferences: false}},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			fileName := "/bench.ts"
			if tc.kind == core.ScriptKindTSX {
				fileName = "/bench.tsx"
			}
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(fileName),
				PathKey:  tspath.PathKey(fileName),
			}, tc.code, tc.kind)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				Build(sf, tc.opts)
			}
		})
	}
}

func TestESLintReferenceSpaceFastPathsMatchInTypePosition(t *testing.T) {
	t.Parallel()

	source := `
namespace NS { export class Base {} export interface Iface {} export type T = number; }
import Alias = NS.Base;
type QRef = NS.T;
type QQuery = typeof NS.Base;
type BareQuery = typeof valueExpr;
class ExtendsClass extends NS.Base implements NS.Iface {}
interface ExtendsIface extends NS.Iface {}
declare function dec(target: unknown): void;
declare function genericCall<T>(a: unknown, b?: unknown): unknown;
declare class GenericCtor<T> { constructor(a: unknown); }
declare function tagFn<T>(s: TemplateStringsArray, v: unknown): unknown;
const valueExpr = 1;
const propVal = NS.Base;
@dec
class Decorated {
  prop = valueExpr;
  [valueExpr] = 1;
}
async function* gen(param = valueExpr) {
  const { a = valueExpr } = { ...valueExpr };
  const arr = [...valueExpr];
  await valueExpr;
  yield valueExpr;
  typeof valueExpr;
  void valueExpr;
  delete propVal.name;
  const nn = valueExpr!;
  genericCall<QRef>(valueExpr, propVal);
  new GenericCtor<QRef>(valueExpr);
  tagFn<QRef>` + "`${valueExpr}`" + `;
  const arrow = () => valueExpr;
  for (let i = valueExpr; valueExpr; valueExpr) {}
  for (const k in valueExpr) {}
  for (const v of valueExpr) {}
  while (valueExpr) {}
  do {} while (valueExpr);
  switch (valueExpr) {
    case valueExpr:
      throw valueExpr;
  }
  return [Alias, a, arr, nn, arrow, param, Decorated, ExtendsClass];
}
`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/ref_space_fast_paths.ts",
		PathKey:  "/ref_space_fast_paths.ts",
	}, source, core.ScriptKindTS)
	m := Build(sf, Options{CollectReferences: true})
	if len(m.References) == 0 {
		t.Fatal("expected collected references")
	}

	// Verify every non-export, non-predicate reference agrees with InTypePosition.
	var sawType, sawValue int
	for _, ref := range m.References {
		id := ref.Identifier
		got := ESLintReferenceSpace(id)
		want := ReferenceValue
		if InTypePosition(id) {
			want = ReferenceType
		}
		if got != want {
			t.Errorf("ESLintReferenceSpace(%q at %d, parent=%v) = %v, want %v",
				id.AsIdentifier().Text, id.Pos(), id.Parent.Kind, got, want)
		}
		if got == ReferenceType {
			sawType++
		} else {
			sawValue++
		}
	}
	if sawType == 0 || sawValue == 0 {
		t.Fatalf("expected both type and value references, got type=%d value=%d", sawType, sawValue)
	}
}

func TestImportTypeBuilderVisitsOnlyTypeArguments(t *testing.T) {
	t.Parallel()

	source := `
type Used1 = string;
type Used2 = number;
type Ignored = boolean;
type T = import("mod", { with: { type: Ignored } }).Deep.Qual<Used1, (p: Used2) => p extends infer U ? U : never>;
`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/import_type_builder.ts",
		PathKey:  "/import_type_builder.ts",
	}, source, core.ScriptKindTS)
	m := Build(sf, Options{CollectReferences: true})

	refNames := make(map[string]int)
	for _, ref := range m.References {
		refNames[ref.Identifier.AsIdentifier().Text]++
	}
	for _, expected := range []string{"Used1", "Used2", "p", "U"} {
		if refNames[expected] == 0 {
			t.Errorf("expected reference to %q inside ImportType.TypeArguments, got %v", expected, refNames)
		}
	}
	for _, skipped := range []string{"Ignored", "type", "Deep", "Qual"} {
		if refNames[skipped] != 0 {
			t.Errorf("unexpected reference to %q outside ImportType.TypeArguments, got %v", skipped, refNames)
		}
	}
}

func TestBuildHoistVarOnlySkipAndEmptyScopeLookupParent(t *testing.T) {
	t.Parallel()

	t.Run("no-var file still hoists scope-less functions", func(t *testing.T) {
		t.Parallel()
		// Identifiers containing "var" as a substring must not defeat boundary matching,
		// and skipping hoistVarOnly must keep scope-less function hoisting intact.
		source := `
const variable = 1;
const myVar = 2;
function outer(cond: boolean) {
  if (cond) function hoistedIf() { return variable + myVar; }
  while (cond) function hoistedWhile() {}
  lbl: function hoistedLabel() {}
  return [hoistedIf, hoistedWhile, hoistedLabel];
}
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/no_var_scope_less.ts",
			PathKey:  "/no_var_scope_less.ts",
		}, source, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		var fnScope *Scope
		for _, s := range m.Scopes {
			if s.Kind == KindFunction {
				fnScope = s
				break
			}
		}
		if fnScope == nil {
			t.Fatal("expected function scope")
		}
		for _, name := range []string{"hoistedIf", "hoistedWhile", "hoistedLabel"} {
			assertDeclares(t, fnScope, name, DefFunctionName)
		}
	})

	t.Run("var adjacent to punctuation still hoists to function scope", func(t *testing.T) {
		t.Parallel()
		source := `
function f(list: any[]) {
  {var[a]=list;}
  for(var{b}of list){}
  ;if (list.length) { var/*c*/c = 1; }
  return [a, b, c];
}
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/var_punct.ts",
			PathKey:  "/var_punct.ts",
		}, source, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		var fnScope *Scope
		for _, s := range m.Scopes {
			if s.Kind == KindFunction {
				fnScope = s
				break
			}
		}
		if fnScope == nil {
			t.Fatal("expected function scope")
		}
		for _, name := range []string{"a", "b", "c"} {
			assertDeclares(t, fnScope, name, DefVariable)
		}
	})

	t.Run("lookupParent skips empty scopes and preserves implicit arguments with zero vars", func(t *testing.T) {
		t.Parallel()
		// Zero explicit declarations in the entire file, nested empty blocks and
		// arrow functions inside a non-arrow function referencing `arguments`.
		source := `
(function () {
  {
    {
      (() => {
        try {
          return arguments;
        } catch {
          return arguments;
        }
      })();
    }
  }
});
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/zero_vars_arguments.ts",
			PathKey:  "/zero_vars_arguments.ts",
		}, source, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		argRefs := 0
		for _, ref := range m.References {
			if ref.Identifier.AsIdentifier().Text == "arguments" {
				argRefs++
				if !ref.IsImplicitBinding() {
					t.Errorf("arguments reference at %d did not resolve to implicit binding", ref.Identifier.Pos())
				}
			}
		}
		if argRefs != 2 {
			t.Fatalf("found %d arguments references, want 2", argRefs)
		}
	})

	t.Run("lookupParent skips empty scopes to resolve outer declarations", func(t *testing.T) {
		t.Parallel()
		source := `
const outerVal = 1;
const fn = () => {
  {
    {
      try {
        return (() => outerVal)();
      } catch {
        return outerVal;
      }
    }
  }
};
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/empty_scope_chain.ts",
			PathKey:  "/empty_scope_chain.ts",
		}, source, core.ScriptKindTS)
		m := Build(sf, Options{CollectReferences: true})
		resolved := 0
		for _, ref := range m.References {
			if ref.Identifier.AsIdentifier().Text == "outerVal" {
				if ref.Resolved() == nil || ref.Resolved().Scope != m.Global {
					t.Fatalf("outerVal at %d resolved to %v, want global binding", ref.Identifier.Pos(), ref.Resolved())
				}
				resolved++
			}
		}
		if resolved != 2 {
			t.Fatalf("found %d outerVal references, want 2", resolved)
		}
	})
}

func TestMayIntroduceScopeContract(t *testing.T) {
	t.Parallel()

	if MayIntroduceScope(nil) {
		t.Fatal("MayIntroduceScope(nil) = true, want false")
	}

	tsFixture := `
function fnDecl(a: number) { return a; }
const fnExpr = function namedFn(x: number) { return x; };
const arrow = (x: number) => x;
const objLiteral = {
  m(x: number) { return x; },
  get g() { return 1; },
  set s(v: number) {},
};
class DeclClass<T> {
  field = 1;
  constructor(x: T) {}
  method(x: T) { return x; }
  get prop() { return 1; }
  set prop(v: number) {}
  static { const s = 1; }
}
const ExprClass = class InnerClass<T> {
  field = 2;
};
type FnType = (a: number) => void;
type CtorType = new (a: number) => DeclClass<number>;
interface GenericIface<T> {
  (a: T): void;
  new (a: number): object;
  sig(a: T): void;
}
type GenericAlias<T> = T;
type Mapped<T> = { [K in keyof T]: T[K] };
type Cond<T> = T extends Array<infer U> ? U : never;
enum Color { Red = 1 }
namespace NS { export const x = 1; }
declare global { var g: number; }
{ const b = 1; }
for (let i = 0; i < 1; i++) {}
for (const k in objLiteral) {}
for (const v of [1]) {}
try {} catch (err) { const c = err; }
switch (1) { case 1: const sc = 1; break; }
`
	jsFixture := `
/**
 * @template T
 * @typedef {{ value: T }} Box
 */
with (obj) { const w = 1; }
`

	tsSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/contract.ts",
		PathKey:  "/contract.ts",
	}, tsFixture, core.ScriptKindTS)
	jsSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/contract.js",
		PathKey:  "/contract.js",
	}, jsFixture, core.ScriptKindJS)

	if MayIntroduceScope(tsSF.AsNode()) {
		t.Fatal("MayIntroduceScope(SourceFile) = true, want false")
	}

	seenBlockKinds := make(map[ast.Kind]bool)
	seenScopeKinds := make(map[Kind]bool)

	checkManager := func(m *Manager) {
		for _, s := range m.Scopes {
			seenScopeKinds[s.Kind] = true
			if s == m.Global {
				continue
			}
			if s.Block == nil {
				t.Fatalf("non-global scope %v has nil Block", s.Kind)
			}
			if s.Kind == KindClassFieldInitializer {
				if s.Block.Parent == nil ||
					s.Block.Parent.Kind != ast.KindPropertyDeclaration ||
					s.Block.Parent.Initializer() != s.Block {
					t.Fatalf("KindClassFieldInitializer block %v is not a PropertyDeclaration.Initializer()", s.Block.Kind)
				}
				if !MayIntroduceScope(s.Block.Parent) {
					t.Fatalf("MayIntroduceScope(%v) = false for PropertyDeclaration owning field initializer", s.Block.Parent.Kind)
				}
				seenBlockKinds[s.Block.Parent.Kind] = true
				continue
			}
			if !MayIntroduceScope(s.Block) {
				t.Fatalf("pushed scope kind %v has Block kind %v not covered by MayIntroduceScope", s.Kind, s.Block.Kind)
			}
			seenBlockKinds[s.Block.Kind] = true
		}
	}

	checkManager(Build(tsSF, Options{CollectReferences: true}))
	checkManager(Build(jsSF, Options{CollectReferences: true, IncludeJSDoc: true}))

	// Verify the fixture actually exercised every scope.Kind and every AST kind
	// listed in MayIntroduceScope.
	expectedScopeKinds := []Kind{
		KindGlobal,
		KindFunction,
		KindFunctionType,
		KindFunctionExprName,
		KindBlock,
		KindCatch,
		KindClass,
		KindModule,
		KindType,
		KindClassStaticBlock,
		KindClassFieldInitializer,
		KindWith,
	}
	for _, k := range expectedScopeKinds {
		if !seenScopeKinds[k] {
			t.Errorf("contract fixture did not exercise scope.Kind %v", k)
		}
	}

	expectedBlockKinds := []ast.Kind{
		ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindFunctionType,
		ast.KindConstructorType,
		ast.KindCallSignature,
		ast.KindConstructSignature,
		ast.KindMethodSignature,
		ast.KindMappedType,
		ast.KindConditionalType,
		ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindPropertyDeclaration,
		ast.KindClassStaticBlockDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindJSTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindBlock,
		ast.KindForStatement,
		ast.KindForInStatement,
		ast.KindForOfStatement,
		ast.KindCatchClause,
		ast.KindSwitchStatement,
		ast.KindWithStatement,
	}
	for _, k := range expectedBlockKinds {
		if !seenBlockKinds[k] {
			t.Errorf("contract fixture did not exercise MayIntroduceScope kind %v", k)
		}
	}
}
