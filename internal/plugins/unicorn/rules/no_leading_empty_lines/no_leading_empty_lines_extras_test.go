package no_leading_empty_lines_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_leading_empty_lines"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

func TestNoLeadingEmptyLinesExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_leading_empty_lines.NoLeadingEmptyLinesRule,
		[]rule_tester.ValidTestCase{
			// Empty and BOM-only / horizontal-whitespace-only files without a line ending.
			{Code: "", FileName: "example.js"},
			{Code: "\uFEFF", FileName: "example.js"},
			{Code: "\uFEFF \t ", FileName: "example.js"},
			// Doubled BOM: only the first U+FEFF is stripped as the file's encoding mark;
			// the second sits on line 1 as non-[\t ] content.
			{Code: "\uFEFF\uFEFF\nconst value = 1;", FileName: "example.js"},
			// BOM ahead of a shebang on line 1.
			{Code: "\uFEFF#!/usr/bin/env node\n\nconsole.log('value');", FileName: "example.js"},
			// Non-[\t ] whitespace and non-[\n\r] line terminators are not treated as empty lines.
			{Code: "\v\nconst value = 1;", FileName: "example.js"},
			{Code: "\f\nconst value = 1;", FileName: "example.js"},
			{Code: "\u3000\nconst value = 1;", FileName: "example.js"},
			{Code: "\u2029const value = 1;", FileName: "example.js"},
			{Code: " \u2028const value = 1;", FileName: "example.js"},
			{Code: "\u2028\nconst value = 1;", FileName: "example.js"},
			// Disable comment on line 1 has no leading empty line.
			{Code: "/* eslint-disable unicorn/no-leading-empty-lines */\n\nconst value = 1;", FileName: "example.js"},
			// TypeScript / JSX / declaration / module variants without leading empty lines.
			{Code: "/// <reference types=\"node\" />\nexport {};\n", FileName: "example.d.ts"},
			{Code: "export const App = () => <div />;\n", FileName: "example.tsx"},
			{Code: "export const value = 1;\n", FileName: "example.mjs"},
			{Code: "module.exports = 1;\n", FileName: "example.cjs"},
		},
		[]rule_tester.InvalidTestCase{
			// Single empty lines across LF, CR, CRLF.
			{
				Code:     "\n",
				FileName: "example.js",
				Output:   []string{""},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\r",
				FileName: "example.js",
				Output:   []string{""},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\r\n",
				FileName: "example.js",
				Output:   []string{""},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			// Mixed line endings and whitespace-only trailing line preservation.
			{
				Code:     "\r\r\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\n\rconst value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\r \nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     " \t\r\n\n",
				FileName: "example.js",
				Output:   []string{""},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     " \t\r\n\t ",
				FileName: "example.js",
				Output:   []string{"\t "},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			// Non-[\t ] whitespace or non-[\n\r] line terminators stop the leading scan.
			{
				Code:     "\n\v\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"\v\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n\f\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"\f\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n\u3000\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"\u3000\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n\u2028const value = 1;",
				FileName: "example.js",
				Output:   []string{"\u2028const value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n \u2029const value = 1;",
				FileName: "example.js",
				Output:   []string{" \u2029const value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			// BOM preservation across CRLF, empty-only, multibyte content, and two-pass U+FEFF promotion.
			{
				Code:     "\uFEFF\n",
				FileName: "example.js",
				Output:   []string{"\uFEFF"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\uFEFF \t\r\n\r\nconst value = 1;\n",
				FileName: "example.js",
				Output:   []string{"\uFEFFconst value = 1;\n"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\uFEFF\n\n  const 日本 = '😀';",
				FileName: "example.ts",
				Output:   []string{"\uFEFF  const 日本 = '😀';"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\n\uFEFF\nconst value = 1;",
				FileName: "example.js",
				// Pass 1 removes the leading LF, promoting U+FEFF to byte 0 as the file's BOM;
				// pass 2 removes the remaining leading LF while preserving that BOM.
				Output: []string{"\uFEFF\nconst value = 1;", "\uFEFFconst value = 1;"},
				Errors: leadingEmptyLinesError(2, 1),
			},
			// TypeScript, TSX, declaration, ESM/CJS, and directive prologue files.
			{
				Code:     "\nexport const App = () => <div />;\n",
				FileName: "example.tsx",
				Output:   []string{"export const App = () => <div />;\n"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n/// <reference types=\"node\" />\nexport {};\n",
				FileName: "example.d.ts",
				Output:   []string{"/// <reference types=\"node\" />\nexport {};\n"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n'use strict';\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"'use strict';\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\nexport const value = 1;\n",
				FileName: "example.mts",
				Output:   []string{"export const value = 1;\n"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\nmodule.exports = 1;\n",
				FileName: "example.cts",
				Output:   []string{"module.exports = 1;\n"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
		},
	)
}

// Locks in inline comment behavior with the real rule name bound:
//   - Documented difference from upstream: `/* eslint unicorn/no-leading-empty-lines: off */`
//     is not supported as a file-wide rule configuration comment, so the leading empty line
//     still reports.
//   - Matching upstream: `eslint-disable` / `rslint-disable` on line 2 starts after line 1
//     column 1, so it does not suppress the leading empty line.
func TestNoLeadingEmptyLinesInlineComments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		code string
	}{
		{
			name: "inline eslint off comment on line 2",
			code: "\n/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;",
		},
		{
			name: "eslint-disable comment on line 2",
			code: "\n/* eslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
		{
			name: "rslint-disable comment on line 2",
			code: "\n/* rslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sf := parser.ParseSourceFile(
				ast.SourceFileParseOptions{FileName: "/example.js", PathKey: "/example.js"},
				tc.code,
				core.ScriptKindJS,
			)
			comments := ruleruntime.NewCommentStore(sf)
			var diagnostics []rule.RuleDiagnostic
			ctx := rule.RuleContext{
				SourceFile:     sf,
				Comments:       comments,
				DisableManager: ruleruntime.NewDisableManager(sf, comments),
			}.WithReporter(
				no_leading_empty_lines.NoLeadingEmptyLinesRule.Name,
				rule.SeverityError,
				func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			)
			no_leading_empty_lines.NoLeadingEmptyLinesRule.Run(ctx, nil)

			assert.Equal(t, 1, len(diagnostics))
			assert.Equal(t, "no-leading-empty-lines", diagnostics[0].Message.Id)
			assert.Equal(t, 0, diagnostics[0].Range.Pos())
			assert.Equal(t, 1, diagnostics[0].Range.End())
		})
	}
}

func TestNoLeadingEmptyLinesSchema(t *testing.T) {
	t.Parallel()

	assert.NilError(t, ruleschema.Validate(no_leading_empty_lines.NoLeadingEmptyLinesRule.Schema, []any{}))
	assert.Assert(t, ruleschema.Validate(no_leading_empty_lines.NoLeadingEmptyLinesRule.Schema, []any{map[string]any{}}) != nil)
	assert.Assert(t, ruleschema.Validate(no_leading_empty_lines.NoLeadingEmptyLinesRule.Schema, []any{"always"}) != nil)
}

func TestNoLeadingEmptyLinesNilSourceFile(t *testing.T) {
	t.Parallel()

	listeners := no_leading_empty_lines.NoLeadingEmptyLinesRule.Run(rule.RuleContext{}, nil)
	assert.Assert(t, listeners == nil)
}

// Verifies deferred edit construction across every EditDemand mode: diagnostic
// identity is unchanged, autofixes materialize only when requested, and BOM
// preservation holds end-to-end.
func TestNoLeadingEmptyLinesEditDemand(t *testing.T) {
	t.Parallel()

	const code = "\uFEFF \t\r\n\n  const value = 1;\n"
	const expectedFixed = "\uFEFF  const value = 1;\n"

	for _, tc := range []struct {
		name    string
		demand  rule.EditDemand
		wantFix bool
	}{
		{"none", rule.EditDemandNone, false},
		{"autofix", rule.EditDemandAutofix, true},
		{"suggestion", rule.EditDemandSuggestion, false},
		{"all", rule.EditDemandAll, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			diagnostics := runNoLeadingEmptyLines(t, code, tc.demand)
			assert.Equal(t, 1, len(diagnostics))
			d := diagnostics[0]
			assert.Equal(t, "no-leading-empty-lines", d.Message.Id)
			assert.Equal(t, "Do not use empty lines at the beginning of a file.", d.Message.Description)
			assert.Equal(t, 0, d.Range.Pos())
			assert.Equal(t, 5, d.Range.End())
			assert.Assert(t, d.Suggestions == nil)

			fixes := d.Fixes()
			if tc.wantFix {
				assert.Equal(t, 1, len(fixes))
				assert.Equal(t, 0, fixes[0].Range.Pos())
				assert.Equal(t, 5, fixes[0].Range.End())
				assert.Equal(t, "", fixes[0].Text)
			} else {
				assert.Equal(t, 0, len(fixes))
			}

			output, _, fixed := linter.ApplyRuleFixes(code, diagnostics)
			assert.Equal(t, tc.wantFix, fixed)
			if tc.wantFix {
				assert.Equal(t, expectedFixed, output)
			} else {
				assert.Equal(t, code, output)
			}
		})
	}
}

func runNoLeadingEmptyLines(t *testing.T, code string, demand rule.EditDemand) []rule.RuleDiagnostic {
	t.Helper()

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)

	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	assert.NilError(t, err)

	var diagnostics []rule.RuleDiagnostic
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath)).FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_leading_empty_lines.NoLeadingEmptyLinesRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return no_leading_empty_lines.NoLeadingEmptyLinesRule.Run(ctx, nil)
				},
			}}
		},
	})
	assert.NilError(t, err)
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	assert.NilError(t, err)

	return diagnostics
}
