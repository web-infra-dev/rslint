package unbound_method

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestUnboundMethodComputedMembers(t *testing.T) {
	const declaration = "class Service { method() {} safe(this: void) {} bound = () => {}; static method() {} }\nconst service = new Service();\n"
	var invalid []rule_tester.InvalidTestCase
	for _, expression := range []string{
		`service['method']`, "service[`method`]", `service[('method')]`,
		`service?.['method']`, `Service['method']`,
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: declaration + expression + ";",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unboundWithoutThisAnnotation",
				Message:   "Avoid referencing unbound methods which may cause unintentional scoping of `this`.\nIf your function does not access `this`, you can annotate it with `this: void`, or consider using an arrow function instead.",
				Line:      3, Column: 1, EndLine: 3, EndColumn: len(expression) + 1,
			}},
		})
	}
	for _, code := range []string{
		"const service = { method() {} }; const key = 'method';\nservice[key];",
		"const service = { method() {}, other() {} }; declare const key: 'method' | 'other';\nservice[key];",
		"const service = { method() {} };\nservice[`${'method'}`];",
		"const service = { 1() {} };\nservice[1];",
		"const service = { method() {} }; let method;\n({ method } = service);",
		"class A { method() {} } class B { method = 1; } declare const value: A | B;\nvalue.method;",
		"class A { method() {} } class B { method = 1; } declare const value: A | B;\nvalue['method'];",
		"class A { method() {} } class B { method: () => void; } declare const value: A & B;\nvalue.method;",
		"class A { method() {} } class B { method: () => void; } declare const value: A & B;\nvalue['method'];",
		"declare const value: Window;\nvalue.blur;",
		"declare const value: Window;\nvalue['blur'];",
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   "export {};\n" + code,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unboundWithoutThisAnnotation", Line: 3}},
		})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{
			{Code: declaration + `service['method']();`},
			{Code: declaration + `service?.['method']?.();`},
			{Code: declaration + `if (service['method']) {}`},
			{Code: declaration + `service['safe']; service['bound'];`},
			{Code: declaration + `service['method'].bind(service);`},
			{Code: declaration + `Service['method'];`, Options: map[string]any{"ignoreStatic": true}},
			{Code: declaration + `declare const key: string; service[key];`},
			{Code: `const service = { method() {} }; declare const key: 'method' & { readonly brand: unique symbol }; service[key];`},
			{Code: `const method = Math.floor; const { parseInt } = Number;`},
			{Code: `const service = { method() {} }; let method; ({ ['method']: method } = service);`},
			{Code: `const service = { method() {} }; let method; ({ 'method': method } = service);`},
		}, invalid)
}

func TestUnboundMethodExemptionKeepsDestructuring(t *testing.T) {
	adapted := rule.CreateRule(rule.Rule{
		Name: "unbound-method-exemption", Schema: UnboundMethodRule.Schema, RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			return CreateListeners(ctx, options, func(*ast.Node) bool { return true })
		},
	})
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &adapted,
		[]rule_tester.ValidTestCase{{Code: `const service = { method() {} }; service.method; service['method'];`}},
		[]rule_tester.InvalidTestCase{{
			Code:   "const service = { method() {} };\nconst { method } = service;",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unboundWithoutThisAnnotation", Line: 2, Column: 9, EndLine: 2, EndColumn: 15}},
		}})
}

func TestUnboundMethodIgnoreStaticDoesNotIgnoreFunctionFields(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{},
		[]rule_tester.InvalidTestCase{{
			Code:    `class Service { static method = function () {} } Service.method;`,
			Options: map[string]any{"ignoreStatic": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "unbound"}},
		}})
}

