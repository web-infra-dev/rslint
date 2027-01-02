package no_unused_vars

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUnusedVarsDoesNotRequireTypeInfo(t *testing.T) {
	if NoUnusedVarsRule.RequiresTypeInfo {
		t.Fatal("@typescript-eslint/no-unused-vars must not set RequiresTypeInfo: true")
	}
	if NoUnusedVarsRule.RequiresCrossFileAST {
		t.Fatal("@typescript-eslint/no-unused-vars must not set RequiresCrossFileAST: true")
	}
}

// TestNoUnusedVarsAmbientContainers exercises ambient, non-ambient, nested,
// global-augmentation, and .d.ts contexts, including overriding export
// boundaries and unused type parameters inside ambient declarations.
func TestNoUnusedVarsAmbientContainers(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `export declare namespace Ambient {
  const publicValue: number;
  namespace Nested { const nestedValue: number; }
}`,
			},
			{
				Code: `export {};
declare global {
  const BUILD_HASH: string;
  namespace GlobalNested { interface Value<T> { value: T } }
}`,
			},
			{
				FileName: "types.d.ts",
				Code: `declare namespace PublicTypes {
  type Name = string;
}`,
			},
			{
				Code: `declare module 'amb' {
  const exported: number;
  export default 1;
}`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `export namespace Runtime {
  const ordinary = 1;
  declare const locallyDeclared: number;
  namespace Nested { const value = 1; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 2, Column: 9},
					{MessageId: "unusedVar", Line: 3, Column: 17},
					{MessageId: "unusedVar", Line: 4, Column: 13},
					{MessageId: "unusedVar", Line: 4, Column: 28},
				},
			},
			{
				Code: `export declare namespace PrivateAmbient {
  const privateValue: number;
  export {};
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 2, Column: 9},
				},
			},
			{
				FileName: "private-types.d.ts",
				Code: `declare namespace PrivateTypes {
  type Hidden = string;
  export {};
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 2, Column: 8},
				},
			},
			{
				Code: `export {};
declare global {
  interface GlobalIface<Unused> { x: number; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 3, Column: 25},
				},
			},
			{
				Code: `declare module 'amb' {
  const exported: number;
  const unused: number;
  export default exported;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 3, Column: 9},
				},
			},
			{
				FileName: "imports-in-dts.d.ts",
				Code: `import { Unused } from './mod';
declare const publicValue: number;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output:    "declare const publicValue: number;",
						}},
					},
				},
			},
		},
	)
}

