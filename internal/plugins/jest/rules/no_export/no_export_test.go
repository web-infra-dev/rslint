package no_export_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/no_export"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoExportRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_export.NoExportRule,
		[]rule_tester.ValidTestCase{
			{Code: `describe("a test", () => { expect(1).toBe(1); })`},
			{Code: `window.location = "valid"`},
			{Code: `module.somethingElse = "foo";`},
			{Code: `export const myThing = "valid"`},
			{Code: `export default function () {}`},
			{Code: `module.exports = function(){}`},
			{Code: `module.exports.myThing = "valid";`},
			{Code: `module.export.foo = "valid"; test("a test", () => {});`},
			{Code: `const exports = "exports"; module[exports] = {}; test("a test", () => {});`},
			{Code: `const module = { exports: {} }; module.exports.foo = "valid"; test("a test", () => {});`},
			{Code: `const run = (module: { exports: object }) => { module.exports.foo = "valid" }; test("a test", () => {});`},
			{Code: `const exports = { foo: "" }; exports.foo = "valid"; test("a test", () => {});`},
			{Code: `const run = (exports: { foo: string }) => { exports.foo = "valid" }; test("a test", () => {});`},
			{Code: `const { module } = { module: { exports: {} } }; module.exports = {}; test("a test", () => {});`},
			{Code: `namespace module { const x = 1; } module.exports = {}; test("a test", () => {});`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `export const myThing = "invalid"; test("a test", () => { expect(1).toBe(1);});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 34},
				},
			},
			{
				Code: `
export const myThing = 'invalid';

test.each()('my code', () => {
  expect(1).toBe(1);
});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 2, Column: 1, EndColumn: 34},
				},
			},
			{
				Code: `
export const myThing = 'invalid';

test.each` + "`" + "`('my code', () => {\n  expect(1).toBe(1);\n});\n",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 2, Column: 1, EndColumn: 34},
				},
			},
			{
				Code: `
export const myThing = 'invalid';

test.only.each` + "`" + "`('my code', () => {\n  expect(1).toBe(1);\n});\n",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 2, Column: 1, EndColumn: 34},
				},
			},
			{
				Code: `export default function() {};  test("a test", () => { expect(1).toBe(1);});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 29},
				},
			},
			{
				Code: `export = function() {}; test("a test", () => { expect(1).toBe(1);});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 24},
				},
			},
			{
				Code: `module.exports["invalid"] = function() {};  test("a test", () => { expect(1).toBe(1);});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 26},
				},
			},
			{
				Code: `module.exports = function() {}; ;  test("a test", () => { expect(1).toBe(1);});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 15},
				},
			},
			{
				Code: `module["exports"] = function() {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 18},
				},
			},
			{
				Code: "module[`exports`].foo = function() {}; test(\"a test\", () => {});",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 22},
				},
			},
			{
				Code: `module.exports.foo.bar = function() {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 23},
				},
			},
			{
				Code: `module.exports ||= {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 15},
				},
			},
			{
				Code: `value = module.exports; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 9, EndColumn: 23},
				},
			},
			{
				Code: `exports.foo = "invalid"; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 12},
				},
			},
			{
				Code: `exports["foo"].bar = "invalid"; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 19},
				},
			},
			{
				Code: `export import foo = require("./foo"); test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 38},
				},
			},
			{
				Code: `export const myThing = "invalid"; describe("a suite", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 34},
				},
			},
			{
				Code: `type module = { exports: object }; module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 36, EndColumn: 50},
				},
			},
			{
				Code: `import type { module } from "./m"; module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 36, EndColumn: 50},
				},
			},
			{
				Code: `declare var module: any; module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 26, EndColumn: 40},
				},
			},
			{
				Code: `declare const exports: any; exports.foo = 1; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 29, EndColumn: 40},
				},
			},
			{
				Code: `declare const { module }: any; module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 32, EndColumn: 46},
				},
			},
			{
				Code: `declare function module(): void; module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 34, EndColumn: 48},
				},
			},
			{
				Code: `declare class module {} module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 25, EndColumn: 39},
				},
			},
			{
				Code: `declare enum module {} module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 24, EndColumn: 38},
				},
			},
			{
				Code: `declare namespace module { const x: number; } module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 47, EndColumn: 61},
				},
			},
			{
				Code: `namespace module { type T = number; } module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 39, EndColumn: 53},
				},
			},
			{
				Code: `import type module = require("./m"); module.exports = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 38, EndColumn: 52},
				},
			},
			{
				Code:     `export const helper = 1; context("a suite", () => {});`,
				Settings: map[string]any{"jest": map[string]any{"globalAliases": map[string]any{"describe": []any{"context"}}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 25},
				},
			},
			{
				Code: `import { test as spec } from '@jest/globals'; export const helper = 1; spec("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 47, EndColumn: 71},
				},
			},
			{
				Code: `const { test: spec } = require('@jest/globals'); export const helper = 1; spec("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 50, EndColumn: 74},
				},
			},
			{
				Code: `module["export\x73"] = {}; test("a test", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExport", Line: 1, Column: 1, EndColumn: 21},
				},
			},
		},
	)
}

