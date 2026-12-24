// no_unsafe_enum_comparison_extras_test.go covers rslint-specific edge cases.
// Migrated upstream cases live in no_unsafe_enum_comparison_upstream_test.go.
package no_unsafe_enum_comparison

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

func TestNoUnsafeEnumComparisonExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		{
			// Non-enum literal/expression syntactic skips and multi-case switch cache.
			Code: `
declare const value: string | number | boolean | null | undefined;
typeof value === 'string';
1 === 2;
'a' === 'b';
value === null;
null === value;
value === true;
false === value;
value === 0n;
value === /re/;
value === [];
value === {};
value === (() => {});
value === void 0;
switch (value) {
  case 'a':
  case 'b':
  case 'c':
  case 1:
  case 2:
  case true:
  case false:
  case null:
    break;
}
`,
		},
		{
			// Template expressions produce string/string-literal types, never enum literals.
			Code: `
enum Str {
  A = 'a',
}
declare const s: Str;
declare const plain: string;
plain === ` + "`${s}`" + `;
`,
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeEnumComparisonRule, valid, []rule_tester.InvalidTestCase{
		{
			Code: `
enum Num {
  A = 1,
}
declare const num: Num;
num === (1);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum Num {
  A = 1,
}
declare const num: Num;
((1)) === num;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			// Sequence expressions still produce the diagnostic without
			// offering a replacement that could discard an operand.
			Code: `
enum Num {
  A = 2,
}
declare const num: Num;
num === (1, 2);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum Num {
  A = 2,
}
declare const num: Num;
num === 'ab'.length;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum Num {
  A = 1,
}
declare const num: Num;
num === 'ab'.indexOf('b');
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			// NaN is not equal to itself and must not produce a replacement.
			Code: `
enum Num {
  A = 0 / 0,
}
declare const num: Num;
num === 0 / 0;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum ComputedKey {
  ['test-key' /* with comment */] = 1,
}
declare const computedKey: ComputedKey;
computedKey === 1;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum ComputedKey {
  [` + "`" + `test-key` + "`" + ` /* with comment */] = 1,
}
declare const computedKey: ComputedKey;
computedKey === 1;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			Code: `
enum ComputedKey {
  [` + "`" + `test-
  key` + "`" + ` /* with comment */] = 1,
}
declare const computedKey: ComputedKey;
computedKey === 1;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "mismatchedCondition",
			}},
		},
		{
			// Shadowed `undefined` identifier can carry an enum type and must never be skipped.
			Code: `
enum Num {
  A = 1,
}
function test() {
  const undefined = Num.A;
  undefined === 1;
  1 === undefined;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "mismatchedCondition", Line: 7},
				{MessageId: "mismatchedCondition", Line: 8},
			},
		},
		{
			// Nested switches with many cases cache discriminants per CaseBlock without
			// cross-contaminating outer non-enum switches and inner enum switches.
			Code: `
enum Num {
  A = 1,
  B = 2,
}
declare const plain: number;
declare const num: Num;
switch (plain) {
  case 1:
  case 2:
    switch (num) {
      case Num.A:
        break;
      case 2:
        break;
      case 3:
        break;
    }
    break;
  case 3:
  case Num.B:
    break;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "mismatchedCase", Line: 14},
				{MessageId: "mismatchedCase", Line: 16},
				{MessageId: "mismatchedCase", Line: 21},
			},
		},
		{
			// Enum compared to a template expression still reports.
			Code: `
enum Str {
  A = 'a',
}
declare const s: Str;
s === ` + "`${'a'}`" + `;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "mismatchedCondition", Line: 6},
			},
		},
	})
}

func TestNoUnsafeEnumComparisonDoesNotOfferUnsafeSuggestions(t *testing.T) {
	tests := []struct {
		name   string
		files  map[string]string
		target string
	}{
		{
			name: "plain literal",
			files: map[string]string{
				"use.ts": `enum E { A = 1 }
const value = 1 as E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "computed member declared in another file",
			files: map[string]string{
				"enum.ts": strings.Repeat("// padding\n", 100) + `export enum E { ['x'] = 1 }`,
				"use.ts": `import { E } from './enum.js';
const value = 1 as E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "aliased import",
			files: map[string]string{
				"enum.ts": `export enum Original { A = 1 }`,
				"use.ts": `import { Original as Alias } from './enum.js';
const value = 1 as Alias;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "namespace import",
			files: map[string]string{
				"enum.ts": `export enum E { A = 1 }`,
				"use.ts": `import * as N from './enum.js';
const value = 1 as N.E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "type-only import",
			files: map[string]string{
				"enum.ts": `export enum E { A = 1 }`,
				"use.ts": `import type { E } from './enum.js';
declare const value: E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "escaped string member",
			files: map[string]string{
				"use.ts": `enum E { 'a\\b' = 1 }
const value = 1 as E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "assignment result",
			files: map[string]string{
				"use.ts": `enum E { A = 1 }
declare const value: E;
let written = 0;
value === (written = 1);`,
			},
			target: "use.ts",
		},
		{
			name: "sequence with call",
			files: map[string]string{
				"use.ts": `enum E { A = 1 }
declare const value: E;
declare function log(): void;
value === (log(), 1);`,
			},
			target: "use.ts",
		},
		{
			name: "mutated enum object",
			files: map[string]string{
				"use.ts": `enum E { A = 1 }
(E as any).A = 2;
const value = 1 as E;
value === 1;`,
			},
			target: "use.ts",
		},
		{
			name: "cyclic initialization",
			files: map[string]string{
				"enum.ts": `import './use.js';
export enum E { A = 1 }`,
				"use.ts": `import { E } from './enum.js';
const value = 1 as E;
value === 1;`,
			},
			target: "use.ts",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := lintNoUnsafeEnumComparisonFiles(t, tt.files, tt.target)
			if len(diagnostics) != 1 {
				t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
			}
			if diagnostics[0].Suggestions != nil {
				t.Fatalf("suggestions = %#v, want nil", *diagnostics[0].Suggestions)
			}
		})
	}
}

func TestNoUnsafeEnumComparisonJSDocCasts(t *testing.T) {
	// JS JSDoc @type casts wrap literal expressions in ParenthesizedExpression;
	// syntactic non-enum skips must NOT unwrap parentheses before checking.
	diagnostics := lintNoUnsafeEnumComparisonFilesWithConfig(t, "tsconfig.allowJs.json", map[string]string{
		"enum.ts": `export enum Num { A = 1, B = 2 }`,
		"use.js": `/** @typedef {import('./enum').Num} Num */
/** @type {number} */
const plain = 1;
/** @type {Num} */ (0) === 1;
1 === /** @type {Num} */ (0);
switch (plain) {
  case /** @type {Num} */ (0):
    break;
}
switch (/** @type {Num} */ (0)) {
  case 1:
    break;
}
`,
	}, "use.js")
	want := []string{"mismatchedCondition", "mismatchedCondition", "mismatchedCase", "mismatchedCase"}
	if len(diagnostics) != len(want) {
		t.Fatalf("diagnostics = %d (%+v), want %d", len(diagnostics), diagnostics, len(want))
	}
	for i, wantID := range want {
		if diagnostics[i].Message.Id != wantID {
			t.Fatalf("diagnostics[%d].Message.Id = %q, want %q", i, diagnostics[i].Message.Id, wantID)
		}
	}
}

func lintNoUnsafeEnumComparisonFiles(t testing.TB, files map[string]string, target string) []rule.RuleDiagnostic {
	return lintNoUnsafeEnumComparisonFilesWithConfig(t, "tsconfig.json", files, target)
}

func lintNoUnsafeEnumComparisonFilesWithConfig(t testing.TB, tsconfig string, files map[string]string, target string) []rule.RuleDiagnostic {
	t.Helper()
	root := fixtures.GetRootDir()
	overlay := make(map[string]string, len(files))
	for name, code := range files {
		overlay[tspath.ResolvePath(root.Dir, name)] = code
	}
	fs := hostfs.NewOverlayVFS(root.FS, overlay)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, tsconfig, hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatalf("create program: %v", err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root.Dir, target)))
	if sourceFile == nil {
		t.Fatalf("missing target %q", target)
	}

	var diagnostics []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(compilerProgram),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoUnsafeEnumComparisonRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnsafeEnumComparisonRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandSuggestion,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	return diagnostics
}

func BenchmarkNoUnsafeEnumComparison(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
export function exercise(s: string, n: number): number {
  let count = 0;
`)
	for i := range 200 {
		fmt.Fprintf(&sb, "  if (s === 'k%d' || n < %d || typeof s === 'string') { count++; }\n", i, i)
	}
	sb.WriteString("  switch (s) {\n")
	for i := range 100 {
		fmt.Fprintf(&sb, "    case 'c%d': count += %d; break;\n", i, i)
	}
	sb.WriteString("  }\n  return count;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unsafe_enum_comparison.ts")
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
				Name:             NoUnsafeEnumComparisonRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnsafeEnumComparisonRule.Run(ctx, nil)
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
