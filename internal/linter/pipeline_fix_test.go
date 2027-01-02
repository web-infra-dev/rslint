package linter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"

	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_unnecessary_splice"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_zero_fractions"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_map_from_entries"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_spread"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules/arrow_body_style"
)

func TestFixSourcesRejectDistinctSourcesForSamePath(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	firstPath := tspath.ResolvePath(root, "first.ts")
	secondPath := tspath.ResolvePath(root, "second.ts")
	first := pipelineTestProgram(t, root, firstPath, "a").SourceFiles()[0]
	second := pipelineTestProgram(t, root, secondPath, "b").SourceFiles()[0]
	firstFixes := []rule.RuleFix{{Range: core.NewTextRange(0, 1), Text: "x"}}
	secondFixes := []rule.RuleFix{{Range: core.NewTextRange(0, 1), Text: "y"}}
	_, err := fixSourcesFromDiagnostics([]rule.RuleDiagnostic{
		{FilePath: "shared.ts", SourceFile: first, FixesPtr: &firstFixes},
		{FilePath: "shared.ts", SourceFile: second, FixesPtr: &secondFixes},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate fix target") {
		t.Fatalf("duplicate fix source error = %v", err)
	}
}

func TestPipelineDetachesSourcesAfterFreezingNativeAndPluginFixes(t *testing.T) {
	for _, mode := range []PluginExecution{PluginConcurrentJoined, PluginAfterNativeJoined} {
		t.Run(fmt.Sprintf("mode-%d", mode), func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			path := tspath.ResolvePath(root, "source.ts")
			generation := pipelineTestGeneration(t, root, path, "ab", []rule.ConfiguredRule{
				{
					Name: "native/fix", Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						span := core.NewTextRange(0, 1)
						ctx.ReportRangeWithDeferredFixes(span, rule.RuleMessage{Description: "native"}, func() []rule.RuleFix {
							return []rule.RuleFix{{Range: span, Text: "A"}}
						})
						return nil
					},
				},
				{Name: "plugin/fix", Severity: rule.SeverityError, IsEslintPluginRule: true},
			}, &EslintPluginFileConfig{})
			original := generation.Native.Programs[0].SourceFiles()[0]
			generation.Target.ReadText = func(_ string, source ast.SourceFileLike) (string, error) {
				if source != original {
					return "", errors.New("source identity changed before fix text was frozen")
				}
				return source.Text(), nil
			}
			result, err := RunPipeline(context.Background(), NewAutofixRequest(
				pipelineTestProvider(generation, nil),
				ObservationPolicy{Plugin: mode, Demand: ArtifactDemand{Native: rule.EditDemandAutofix, Plugin: rule.EditDemandAutofix}},
				autofixPolicyForTest(1, AutofixPolicy{}),
				EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
						FilePath: request.Files[0].Path,
						Diagnostics: []EslintPluginDiagnostic{{
							RuleName: "plugin/fix", Message: "plugin", StartPos: 1, EndPos: 2,
							Fixes: []EslintPluginFix{{Range: [2]int{1, 2}, Text: "B"}},
						}},
					}}}, nil
				}),
			))
			if err != nil {
				t.Fatal(err)
			}
			applied, ok := result.AppliedFixes()
			if !ok || len(applied.FinalChanges) != 1 || applied.FinalChanges[0].After != "AB" {
				t.Fatalf("combined fixes = %+v", applied.FinalChanges)
			}
			diagnostics, _ := applied.Initial.CompleteDiagnostics()
			for _, diagnostic := range diagnostics {
				if _, retained := diagnostic.SourceFile.(*ast.SourceFile); retained {
					t.Fatal("fix result retained a compiler AST")
				}
			}
		})
	}
}

