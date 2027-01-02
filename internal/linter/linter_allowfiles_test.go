package linter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestRunLinterInProgram_AllowFilesNil(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	lintedFiles := runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles < 2 {
		t.Errorf("Expected at least 2 files with nil allowFiles, got %d", lintedFiles)
	}
}

func TestRunLinterInProgram_AllowFilesSingle(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
		"c.ts": "const c = 3;",
	})

	lintedFileNames := []string{}
	lintedFiles := runLinterInCompilerProgram(program, []string{paths["a.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			lintedFileNames = append(lintedFileNames, sf.FileName().AsString())
			return noopRule()
		},
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 1 {
		t.Errorf("Expected 1 file, got %d", lintedFiles)
	}
	for _, name := range lintedFileNames {
		if !strings.HasSuffix(name, "a.ts") {
			t.Errorf("Expected only a.ts, got %s", name)
		}
	}
}

func TestRunLinterInProgram_AllowFilesMultiple(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
		"c.ts": "const c = 3;",
	})

	lintedFileNames := []string{}
	lintedFiles := runLinterInCompilerProgram(program, []string{paths["a.ts"], paths["c.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			lintedFileNames = append(lintedFileNames, sf.FileName().AsString())
			return noopRule()
		},
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 2 {
		t.Errorf("Expected 2 files, got %d", lintedFiles)
	}
	for _, name := range lintedFileNames {
		if strings.HasSuffix(name, "b.ts") {
			t.Errorf("b.ts should not be linted")
		}
	}
}

func TestRunLinterInProgram_AllowFilesEmpty(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	lintedFiles := runLinterInCompilerProgram(program, []string{}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 0 {
		t.Errorf("Expected 0 files with empty allowFiles, got %d", lintedFiles)
	}
}

func TestRunLinterInProgram_AllowFilesNotInProgram(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	nonexistent := tspath.NormalizePath(filepath.Join(t.TempDir(), "nonexistent.ts"))
	lintedFiles := runLinterInCompilerProgram(program, []string{nonexistent}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 0 {
		t.Errorf("Expected 0 files for nonexistent, got %d", lintedFiles)
	}
}

func TestRunLinterInProgram_AllowFilesNoRules(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	diagnostics := []rule.RuleDiagnostic{}
	lintedFiles := runLinterInCompilerProgram(program, []string{paths["a.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		false, func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	if lintedFiles != 1 {
		t.Errorf("Expected 1 file counted, got %d", lintedFiles)
	}
	if len(diagnostics) != 0 {
		t.Errorf("Expected 0 diagnostics, got %d", len(diagnostics))
	}
}

func TestRunLinterInProgram_AllowFilesPartialMatch(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	nonexistent := tspath.NormalizePath(filepath.Join(t.TempDir(), "nonexistent.ts"))
	lintedFileNames := []string{}
	lintedFiles := runLinterInCompilerProgram(program, []string{paths["a.ts"], nonexistent}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			lintedFileNames = append(lintedFileNames, sf.FileName().AsString())
			return noopRule()
		},
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 1 {
		t.Errorf("Expected 1 file (partial match), got %d", lintedFiles)
	}
}

func TestRunLinterInProgram_AllowFilesDuplicate(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	lintedFiles := runLinterInCompilerProgram(program, []string{paths["a.ts"], paths["a.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if lintedFiles != 1 {
		t.Errorf("Expected 1 file (dedup), got %d", lintedFiles)
	}
}

func TestRunLinter_AllowFilesIntegration(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	lintedFileNames := []string{}
	result, err := runLinterPositional([]*compiler.Program{program}, true, []string{paths["b.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			lintedFileNames = append(lintedFileNames, sf.FileName().AsString())
			return noopRule()
		},
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount != 1 {
		t.Errorf("Expected 1 file, got %d", result.LintedFileCount)
	}
}

func TestRunLinter_AllowFilesNilPassthrough(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	result, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		false, func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount < 2 {
		t.Errorf("Expected at least 2 files, got %d", result.LintedFileCount)
	}
}

func TestRunLinter_TargetFilesEmptyDoesNotScanProgram(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	called := false
	programs := wrapTestPrograms(program)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{nil},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			called = true
			return noopRule()
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       plan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if called {
		t.Fatal("GetRulesForFile should not be called for an empty target plan")
	}
	if result.LintedFileCount != 0 {
		t.Fatalf("expected zero linted files for an empty target plan, got %d", result.LintedFileCount)
	}

	targets := planTargets(plan)
	if len(targets) != 0 {
		t.Fatalf("PrepareLintPlan should also see zero files for an empty target plan, got %+v", targets)
	}
}

func TestRunLinter_TargetFilesCanSelectImportedNonRootFile(t *testing.T) {
	program, paths := createImportedNonRootProgram(t)
	target := paths["lib.ts"]

	var linted []string
	programs := wrapTestPrograms(program)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{target}},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			linted = append(linted, sf.FileName().AsString())
			return noopRule()
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       plan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount != 1 {
		t.Fatalf("expected exactly one imported non-root file to be linted, got %d", result.LintedFileCount)
	}
	if len(linted) != 1 || linted[0] != target {
		t.Fatalf("expected only lib.ts to be linted, got %v", linted)
	}

	targets := planTargets(plan)
	if len(targets) != 1 || targets[0].File.FileName().AsString() != target || len(targets[0].Rules) == 0 {
		t.Fatalf("PrepareLintPlan should mirror native exact targeting, got %+v", targets)
	}
}

func TestLintSingleFile_TargetsImportedNonRootFile(t *testing.T) {
	program, paths := createImportedNonRootProgram(t)
	target := paths["lib.ts"]

	var linted []string
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(program),
		File:    target,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			linted = append(linted, sf.FileName().AsString())
			return noopRule()
		},
	})

	if len(linted) != 1 || linted[0] != target {
		t.Fatalf("expected only imported lib.ts to be linted, got %v", linted)
	}
}

func createImportedNonRootProgram(t *testing.T) (*compiler.Program, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"main.ts":       "import { value } from './lib';\nconsole.log(value);\n",
		"lib.ts":        "export const value = 1;\n",
		"tsconfig.json": `{"files": ["main.ts"], "compilerOptions": {"module": "ESNext"}}`,
	}
	paths := make(map[string]string, len(files))
	for name, content := range files {
		fullPath := filepath.Join(dir, name)
		if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		paths[name] = tspath.NormalizePath(fullPath)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(dir, fs)
	program, err := hostfs.CreateProgram(true, fs, dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	return program, paths
}
