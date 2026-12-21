package require_spread_parentheses

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

func runSourceOnlyWithParseCount(
	t *testing.T,
	fileName string,
	code string,
	options *core.CompilerOptions,
	sourceType string,
	demand rule.EditDemand,
) ([]rule.RuleDiagnostic, string, int) {
	t.Helper()

	root := fixtures.GetRootDir()
	pkgPath := tspath.ResolvePath(root.Dir, "package.json")
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		pkgPath:  `{"type":"module"}`,
		filePath: code,
	})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	if options == nil {
		options = lintprogram.SourceOnlyCompilerOptions()
	}
	prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{filePath},
		Host:            host,
		CompilerOptions: options,
		SingleThreaded:  true,
	})
	assert.NilError(t, err)

	parseCount := 0
	countingParse := func(opts ast.SourceFileParseOptions, text string, kind core.ScriptKind) *ast.SourceFile {
		parseCount++
		return parser.ParseSourceFile(opts, text, kind)
	}

	var diagnostics []rule.RuleDiagnostic
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{{filePath}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     RequireSpreadParenthesesRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if sourceType != "" {
						ctx.LanguageOptions.SourceType = sourceType
					}
					return runRule(ctx, countingParse)
				},
			}}
		},
	})
	assert.NilError(t, err)
	assert.Equal(t, false, lintPlan.HasSyntacticDiagnostics())
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	assert.NilError(t, err)

	output, _, _ := linter.ApplyRuleFixes(code, diagnostics)
	return diagnostics, output, parseCount
}

// Verifies source-only (no tsconfig) ES module and CommonJS linting with
// top-level `await`, including BOM preservation and inline disable directives.
func TestRequireSpreadParenthesesSourceOnlyModuleTopLevelAwait(t *testing.T) {
	t.Parallel()

	t.Run("wraps full await regex expression instead of cutting inside pattern", func(t *testing.T) {
		t.Parallel()
		const input = `console.log(...await /a,b/g.exec("a,b"));`
		const want = `console.log(...(await /a,b/g.exec("a,b")));`

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.js", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, want, output)
		assert.Equal(t, 2, parseCount)

		afterDiagnostics, _, afterParses := runSourceOnlyWithParseCount(t, "sample.js", output, nil, "", rule.EditDemandAll)
		assert.Equal(t, 0, len(afterDiagnostics))
		assert.Equal(t, 1, afterParses)
	})

	t.Run("reports zero diagnostics when spread-like syntax is inside regex after await", func(t *testing.T) {
		t.Parallel()
		const input = `console.log(await /id(...foo|bar)/g.test("id` + `bar"));`

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.js", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 0, len(diagnostics))
		assert.Equal(t, input, output)
		assert.Equal(t, 1, parseCount)
	})

	t.Run("preserves BOM when fixing top-level await regex", func(t *testing.T) {
		t.Parallel()
		const input = "\uFEFFconsole.log(...await /a,b/g.exec(\"a,b\"));"
		const want = "\uFEFFconsole.log(...(await /a,b/g.exec(\"a,b\")));"

		diagnostics, output, _ := runSourceOnlyWithParseCount(t, "sample.js", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, want, output)
	})

	t.Run("honors eslint-disable-next-line on reparsed top-level await", func(t *testing.T) {
		t.Parallel()
		const input = "// eslint-disable-next-line unicorn/require-spread-parentheses\nconsole.log(...await /a,b/g.exec(\"a,b\"));"

		diagnostics, output, _ := runSourceOnlyWithParseCount(t, "sample.js", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 0, len(diagnostics))
		assert.Equal(t, input, output)
	})

	t.Run("keeps next call argument outside spread in CommonJS .cjs file", func(t *testing.T) {
		t.Parallel()
		const input = "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);"

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.cjs", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, "await / 2 && [1]", input[diagnostics[0].Range.Pos():diagnostics[0].Range.End()])
		assert.Assert(t, diagnostics[0].FixesPtr == nil)
		assert.Equal(t, input, output)
		assert.Equal(t, 2, parseCount)
	})

	t.Run("autofixes CommonJS .cjs spread when parenthesized output parses cleanly", func(t *testing.T) {
		t.Parallel()
		const input = "const await = 2;\nconsole.log(await / fn(...a + b) / -2);"
		const want = "const await = 2;\nconsole.log(await / fn(...(a + b)) / -2);"

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.cjs", input, nil, "", rule.EditDemandAll)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, want, output)
		assert.Equal(t, 2, parseCount)

		afterDiagnostics, _, afterParses := runSourceOnlyWithParseCount(t, "sample.cjs", output, nil, "", rule.EditDemandAll)
		assert.Equal(t, 0, len(afterDiagnostics))
		assert.Equal(t, 1, afterParses)
	})

	t.Run("resolves top-level await regex in computed object and class keys in .mjs", func(t *testing.T) {
		t.Parallel()
		const input = "const table = { [String(...await /a,b/g.exec(\"a,b\"))]: 1 };\n" +
			"class C { [await /id(...foo|bar)/g.test(\"id" + "bar\")]() {} [String(...await /a,b/g.exec(\"a,b\"))] = 1; }\n"
		const want = "const table = { [String(...(await /a,b/g.exec(\"a,b\")))]: 1 };\n" +
			"class C { [await /id(...foo|bar)/g.test(\"id" + "bar\")]() {} [String(...(await /a,b/g.exec(\"a,b\")))] = 1; }\n"

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.mjs", input, nil, "module", rule.EditDemandAll)
		assert.Equal(t, 2, len(diagnostics))
		assert.Equal(t, want, output)
		// 2 wrapped statement parses + 2 host-parse safety checks for the 2 ambiguous spreads.
		assert.Equal(t, 4, parseCount)

		afterDiagnostics, _, afterParses := runSourceOnlyWithParseCount(t, "sample.mjs", output, nil, "module", rule.EditDemandAll)
		assert.Equal(t, 0, len(afterDiagnostics))
		assert.Equal(t, 2, afterParses)
	})

	t.Run("reparses JSX-inferred module indicator in script mode", func(t *testing.T) {
		t.Parallel()
		const input = "const el = <div />;\nconst await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);"
		options := lintprogram.SourceOnlyCompilerOptions()
		options.Jsx = core.JsxEmitReactJSX

		diagnostics, output, parseCount := runSourceOnlyWithParseCount(t, "sample.jsx", input, options, "script", rule.EditDemandAll)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, "await / 2 && [1]", input[diagnostics[0].Range.Pos():diagnostics[0].Range.End()])
		assert.Assert(t, diagnostics[0].FixesPtr == nil)
		assert.Equal(t, input, output)
		assert.Equal(t, 2, parseCount)
	})
}