func TestPipelineFreezesTextOnlyForFixableTargets(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fixablePath := tspath.ResolvePath(root, "fixable.ts")
	fixableProgram := pipelineTestProgram(t, root, fixablePath, "a")
	compilerProgram, paths := createTestProgramWithFiles(t,
		map[string]string{"clean.ts": `const value: number = "wrong";`})
	nonFixablePath := paths["clean.ts"]
	nonFixableProgram := program.NewFromCompiler(compilerProgram)
	generation := Generation{
		Native: NativeGeneration{
			Programs:         []*program.Program{fixableProgram, nonFixableProgram},
			TargetsByProgram: [][]string{{fixablePath}, {nonFixablePath}},
			SingleThreaded:   true,
			Cwd:              root,
			TypeCheck:        true,
			RulesForFile: func(source *ast.SourceFile) []rule.ConfiguredRule {
				if source.FileName().AsString() != fixablePath {
					return nil
				}
				return []rule.ConfiguredRule{{
					Name: "native/fix",
					Run: func(ruleCtx rule.RuleContext) rule.RuleListeners {
						textRange := core.NewTextRange(0, 1)
						ruleCtx.ReportRangeWithDeferredFixes(
							textRange,
							rule.RuleMessage{Description: "fix"},
							func() []rule.RuleFix {
								return []rule.RuleFix{{Range: textRange, Text: "b"}}
							},
						)
						return nil
					},
				}}
			},
		},
		Target: TargetProjection{
			ReadText: func(path string, source ast.SourceFileLike) (string, error) {
				if path != fixablePath {
					return "", fmt.Errorf("unexpected fix text read for %q", path)
				}
				return source.Text(), nil
			},
		},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		pipelineTestProvider(generation, nil),
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(1, AutofixPolicy{}),
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	changes := applied.FinalChanges
	if !ok || len(changes) != 1 || changes[0].Path != fixablePath {
		t.Fatalf("planned changes = %+v, planned=%v", changes, ok)
	}
	diagnostics, complete := applied.Initial.CompleteDiagnostics()
	if !complete || len(diagnostics) != 2 || diagnostics[0].RuleName != "native/fix" ||
		diagnostics[1].RuleName != "TypeScript(TS2322)" || diagnostics[1].FilePath != nonFixablePath {
		t.Fatalf("fix observation lost or reordered non-fixable type diagnostics: %+v", diagnostics)
	}
	for _, diagnostic := range diagnostics {
		if _, retained := diagnostic.SourceFile.(*ast.SourceFile); retained {
			t.Fatal("fix observation retained a compiler AST")
		}
	}
}

func TestPlanFixesIsPureAndDeterministic(t *testing.T) {
	unsortedFixes := []rule.RuleFix{
		{Range: core.NewTextRange(1, 2), Text: "Z"},
		{Range: core.NewTextRange(0, 1), Text: "A"},
	}
	diagnostics := []rule.RuleDiagnostic{
		{
			FilePath: "z.ts",
			Range:    core.NewTextRange(0, 1),
			FixesPtr: &[]rule.RuleFix{{Range: core.NewTextRange(0, 1), Text: "Z"}},
		},
		{
			FilePath: "a.ts",
			Range:    core.NewTextRange(0, 2),
			FixesPtr: &unsortedFixes,
		},
	}
	changes, err := planFixes(diagnostics, fixTextSnapshot{"z.ts": "z", "a.ts": "ab"})
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || changes[0].Path != "a.ts" || changes[0].After != "AZ" || changes[1].Path != "z.ts" {
		t.Fatalf("changes = %+v", changes)
	}
	if unsortedFixes[0].Range.Pos() != 1 || unsortedFixes[1].Range.Pos() != 0 {
		t.Fatalf("planner mutated caller-owned fixes: %+v", unsortedFixes)
	}
}

type multiRuleFixCase struct {
	name           string
	code           string
	rules          []rule.Rule
	wantOutput     string
	wantStatements int
}

func runMultiRuleFixCases(t *testing.T, tests []multiRuleFixCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			filePath := tspath.ResolvePath(root, "case.js")
			prog := pipelineTestProgram(t, root, filePath, tt.code)

			var diagnostics []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: prog,
				File:    filePath,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					configured := make([]rule.ConfiguredRule, 0, len(tt.rules))
					for _, r := range tt.rules {
						configured = append(configured, rule.ConfiguredRule{
							Name:     r.Name,
							Severity: rule.SeverityError,
							Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
						})
					}
					return configured
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAutofix,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			})

			output, unapplied, fixed := engine.ApplyRuleFixes(tt.code, diagnostics)
			if !fixed || len(unapplied) != 0 {
				t.Fatalf("ApplyRuleFixes() fixed=%v unapplied=%d, want fixed=true unapplied=0 (diagnostics=%+v)", fixed, len(unapplied), diagnostics)
			}
			if output != tt.wantOutput {
				t.Fatalf("single-pass output =\n%s\nwant:\n%s", output, tt.wantOutput)
			}

			reparsed := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/reparsed.js",
				PathKey:  "/reparsed.js",
			}, output, core.ScriptKindJS)
			if len(reparsed.Diagnostics()) != 0 {
				t.Fatalf("reparsed output has syntax diagnostics: %+v\noutput:\n%s", reparsed.Diagnostics(), output)
			}
			if got := len(reparsed.Statements.Nodes); got != tt.wantStatements {
				t.Fatalf("reparsed statement count = %d, want %d\noutput:\n%s", got, tt.wantStatements, output)
			}
		})
	}
}

