package jsx_filename_extension

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestJsxFilenameExtensionExtras(t *testing.T) {
	asNeededTsx := map[string]interface{}{"extensions": []interface{}{".tsx"}, "allow": "as-needed"}
	declareClassDecoratorJSX := `declare function preview(value: unknown): (...args: unknown[]) => void;
@preview(() => {
  const Label = () => <>OK</>;
  Label.PropTypes = {};
  return Label;
})
declare class Button {}`

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &JsxFilenameExtensionRule, []rule_tester.ValidTestCase{
		// `as-needed`: JSX fragment satisfies SubtreeContainsJsx.
		{
			Code:    `export const App = () => <></>;`,
			Tsx:     true,
			Options: asNeededTsx,
		},
		// `as-needed`: self-closing JSX element satisfies SubtreeContainsJsx.
		{
			Code:    `export const App = () => <div />;`,
			Tsx:     true,
			Options: asNeededTsx,
		},
		// `as-needed`: paired JSX element nested inside a function satisfies SubtreeContainsJsx.
		{
			Code:    `export function render() { return <div><span>ok</span></div>; }`,
			Tsx:     true,
			Options: asNeededTsx,
		},
		// `as-needed`: JSX inside a `declare class` decorator leaves file-level SubtreeContainsJsx clear,
		// so traversal fallback must detect it and avoid false extensionOnlyForJSX.
		{
			Code:    declareClassDecoratorJSX,
			Tsx:     true,
			Options: asNeededTsx,
		},
		// Default mode on JSX-free .tsx containing '<' (comparison / generic) is valid.
		{
			Code: `export function lt<T>(a: number, b: number, x: Array<T>) { return a < b ? x : []; }`,
			Tsx:  true,
		},
		// Default mode on non-JSX .ts file is valid.
		{
			Code: `export const value: number = 42;`,
		},
	}, []rule_tester.InvalidTestCase{
		// Default mode: JSX inside a `declare class` decorator still reports noJSXWithExtension.
		{
			Code:   declareClassDecoratorJSX,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noJSXWithExtension", Line: 3, Column: 23}},
		},
		// `as-needed`: .tsx file with no JSX reports extensionOnlyForJSX.
		{
			Code:    `export function util(x: number) { return x + 1; }`,
			Tsx:     true,
			Options: asNeededTsx,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "extensionOnlyForJSX"}},
		},
		// `as-needed`: .tsx file containing '<' without JSX defers to file exit and still reports extensionOnlyForJSX.
		{
			Code:    `export function lt<T>(a: number, b: number, x: Array<T>) { return a < b ? x : []; }`,
			Tsx:     true,
			Options: asNeededTsx,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "extensionOnlyForJSX"}},
		},
		// `as-needed`: comment-only .tsx containing '<' with ignoreFilesWithoutCode disabled still reports extensionOnlyForJSX.
		{
			Code:    `// <not jsx>`,
			Tsx:     true,
			Options: asNeededTsx,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "extensionOnlyForJSX"}},
		},
		// `as-needed`: non-JSX .ts file listed as allowed extension still reports extensionOnlyForJSX.
		{
			Code:    `export const x: number = 1;`,
			Options: map[string]interface{}{"extensions": []interface{}{".ts"}, "allow": "as-needed"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "extensionOnlyForJSX"}},
		},
	})
}

func TestJsxFilenameExtensionNonJsxAndJsFiles(t *testing.T) {
	root := fixtures.GetRootDir()
	tsFile := tspath.ResolvePath(root.Dir, "plain.ts")
	jsNoJsxFile := tspath.ResolvePath(root.Dir, "plain.js")
	jsFile := tspath.ResolvePath(root.Dir, "with-jsx.js")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		tsFile:      "export const x: number = 1;",
		jsNoJsxFile: "export const x = 1;",
		jsFile:      "export const App = () => <></>;",
	})
	program, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames: []string{tsFile, jsNoJsxFile, jsFile},
		Host:          hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: &core.CompilerOptions{
			AllowJs: core.TSTrue,
			Jsx:     core.JsxEmitPreserve,
			Module:  core.ModuleKindESNext,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-JSX .ts file and JSX-free .js file should not register any JSX listeners under default options.
	for _, f := range []string{tsFile, jsNoJsxFile} {
		sf := program.GetSourceFile(f)
		if sf == nil {
			t.Fatalf("missing source file %q", f)
		}
		if listeners := JsxFilenameExtensionRule.Run(lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, program), nil); listeners != nil {
			t.Fatalf("expected nil listeners for %q, got %d", f, len(listeners))
		}
	}

	// .js file with JSX fragment (LanguageVariantJSX) still reports noJSXWithExtension.
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: program,
		File:    jsFile,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     JsxFilenameExtensionRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return JsxFilenameExtensionRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	if len(diagnostics) != 1 || diagnostics[0].Message.Id != "noJSXWithExtension" {
		t.Fatalf("diagnostics = %+v, want single noJSXWithExtension", diagnostics)
	}
}