// TestNoUnusedVarsSelfModificationPatterns verifies self-modifying assignments
// and storable-callback boundaries without relying on TypeChecker.
func TestNoUnusedVarsSelfModificationPatterns(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `export {};
declare function setTimeout(cb: () => void, ms: number): number;
declare function clearTimeout(id: number): void;
let timer = 0;
timer = setTimeout(function () { clearTimeout(timer); }, 100);`,
			},
			{
				Code: `export {};
let acc = 0;
for (let i = 0; i < 3; i++) {
  acc = acc + 1;
}`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `export {};
declare function consume(v: any): any;
let direct = 0;
direct = direct + 1;
let compound = 0;
(compound) += 1;
let update = 0;
(update)++;
let call: any = 0;
call = consume(call);
let method: any[] = [];
method = method.concat(method);
let iife: any;
iife = (function () { return iife(); })();
let sequence: any;
sequence = (0, function () { sequence(); });
function mutateParameter(parameter: number) {
  parameter = parameter + 1;
}
console.log(mutateParameter);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 4, Column: 1},
					{MessageId: "unusedVar", Line: 6, Column: 2},
					{MessageId: "unusedVar", Line: 8, Column: 2},
					{MessageId: "unusedVar", Line: 10, Column: 1},
					{MessageId: "unusedVar", Line: 12, Column: 1},
					{MessageId: "unusedVar", Line: 14, Column: 1},
					{MessageId: "unusedVar", Line: 16, Column: 1},
					{MessageId: "unusedVar", Line: 18, Column: 3},
				},
			},
		},
	)
}

// TestNoUnusedVarsTypeCheckerParity proves that running with a real TypeScript
// compiler Program (non-nil TypeChecker) and a source-only Program (nil
// TypeChecker, matching `parserOptions.project: false` / gap files) yields
// identical diagnostics, ranges, fixes, and suggestions.
func TestNoUnusedVarsTypeCheckerParity(t *testing.T) {
	t.Parallel()

	type parityCase struct {
		name            string
		fileName        string
		code            string
		options         any
		languageOptions rule.LanguageOptions
		wantCount       int
	}

	cases := []parityCase{
		{
			name:      "basic unused and used",
			fileName:  "parity-basic.ts",
			code:      "const unused = 1;\nexport const used = 2;\n",
			wantCount: 1,
		},
		{
			name:     "imports, exports, and type-only exports",
			fileName: "parity-imports.ts",
			code: `import { used, unusedA, unusedB } from './mod';
import type { UsedType, UnusedType } from './types';
const valOnly = 1;
export type { valOnly };
export const out: UsedType = used;
`,
			wantCount: 4,
		},
		{
			name:     "declaration merging and merged namespaces",
			fileName: "parity-merging.ts",
			code: `interface MergedUsed { a: number }
const MergedUsed = 1;
export { MergedUsed };

interface MergedUnused { a: number }
const MergedUnused = 1;

namespace NsUnused { export const x = 1; }
namespace NsUnused { export const y = 2; }

namespace Empty {}
export const emptyRef = Empty;

export interface ExportedMerged {}
const ExportedMerged = 1;
`,
			wantCount: 2,
		},
		{
			name:     "heritage clauses, typeof, type predicates, and infer",
			fileName: "parity-types.ts",
			code: `class Base {}
export interface I extends Base.member {}

const onlyTypeVal = 1;
export type T = typeof onlyTypeVal;

export function isStr(x: unknown): x is string { return true; }

export type InferUsed<U> = U extends (...args: infer Args) => infer R ? R : never;
export type InferUnused<U> = U extends Array<infer Item> ? true : false;
`,
			wantCount: 3,
		},
		{
			name:     "destructuring writes, self-modification, and parameter properties",
			fileName: "parity-assignments.ts",
			code: `export {};
let a: any;
({ a } = { a: 1 });
let selfMod = 0;
selfMod = selfMod + 1;
export class C {
  constructor(prefix: string, private readonly prop: string) {}
}
`,
			wantCount: 2,
		},
		{
			name:     "JSX implicit React factory without project",
			fileName: "parity-jsx.tsx",
			code: `import React from 'react';
import { Unused } from './mod';
export const App = () => <div />;
`,
			wantCount: 1,
		},
		{
			name:     "script exported directive, inline globals, and ImplicitLibVariable",
			fileName: "parity-script.ts",
			code: `/* global usedGlobal, unusedGlobal */
/* exported exportedVar */
var exportedVar = 1;
var unusedVar = 2;
interface Array<T> { custom(): T }
console.log(usedGlobal);
`,
			languageOptions: rule.LanguageOptions{SourceType: "script"},
			wantCount:       2,
		},
		{
			name:     "autofix import removal parity",
			fileName: "parity-autofix.ts",
			code:     "import { keep, drop } from './mod';\nexport const x = keep;\n",
			options: map[string]any{
				"enableAutofixRemoval": map[string]any{"imports": true},
			},
			wantCount: 1,
		},
	}

	type diagSnapshot struct {
		RuleName    string
		Pos, End    int
		Message     rule.RuleMessage
		Severity    rule.DiagnosticSeverity
		Fixes       []rule.RuleFix
		Suggestions []rule.RuleSuggestion
	}

	snapshot := func(diags []rule.RuleDiagnostic) []diagSnapshot {
		out := make([]diagSnapshot, len(diags))
		for i, d := range diags {
			var suggestions []rule.RuleSuggestion
			if d.Suggestions != nil {
				suggestions = *d.Suggestions
			}
			out[i] = diagSnapshot{
				RuleName:    d.RuleName,
				Pos:         d.Range.Pos(),
				End:         d.Range.End(),
				Message:     d.Message,
				Severity:    d.Severity,
				Fixes:       d.Fixes(),
				Suggestions: suggestions,
			}
		}
		return out
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resolvedOpts := rule_tester.ResolveTestCaseOptions(t, &NoUnusedVarsRule, tc.options)
			env := &rule.RuleEnvironment{LanguageOptions: tc.languageOptions}
			getRules := func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoUnusedVarsRule.Name,
					Environment:      env,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: NoUnusedVarsRule.RequiresTypeInfo,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnusedVarsRule.Run(ctx, resolvedOpts)
					},
				}}
			}

			// 1. Compiler-backed Program (with real TypeChecker).
			compilerProg, compilerSF := createNoUnusedVarsProgram(t, tc.fileName, tc.code)
			var withTCDiags []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program:         lintprogram.NewFromCompiler(compilerProg),
				File:            compilerSF.FileName().AsString(),
				HasTypeInfo:     true,
				GetRulesForFile: getRules,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) { withTCDiags = append(withTCDiags, d) },
				},
			})

			// 2. Source-only Program built via NewFromRoots (nil TypeChecker).
			rootDir := fixtures.GetRootDir()
			filePath := tspath.ResolvePath(rootDir.Dir, tc.fileName)
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
			host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
			sourceOnlyProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:   []string{filePath},
				Host:            host,
				CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatalf("create source-only program: %v", err)
			}
			var withoutTCDiags []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program:         sourceOnlyProg,
				File:            filePath,
				HasTypeInfo:     false,
				GetRulesForFile: getRules,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) { withoutTCDiags = append(withoutTCDiags, d) },
				},
			})

			gotWithTC := snapshot(withTCDiags)
			gotWithoutTC := snapshot(withoutTCDiags)
			if len(gotWithTC) != tc.wantCount {
				t.Fatalf("with TypeChecker: got %d diagnostics, want %d:\n%#v", len(gotWithTC), tc.wantCount, gotWithTC)
			}
			if !reflect.DeepEqual(gotWithTC, gotWithoutTC) {
				t.Fatalf("diagnostics diverged between TypeChecker and source-only modes:\nwith TC:    %#v\nwithout TC: %#v", gotWithTC, gotWithoutTC)
			}
		})
	}
}

// TestNoUnusedVarsNestedFunctionParameterBoundary verifies that a nested
// function inside a parameter default does not disturb the outer function's
// after-used boundary. The defaulted parameter itself is still reported
// because ESLint's after-used exception only skips bare Identifier parameters,
// not AssignmentPatterns.
func TestNoUnusedVarsSingleParameterBoundaryCache(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		nil,
		[]rule_tester.InvalidTestCase{{
			Code: `function outer(
  first: number,
  interrupt = ((innerFirst: number, innerLast: number) => innerLast)(1, 2),
  resumed: number,
  finalUsed: number,
) {
  return finalUsed;
}
console.log(outer);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unusedVar",
				Line:      3,
				Column:    3,
			}},
		}},
	)
}

// TestNoUnusedVarsAfterUsedEarlyExitGuardrails attacks the early after-used
// exit with its important exception: a used prefix parameter that matches an
// ignore pattern must still be reported when reportUsedIgnorePattern is on.
func TestNoUnusedVarsAfterUsedEarlyExitGuardrails(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		nil,
		[]rule_tester.InvalidTestCase{{
			Code: `function consume(_prefix: number, finalUsed: number) {
  return _prefix + finalUsed;
}
console.log(consume);`,
			Options: map[string]interface{}{
				"argsIgnorePattern":       "^_",
				"reportUsedIgnorePattern": true,
			},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "usedIgnoredVar",
				Line:      1,
				Column:    18,
			}},
		}},
	)
}

// TestNoUnusedVarsAssertionWriteTargetsAndInlineGlobals covers adversarial
// assignment targets wrapped in TypeScript assertions/non-null expressions and
// inline /* global */ interactions with vars: "local" and /* exported */.
func TestNoUnusedVarsAssertionWriteTargetsAndInlineGlobals(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `export {};
let a: unknown;
(a as number) += 1;
let b: number | null = null;
b!++;
let c: unknown;
(c satisfies number) = 1;`,
			},
			{
				Code:            "/* global g */\n/* exported g */\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "/* global g */\n/* exported g */\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            "/* global g */\nvar g = 1;\n",
				Options:         "local",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `export {};
let a: unknown;
[a as number] = [1];`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'a' is assigned a value but never used.",
					Line:      3,
					Column:    2,
				}},
			},
			{
				Code: `export {};
let a: unknown;
(a as number) = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'a' is assigned a value but never used.",
					Line:      3,
					Column:    2,
				}},
			},
			{
				Code: `export {};
let a: unknown;
({ x: a as number } = {} as any);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'a' is assigned a value but never used.",
					Line:      3,
					Column:    7,
				}},
			},
			{
				Code: `export {};
let a: unknown;
for ([a as number] of [[1]]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'a' is assigned a value but never used.",
					Line:      3,
					Column:    7,
				}},
			},
			{
				Code: `export {};
let a: unknown;
[a satisfies number] = [1];`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'a' is assigned a value but never used.",
					Line:      3,
					Column:    2,
				}},
			},
			{
				Code: `export {};
let a: number | null = null;
[a!] = [1];
let b: number | null = null;
for (b! of [1]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Message:   "'a' is assigned a value but never used.",
						Line:      3,
						Column:    2,
					},
					{
						MessageId: "unusedVar",
						Message:   "'b' is assigned a value but never used.",
						Line:      5,
						Column:    6,
					},
				},
			},
			{
				Code:            "/* global g */\nconst topVar = 1;\n",
				Options:         "local",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'g' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
			{
				Code:            "/* global g */\nexport const topVar = 1;\n",
				Options:         "local",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'g' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
		},
	)
}

