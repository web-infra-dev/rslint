package no_useless_backreference

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUselessBackreferenceExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessBackreferenceRule, []rule_tester.ValidTestCase{
		// Evaluating the computed method first must not hide the array mutation.
		{Code: `const method = ["reverse"];
const patterns = ["\\1(a)", "(a)"];
RegExp(method[0]);
patterns[method[0]]();
RegExp(patterns[0]);`},
		// Reassigned let bindings must not fold to their initial backreference string.
		{Code: `let pattern = "\\1(a)";
pattern = "(a)\\1";
RegExp(pattern);`},
		// Reassigned let binding with non-literal initializer must not report.
		{Code: `let pattern = "\\1" + "(a)";
pattern = "(a)\\1";
RegExp(pattern);`},
		// Ordinary calls with non-literal, non-backreference arguments must stay silent.
		{Code: `declare function fn(x: unknown): void;
declare function getVal(): string;
const obj = { a: "\\1(a)" };
const plain = "hello";
let dyn = getVal();
fn(obj);
fn(plain);
fn(dyn);
fn(getVal());
fn(...[plain]);`},
		// Spread of an array literal is not unpacked into the first RegExp argument.
		{Code: `RegExp(...["\\1(a)"]);`},
		// Member calls other than `.RegExp` with backreference strings are not RegExp constructors.
		{Code: `declare const helper: { compile(p: string): void };
helper.compile("\\1(a)");
helper["compile"]("\\1(a)");`},
		// Non-identifier object on `.RegExp` access is not a global RegExp constructor.
		{Code: `declare function getGlobal(): typeof globalThis;
getGlobal().RegExp("\\1(a)");`},
		// Regex literal wrapped in a type assertion is checked once as a literal, not again as a constructor arg.
		{Code: `RegExp(/(a)\1/ as unknown as RegExp);`},
	}, []rule_tester.InvalidTestCase{
		// Unwritten let binding still folds to its initial backreference pattern.
		{
			Code: `let pattern = "\\1(a)";
RegExp(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 2, Column: 1},
			},
		},
		// Unwritten let binding with computed initializer still folds and reports.
		{
			Code: `const prefix = "\\1";
let pattern = prefix + "(a)";
new RegExp(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		// Type-asserted string literal argument still reports.
		{
			Code: `RegExp("\\1(a)" as string);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 1, Column: 1},
			},
		},
		// Regex literal wrapped in a type assertion still reports at the literal itself.
		{
			Code: `RegExp(/\1(a)/ as unknown as RegExp);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 1, Column: 8},
			},
		},
		// Static element access on globalThis with evaluated variable pattern still reports.
		{
			Code: `const pattern = "\\1" + "(a)";
globalThis["RegExp"](pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 2, Column: 1},
			},
		},
		// TypeScript RegExpConstructor alias with evaluated variable pattern still reports.
		{
			Code: `declare const factory: RegExpConstructor;
const pattern = "\\1" + "(a)";
factory(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
	})
}

func TestImportedRegExpConstructorAliasWithEvaluatedPattern(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	helperPath := tspath.ResolvePath(rootDir.Dir, "foo.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		filePath: `import { regexpFactory, ordinaryFn } from "./foo";
const bad = "\\1" + "(a)";
const ok = "(a)\\1";
declare function dynamicValue(): string;
ordinaryFn(dynamicValue());
ordinaryFn(bad);
regexpFactory(ok);
regexpFactory(dynamicValue());
regexpFactory(bad);`,
		helperPath: `export const regexpFactory = RegExp;
export function ordinaryFn(x: string): string { return x; }`,
	})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatal("file.ts was not loaded")
	}

	var diagnostics []rule.RuleDiagnostic
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: lintprogram.NewFromCompiler(program),
		Files:   []string{sourceFile.FileName().AsString()},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoUselessBackreferenceRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUselessBackreferenceRule.Run(ctx, nil)
				},
			}}
		},
		OnDiagnostic: func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		},
	})
	if len(diagnostics) != 1 || diagnostics[0].Message.Id != "forward" {
		t.Fatalf("diagnostics = %#v; want one forward report on regexpFactory(bad)", diagnostics)
	}
	line := strings.Count(sourceFile.Text()[:diagnostics[0].Range.Pos()], "\n") + 1
	if line != 9 {
		t.Fatalf("diagnostic reported on line %d, want line 9 (regexpFactory(bad))", line)
	}
}
