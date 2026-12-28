package prefer_promise_reject_errors

import (
	"fmt"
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

// Binding identity must include duplicate parameters and var redeclarations,
// while excluding shadowed names and functions that are not Promise executors.
// Expected diagnostics were independently verified with typescript-eslint v8.28.0.
func TestPreferPromiseRejectErrorsBindings(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferPromiseRejectErrorsRule, []rule_tester.ValidTestCase{
		{Code: "new Promise(function(reject, reject) { reject(new Error()); });"},
		{Code: "new Promise(function(reject, reject) { function inner(reject) { reject(5); } });"},
		{Code: "new Promise(function(resolve, reject) { { const reject = x => x; reject(5); } });"},
		{Code: "new Promise((resolve, reject) => resolve(5));"},
		{Code: "new Promise((resolve, reject = () => {}) => reject(5));"},
		{Code: "new Promise((resolve, ...reject) => reject(5));"},
		{Code: "new Promise(undefined, (resolve, reject) => reject(5));"},
		{Code: "new Promise((resolve, {reject}) => reject(5));"},
	}, []rule_tester.InvalidTestCase{
		{Code: "new Promise(function(reject, reject) { (() => reject(5))(); });",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "rejectAnError",
				Message:   "Expected the Promise rejection reason to be an Error.",
				Line:      1,
				Column:    47,
				EndLine:   1,
				EndColumn: 56,
			}},
		},
		{Code: "new Promise(function(resolve, reject, reject) { reject(5); });",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "rejectAnError",
				Message:   "Expected the Promise rejection reason to be an Error.",
				Line:      1,
				Column:    49,
				EndLine:   1,
				EndColumn: 58,
			}},
		},
		{Code: "new Promise(function(resolve, reject) { var reject; reject(5); });",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "rejectAnError",
				Message:   "Expected the Promise rejection reason to be an Error.",
				Line:      1,
				Column:    53,
				EndLine:   1,
				EndColumn: 62,
			}},
		},
		{Code: "new Promise((resolve, reject) => ((reject))(5));",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "rejectAnError",
				Message:   "Expected the Promise rejection reason to be an Error.",
				Line:      1,
				Column:    34,
				EndLine:   1,
				EndColumn: 47,
			}},
		},
		{Code: "new Promise((resolve, reject) => { /* 😀 */ reject(5); });",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "rejectAnError",
				Message:   "Expected the Promise rejection reason to be an Error.",
				Line:      1,
				Column:    45,
				EndLine:   1,
				EndColumn: 54,
			}},
		},
	})
}