// TestNoUnusedVarsJSXFactoryScopeResolution ensures JSX factory references are
// resolved in their true evaluation scope (parameter defaults, decorators,
// switch discriminants, and named function expressions) so autofix never
// deletes a required React import when a body-local variable shares the name.
func TestNoUnusedVarsJSXFactoryScopeResolution(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.react.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				FileName: "class-decorator.tsx",
				Code: `import React from 'react';
declare function dec(x: unknown): any;
export const C = @dec(<div />) class React {};`,
			},
			{
				FileName: "param-decorator.tsx",
				Code: `import React from 'react';
declare function dec(x: unknown): any;
export class C {
  m(@dec(<div />) React: unknown) {
    return React;
  }
}`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				FileName: "default-param.tsx",
				Code: `import React from 'react';

export function render(view = <div />) {
  const React = {};
  return view;
}`,
				Options: map[string]any{
					"enableAutofixRemoval": map[string]any{"imports": true},
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'React' is assigned a value but never used.",
					Line:      4,
					Column:    9,
				}},
			},
			{
				FileName: "default-param-arrow.tsx",
				Code: `import React from 'react';

export function render(make = () => <div />) {
  const React = {};
  return make();
}`,
				Options: map[string]any{
					"enableAutofixRemoval": map[string]any{"imports": true},
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'React' is assigned a value but never used.",
					Line:      4,
					Column:    9,
				}},
			},
			{
				FileName: "default-param-with-type-param.tsx",
				Code: `import React from 'react';

export function render<React>(view = <div />) {
  const React = {};
  return view;
}`,
				Options: map[string]any{
					"enableAutofixRemoval": map[string]any{"imports": true},
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'React' is assigned a value but never used.",
					Line:      4,
					Column:    9,
				}},
			},
			{
				FileName: "default-param-shadowed-by-param.tsx",
				Code: `import React from 'react';

export function render(React: any, view = <div />) {
  return view;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `
export function render(React: any, view = <div />) {
  return view;
}`,
					}},
				}},
			},
			{
				FileName: "named-fn-expr-react.tsx",
				Code: `import React from 'react';
export const f = function React() { return <div />; };`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    `export const f = function React() { return <div />; };`,
					}},
				}},
			},
			{
				FileName: "switch-discriminant.tsx",
				Code: `import React from 'react';
export function f() {
  switch (<div />) {
    case 0: {
      const React = {};
      break;
    }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      5,
					Column:    13,
				}},
			},
		},
	)
}

// TestNoUnusedVarsEffectiveTypeScriptLibs verifies that script-mode implicit
// library skipping honors the active tsconfig's lib/noLib configuration rather
// than always consulting a fixed ESNext table.
func TestNoUnusedVarsEffectiveTypeScriptLibs(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.es5.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code:            `interface Array<T> { custom(): T }`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            `type Partial<T> = { [K in keyof T]?: T[K] };`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "/* global Array */\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "/* global Array */\nexport {};\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:            `type Set = { size: number };`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'Set' is defined but never used.",
					Line:      1,
					Column:    6,
				}},
			},
			{
				Code:            "/* global Set */\nexport {};\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'Set' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
			{
				TSConfig:        "tsconfig.noLib.json",
				Code:            "/* global Array */\n",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'Array' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
			{
				Code:            `interface Window { custom: number }`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'Window' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
			{
				Code:            `var parseInt = 1;`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'parseInt' is assigned a value but never used.",
					Line:      1,
					Column:    5,
				}},
			},
			{
				TSConfig:        "tsconfig.noLib.json",
				Code:            `type Array = { length: number };`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'Array' is defined but never used.",
					Line:      1,
					Column:    6,
				}},
			},
		},
	)
}

// TestNoUnusedVarsImplicitArgumentsBinding verifies that ordinary functions'
// implicit `arguments` bindings do not credit outer `arguments` declarations or
// inline `/* global arguments */` directives, while arrow functions and class
// field/static contexts continue resolving lexically.
func TestNoUnusedVarsImplicitArgumentsBinding(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.allow-js.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				FileName: "arrow.js",
				Code: `var arguments = ['outer'];
const count = () => arguments.length;
count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				FileName: "global-arrow.js",
				Code: `/* global arguments */
const count = () => arguments.length;
count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				FileName: "computed-key.js",
				Code: `var arguments = ['outer'];
class C { [arguments[0]]() {} }
new C();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				FileName: "class-field.js",
				Code: `var arguments = ['outer'];
class C { x = arguments; }
new C();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				FileName: "ordinary-fn.js",
				Code: `var arguments = ['outer'];
function count() {
  return arguments.length;
}
count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'arguments' is assigned a value but never used.",
					Line:      1,
					Column:    5,
				}},
			},
			{
				FileName: "nested-arrow-in-fn.js",
				Code: `var arguments = ['outer'];
function count() {
  return () => arguments.length;
}
count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    5,
				}},
			},
			{
				FileName: "method.js",
				Code: `var arguments = ['outer'];
class C {
  count() { return arguments.length; }
}
new C().count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    5,
				}},
			},
			{
				FileName: "inline-global-fn.js",
				Code: `/* global arguments */
function count() {
  return arguments.length;
}
count();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'arguments' is defined but never used.",
					Line:      1,
					Column:    11,
				}},
			},
		},
	)
}

// TestNoUnusedVarsManyParametersAfterUsed exercises a 1,000-parameter function
// to verify the O(1) cached after-used boundary handles large parameter lists.
func TestNoUnusedVarsManyParametersAfterUsed(t *testing.T) {
	const count = 1000
	var params strings.Builder
	for i := range count {
		if i > 0 {
			params.WriteString(", ")
		}
		fmt.Fprintf(&params, "p%d: number", i)
	}
	validCode := fmt.Sprintf("export function many(%s) { return p%d; }\n", params.String(), count-1)
	invalidCode := fmt.Sprintf("export function many(%s) { return p%d; }\n", params.String(), count-2)
	lastParamCol := strings.Index(invalidCode, fmt.Sprintf("p%d:", count-1)) + 1

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{{Code: validCode}},
		[]rule_tester.InvalidTestCase{{
			Code: invalidCode,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unusedVar",
				Line:      1,
				Column:    lastParamCol,
			}},
		}},
	)
}

