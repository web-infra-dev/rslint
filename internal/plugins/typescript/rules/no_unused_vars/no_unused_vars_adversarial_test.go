package no_unused_vars

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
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
			linter.LintSingleFile(linter.LintSingleFileOptions{
				Program:         lintprogram.NewFromCompiler(compilerProg),
				File:            compilerSF.FileName(),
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
			fs := utils.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
			host := utils.CreateCompilerHost(rootDir.Dir, fs)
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
			linter.LintSingleFile(linter.LintSingleFileOptions{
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