func TestArrowBodyStyleMultiRuleSemicolonSafety(t *testing.T) {
	runMultiRuleFixCases(t, []multiRuleFixCase{
		{
			name: "arrow-body-style with unicorn/no-unnecessary-splice",
			code: "const items = []\nconst getId = () => { return 1 }\nitems.splice(0, 0);\n[2, 3].forEach(console.log)",
			rules: []rule.Rule{
				arrow_body_style.ArrowBodyStyleRule,
				no_unnecessary_splice.NoUnnecessarySpliceRule,
			},
			wantOutput:     "const items = []\nconst getId = () => 1\n;\n[2, 3].forEach(console.log)",
			wantStatements: 3,
		},
		{
			name: "arrow-body-style with unicorn/prefer-spread",
			code: "const getId = () => { return 1 }\nArray.from(new Set([1, 2])).forEach(console.log)",
			rules: []rule.Rule{
				arrow_body_style.ArrowBodyStyleRule,
				prefer_spread.PreferSpreadRule,
			},
			wantOutput:     "const getId = () => 1\n;[...new Set([1, 2])].forEach(console.log)",
			wantStatements: 2,
		},
	})
}

func TestPreferMapFromEntriesMultiRuleSemicolonSafety(t *testing.T) {
	runMultiRuleFixCases(t, []multiRuleFixCase{
		{
			name: "unicorn/prefer-map-from-entries with unicorn/prefer-spread",
			code: "const ids = Object.fromEntries([[\"first\", 0]])\nlet next = 1\nids.second = next++\nArray.from(new Set([1, 2])).forEach(console.log)",
			rules: []rule.Rule{
				prefer_map_from_entries.PreferMapFromEntriesRule,
				prefer_spread.PreferSpreadRule,
			},
			wantOutput:     "const ids = new Map([[\"first\", 0]])\nlet next = 1\nids.set('second', next++);\n[...new Set([1, 2])].forEach(console.log)",
			wantStatements: 4,
		},
		{
			name: "unicorn/prefer-map-from-entries with unicorn/no-zero-fractions",
			code: "const ids = Object.fromEntries([[\"first\", 0]])\nids.fn = () => {}\n1.0.toString()",
			rules: []rule.Rule{
				prefer_map_from_entries.PreferMapFromEntriesRule,
				no_zero_fractions.NoZeroFractionsRule,
			},
			wantOutput:     "const ids = new Map([[\"first\", 0]])\nids.set('fn', () => {});\n(1).toString()",
			wantStatements: 3,
		},
		{
			name: "unicorn/prefer-map-from-entries with unicorn/no-unnecessary-splice",
			code: "const ids = Object.fromEntries([[\"first\", 0]])\nconst items = []\nids.fn = () => {}\nitems.splice(0, 0);\n[2, 3].forEach(console.log)",
			rules: []rule.Rule{
				prefer_map_from_entries.PreferMapFromEntriesRule,
				no_unnecessary_splice.NoUnnecessarySpliceRule,
			},
			wantOutput:     "const ids = new Map([[\"first\", 0]])\nconst items = []\nids.set('fn', () => {});\n[2, 3].forEach(console.log)",
			wantStatements: 4,
		},
	})
}