// TestNoUnusedVarsReviewAdversarialRegressions locks in edge cases discovered
// during multi-agent holistic review against upstream @typescript-eslint.
func TestNoUnusedVarsReviewAdversarialRegressions(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			// Catch clause type annotation and computed enum member names.
			{
				Code: `type MyUnknown = unknown;
export function f() {
  try {
    throw new Error();
  } catch (e: MyUnknown) {
    console.log(e);
  }
}`,
			},
			{
				Code: "const s = 'a';\nexport enum E { [`${s}`] = 1 }\n",
			},
			// Type parameter sharing a name with a value parameter.
			{Code: `export function f<T>(a: number, T: number) { return T; }`},
			{Code: `export function f<T>(a: number, T: T) {}`},
			{Code: `export function f<T>(T: number, b: number) { return b; }`},
			{
				Code:    `export function f<T>(a: number, T: number) {}`,
				Options: map[string]any{"args": "none"},
			},
			// Redeclared array destructuring matches destructuredArrayIgnorePattern.
			{
				Code:    `export {}; var _a: any; var [_a] = [1];`,
				Options: map[string]any{"destructuredArrayIgnorePattern": "^_"},
			},
			// Ambient array destructuring redeclaration performs no assignment
			// and does not trigger destructuredArrayIgnorePattern when it is not
			// the primary definition.
			{
				Code: `var x = 1;
declare var [x]: [number];
export const result = x;`,
				Options: map[string]any{
					"destructuredArrayIgnorePattern": "^x$",
					"reportUsedIgnorePattern":        true,
				},
			},
			{
				Code: `export function f(x: number) {
  declare var [x]: [number];
  return x;
}`,
				Options: map[string]any{
					"destructuredArrayIgnorePattern": "^x$",
					"reportUsedIgnorePattern":        true,
				},
			},
			{
				Code: `export {};
declare var [x]: [number];
var x = 1;`,
				Options: map[string]any{"destructuredArrayIgnorePattern": "^x$"},
			},
			// JSX factory tracking continues past JSX nodes where no factory is
			// in scope, crediting the first binding that actually resolves.
			{
				Tsx: true,
				Code: `export const outside = <div />;
export function view(React: unknown) { return <span />; }`,
			},
			{
				Tsx: true,
				Code: `import React from 'react';
export const g = <span />;
export const f = function React() { return <div />; };`,
			},
			// JSX inside type/abstract/ambient subtrees still credits the JSX factory
			// even though tsgo's emit-oriented SubtreeFacts omits JSX there.
			{
				Tsx: true,
				Code: `import React from 'react';
declare function k(x: unknown): symbol;
export abstract class C {
  abstract [k(<div />)](): void;
}`,
			},
			{
				Tsx: true,
				Code: `import React from 'react';
declare function k(x: unknown): symbol;
export interface I {
  [k(<div />)]: number;
}`,
			},
			// Parameter-default JSX before body `type React` does not see body
			// declarations, while g(React) resolves its own parameter.
			{
				Tsx: true,
				Code: `export function f(x = <div />) { type React = number; const y: React = 1; return [x, y]; }
export function g(React: unknown) { return <span />; }`,
			},
			// Classic JSX (`jsx: "react"`) emits factory calls at every JSX node
			// in its lexical scope: both inner shadowed parameter and outer import
			// are genuinely used at runtime and must not be removed by autofix.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `import React from './factory.js';
export function renderWith(React: unknown) {
  return <i />;
}
export const root = <div />;`,
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `import React from 'react';
export const outside = <div />;
export function view(React: unknown) { return <span />; }`,
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `import React from './factory.js';
console.log(React);
export const root = <div />;
export function renderWith(React: unknown) {
  return <i />;
}`,
			},
			// Classic JSX skips non-instantiated (type-only) namespaces that
			// TypeScript erases at emit time so the outer factory import stays used.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `import React from './react';
export namespace N {
  namespace React {
    export type Foo = number;
  }
  export const a = <div />;
  export type X = React.Foo;
}`,
			},
			// Per-file `@jsxRuntime classic` switches a `react-jsx` project to
			// classic emit so both shadowed parameter and outer import stay used.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `/** @jsxRuntime classic */
import React from './react';
export function f(React: unknown) {
  return <div />;
}
export const a = <span />;`,
			},
			// Preserved JSX (`jsx: "preserve"`) can be transformed with classic
			// JSX downstream (e.g. esbuild), so hoisted imports and per-file
			// `@jsx` / `@jsxFrag` factories must stay marked used.
			{
				Tsx:     true,
				Options: map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `export const root = <div />;
import React from './factory.js';`,
			},
			{
				Tsx:     true,
				Options: map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `/** @jsx h */
/** @jsxFrag Frag */
import { h, Frag, label } from './factory.js';
export const root = <><div />{label}</>;`,
			},
			// Unparseable `@jsx` directive falls back to compilerOptions / React,
			// matching tsc and keeping required imports intact under autofix.
			{
				Tsx:     true,
				Options: map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
				Code: `/** @jsx - classic note */
import React from 'react';
export const App = () => <div />;`,
			},
			// ConditionalType.FalseType is outside the `infer React` scope, so
			// in classic JSX `<div />` resolves outer `import React` rather than `infer React`.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `import React from 'react';
declare function k(x: unknown): symbol;
export type T<X> = X extends infer React
  ? React
  : { [k(<div />)]: number };`,
			},
			// Function type parameters do not shadow an outer `import React` in classic JSX.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `import React from 'react';
export function f<React>(a: React = <div /> as any) {
  return a;
}`,
			},
			// Inline `/* global React */` and custom `/* global h */` are marked used
			// by unshadowed classic JSX sites.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `/* global React */
export const el = <div />;`,
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react.json",
				Code: `/** @jsx h */
/* global h */
export const el = <div />;`,
			},
			{
				Code:    `export function f(_a: any) { var [_a] = [1]; }`,
				Options: map[string]any{"destructuredArrayIgnorePattern": "^_"},
			},
			// Multi-layer assertion on direct assignment LHS is a read in upstream.
			{
				Code: `export {};
let a: unknown;
((a as number) as any) = 1;
let b: number | null = null;
(b! as number) = 1;
let c: unknown;
(([c] as any) as any) = [1];
let d: unknown;
([d] satisfies any) = [1];`,
			},
			// Inline /* global a */ used in a single-return for-in loop.
			{
				Code: "/* global a */\nexport function f(o: any) { for (a in o) return; }\n",
			},
			// MethodSignature computed key evaluated outside FunctionType scope.
			{
				Code: `const K = 1;
export type Result = (arg: { [((a: typeof K) => 0) as any](K: number): void }) => void;`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Hoisted var in single-return for-in shadowed by block-local type.
			{
				Code: `export function f(obj: Record<string, number>) {
  {
    type key = string;
    for (var key in obj) {
      return true;
    }
  }
  return false;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      3,
					Column:    10,
				}},
			},
			// Bare identifier in single-return for-in shadowed by block-local type.
			{
				Code: `export function f(obj: Record<string, number>) {
  let key: string;
  {
    type key = number;
    for (key in obj) {
      return true;
    }
  }
  return false;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      4,
					Column:    10,
				}},
			},
			// Named function expression shadowing inside function type parameter.
			{
				Code: `const f = 1;
export const g = function f() {
  type T = (x: typeof f) => void;
  return 1 as unknown as T;
};`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    7,
				}},
			},
			// `this` pseudo-parameter in FunctionType with reportUsedIgnorePattern.
			{
				Code: `export type F = (this: any) => void;`,
				Options: map[string]any{
					"argsIgnorePattern":       "^this$",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Line:      1,
					Column:    18,
				}},
			},
			// Nested assertions inside destructuring, destructuring defaults,
			// and for-in/for-of targets remain writes.
			{
				Code: `export {};
let a: unknown;
[((a as number) as any)] = [1];
let b: unknown;
[((b as number) as any) = 1] = [] as any;
let c: unknown;
[(c satisfies number) = 1] = [] as any;
let d: unknown;
for (((d as number) as any) in {}) {}
let e: unknown;
for ((e satisfies number) in {}) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Message:   "'a' is assigned a value but never used.",
						Line:      3,
						Column:    4,
					},
					{
						MessageId: "unusedVar",
						Message:   "'b' is assigned a value but never used.",
						Line:      5,
						Column:    4,
					},
					{
						MessageId: "unusedVar",
						Message:   "'c' is assigned a value but never used.",
						Line:      7,
						Column:    3,
					},
					{
						MessageId: "unusedVar",
						Message:   "'d' is assigned a value but never used.",
						Line:      9,
						Column:    8,
					},
					{
						MessageId: "unusedVar",
						Message:   "'e' is assigned a value but never used.",
						Line:      11,
						Column:    7,
					},
				},
			},
			// Single-return for-in on implicit `arguments` does not credit outer `arguments`.
			{
				FileName:        "for-in-arguments.js",
				TSConfig:        "tsconfig.allow-js.json",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Code: `var arguments = 'outer';
function f(obj) {
  for (arguments in obj) return true;
  return false;
}
f({});`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    5,
				}},
			},
			// Automatic JSX (`react-jsx`) never marks any `React` binding as used.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `import React from 'react';