func TestUnboundMethodNestedAssignmentPatternDefaults(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{
			{Code: `const service = { bound: () => {} }; let bound; [{ bound } = service] = [];`},
			{Code: `const service = { method(this: void) {} }; let method; ({ nested: { method } = service } = {});`},
			// Parenthesized built-in defaults and targets remain recognized as natively bound.
			{Code: `let floor; [{ floor } = Math] = [];`},
			{Code: `let floor; [{ floor } = (Math)] = [];`},
			{Code: `let floor; [{ floor } = ((Math))] = [];`},
			{Code: `let log; ({ nested: { log } = (console) } = {});`},
			{Code: `const { floor } = (Math);`},
			{Code: `const { log } = (console);`},
			{Code: `let floor; ({ floor } = (Math));`},
			{Code: `let log; ({ log } = (console));`},
			{Code: `const x = (console).log; const y = (Math).floor;`},
			// JS JSDoc @type / @satisfies casts around built-ins remain recognized as natively bound.
			{
				Code:     `let floor; [{ floor } = /** @type {Math} */ (Math)] = [];`,
				FileName: "jsdoc-builtin-math.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			{
				Code:     `let log; ({ nested: { log } = /** @satisfies {Console} */ (console) } = {});`,
				FileName: "jsdoc-builtin-console.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			{
				Code:     `const { floor } = /** @type {Math} */ (Math); const { log } = /** @satisfies {Console} */ (console); void [floor, log];`,
				FileName: "jsdoc-builtin-decl.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			// Safe arrow-function property in a JS default with a JSDoc method-signature cast must not report.
			{
				Code:     "const service = { method: () => 1 };\nlet method;\n[{ method } = /** @type {{method(): number}} */ (service)] = [];",
				FileName: "jsdoc-arrow-default.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			// Binding-property truth-table cells where nativelyBound=true and parentIsAssignmentPatternLike=false
			// must suppress pattern-type reporting even when init property is not itself a method (cell 5,
			// Intl.DateTimeFormat is a var declaration in lib) or is a natively bound method (cell 7).
			{Code: `const { DateTimeFormat }: { DateTimeFormat(): void } = Intl; void DateTimeFormat;`},
			{Code: `const { floor }: { floor(): void } = Math; void floor;`},
			// Multi-property destructuring with only safe fields remains valid.
			{Code: `const obj = { a: 1, b: 'x', c: () => {}, d(this: void) {} }; const { a, b, c, d } = obj; void [a, b, c, d];`},
			{Code: `const obj = { a: 1, b: 'x', c: () => {} }; let a, b, c; ({ a, b, c } = obj); void [a, b, c];`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const service = { method() {} }; let method; [{ method } = service] = [];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 49, EndColumn: 55},
				},
			},
			{
				Code: `const service = { method() {} }; let method; ({ nested: { method } = service } = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 59, EndColumn: 65},
				},
			},
			{
				Code: `const service = { method() {} }; let method; for ([{ method } = service] of [[]]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 54, EndColumn: 60},
				},
			},
			{
				Code: `const service = { method() {} }; let a; ({ a = service.method } = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 48, EndColumn: 62},
				},
			},
			// Shadowed local bindings named Math/console must still report even when parenthesized.
			{
				Code: `function f(Math: { floor(): void }) { let floor; [{ floor } = (Math)] = []; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 53, EndColumn: 58},
				},
			},
			{
				Code: `function f(console: { log(): void }) { let log; ({ nested: { log } = (console) } = {}); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 62, EndColumn: 65},
				},
			},
			{
				Code: `function f(Math: { floor(): void }) { const { floor } = (Math); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 47, EndColumn: 52},
				},
			},
			{
				Code: `function f(console: { log(): void }) { return (console).log; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 47, EndColumn: 60},
				},
			},
			// Built-in default does not mask an unbound method from an annotated binding pattern.
			{
				Code: `function f({ floor }: { floor(): void } = (Math)) { return floor; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 14, EndColumn: 19},
				},
			},
			// Shadowed local bindings in JS with JSDoc casts must still report.
			{
				Code:     "export {};\nconst Math = { floor() {} };\nlet floor;\n[{ floor } = /** @type {typeof Math} */ (Math)] = [];",
				FileName: "jsdoc-shadowed-math.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 4, Column: 4, EndColumn: 9},
				},
			},
			{
				Code:     "function f() {\n  const console = { log() {} };\n  let log;\n  ({ nested: { log } = /** @satisfies {{ log(): void }} */ (console) } = {});\n}\nvoid f;",
				FileName: "jsdoc-shadowed-console.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 4, Column: 16, EndColumn: 19},
				},
			},
			// JSDoc @type casts on non-global expressions match upstream: destructuring reports on `floor`
			// (since ESTree exposes `raw` to the built-in check), while direct member accesses stay clean.
			{
				Code:     "/** @type {unknown} */ const raw = {};\nconst { floor } = /** @type {Math} */ (raw);\nconst x = /** @type {Math} */ (raw).floor;\nconst y = /** @type {JSON} */ (raw).parse;\nvoid [floor, x, y];",
				FileName: "jsdoc-cast-builtin-type.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 2, Column: 9, EndColumn: 14},
				},
			},
			// Binding-property truth-table cells with assignment-pattern-like parents:
			// cell 8 (nativelyBound=true, initDangerous=true, assignPatLike=true) and
			// cell 6 (nativelyBound=true, initDangerous=false, assignPatLike=true) still
			// fall through to check the pattern type.
			{
				Code: `function f({ floor } = Math) { return floor; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 14, EndColumn: 19},
				},
			},
			{
				Code: `function f({ DateTimeFormat }: { DateTimeFormat(): void } = Intl) { return DateTimeFormat; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 14, EndColumn: 28},
				},
			},
			// Cell 1 (nativelyBound=false, initDangerous=false, assignPatLike=false):
			// safe arrow initializer with method-typed pattern annotation reports via pattern.
			{
				Code: `const { a, method }: { a: number; method(): void } = { a: 1, method: () => {} }; void [a, method];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 12, EndColumn: 18},
				},
			},
			// Multi-property destructuring reports only the unbound method while hoisting init/pattern types.
			{
				Code: `const svc = { a: 1, b: 'x', method() {}, c: true }; const { a, b, method, c } = svc; void [a, b, method, c];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 67, EndColumn: 73},
				},
			},
			{
				Code: `const svc = { a: 1, b: 'x', method() {}, c: true }; let a, b, method, c; ({ a, b, method, c } = svc); void [a, b, method, c];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 83, EndColumn: 89},
				},
			},
		})
}

func BenchmarkUnboundMethod(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
interface Config { a: number; b: string; c: boolean; d: number; e: string; }
export function exercise(cfg: Config, arr: number[]): number {
  let sum = 0;
`)
	for range 120 {
		sb.WriteString("  { const { a, b, c, d, e } = cfg; sum += a + b.length + (c ? d : e.length) + arr.length; }\n")
	}
	sb.WriteString("  return sum;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_unbound_method.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             UnboundMethodRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return UnboundMethodRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer:       rule.DiagnosticConsumer{Demand: rule.EditDemandNone, Report: func(rule.RuleDiagnostic) {}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestUnboundMethodShardCacheIgnoreStaticIsolation(t *testing.T) {
	// Two files on the same checker shard referencing the same static method
	// with opposite ignoreStatic options must not collide in CheckerCache.
	root := fixtures.GetRootDir()
	sharedPath := tspath.ResolvePath(root.Dir, "shared_svc.ts")
	strictPath := tspath.ResolvePath(root.Dir, "strict.ts")
	ignoredPath := tspath.ResolvePath(root.Dir, "ignored.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		sharedPath:  "export class Svc { static run() {} }\n",
		strictPath:  "import { Svc } from './shared_svc';\nconst f = Svc.run;\nvoid f;\n",
		ignoredPath: "import { Svc } from './shared_svc';\nconst f = Svc.run;\nvoid f;\n",
	})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
		TargetsByProgram: [][]string{{ignoredPath, strictPath}},
		SingleThreaded:   true,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			ignoreStatic := sf.FileName().AsString() == ignoredPath
			opts := []any{map[string]any{"ignoreStatic": ignoreStatic}}
			return []rule.ConfiguredRule{{
				Name:             UnboundMethodRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return UnboundMethodRule.Run(ctx, opts)
				},
			}}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reported := map[string]int{}
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) { reported[d.FilePath]++ },
		},
	}); err != nil {
		t.Fatal(err)
	}
	if reported[ignoredPath] != 0 || reported[strictPath] != 1 {
		t.Fatalf("shard cache leaked ignoreStatic across files: ignored=%d (want 0), strict=%d (want 1)",
			reported[ignoredPath], reported[strictPath])
	}
}
