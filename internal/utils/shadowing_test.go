package utils_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestCrossesWithScope(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/with.js", PathKey: "/with.js"}, `
		with (source()) {
			const local = fn;
			var hoisted = fn;
			local();
			hoisted();
			const captured = () => outer();
			with (nested()) { local(1); }
		}
	`, core.ScriptKindJS)
	binder.BindSourceFile(file)
	resolver := binder.NameResolver{Globals: file.Locals}
	for call, want := range map[string]bool{
		"source()": false, "local()": false, "hoisted()": true,
		"outer()": true, "nested()": true, "local(1)": true,
	} {
		id := findNodeWithText(t, file, call).Expression()
		symbol := resolver.Resolve(id, id.Text(), ast.SymbolFlagsValue, nil, true, false)
		if got := utils.CrossesWithScope(id, symbol); got != want {
			t.Errorf("%s crosses with scope = %v, want %v", call, got, want)
		}
	}
}

func TestIsNameShadowedBetweenEnumDeclaration(t *testing.T) {
	source := `enum value {
  A = value.present,
}
value.outside;
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	shadowed := utils.AccessExpressionObject(findNodeWithText(t, sourceFile, "value.present"))
	if shadowed == nil || !utils.IsNameShadowedBetween(shadowed, sourceFile.AsNode(), "value") {
		t.Fatal("expected enum declaration to shadow the namespace before the source-file boundary")
	}

	outsideRef := utils.AccessExpressionObject(findNodeWithText(t, sourceFile, "value.outside"))
	if outsideRef == nil || utils.IsNameShadowedBetween(outsideRef, sourceFile.AsNode(), "value") {
		t.Fatal("expected reference outside enum scope not to be shadowed")
	}
}

func TestIsNameShadowedBetweenVarHoisting(t *testing.T) {
	t.Parallel()

	if utils.IsNameShadowedBetween(nil, nil, "a") {
		t.Fatal("IsNameShadowedBetween(nil, nil, \"a\") = true, want false")
	}

	// HasShadowingDeclaration preserves `var` detection for block callers such
	// as import/namespace checking class static blocks.
	staticBlockFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/static-block.ts",
		PathKey:  "/static-block.ts",
	}, `class C { static { var ns = {}; } }`, core.ScriptKindTS)
	staticBody := findNodeWithText(t, staticBlockFile, `{ var ns = {}; }`)
	if !utils.HasShadowingDeclaration(staticBody, "ns") {
		t.Fatal("HasShadowingDeclaration(static block with var ns) = false, want true")
	}

	tests := []struct {
		name string
		code string
		want bool
	}{
		// Hoisted `var` in same function scope does not shadow the function's parameter.
		{name: "var in function body", code: `function f(a: any) { var a = 1; use(a); }`, want: false},
		{name: "var in nested block", code: `function f(a: any) { if (cond) { var a = 1; use(a); } }`, want: false},
		{name: "var in switch case", code: `function f(a: any) { switch (x) { case 1: var a = 1; use(a); } }`, want: false},
		{name: "var in for initializer", code: `function f(a: any) { for (var a = 0; a < 1; a++) { use(a); } }`, want: false},
		{name: "var in for-in initializer", code: `function f(a: any) { for (var a in obj) { use(a); } }`, want: false},
		{name: "var in for-of initializer", code: `function f(a: any) { for (var a of arr) { use(a); } }`, want: false},
		// Block-scoped declarations shadow the enclosing parameter.
		{name: "let in nested block", code: `function f(a: any) { if (cond) { let a = 1; use(a); } }`, want: true},
		{name: "const in nested block", code: `function f(a: any) { if (cond) { const a = 1; use(a); } }`, want: true},
		{name: "using in nested block", code: `function f(a: any) { if (cond) { using a = get(); use(a); } }`, want: true},
		{name: "class in nested block", code: `function f(a: any) { if (cond) { class a {} use(a); } }`, want: true},
		{name: "function in nested block", code: `function f(a: any) { if (cond) { function a() {} use(a); } }`, want: true},
		{name: "unbraced function in nested block", code: `function f(a: any) { { if (cond) function a() {} use(a); } }`, want: true},
		{name: "let in switch case", code: `function f(a: any) { switch (x) { case 1: let a = 1; case 2: use(a); } }`, want: true},
		{name: "unbraced function in switch case", code: `function f(a: any) { switch (x) { case 1: if (cond) function a() {} case 2: use(a); } }`, want: true},
		{name: "let in for initializer", code: `function f(a: any) { for (let a = 0; a < 1; a++) { use(a); } }`, want: true},
		{name: "const in for-of initializer", code: `function f(a: any) { for (const a of arr) { use(a); } }`, want: true},
		// Nested variable environments (function, class static block, namespace) capture hoisted `var`.
		{name: "var in nested function", code: `function f(a: any) { function g() { if (cond) { var a = 1; } use(a); } }`, want: true},
		{name: "var in nested arrow", code: `function f(a: any) { const g = () => { for (var a of arr) {} use(a); }; }`, want: true},
		{name: "var in class static block", code: `function f(a: any) { class C { static { if (cond) { var a = 1; } use(a); } } }`, want: true},
		{name: "var in namespace block", code: `function f(a: any) { namespace N { if (cond) { var a = 1; } use(a); } }`, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			fn := sourceFile.Statements.Nodes[0]
			useCall := findNodeWithText(t, sourceFile, "use(a)")
			ident := useCall.AsCallExpression().Arguments.Nodes[0]
			if got := utils.IsNameShadowedBetween(ident, fn, "a"); got != tt.want {
				t.Errorf("IsNameShadowedBetween() = %v, want %v (code: %s)", got, tt.want, tt.code)
			}
		})
	}
}