export const outside = <div />;
export function view(React: unknown) { return <span />; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `export const outside = <div />;
export function view(React: unknown) { return <span />; }`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      3,
						Column:    22,
					},
				},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `export const a = <div />;
const React = 1;
export const b = <span />;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      2,
					Column:    7,
				}},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `export const icon = <div />;
const React = await import('react');`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      2,
					Column:    7,
				}},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `import React from 'react';
export function f() {
  const icon = <div />;
  const React = {};
  return icon;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `export function f() {
  const icon = <div />;
  const React = {};
  return icon;
}`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      4,
						Column:    9,
					},
				},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code:     `export function f(a = <div />, React?: unknown) { return a; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    32,
				}},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `export {};
type React = number;
export const a = <div />;
const React = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      4,
						Column:    7,
					},
				},
			},
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `import React from 'react';
export const f = function React() { return <div />; };
export const g = <span />;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `export const f = function React() { return <div />; };
export const g = <span />;`,
					}},
				}},
			},
			// Primary ambient array destructuring or redeclaration with an
			// initializer still triggers destructuredArrayIgnorePattern, whereas
			// an unused variable with only a secondary ambient redeclaration is
			// not ignored.
			{
				Code: `declare var [x]: [number];
export const result = x;`,
				Options: map[string]any{
					"destructuredArrayIgnorePattern": "^x$",
					"reportUsedIgnorePattern":        true,
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Line:      1,
					Column:    14,
				}},
			},
			{
				Code: `var x = 1;
var [x] = [2];
export const result = x;`,
				Options: map[string]any{
					"destructuredArrayIgnorePattern": "^x$",
					"reportUsedIgnorePattern":        true,
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Line:      2,
					Column:    6,
				}},
			},
			{
				Code: `export {};
var x = 1;
declare var [x]: [number];`,
				Options: map[string]any{
					"destructuredArrayIgnorePattern": "^x$",
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      2,
					Column:    5,
				}},
			},
			// Under automatic JSX (`react-jsx`), JSX inside interface computed
			// keys and outside does not credit either `import React` or `f`'s parameter.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `import React from 'react';
declare function k(x: unknown): symbol;
export function f(React: unknown) {
  interface I { [k(<div />)]: number; }
  const x: I = {} as any;
  return x;
}
export const other = <span />;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `declare function k(x: unknown): symbol;
export function f(React: unknown) {
  interface I { [k(<div />)]: number; }
  const x: I = {} as any;
  return x;
}
export const other = <span />;`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      3,
						Column:    19,
					},
				},
			},
			// Under automatic JSX (`react-jsx`), `g`'s parameter `React` is unused.
			{
				Tsx:      true,
				TSConfig: "tsconfig.react-jsx.json",
				Code: `export function f() {
  type React = number;
  const x: React = 1;
  return [<div />, x];
}
export function g(React: unknown) {
  return <span />;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      6,
					Column:    19,
				}},
			},
			{
				Tsx: true,
				Code: `type React = number;
export const a = <div />;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    6,
				}},
			},
			// Function declaration inside an IIFE's BlockStatement makes the
			// function storable (ESTree BlockStatement ends with 'Statement'),
			// so `a` is used and only `f` is reported.
			{
				Code: `export {};
let a: number;
a = (() => { function f() { return a; } })();`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      3,
					Column:    23,
				}},
			},
		},
	)
}