// Verifies that many ordinary spreads sharing a file with an unrelated `await`
// (in comments, strings, async functions, or top-level code) never trigger
// quadratic per-spread full-file reparses.
func TestRequireSpreadParenthesesReparseCount(t *testing.T) {
	t.Parallel()

	const spreadCount = 200
	ordinarySpreads := strings.Repeat("fn(...a && b);\n", spreadCount)
	expectedFixedSpreads := strings.Repeat("fn(...(a && b));\n", spreadCount)

	cases := []struct {
		name           string
		fileName       string
		prefix         string
		wantFixedPref  string
		wantDiags      int
		wantParseCount int
	}{
		{
			name:           "module with await only in comment performs zero rule reparses",
			fileName:       "sample.js",
			prefix:         "// await\n",
			wantFixedPref:  "// await\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "module with await only in string performs zero rule reparses",
			fileName:       "sample.js",
			prefix:         "const label = \"await\";\n",
			wantFixedPref:  "const label = \"await\";\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "module with await only as property name performs zero rule reparses",
			fileName:       "sample.js",
			prefix:         "const opts = { await: \"ready\" };\nconst label = opts.await;\n",
			wantFixedPref:  "const opts = { await: \"ready\" };\nconst label = opts.await;\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "ts decorated anonymous default export using property await performs zero rule reparses",
			fileName:       "sample.ts",
			prefix:         "const opts = { await: \"ready\" };\nexport default @tag({ [opts.await]: 1 }) class {}\n",
			wantFixedPref:  "const opts = { await: \"ready\" };\nexport default @tag({ [opts.await]: 1 }) class {}\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "module with await only inside async function performs zero rule reparses",
			fileName:       "sample.js",
			prefix:         "async function init() { await ready(); }\n",
			wantFixedPref:  "async function init() { await ready(); }\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "module with top-level await parses once for 200 ordinary spreads",
			fileName:       "sample.js",
			prefix:         "await (ready());\n",
			wantFixedPref:  "await (ready());\n",
			wantDiags:      spreadCount,
			wantParseCount: 1,
		},
		{
			name:           "module with one ambiguous spread plus 200 ordinary spreads parses twice total",
			fileName:       "sample.js",
			prefix:         "console.log(...await /a,b/g.exec(\"a,b\"));\n",
			wantFixedPref:  "console.log(...(await /a,b/g.exec(\"a,b\")));\n",
			wantDiags:      spreadCount + 1,
			wantParseCount: 2,
		},
		{
			name:           "mjs with class static block and top-level await performs zero rule reparses",
			fileName:       "sample.mjs",
			prefix:         "class Cache {\n  static { this.items = []; }\n}\nawait Promise.resolve();\n",
			wantFixedPref:  "class Cache {\n  static { this.items = []; }\n}\nawait Promise.resolve();\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "mjs with await only in comment performs zero rule reparses",
			fileName:       "sample.mjs",
			prefix:         "// await\n",
			wantFixedPref:  "// await\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "mjs with await inside async function computed key performs zero rule reparses",
			fileName:       "sample.mjs",
			prefix:         "async function f() { return { [String(...(await /a,b/g.exec(\"a,b\")))]: 1 }; }\n",
			wantFixedPref:  "async function f() { return { [String(...(await /a,b/g.exec(\"a,b\")))]: 1 }; }\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "mjs with one computed-key await spread plus 200 ordinary spreads parses twice total",
			fileName:       "sample.mjs",
			prefix:         "const table = { [String(...await /a,b/g.exec(\"a,b\"))]: 1 };\n",
			wantFixedPref:  "const table = { [String(...(await /a,b/g.exec(\"a,b\")))]: 1 };\n",
			wantDiags:      spreadCount + 1,
			wantParseCount: 2,
		},
		{
			name:           "commonjs with await only in comment performs zero rule reparses",
			fileName:       "sample.cjs",
			prefix:         "// await\n",
			wantFixedPref:  "// await\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "commonjs with await only inside async function performs zero rule reparses",
			fileName:       "sample.cjs",
			prefix:         "async function init() { await ready(); }\n",
			wantFixedPref:  "async function init() { await ready(); }\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "commonjs with await binding only performs zero rule reparses",
			fileName:       "sample.cjs",
			prefix:         "const await = 2;\n",
			wantFixedPref:  "const await = 2;\n",
			wantDiags:      spreadCount,
			wantParseCount: 0,
		},
		{
			name:           "commonjs with top-level await expression parses once for 200 ordinary spreads",
			fileName:       "sample.cjs",
			prefix:         "const await = 2;\nconsole.log(await + 1);\n",
			wantFixedPref:  "const await = 2;\nconsole.log(await + 1);\n",
			wantDiags:      spreadCount,
			wantParseCount: 1,
		},
		{
			name:           "commonjs with one ambiguous spread plus 200 ordinary spreads parses twice total",
			fileName:       "sample.cjs",
			prefix:         "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);\n",
			wantFixedPref:  "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);\n",
			wantDiags:      spreadCount + 1,
			wantParseCount: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			input := tc.prefix + ordinarySpreads
			wantOutput := tc.wantFixedPref + expectedFixedSpreads

			diagnostics, output, parseCount := runSourceOnlyWithParseCount(
				t,
				tc.fileName,
				input,
				nil,
				"",
				rule.EditDemandAll,
			)
			assert.Equal(t, tc.wantDiags, len(diagnostics))
			assert.Equal(t, wantOutput, output)
			assert.Equal(t, tc.wantParseCount, parseCount)
		})
	}

	t.Run("skips fix validation parse when EditDemandNone", func(t *testing.T) {
		t.Parallel()
		const input = `console.log(...await /a,b/g.exec("a,b"));`
		diagnostics, output, parseCount := runSourceOnlyWithParseCount(
			t,
			"sample.js",
			input,
			nil,
			"",
			rule.EditDemandNone,
		)
		assert.Equal(t, 1, len(diagnostics))
		assert.Assert(t, diagnostics[0].FixesPtr == nil)
		assert.Equal(t, input, output)
		assert.Equal(t, 1, parseCount)
	})
}
