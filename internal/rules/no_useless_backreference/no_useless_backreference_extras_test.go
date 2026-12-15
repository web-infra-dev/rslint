package no_useless_backreference

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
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
		// A later call can run before a read on the next iteration or invocation.
		{Code: `declare function update(list: string[]): void;
const patterns = ["\\1(a)"];
for (let i = 0; i < 2; i++) {
  RegExp(patterns[0]);
  update(patterns);
}`},
		{Code: `declare function update(list: string[]): void;
const patterns = ["\\1(a)"];
function check() {
  RegExp(patterns[0]);
  update(patterns);
}`},
		// A computed key may call its own alias before the assignment.
		{Code: `const methods: Record<string, () => string> = { default: () => "a" };
var pick: (() => string) | undefined = methods[pick?.() ?? "default"];
pick = () => "(a)\\1";
RegExp(pick());`},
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

func TestRegExpConstructorPatternResolution(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/constructor_patterns.txtar")
	root := tspath.NormalizePath(archive.Materialize(t, ""))
	fs := bundled.WrapFS(osvfs.FS())
	program, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)
	sourceOnly, err := lintprogram.NewFromBoundSources(program, program.SourceFiles())
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name    string
		file    string
		program *lintprogram.Program
		want    []string
	}{
		{"imported constructor", "imported.ts", typed, []string{"regexpFactory(bad)"}},
		{"merged namespace and global", "merged.ts", typed, []string{"RegExp(invalid)", "RegExp(local)"}},
		{"source-only namespace", "merged.ts", sourceOnly, []string{"RegExp(local)"}},
		{"typed mutation", "local.ts", typed, []string{"RegExp(patterns[0])", "RegExp(stable[0])"}},
		{"source-only mutation", "local.ts", sourceOnly, []string{"RegExp(patterns[0])", "RegExp(stable[0])"}},
		{"typed snapshots", "snapshots.ts", typed, []string{"RegExp(first)", "RegExp(saved)"}},
		{"source-only snapshots", "snapshots.ts", sourceOnly, []string{"RegExp(first)", "RegExp(saved)"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := tspath.ResolvePath(root, test.file)
			got := lintConstructorPatterns(t, test.program, file)
			if !slices.Equal(got, test.want) {
				t.Fatalf("forward reports on %q, want %q", got, test.want)
			}
		})
	}
}

func lintConstructorPatterns(t testing.TB, program *lintprogram.Program, file string) []string {
	source := program.GetSourceFile(file).Text()
	var got []string
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: program,
		Files:   []string{file},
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
			if diagnostic.Message.Id != "forward" {
				t.Errorf("unexpected diagnostic %s", diagnostic.Message.Id)
			}
			r := diagnostic.Range
			got = append(got, source[r.Pos():r.End()])
		},
	})
	return got
}

func BenchmarkNoUselessBackreference(b *testing.B) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	run := func(b *testing.B, code string) {
		program, file, err := helper.CreateTestProgram(code, "calls.ts", "tsconfig.json")
		if err != nil {
			b.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(program)
		name := file.FileName().AsString()
		if got := lintConstructorPatterns(b, typed, name); len(got) != 0 {
			b.Fatalf("unexpected reports on %q", got)
		}
		b.ReportAllocs()
		for b.Loop() {
			lintConstructorPatterns(b, typed, name)
		}
	}
	b.Run("Ordinary", func(b *testing.B) {
		run(b, "declare function emit(s: string): void; const sep = '\\n'; declare const value: string;\n"+
			strings.Repeat("emit(value);\n", 256))
	})
	b.Run("RegExp", func(b *testing.B) {
		run(b, `const group = "(a)"; new RegExp(group + "\\1");`)
	})
	for _, size := range []int{128, 256, 512} {
		b.Run(fmt.Sprintf("Index%d", size), func(b *testing.B) {
			var code strings.Builder
			code.WriteString("declare function emit(s: string): void; const labels = [")
			for i := range size {
				fmt.Fprintf(&code, "'label%d\\n',", i)
			}
			code.WriteString("];\n")
			for i := range size {
				fmt.Fprintf(&code, "emit(labels[%d]);\n", i)
			}
			run(b, code.String())
		})
	}
}
