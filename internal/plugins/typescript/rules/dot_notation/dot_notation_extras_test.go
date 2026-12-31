package dot_notation

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestDotNotationExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &DotNotationRule, []rule_tester.ValidTestCase{
		// Non-eligible computed accesses are filtered syntactically before TypeChecker queries,
		// even when all type-aware allowances are enabled.
		{
			Code: `
declare const arr: string[];
declare const i: number;
declare const key: string;
declare const obj: Record<string, string>;
arr[0];
arr[i];
obj['foo-bar'];
obj['has space'];
obj['123'];
obj[key];
obj[` + "`prefix_${key}`" + `];
obj[Symbol.iterator];
`,
			Options: map[string]any{
				"allowIndexSignaturePropertyAccess": true,
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
			},
		},
		// Combined allowKeywords=false + allowIndexSignaturePropertyAccess=true.
		{
			Code: `
declare const m: { default: number; null: number; true: number; false: number };
m['default'];
m[null];
m[true];
m[false];
`,
			Options: map[string]any{
				"allowKeywords":                     false,
				"allowIndexSignaturePropertyAccess": true,
			},
		},
		// allowKeywords=true (default) + allowIndexSignaturePropertyAccess=true on keyword literal `null`.
		{
			Code: `
declare const m: Record<string, number>;
m[null];
m[true];
m[false];
`,
			Options: map[string]any{
				"allowIndexSignaturePropertyAccess": true,
			},
		},
		// Combined allowPattern + allowPrivate + allowProtected + allowIndexSignature.
		{
			Code: `
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public snake_case = 3;
}
declare const box: Box;
declare const dict: Record<string, number>;
box['secretProp'];
box[('secretProp')];
box['hiddenProp'];
box[('hiddenProp')];
box['snake_case'];
dict['dynamicKey'];
dict[('dynamicKey')];
`,
			Options: map[string]any{
				"allowPattern":                      "^[a-z]+_[a-z]+$",
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
				"allowIndexSignaturePropertyAccess": true,
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Concrete public property on class still reports even with all type-aware allowances enabled.
		{
			Code: `
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public openProp = 3;
}
declare const box: Box;
box['openProp'];
`,
			Output: []string{`
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public openProp = 3;
}
declare const box: Box;
box.openProp;
`},
			Options: map[string]any{
				"allowPattern":                      "^[a-z]+_[a-z]+$",
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
				"allowIndexSignaturePropertyAccess": true,
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 8, Column: 5}},
		},
		// allowPrivate does NOT allow protected, and allowProtected does NOT allow private.
		{
			Code: `
class Box {
  protected hiddenProp = 1;
}
declare const box: Box;
box['hiddenProp'];
`,
			Output: []string{`
class Box {
  protected hiddenProp = 1;
}
declare const box: Box;
box.hiddenProp;
`},
			Options: map[string]any{"allowPrivateClassPropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 6, Column: 5}},
		},
		{
			Code: `
class Box {
  private secretProp = 1;
}
declare const box: Box;
box['secretProp'];
`,
			Output: []string{`
class Box {
  private secretProp = 1;
}
declare const box: Box;
box.secretProp;
`},
			Options: map[string]any{"allowProtectedClassPropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 6, Column: 5}},
		},
		// allowKeywords=false still reports dot-access keywords when type-aware allowances are enabled.
		{
			Code: `
declare const m: Record<string, number>;
m.default;
m?.while;
`,
			Output: []string{`
declare const m: Record<string, number>;
m["default"];
m?.["while"];
`},
			Options: map[string]any{
				"allowKeywords":                     false,
				"allowIndexSignaturePropertyAccess": true,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useBrackets", Line: 3, Column: 3},
				{MessageId: "useBrackets", Line: 4, Column: 4},
			},
		},
		// Concrete property named `null` on object without index signature still reports when allowKeywords=true.
		{
			Code: `
declare const m: { null: number };
m[null];
`,
			Output: []string{`
declare const m: { null: number };
m.null;
`},
			Options: map[string]any{"allowIndexSignaturePropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 3, Column: 3}},
		},
	})
}

func TestDotNotationOptionsCache(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	fc1 := rule.NewFileCache()
	fc1.Options = optionCache
	fc2 := rule.NewFileCache()
	fc2.Options = optionCache
	ctx1 := rule.RuleContext{}.WithFileCache(fc1)
	ctx2 := rule.RuleContext{}.WithFileCache(fc2)

	// Nil and empty options return the shared default without allocating or caching.
	if got := getCompiledOptions(ctx1, nil); got != defaultCompiledOptions {
		t.Fatal("expected nil options to return defaultCompiledOptions")
	}
	if got := getCompiledOptions(ctx1, []any{}); got != defaultCompiledOptions {
		t.Fatal("expected empty options to return defaultCompiledOptions")
	}
	if !defaultCompiledOptions.opts.AllowKeywords ||
		defaultCompiledOptions.opts.AllowIndexSignaturePropertyAccess ||
		defaultCompiledOptions.opts.AllowPrivateClassPropertyAccess ||
		defaultCompiledOptions.opts.AllowProtectedClassPropertyAccess ||
		defaultCompiledOptions.opts.AllowPattern != "" {
		t.Fatalf("unexpected defaultCompiledOptions: %+v", defaultCompiledOptions.opts)
	}

	// Non-empty options reuse the parsed struct and compiled matcher across files.
	opts := []any{map[string]any{
		"allowKeywords":                     false,
		"allowPattern":                      `^[a-z]+_[a-z]+$`,
		"allowPrivateClassPropertyAccess":   true,
		"allowProtectedClassPropertyAccess": true,
		"allowIndexSignaturePropertyAccess": true,
	}}
	first := getCompiledOptions(ctx1, opts)
	second := getCompiledOptions(ctx2, opts)
	if first != second {
		t.Fatal("expected CachedByOptions to reuse compiled @typescript-eslint/dot-notation options across files")
	}
	if first.opts.AllowKeywords ||
		first.opts.AllowPattern != `^[a-z]+_[a-z]+$` ||
		!first.opts.AllowPrivateClassPropertyAccess ||
		!first.opts.AllowProtectedClassPropertyAccess ||
		!first.opts.AllowIndexSignaturePropertyAccess {
		t.Fatalf("unexpected compiled options: %+v", first.opts)
	}

	// Defensive edge cases: nil element, invalid regex (bypassing schema validation),
	// and a zero RuleContext without FileCache must not panic and preserve defaults.
	nilElemOpts := []any{nil}
	nilFirst := getCompiledOptions(ctx1, nilElemOpts)
	nilSecond := getCompiledOptions(ctx2, nilElemOpts)
	if nilFirst != nilSecond || !nilFirst.opts.AllowKeywords || nilFirst.opts.AllowPattern != "" {
		t.Fatalf("unexpected compiled options for []any{nil}: %+v", nilFirst)
	}

	invalidRegexOpts := []any{map[string]any{"allowPattern": "("}}
	invalidFirst := getCompiledOptions(ctx1, invalidRegexOpts)
	invalidSecond := getCompiledOptions(ctx2, invalidRegexOpts)
	if invalidFirst != invalidSecond || !invalidFirst.opts.AllowKeywords {
		t.Fatalf("unexpected compiled options for invalid regex: %+v", invalidFirst)
	}

	uncached := getCompiledOptions(rule.RuleContext{}, opts)
	if uncached == first || uncached.opts != first.opts {
		t.Fatalf("expected uncached RuleContext to parse identical options cleanly: got %+v, want %+v", uncached.opts, first.opts)
	}
}

func TestDotNotationNoPropertyAccessFromIndexSignatureMultiFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	normalizedDir := tspath.NormalizePath(tmpDir)
	files := map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noPropertyAccessFromIndexSignature":true},"include":["./a.ts","./b.ts"]}`,
		"a.ts": `export {};
declare const dict: Record<string, number>;
declare const concrete: { foo_bar: number; normal: number; default: number };
dict['dynamicKey'];
concrete['foo_bar'];
concrete['normal'];
concrete.default;
`,
		"b.ts": `export {};
declare const dict: Record<string, string>;
declare const concrete: { baz_qux: string; plain: string; while: string };
dict['otherKey'];
concrete['baz_qux'];
concrete['plain'];
concrete.while;
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}

	// Share both the options slice and the configured rule slice across files
	// so PrepareLintPlan attaches a single shared OptionCache while
	// compilerOptions.noPropertyAccessFromIndexSignature enables the type-aware path.
	sharedOptions := []any{map[string]any{
		"allowKeywords": false,
		"allowPattern":  `^[a-z]+_[a-z]+$`,
	}}
	fileA := tspath.ResolvePath(normalizedDir, "a.ts")
	fileB := tspath.ResolvePath(normalizedDir, "b.ts")

	var cachedByFile []*compiledOptions
	configuredRules := []rule.ConfiguredRule{{
		Name:             DotNotationRule.Name,
		Severity:         rule.SeverityError,
		RequiresTypeInfo: DotNotationRule.RequiresTypeInfo,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			listeners := DotNotationRule.Run(ctx, sharedOptions)
			cached := rule.CachedByOptions(ctx, sharedOptions, func() *compiledOptions {
				t.Errorf("cache miss in %s after DotNotationRule.Run", ctx.SourceFile.FileName().AsString())
				return nil
			})
			cachedByFile = append(cachedByFile, cached)
			return listeners
		},
	}}

	lintProgram := lintprogram.NewFromCompiler(compilerProgram)
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintProgram},
		TargetsByProgram: [][]string{{fileA, fileB}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return configuredRules
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}

	var diagnostics []rule.RuleDiagnostic
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		TypeCheck:      true,
		LintPlan:       plan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}

	if len(cachedByFile) != 2 || cachedByFile[0] == nil || cachedByFile[0] != cachedByFile[1] {
		t.Fatalf("expected both files to hit the exact same cached *compiledOptions pointer, got %v", cachedByFile)
	}

	// Each file should have 0 TypeScript semantic errors and report 2 lint diagnostics:
	// - concrete['normal'] / concrete['plain'] (useDot)
	// - concrete.default / concrete.while (useBrackets)
	// While dict['...'] (noPropertyAccessFromIndexSignature) and
	// concrete['foo_bar'] / concrete['baz_qux'] (cached allowPattern) are allowed.
	if len(diagnostics) != 4 {
		t.Fatalf("got %d diagnostics, want 4: %+v", len(diagnostics), diagnostics)
	}
	type wantDiag struct {
		id      string
		fixText string
	}
	wantByFile := map[string][]wantDiag{
		fileA: {{id: "useDot", fixText: ".normal"}, {id: "useBrackets", fixText: `["default"]`}},
		fileB: {{id: "useDot", fixText: ".plain"}, {id: "useBrackets", fixText: `["while"]`}},
	}
	gotByFile := make(map[string][]rule.RuleDiagnostic, 2)
	for _, d := range diagnostics {
		if d.Origin != rule.DiagnosticOriginLint {
			t.Errorf("unexpected non-lint diagnostic in %s: %+v", d.FilePath, d)
		}
		gotByFile[d.FilePath] = append(gotByFile[d.FilePath], d)
	}
	for path, want := range wantByFile {
		got := gotByFile[path]
		if len(got) != len(want) {
			t.Fatalf("%s diagnostics = %+v, want %+v", path, got, want)
		}
		for i := range want {
			if got[i].Message.Id != want[i].id {
				t.Errorf("%s diagnostic[%d].Message.Id = %q, want %q", path, i, got[i].Message.Id, want[i].id)
			}
			if got[i].FixesPtr == nil || len(*got[i].FixesPtr) != 1 || (*got[i].FixesPtr)[0].Text != want[i].fixText {
				t.Errorf("%s diagnostic[%d] fixes = %+v, want [%q]", path, i, got[i].FixesPtr, want[i].fixText)
			}
		}
	}
}
