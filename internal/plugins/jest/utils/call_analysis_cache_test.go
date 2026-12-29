package utils_test

import (
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/no_export"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoExportReusesCachedGlobalAliasIndex(t *testing.T) {
	const filePath = "/jest-alias-cache/example.test.js"
	const source = `export const n = 1; context("a", () => {});`

	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		filePath: source,
	})
	prog, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{filePath},
		Host:          hostfs.CreateCompilerHost("/jest-alias-cache", fs),
		CompilerOptions: &core.CompilerOptions{
			AllowJs: core.TSTrue,
			NoLib:   core.TSTrue,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	env := &rule.RuleEnvironment{
		Settings: map[string]any{
			"jest": map[string]any{
				"globalAliases": map[string]any{
					"describe": []any{"context"},
				},
			},
		},
	}

	var (
		lintCtx             rule.RuleContext
		cachedPtrAfterRun   uintptr
		analysisPtrAfterRun uintptr
		fastRejectAfterRun  bool
	)

	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*program.Program{prog},
		TargetsByProgram: [][]string{{filePath}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:        no_export.NoExportRule.Name,
				Severity:    rule.SeverityError,
				Environment: env,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					lintCtx = ctx
					listeners := no_export.NoExportRule.Run(ctx, nil)
					cachedPtrAfterRun = utils.GlobalJestAliasIndexMapPointerForTest(ctx)
					analysisPtrAfterRun, fastRejectAfterRun = utils.JestCallAnalysisFastRejectStateForTest(
						utils.GetJestCallAnalysis(ctx),
					)
					return listeners
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}

	var diagnostics []rule.RuleDiagnostic
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}

	if cachedPtrAfterRun == 0 {
		t.Fatal("expected cached global alias map to be initialized during jest/no-export Run")
	}
	if analysisPtrAfterRun != cachedPtrAfterRun {
		t.Fatalf("GetJestCallAnalysis alias map pointer = %#x, want cached %#x", analysisPtrAfterRun, cachedPtrAfterRun)
	}
	if fastRejectAfterRun {
		t.Fatal("expected @jest/globals module check to stay lazy during GetJestCallAnalysis")
	}

	cachedPtrAfterLint := utils.GlobalJestAliasIndexMapPointerForTest(lintCtx)
	analysisPtrAfterLint, fastRejectAfterLint := utils.JestCallAnalysisFastRejectStateForTest(
		utils.GetJestCallAnalysis(lintCtx),
	)
	if !fastRejectAfterLint {
		t.Fatal("expected ensureFastRejectState to run while parsing context(...) during lint")
	}
	if cachedPtrAfterLint != cachedPtrAfterRun {
		t.Fatalf("cached alias map pointer changed from %#x to %#x", cachedPtrAfterRun, cachedPtrAfterLint)
	}
	if analysisPtrAfterLint != cachedPtrAfterRun {
		t.Fatalf("post-lint analysis alias map pointer = %#x, want cached %#x", analysisPtrAfterLint, cachedPtrAfterRun)
	}

	if len(diagnostics) != 1 {
		t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diagnostics), diagnostics)
	}
	diag := diagnostics[0]
	if diag.Message.Id != "unexpectedExport" {
		t.Fatalf("diagnostic message id = %q, want unexpectedExport", diag.Message.Id)
	}
	line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(diag.SourceFile, diag.Range.Pos())
	if line != 0 || col != 0 {
		t.Fatalf("diagnostic position = line %d col %d, want line 1 col 1", line+1, col+1)
	}
}