func TestPreferPromiseRejectErrorsAllow(t *testing.T) {
	root := fixtures.GetRootDir()
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, "custom-error.ts"): `export class CustomFileError { code = 1; }`,
		tspath.ResolvePath(root.Dir, "other-error.ts"):  `export class CustomFileError { code = 2; }`,
		tspath.ResolvePath(root.Dir, "node_modules/my-pkg/package.json"): `{
  "name": "my-pkg",
  "version": "1.0.0",
  "types": "index.d.ts"
}`,
		tspath.ResolvePath(root.Dir, "node_modules/my-pkg/index.d.ts"): `export declare class PkgError { code: number; }`,
		tspath.ResolvePath(root.Dir, "node_modules/other-pkg/package.json"): `{
  "name": "other-pkg",
  "version": "1.0.0",
  "types": "index.d.ts"
}`,
		tspath.ResolvePath(root.Dir, "node_modules/other-pkg/index.d.ts"): `export declare class PkgError { code: number; }`,
		tspath.ResolvePath(root.Dir, "ambient-pkg.d.ts"):                  `declare module 'ambient-pkg' { export class AmbientError { code: number; } }`,
	})

	rule_tester.RunRuleTester(root, "tsconfig.json", t, &PreferPromiseRejectErrorsRule, []rule_tester.ValidTestCase{
		// String shorthand specifier (class name)
		{
			Code: `
class CustomError {}
Promise.reject(new CustomError());
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
		},
		// String shorthand specifier in executor reject()
		{
			Code: `
class CustomError {}
new Promise((_resolve, reject) => reject(new CustomError()));
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
		},
		// String shorthand specifier (intrinsic type)
		{
			Code: `
declare const msg: string;
Promise.reject(msg);
`,
			Options: map[string]interface{}{"allow": []interface{}{"string"}},
		},
		// Object specifier: from "file" without path
		{
			Code: `
class LocalError {}
Promise.reject(new LocalError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{"from": "file", "name": "LocalError"}},
			},
		},
		// Object specifier: from "file" with explicit path and array of names
		{
			Code: `
import { CustomFileError } from './custom-error';
Promise.reject(new CustomFileError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from": "file",
					"name": []interface{}{"CustomFileError", "AnotherError"},
					"path": "custom-error.ts",
				}},
			},
		},
		// Object specifier: from "lib"
		{
			Code: `Promise.reject(new Map());`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{"from": "lib", "name": "Map"}},
			},
		},
		{
			Code: `Promise.reject(undefined);`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{"from": "lib", "name": "undefined"}},
			},
		},
		// Object specifier: from "package" (node_modules and declare module)
		{
			Code: `
import { PkgError } from 'my-pkg';
Promise.reject(new PkgError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from":    "package",
					"name":    "PkgError",
					"package": "my-pkg",
				}},
			},
		},
		{
			Code: `
import { AmbientError } from 'ambient-pkg';
Promise.reject(new AmbientError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from":    "package",
					"name":    "AmbientError",
					"package": "ambient-pkg",
				}},
			},
		},
		// Union where a single allow specifier covers every constituent
		{
			Code: `
class ErrorA {}
class ErrorB {}
declare const err: ErrorA | ErrorB;
Promise.reject(err);
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from": "file",
					"name": []interface{}{"ErrorA", "ErrorB"},
				}},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Non-matching type still reports
		{
			Code: `
class OtherError {}
Promise.reject(new OtherError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{"from": "file", "name": "LocalError"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 3, Column: 1}},
		},
		// Mismatched file path does not match
		{
			Code: `
import { CustomFileError } from './other-error';
Promise.reject(new CustomFileError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from": "file",
					"name": "CustomFileError",
					"path": "custom-error.ts",
				}},
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 3, Column: 1}},
		},
		// Mismatched package name does not match
		{
			Code: `
import { PkgError } from 'other-pkg';
Promise.reject(new PkgError());
`,
			Options: map[string]interface{}{
				"allow": []interface{}{map[string]interface{}{
					"from":    "package",
					"name":    "PkgError",
					"package": "my-pkg",
				}},
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 3, Column: 1}},
		},
		// Union with disallowed constituent still reports
		{
			Code: `
class ErrorA {}
declare const err: ErrorA | number;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"ErrorA"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 4, Column: 1}},
		},
		{
			Code: `
class CustomError {}
declare const err: CustomError | string;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 4, Column: 1}},
		},
		{
			Code: `
class CustomError {}
declare const err: Error | CustomError | undefined;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 4, Column: 1}},
		},
		{
			Code: `
declare const err: never;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 3, Column: 1}},
		},
		// Upstream parity: each exemption applies to the full union type rather than
		// combining separate exemptions across union constituents.
		{
			Code: `
declare const err: Error | Readonly<Error>;
Promise.reject(err);
`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 3, Column: 1}},
		},
		{
			Code: `
class CustomError { code = 1; }
declare const err: Error | CustomError;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 4, Column: 1}},
		},
		{
			Code: `
class CustomError { code = 1; }
declare const err: Readonly<Error> | CustomError;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"CustomError"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 4, Column: 1}},
		},
		{
			Code: `
class ErrorA { a = 1; }
class ErrorB { b = 2; }
declare const err: ErrorA | ErrorB;
Promise.reject(err);
`,
			Options: map[string]interface{}{"allow": []interface{}{"ErrorA", "ErrorB"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 5, Column: 1}},
		},
		{
			Code: `
import { PkgError } from 'my-pkg';
class ErrorA { a = 1; }
declare const err: ErrorA | PkgError;
Promise.reject(err);
`,
			Options: map[string]interface{}{
				"allow": []interface{}{
					map[string]interface{}{"from": "file", "name": "ErrorA"},
					map[string]interface{}{"from": "package", "name": "PkgError", "package": "my-pkg"},
				},
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 5, Column: 1}},
		},
	})
}

func TestPreferPromiseRejectErrorsNestedAndComputed(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferPromiseRejectErrorsRule, []rule_tester.ValidTestCase{
		// Aliased reject parameter is not flagged (matches upstream).
		{Code: `new Promise((resolve, reject) => { const alias = reject; alias(5); });`},
		// Non-Promise nested constructor shadows outer reject parameter.
		{Code: `
class Custom {
  constructor(fn: (a: unknown, b: (x: unknown) => void) => void) {}
}
new Promise((resolve, reject) => {
  new Custom((a, reject) => {
    reject(5);
  });
  resolve(1);
});
`},
		// Non-reject computed and property accesses on Promise.
		{Code: `Promise['resolve'](5);`},
		{Code: `const key = 'resolve'; Promise[key](5);`},
		{Code: `Promise.all([]);`},
	}, []rule_tester.InvalidTestCase{
		// Nested Promise executors calling both outer and inner reject functions.
		{
			Code: `
new Promise((res1, rej1) => {
  new Promise((res2, rej2) => {
    rej1(5);
    rej2(6);
  });
  rej1(7);
});
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "rejectAnError", Line: 4, Column: 5},
				{MessageId: "rejectAnError", Line: 5, Column: 5},
				{MessageId: "rejectAnError", Line: 7, Column: 3},
			},
		},
		// Nested Promise executors with identical reject parameter names.
		{
			Code: `
new Promise((res1, reject) => {
  new Promise((res2, reject) => {
    reject(5);
  });
  reject(6);
});
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "rejectAnError", Line: 4, Column: 5},
				{MessageId: "rejectAnError", Line: 6, Column: 3},
			},
		},
		// Parenthesized executor function.
		{
			Code:   `new Promise(((resolve, reject) => { reject(5); }));`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 1, Column: 37}},
		},
		// Reject called inside a later parameter default expression.
		{
			Code:   `new Promise(function(resolve, reject, extra = reject(5)) {});`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 1, Column: 47}},
		},
		// Computed element access on Promise.
		{
			Code:   `Promise['reject'](5);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 1, Column: 1}},
		},
		{
			Code:   `const key = 'reject'; Promise[key](5);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 1, Column: 23}},
		},
		// Unicode-escaped reject parameter and call.
		{
			// cspell:ignore ject
			Code:   `new Promise((resolve, r\u0065ject) => { \u0072eject(5); });`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "rejectAnError", Line: 1, Column: 41}},
		},
	})
}

func BenchmarkPreferPromiseRejectErrorsHotCalls(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("declare function helper(x: number): number;\n")
	sb.WriteString("declare const service: { run(x: number): number; check(x: number): boolean };\n")
	sb.WriteString("function work() {\n")
	for i := range 200 {
		fmt.Fprintf(&sb, "  helper(%d);\n  service.run(%d);\n  service.check(%d);\n", i, i, i)
	}
	sb.WriteString("  return new Promise((resolve, reject) => { helper(1); service.run(2); resolve(3); });\n")
	sb.WriteString("}\n")

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	prog, sourceFile, err := helper.CreateTestProgram(sb.String(), "bench.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	lintProg := lintprogram.NewFromCompiler(prog)
	fileName := sourceFile.FileName().AsString()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintProg,
			File:        fileName,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     PreferPromiseRejectErrorsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return PreferPromiseRejectErrorsRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
		})
	}
}