func TestGetConstVariableInitializer(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "const-variable-initializer.ts")
	code := `
const direct = [];
consumeDirect(direct);
consumeParenthesized((direct));
let mutable = {};
consumeMutable(mutable);
var legacy = {};
consumeLegacy(legacy);
const assertedSource = [];
consumeAsserted(assertedSource as unknown[]);
const {destructured} = source;
consumeDestructured(destructured);
{
	const shadowed = {};
	consumeShadowed(shadowed);
}
consumeAfter(after);
const after = new Array();
declare const missing: unknown;
consumeMissing(missing);
declare const duplicate: unknown;
declare const duplicate: unknown;
consumeDuplicate(duplicate);
function callable() {}
consumeCallable(callable);
const parameter = [];
function parameterScope(parameter: unknown) {
	consumeParameter(parameter);
}
const NamedFunction = [];
const functionHolder = function NamedFunction() {
	consumeNamedFunction(NamedFunction);
};
const NamedClass = [];
const classHolder = class NamedClass {
	method() {
		consumeNamedClass(NamedClass);
	}
};
const caught = [];
try {} catch (caught) {
	consumeCaught(caught);
}
`

	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram() error = %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatal("program did not contain test source file")
	}
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	tests := []struct {
		name     string
		callText string
		want     string
	}{
		{name: "direct const", callText: "consumeDirect(direct)", want: "[]"},
		{name: "parenthesized reference", callText: "consumeParenthesized((direct))", want: "[]"},
		{name: "let declaration", callText: "consumeMutable(mutable)"},
		{name: "var declaration", callText: "consumeLegacy(legacy)"},
		{name: "assertion wrapper is significant", callText: "consumeAsserted(assertedSource as unknown[])"},
		{name: "destructured declaration", callText: "consumeDestructured(destructured)", want: "source"},
		{name: "nested shadowing", callText: "consumeShadowed(shadowed)", want: "{}"},
		{name: "declaration after reference", callText: "consumeAfter(after)", want: "new Array()"},
		{name: "missing initializer", callText: "consumeMissing(missing)"},
		{name: "multiple declarations", callText: "consumeDuplicate(duplicate)"},
		{name: "non-variable declaration", callText: "consumeCallable(callable)"},
		{name: "parameter shadow", callText: "consumeParameter(parameter)"},
		{name: "named function expression shadow", callText: "consumeNamedFunction(NamedFunction)"},
		{name: "named class expression shadow", callText: "consumeNamedClass(NamedClass)"},
		{name: "catch binding shadow", callText: "consumeCaught(caught)"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			call := findNodeWithText(t, sourceFile, test.callText)
			if !ast.IsCallExpression(call) || len(call.Arguments()) != 1 {
				t.Fatalf("%q is not a one-argument call", test.callText)
			}
			initializer := utils.GetConstVariableInitializer(call.Arguments()[0], typeChecker)
			if test.want == "" {
				if initializer != nil {
					t.Fatalf("GetConstVariableInitializer() = %q, want nil",
						utils.TrimmedNodeText(sourceFile, initializer))
				}
				if withoutChecker := utils.GetConstVariableInitializer(
					call.Arguments()[0],
					nil,
				); withoutChecker != nil {
					t.Fatalf("GetConstVariableInitializer(nil checker) = %q, want nil",
						utils.TrimmedNodeText(sourceFile, withoutChecker))
				}
				return
			}
			if initializer == nil {
				t.Fatalf("GetConstVariableInitializer() = nil, want %q", test.want)
			}
			if got := utils.TrimmedNodeText(sourceFile, initializer); got != test.want {
				t.Fatalf("GetConstVariableInitializer() = %q, want %q", got, test.want)
			}

			initializerWithoutChecker := utils.GetConstVariableInitializer(call.Arguments()[0], nil)
			if initializerWithoutChecker == nil {
				t.Fatalf("GetConstVariableInitializer(nil checker) = nil, want %q", test.want)
			}
			if got := utils.TrimmedNodeText(sourceFile, initializerWithoutChecker); got != test.want {
				t.Fatalf("GetConstVariableInitializer(nil checker) = %q, want %q",
					got, test.want)
			}
		})
	}
}