func TestNoExportSkipsListenersOnNonTestAndExportFreeFiles(t *testing.T) {
	nonTest := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/module.ts",
		PathKey:  "/module.ts",
	}, `export const a = 1; export function f() { return a + 1; } module.exports = { a };`, core.ScriptKindTS)
	cache := rule.NewFileCache()
	ctx := rule.RuleContext{SourceFile: nonTest}.WithFileCache(cache)
	if listeners := no_export.NoExportRule.Run(ctx, nil); len(listeners) != 0 {
		t.Fatalf("non-test file registered %d listeners, want 0", len(listeners))
	}
	allocs := testing.AllocsPerRun(50, func() {
		if listeners := no_export.NoExportRule.Run(ctx, nil); len(listeners) != 0 {
			t.Fatalf("non-test file registered %d listeners, want 0", len(listeners))
		}
	})
	if allocs != 0 {
		t.Fatalf("non-test file NoExportRule.Run allocated %.0f times, want 0", allocs)
	}

	exportFreeTest := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/clean.test.ts",
		PathKey:  "/clean.test.ts",
	}, `describe("suite", () => { test("case", () => { expect(1).toBe(1); }); });`, core.ScriptKindTS)
	if listeners := no_export.NoExportRule.Run(rule.RuleContext{SourceFile: exportFreeTest}.WithFileCache(rule.NewFileCache()), nil); len(listeners) != 0 {
		t.Fatalf("export-free test file registered %d listeners, want 0", len(listeners))
	}

	testWithExport := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/bad.test.ts",
		PathKey:  "/bad.test.ts",
	}, `export const helper = 1; test("case", () => {});`, core.ScriptKindTS)
	if listeners := no_export.NoExportRule.Run(rule.RuleContext{SourceFile: testWithExport}.WithFileCache(rule.NewFileCache()), nil); len(listeners) == 0 {
		t.Fatal("test file with export must register listeners")
	}
}

