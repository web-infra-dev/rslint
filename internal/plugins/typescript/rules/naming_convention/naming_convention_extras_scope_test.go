package naming_convention

import (
	"fmt"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestNamingConventionGlobalScopeAndConst(t *testing.T) {
	constGlobalOpts := []any{
		map[string]any{
			"selector":  "variable",
			"modifiers": []any{"const", "global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
		},
	}

	varAndFnGlobalOpts := []any{
		map[string]any{
			"selector":  "variable",
			"modifiers": []any{"global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
		},
		map[string]any{
			"selector":  "function",
			"modifiers": []any{"global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector": "function",
			"format":   []any{"camelCase"},
		},
	}

	defaultGlobalOpts := []any{
		map[string]any{
			"selector":  "default",
			"modifiers": []any{"global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector": "default",
			"format":   []any{"camelCase"},
		},
	}

	usingConstGlobalOpts := []any{
		map[string]any{
			"selector":  "variable",
			"modifiers": []any{"const", "global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector":  "variable",
			"modifiers": []any{"global"},
			"format":    []any{"PascalCase"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NamingConventionRule, []rule_tester.ValidTestCase{
		// Issue #2785: top-level for...of / for...in / for const/let/using/await using
		// loop variables belong to the loop's ForScope, not global scope.
		{
			Code:    "export const NAMES = ['a', 'b'];\nfor (const name of NAMES) {\n  console.log(name);\n}",
			Options: constGlobalOpts,
		},
		{
			Code: `
export const ITEMS = [{ itemKey: 'a', rawVal: 1 }];
for (const { itemKey, rawVal: renamedVal } of ITEMS) {}
for (const [firstItem] of [['x']]) {}
for (let loopItem of ITEMS) {}
for (const objKey in ITEMS) {}
for (let objKey2 in ITEMS) {}
for (const idx = 0; idx < 1;) {}
for (let idx2 = 0; idx2 < 1; idx2++) {}
for (const item of ITEMS) var bodyVar = item;
for (let i = 0; i < 1; i++) var bodyVar2 = i;
for (const item of ITEMS) function loopFn() {}
`,
			Options: varAndFnGlobalOpts,
		},
		{
			// Top-level for await...of with block-scoped declarations
			Code: `
declare const STREAM: AsyncIterable<number>;
for await (const chunk of STREAM) {}
for await (let chunk2 of STREAM) {}
for await (using res of STREAM as any) {}
for await (await using res2 of STREAM as any) {}
`,
			Options: varAndFnGlobalOpts,
		},
		{
			// Block, switch, try/catch/finally, class static block, and namespaces
			// all create non-global scopes (even for `var` / `declare global`).
			Code: `
{
  const blockConst = 1;
  var blockVar = 2;
  function blockFn() {}
}
if (true) {
  var ifBlockVar = 1;
  function ifBlockFn() {}
}
switch (1) {
  case 1:
    var switchVar = 1;
    function switchFn() {}
    break;
  default:
    var defaultVar = 2;
}
try {
  var tryVar = 1;
} catch (err) {
  var catchVar = 2;
} finally {
  var finallyVar = 3;
}
class Box {
  prop = (function innerExpr() { var innerVar = 1; return innerVar; })();
  static {
    var staticVar = 1;
    const staticConst = 2;
    function staticFn() {}
  }
}
namespace Ns {
  const nsConst = 1;
  var nsVar = 2;
  function nsFn() {}
}
namespace Outer.Inner {
  const nestedConst = 1;
  function nestedFn() {}
}
declare module 'virtual-mod' {
  export const modConst: number;
  export function modFn(): void;
}
declare global {
  var globalAugVar: number;
  const globalAugConst: number;
  function globalAugFn(): void;
}
`,
			Options: varAndFnGlobalOpts,
		},
		{
			// Named function expressions always nest FunctionExpressionNameScope,
			// so they never receive the `global` modifier even at top level.
			Code: `
const HOLDER = function namedExpr() {};
(function topLevelExpr() {});
export default (function exportedExpr() {});
`,
			Options: varAndFnGlobalOpts,
		},
		{
			// `global` modifier only applies to `variable` and `function` — not
			// class, interface, typeAlias, enum, or import.
			Code: `
const GLOBAL_VAR = 1;
function GLOBAL_FN() {}
class localStyleClass {}
interface localStyleInterface {}
type localStyleType = number;
enum localStyleEnum { memberName }
import defaultImport from 'mod';
import * as nsImport from 'mod2';
`,
			Options: defaultGlobalOpts,
		},
		{
			// `using` and `await using` are NOT `const`, though at top level they
			// ARE `global`; in a for-of header they are neither `const` nor `global`.
			Code: `
declare function acquire(): Disposable & AsyncDisposable;
const CONST_GLOBAL = 1;
using UsingGlobal = acquire();
await using AwaitUsingGlobal = acquire();
for (using loopUsing of [acquire()]) {}
for (await using loopAwaitUsing of [acquire()]) {}
`,
			Options: usingConstGlobalOpts,
		},
		{
			// Top-level `var` in loops and scope-less control flow statements IS global.
			Code: `
for (var LOOP_VAR of [1]) {}
for (var LOOP_KEY in { a: 1 }) {}
for (var LOOP_IDX = 0; LOOP_IDX < 1; LOOP_IDX++) {}
for (var LOOP_A = 0; LOOP_A < 1; LOOP_A++) var BODY_A = 1;
for (;;) var BODY_B = 1;
if (true) var IF_VAR = 1;
if (true) {} else var ELSE_VAR = 1;
while (false) var WHILE_VAR = 1;
do var DO_VAR = 1; while (false);
lbl: var LABEL_VAR = 1;
if (true) function IF_FN() {}
for (var LOOP_B of [1]) function LOOP_FN() {}
`,
			Options: varAndFnGlobalOpts,
		},
	}, []rule_tester.InvalidTestCase{
		// Top-level `var` in for/for-in/for-of/for-await-of loops IS global.
		{
			Code: `
for (var badOf of [1]) {}
for (var badIn in { a: 1 }) {}
for (var badFor = 0; badFor < 1; badFor++) {}
for await (var badAwaitOf of [] as AsyncIterable<number>) {}
for (var { badProp, raw: badAlias } of [{ badProp: 1, raw: 2 }]) {}
`,
			Options: varAndFnGlobalOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 2, Column: 10},
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 10},
				{MessageId: "doesNotMatchFormat", Line: 4, Column: 10},
				{MessageId: "doesNotMatchFormat", Line: 5, Column: 16},
				{MessageId: "doesNotMatchFormat", Line: 6, Column: 12},
				{MessageId: "doesNotMatchFormat", Line: 6, Column: 26},
			},
		},
		// Scope-less control flow at top level still leaves var/function global.
		{
			Code: `
if (true) var badIf = 1;
if (true) {} else var badElse = 1;
while (false) var badWhile = 1;
do var badDo = 1; while (false);
lbl: var badLabel = 1;
for (var OK_VAR of [1]) var badBodyVar = 1;
for (;;) var badEmptyFor = 1;
if (true) function badIfFn() {}
for (var OK_VAR2 of [1]) function badLoopFn() {}
`,
			Options: varAndFnGlobalOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 2, Column: 15},
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 23},
				{MessageId: "doesNotMatchFormat", Line: 4, Column: 19},
				{MessageId: "doesNotMatchFormat", Line: 5, Column: 8},
				{MessageId: "doesNotMatchFormat", Line: 6, Column: 10},
				{MessageId: "doesNotMatchFormat", Line: 7, Column: 29},
				{MessageId: "doesNotMatchFormat", Line: 8, Column: 14},
				{MessageId: "doesNotMatchFormat", Line: 9, Column: 20},
				{MessageId: "doesNotMatchFormat", Line: 10, Column: 35},
			},
		},
		// Top-level export default function declaration IS global (unlike parenthesized expr).
		{
			Code:    "export default function badExportedFn() {}",
			Options: varAndFnGlobalOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 25},
			},
		},
		// `using` / `await using` at top level match `global` (PascalCase), NOT `const`+`global` (UPPER_CASE).
		{
			Code: `
declare function acquire(): Disposable & AsyncDisposable;
using badUsing = acquire();
await using badAwaitUsing = acquire();
const badConst = 1;
`,
			Options: usingConstGlobalOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 7},
				{MessageId: "doesNotMatchFormat", Line: 4, Column: 13},
				{MessageId: "doesNotMatchFormat", Line: 5, Column: 7},
			},
		},
		// Non-global loop variables must still be validated by fallback non-global selectors.
		{
			Code: `
export const NAMES = ['a', 'b'];
for (const BAD_LOOP_VAR of NAMES) {}
`,
			Options: constGlobalOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 12},
			},
		},
		// Upstream `TSEnumDeclaration` never attaches the `const` modifier to `const enum`,
		// and `TSTypeParameter` never attaches `const` to `<const T>`.
		{
			Code: `
const enum myEnum { a }
const enum MY_ENUM { b }
function fn<const myParam>() {}
function fn2<const MY_PARAM>() {}
`,
			Options: []any{
				map[string]any{
					"selector":  "default",
					"modifiers": []any{"const"},
					"format":    []any{"UPPER_CASE"},
				},
				map[string]any{
					"selector": "default",
					"format":   []any{"camelCase"},
				},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 12},
				{MessageId: "doesNotMatchFormat", Line: 5, Column: 20},
			},
		},
	})
}