// TestShadowingScopeModels locks in the three scope models the shadowing
// helpers implement, using `Target()` as the single reference in each snippet:
//
//   - IsShadowed follows runtime lexical semantics, and additionally treats a
//     namespace body as a scope of its own.
//   - IsShadowedFromParameterInitializer adds the declarations scope-manager
//     puts in a function scope but runtime semantics keep out of a parameter
//     environment.
//   - HasEnclosingTypeParameter adds the type parameters scope-manager keeps
//     in the lexical chain.
//
// A parameter decorator cuts across all three: a reference sitting directly in
// one still acquires the decorated function's scope, but scope-manager attaches
// a scope created inside the decorator to the enclosing class instead, so the
// decorated function drops out of the chain entirely.
func TestShadowingScopeModels(t *testing.T) {
	tests := []struct {
		name                   string
		code                   string
		shadowed               bool
		fromParameterInit      bool
		enclosingParameter     bool
		enclosingTypeParameter bool
	}{
		// A namespace body is a scope of its own.
		{
			name:     "namespace const",
			code:     `namespace N { const Target = f; Target(); }`,
			shadowed: true,
		},
		{
			name:     "namespace var hoists to the module block",
			code:     `namespace N { var Target = 1; { Target(); } }`,
			shadowed: true,
		},
		{
			name:     "namespace import equals",
			code:     `namespace N { import Target = globalThis.x; Target(); }`,
			shadowed: true,
		},
		{
			name: "namespace declaration does not reach the outer scope",
			code: `namespace N { const Target = f; } Target();`,
		},

		// A body declaration doesn't shadow a default value at runtime, but
		// scope-manager puts both in one function scope.
		{
			name:              "parameter default, body var",
			code:              `function f(a = Target()) { var Target; }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body let",
			code:              `function f(a = Target()) { let Target; }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, var hoisted from a nested block",
			code:              `function f(a = Target()) { if (b) { var Target; } }`,
			fromParameterInit: true,
		},
		{
			name: "parameter default, let in a nested block stays there",
			code: `function f(a = Target()) { { let Target; } }`,
		},
		{
			name:              "parameter default, reference nested in an arrow",
			code:              `function f(a = () => Target()) { var Target; }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body type alias",
			code:              `function f(a = Target()) { type Target = {}; }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body interface",
			code:              `function f(a = Target()) { interface Target {} }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body import equals",
			code:              `function f(a = Target()) { import Target = require("x"); }`,
			fromParameterInit: true,
		},

		// A reference directly in a parameter decorator acquires the decorated
		// function's scope.
		{
			name:              "parameter decorator, body var",
			code:              `class C { m(@dec(Target()) x: number) { var Target; } }`,
			fromParameterInit: true,
		},
		{
			name:               "parameter decorator, sibling parameter",
			code:               `class C { m(@dec(Target()) x: number, Target: any) { } }`,
			shadowed:           true,
			enclosingParameter: true,
		},
		{
			name:                   "parameter decorator, method type parameter",
			code:                   `class C { m<Target>(@dec(Target()) x: number) { } }`,
			enclosingTypeParameter: true,
		},
		{
			name:               "parameter decorator, object method computed name, sibling parameter",
			code:               `class C { m(@dec({ [Target()]() {} }) x: number, Target: any) { } }`,
			enclosingParameter: true,
		},

		// A scope created inside a parameter decorator belongs to the enclosing
		// class, so the decorated function drops out of the chain.
		{
			name: "nested scope in a parameter decorator, body var",
			code: `class C { m(@dec(() => Target()) x: number) { var Target; } }`,
		},
		{
			name: "nested scope in a parameter decorator, sibling parameter",
			code: `class C { m(@dec(() => Target()) x: number, Target: any) { } }`,
		},
		{
			name: "nested scope in a parameter decorator, method type parameter",
			code: `class C { m<Target>(@dec(() => Target()) x: number) { } }`,
		},
		{
			name:     "nested scope in a parameter decorator, class name",
			code:     `class Target { m(@dec(() => Target()) x: number) { } }`,
			shadowed: true,
		},
		{
			name:                   "nested scope in a parameter decorator, class type parameter",
			code:                   `class C<Target> { m(@dec(() => Target()) x: number) { } }`,
			enclosingTypeParameter: true,
		},

		// A member's decorators and computed name belong to the enclosing class
		// or object literal, so the member's own scope never reaches them.
		{
			name: "method decorator, body var",
			code: `class C { @dec(Target()) m() { var Target; } }`,
		},
		{
			name: "method decorator, parameter",
			code: `class C { @dec(Target()) m(Target: any) { } }`,
		},
		{
			name: "method decorator, method type parameter",
			code: `class C { @dec(Target()) m<Target>() { } }`,
		},
		{
			name:                   "method decorator, class type parameter",
			code:                   `class C<Target> { @dec(Target()) m() { } }`,
			enclosingTypeParameter: true,
		},
		{
			name: "accessor decorator, body var",
			code: `class C { @dec(Target()) get m() { var Target; return 1; } }`,
		},
		{
			name: "computed method name, body var",
			code: `class C { [Target()]() { var Target; } }`,
		},
		{
			name: "computed method name, parameter",
			code: `class C { [Target()](Target: any) { } }`,
		},
		{
			name: "computed method name, method type parameter",
			code: `class C { [Target()]<Target>() { } }`,
		},
		{
			name:                   "computed method name, class type parameter",
			code:                   `class C<Target> { [Target()]() { } }`,
			enclosingTypeParameter: true,
		},
		{
			name:     "computed method name, class name",
			code:     `class Target { [Target()]() { } }`,
			shadowed: true,
		},
		{
			name: "computed object method name, body var",
			code: `const o = { [Target()]() { var Target; } };`,
		},

		// A function declaration with no block to hold it is defined in the
		// innermost scope that already exists at its position.
		{
			name:              "parameter default, body function in an if branch",
			code:              `function f(a = Target()) { if (b) function Target() {} }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body function in an else branch",
			code:              `function f(a = Target()) { if (b) ; else function Target() {} }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body function in a labelled statement",
			code:              `function f(a = Target()) { lbl: function Target() {} }`,
			fromParameterInit: true,
		},
		{
			name:              "parameter default, body function in an unbraced loop",
			code:              `function f(a = Target()) { while (b) function Target() {} }`,
			fromParameterInit: true,
		},
		{
			name: "parameter default, body function in a nested block stays there",
			code: `function f(a = Target()) { { function Target() {} } }`,
		},
		{
			name: "parameter default, body function in a let-scoped loop stays there",
			code: `function f(a = Target()) { for (let i; ;) function Target() {} }`,
		},
		{
			name:     "function in an if branch reaches the function scope",
			code:     `function f() { if (b) function Target() {} Target(); }`,
			shadowed: true,
		},
		{
			name:     "function in an if branch reaches the source file scope",
			code:     `if (b) function Target() {} Target();`,
			shadowed: true,
		},
		{
			name:     "function in an if branch reaches the namespace scope",
			code:     `namespace N { if (b) function Target() {} Target(); }`,
			shadowed: true,
		},
		{
			name:     "function in an if branch reaches the switch case scope",
			code:     `switch (a) { case 1: if (b) function Target() {} case 2: Target(); }`,
			shadowed: true,
		},
		{
			name: "function in a nested block stays there",
			code: `function f() { { function Target() {} } Target(); }`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, test.code, core.ScriptKindTS)

			callee := findNodeWithText(t, sourceFile, "Target()").Expression()
			if got := utils.IsShadowed(callee, "Target"); got != test.shadowed {
				t.Errorf("IsShadowed() = %v, want %v", got, test.shadowed)
			}
			if got := utils.IsShadowedFromParameterInitializer(callee, "Target"); got != test.fromParameterInit {
				t.Errorf("IsShadowedFromParameterInitializer() = %v, want %v", got, test.fromParameterInit)
			}
			if got := utils.HasEnclosingParameter(callee, "Target"); got != test.enclosingParameter {
				t.Errorf("HasEnclosingParameter() = %v, want %v", got, test.enclosingParameter)
			}
			if got := utils.HasEnclosingTypeParameter(callee, "Target"); got != test.enclosingTypeParameter {
				t.Errorf("HasEnclosingTypeParameter() = %v, want %v", got, test.enclosingTypeParameter)
			}
		})
	}
}

func TestScopeManagerShadowPackageHelpersDoNotAllocateCaches(t *testing.T) {
	code := `class C<Target> { m<Target>(@dec(Target()) x: number, Target: any) { var Target; } }`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)
	callee := findNodeWithText(t, sourceFile, "Target()").Expression()

	allocs := testing.AllocsPerRun(100, func() {
		if !utils.HasEnclosingTypeParameter(callee, "Target") {
			panic("type parameter should be visible")
		}
		if !utils.HasEnclosingParameter(callee, "Target") {
			panic("parameter should be visible")
		}
		if !utils.IsShadowedFromParameterInitializer(callee, "Target") {
			panic("body declaration should be visible")
		}
	})
	if allocs != 0 {
		t.Fatalf("package-level shadow helpers allocated %.2f objects per run, want 0", allocs)
	}
}

func hasHoistedVarDeclarationOracle(node *ast.Node, name string) bool {
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindVariableStatement:
		varStmt := node.AsVariableStatement()
		if varStmt != nil && varStmt.DeclarationList != nil && utils.IsVarKeyword(varStmt.DeclarationList) {
			if utils.HasVarDeclListWithName(varStmt.DeclarationList, name) {
				return true
			}
		}
		return false

	case ast.KindForStatement:
		forStmt := node.AsForStatement()
		if forStmt != nil && forStmt.Initializer != nil &&
			forStmt.Initializer.Kind == ast.KindVariableDeclarationList &&
			utils.IsVarKeyword(forStmt.Initializer) &&
			utils.HasVarDeclListWithName(forStmt.Initializer, name) {
			return true
		}

	case ast.KindForInStatement, ast.KindForOfStatement:
		stmt := node.AsForInOrOfStatement()
		if stmt != nil && stmt.Initializer != nil &&
			stmt.Initializer.Kind == ast.KindVariableDeclarationList &&
			utils.IsVarKeyword(stmt.Initializer) &&
			utils.HasVarDeclListWithName(stmt.Initializer, name) {
			return true
		}

	case ast.KindModuleDeclaration:
		return false
	default:
		if ast.IsFunctionLikeOrClassStaticBlockDeclaration(node) {
			return false
		}
	}

	found := false
	node.ForEachChild(func(child *ast.Node) bool {
		if hasHoistedVarDeclarationOracle(child, name) {
			found = true
			return true
		}
		return false
	})
	return found
}

func TestHasHoistedVarDeclarationMatchesFullTreeOracle(t *testing.T) {
	corpus := []struct {
		name string
		code string
	}{
		{
			name: "statement-containers-and-boundaries",
			code: `
import defImport, { namedImport as aliasedImport } from "pkg";
export var exportedVar = (() => { var insideInitArrow = 1; return insideInitArrow; })();
declare var ambientVar: Record<string, { nested: number }>;
let topLet = 1;
const topConst = 2;
using topUsing = getDisposable();

if ((() => { var inIfCond = 1; return Boolean(inIfCond); })())
	var inUnbracedThen = 1;
else {
	var { a: [inDestructuredElse, { deep = (() => { var inDefaultArrow = 1; })() }] } = source;
}

do var inDoBody = 1; while ((() => { var inDoCond = 1; return false; })());
while ((() => { var inWhileCond = 1; return false; })()) { var inWhileBody = 1; }
with (({ get x() { var inWithExprGetter = 1; return inWithExprGetter; } })) var inWithBody = 1;
outerLabel: innerLabel: var inLabeled = 1;

for (var inForInit = 0; (() => { var inForCond = 1; return inForCond < 2; })(); (() => { var inForInc = 1; })())
	var inForBody = 1;
for (let blockFor = 0; blockFor < 1; blockFor++) var inLetForBody = 1;
for (var inForIn in ({ k: (() => { var inForInExpr = 1; })() })) var inForInBody = 1;
for (var [inForOf] of [(() => { var inForOfExpr = 1; })()]) { var inForOfBody = 1; }

switch ((() => { var inSwitchExpr = 1; return inSwitchExpr; })()) {
	case (() => { var inCaseExpr = 1; return inCaseExpr; })():
		var inCaseClause = 1;
		break;
	default:
		{ var inDefaultBlock = 1; }
}

try {
	var inTryBlock = 1;
} catch ({ message: catchParam }) {
	var inCatchBlock = 1;
} finally {
	var inFinallyBlock = 1;
}

function fnBoundary() { var insideFn = 1; }
const arrowBoundary = () => { var insideArrow = 1; };
class ClassBoundary {
	prop = (() => { var insidePropInit = 1; })();
	static { var insideStaticBlock = 1; }
	method() { var insideMethod = 1; }
	get val() { var insideGetter = 1; return 0; }
	set val(v: number) { var insideSetter = v; }
}
namespace NsBoundary {
	var insideNamespace = 1;
	if (true) { var hoistedInNamespace = 1; }
}
declare global {
	var insideDeclareGlobal: string;
}
interface Iface { prop: string; }
type Alias<T> = T extends string ? { value: T } : never;
enum EnumDecl { A = 1 }
const jsxView = <section data-x={(() => { var insideJsxAttr = 1; return insideJsxAttr; })()}><span>{(() => { var insideJsxChild = 1; })()}</span></section>;
`,
		},
		{
			name: "incomplete-recovery-constructs",
			code: `
try { var inIncompleteTry = 1; }
switch (x) { case 1: var inUnclosedSwitch = 1;
if (cond) for (var inNestedRecovery of items) var inNestedRecoveryBody = 1;
`,
		},
	}

	names := []string{
		"defImport", "aliasedImport", "exportedVar", "insideInitArrow", "ambientVar",
		"topLet", "topConst", "topUsing",
		"inIfCond", "inUnbracedThen", "inDestructuredElse", "inDefaultArrow",
		"inDoBody", "inDoCond", "inWhileCond", "inWhileBody",
		"inWithExprGetter", "inWithBody", "inLabeled",
		"inForInit", "inForCond", "inForInc", "inForBody", "blockFor", "inLetForBody",
		"inForIn", "inForInExpr", "inForInBody", "inForOf", "inForOfExpr", "inForOfBody",
		"inSwitchExpr", "inCaseExpr", "inCaseClause", "inDefaultBlock",
		"inTryBlock", "catchParam", "inCatchBlock", "inFinallyBlock",
		"insideFn", "insideArrow", "insidePropInit", "insideStaticBlock",
		"insideMethod", "insideGetter", "insideSetter",
		"insideNamespace", "hoistedInNamespace", "insideDeclareGlobal",
		"insideJsxAttr", "insideJsxChild",
		"inIncompleteTry", "inUnclosedSwitch", "inNestedRecovery", "inNestedRecoveryBody",
		"missingName",
	}

	if utils.HasHoistedVarDeclaration(nil, "exportedVar") != hasHoistedVarDeclarationOracle(nil, "exportedVar") {
		t.Fatal("nil node mismatch")
	}

	for _, entry := range corpus {
		t.Run(entry.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.tsx",
				PathKey:  "/test.tsx",
			}, entry.code, core.ScriptKindTSX)

			var nodes []*ast.Node
			var collect func(*ast.Node) bool
			collect = func(node *ast.Node) bool {
				nodes = append(nodes, node)
				node.ForEachChild(collect)
				return false
			}
			collect(sourceFile.AsNode())

			for _, node := range nodes {
				for _, name := range names {
					got := utils.HasHoistedVarDeclaration(node, name)
					want := hasHoistedVarDeclarationOracle(node, name)
					if got != want {
						t.Fatalf("HasHoistedVarDeclaration(kind=%v pos=%d, %q) = %v, oracle = %v",
							node.Kind, node.Pos(), name, got, want)
					}
				}
			}
		})
	}
}

func BenchmarkHasHoistedVarDeclarationExpressionHeavy(b *testing.B) {
	code := "function work() {\n" +
		strings.Repeat(
			"  transform({ a: [1, 2, 3], b: call(x + y * z, `tpl ${k}`) } as Record<string, Array<{ id: string; count: number }>>);\n",
			200,
		) +
		"  if (ready) { try { for (const k of keys) { consume(k); } } catch (e) { report(e); } }\n" +
		"}\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/bench.ts",
		PathKey:  "/bench.ts",
	}, code, core.ScriptKindTS)
	fnBody := sourceFile.Statements.Nodes[0].Body()

	b.Run("pruned", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if utils.HasHoistedVarDeclaration(fnBody, "Promise") {
				b.Fatal("unexpected var declaration")
			}
		}
	})

	b.Run("full-tree-oracle", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if hasHoistedVarDeclarationOracle(fnBody, "Promise") {
				b.Fatal("unexpected var declaration")
			}
		}
	})
}

func findNodeWithText(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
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
	visit(&sourceFile.Node)
	if found == nil {
		t.Fatalf("missing node with text %q", text)
	}
	return found
}

func TestIsNameShadowedBetweenAndIsShadowedSignaturePositions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		code           string
		refName        string
		wantBetween    bool
		wantIsShadowed bool
	}{
		{
			name:           "return type annotation is not shadowed by body var",
			code:           `function outer() { function g(): typeof target { var target = 2; return target; } }`,
			refName:        "target",
			wantBetween:    false,
			wantIsShadowed: false,
		},
		{
			name:           "return type annotation is shadowed by own parameter",
			code:           `function outer() { function g(target: number): typeof target { return target; } }`,
			refName:        "target",
			wantBetween:    true,
			wantIsShadowed: true,
		},
		{
			name:           "type parameter constraint is not shadowed by body var",
			code:           `function outer() { function g<T extends typeof target>(): T { var target = 2; return null as any; } }`,
			refName:        "target",
			wantBetween:    false,
			wantIsShadowed: false,
		},
		{
			name:           "type parameter constraint is not shadowed by own parameter",
			code:           `function outer() { function g<T extends typeof target>(target: number): T { return null as any; } }`,
			refName:        "target",
			wantBetween:    false,
			wantIsShadowed: false,
		},
		{
			name:           "type parameter default is not shadowed by parameter or body var",
			code:           `function outer() { function g<T = typeof target>(target: number): T { var target = 2; return null as any; } }`,
			refName:        "target",
			wantBetween:    false,
			wantIsShadowed: false,
		},
		{
			name:           "computed method name is not shadowed by method parameter or body var",
			code:           `function outer() { const o = { [target](target: number) { var target = 2; } }; }`,
			refName:        "target",
			wantBetween:    false,
			wantIsShadowed: false,
		},
		{
			name:           "body reference is still shadowed by body var",
			code:           `function outer() { function g() { var target = 2; return target; } }`,
			refName:        "target",
			wantBetween:    true,
			wantIsShadowed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/sig.ts",
				PathKey:  "/sig.ts",
			}, tt.code, core.ScriptKindTS)
			outerFn := sf.Statements.Nodes[0]

			// Find the FIRST non-declaration reference to target (which sits in the
			// return type, type parameter, computed key, or return statement).
			var ref *ast.Node
			utils.VisitDescendants(outerFn.Body(), func(n *ast.Node) bool {
				if ref != nil {
					return false
				}
				if n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == tt.refName && !utils.IsNonReferenceIdentifier(n) {
					ref = n
					return false
				}
				return true
			})
			if ref == nil {
				t.Fatalf("reference %q not found in %s", tt.refName, tt.code)
			}
			if got := utils.IsNameShadowedBetween(ref, outerFn.Body(), tt.refName); got != tt.wantBetween {
				t.Errorf("IsNameShadowedBetween() = %v, want %v", got, tt.wantBetween)
			}
			if got := utils.IsShadowed(ref, tt.refName); got != tt.wantIsShadowed {
				t.Errorf("IsShadowed() = %v, want %v", got, tt.wantIsShadowed)
			}
		})
	}
}

func TestIsShadowedBoundMatchesUnboundAcrossAllDeclarationForms(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		code       string
		names      []string
	}{
		{
			name:       "var hoisting across blocks, switch, try/catch/finally, loops, with, labeled",
			fileName:   "/hoist.js",
			scriptKind: core.ScriptKindJS,
			code: `
function outer() {
  use(vBlock, vSwitch, vTry, vCatch, vFinally, vFor, vForIn, vForOf, vWith, vLbl, missing);
  if (cond) { var vBlock = 1; }
  switch (x) { case 1: var vSwitch = 1; break; default: use(vSwitch); }
  try { var vTry = 1; } catch (e) { var vCatch = 1; use(e, vCatch); } finally { var vFinally = 1; }
  for (var vFor = 0; vFor < 1; vFor++) { use(vFor); }
  for (var vForIn in obj) { use(vForIn); }
  for (var vForOf of arr) { use(vForOf); }
  with (obj) { var vWith = 1; use(vWith); }
  lbl: var vLbl = 1;
}
use(vBlock, topVar);
{ var topVar = 1; }
`,
			names: []string{"vBlock", "vSwitch", "vTry", "vCatch", "vFinally", "vFor", "vForIn", "vForOf", "vWith", "vLbl", "e", "topVar", "missing"},
		},
		{
			name:       "function hoisting in sloppy and strict blocks",
			fileName:   "/fn_hoist.js",
			scriptKind: core.ScriptKindJS,
			code: `
if (cond) function topIfFn() {}
lbl: function topLblFn() {}
function f() {
  if (cond) function fnIf() {}
  else function fnElse() {}
  lbl2: function fnLbl() {}
  { function blockFn() {} use(blockFn); }
  switch (x) { case 1: if (cond) function caseFn() {} case 2: use(caseFn); }
  use(fnIf, fnElse, fnLbl, blockFn, topIfFn, topLblFn, missing);
}
use(topIfFn, topLblFn, fnIf);
`,
			names: []string{"topIfFn", "topLblFn", "fnIf", "fnElse", "fnLbl", "blockFn", "caseFn", "missing"},
		},
		{
			name:       "export default function and class, module vs script exports",
			fileName:   "/default_fn.ts",
			scriptKind: core.ScriptKindTS,
			code: `
export default function DefaultFn() { return DefaultFn(); }
export const { a: [destA, { b: destB = 1 }] } = source;
export var expVar = 1;
export import ExpImport = NS.Item;
import DefImp, { orig as NamedImp } from "pkg";
import * as NsImp from "pkg2";
import type { TypeImp } from "pkg3";
import LocalImpEq = NS.Item;
namespace NS {
  export const Item = 1;
  export import InnerExpImp = Other.X;
  const nsLocal = 2;
  var nsVar = 3;
  { use(nsLocal, nsVar, InnerExpImp, DefaultFn, missing); }
}
namespace Dotted.Seg {
  const segInner = 1;
  use(Dotted, Seg, segInner);
}
use(DefaultFn, destA, destB, expVar, ExpImport, DefImp, NamedImp, NsImp, TypeImp, LocalImpEq, NS, Dotted, Seg, missing);
`,
			names: []string{
				"DefaultFn", "destA", "destB", "expVar", "ExpImport", "DefImp",
				"NamedImp", "NsImp", "TypeImp", "LocalImpEq", "NS", "InnerExpImp",
				"nsLocal", "nsVar", "Dotted", "Seg", "segInner", "missing",
			},
		},
		{
			name:       "export default class",
			fileName:   "/default_class.ts",
			scriptKind: core.ScriptKindTS,
			code: `
export default class DefaultCls {
  static { var staticVar = 1; const staticConst = 2; use(staticVar, staticConst, DefaultCls); }
  method(p = DefaultCls) { return DefaultCls; }
}
use(DefaultCls, staticVar, staticConst);
`,
			names: []string{"DefaultCls", "staticVar", "staticConst", "p", "missing"},
		},
		{
			name:       "type, interface, enum, const enum, ambient declare, declare global",
			fileName:   "/ts_decls.ts",
			scriptKind: core.ScriptKindTS,
			code: `
export {};
type LocalType = number;
interface LocalIface { x: number; }
enum RegularEnum { A = RegularEnum.B, B = 1 }
const enum ConstEnum { X = 1 }
declare var ambVar: number;
declare function ambFn(): void;
declare class ambCls {}
declare namespace AmbNS { var inAmb: number; }
declare module "ambient-mod" {
  export const inMod: number;
  export default function modDefFn(): void;
  export import modImp = AmbNS;
}
declare global {
  var globalVar: string;
}
function check() {
  type FnType = string;
  interface FnIface {}
  {
    namespace BlockNS {}
    use(BlockNS, FnType, FnIface, LocalType, LocalIface, RegularEnum, ConstEnum, ambVar, ambFn, ambCls, AmbNS, global, globalVar, missing);
  }
  use(BlockNS, FnType, FnIface);
}
use(LocalType, LocalIface, RegularEnum, ConstEnum, ambVar, ambFn, ambCls, AmbNS, global, globalVar, missing);
`,
			names: []string{
				"LocalType", "LocalIface", "RegularEnum", "ConstEnum", "ambVar", "ambFn",
				"ambCls", "AmbNS", "inAmb", "inMod", "modDefFn", "modImp",
				"global", "globalVar", "FnType", "FnIface", "BlockNS", "missing",
			},
		},
		{
			name:       "ambient .d.ts script and module files",
			fileName:   "/types.d.ts",
			scriptKind: core.ScriptKindTS,
			code: `
declare var dtsVar: number;
declare function dtsFn(param: typeof dtsVar): void;
declare namespace DtsNS {
  function inside(): void;
  type T = typeof inside;
}
`,
			names: []string{"dtsVar", "dtsFn", "param", "DtsNS", "inside", "T", "missing"},
		},
		{
			name:       "named function/class expressions, decorators, catch destructuring, for let/const/using",
			fileName:   "/exprs.ts",
			scriptKind: core.ScriptKindTS,
			code: `
const f = function NamedFn(param = NamedFn) { return NamedFn; };
const c = @dec(NamedCls) class NamedCls { m() { return NamedCls; } };
const c2 = @dec(() => NamedCls2) class NamedCls2 { m() { return NamedCls2; } };
try { use(errProp, errRest); } catch ({ errProp, ...errRest }) { use(errProp, errRest); }
for (let loopLet = 0; loopLet < 1; loopLet++) { use(loopLet); }
for (const loopConst of arr) { use(loopConst); }
for (using loopUsing of arr) { use(loopUsing); }
use(NamedFn, NamedCls, NamedCls2, errProp, errRest, loopLet, loopConst, loopUsing);
`,
			names: []string{"NamedFn", "param", "NamedCls", "NamedCls2", "errProp", "errRest", "loopLet", "loopConst", "loopUsing", "missing"},
		},
		{
			name:       "CommonJS require inside block and top-level plus JSDoc typedef/import",
			fileName:   "/cjs.js",
			scriptKind: core.ScriptKindJS,
			code: `
/** @typedef {string} JsDocType */
/** @import { Foo as JsDocImp } from "./foo" */
const topReq = require("./a");
function run() {
  {
    const blockReq = require("./b");
    use(blockReq, topReq, JsDocType, JsDocImp, missing);
  }
  use(blockReq, topReq, JsDocType, JsDocImp, missing);
}
module.exports = { run };
`,
			names: []string{"topReq", "blockReq", "JsDocType", "JsDocImp", "module", "exports", "missing"},
		},
		{
			name:       "merged namespaces",
			fileName:   "/merged_ns.ts",
			scriptKind: core.ScriptKindTS,
			code: `
namespace M { export const onlyInFirst = 1; use(onlyInFirst, onlyInSecond); }
namespace M { const onlyInSecond = 2; use(onlyInFirst, onlyInSecond); }
`,
			names: []string{"M", "onlyInFirst", "onlyInSecond", "missing"},
		},
		{
			name:       "parse error fallback stays identical to unbound",
			fileName:   "/broken.ts",
			scriptKind: core.ScriptKindTS,
			code: `
function f() {
  const valid = 1;
  use(valid, missing);
  if (
}
`,
			names: []string{"valid", "missing", "f"},
		},
		{
			name:       "unbraced function inside non-lexical for/for-in/for-of loops hoists in bound AST",
			fileName:   "/for_hoist.js",
			scriptKind: core.ScriptKindJS,
			code: `
for (var k of [1]) if (k) function topForOf() { return 42; }
for (var m in obj) if (m) function topForIn() { return 42; }
for (var i = 0; i < 1; i++) if (i === 0) function topForVar() { return 42; }
for (; cond;) if (cond) function topForNoInit() { return 42; }
for (var a of [1]) for (var b of [2]) if (b) function nestedForOf() { return 42; }
if (cond) lbl: while (cond) do for (var c in obj) if (c) function deepControlFlow() {} while (false);
for (let lk of [1]) if (lk) function letForOfNoHoist() {}
for (const ck of [1]) if (ck) function constForOfNoHoist() {}
for (var bk of [1]) { if (bk) function bracedForOfNoHoist() {} }
for (var ok of [1]) for (let innerLet of [2]) if (innerLet) function innerLetNoHoist() {}

function insideFn() {
  for (var fk of [1]) if (fk) function parseInt() { return 42; }
  for (var fa of [1]) for (var fb of [2]) if (fb) function nestedFnParseInt() { return 42; }
  for (let flk of [1]) if (flk) function letFnNoHoist() {}
  switch (x) {
    case 1:
      for (var sk of [1]) if (sk) function caseForOfFn() {}
    case 2:
      use(caseForOfFn);
  }
  return parseInt("10", 2) + nestedFnParseInt() + letFnNoHoist();
}

use(
  topForOf, topForIn, topForVar, topForNoInit, nestedForOf, deepControlFlow,
  letForOfNoHoist, constForOfNoHoist, bracedForOfNoHoist, innerLetNoHoist,
  parseInt, missing
);
`,
			names: []string{
				"topForOf", "topForIn", "topForVar", "topForNoInit", "nestedForOf", "deepControlFlow",
				"letForOfNoHoist", "constForOfNoHoist", "bracedForOfNoHoist", "innerLetNoHoist",
				"parseInt", "nestedFnParseInt", "letFnNoHoist", "caseForOfFn", "missing",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unboundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePathFromAbsolute(tc.fileName),
				PathKey:  tspath.PathKey(tc.fileName),
			}, tc.code, tc.scriptKind)
			boundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePathFromAbsolute(tc.fileName),
				PathKey:  tspath.PathKey(tc.fileName),
			}, tc.code, tc.scriptKind)
			binder.BindSourceFile(boundSF)

			if unboundSF.IsBound() {
				t.Fatal("expected unboundSF.IsBound() == false")
			}
			if !boundSF.IsBound() {
				t.Fatal("expected boundSF.IsBound() == true")
			}

			var unboundIDs, boundIDs []*ast.Node
			collect := func(root *ast.Node, out *[]*ast.Node) {
				var visit func(*ast.Node) bool
				visit = func(n *ast.Node) bool {
					if n.Kind == ast.KindIdentifier {
						*out = append(*out, n)
					}
					n.ForEachChild(visit)
					return false
				}
				root.ForEachChild(visit)
			}
			collect(unboundSF.AsNode(), &unboundIDs)
			collect(boundSF.AsNode(), &boundIDs)
			if len(unboundIDs) != len(boundIDs) || len(boundIDs) == 0 {
				t.Fatalf("identifier count mismatch: unbound=%d bound=%d", len(unboundIDs), len(boundIDs))
			}

			for i := range boundIDs {
				for _, name := range tc.names {
					want := utils.IsShadowed(unboundIDs[i], name)
					got := utils.IsShadowed(boundIDs[i], name)
					if got != want {
						t.Fatalf("IsShadowed(%q at pos %d, %q): bound=%v, unbound=%v",
							boundIDs[i].Text(), boundIDs[i].Pos(), name, got, want)
					}
				}
			}
		})
	}
}

func TestIsShadowedForLoopHoistedFunctionExplicitAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code string
		want bool
	}{
		{
			name: "top-level for-of var with unbraced if function",
			code: `for (var k of [1]) if (k) function parseInt() { return 42; } parseInt("10", 2);`,
			want: true,
		},
		{
			name: "function body for-of var with unbraced if function",
			code: `function run() { for (var k of [1]) if (k) function parseInt() { return 42; } return parseInt("10", 2); }`,
			want: true,
		},
		{
			name: "nested unbraced for-of var loops with unbraced if function",
			code: `function run() { for (var a of [1]) for (var b of [2]) if (b) function parseInt() { return 42; } return parseInt("10", 2); }`,
			want: true,
		},
		{
			name: "for-in var with unbraced if function",
			code: `for (var k in obj) if (k) function parseInt() { return 42; } parseInt("10", 2);`,
			want: true,
		},
		{
			name: "classic for var with unbraced if function",
			code: `for (var i = 0; i < 1; i++) if (i === 0) function parseInt() { return 42; } parseInt("10", 2);`,
			want: true,
		},
		{
			name: "classic for without initializer and unbraced if function",
			code: `for (; cond;) if (cond) function parseInt() { return 42; } parseInt("10", 2);`,
			want: true,
		},
		{
			name: "for-of let does NOT hoist function out of loop",
			code: `function run() { for (let k of [1]) if (k) function parseInt() { return 42; } return parseInt("10", 2); }`,
			want: false,
		},
		{
			name: "for-of var with braced body does NOT hoist function out of block",
			code: `function run() { for (var k of [1]) { if (k) function parseInt() { return 42; } } return parseInt("10", 2); }`,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/for_hoist_case.js",
				PathKey:  "/for_hoist_case.js",
			}, tt.code, core.ScriptKindJS)
			binder.BindSourceFile(sf)

			call := findNodeWithText(t, sf, `parseInt("10", 2)`)
			callee := call.AsCallExpression().Expression
			if got := utils.IsShadowed(callee, "parseInt"); got != tt.want {
				t.Fatalf("IsShadowed(bound) = %v, want %v", got, tt.want)
			}
			cache := utils.NewShadowCache(sf)
			if got := cache.IsShadowed(callee, "parseInt"); got != tt.want {
				t.Fatalf("ShadowCache.IsShadowed(bound) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsShadowedCachedForLoopIndexAmortizedOnLargeFile(t *testing.T) {
	// Build a 1,000-statement bound file with both `for` and `function` present
	// (so the text pre-check runs the one-time AST index build), plus both
	// hoisted and non-hoisted unbraced loop functions and repeated calls.
	var sb strings.Builder
	sb.WriteString("function helper(x) { return x; }\n")
	for i := range 1000 {
		sb.WriteString("var v")
		sb.WriteString(strings.Repeat("0", 1))
		sb.WriteByte(byte('a' + i%26))
		sb.WriteString(" = parseInt(\"10\", 10);\n")
	}
	sb.WriteString("function hoistedScope() {\n")
	sb.WriteString("  for (var k of [1]) if (k) function parseInt() { return 42; }\n")
	sb.WriteString("  return parseInt(\"10\", 2);\n")
	sb.WriteString("}\n")
	sb.WriteString("function letControlScope() {\n")
	sb.WriteString("  for (let k of [1]) if (k) function parseInt() { return 42; }\n")
	sb.WriteString("  return parseInt(\"10\", 2);\n")
	sb.WriteString("}\n")

	code := sb.String()
	boundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large_amortized.js",
		PathKey:  "/large_amortized.js",
	}, code, core.ScriptKindJS)
	binder.BindSourceFile(boundSF)

	unboundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large_amortized.js",
		PathKey:  "/large_amortized.js",
	}, code, core.ScriptKindJS)

	collectParseIntCallees := func(sf *ast.SourceFile) []*ast.Node {
		var out []*ast.Node
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if n.Kind == ast.KindCallExpression {
				expr := n.AsCallExpression().Expression
				if expr != nil && expr.Kind == ast.KindIdentifier && expr.AsIdentifier().Text == "parseInt" {
					out = append(out, expr)
				}
			}
			n.ForEachChild(visit)
			return false
		}
		sf.ForEachChild(visit)
		return out
	}

	boundCallees := collectParseIntCallees(boundSF)
	unboundCallees := collectParseIntCallees(unboundSF)
	if len(boundCallees) != 1002 || len(unboundCallees) != 1002 {
		t.Fatalf("callee counts = (%d, %d), want (1002, 1002)", len(boundCallees), len(unboundCallees))
	}

	// Verify exact parity across all 1,002 calls (1,000 top-level + hoistedScope + letControlScope).
	for i := range boundCallees {
		want := i == 1000 // only hoistedScope shadows parseInt
		if got := utils.IsShadowed(unboundCallees[i], "parseInt"); got != want {
			t.Fatalf("unbound call %d: IsShadowed = %v, want %v", i, got, want)
		}
		if got := utils.IsShadowed(boundCallees[i], "parseInt"); got != want {
			t.Fatalf("bound call %d: IsShadowed = %v, want %v", i, got, want)
		}
	}

	// Repeated lookups on the cached bound file must allocate 0 objects.
	topCallee := boundCallees[500]
	hoistedCallee := boundCallees[1000]
	letCallee := boundCallees[1001]
	if allocs := testing.AllocsPerRun(200, func() {
		if utils.IsShadowed(topCallee, "parseInt") {
			panic("top-level parseInt must not be shadowed")
		}
		if !utils.IsShadowed(hoistedCallee, "parseInt") {
			panic("hoistedScope parseInt must be shadowed")
		}
		if utils.IsShadowed(letCallee, "parseInt") {
			panic("letControlScope parseInt must not be shadowed")
		}
	}); allocs != 0 {
		t.Fatalf("repeated IsShadowed on bound 1,000-statement file allocated %.1f objects/op, want 0", allocs)
	}
}

func TestIsShadowedGlobalScopeAugmentationAndFileBindingProbe(t *testing.T) {
	t.Parallel()

	findIdent := func(t *testing.T, sf *ast.SourceFile, targetLine int, text string) *ast.Node {
		t.Helper()
		var found *ast.Node
		var walk ast.Visitor
		walk = func(n *ast.Node) bool {
			if n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == text {
				line := strings.Count(sf.Text()[:n.End()], "\n") + 1
				if line == targetLine {
					found = n
					return true
				}
			}
			return n.ForEachChild(walk)
		}
		walk(sf.AsNode())
		if found == nil {
			t.Fatalf("identifier %q on line %d not found", text, targetLine)
		}
		return found
	}

	// `declare global { ... }` is a global-scope augmentation, not a local `global` binding.
	augSource := "export {};\ndeclare global { interface Window { x: string } }\nglobal.foo;\n"
	for _, bind := range []bool{false, true} {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/aug.ts", PathKey: "/aug.ts"}, augSource, core.ScriptKindTS)
		if bind {
			binder.BindSourceFile(sf)
		}
		ident := findIdent(t, sf, 3, "global")
		if utils.IsShadowed(ident, "global") {
			t.Fatalf("bind=%v: declare global must not shadow global", bind)
		}
	}

	// Ordinary `namespace global` and `const global` still shadow `global`.
	for _, code := range []string{
		"namespace global { export const foo = 1; }\nglobal.foo;\n",
		"export {};\nconst global = { foo: 1 };\nglobal.foo;\n",
	} {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/shadow.ts", PathKey: "/shadow.ts"}, code, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		line := strings.Count(code, "\n")
		ident := findIdent(t, sf, line, "global")
		if !utils.IsShadowed(ident, "global") {
			t.Fatalf("expected %q to shadow global", code)
		}
	}

	// SourceFileMayHaveShadowingBinding: false when truly absent, true for all
	// binding forms (locals, export import, named FunctionExpression, named
	// ClassExpression, parse diagnostics, and unbound files).
	for _, tc := range []struct {
		name string
		code string
		bind bool
		want bool
	}{
		{name: "plain_unshadowed", code: "const x = window.foo + window.foo;", bind: true, want: false},
		{name: "unrelated_class_unshadowed", code: "class Other { m() { return window.foo; } }", bind: true, want: false},
		{name: "unbound_conservative", code: "const x = window.foo;", bind: false, want: true},
		{name: "parse_error_conservative", code: "function f(window: any) { window.foo(); if ( }", bind: true, want: true},
		{name: "export_import", code: "namespace NS { export const X = 1; } export import window = NS.X;", bind: true, want: true},
		{name: "named_func_expr", code: "const f = function window() { return window.foo; };", bind: true, want: true},
		{name: "named_class_expr", code: "const C = class window { m() { return window.foo; } };", bind: true, want: true},
	} {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/probe.ts", PathKey: "/probe.ts"}, tc.code, core.ScriptKindTS)
		if tc.bind {
			binder.BindSourceFile(sf)
		}
		if got := utils.SourceFileMayHaveShadowingBinding(sf, "window"); got != tc.want {
			t.Fatalf("%s: SourceFileMayHaveShadowingBinding = %v, want %v", tc.name, got, tc.want)
		}
	}
}