func TestNoUnusedVarsIndependentJsxFactoryAndFragment(t *testing.T) {
	runTSX := func(t *testing.T, tsconfig string, code string) []rule.RuleDiagnostic {
		t.Helper()
		root := "/virtual-jsx-factory"
		fileName := tspath.ResolvePath(root, "app.tsx")
		fsys := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tspath.ResolvePath(root, "tsconfig.json"): tsconfig,
			tspath.ResolvePath(root, "ui.ts"):         "export interface h { key: string } export const React = { Fragment: 0 };",
			fileName:                                  code,
		})
		host := hostfs.CreateCompilerHost(root, fsys)
		cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(cp)
		var diags []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: prog,
			File:    fileName,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoUnusedVarsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnusedVarsRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
			},
		})
		return diags
	}

	t.Run("the default fragment namespace is independent of a file factory", func(t *testing.T) {
		config := `{"compilerOptions":{"jsx":"preserve","module":"esnext","noLib":true},"files":["app.tsx"]}`
		code := "/** @jsx make */\nimport type {React} from './ui';\ndeclare function make(): void;\nexport const view = <></>;"
		if diags := runTSX(t, config, code); len(diags) != 0 {
			t.Fatalf("the checker credits React on the opening fragment, got %#v", diags)
		}
	})

	t.Run("a type-only interface cannot be a JSX factory", func(t *testing.T) {
		config := `{"compilerOptions":{"jsx":"preserve","module":"esnext","noLib":true},"files":["app.tsx"]}`
		code := "/** @jsx h */\nimport type {h} from './ui';\nexport const view = <box />;"
		if diags := runTSX(t, config, code); len(diags) != 1 {
			t.Fatalf("expected an unused import, got %#v", diags)
		}
	})

	t.Run("shared root name for jsxFactory and jsxFragmentFactory tracks classic and ignores stale options in react-jsx", func(t *testing.T) {
		code := `import preact from 'preact';
export const el = <div />;
export function f(preact: unknown) {
  return <></>;
}
`
		classicTsconfig := `{"compilerOptions":{"jsx":"react","jsxFactory":"preact.h","jsxFragmentFactory":"preact.Fragment","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, classicTsconfig, code); len(diags) != 0 {
			t.Fatalf("classic expected 0 diagnostics, got %#v", diags)
		}

		autoTsconfig := `{"compilerOptions":{"jsx":"react-jsx","jsxFactory":"preact.h","jsxFragmentFactory":"preact.Fragment","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, autoTsconfig, code); len(diags) != 2 {
			t.Fatalf("react-jsx expected 2 unused preact diagnostics, got %#v", diags)
		}
	})

	t.Run("exported outer factory still allows inner fragment binding in classic and reports it in react-jsx", func(t *testing.T) {
		code := `export var React: any;
const el = <div />;
function f(React: unknown) {
  return <></>;
}
void [el, f];
`
		classicTsconfig := `{"compilerOptions":{"jsx":"react","jsxFactory":"React.createElement","jsxFragmentFactory":"React.Fragment","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, classicTsconfig, code); len(diags) != 0 {
			t.Fatalf("classic expected 0 diagnostics, got %#v", diags)
		}

		autoTsconfig := `{"compilerOptions":{"jsx":"react-jsx","jsxFactory":"React.createElement","jsxFragmentFactory":"React.Fragment","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, autoTsconfig, code); len(diags) != 1 {
			t.Fatalf("react-jsx expected 1 unused parameter React diagnostic, got %#v", diags)
		}
	})

	t.Run("inline global JSX factory stays unused when shadowed or under react-jsx", func(t *testing.T) {
		shadowed := `/* global React */
export function f(React: unknown) {
  return <div />;
}
`
		classicTsconfig := `{"compilerOptions":{"jsx":"react","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, classicTsconfig, shadowed); len(diags) != 1 {
			t.Fatalf("classic shadowed inline global expected 1 diagnostic, got %#v", diags)
		}

		autoCode := `/* global React */
export const el = <div />;
`
		autoTsconfig := `{"compilerOptions":{"jsx":"react-jsx","noLib":true},"files":["app.tsx"]}`
		if diags := runTSX(t, autoTsconfig, autoCode); len(diags) != 1 {
			t.Fatalf("react-jsx inline global expected 1 diagnostic, got %#v", diags)
		}
	})

	t.Run("fragment inside JSX type argument credits jsxFragmentFactory", func(t *testing.T) {
		tsconfig := `{"compilerOptions":{"jsx":"react","jsxFactory":"React.createElement","jsxFragmentFactory":"Fragment","noLib":true},"files":["app.tsx"]}`
		code := `import React, { Fragment } from 'react';
declare function k(x: unknown): symbol;
declare function Comp<T>(): null;
export const el = <Comp<{ [k(<></>)]: number }> />;
`
		diags := runTSX(t, tsconfig, code)
		if len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'T'") {
			t.Fatalf("expected only unused type parameter T, got %#v", diags)
		}
	})

	t.Run("classic JSX honors compilerOptions.reactNamespace", func(t *testing.T) {
		tsconfig := `{"compilerOptions":{"jsx":"react","reactNamespace":"CustomNS","noLib":true},"files":["app.tsx"]}`
		code := `import CustomNS from './custom-ns';
export const a = <div />;
export const b = <></>;
`
		if diags := runTSX(t, tsconfig, code); len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics, got %#v", diags)
		}
	})

	t.Run("classic JSX with custom jsxFactory and no jsxFragmentFactory keeps default React.Fragment import", func(t *testing.T) {
		tsconfig := `{"compilerOptions":{"jsx":"react","jsxFactory":"h","noLib":true},"files":["app.tsx"]}`
		code := `import React from 'react';
import { h } from 'preact';
export const a = <></>;
`
		if diags := runTSX(t, tsconfig, code); len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics, got %#v", diags)
		}
	})

	t.Run("syntax-only lint cannot rule out a type-only factory namespace", func(t *testing.T) {
		for _, code := range []string{
			"import type * as React from './ui';\nexport const view = <box />;",
			"/** @jsx h */\nimport type * as h from './ui';\nexport const view = <box />;",
		} {
			if diags := lintSyntaxOnlyTSX(t, code); len(diags) != 0 {
				t.Fatalf("unexpected unused JSX namespace in %s: %#v", code, diags)
			}
		}
	})

	t.Run("syntax-only lint honors @jsxRuntime classic with @jsx and @jsxFrag pragmas", func(t *testing.T) {
		diags := lintSyntaxOnlyTSX(t, `/** @jsxRuntime classic */
/** @jsx h */
/** @jsxFrag Frag */
import { h, Frag, label } from './factory.js';
export const root = <><div />{label}</>;
`)
		if len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics in syntax-only @jsx/@jsxFrag file, got %#v", diags)
		}
	})

	// Without a tsconfig, `jsxFactory` / `jsxFragmentFactory` are unknown. The
	// rule still reports like typescript-eslint's default `jsxPragma`, but an
	// import that the JSX may need as an unknown factory is only offered as a
	// suggestion and never swept into another binding's whole-import fix.
	t.Run("syntax-only lint downgrades import autofix when the JSX factory is unknown", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
		}{
			{"no pragma", "import { h } from './factory.js';\nexport const root = <div />;\n"},
			{"@jsx without @jsxFrag in a file with fragments", "/** @jsx h */\nimport { h, Fragment } from './factory.js';\nexport const root = <></>;\n"},
			{"unparseable @jsx falls back to the configured factory", "/** @jsx h-make */\n/** @jsxFrag Frag */\nimport { h, Frag } from './factory.js';\nexport const root = <></>;\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				diags := lintSyntaxOnlyTSX(t, tc.code)
				if len(diags) != 1 {
					t.Fatalf("expected 1 diagnostic, got %#v", diags)
				}
				if diags[0].FixesPtr != nil {
					t.Fatalf("expected no autofix, got %#v", *diags[0].FixesPtr)
				}
				if diags[0].Suggestions == nil || len(*diags[0].Suggestions) != 1 {
					t.Fatalf("expected a removal suggestion, got %#v", diags[0].Suggestions)
				}
			})
		}
	})

	t.Run("syntax-only import autofix output keeps possible JSX factories and pragmas", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want string
		}{
			{
				name: "a type alias can supply JSX types when the factory is unknown",
				code: "import { h, type Props } from './factory.js';\nexport const root = <div />;\n",
				want: "import { h, type Props } from './factory.js';\nexport const root = <div />;\n",
			},
			{
				name: "a type-only alias may be the unknown fragment factory",
				code: "/** @jsx h */\nimport { Frag, type Props } from './factory.js';\nexport const root = <></>;\n",
				want: "/** @jsx h */\nimport { Frag, type Props } from './factory.js';\nexport const root = <></>;\n",
			},
			{
				name: "known factories allow a partial import fix",
				code: "/** @jsx h */\n/** @jsxFrag Frag */\nimport { Frag, type Props } from './factory.js';\nexport const root = <></>;\n",
				want: "/** @jsx h */\n/** @jsxFrag Frag */\nimport { Frag } from './factory.js';\nexport const root = <></>;\n",
			},
			{
				name: "whole-import removal starts at the import keyword",
				code: "/** @jsx h */\nimport type { Props } from './factory.js';\nimport { h } from './factory.js';\nexport const root = <div />;\n",
				want: "/** @jsx h */\nimport { h } from './factory.js';\nexport const root = <div />;\n",
			},
			{
				name: "@jsx is enough for files without fragments",
				code: "/** @jsx h */\nimport { h } from './factory.js';\nimport { spare } from './spare.js';\nexport const root = <div />;\n",
				want: "/** @jsx h */\nimport { h } from './factory.js';\nexport const root = <div />;\n",
			},
			{
				name: "@jsxRuntime automatic knows no factory is required and autofixes unused React",
				code: "/** @jsxRuntime automatic */\nimport React from 'react';\nexport const root = <><div /></>;\n",
				want: "/** @jsxRuntime automatic */\nexport const root = <><div /></>;\n",
			},
			{
				name: "@ts-expect-error targeting the import withholds the fix",
				code: "// @ts-expect-error The declarations lack this older API.\nimport type { Obsolete } from './factory.js';\nexport const root = 'ok';\n",
				want: "// @ts-expect-error The declarations lack this older API.\nimport type { Obsolete } from './factory.js';\nexport const root = 'ok';\n",
			},
			{
				name: "@ts-ignore targeting the import withholds the fix so it does not shift",
				code: "// @ts-ignore The package omits this type.\nimport type { Obsolete } from './factory.js';\nexport const root: number = 'bad';\n",
				want: "// @ts-ignore The package omits this type.\nimport type { Obsolete } from './factory.js';\nexport const root: number = 'bad';\n",
			},
			{
				name: "block @ts-expect-error on the import line protects the following line",
				code: "/* @ts-expect-error */ import type {\n  Obsolete,\n} from './factory.js';\nexport const root = 'ok';\n",
				want: "/* @ts-expect-error */ import type {\n  Obsolete,\n} from './factory.js';\nexport const root = 'ok';\n",
			},
			{
				name: "directive inside named imports does not block removing an unused default import",
				code: "import unusedDefault, {\n  // @ts-expect-error\n  used,\n} from './m.js';\nexport const x = used;\n",
				want: "import  {\n  // @ts-expect-error\n  used,\n} from './m.js';\nexport const x = used;\n",
			},
			{
				name: "@ts-expect-error above a multiline import type withholds removing its default binding",
				code: "// @ts-expect-error Type-only imports cannot combine a default and named bindings.\nimport type\n  UnusedDefault, { Props } from './factory.js';\nexport type Public = Props;\n",
				want: "// @ts-expect-error Type-only imports cannot combine a default and named bindings.\nimport type\n  UnusedDefault, { Props } from './factory.js';\nexport type Public = Props;\n",
			},
			{
				name: "@ts-expect-error above a multiline import defer withholds removing its default binding",
				code: "// @ts-expect-error Deferred imports cannot combine a default and namespace binding.\nimport defer\n  UnusedDefault, * as ns from './factory.js';\nexport const x = ns;\n",
				want: "// @ts-expect-error Deferred imports cannot combine a default and namespace binding.\nimport defer\n  UnusedDefault, * as ns from './factory.js';\nexport const x = ns;\n",
			},
			{
				name: "@ts-expect-error targeting a multi-binding import withholds every fix",
				code: "// @ts-expect-error\nimport { Obsolete, gone, kept } from './m.js';\nexport const x = kept;\n",
				want: "// @ts-expect-error\nimport { Obsolete, gone, kept } from './m.js';\nexport const x = kept;\n",
			},
			{
				name: "@ts-expect-error inside a removed named-bindings range withholds the fix",
				code: "import make, {\n  spare,\n  // @ts-expect-error This dependency ships without type declarations.\n} from './legacy.mjs';\nexport const root = make();\n",
				want: "import make, {\n  spare,\n  // @ts-expect-error This dependency ships without type declarations.\n} from './legacy.mjs';\nexport const root = make();\n",
			},
			{
				name: "@ts-ignore inside a removed named-bindings range withholds the fix",
				code: "import make, {\n  spare,\n  // @ts-ignore\n} from './legacy.mjs';\nexport const root = make();\n",
				want: "import make, {\n  spare,\n  // @ts-ignore\n} from './legacy.mjs';\nexport const root = make();\n",
			},
			{
				name: "@ts-expect-error above two specifiers on one line protects the trailing specifier",
				code: "import {\n  // @ts-expect-error\n  Props, Obsolete,\n} from './factory.js';\nexport const x = Props;\n",
				want: "import {\n  // @ts-expect-error\n  Props, Obsolete,\n} from './factory.js';\nexport const x = Props;\n",
			},
			{
				name: "@ts-expect-error above a multiline import withholds whole-import removal",
				code: "// @ts-expect-error\nimport {\n  Obsolete,\n} from './factory.js';\nexport const root = 'ok';\n",
				want: "// @ts-expect-error\nimport {\n  Obsolete,\n} from './factory.js';\nexport const root = 'ok';\n",
			},
			{
				name: "@ts-expect-error on an earlier statement does not withhold the fix",
				code: "// @ts-expect-error\nexport const y: number = 'x';\nimport { gone } from './m.js';\n",
				want: "// @ts-expect-error\nexport const y: number = 'x';\n",
			},
			{
				name: "@ts-expect-error on the following line does not withhold the fix",
				code: "import { gone } from './m.js';\n// @ts-expect-error\nexport const y: number = 'x';\n",
				want: "// @ts-expect-error\nexport const y: number = 'x';\n",
			},
			{
				name: "no JSX",
				code: "import { h } from './factory.js';\nexport const root = 1;\n",
				want: "export const root = 1;\n",
			},
			{
				name: "kept default import drops the emptied named bindings",
				code: "import D, { a, b } from 'm';\nexport const x = D;\n",
				want: "import D from 'm';\nexport const x = D;\n",
			},
			{
				name: "kept default import drops an unused namespace import",
				code: "import D, * as NS from 'm';\nexport const x = D;\n",
				want: "import D from 'm';\nexport const x = D;\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := fixSyntaxOnlyTSX(t, tc.code); got != tc.want {
					t.Fatalf("fixed output:\n%s\nwant:\n%s", got, tc.want)
				}
			})
		}
	})
}

// fixSyntaxOnlyTSX applies lintSyntaxOnlyTSX autofixes until none remain, as
// `rslint --fix` does.
func fixSyntaxOnlyTSX(t *testing.T, code string) string {
	t.Helper()
	for range 10 {
		fixed, _, ok := engine.ApplyRuleFixes(code, lintSyntaxOnlyTSX(t, code))
		if !ok {
			break
		}
		code = fixed
	}
	return code
}

// lintSyntaxOnlyTSX lints app.tsx through a tsconfig-less source-only Program,
// as `parserOptions.project: false` does, with import autofix removal enabled.
func lintSyntaxOnlyTSX(t *testing.T, code string) []rule.RuleDiagnostic {
	return lintSyntaxOnlyTSXWithSettings(t, code, nil)
}

func lintSyntaxOnlyTSXWithSettings(t *testing.T, code string, settings map[string]any) []rule.RuleDiagnostic {
	t.Helper()
	root := "/virtual-syntax-only-jsx"
	fileName := tspath.ResolvePath(root, "app.tsx")
	fsys := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{fileName: code})
	host := hostfs.CreateCompilerHost(root, fsys)
	prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileName},
		Host:            host,
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	var diags []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: prog,
		File:    fileName,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:        NoUnusedVarsRule.Name,
				Severity:    rule.SeverityError,
				Environment: &rule.RuleEnvironment{Settings: settings},
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnusedVarsRule.Run(ctx, []any{map[string]any{
						"enableAutofixRemoval": map[string]any{"imports": true},
					}})
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
		},
	})
	return diags
}

func TestNoUnusedVarsSyntaxOnlyReactSettings(t *testing.T) {
	// Without a tsconfig (`Configured == false`), TypeScript's real JSX mode,
	// factory, namespace, and module detection are unknown. Lint-only
	// `settings.react` drives diagnostics while withholding `--fix` (offering a
	// suggestion) on any binding that an unseen tsconfig may still require.
	for _, tc := range []struct {
		name     string
		code     string
		settings map[string]any
	}{
		{
			name:     "settings.react.runtime automatic with sole import",
			code:     "import React from 'react';\nconsole.log(<div />);\n",
			settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			name:     "settings.react.runtime automatic with export still withholds React autofix",
			code:     "import * as React from './factory.js';\nexport const view = <box />;\n",
			settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			name:     "settings.react.runtime automatic withholds type-only React namespace autofix",
			code:     "import type * as React from './factory.js';\nexport const view = <box />;\n",
			settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			name:     "a type-only alias may provide a custom factory's JSX namespace",
			code:     "import type { Local } from './factory.js';\nexport const view = <box />;\n",
			settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			name:     "settings.react.pragma h with sole unused import",
			code:     "import { unused } from './dep.js';\nconsole.log(<box />);\n",
			settings: map[string]any{"react": map[string]any{"pragma": "h"}},
		},
		{
			name:     "settings.react.pragma h with export still withholds unknown value import",
			code:     "import { unused } from './dep.js';\nexport const view = <box />;\n",
			settings: map[string]any{"react": map[string]any{"pragma": "h"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diags := lintSyntaxOnlyTSXWithSettings(t, tc.code, tc.settings)
			if len(diags) != 1 {
				t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diags), diags)
			}
			if len(diags[0].Fixes()) != 0 {
				t.Fatalf("expected autofix to be withheld in syntax-only mode, got %+v", diags[0].Fixes())
			}
			if diags[0].Suggestions == nil || len(*diags[0].Suggestions) != 1 {
				t.Fatalf("expected 1 suggestion, got %+v", diags[0].Suggestions)
			}
		})
	}

	// A file factory rules out unrelated type namespaces. A surviving export
	// or explicit classic runtime also rules out losing the module marker.
	for _, tc := range []struct {
		name     string
		code     string
		settings map[string]any
	}{
		{
			name:     "unrelated import type autofixes with known factory and surviving export",
			code:     "/** @jsx h */\nimport type { Props } from './dep.js';\nexport const view = <box />;\n",
			settings: map[string]any{"react": map[string]any{"pragma": "h"}},
		},
		{
			name:     "@jsxRuntime classic and @jsx override unseen react-jsx tsconfig",
			code:     "/** @jsxRuntime classic */\n/** @jsx h */\nimport { unused } from './dep.js';\nconsole.log(<box />);\n",
			settings: map[string]any{"react": map[string]any{"pragma": "h"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diags := lintSyntaxOnlyTSXWithSettings(t, tc.code, tc.settings)
			if len(diags) != 1 {
				t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diags), diags)
			}
			if len(diags[0].Fixes()) == 0 {
				t.Fatalf("expected autofix to be applied, got none: %+v", diags[0])
			}
		})
	}
}
