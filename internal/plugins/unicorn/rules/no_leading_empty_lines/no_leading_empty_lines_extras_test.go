package no_leading_empty_lines_test

import (
	"os"
	"path/filepath"
	"strings"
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
	"github.com/web-infra-dev/rslint/internal/rules/unicode_bom"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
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
			// Empty and indented comments on line 1.
			{Code: "//\nconst value = 1;", FileName: "example.js"},
			{Code: "/**/\nconst value = 1;", FileName: "example.js"},
			{Code: "  // comment\n\nconst value = 1;", FileName: "example.js"},
			{Code: "  /* comment */\n\nconst value = 1;", FileName: "example.js"},
			// Non-[\t ] whitespace and non-[\n\r] line terminators are not treated as empty lines.
			{Code: "\v\nconst value = 1;", FileName: "example.js"},
			{Code: "\f\nconst value = 1;", FileName: "example.js"},
			{Code: "\u1680\nconst value = 1;", FileName: "example.js"},
			{Code: "\u2000\nconst value = 1;", FileName: "example.js"},
			{Code: "\u202F\nconst value = 1;", FileName: "example.js"},
			{Code: "\u205F\nconst value = 1;", FileName: "example.js"},
			{Code: "\u3000\nconst value = 1;", FileName: "example.js"},
			{Code: "\u2029const value = 1;", FileName: "example.js"},
			{Code: " \u2028const value = 1;", FileName: "example.js"},
			{Code: "\u2028\nconst value = 1;", FileName: "example.js"},
			// Accumulated horizontal spaces/tabs before non-[\t ] whitespace do not match.
			{Code: " \t\u00A0\nconst value = 1;", FileName: "example.js"},
			{Code: " \t\v\nconst value = 1;", FileName: "example.js"},
			{Code: " \t\u2028\nconst value = 1;", FileName: "example.js"},
			// Large leading horizontal whitespace without a newline.
			{Code: strings.Repeat(" \t", 5000) + "const value = 1;", FileName: "example.js"},
			// TypeScript / JSX / declaration / module variants without leading empty lines.
			{Code: "/// <reference types=\"node\" />\nexport {};\n", FileName: "example.d.ts"},
			{Code: "export declare const value: number;\n", FileName: "example.d.mts"},
			{Code: "export declare const value: number;\n", FileName: "example.d.cts"},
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
			// Surrogate pair immediately at end offset.
			{
				Code:     "\n'😀';",
				FileName: "example.js",
				Output:   []string{"'😀';"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			// Large leading empty-line prefix removed in a single edit.
			{
				Code:     strings.Repeat(" \t\r\n", 1000) + "const value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(1001, 1),
			},
			// BOM preservation across CRLF, empty-only, multibyte content, doubled U+FEFF, and two-pass promotion.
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
				Code:     "\uFEFF\n\uFEFF\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"\uFEFF\uFEFF\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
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
				Code:     "\nexport declare const value: number;\n",
				FileName: "example.d.mts",
				Output:   []string{"export declare const value: number;\n"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\nexport declare const value: number;\n",
				FileName: "example.d.cts",
				Output:   []string{"export declare const value: number;\n"},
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
//   - Matching upstream: line-2 disable directives (`eslint-disable`, `rslint-disable`,
//     `disable-line`, `disable-next-line`, wildcard) start after line 1 column 1 and do not
//     suppress the leading empty line, even though the reported range ends on line 2 column 1.
//   - Line-1 disable comments have no leading empty line and are not reported.
func TestNoLeadingEmptyLinesInlineComments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		code       string
		wantCount  int
		wantOutput string
	}{
		{
			name:       "inline eslint off comment on line 2",
			code:       "\n/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;",
		},
		{
			name:       "eslint-disable comment on line 2",
			code:       "\n/* eslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "/* eslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
		{
			name:       "rslint-disable comment on line 2",
			code:       "\n/* rslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "/* rslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
		{
			name:       "wildcard eslint-disable comment on line 2",
			code:       "\n/* eslint-disable */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "/* eslint-disable */\nconst value = 1;",
		},
		{
			name:       "indented eslint-disable comment on line 2",
			code:       "\n  /* eslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "  /* eslint-disable unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
		{
			name:       "eslint-disable-line line comment on line 2",
			code:       "\n// eslint-disable-line unicorn/no-leading-empty-lines\nconst value = 1;",
			wantCount:  1,
			wantOutput: "// eslint-disable-line unicorn/no-leading-empty-lines\nconst value = 1;",
		},
		{
			name:       "rslint-disable-line block comment on line 2",
			code:       "\n/* rslint-disable-line unicorn/no-leading-empty-lines */\nconst value = 1;",
			wantCount:  1,
			wantOutput: "/* rslint-disable-line unicorn/no-leading-empty-lines */\nconst value = 1;",
		},
		{
			name:       "eslint-disable-next-line comment on line 2",
			code:       "\n// eslint-disable-next-line unicorn/no-leading-empty-lines\nconst value = 1;",
			wantCount:  1,
			wantOutput: "// eslint-disable-next-line unicorn/no-leading-empty-lines\nconst value = 1;",
		},
		{
			name:      "eslint-disable comment on line 1",
			code:      "/* eslint-disable unicorn/no-leading-empty-lines */\n\nconst value = 1;",
			wantCount: 0,
		},
		{
			name:      "indented rslint-disable-line comment on line 1",
			code:      "  // rslint-disable-line unicorn/no-leading-empty-lines\n\nconst value = 1;",
			wantCount: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			filePath := tspath.RootedFilePathFromAbsolute("/example.js")
			sf := parser.ParseSourceFile(
				ast.SourceFileParseOptions{FileName: filePath, PathKey: tspath.PathKey("/example.js")},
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

			assert.Equal(t, tc.wantCount, len(diagnostics))
			if tc.wantCount == 0 {
				return
			}
			d := diagnostics[0]
			assert.Equal(t, no_leading_empty_lines.NoLeadingEmptyLinesRule.Name, d.RuleName)
			assert.Equal(t, "no-leading-empty-lines", d.Message.Id)
			assert.Equal(t, "Do not use empty lines at the beginning of a file.", d.Message.Description)
			assert.Equal(t, 0, d.Range.Pos())
			assert.Equal(t, 1, d.Range.End())

			output, unapplied, fixed := linter.ApplyRuleFixes(tc.code, diagnostics)
			assert.Equal(t, true, fixed)
			assert.Equal(t, 0, len(unapplied))
			assert.Equal(t, tc.wantOutput, output)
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
// identity is unchanged, autofixes materialize only when requested (leaving
// FixesPtr nil otherwise), and BOM preservation holds cleanly after re-linting.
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
			assert.Equal(t, no_leading_empty_lines.NoLeadingEmptyLinesRule.Name, d.RuleName)
			assert.Equal(t, rule.SeverityError, d.Severity)
			assert.Equal(t, "no-leading-empty-lines", d.Message.Id)
			assert.Equal(t, "Do not use empty lines at the beginning of a file.", d.Message.Description)
			assert.Equal(t, 0, d.Range.Pos())
			assert.Equal(t, 5, d.Range.End())
			assert.Assert(t, d.Suggestions == nil)

			if tc.wantFix {
				assert.Assert(t, d.FixesPtr != nil)
				fixes := d.Fixes()
				assert.Equal(t, 1, len(fixes))
				assert.Equal(t, 0, fixes[0].Range.Pos())
				assert.Equal(t, 5, fixes[0].Range.End())
				assert.Equal(t, "", fixes[0].Text)
			} else {
				assert.Assert(t, d.FixesPtr == nil)
				assert.Equal(t, 0, len(d.Fixes()))
			}

			output, unapplied, fixed := linter.ApplyRuleFixes(code, diagnostics)
			assert.Equal(t, tc.wantFix, fixed)
			if tc.wantFix {
				assert.Equal(t, 0, len(unapplied))
				assert.Equal(t, expectedFixed, output)
				assert.Equal(t, 0, len(runNoLeadingEmptyLines(t, output, tc.demand)))
			} else {
				assert.Equal(t, 1, len(unapplied))
				assert.Equal(t, code, output)
			}
		})
	}
}

// Verifies multi-rule convergence when unicorn/no-leading-empty-lines runs
// alongside unicode-bom (both "never" and "always"), where both rules anchor
// edits at byte 0 / BOM position -1.
func TestNoLeadingEmptyLinesWithUnicodeBom(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		bomMode    string
		code       string
		wantPasses []string
	}{
		{
			name:       "unicode-bom never with BOM and leading empty lines",
			bomMode:    "never",
			code:       "\uFEFF\n\nconst value = 1;",
			wantPasses: []string{"const value = 1;"},
		},
		{
			name:       "unicode-bom always with leading empty lines",
			bomMode:    "always",
			code:       "\n\nconst value = 1;",
			wantPasses: []string{"\uFEFF\n\nconst value = 1;", "\uFEFFconst value = 1;"},
		},
		{
			name:       "unicode-bom never with promoted BOM after leading newline",
			bomMode:    "never",
			code:       "\n\uFEFF\nconst value = 1;",
			wantPasses: []string{"\uFEFF\nconst value = 1;", "const value = 1;"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			code := tc.code
			var passes []string
			for range 5 {
				diagnostics := runWithRules(t, code, rule.EditDemandAll, func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{
						{
							Name:     unicode_bom.UnicodeBomRule.Name,
							Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								return unicode_bom.UnicodeBomRule.Run(ctx, []any{tc.bomMode})
							},
						},
						{
							Name:     no_leading_empty_lines.NoLeadingEmptyLinesRule.Name,
							Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								return no_leading_empty_lines.NoLeadingEmptyLinesRule.Run(ctx, nil)
							},
						},
					}
				})
				next, _, fixed := linter.ApplyRuleFixes(code, diagnostics)
				if !fixed {
					assert.Equal(t, 0, len(diagnostics))
					break
				}
				code = next
				passes = append(passes, code)
			}
			assert.DeepEqual(t, tc.wantPasses, passes)
		})
	}
}

