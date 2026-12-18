package no_useless_backreference

import (
	"slices"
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
		// Duplicate astral/surrogate-pair key overwritten with a safe pattern must not report.
		{Code: "const patterns = { \"😀\": \"\\\\1(a)\", \"\\uD83D\\\n\\uDE00\": \"safe\" };\nRegExp(patterns[\"😀\"]);"},
		// Class computed property names evaluate before static field initializers and static blocks.
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  [update(p)]() {}
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static {
    RegExp(p[0]);
  }
  [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static {
    const snap = p[0];
    RegExp(snap);
  }
  [update(p)] = 1;
}`},
		// Static initializer constructing the class runs later instance field initializers.
		{Code: `declare function update(list: string[]): unknown;
const p = ["\\1(a)"];
class C {
  static first = new C();
  static second = RegExp(p[0]);
  y = update(p);
}`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static first = new C();
  static second = unknown(holder);
  y = Object.assign(holder, { methods });
}
RegExp(p[0]);`},
		// Escape transfer in a later computed member name runs before static field calls.
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(holder.methods = methods, "m")] = 1;
}
RegExp(p[0]);`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(Object.assign(holder, { methods }), "m")] = 1;
}
RegExp(p[0]);`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(Object.assign(holder, { methods }), "m")]() {}
}
RegExp(p[0]);`},
		// Straight-line reassignment after class must not hide escape inside static field.
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
let x: any = p;
class C {
  static a = unknown(x);
}
x = {};
RegExp(p[0]);`},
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
		// Duplicate astral/surrogate-pair object keys split by a line continuation must resolve to the later entry.
		{
			Code: "const patterns = { \"😀\": \"safe\", \"\\uD83D\\\n\\uDE00\": \"\\\\1(a)\" };\nRegExp(patterns[\"😀\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		{
			Code: "const patterns = { \"\\uD83D\\\n\\uDE00\": \"safe\", \"😀\": \"\\\\1(a)\" };\nRegExp(patterns[\"\\uD83D\\\n\\uDE00\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		{
			Code: "const patterns = { \"😀\": \"safe\", [`\\uD83D\\\n\\uDE00`]: \"\\\\1(a)\" };\nRegExp(patterns[\"😀\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		// Non-mutated arrays read in static fields, static blocks, class methods, and computed keys still report.
		{
			Code: `const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static {
    Object.assign(p, { 0: "safe" });
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 15},
			},
		},
		{
			Code: `const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static {
    const snap = p[0];
    RegExp(snap);
  }
  method() {
    RegExp(p[0]);
  }
  [RegExp(p[0]).source]() {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 15},
				{MessageId: "forward", Line: 6, Column: 5},
				{MessageId: "forward", Line: 9, Column: 5},
				{MessageId: "forward", Line: 11, Column: 4},
			},
		},
		// Local array inside a static block read before a later mutation in the same block still reports.
		{
			Code: `declare function update(list: string[]): void;
class C {
  static {
    const local = ["\\1(a)"];
    RegExp(local[0]);
    update(local);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 5, Column: 5},
			},
		},
		// Computed property name read before a later computed property name mutation still reports.
		{
			Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  [RegExp(p[0]).source] = 1;
  [update(p)] = 2;
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 4, Column: 4},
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

	ordered := []string{"RegExp(later[0])", "RegExp(after[0])", "RegExp(rhs[0])"}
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
		{"typed destructuring", "destructuring.ts", typed, ordered},
		{"source-only destructuring", "destructuring.ts", sourceOnly, ordered},
		{"typed snapshots", "snapshots.ts", typed, []string{"RegExp(first)", "RegExp(saved)"}},
		{"source-only snapshots", "snapshots.ts", sourceOnly, []string{"RegExp(first)", "RegExp(saved)"}},
		{"typed numeric keys", "numeric-keys.ts", typed, []string{"RegExp(byKey[\"0\"])"}},
		{"source-only numeric keys", "numeric-keys.ts", sourceOnly, []string{"RegExp(byKey[\"0\"])"}},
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