// TestIsGlobalScopeMatchesScopeManager cross-checks our zero-alloc syntactic
// isGlobalScope against internal/utils/scope's Acquire model on every
// declaration in a comprehensive fixture.
func TestIsGlobalScopeMatchesScopeManager(t *testing.T) {
	source := `
export const topConst = 1;
export const { destructuredTop, orig: renamedTop } = { destructuredTop: 1, orig: 2 };
let topLet = 2;
var topVar = 3;
using topUsing = null as any;
await using topAwaitUsing = null as any;
function topFn() {
  const fnConst = 1;
  var fnVar = 2;
  function innerFn() {}
}
export function exportedFn() {}
export default function defaultFn() {}
declare function declaredFn(): void;
const fnExprHolder = function namedFnExpr() { var inExpr = 1; };
(function parenFnExpr() {});
for (const cOf of []) { var inForOfBlock = 1; }
for (const { loopItem } of [{ loopItem: 1 }]) {}
for (let lOf of []) var inForOfStmt = 1;
for (var vOf of []) var inVarForOfStmt = 1;
for (const cIn in {}) {}
for (var vIn in {}) {}
for (const cFor = 0; cFor < 1;) var inConstFor = 1;
for (let lFor = 0; lFor < 1; lFor++) {}
for (var vFor = 0; vFor < 1; vFor++) var inVarFor = 1;
for (;;) var inBareFor = 1;
for (using uOf of []) {}
for (await using auOf of []) {}
if (true) var ifVar = 1;
if (true) { var ifBlockVar = 1; }
if (true) {} else var elseVar = 1;
while (false) var whileVar = 1;
do var doVar = 1; while (false);
lbl: var labelVar = 1;
if (true) function ifFn() {}
for (const x of []) function forConstFn() {}
for (var y of []) function forVarFn() {}
{ const blkConst = 1; var blkVar = 2; function blkFn() {} }
switch (1) { case 1: const swConst = 1; var swVar = 2; function swFn() {} }
try { var tryVar = 1; } catch (e) { var catchVar = 2; } finally { var finVar = 3; }
with ({}) var withVar = 1;
with ({}) function withFn() {}
namespace Ns { const nsConst = 1; var nsVar = 2; function nsFn() {} }
namespace A.B { const abConst = 1; function abFn() {} }
declare module 'm' { const mConst: number; function mFn(): void; }
declare global { var dgVar: number; function dgFn(): void; }
class TopClass {
  field = (function fieldFn() { var fv = 1; })();
  static { var stVar = 1; const stConst = 2; function stFn() {} }
}
interface TopIface {}
type TopType = number;
enum TopEnum { A }
`
	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "scope_parity.ts"): source,
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "scope_parity.ts")))
	if sf == nil {
		t.Fatal("missing source file")
	}

	ctx := rule.RuleContext{SourceFile: sf}
	mgr := scopeanalysis.Declarations(ctx)

	nodeLabel := func(n *ast.Node) string {
		if name := n.Name(); name != nil && name.Kind == ast.KindIdentifier {
			return name.AsIdentifier().Text
		}
		return fmt.Sprintf("pos=%d", n.Pos())
	}

	checked := 0
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		switch n.Kind {
		case ast.KindVariableDeclaration:
			// CatchClause parameters are not matched by VariableDeclarator.
			if n.Parent != nil && n.Parent.Kind == ast.KindVariableDeclarationList {
				got := isGlobalScope(n, selectorVariable)
				want := mgr.Acquire(n).Kind == scope.KindGlobal
				if got != want {
					t.Errorf("variable %s: isGlobalScope=%v, scope.Acquire=%v", nodeLabel(n), got, want)
				}
				checked++
			}
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
			if n.Name() != nil {
				got := isGlobalScope(n, selectorFunction)
				s := mgr.Acquire(n)
				want := s != nil && s.Parent != nil && s.Parent.Kind == scope.KindGlobal
				if got != want {
					t.Errorf("function %s (%v): isGlobalScope=%v, scope.Acquire.Parent=%v", nodeLabel(n), n.Kind, got, want)
				}
				checked++
			}
		case ast.KindClassDeclaration:
			if isGlobalScope(n, selectorClass) {
				t.Errorf("class %s must never be global", nodeLabel(n))
			}
			checked++
		case ast.KindInterfaceDeclaration:
			if isGlobalScope(n, selectorInterface) {
				t.Errorf("interface %s must never be global", nodeLabel(n))
			}
			checked++
		case ast.KindTypeAliasDeclaration:
			if isGlobalScope(n, selectorTypeAlias) {
				t.Errorf("typeAlias %s must never be global", nodeLabel(n))
			}
			checked++
		case ast.KindEnumDeclaration:
			if isGlobalScope(n, selectorEnum) {
				t.Errorf("enum %s must never be global", nodeLabel(n))
			}
			checked++
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sf.AsNode())
	if checked < 50 {
		t.Fatalf("expected to cross-check at least 50 declarations, checked %d", checked)
	}
}

func TestNamingConventionMalformedLoopRecovery(t *testing.T) {
	opts := []any{
		map[string]any{
			"selector":  "variable",
			"modifiers": []any{"const", "global"},
			"format":    []any{"UPPER_CASE"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
		},
	}

	rootDir := fixtures.GetRootDir()
	malformedPath := tspath.ResolvePath(rootDir.Dir, "malformed.ts")
	malformedSF := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePathFromAbsolute(malformedPath),
			PathKey:  tspath.PathKey(malformedPath),
		},
		"for (const ) {}\nif () var ;\n",
		core.ScriptKindTS,
	)

	ctx := (rule.RuleContext{SourceFile: malformedSF}).WithDiagnosticConsumer(
		"naming-convention",
		rule.SeverityError,
		rule.DiagnosticConsumer{Report: func(_ rule.RuleDiagnostic) {}},
	)
	listeners := NamingConventionRule.Run(ctx, opts)
	var visit func(n *ast.Node)
	visit = func(n *ast.Node) {
		if n == nil {
			return
		}
		if fn := listeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return false
		})
	}
	visit(malformedSF.AsNode())
}