// Verifies BOM preservation on a real disk file via CachedDiskFS + RestoreSourceBOM
// + ApplyRuleFixes + write-back + re-lint.
func TestNoLeadingEmptyLinesDiskBOM(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{"compilerOptions":{"allowJs":true}}`), 0o644))
	diskFile := filepath.Join(dir, "entry.js")
	const initial = "\uFEFF \t\r\n\n  const value = 1;\n"
	const expected = "\uFEFF  const value = 1;\n"
	assert.NilError(t, os.WriteFile(diskFile, []byte(initial), 0o644))

	lintDisk := func() ([]rule.RuleDiagnostic, string) {
		fs := projectfs.NewCachedDiskFS()
		host := hostfs.CreateCompilerHost(dir, fs)
		prog, err := hostfs.CreateProgram(true, fs, dir, "tsconfig.json", host)
		assert.NilError(t, err)

		normalizedPath := tspath.NormalizePath(diskFile)
		sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(normalizedPath))
		assert.Assert(t, sf != nil)

		var diagnostics []rule.RuleDiagnostic
		lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
			Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(prog)},
			TargetsByProgram: [][]string{{sf.FileName().AsString()}},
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
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			},
		})
		assert.NilError(t, err)

		restored, err := utils.RestoreSourceBOM(fs, sf.FileName().AsString(), sf.Text())
		assert.NilError(t, err)
		return diagnostics, restored
	}

	diagnostics, restored := lintDisk()
	assert.Equal(t, 1, len(diagnostics))
	assert.Equal(t, initial, restored)

	fixedText, unapplied, fixed := linter.ApplyRuleFixes(restored, diagnostics)
	assert.Equal(t, true, fixed)
	assert.Equal(t, 0, len(unapplied))
	assert.Equal(t, expected, fixedText)

	assert.NilError(t, os.WriteFile(diskFile, []byte(fixedText), 0o644))

	afterDiagnostics, afterRestored := lintDisk()
	assert.Equal(t, 0, len(afterDiagnostics))
	assert.Equal(t, expected, afterRestored)
}

func runNoLeadingEmptyLines(t *testing.T, code string, demand rule.EditDemand) []rule.RuleDiagnostic {
	t.Helper()
	return runWithRules(t, code, demand, func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     no_leading_empty_lines.NoLeadingEmptyLinesRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return no_leading_empty_lines.NoLeadingEmptyLinesRule.Run(ctx, nil)
			},
		}}
	})
}

func runWithRules(
	t *testing.T,
	code string,
	demand rule.EditDemand,
	getRules func(*ast.SourceFile) []rule.ConfiguredRule,
) []rule.RuleDiagnostic {
	t.Helper()

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)

	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	assert.NilError(t, err)

	sf := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sf != nil)

	var diagnostics []rule.RuleDiagnostic
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile:  getRules,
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