func runNoExportWithProgram(t *testing.T, fileName string, code string, typed bool) []rule.RuleDiagnostic {
	t.Helper()
	root := fixtures.GetRootDir()
	fullPath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{fullPath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerOptions := &core.CompilerOptions{
		AllowJs: core.TSTrue,
		Jsx:     core.JsxEmitPreserve,
		Module:  core.ModuleKindCommonJS,
		NoLib:   core.TSTrue,
	}

	var prog *lintprogram.Program
	if typed {
		raw, err := hostfs.CreateProgramFromOptions(true, compilerOptions, []string{fullPath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		prog = lintprogram.NewFromCompiler(raw)
		if !prog.CanProvideTypeChecker(prog.SourceFiles()[0]) {
			t.Fatal("expected a typed Program with a TypeChecker")
		}
	} else {
		var err error
		prog, err = lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{fullPath},
			Host:            host,
			CompilerOptions: compilerOptions,
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		if prog.CanProvideTypeChecker(prog.SourceFiles()[0]) {
			t.Fatal("expected a source-only Program with no TypeChecker")
		}
	}

	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{{fullPath}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_export.NoExportRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return no_export.NoExportRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	var diagnostics []rule.RuleDiagnostic
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	return diagnostics
}

func TestNoExportSourceOnlyLocalShadowing(t *testing.T) {
	if no_export.NoExportRule.RequiresTypeInfo {
		t.Fatal("jest/no-export must not require type information")
	}

	t.Run("shadowed module and exports are allowed in source-only mode", func(t *testing.T) {
		code := `
function f(module) { module.exports = {}; }
const exports = { foo: '' };
exports.foo = 'ok';
function g() {
  var module = { exports: {} };
  module.exports.bar = 1;
}
try {} catch (exports) { exports.baz = 2; }
const h = function module() { module.exports = {}; };
test('t', () => {});
`
		if diags := runNoExportWithProgram(t, "no-export-shadowed-source-only.ts", code, false); len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics for locally shadowed module/exports, got %d: %+v", len(diags), diags)
		}
	})

	t.Run("unshadowed module.exports and exports still report in source-only mode", func(t *testing.T) {
		code := `
type module = { exports: object };
interface exports { foo: string }
module.exports = {};
exports.foo = 'bad';
test('t', () => {});
`
		diags := runNoExportWithProgram(t, "no-export-unshadowed-source-only.ts", code, false)
		if len(diags) != 2 {
			t.Fatalf("expected 2 diagnostics for unshadowed CommonJS exports, got %d: %+v", len(diags), diags)
		}
		for _, diag := range diags {
			if diag.Message.Id != "unexpectedExport" {
				t.Errorf("unexpected message id %q, want unexpectedExport", diag.Message.Id)
			}
		}
	})

	t.Run("ambient declarations do not shadow CommonJS exports in source-only mode", func(t *testing.T) {
		cases := []struct {
			name string
			code string
		}{
			{"declare var module", `declare var module: any; module.exports = {}; test('t', () => {});`},
			{"declare const exports", `declare const exports: any; exports.foo = 1; test('t', () => {});`},
			{"declare destructured module", `declare const { module }: any; module.exports = {}; test('t', () => {});`},
			{"declare function module", `declare function module(): void; module.exports = {}; test('t', () => {});`},
			{"declare class module", `declare class module {} module.exports = {}; test('t', () => {});`},
			{"declare enum module", `declare enum module {} module.exports = {}; test('t', () => {});`},
			{"declare namespace module", `declare namespace module { const x: number; } module.exports = {}; test('t', () => {});`},
			{"non-instantiated namespace", `namespace module { type T = number; } module.exports = {}; test('t', () => {});`},
			{"import type equals", `import type module = require('./m'); module.exports = {}; test('t', () => {});`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				diags := runNoExportWithProgram(t, "ambient-source-only.ts", tc.code, false)
				if len(diags) != 1 || diags[0].Message.Id != "unexpectedExport" {
					t.Fatalf("expected 1 unexpectedExport diagnostic, got %d: %+v", len(diags), diags)
				}
			})
		}
	})

	t.Run("CommonJS exports in JS extensions are reported when unshadowed and allowed when shadowed", func(t *testing.T) {
		extensions := []string{".js", ".cjs", ".mjs", ".jsx"}
		for _, mode := range []struct {
			name  string
			typed bool
		}{
			{"source-only", false},
			{"typed-allowJs", true},
		} {
			for _, ext := range extensions {
				t.Run(mode.name+"/"+ext+"/unshadowed", func(t *testing.T) {
					code := `
module.exports = {};
exports.foo = 'bad';
test('t', () => {});
`
					diags := runNoExportWithProgram(t, "unshadowed"+ext, code, mode.typed)
					if len(diags) != 2 {
						t.Fatalf("expected 2 diagnostics in %s (%s), got %d: %+v", ext, mode.name, len(diags), diags)
					}
					for _, diag := range diags {
						if diag.Message.Id != "unexpectedExport" {
							t.Errorf("unexpected message id %q, want unexpectedExport", diag.Message.Id)
						}
					}
				})

				t.Run(mode.name+"/"+ext+"/shadowed", func(t *testing.T) {
					code := `
function f(module) { module.exports = {}; }
const exports = { foo: '' };
exports.foo = 'ok';
function g() {
  const { module } = { module: { exports: {} } };
  module.exports.bar = 1;
}
test('t', () => {});
`
					diags := runNoExportWithProgram(t, "shadowed"+ext, code, mode.typed)
					if len(diags) != 0 {
						t.Fatalf("expected 0 diagnostics in %s (%s), got %d: %+v", ext, mode.name, len(diags), diags)
					}
				})
			}
		}
	})
}
