package loader

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	api "github.com/web-infra-dev/rslint/internal/api"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	default_rule "github.com/web-infra-dev/rslint/internal/plugins/import/rules/default"
	import_export "github.com/web-infra-dev/rslint/internal/plugins/import/rules/export"
	import_named "github.com/web-infra-dev/rslint/internal/plugins/import/rules/named"
	import_namespace "github.com/web-infra-dev/rslint/internal/plugins/import/rules/namespace"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_cycle"
	import_no_deprecated "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_deprecated"
	import_no_named_as_default "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_named_as_default"
	import_no_named_as_default_member "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_named_as_default_member"
	import_no_restricted_paths "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_restricted_paths"
	import_no_self_import "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_self_import"
	import_no_unresolved "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_unresolved"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
	"github.com/web-infra-dev/rslint/internal/utils/tsconfig"
)

func rootProgramTestPlan(dir string, names ...string) target.Plan {
	plan := target.Plan{Files: make([]target.File, 0, len(names))}
	for _, name := range names {
		fileName := tspath.NormalizePath(filepath.Join(dir, name))
		plan.Files = append(plan.Files, target.File{PathIdentity: rslintconfig.PathIdentity{Path: fileName,
			CanonicalPath: fileName}, ConfigDirectory: dir,
		})
	}
	return plan
}

func rootProgramTestBuildContext() *buildContext {
	return newBuildContext(bundled.WrapFS(cachedvfs.From(osvfs.FS())))
}

func compareProgramSyntaxDiagnostics(t *testing.T, legacy, direct []rule.RuleDiagnostic) {
	t.Helper()
	if len(legacy) != len(direct) {
		t.Fatalf("syntax diagnostic count differs: legacy=%d direct=%d", len(legacy), len(direct))
	}
	for i := range legacy {
		left, right := legacy[i], direct[i]
		if left.RuleName != right.RuleName || left.FilePath != right.FilePath ||
			left.Range != right.Range || left.Message.Description != right.Message.Description {
			t.Fatalf("syntax diagnostic %d differs:\nlegacy=%+v\ndirect=%+v", i, left, right)
		}
	}
}

func TestRootProgramsMatchCompatibilityProgram(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"package.json":  "{\"type\":\"module\"}",
		"a.js":          "import './b.js';\nimport './unselected.js';\nclass C { method(@dec value) {} }\n",
		"b.js":          "import './a.js';\nexport const value = 1;\n",
		"unselected.js": "export const unselected = 1;\n",
		"bad.ts":        "export const value: = 1;\n",
		"view.tsx":      "export const view = <div>;\n",
		"view.jsx":      "export const view = <div />;\n",
		"module.mts":    "import './b.js'; export const value: number = 1;\n",
		"module.mjs":    "import './b.js'; export const value = 1;\n",
		"common.cts":    "import './b.js'; export const value: number = 1;\n",
		"common.cjs":    "import './b.js'; export const value = 1;\n",
		"reference.ts":  "/// <reference path=\"./unselected.js\" />\nexport const value = 1;\n",
	})
	plan := rootProgramTestPlan(dir, "a.js", "b.js", "bad.ts", "common.cjs", "common.cts", "module.mjs", "module.mts", "reference.ts", "view.jsx", "view.tsx")
	rootFiles := make([]string, 0, len(plan.Files))
	for _, target := range plan.Files {
		rootFiles = append(rootFiles, target.Path)
	}

	legacyContext := rootProgramTestBuildContext()
	compatibility, err := createCompatibilityProgramForTest(rootFiles, true, dir, legacyContext)
	if err != nil {
		t.Fatalf("createCompatibilityProgramForTest: %v", err)
	}
	legacyProgram, err := lintprogram.NewFromBoundSources(compatibility, compatibility.SourceFiles())
	if err != nil {
		t.Fatalf("adapt compatibility Program: %v", err)
	}
	legacyDiagnostics := collectTargetSyntacticDiagnostics(
		[]*lintprogram.Program{legacyProgram},
		[][]string{rootFiles},
		false,
		false,
	)

	directContext := rootProgramTestBuildContext()
	programs, directDiagnostics, err := buildRootProgramsForTest(
		[][]target.File{plan.Files},
		dir,
		directContext,
		false, // Exercise the production parallel parse/bind path.
	)
	if err != nil {
		t.Fatalf("buildRootProgramsForTest: %v", err)
	}
	compareProgramSyntaxDiagnostics(t, legacyDiagnostics, directDiagnostics)
	if len(programs) != 1 || len(programs[0].SourceFiles()) != len(plan.Files) {
		t.Fatalf("source-only Program source count differs: programs=%d files=%d", len(programs), len(programs[0].SourceFiles()))
	}
	sourceProgram := programs[0]

	for i, target := range plan.Files {
		programFile := exactProgramSourceFile(compatibility, target.Path)
		directFile := sourceProgram.SourceFiles()[i]
		if programFile == nil || directFile == nil {
			t.Fatalf("missing source for %q: Program=%v direct=%v", target.Path, programFile != nil, directFile != nil)
		}
		if programFile.Text() != directFile.Text() || programFile.ScriptKind != directFile.ScriptKind {
			t.Fatalf("source text or ScriptKind differs for %q", target.Path)
		}
		if (programFile.ExternalModuleIndicator == nil) != (directFile.ExternalModuleIndicator == nil) {
			t.Fatalf("external-module detection differs for %q", target.Path)
		}
		if legacyMetadata := compatibility.GetSourceFileMetaData(programFile.PathKey()); legacyMetadata != sourceProgram.SourceFileMetadata(directFile) {
			t.Fatalf("source metadata differs for %q: legacy=%+v direct=%+v", target.Path, legacyMetadata, sourceProgram.SourceFileMetadata(directFile))
		}

		programAST, programErr := api.EncodeAST(programFile)
		directAST, directErr := api.EncodeAST(directFile)
		if programErr != nil || directErr != nil {
			t.Fatalf("EncodeAST for %q: Program=%v direct=%v", target.Path, programErr, directErr)
		}
		if !bytes.Equal(programAST, directAST) {
			t.Fatalf("bound AST differs for %q", target.Path)
		}

		for _, specifier := range programFile.Imports() {
			mode := compatibility.GetModeForUsageLocation(programFile, specifier)
			legacyResolution := compatibility.GetResolvedModule(programFile, specifier.Text(), mode)
			directResolution := sourceProgram.GetResolvedModule(directFile, specifier.Text(), mode)
			if legacyResolution == nil || directResolution == nil ||
				legacyResolution.ResolvedFileName != directResolution.ResolvedFileName ||
				legacyResolution.IsResolved() != directResolution.IsResolved() {
				t.Fatalf("module resolution differs for %q in %q: legacy=%+v direct=%+v", specifier.Text(), target.Path, legacyResolution, directResolution)
			}
			if legacyResolution.IsResolved() {
				legacySource := compatibility.GetSourceFileForResolvedModule(legacyResolution)
				directSource := sourceProgram.GetSourceFileForResolvedModule(directResolution.ResolvedFileName.AsString())
				if (legacySource == nil) != (directSource == nil) ||
					legacySource != nil && legacySource.FileName() != directSource.FileName() {
					t.Fatalf("resolved source lookup differs for %q", specifier.Text())
				}
			}
		}
	}
	unselected := tspath.ResolvePath(dir, "unselected.js")
	if compatibility.GetSourceFile(tspath.RootedFilePathFromAbsolute(unselected)) != nil || sourceProgram.GetSourceFile(unselected) != nil {
		t.Fatal("NoResolve Programs materialized an unselected dependency")
	}
}

func TestRootProgramsReportUnreadableTarget(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	targetPath := tspath.ResolvePath(dir, "missing.ts")
	_, _, err := buildRootProgramsForTest(
		[][]target.File{{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath,
			CanonicalPath: targetPath}, ConfigDirectory: dir,
		}}},
		dir,
		rootProgramTestBuildContext(),
		true,
	)
	want := fmt.Sprintf("program: could not read root %q", targetPath)
	if err == nil || err.Error() != want {
		t.Fatalf("unreadable root target error = %v, want %q", err, want)
	}
}

func TestRootProgramSupportsCrossFileImportRules(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a.ts": "import value from './b';\nexport const a = value;\n",
		"b.ts": "import './a';\nexport const b = 1;\n",
	})
	plan := rootProgramTestPlan(dir, "a.ts", "b.ts")
	programs, diagnostics, err := buildRootProgramsForTest(
		[][]target.File{plan.Files},
		dir,
		rootProgramTestBuildContext(),
		true,
	)
	if err != nil {
		t.Fatalf("buildRootProgramsForTest: %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected source-only Program syntax diagnostics: %+v", diagnostics)
	}
	if len(programs) != 1 {
		t.Fatalf("source-only Program count = %d, want 1", len(programs))
	}

	var cycleReports, defaultReports int
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs: programs,
		TargetsByProgram: [][]string{{
			plan.Files[0].Path,
			plan.Files[1].Path,
		}},
		SingleThreaded: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:     no_cycle.NoCycleRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if !lintprogram.FromContext(&ctx).IsValid() || lintprogram.FromContext(&ctx).CanProvideTypeChecker(ctx.SourceFile) {
							t.Fatal("source-only import rule received the wrong Program capabilities")
						}
						return no_cycle.NoCycleRule.Run(ctx, nil)
					},
				},
				{
					Name:     default_rule.DefaultRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return default_rule.DefaultRule.Run(ctx, nil)
					},
				},
			}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	result, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{Report: func(diagnostic rule.RuleDiagnostic) {
			switch diagnostic.RuleName {
			case no_cycle.NoCycleRule.Name:
				cycleReports++
			case default_rule.DefaultRule.Name:
				defaultReports++
			default:
				t.Errorf("unexpected source-only Program import diagnostic: %+v", diagnostic)
			}
		}},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != 2 || cycleReports != 2 || defaultReports != 1 {
		t.Fatalf(
			"source-only Program import results differ: files=%d cycles=%d defaults=%d",
			result.LintedFileCount,
			cycleReports,
			defaultReports,
		)
	}
}

type rootProgramBindOutcome struct {
	binding   LoadResult
	err       error
	panicText string
}

func runRootProgramBind(bind func() (LoadResult, error)) (outcome rootProgramBindOutcome) {
	defer func() {
		if value := recover(); value != nil {
			outcome.panicText = fmt.Sprint(value)
		}
	}()
	outcome.binding, outcome.err = bind()
	return outcome
}

func TestLoadCLIMatchesCompatibilityRootAdmission(t *testing.T) {
	tests := []struct {
		name          string
		fileName      string
		caseSensitive bool
		supported     bool
	}{
		{name: "custom extension", fileName: "target.vue", caseSensitive: true},
		{name: "extensionless", fileName: "target", caseSensitive: true},
		{name: "upper-case extension on case-sensitive FS", fileName: "target.TS", caseSensitive: true},
		{name: "upper-case extension on case-insensitive FS", fileName: "target.TS", caseSensitive: false, supported: true},
		{name: "json enabled by compatibility defaults", fileName: "target.json", caseSensitive: true, supported: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			const configDir = "/repo"
			targetPath := tspath.ResolvePath(configDir, test.fileName)
			newContext := func() *buildContext {
				fsys := newBindingIndexTestFS([]string{targetPath}, nil)
				fsys.caseSensitive = test.caseSensitive
				fsys.files[targetPath] = "const value = ;\n"
				return newBuildContext(fsys)
			}
			plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath,
				CanonicalPath: targetPath}, ConfigDirectory: configDir,
			}}}

			legacyContext := newContext()
			legacy := runRootProgramBind(func() (LoadResult, error) {
				return loadAPIForTest(ProjectSet{}, plan, configDir, legacyContext, true)
			})
			directContext := newContext()
			direct := runRootProgramBind(func() (LoadResult, error) {
				return sessionForTest(directContext).LoadCLI(ProjectSet{}, plan, configDir, true)
			})

			legacyError, directError := "", ""
			if legacy.err != nil {
				legacyError = legacy.err.Error()
			}
			if direct.err != nil {
				directError = direct.err.Error()
			}
			if !test.supported {
				if legacyError != directError || legacy.panicText != direct.panicText ||
					(legacyError == "" && legacy.panicText == "") {
					t.Fatalf("unsupported-root behavior differs: legacy=(%q, %q) direct=(%q, %q)", legacyError, legacy.panicText, directError, direct.panicText)
				}
				return
			}
			if legacy.err != nil || direct.err != nil || legacy.panicText != "" || direct.panicText != "" {
				t.Fatalf("supported root failed: legacy=(%v, %q) direct=(%v, %q)", legacy.err, legacy.panicText, direct.err, direct.panicText)
			}
			if len(direct.binding.compilerPrograms) != 0 || len(direct.binding.Programs) != 1 {
				t.Fatalf("supported root did not use root construction: compiler programs=%d Programs=%d", len(direct.binding.compilerPrograms), len(direct.binding.Programs))
			}
			legacyDiagnostics := collectTargetSyntacticDiagnostics(
				legacy.binding.Programs,
				legacy.binding.TargetsByProgram,
				false,
				false,
			)
			directDiagnostics := collectTargetSyntacticDiagnostics(
				direct.binding.Programs,
				direct.binding.TargetsByProgram,
				false,
				false,
			)
			compareProgramSyntaxDiagnostics(t, legacyDiagnostics, directDiagnostics)
		})
	}
}

type rootProgramExactCaseFS struct {
	*exactCaseProgramFS
	directories map[string]struct{}
}

func (fsys *rootProgramExactCaseFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if _, ok := fsys.directories[tspath.NormalizePath(path.AsString())]; ok {
		return true
	}
	return fsys.exactCaseProgramFS.DirectoryExists(path)
}

func TestRootProgramsIsolateCaseFoldedPackageScopes(t *testing.T) {
	const configDir = "/repo"
	const upper = "/repo/node_modules/Pkg/index.js"
	const lower = "/repo/node_modules/pkg/index.js"
	files := map[string]string{
		upper:                                 "const upper = ;\n",
		lower:                                 "const lower = ;\n",
		"/repo/node_modules/Pkg/package.json": "{\"type\":\"module\"}",
		"/repo/node_modules/pkg/package.json": "{\"type\":\"commonjs\"}",
	}
	directories := map[string]struct{}{
		"/": {}, "/repo": {}, "/repo/node_modules": {},
		"/repo/node_modules/Pkg": {}, "/repo/node_modules/pkg": {},
	}
	newFS := func() vfs.FS {
		return &rootProgramExactCaseFS{
			exactCaseProgramFS: &exactCaseProgramFS{FS: osvfs.FS(), files: files},
			directories:        directories,
		}
	}
	plan := target.Plan{Files: []target.File{
		{PathIdentity: rslintconfig.PathIdentity{Path: upper, CanonicalPath: upper}, ConfigDirectory: configDir},
		{PathIdentity: rslintconfig.PathIdentity{Path: lower, CanonicalPath: lower}, ConfigDirectory: configDir},
	}}

	legacyContext := newBuildContext(newFS())
	legacy, err := loadAPIForTest(ProjectSet{}, plan, configDir, legacyContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	directContext := newBuildContext(newFS())
	direct, err := sessionForTest(directContext).LoadCLI(ProjectSet{}, plan, configDir, true)
	if err != nil {
		t.Fatalf("prepareCLIForTest: %v", err)
	}
	if len(direct.Programs) != 2 {
		t.Fatalf("case-folded targets share a Program: Programs=%d", len(direct.Programs))
	}
	directDiagnostics := collectTargetSyntacticDiagnostics(
		direct.Programs,
		direct.TargetsByProgram,
		false,
		false,
	)
	legacyDiagnostics := collectTargetSyntacticDiagnostics(
		legacy.Programs,
		legacy.TargetsByProgram,
		false,
		false,
	)
	compareProgramSyntaxDiagnostics(t, legacyDiagnostics, directDiagnostics)

	directExternal := make(map[string]bool, 2)
	for _, sourceProgram := range direct.Programs {
		for _, file := range sourceProgram.SourceFiles() {
			directExternal[file.FileName().AsString()] = file.ExternalModuleIndicator != nil
		}
	}
	legacyExternal := make(map[string]bool, 2)
	for _, program := range legacy.Programs {
		for _, file := range program.SourceFiles() {
			legacyExternal[file.FileName().AsString()] = file.ExternalModuleIndicator != nil
		}
	}
	if !legacyExternal[upper] || legacyExternal[lower] ||
		directExternal[upper] != legacyExternal[upper] || directExternal[lower] != legacyExternal[lower] {
		t.Fatalf("package scope leaked across exact-case targets: legacy=%v direct=%v", legacyExternal, directExternal)
	}
}

func TestSourceOnlyProgramSyntaxDeduplicatesAgainstNonGoverningTypeCheckProgram(t *testing.T) {
	rootDir := t.TempDir()
	childDir := filepath.Join(rootDir, "child")
	writeProgramTestFiles(t, rootDir, map[string]string{
		"tsconfig.json":   "{\"include\":[\"child/target.ts\"]}",
		"child/target.ts": "let value: ;\n",
	})
	rootDir = tspath.NormalizePath(rootDir)
	childDir = tspath.NormalizePath(childDir)
	configMap := map[string]rslintconfig.RslintConfig{
		rootDir:  projectConfig("./tsconfig.json"),
		childDir: {},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fsys)
	set, err := buildProjectsForConfigs(configMap, true, buildContext)
	if err != nil {
		t.Fatalf("buildProjectsForConfigs: %v", err)
	}
	targetPath := tspath.ResolvePath(childDir, "target.ts")
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, childDir, targetPath)}}
	binding, err := sessionForTest(buildContext).LoadCLI(set, plan, rootDir, true)
	if err != nil {
		t.Fatalf("prepareCLIForTest: %v", err)
	}
	if len(binding.compilerPrograms) != 1 || len(binding.Programs) != 2 {
		t.Fatalf("fixture did not create a non-governing Program plus source-only Program: compiler=%d Programs=%d", len(binding.compilerPrograms), len(binding.Programs))
	}

	diagnostics := collectTargetSyntacticDiagnostics(
		binding.Programs,
		binding.TargetsByProgram,
		true,
		false,
	)
	diagnostics = append(
		diagnostics,
		collectProgramTypeDiagnostics(t, binding.Programs)...,
	)
	if len(diagnostics) < 2 {
		t.Fatalf("fixture did not produce cross-phase duplicate diagnostics: %+v", diagnostics)
	}
	diagnostics = deduplicateTypeScriptDiagnostics(diagnostics, fsys, preferredCallerPathsForTest(plan))
	if len(diagnostics) != 1 || diagnostics[0].RuleName != "TypeScript(TS1110)" || diagnostics[0].FilePath != targetPath {
		t.Fatalf("cross-phase diagnostic dedupe differs: %+v", diagnostics)
	}
}

func sessionForTest(context *buildContext) *Session {
	return &Session{context: context}
}

func buildProjectsForConfigs(
	configs map[string]rslintconfig.RslintConfig,
	singleThreaded bool,
	context *buildContext,
) (ProjectSet, error) {
	return sessionForTest(context).BuildProjects(ProjectBuildRequest{Configs: configs, Scope: AllDeclared, SingleThreaded: singleThreaded})
}

func buildProjectsForConfig(
	configDirectory string,
	config rslintconfig.RslintConfig,
	singleThreaded bool,
	context *buildContext,
) (ProjectSet, error) {
	return sessionForTest(context).BuildProjects(ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{configDirectory: config}, Scope: AllDeclared, SingleThreaded: singleThreaded})
}

func executeProjectPlanForTest(
	plan projectPlan,
	singleThreaded bool,
	context *buildContext,
) (ProjectSet, error) {
	return sessionForTest(context).executeProjectPlan(plan, singleThreaded)
}

func resolveTargetPlanForTest(
	configMap map[string]rslintconfig.RslintConfig,
	config rslintconfig.RslintConfig,
	currentDirectory string,
	scopes map[string]target.OwnerScope,
	fsys vfs.FS,
	allowFiles []string,
	allowDirs []string,
	singleThreaded bool,
) (target.Plan, error) {
	return target.Resolve(withGitPolicyForTest(target.Request{
		ConfigMap:       configMap,
		Config:          config,
		ConfigDirectory: currentDirectory,
		ScanRoot:        currentDirectory,
		OwnerScopes:     scopes,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities(allowFiles, fsys), Directories: rslintconfig.ResolveDirectoryIdentities(allowDirs, fsys),
		SingleThreaded: singleThreaded,
	}))
}

func preferredCallerPathsForTest(plan target.Plan) map[string]string {
	return plan.PreferredCallerPaths()
}

func loadAPIForTest(
	projects ProjectSet,
	plan target.Plan,
	currentDirectory string,
	context *buildContext,
	singleThreaded bool,
) (LoadResult, error) {
	return sessionForTest(context).LoadAPI(projects, plan, currentDirectory, singleThreaded)
}

func createCompatibilityProgramForTest(
	rootFileNames []string,
	singleThreaded bool,
	currentDirectory string,
	context *buildContext,
) (*compiler.Program, error) {
	program, err := context.createCompatibilityProgramWithSnapshots(
		singleThreaded,
		currentDirectory,
		lintprogram.SourceOnlyCompilerOptions(),
		rootFileNames,
		unboundSnapshotsReadWrite,
	)
	if err != nil {
		return nil, fmt.Errorf("create compatibility Program for %d lint target(s): %w", len(rootFileNames), err)
	}
	return program, nil
}

func buildRootProgramsForTest(
	groups [][]target.File,
	currentDirectory string,
	context *buildContext,
	singleThreaded bool,
) ([]*lintprogram.Program, []rule.RuleDiagnostic, error) {
	result := LoadResult{}
	if err := sessionForTest(context).appendRootPrograms(&result, groups, currentDirectory, singleThreaded); err != nil {
		return nil, nil, err
	}
	diagnostics := collectTargetSyntacticDiagnostics(result.Programs, result.TargetsByProgram, false, false)
	return result.Programs, diagnostics, nil
}

func collectTargetSyntacticDiagnostics(
	programs []*lintprogram.Program,
	targetsByProgram [][]string,
	typeCheck bool,
	typeCheckOnly bool,
) []rule.RuleDiagnostic {
	type diagnosticKey struct {
		path string
		code int32
		pos  int
		end  int
	}
	seen := make(map[diagnosticKey]struct{})
	var diagnostics []rule.RuleDiagnostic
	for index, sourceProgram := range programs {
		if index >= len(targetsByProgram) {
			continue
		}
		coveredByTypeCheck := typeCheck && sourceProgram.CanProvideProgramDiagnostics()
		for _, target := range targetsByProgram[index] {
			file := sourceProgram.GetSourceFile(target)
			if file == nil {
				continue
			}
			for _, diagnostic := range sourceProgram.SyntacticDiagnostics(context.Background(), file) {
				if coveredByTypeCheck || typeCheckOnly {
					continue
				}
				loc := diagnostic.Loc()
				key := diagnosticKey{file.FileName().AsString(), diagnostic.Code(), loc.Pos(), loc.End()}
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				diagnostics = append(diagnostics, rule.RuleDiagnostic{
					RuleName:     fmt.Sprintf("TypeScript(TS%d)", diagnostic.Code()),
					SourceFile:   file,
					FilePath:     file.FileName().AsString(),
					Range:        loc,
					Message:      rule.RuleMessage{Description: diagnostic.String()},
					Severity:     rule.SeverityError,
					Origin:       rule.DiagnosticOriginTypeScript,
					PreFormatted: true,
				})
			}
		}
	}
	return diagnostics
}

func deduplicateTypeScriptDiagnostics(
	diagnostics []rule.RuleDiagnostic,
	fsys vfs.FS,
	preferred ...map[string]string,
) []rule.RuleDiagnostic {
	type diagnosticKey struct {
		path string
		code string
		pos  int
		end  int
		text string
	}
	var preferredPaths map[string]string
	if len(preferred) > 0 {
		preferredPaths = preferred[0]
	}
	seen := make(map[diagnosticKey]int)
	result := make([]rule.RuleDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if diagnostic.Origin != rule.DiagnosticOriginTypeScript {
			result = append(result, diagnostic)
			continue
		}
		canonical := canonicalPathID(diagnostic.FilePath, fsys)
		key := diagnosticKey{
			path: canonical,
			code: diagnostic.RuleName,
			pos:  diagnostic.Range.Pos(),
			end:  diagnostic.Range.End(),
			text: diagnostic.Message.Description,
		}
		if existingIndex, exists := seen[key]; exists {
			preferredPath := preferredPaths[canonical]
			if preferredPath != "" && exactPathID(diagnostic.FilePath) == exactPathID(preferredPath) {
				result[existingIndex] = diagnostic
			}
			continue
		}
		seen[key] = len(result)
		result = append(result, diagnostic)
	}
	return result
}

func configuredRuleNameSet(rules []rule.ConfiguredRule) map[string]struct{} {
	result := make(map[string]struct{}, len(rules))
	for _, configured := range rules {
		result[configured.Name] = struct{}{}
	}
	return result
}

func withGitPolicyForTest(request target.Request) target.Request {
	if request.GitPolicy != nil {
		return request
	}
	root := request.ScanRoot
	if root == "" {
		root = request.ConfigDirectory
	}
	if request.Files == nil && request.Directories == nil {
		request.Directories = rslintconfig.ResolveDirectoryIdentities([]string{root}, request.FS)
	}
	request.GitPolicy = rslintconfig.CollectGitPolicy(request.Config, request.ConfigDirectory, request.FS, request.Files, request.Directories)
	return request
}

type canonicalDiagnostic struct {
	FilePath    string
	RuleName    string
	Pos         int
	End         int
	MessageID   string
	Description string
}

func canonicalizeDiagnostics(diags []rule.RuleDiagnostic) []canonicalDiagnostic {
	out := make([]canonicalDiagnostic, len(diags))
	for i, d := range diags {
		out[i] = canonicalDiagnostic{
			FilePath:    d.FilePath,
			RuleName:    d.RuleName,
			Pos:         d.Range.Pos(),
			End:         d.Range.End(),
			MessageID:   d.Message.Id,
			Description: d.Message.Description,
		}
	}
	slices.SortFunc(out, func(a, b canonicalDiagnostic) int {
		if c := cmp.Compare(a.FilePath, b.FilePath); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Pos, b.Pos); c != 0 {
			return c
		}
		if c := cmp.Compare(a.End, b.End); c != 0 {
			return c
		}
		if c := cmp.Compare(a.RuleName, b.RuleName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MessageID, b.MessageID); c != 0 {
			return c
		}
		return cmp.Compare(a.Description, b.Description)
	})
	return out
}

func crossFileParityRules(dir string) []rule.ConfiguredRule {
	settings := map[string]any{
		"import/docstyle": []any{"jsdoc", "tomdoc"},
	}
	env := &rule.RuleEnvironment{Settings: settings}
	configure := func(r rule.Rule, opts []any) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:                 r.Name,
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: r.RequiresCrossFileAST,
			Environment:          env,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return r.Run(ctx, opts)
			},
		}
	}
	return []rule.ConfiguredRule{
		configure(import_named.NamedRule, nil),
		configure(default_rule.DefaultRule, nil),
		configure(import_namespace.NamespaceRule, nil),
		configure(import_export.ExportRule, nil),
		configure(import_no_named_as_default.NoNamedAsDefaultRule, nil),
		configure(import_no_named_as_default_member.NoNamedAsDefaultMemberRule, nil),
		configure(import_no_deprecated.NoDeprecatedRule, nil),
		configure(no_cycle.NoCycleRule, nil),
		configure(no_cycle.NoCycleRule, []any{map[string]any{"maxDepth": 1}}),
		configure(import_no_self_import.NoSelfImportRule, nil),
		configure(import_no_restricted_paths.NoRestrictedPathsRule, []any{
			map[string]any{
				"basePath": dir,
				"zones": []any{
					map[string]any{
						"target": "./z_zone",
						"from":   "./a_restricted",
					},
				},
			},
		}),
	}
}

func lintProgramsWithRules(
	t *testing.T,
	programs []*lintprogram.Program,
	targetsByProgram [][]string,
	rules []rule.ConfiguredRule,
	singleThreaded bool,
) []rule.RuleDiagnostic {
	t.Helper()
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: targetsByProgram,
		SingleThreaded:   singleThreaded,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return rules
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	var mu sync.Mutex
	var diags []rule.RuleDiagnostic
	diags = append(diags, lintPlan.SyntacticDiagnostics(false)...)
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		LintPlan:       lintPlan,
		SingleThreaded: singleThreaded,
		Consumer: rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				mu.Lock()
				diags = append(diags, d)
				mu.Unlock()
			},
		},
	}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	return diags
}

func TestRootUniverseCrossFileAllEightRulesBitForBitParity(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := map[string]string{
		// External dependency and non-target helper (outside root universe).
		"node_modules/ext_dep/package.json": `{"name":"ext_dep","main":"index.d.ts"}`,
		"node_modules/ext_dep/index.d.ts":   "export declare const fromExt: number;\n",
		"non_target_helper.ts":              "export const helperVal = 1;\n",

		// Batch 0: restricted source, barrel, and cycle entry.
		"a_restricted/secret.ts": "export const secret = 1;\n",
		"b_barrel.ts":            "export { present, missingLeaf } from './k_leaf';\nexport * from './l_star';\nexport * from './m_empty';\nexport * as deepNs from './k_leaf';\n",

		// Batch 1: 3-hop cycle spanning batches + dynamic import undefined (unshadowed vs shadowed).
		"c_cycle1.ts": "import { c2 } from './f_cycle2';\nexport const c1 = c2;\n",
		"d_dyn1.ts":   "export const loadDyn = () => import('./h_dyn2', { with: undefined });\nexport const loadShadow = (undefined: number) => import('./i_dyn_shadow2', { with: undefined });\n",

		// Batch 2: deprecated exports (JSDoc + TomDoc + module @deprecated) & syntax-broken dep.
		"e_deprecated.ts": "/** @module e_deprecated\n * @deprecated module is legacy\n */\n/** @deprecated use newFn */\nexport function oldFn() { return 1; }\n// Deprecated: use tomNew\nexport const tomOld = 2;\nexport default function defOld() { return 3; }\n",
		"f_cycle2.ts":     "import { c3 } from './j_cycle3';\nexport const c2 = c3;\n",

		// Batch 3: export = namespace declaration + dynamic cycle partner.
		"g_export_eq.d.ts": "declare namespace LegacyNS {\n  /** @deprecated old prop */\n  export const legacyProp: number;\n  export const okProp: string;\n}\nexport = LegacyNS;\n",
		"h_dyn2.ts":        "import { loadDyn } from './d_dyn1';\nexport const h2 = loadDyn;\n",

		// Batch 4: shadowed dynamic non-cycle partner + cycle3 closing back to c_cycle1.
		"i_dyn_shadow2.ts": "import { loadShadow } from './d_dyn1';\nexport const i2 = loadShadow;\n",
		"j_cycle3.ts":      "import { c1 } from './c_cycle1';\nexport const c3 = c1;\n",

		// Batch 5: leaf exports + star duplicate + empty module + syntax error dependency.
		"k_leaf.ts":   "export const present = 1;\nexport const dupName = 'leaf';\nexport default function leafDefault() { return 1; }\n",
		"l_star.ts":   "export const dupName = 'star';\nexport const starOnly = 2;\n",
		"m_empty.ts":  "export {};\n",
		"n_broken.ts": "export const broken = ;\n",

		// Batch 6: consumer exercising ALL 8 cross-file rules + no-self-import + no-restricted-paths.
		"z_zone/consumer.ts": strings.Join([]string{
			"import { secret } from '../a_restricted/secret';",
			"import { present, missingLeaf, totallyMissing } from '../b_barrel';",
			"import missingDefault from '../l_star';",
			"import leafDefault from '../k_leaf';",
			"import dupName from '../k_leaf';",
			"import * as barrelNs from '../b_barrel';",
			"import * as emptyNs from '../m_empty';",
			"import defOld, { oldFn, tomOld } from '../e_deprecated';",
			"import legacyEq from '../g_export_eq';",
			"import { anything } from '../n_broken';",
			"import { fromExt } from 'ext_dep';",
			"import { helperVal } from '../non_target_helper';",
			"import './consumer';",
			"export const used = [",
			"  secret, present, missingLeaf, totallyMissing, missingDefault,",
			"  leafDefault.present, dupName, barrelNs.nope, barrelNs.deepNs.nopeDeep,",
			"  emptyNs, defOld(), oldFn(), tomOld, legacyEq.legacyProp, anything, fromExt, helperVal,",
			"];",
		}, "\n") + "\n",
		"z_zone/reexport_dup.ts": "export * from '../k_leaf';\nexport * from '../l_star';\nexport * from '../m_empty';\n",
	}
	writeProgramTestFiles(t, dir, diskFiles)

	rootRelPaths := []string{
		"a_restricted/secret.ts",
		"b_barrel.ts",
		"c_cycle1.ts",
		"d_dyn1.ts",
		"e_deprecated.ts",
		"f_cycle2.ts",
		"g_export_eq.d.ts",
		"h_dyn2.ts",
		"i_dyn_shadow2.ts",
		"j_cycle3.ts",
		"k_leaf.ts",
		"l_star.ts",
		"m_empty.ts",
		"n_broken.ts",
		"z_zone/consumer.ts",
		"z_zone/reexport_dup.ts",
	}
	roots := make([]string, len(rootRelPaths))
	for i, rel := range rootRelPaths {
		roots[i] = tspath.ResolvePath(dir, rel)
	}
	slices.Sort(roots)

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(dir, fsys)
	opts := lintprogram.SourceOnlyCompilerOptions()
	rules := crossFileParityRules(dir)

	// 1. Monolithic baseline (single Program containing all 16 files).
	monoProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: dir,
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("monolithic NewFromRoots: %v", err)
	}
	monoDiags := canonicalizeDiagnostics(lintProgramsWithRules(t, []*lintprogram.Program{monoProg}, [][]string{roots}, rules, true))

	// Ensure every single target rule actually fired in the fixture (non-vacuous parity!).
	firedRules := make(map[string]int)
	for _, d := range monoDiags {
		firedRules[d.RuleName]++
	}
	for _, requiredRule := range []string{
		"import/named",
		"import/default",
		"import/namespace",
		"import/export",
		"import/no-named-as-default",
		"import/no-named-as-default-member",
		"import/no-deprecated",
		"import/no-cycle",
		"import/no-self-import",
		"import/no-restricted-paths",
	} {
		if firedRules[requiredRule] == 0 {
			t.Fatalf("fixture did not trigger %q; fired=%v\ndiags=%+v", requiredRule, firedRules, monoDiags)
		}
	}
	// Verify dynamic import cycle fired on d_dyn1 <-> h_dyn2, and did NOT fire on i_dyn_shadow2.
	shadowPath := tspath.ResolvePath(dir, "i_dyn_shadow2.ts")
	dyn2Path := tspath.ResolvePath(dir, "h_dyn2.ts")
	sawDyn2Cycle := false
	for _, d := range monoDiags {
		if d.RuleName == "import/no-cycle" && d.FilePath == shadowPath {
			t.Fatalf("shadowed undefined dynamic import falsely reported a cycle: %+v", d)
		}
		if d.RuleName == "import/no-cycle" && d.FilePath == dyn2Path {
			sawDyn2Cycle = true
		}
	}
	if !sawDyn2Cycle {
		t.Fatalf("expected unshadowed undefined dynamic import cycle on %q; diags=%+v", dyn2Path, monoDiags)
	}

	// 2. Streamed with batchSize=2, both sequentially (dropping each batch before loading
	// the next!) and concurrently across goroutines.
	for _, concurrent := range []bool{false, true} {
		mode := "sequential"
		if concurrent {
			mode = "concurrent"
		}
		t.Run(mode, func(t *testing.T) {
			universe, univErr := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
				RootFileNames:    roots,
				Host:             host,
				CurrentDirectory: dir,
				CompilerOptions:  opts,
			})
			if univErr != nil {
				t.Fatalf("NewRootUniverse: %v", univErr)
			}

			const batchSize = 2
			var batches [][]string
			for start := 0; start < len(roots); start += batchSize {
				end := min(start+batchSize, len(roots))
				batches = append(batches, roots[start:end])
			}

			var mu sync.Mutex
			var streamedRaw []rule.RuleDiagnostic
			runBatch := func(batch []string) {
				prog, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:  batch,
					Universe:       universe,
					SingleThreaded: !concurrent,
				})
				if batchErr != nil {
					t.Errorf("batch NewFromRoots: %v", batchErr)
					return
				}
				diags := lintProgramsWithRules(t, []*lintprogram.Program{prog}, [][]string{batch}, rules, !concurrent)
				mu.Lock()
				streamedRaw = append(streamedRaw, diags...)
				mu.Unlock()
			}

			if !concurrent {
				for _, batch := range batches {
					runBatch(batch)
				}
			} else {
				var wg sync.WaitGroup
				for _, batch := range batches {
					wg.Go(func() { runBatch(batch) })
				}
				wg.Wait()
			}

			streamedDiags := canonicalizeDiagnostics(streamedRaw)
			if !slices.Equal(streamedDiags, monoDiags) {
				t.Fatalf("streamed (%s) diagnostics diverged from monolithic:\nstreamed (%d) = %+v\nmono (%d)     = %+v",
					mode, len(streamedDiags), streamedDiags, len(monoDiags), monoDiags)
			}
		})
	}
}

func TestPlanLoadsCrossFileStreamingReclaimsBatchASTsAndMatchesLoadCLI(t *testing.T) {
	const (
		totalFiles = unboundRootBatchSize + 8 // 200 files -> 2 batches: 192 + 8
		bodySize   = 32 * 1024
	)
	dir := tspath.NormalizePath(t.TempDir())
	padding := strings.Repeat("z", bodySize)

	diskFiles := make(map[string]string, totalFiles)
	paths := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := fmt.Sprintf("f_%03d.ts", i)
		var content string
		switch i {
		case 0:
			// Batch 0 imports from Batch 1 (missing export + deprecated export + cycle).
			content = fmt.Sprintf(
				"import defB, { okB, missingB, oldB } from './f_%03d';\nexport const pad = %q;\n/** @deprecated oldA */\nexport const oldA = 1;\nexport const okA = [defB, okB, missingB, oldB];\nexport default function defA() { return 1; }\n",
				totalFiles-1, padding,
			)
		case totalFiles - 1:
			// Batch 1 imports from Batch 0 (closing cycle + deprecated + named-as-default + namespace).
			content = fmt.Sprintf(
				"import okA, { oldA, missingA } from './f_000';\nimport * as nsA from './f_000';\nexport const pad = %q;\n/** @deprecated oldB */\nexport const oldB = 2;\nexport const okB = [okA, oldA, missingA, nsA.nopeA];\n",
				padding,
			)
		default:
			content = fmt.Sprintf("export const pad_%03d = %q;\n", i, padding)
		}
		diskFiles[name] = content
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	writeProgramTestFiles(t, dir, diskFiles)

	fsys := projectfs.NewCachedDiskFS()
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}
	plan := target.Plan{Files: targets}
	rules := crossFileParityRules(dir)

	// 1. Monolithic LoadCLI baseline.
	monoSession := NewSession(fsys)
	monoBinding, err := monoSession.LoadCLI(ProjectSet{}, plan, dir, true)
	if err != nil {
		t.Fatalf("LoadCLI: %v", err)
	}
	monoDiags := canonicalizeDiagnostics(lintProgramsWithRules(t, monoBinding.Programs, monoBinding.TargetsByProgram, rules, true))
	monoBinding = LoadResult{}

	// 2. Streamed PlanLoads with OneShot: true.
	streamSession := NewSession(fsys)
	loads, err := streamSession.PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  plan,
		Policies: policies,
		OneShot:  true,
	}, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 100 || loads[1].TargetCount != 100 {
		t.Fatalf("PlanLoads expected 2 balanced streamed batches (100 + 100), got loads=%d err=%v", len(loads), err)
	}

	var streamedCanon []canonicalDiagnostic
	batch0ASTs, batch0Texts := func() ([]weak.Pointer[ast.SourceFile], []weak.Pointer[byte]) {
		b0, loadErr := loads[0].Load()
		if loadErr != nil || len(b0.Programs) != 1 {
			t.Fatalf("batch 0 load: %+v, err=%v", b0, loadErr)
		}
		// Detach diagnostics immediately (matching RunPipeline's runNativeObservation
		// contract) so buffered RuleDiagnostic.SourceFile handles do not artificially
		// pin completed batch ASTs during the GC proof below.
		streamedCanon = append(streamedCanon, canonicalizeDiagnostics(lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, rules, true))...)
		sfs := b0.Programs[0].SourceFiles()
		astRefs := make([]weak.Pointer[ast.SourceFile], 0, len(sfs))
		textRefs := make([]weak.Pointer[byte], 0, len(sfs))
		for _, sf := range sfs {
			astRefs = append(astRefs, weak.Make(sf))
			textRefs = append(textRefs, weak.Make(unsafe.StringData(sf.Text())))
		}
		return astRefs, textRefs
	}()

	// All 192 batch-0 ASTs must be reclaimed BEFORE batch 1 even loads, even
	// though cross-file summaries, cycle graph, and the coherent raw-text
	// snapshot remain owned by the shared RootUniverse.
	deadline := time.Now().Add(5 * time.Second)
	for {
		liveASTs := 0
		for _, ref := range batch0ASTs {
			if ref.Value() != nil {
				liveASTs++
			}
		}
		if liveASTs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("batch 0 retained %d/%d ASTs after cross-file linting",
				liveASTs, len(batch0ASTs))
		}
		runtime.GC()
		runtime.Gosched()
	}

	func() {
		b1, loadErr := loads[1].Load()
		if loadErr != nil || len(b1.Programs) != 1 {
			t.Fatalf("batch 1 load: %+v, err=%v", b1, loadErr)
		}
		streamedCanon = append(streamedCanon, canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, rules, true))...)
	}()
	slices.SortFunc(streamedCanon, func(a, b canonicalDiagnostic) int {
		if c := cmp.Compare(a.FilePath, b.FilePath); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Pos, b.Pos); c != 0 {
			return c
		}
		if c := cmp.Compare(a.End, b.End); c != 0 {
			return c
		}
		if c := cmp.Compare(a.RuleName, b.RuleName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MessageID, b.MessageID); c != 0 {
			return c
		}
		return cmp.Compare(a.Description, b.Description)
	})
	streamedDiags := streamedCanon

	if len(monoDiags) == 0 {
		t.Fatal("expected non-empty cross-batch diagnostics")
	}
	if !slices.Equal(streamedDiags, monoDiags) {
		t.Fatalf("PlanLoads streamed cross-file diagnostics diverged from LoadCLI:\nstreamed (%d) = %+v\nmono (%d)     = %+v",
			len(streamedDiags), streamedDiags, len(monoDiags), monoDiags)
	}

	// Once the final batch finishes, the RootUniverse and all 192 raw 32 KiB
	// source-text buffers must be reclaimed even while streamSession and loads
	// remain reachable.
	textDeadline := time.Now().Add(5 * time.Second)
	for {
		liveTexts := 0
		for _, ref := range batch0Texts {
			if ref.Value() != nil {
				liveTexts++
			}
		}
		if liveTexts == 0 {
			break
		}
		if time.Now().After(textDeadline) {
			t.Fatalf("streamed RootUniverse retained %d/%d 32 KiB raw source buffers after final batch completed",
				liveTexts, len(batch0Texts))
		}
		runtime.GC()
		runtime.Gosched()
	}
	runtime.KeepAlive(streamSession)
	runtime.KeepAlive(loads)
}

func TestPlanLoadsCrossFileMidRunEditDeprecationParity(t *testing.T) {
	// Reproduce a mid-run edit of f_000.js between Batch 0 and Batch 1 across
	// both OneShot (direct host) and non-OneShot (transient snapshot host +
	// InvalidateSourceSnapshots):
	//   - Version 1: `export const x = 1; export const y = 2;` (neither deprecated)
	//   - Batch 0 loads & lints with import/named (warming fileExportRecord)
	//   - f_000.js is edited on disk to Version 2 (`/** @deprecated use newY */
	//     export const y = 2; export const x = 1;`)
	//   - Batch 1 runs import/no-deprecated on importers of x and y.
	// Because RootUniverse captures one coherent upfront raw-text snapshot on
	// first Load(), both batches observe Version 1 consistently (0 false
	// positives on x, and no cross-version skew).
	for _, tc := range []struct {
		name       string
		oneShot    bool
		invalidate bool
	}{
		{name: "one_shot", oneShot: true},
		{name: "snapshot_host_invalidated", oneShot: false, invalidate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const totalFiles = unboundRootBatchSize + 1 // 193 -> 2 streamed batches (192 + 1)
			dir := tspath.NormalizePath(t.TempDir())

			diskFiles := make(map[string]string, totalFiles+1)
			diskFiles["package.json"] = `{"type":"module"}`
			paths := make([]string, 0, totalFiles)
			for i := range totalFiles {
				name := fmt.Sprintf("f_%03d.js", i)
				var content string
				switch i {
				case 0:
					// Version 1: x clean at stmt 0, y clean at stmt 1, old deprecated at stmt 2.
					content = "export const x = 1;\nexport const y = 2;\n/** @deprecated use newOld */\nexport const old = 3;\n"
				case 1:
					// Batch 0 importer warms fileExportRecord for f_000.js via import/named
					// without extracting fileExportDocs yet.
					content = "import { x } from './f_000.js';\nexport const b = x;\n"
				case totalFiles - 1:
					// Batch 1 importer checks deprecation on x, y, and old.
					content = "import { x, y, old } from './f_000.js';\nexport const z = [x, y, old];\n"
				default:
					content = fmt.Sprintf("export const v_%03d = %d;\n", i, i)
				}
				diskFiles[name] = content
				paths = append(paths, tspath.ResolvePath(dir, name))
			}
			writeProgramTestFiles(t, dir, diskFiles)

			fsys := bundled.WrapFS(osvfs.FS())
			targets := make([]target.File, len(paths))
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
			for i, p := range paths {
				tf := testLintTarget(fsys, dir, p)
				targets[i] = tf
				policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
			}

			session := NewSession(fsys)
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:          ActiveOwners,
				Targets:        target.Plan{Files: targets},
				Policies:       policies,
				OneShot:        tc.oneShot,
				SingleThreaded: true,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads expected 2 streamed batches, got loads=%d err=%v", len(loads), err)
			}

			configureRule := func(r rule.Rule, opts []any) rule.ConfiguredRule {
				return rule.ConfiguredRule{
					Name:                 r.Name,
					Severity:             rule.SeverityError,
					RequiresCrossFileAST: r.RequiresCrossFileAST,
					Environment: &rule.RuleEnvironment{
						Settings: map[string]any{
							"import/docstyle": []any{"jsdoc", "tomdoc"},
						},
					},
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return r.Run(ctx, opts)
					},
				}
			}

			// Batch 0 runs import/named only (captures coherent Version 1 snapshot).
			batch0Rules := []rule.ConfiguredRule{configureRule(import_named.NamedRule, nil)}
			b0, err := loads[0].Load()
			if err != nil || len(b0.Programs) != 1 {
				t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
			}
			if diags := lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, batch0Rules, true); len(diags) != 0 {
				t.Fatalf("unexpected batch 0 diagnostics: %+v", diags)
			}
			b0 = LoadResult{}

			// Mid-run edit on disk: swap statement order and deprecate y only.
			v2 := "/** @deprecated use newY */\nexport const y = 2;\nexport const x = 1;\nexport const old = 3;\n"
			if err := os.WriteFile(filepath.Join(dir, "f_000.js"), []byte(v2), 0o600); err != nil {
				t.Fatalf("write f_000.js v2: %v", err)
			}
			if tc.invalidate {
				session.InvalidateSourceSnapshots()
			}

			// Batch 1 observes Version 1 coherently: 0 on x, 0 on y, 2 on old ('use newOld').
			batch1Rules := []rule.ConfiguredRule{configureRule(import_no_deprecated.NoDeprecatedRule, nil)}
			b1, err := loads[1].Load()
			if err != nil || len(b1.Programs) != 1 {
				t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
			}
			diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, batch1Rules, true))
			if len(diags) != 2 {
				t.Fatalf("expected 2 coherent Version-1 deprecation diagnostics (on old only, 0 on x and y), got %d: %+v", len(diags), diags)
			}
			sf := b1.Programs[0].GetSourceFile(paths[totalFiles-1])
			for _, diag := range diags {
				if !strings.Contains(diag.Description, "use newOld") {
					t.Fatalf("expected coherent Version-1 deprecation 'use newOld', got %+v", diag)
				}
				if got := sf.Text()[diag.Pos:diag.End]; got != "old" {
					t.Fatalf("expected deprecation diagnostic on 'old' (never 'x' or 'y'), got %q (%+v)", got, diag)
				}
			}
		})
	}
}

func TestPlanLoadsCrossFileMidRunEditNoCycleLineAccuracy(t *testing.T) {
	// Mid-run save of f_192.js between Batch 0 and Batch 1 prepending a new
	// non-cyclic import on line 1 must not cause Batch 1 to misreport line 1
	// for either default no-cycle or maxDepth: 1: both batches parse from the
	// coherent upfront raw-text snapshot.
	for _, tc := range []struct {
		name    string
		options []any
	}{
		{name: "default", options: nil},
		{name: "max_depth_1", options: []any{map[string]any{"maxDepth": 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const totalFiles = unboundRootBatchSize + 1 // 193 -> 2 streamed batches (192 + 1)
			dir := tspath.NormalizePath(t.TempDir())

			diskFiles := make(map[string]string, totalFiles+1)
			diskFiles["package.json"] = `{"type":"module"}`
			paths := make([]string, 0, totalFiles)
			for i := range totalFiles {
				name := fmt.Sprintf("f_%03d.js", i)
				var content string
				switch i {
				case 0:
					content = fmt.Sprintf("import { z } from './f_%03d.js';\nexport const a = z;\n", totalFiles-1)
				case 1:
					content = "export const leaf = 1;\n"
				case totalFiles - 1:
					content = "import { a } from './f_000.js';\nexport const z = a;\n"
				default:
					content = fmt.Sprintf("export const v_%03d = %d;\n", i, i)
				}
				diskFiles[name] = content
				paths = append(paths, tspath.ResolvePath(dir, name))
			}
			writeProgramTestFiles(t, dir, diskFiles)

			fsys := bundled.WrapFS(osvfs.FS())
			targets := make([]target.File, len(paths))
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
			for i, p := range paths {
				tf := testLintTarget(fsys, dir, p)
				targets[i] = tf
				policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
			}

			session := NewSession(fsys)
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:          ActiveOwners,
				Targets:        target.Plan{Files: targets},
				Policies:       policies,
				OneShot:        true,
				SingleThreaded: true,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads expected 2 streamed batches, got loads=%d err=%v", len(loads), err)
			}

			cycleRules := []rule.ConfiguredRule{{
				Name:                 no_cycle.NoCycleRule.Name,
				Severity:             rule.SeverityError,
				RequiresCrossFileAST: no_cycle.NoCycleRule.RequiresCrossFileAST,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return no_cycle.NoCycleRule.Run(ctx, tc.options)
				},
			}}

			b0, err := loads[0].Load()
			if err != nil || len(b0.Programs) != 1 {
				t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
			}
			_ = lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, cycleRules, true)
			b0 = LoadResult{}

			// Mid-run save of f_192.js: prepend a non-cyclic import on line 1.
			zPath := paths[totalFiles-1]
			v2 := "import { leaf } from './f_001.js';\nimport { a } from './f_000.js';\nexport const z = [leaf, a];\n"
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f_%03d.js", totalFiles-1)), []byte(v2), 0o600); err != nil {
				t.Fatalf("write f_192.js v2: %v", err)
			}

			b1, err := loads[1].Load()
			if err != nil || len(b1.Programs) != 1 {
				t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
			}
			b1Diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, cycleRules, true))
			if len(b1Diags) != 1 || b1Diags[0].FilePath != zPath {
				t.Fatalf("expected 1 import/no-cycle diagnostic on %s, got %+v", zPath, b1Diags)
			}
			sf := b1.Programs[0].GetSourceFile(zPath)
			reported := sf.Text()[b1Diags[0].Pos:b1Diags[0].End]
			if !strings.Contains(reported, "./f_000.js") || strings.Contains(reported, "./f_001.js") {
				t.Fatalf("expected cycle report on './f_000.js' (never './f_001.js'), got %q", reported)
			}
		})
	}
}

func TestPlanLoadsCrossFileMidRunTwoFileEditCoherence(t *testing.T) {
	// Reproduce saving two interdependent files (z_193.js and y_192.js) between
	// Batch 0 and Batch 1 where BOTH Version 1 and Version 2 are completely
	// clean across import/no-cycle (default & maxDepth: 1), import/default, and
	// import/named:
	//   - Version 1: a_000.js imports z_193.js (acyclic); y_192.js exports y;
	//     z_193.js imports { y } from y_192.js and exports default + ok.
	//   - Version 2: z_193.js exports default + ok2 (no import of y_192.js);
	//     y_192.js imports d, { ok2 } from z_193.js (direction reversed, still clean!).
	// Mixing Version 1's z_193.js with Version 2's y_192.js would produce 3
	// false positives (no-cycle, default/named). With RootUniverse's coherent
	// raw-text snapshot, Batch 0 and Batch 1 observe Version 1 with 0 diagnostics.
	const totalFiles = unboundRootBatchSize + 2 // 194 -> Batch 0 (192) + Batch 1 (2: y_192.js, z_193.js)
	dir := tspath.NormalizePath(t.TempDir())

	diskFiles := make(map[string]string, totalFiles+1)
	diskFiles["package.json"] = `{"type":"module"}`
	paths := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := fmt.Sprintf("f_%03d.js", i)
		var content string
		switch i {
		case 0:
			// Batch 0 warms z_193.js across all rules.
			content = fmt.Sprintf("import d, { ok } from './f_%03d.js';\nexport const a = [d, ok];\n", totalFiles-1)
		case totalFiles - 2:
			// y_192.js Version 1: clean leaf.
			content = "export const y = 1;\n"
		case totalFiles - 1:
			// z_193.js Version 1: imports y_192.js and exports default + ok.
			content = fmt.Sprintf("import { y } from './f_%03d.js';\nexport const ok = y;\nexport default ok;\n", totalFiles-2)
		default:
			content = fmt.Sprintf("export const v_%03d = %d;\n", i, i)
		}
		diskFiles[name] = content
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	writeProgramTestFiles(t, dir, diskFiles)

	fsys := bundled.WrapFS(osvfs.FS())
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}

	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("PlanLoads expected 2 streamed batches, got loads=%d err=%v", len(loads), err)
	}

	configure := func(r rule.Rule, opts []any) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:                 r.Name,
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: r.RequiresCrossFileAST,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return r.Run(ctx, opts)
			},
		}
	}
	rules := []rule.ConfiguredRule{
		configure(no_cycle.NoCycleRule, nil),
		configure(no_cycle.NoCycleRule, []any{map[string]any{"maxDepth": 1}}),
		configure(default_rule.DefaultRule, nil),
		configure(import_named.NamedRule, nil),
	}

	b0, err := loads[0].Load()
	if err != nil || len(b0.Programs) != 1 {
		t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
	}
	if diags := lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, rules, true); len(diags) != 0 {
		t.Fatalf("expected 0 batch 0 diagnostics on clean Version 1, got %+v", diags)
	}
	b0 = LoadResult{}

	// Save coherent Version 2 to disk reversing dependency direction between y_192.js and z_193.js.
	zV2 := "export const ok2 = 2;\nexport default ok2;\n"
	yV2 := fmt.Sprintf("import d, { ok2 } from './f_%03d.js';\nexport const y = [d, ok2];\n", totalFiles-1)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f_%03d.js", totalFiles-1)), []byte(zV2), 0o600); err != nil {
		t.Fatalf("write z v2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f_%03d.js", totalFiles-2)), []byte(yV2), 0o600); err != nil {
		t.Fatalf("write y v2: %v", err)
	}

	b1, err := loads[1].Load()
	if err != nil || len(b1.Programs) != 1 {
		t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
	}
	if diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, rules, true)); len(diags) != 0 {
		t.Fatalf("expected 0 false positives on Batch 1 after coherent two-file save, got %+v", diags)
	}
}

type failOncePathFS struct {
	vfs.FS
	targetPath string
	fail       atomic.Bool
	reads      atomic.Int32
}

func (f *failOncePathFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if tspath.NormalizePath(path.AsString()) == f.targetPath {
		f.reads.Add(1)
		if f.fail.Load() {
			return "", false
		}
	}
	return f.FS.ReadFile(path)
}

func TestPlanLoadsCrossFileUnreadableRootSurfacesErrorUpfront(t *testing.T) {
	// PlanLoads defers reading unbound root files until Load() is invoked, and
	// when the first Load() builds the RootUniverse snapshot, an unreadable root
	// in ANY batch (e.g. f_192.js in Batch 1) surfaces "could not read root"
	// immediately — matching monolithic NewFromRoots and never silently clearing
	// diagnostics on Batch 0 files.
	const totalFiles = unboundRootBatchSize + 1 // 193 -> Batch 0 (192) + Batch 1 (1)
	dir := tspath.NormalizePath(t.TempDir())

	diskFiles := make(map[string]string, totalFiles+1)
	diskFiles["package.json"] = `{"type":"module"}`
	paths := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := fmt.Sprintf("f_%03d.js", i)
		var content string
		switch i {
		case 0:
			content = fmt.Sprintf("import def from './f_%03d.js';\nexport const a = def;\n", totalFiles-1)
		case totalFiles - 1:
			content = "import { a } from './f_000.js';\nexport const z = a;\n"
		default:
			content = fmt.Sprintf("export const v_%03d = %d;\n", i, i)
		}
		diskFiles[name] = content
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	writeProgramTestFiles(t, dir, diskFiles)

	zPath := paths[totalFiles-1]
	fsys := &failOncePathFS{
		FS:         bundled.WrapFS(osvfs.FS()),
		targetPath: zPath,
	}
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}

	// Arm read failure on f_192.js BEFORE PlanLoads: PlanLoads itself must stay
	// deferred (0 reads of f_192.js), while loads[0].Load() must fail upfront
	// with "could not read root" instead of silently succeeding on Batch 0.
	fsys.fail.Store(true)
	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("PlanLoads expected 2 deferred batches without reading roots, got loads=%d err=%v", len(loads), err)
	}
	if fsys.reads.Load() != 0 {
		t.Fatalf("PlanLoads eagerly read f_192.js %d times before Load()", fsys.reads.Load())
	}

	if _, loadErr := loads[0].Load(); loadErr == nil || !strings.Contains(loadErr.Error(), "could not read root") {
		t.Fatalf("loads[0].Load() with unreadable f_192.js error = %v, want 'could not read root'", loadErr)
	}

	// Repeating Load() after all streamed cross-file batches have completed and
	// released the shared RootUniverse must return an explicit error rather than
	// silently constructing a standalone batch Program without universe context.
	fsys.fail.Store(false)
	completeSession := NewSession(fsys)
	completeLoads, err := completeSession.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(completeLoads) != 2 {
		t.Fatalf("PlanLoads expected 2 batches, got loads=%d err=%v", len(completeLoads), err)
	}
	if _, err := completeLoads[0].Load(); err != nil {
		t.Fatalf("completeLoads[0].Load(): %v", err)
	}
	if _, err := completeLoads[1].Load(); err != nil {
		t.Fatalf("completeLoads[1].Load(): %v", err)
	}
	if _, repeatErr := completeLoads[0].Load(); repeatErr == nil || !strings.Contains(repeatErr.Error(), "shared root universe is no longer available") {
		t.Fatalf("repeat Load() after universe release error = %v, want 'shared root universe is no longer available'", repeatErr)
	}
}

func TestPlanLoadsCrossFileDeletedRootResolvesCoherently(t *testing.T) {
	// Reproduce deleting a captured root file (z.js) between Batch 0 and Batch 1
	// when a directory index sibling (z/index.js) also exists:
	//   - Batch 0: p_000.js..p_191.js (does not reference z.js, leaving z.js
	//     not yet probed in the module resolver cache).
	//   - Batch 1: y.js (`import { oldName } from './z'`), z.js (`export const
	//     oldName = 1`), and z/index.js (`export const newName = 2`).
	//   - After Batch 0 loads, y.js is edited on disk to import `newName` from
	//     `./z/index.js` and z.js is deleted from disk on a cold file-existence FS.
	//   - RootUniverse's snapshot FS must still answer FileExists("z.js") == true
	//     so Batch 1 resolves `./z` to captured z.js (0 import/named diagnostics)
	//     instead of falling through to z/index.js.
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := make(map[string]string, unboundRootBatchSize+4)
	diskFiles["package.json"] = `{"type":"module"}`
	paths := make([]string, 0, unboundRootBatchSize+3)
	for i := range unboundRootBatchSize {
		name := fmt.Sprintf("p_%03d.js", i)
		diskFiles[name] = fmt.Sprintf("export const p_%03d = %d;\n", i, i)
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	diskFiles["y.js"] = "import { oldName } from './z';\nexport const y = oldName;\n"
	diskFiles["z.js"] = "export const oldName = 1;\n"
	diskFiles["z/index.js"] = "export const newName = 2;\n"
	paths = append(paths,
		tspath.ResolvePath(dir, "y.js"),
		tspath.ResolvePath(dir, "z.js"),
		tspath.ResolvePath(dir, "z/index.js"),
	)
	writeProgramTestFiles(t, dir, diskFiles)

	// Cold disk VFS (no cachedvfs FileExists cache) so any un-snapshotted
	// FileExists("z.js") probe would immediately miss after os.Remove.
	fsys := bundled.WrapFS(osvfs.FS())
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}

	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 98 || loads[1].TargetCount != 97 {
		t.Fatalf("PlanLoads expected 2 balanced streamed batches (98 + 97), got loads=%d err=%v", len(loads), err)
	}

	namedRules := []rule.ConfiguredRule{{
		Name:                 import_named.NamedRule.Name,
		Severity:             rule.SeverityError,
		RequiresCrossFileAST: import_named.NamedRule.RequiresCrossFileAST,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return import_named.NamedRule.Run(ctx, nil)
		},
	}}

	b0, err := loads[0].Load()
	if err != nil || len(b0.Programs) != 1 {
		t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
	}
	if diags := lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, namedRules, true); len(diags) != 0 {
		t.Fatalf("unexpected batch 0 diagnostics: %+v", diags)
	}
	b0 = LoadResult{}

	// Mid-run edit + deletion: update y.js and remove z.js on disk.
	if err := os.WriteFile(filepath.Join(dir, "y.js"), []byte("import { newName } from './z/index.js';\nexport const y = newName;\n"), 0o600); err != nil {
		t.Fatalf("rewrite y.js: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "z.js")); err != nil {
		t.Fatalf("remove z.js: %v", err)
	}

	b1, err := loads[1].Load()
	if err != nil || len(b1.Programs) != 1 {
		t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
	}
	if diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, namedRules, true)); len(diags) != 0 {
		t.Fatalf("expected 0 import/named diagnostics on Batch 1 after mid-run deletion of z.js, got %+v", diags)
	}
}

func TestPlanLoadsCrossFileCreatedShadowFilePreservesImportNamedError(t *testing.T) {
	// Reproduce creating a new shadowing file (z.js) mid-run between Batch 0
	// and Batch 1 when z/index.js is in the frozen root set:
	//   - Batch 0: 192 empty modules p_000.js..p_191.js
	//   - Batch 1: y.js (`import { missing } from './z'`, plus pre-existing
	//     non-root imports `./dep` and `ext-pkg`) and z/index.js (`export const other = 1`)
	//   - Pre-existing non-root files outside targets: dep.js and node_modules/ext-pkg/index.js
	//   - After Batch 0 loads, create z.js (`export const other = 2`) and
	//     newdir/created.js on disk before loading Batch 1.
	//   - RootUniverse's directory-listing snapshot must keep z.js absent so
	//     `./z` still resolves to captured z/index.js and import/named reports
	//     `missing not found in './z'`, while pre-existing non-root `./dep` and
	//     `ext-pkg` continue resolving cleanly.
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := make(map[string]string, unboundRootBatchSize+5)
	diskFiles["package.json"] = `{"type":"module"}`
	diskFiles["dep.js"] = "export const dep = 1;\n"
	diskFiles["node_modules/ext-pkg/package.json"] = `{"name":"ext-pkg","main":"./index.js"}`
	diskFiles["node_modules/ext-pkg/index.js"] = "export const ext = 2;\n"

	paths := make([]string, 0, unboundRootBatchSize+2)
	for i := range unboundRootBatchSize {
		name := fmt.Sprintf("p_%03d.js", i)
		diskFiles[name] = fmt.Sprintf("export const p_%03d = %d;\n", i, i)
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	diskFiles["y.js"] = "import { missing } from './z';\nimport { dep } from './dep';\nimport { ext } from 'ext-pkg';\nexport const y = [missing, dep, ext];\n"
	diskFiles["z/index.js"] = "export const other = 1;\n"
	paths = append(paths,
		tspath.ResolvePath(dir, "y.js"),
		tspath.ResolvePath(dir, "z/index.js"),
	)
	writeProgramTestFiles(t, dir, diskFiles)

	fsys := bundled.WrapFS(osvfs.FS())
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}

	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 97 || loads[1].TargetCount != 97 {
		t.Fatalf("PlanLoads expected 2 balanced streamed batches (97 + 97), got loads=%d err=%v", len(loads), err)
	}

	namedRules := []rule.ConfiguredRule{{
		Name:                 import_named.NamedRule.Name,
		Severity:             rule.SeverityError,
		RequiresCrossFileAST: import_named.NamedRule.RequiresCrossFileAST,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return import_named.NamedRule.Run(ctx, nil)
		},
	}}

	b0, err := loads[0].Load()
	if err != nil || len(b0.Programs) != 1 {
		t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
	}
	if diags := lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, namedRules, true); len(diags) != 0 {
		t.Fatalf("unexpected batch 0 diagnostics: %+v", diags)
	}
	b0 = LoadResult{}

	// Mid-run creation: add shadowing z.js and a new subdirectory/file on disk.
	if err := os.WriteFile(filepath.Join(dir, "z.js"), []byte("export const other = 2;\n"), 0o600); err != nil {
		t.Fatalf("create z.js: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "newdir"), 0o755); err != nil {
		t.Fatalf("mkdir newdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "newdir", "created.js"), []byte("export const c = 3;\n"), 0o600); err != nil {
		t.Fatalf("create newdir/created.js: %v", err)
	}

	b1, err := loads[1].Load()
	if err != nil || len(b1.Programs) != 1 {
		t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
	}
	yPath := tspath.ResolvePath(dir, "y.js")
	zIndexPath := tspath.ResolvePath(dir, "z/index.js")
	depPath := tspath.ResolvePath(dir, "dep.js")
	extPkgPath := tspath.ResolvePath(dir, "node_modules/ext-pkg/index.js")

	// Verify ./z resolved to captured z/index.js (NOT newly created z.js),
	// while pre-existing non-root ./dep and ext-pkg resolved cleanly.
	b1Prog := b1.Programs[0]
	ySF := b1Prog.GetSourceFile(yPath)
	imports := ySF.Imports()
	if len(imports) != 3 {
		t.Fatalf("expected 3 imports in y.js, got %d", len(imports))
	}
	zMode := b1Prog.GetModeForUsageLocation(ySF, imports[0])
	if res := b1Prog.GetResolvedModule(ySF, "./z", zMode); res == nil || res.ResolvedFileName.AsString() != zIndexPath {
		t.Fatalf("resolved ./z = %+v, want %q", res, zIndexPath)
	}
	depMode := b1Prog.GetModeForUsageLocation(ySF, imports[1])
	if res := b1Prog.GetResolvedModule(ySF, "./dep", depMode); res == nil || res.ResolvedFileName.AsString() != depPath {
		t.Fatalf("resolved ./dep = %+v, want %q", res, depPath)
	}
	extMode := b1Prog.GetModeForUsageLocation(ySF, imports[2])
	wantExtPkg := fsys.Realpath(tspath.RootedPathFromAbsolute(extPkgPath)).AsString()
	if wantExtPkg == "" {
		wantExtPkg = extPkgPath
	}
	if res := b1Prog.GetResolvedModule(ySF, "ext-pkg", extMode); res == nil || res.ResolvedFileName.AsString() != wantExtPkg {
		t.Fatalf("resolved ext-pkg = %+v, want %q", res, wantExtPkg)
	}

	diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, namedRules, true))
	if len(diags) != 1 || diags[0].FilePath != yPath || !strings.Contains(diags[0].Description, "missing") {
		t.Fatalf("expected 1 import/named diagnostic for 'missing' in %s, got %+v", yPath, diags)
	}
}

func TestPlanLoadsCrossFileUnicodeEquivalentSpellingsAcrossBatchThreshold(t *testing.T) {
	t.Parallel()

	const (
		nfdFileName = "cafe\u0301.js"
		nfcFileName = "caf\u00e9.js"
		nfdDirName  = "cafe\u0301"
		nfcDirName  = "caf\u00e9"
	)

	probeDir := t.TempDir()
	probeNFD := filepath.Join(probeDir, "probe_"+nfdFileName)
	probeNFC := filepath.Join(probeDir, "probe_"+nfcFileName)
	if err := os.WriteFile(probeNFD, []byte("probe"), 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	nfdInfo, err1 := os.Stat(probeNFD)
	nfcInfo, err2 := os.Stat(probeNFC)
	if err1 != nil || err2 != nil || !os.SameFile(nfdInfo, nfcInfo) {
		t.Skip("host filesystem treats Unicode NFC and NFD filenames as distinct")
	}

	namedRule := rule.ConfiguredRule{
		Name:                 import_named.NamedRule.Name,
		Severity:             rule.SeverityError,
		RequiresCrossFileAST: import_named.NamedRule.RequiresCrossFileAST,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return import_named.NamedRule.Run(ctx, nil)
		},
	}
	noUnresolvedCaseInsensitiveRule := rule.ConfiguredRule{
		Name:                 import_no_unresolved.NoUnresolvedRule.Name,
		Severity:             rule.SeverityError,
		RequiresCrossFileAST: import_no_unresolved.NoUnresolvedRule.RequiresCrossFileAST,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return import_no_unresolved.NoUnresolvedRule.Run(ctx, []any{map[string]any{"caseSensitive": false}})
		},
	}

	type scenario struct {
		name        string
		targetFiles map[string]string
		rules       []rule.ConfiguredRule
	}
	scenarios := []scenario{
		{
			name: "file shadows directory via NFC import of NFD file",
			targetFiles: map[string]string{
				nfdFileName:              "export const present = 1;\n",
				nfcDirName + "/index.js": "export const other = 2;\n",
				"y.js":                   "import { present } from './" + nfcDirName + "';\nexport const y = present;\n",
			},
			rules: []rule.ConfiguredRule{namedRule},
		},
		{
			name: "no-unresolved caseSensitive false and named on explicit NFC extension",
			targetFiles: map[string]string{
				nfdFileName: "export const present = 1;\n",
				"y.js":      "import { present } from './" + nfcFileName + "';\nexport const y = present;\n",
			},
			rules: []rule.ConfiguredRule{noUnresolvedCaseInsensitiveRule, namedRule},
		},
		{
			name: "directory alias via NFC import of NFD directory",
			targetFiles: map[string]string{
				nfdDirName + "/index.js": "export const present = 1;\n",
				"y.js":                   "import { present } from './" + nfcDirName + "';\nexport const y = present;\n",
			},
			rules: []rule.ConfiguredRule{noUnresolvedCaseInsensitiveRule, namedRule},
		},
	}

	for _, sc := range scenarios {
		for _, totalFiles := range []int{unboundRootBatchSize, unboundRootBatchSize + 1} {
			t.Run(fmt.Sprintf("%s/%d_files", sc.name, totalFiles), func(t *testing.T) {
				t.Parallel()

				dir := tspath.NormalizePath(t.TempDir())
				diskFiles := make(map[string]string, totalFiles+1)
				diskFiles["package.json"] = `{"type":"module"}`
				fillerCount := totalFiles - len(sc.targetFiles)
				paths := make([]string, 0, totalFiles)
				for i := range fillerCount {
					name := fmt.Sprintf("p_%03d.js", i)
					diskFiles[name] = fmt.Sprintf("export const p_%03d = %d;\n", i, i)
					paths = append(paths, tspath.ResolvePath(dir, name))
				}
				targetNames := make([]string, 0, len(sc.targetFiles))
				for rel, content := range sc.targetFiles {
					diskFiles[rel] = content
					targetNames = append(targetNames, rel)
				}
				slices.Sort(targetNames)
				for _, rel := range targetNames {
					paths = append(paths, tspath.ResolvePath(dir, rel))
				}
				writeProgramTestFiles(t, dir, diskFiles)

				fsys := projectfs.NewCachedDiskFS()
				targets := make([]target.File, len(paths))
				policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
				for i, p := range paths {
					tf := testLintTarget(fsys, dir, p)
					targets[i] = tf
					policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
				}

				req := ProjectBuildRequest{
					Scope:          ActiveOwners,
					Targets:        target.Plan{Files: targets},
					Policies:       policies,
					OneShot:        true,
					SingleThreaded: true,
				}
				session := NewSession(fsys)
				loads, err := session.PlanLoads(req, dir, false)
				if err != nil {
					t.Fatalf("PlanLoads: %v", err)
				}

				var allDiags []canonicalDiagnostic
				if totalFiles <= unboundRootBatchSize {
					if len(loads) != 0 {
						t.Fatalf("PlanLoads expected fallback (0 planned loads) for %d files, got %d", totalFiles, len(loads))
					}
					res, loadErr := session.LoadCLI(ProjectSet{}, req.Targets, dir, true)
					if loadErr != nil {
						t.Fatalf("LoadCLI: %v", loadErr)
					}
					allDiags = append(allDiags, canonicalizeDiagnostics(lintProgramsWithRules(t, res.Programs, res.TargetsByProgram, sc.rules, true))...)
				} else {
					if len(loads) != 2 {
						t.Fatalf("PlanLoads expected 2 streamed batches for %d files, got %d", totalFiles, len(loads))
					}
					for idx, load := range loads {
						res, loadErr := load.Load()
						if loadErr != nil {
							t.Fatalf("batch %d load: %v", idx, loadErr)
						}
						allDiags = append(allDiags, canonicalizeDiagnostics(lintProgramsWithRules(t, res.Programs, res.TargetsByProgram, sc.rules, true))...)
					}
				}
				if len(allDiags) != 0 {
					t.Fatalf("expected 0 diagnostics for %s (%d files), got %+v", sc.name, totalFiles, allDiags)
				}
			})
		}
	}
}

func TestPlanLoadsCrossFileUnicodeAtomicSaveAfterSiblingAlias(t *testing.T) {
	t.Parallel()

	const (
		nfdBName = "b-cafe\u0301.js"
		nfcBName = "b-caf\u00e9.js"
		nfdCName = "c-cafe\u0301.js"
		nfcCName = "c-caf\u00e9.js"
	)

	probeDir := t.TempDir()
	probeNFD := filepath.Join(probeDir, "probe_"+nfdBName)
	probeNFC := filepath.Join(probeDir, "probe_"+nfcBName)
	if err := os.WriteFile(probeNFD, []byte("probe"), 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	nfdInfo, err1 := os.Stat(probeNFD)
	nfcInfo, err2 := os.Stat(probeNFC)
	if err1 != nil || err2 != nil || !os.SameFile(nfdInfo, nfcInfo) {
		t.Skip("host filesystem treats Unicode NFC and NFD filenames as distinct")
	}

	// 193 source-only targets in one flat directory:
	//   Batch 0 (192): a.js (imports NFC ./b-caf\u00e9.js), b-cafe\u0301.js,
	//                  c-cafe\u0301.js, p_000.js..p_188.js
	//   Batch 1 (1):   z.js (imports NFC ./c-caf\u00e9.js)
	// After Batch 0 resolves ./b-caf\u00e9.js, atomically replace c-cafe\u0301.js
	// via temp file + os.Rename (new inode) and verify Batch 1 still resolves
	// ./c-caf\u00e9.js with 0 diagnostics and serves frozen snapshot content.
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := make(map[string]string, unboundRootBatchSize+2)
	diskFiles["package.json"] = `{"type":"module"}`
	diskFiles["a.js"] = "import { b } from './" + nfcBName + "';\nexport const a = b;\n"
	diskFiles[nfdBName] = "export const b = 1;\n"
	diskFiles[nfdCName] = "export const c = 2;\n"
	diskFiles["z.js"] = "import { c } from './" + nfcCName + "';\nexport const z = c;\n"

	paths := []string{
		tspath.ResolvePath(dir, "a.js"),
		tspath.ResolvePath(dir, nfdBName),
		tspath.ResolvePath(dir, nfdCName),
	}
	for i := range unboundRootBatchSize - 3 {
		name := fmt.Sprintf("p_%03d.js", i)
		diskFiles[name] = fmt.Sprintf("export const p_%03d = %d;\n", i, i)
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	paths = append(paths, tspath.ResolvePath(dir, "z.js"))
	writeProgramTestFiles(t, dir, diskFiles)

	fsys := projectfs.NewCachedDiskFS()
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(fsys, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	}

	rules := []rule.ConfiguredRule{
		{
			Name:                 import_no_unresolved.NoUnresolvedRule.Name,
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: import_no_unresolved.NoUnresolvedRule.RequiresCrossFileAST,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return import_no_unresolved.NoUnresolvedRule.Run(ctx, []any{map[string]any{"caseSensitive": false}})
			},
		},
		{
			Name:                 import_named.NamedRule.Name,
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: import_named.NamedRule.RequiresCrossFileAST,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return import_named.NamedRule.Run(ctx, nil)
			},
		},
	}

	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 97 || loads[1].TargetCount != 96 {
		t.Fatalf("PlanLoads expected 2 balanced streamed batches (97 + 96), got loads=%d err=%v", len(loads), err)
	}

	b0, err := loads[0].Load()
	if err != nil || len(b0.Programs) != 1 {
		t.Fatalf("batch 0 load: %+v, err=%v", b0, err)
	}
	if diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, rules, true)); len(diags) != 0 {
		t.Fatalf("unexpected batch 0 diagnostics: %+v", diags)
	}
	// Pre-warm cachedvfs.statCache with c-cafe\u0301.js's old inode before atomic
	// replace to verify live os.Lstat pair resolution is immune to stale stat cache.
	cNFDPath := tspath.ResolvePath(dir, nfdCName)
	cNFCPath := tspath.ResolvePath(dir, nfcCName)
	if info := fsys.Stat(tspath.RootedPathFromAbsolute(cNFDPath)); info == nil {
		t.Fatalf("expected non-nil pre-save Stat(%q)", cNFDPath)
	}
	b0 = LoadResult{}

	// Atomic editor save: write temp file and rename over c-cafe\u0301.js (new inode).
	tmpPath := filepath.Join(dir, "c.tmp")
	if err := os.WriteFile(tmpPath, []byte("export const mutated = 999;\n"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, nfdCName)); err != nil {
		t.Fatalf("atomic rename over %s: %v", nfdCName, err)
	}

	b1, err := loads[1].Load()
	if err != nil || len(b1.Programs) != 1 {
		t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
	}
	if diags := canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, rules, true)); len(diags) != 0 {
		t.Fatalf("expected 0 batch 1 diagnostics after atomic sibling save, got %+v", diags)
	}
	if got, ok := b1.Programs[0].FS().ReadFile(tspath.RootedFilePathFromAbsolute(cNFCPath)); !ok || got != "export const c = 2;\n" {
		t.Fatalf("ReadFile(%q) after atomic save = (%q, %v), want frozen snapshot content", cNFCPath, got, ok)
	}
}

type loaderProbeCountingFS struct {
	vfs.FS
	mu          sync.Mutex
	probedPaths []string
}

func (f *loaderProbeCountingFS) record(path string) {
	f.mu.Lock()
	f.probedPaths = append(f.probedPaths, path)
	f.mu.Unlock()
}

func (f *loaderProbeCountingFS) reset() {
	f.mu.Lock()
	f.probedPaths = nil
	f.mu.Unlock()
}

func (f *loaderProbeCountingFS) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.probedPaths)
}

func (f *loaderProbeCountingFS) FileExists(path tspath.RootedFilePath) bool {
	f.record(path.AsString())
	return f.FS.FileExists(path)
}

func (f *loaderProbeCountingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.record(path.AsString())
	return f.FS.DirectoryExists(path)
}

func (f *loaderProbeCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.record(path.AsString())
	return f.FS.ReadFile(path)
}

func (f *loaderProbeCountingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.record(path.AsString())
	return f.FS.Realpath(path)
}

func TestPlanLoadsStreamedNonUniverseSharedResolverAndGCReclamation(t *testing.T) {
	// Verify streamed non-universe (RequiresCrossFileAST: false, OneShot: true)
	// batches:
	//  1. Share one AST-free SharedResolver across sibling 192-file batches so
	//     Batch 1 avoids repeated package.json walks and node_modules resolution
	//     already warmed by Batch 0.
	//  2. Eagerly freeze each batch's direct import resolutions at Load() time so
	//     published Programs remain pinned to their creation generation even
	//     across external os.WriteFile + InvalidateSourceSnapshots().
	//  3. Reclaim BOTH completed batch ASTs AND 32 KiB raw source buffers before
	//     subsequent batches load, even after import/* rules populate the shared
	//     moduleResolutionCache.
	//  4. Match monolithic LoadCLI diagnostics bit-for-bit, work concurrently
	//     under -race, and handle mid-plan InvalidateSourceSnapshots cleanly.
	const (
		totalFiles = unboundRootBatchSize + 8 // 200 -> 2 batches (192 + 8)
		bodySize   = 32 * 1024
	)
	padding := strings.Repeat("p", bodySize)
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := make(map[string]string, totalFiles+4)
	diskFiles["package.json"] = `{"name":"stream-non-univ","version":"1.0.0","type":"module"}`
	diskFiles["node_modules/shared-pkg/package.json"] = `{"name":"shared-pkg","version":"1.0.0","types":"index.d.ts"}`
	diskFiles["node_modules/shared-pkg/index.d.ts"] = "export declare const sharedVal: number;\n"
	paths := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := fmt.Sprintf("src/f_%03d.ts", i)
		var content string
		if i == 0 || i == totalFiles-1 {
			content = fmt.Sprintf(
				"import { sharedVal } from 'shared-pkg';\nimport './f_%03d';\nexport const v = [sharedVal, %q];\n",
				i, padding,
			)
		} else {
			content = fmt.Sprintf(
				"import { sharedVal } from 'shared-pkg';\nexport const v = [sharedVal, %q];\n",
				padding,
			)
		}
		diskFiles[name] = content
		paths = append(paths, tspath.ResolvePath(dir, name))
	}
	writeProgramTestFiles(t, dir, diskFiles)

	selfImportRules := []rule.ConfiguredRule{{
		Name:                 import_no_self_import.NoSelfImportRule.Name,
		Severity:             rule.SeverityError,
		RequiresCrossFileAST: import_no_self_import.NoSelfImportRule.RequiresCrossFileAST,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return import_no_self_import.NoSelfImportRule.Run(ctx, nil)
		},
	}}

	// Monolithic LoadCLI baseline.
	baseFS := bundled.WrapFS(osvfs.FS())
	targets := make([]target.File, len(paths))
	policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
	for i, p := range paths {
		tf := testLintTarget(baseFS, dir, p)
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: false}
	}
	plan := target.Plan{Files: targets}
	monoBinding, err := NewSession(baseFS).LoadCLI(ProjectSet{}, plan, dir, true)
	if err != nil {
		t.Fatalf("LoadCLI: %v", err)
	}
	monoDiags := canonicalizeDiagnostics(lintProgramsWithRules(t, monoBinding.Programs, monoBinding.TargetsByProgram, selfImportRules, true))
	if len(monoDiags) != 2 {
		t.Fatalf("expected 2 self-import diagnostics in monolithic baseline, got %+v", monoDiags)
	}
	monoBinding = LoadResult{}

	// Streamed PlanLoads with single-threaded cold FS (no cachedvfs) to observe
	// exact package.json and node_modules cache hits across sibling batches.
	// When RSLINT_DISABLE_PROGRAM_METADATA_CACHE=1 is set on a raw non-SourceView
	// FS, writes through Session.FS() cannot be observed, so resolver sharing is
	// intentionally skipped to preserve soundness.
	tracksWrites := os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") == ""
	countingFS := &loaderProbeCountingFS{FS: baseFS}
	streamSession := NewSession(countingFS)
	loads, err := streamSession.PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        plan,
		Policies:       policies,
		OneShot:        true,
		SingleThreaded: true,
	}, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 100 || loads[1].TargetCount != 100 {
		t.Fatalf("PlanLoads expected 2 balanced streamed batches (100 + 100), got loads=%d err=%v", len(loads), err)
	}

	var streamedDiags []canonicalDiagnostic
	batch0ASTs, batch0Texts := func() ([]weak.Pointer[ast.SourceFile], []weak.Pointer[byte]) {
		countingFS.reset()
		b0, loadErr := loads[0].Load()
		if loadErr != nil || len(b0.Programs) != 1 {
			t.Fatalf("batch 0 load: %+v, err=%v", b0, loadErr)
		}
		// Batch 0 eagerly resolves its direct imports during Load(), freezing
		// its resolutions to its creation generation and warming SharedResolver.
		streamedDiags = append(streamedDiags, canonicalizeDiagnostics(lintProgramsWithRules(t, b0.Programs, b0.TargetsByProgram, selfImportRules, true))...)
		sfs := b0.Programs[0].SourceFiles()
		astRefs := make([]weak.Pointer[ast.SourceFile], 0, len(sfs))
		textRefs := make([]weak.Pointer[byte], 0, len(sfs))
		for _, sf := range sfs {
			astRefs = append(astRefs, weak.Make(sf))
			textRefs = append(textRefs, weak.Make(unsafe.StringData(sf.Text())))
		}
		return astRefs, textRefs
	}()

	// All 192 Batch 0 ASTs AND 32 KiB raw source buffers must be reclaimed
	// BEFORE Batch 1 even loads (SharedResolver detaches cached keys via strings.Clone).
	deadline := time.Now().Add(5 * time.Second)
	for {
		liveASTs, liveTexts := 0, 0
		for _, ref := range batch0ASTs {
			if ref.Value() != nil {
				liveASTs++
			}
		}
		for _, ref := range batch0Texts {
			if ref.Value() != nil {
				liveTexts++
			}
		}
		if liveASTs == 0 && liveTexts == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("non-universe streamed batch 0 retained memory before batch 1: liveASTs=%d/%d liveTexts=%d/%d",
				liveASTs, len(batch0ASTs), liveTexts, len(batch0Texts))
		}
		runtime.GC()
		runtime.Gosched()
	}

	// Batch 1 must hit the warm SharedResolver when write tracking is active:
	// ZERO package.json probes during Load() and ZERO node_modules/shared-pkg
	// probes during linting!
	countingFS.reset()
	b1, err := loads[1].Load()
	if err != nil || len(b1.Programs) != 1 {
		t.Fatalf("batch 1 load: %+v, err=%v", b1, err)
	}
	if tracksWrites {
		for _, p := range countingFS.snapshot() {
			if strings.HasSuffix(p, "/package.json") || strings.Contains(p, "node_modules") {
				t.Fatalf("batch 1 Load() probed %q despite SharedResolver warmed by batch 0", p)
			}
		}
	}
	countingFS.reset()
	streamedDiags = append(streamedDiags, canonicalizeDiagnostics(lintProgramsWithRules(t, b1.Programs, b1.TargetsByProgram, selfImportRules, true))...)
	if tracksWrites {
		for _, p := range countingFS.snapshot() {
			if strings.Contains(p, "shared-pkg") {
				t.Fatalf("batch 1 linting re-probed cached 'shared-pkg' path %q", p)
			}
		}
	}
	b1 = LoadResult{}

	slices.SortFunc(streamedDiags, func(a, b canonicalDiagnostic) int {
		if c := cmp.Compare(a.FilePath, b.FilePath); c != 0 {
			return c
		}
		return cmp.Compare(a.Pos, b.Pos)
	})
	if !slices.Equal(streamedDiags, monoDiags) {
		t.Fatalf("streamed non-universe diagnostics diverged from LoadCLI:\nstreamed=%+v\nmono=%+v", streamedDiags, monoDiags)
	}
	runtime.KeepAlive(streamSession)
	runtime.KeepAlive(loads)

	// Concurrent non-universe batch Load() + concurrent linting under -race.
	t.Run("concurrent_batches_and_invalidation", func(t *testing.T) {
		concSession := NewSession(baseFS)
		concLoads, planErr := concSession.PlanLoads(ProjectBuildRequest{
			Scope:    ActiveOwners,
			Targets:  plan,
			Policies: policies,
			OneShot:  true,
		}, dir, false)
		if planErr != nil || len(concLoads) != 2 {
			t.Fatalf("PlanLoads concurrent: loads=%d err=%v", len(concLoads), planErr)
		}
		var wg sync.WaitGroup
		errCh := make(chan error, len(concLoads))
		for idx, load := range concLoads {
			wg.Add(1)
			go func(i int, l ProgramLoad) {
				defer wg.Done()
				res, lErr := l.Load()
				if lErr != nil {
					errCh <- fmt.Errorf("batch %d Load: %w", i, lErr)
					return
				}
				_ = lintProgramsWithRules(t, res.Programs, res.TargetsByProgram, selfImportRules, false)
			}(idx, load)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		// Verify Batch 1 observes updated package.json (v1.d.ts -> v2.d.ts) and a
		// newly created module file (src/added.ts) across:
		//  1. InvalidateSourceSnapshots() under default metadata caching,
		//  2. InvalidateSourceSnapshots() with RSLINT_DISABLE_PROGRAM_METADATA_CACHE=1,
		//  3. In-generation Session.FS().WriteFile(...) under both single- and multi-threaded plans,
		//     both with default metadata caching and with RSLINT_DISABLE_PROGRAM_METADATA_CACHE=1
		//     (for raw non-SourceView FS and SourceView FS),
		//  4. Cold (not yet queried) Batch 0 Programs staying pinned to v1.d.ts across Session.FS().WriteFile.
		for _, tc := range []struct {
			name                 string
			disableMetadataCache bool
			useSessionFSWrite    bool
			useSourceViewFS      bool
			coldBatch0           bool
			singleThreaded       bool
		}{
			{name: "invalidate_default_env", singleThreaded: true},
			{name: "invalidate_metadata_cache_disabled", disableMetadataCache: true, singleThreaded: true},
			{name: "session_fs_write_single_threaded", useSessionFSWrite: true, singleThreaded: true},
			{name: "session_fs_write_parallel", useSessionFSWrite: true, singleThreaded: false},
			{name: "session_fs_write_single_threaded_metadata_cache_disabled", disableMetadataCache: true, useSessionFSWrite: true, singleThreaded: true},
			{name: "session_fs_write_parallel_metadata_cache_disabled", disableMetadataCache: true, useSessionFSWrite: true, singleThreaded: false},
			{name: "session_fs_write_source_view_metadata_cache_disabled", disableMetadataCache: true, useSessionFSWrite: true, useSourceViewFS: true, singleThreaded: true},
			{name: "cold_batch0_external_write_default_env", coldBatch0: true, singleThreaded: true},
			{name: "cold_batch0_external_write_cached_disk", coldBatch0: true, useSourceViewFS: true, singleThreaded: true},
			{name: "cold_batch0_external_write_metadata_cache_disabled", disableMetadataCache: true, coldBatch0: true, singleThreaded: true},
			{name: "cold_batch0_session_fs_write_default_env", useSessionFSWrite: true, coldBatch0: true, singleThreaded: true},
			{name: "cold_batch0_session_fs_write_metadata_cache_disabled", disableMetadataCache: true, useSessionFSWrite: true, coldBatch0: true, singleThreaded: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.disableMetadataCache {
					t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
				}
				mutDir := tspath.NormalizePath(t.TempDir())
				const mutFiles = unboundRootBatchSize + 2
				mutDisk := make(map[string]string, mutFiles+5)
				mutDisk["package.json"] = `{"name":"mut-app","version":"1.0.0","type":"module"}`
				mutDisk["node_modules/shared-pkg/package.json"] = `{"name":"shared-pkg","version":"1.0.0","types":"v1.d.ts"}`
				mutDisk["node_modules/shared-pkg/v1.d.ts"] = "export declare const v1: number;\n"
				mutDisk["node_modules/shared-pkg/v2.d.ts"] = "export declare const v2: number;\n"
				mutPaths := make([]string, 0, mutFiles)
				for i := range mutFiles {
					rel := fmt.Sprintf("src/m_%03d.ts", i)
					mutDisk[rel] = fmt.Sprintf("import 'shared-pkg';\nimport './added';\nexport const x = %d;\n", i)
					mutPaths = append(mutPaths, tspath.ResolvePath(mutDir, rel))
				}
				writeProgramTestFiles(t, mutDir, mutDisk)

				var mutFS vfs.FS
				if tc.useSourceViewFS {
					mutFS = projectfs.NewCachedDiskFS()
				} else {
					mutFS = bundled.WrapFS(osvfs.FS())
				}
				mutTargets := make([]target.File, len(mutPaths))
				mutPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(mutPaths))
				for i, p := range mutPaths {
					tf := testLintTarget(mutFS, mutDir, p)
					mutTargets[i] = tf
					mutPolicies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: false}
				}
				rotSession := NewSession(mutFS)
				rotLoads, rotErr := rotSession.PlanLoads(ProjectBuildRequest{
					Scope:          ActiveOwners,
					Targets:        target.Plan{Files: mutTargets},
					Policies:       mutPolicies,
					OneShot:        true,
					SingleThreaded: tc.singleThreaded,
				}, mutDir, false)
				if rotErr != nil || len(rotLoads) != 2 {
					t.Fatalf("PlanLoads(%s): loads=%d err=%v", tc.name, len(rotLoads), rotErr)
				}

				b0Rot, err := rotLoads[0].Load()
				if err != nil || len(b0Rot.Programs) != 1 {
					t.Fatalf("batch 0 Load: %+v err=%v", b0Rot, err)
				}
				sf0 := b0Rot.Programs[0].GetSourceFile(mutPaths[0])
				if sf0 == nil || len(sf0.Imports()) != 2 {
					t.Fatalf("unexpected batch 0 source file: %+v", sf0)
				}
				v1Path := mutFS.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(mutDir, "node_modules/shared-pkg/v1.d.ts"))).AsString()
				if v1Path == "" {
					v1Path = tspath.ResolvePath(mutDir, "node_modules/shared-pkg/v1.d.ts")
				}
				if !tc.coldBatch0 {
					pkgRes0 := b0Rot.Programs[0].GetResolvedModule(sf0, "shared-pkg", b0Rot.Programs[0].GetModeForUsageLocation(sf0, sf0.Imports()[0]))
					if pkgRes0 == nil || pkgRes0.ResolvedFileName.AsString() != v1Path {
						t.Fatalf("batch 0 shared-pkg = %+v, want %q", pkgRes0, v1Path)
					}
					addRes0 := b0Rot.Programs[0].GetResolvedModule(sf0, "./added", b0Rot.Programs[0].GetModeForUsageLocation(sf0, sf0.Imports()[1]))
					if addRes0 != nil && addRes0.IsResolved() {
						t.Fatalf("batch 0 ./added unexpectedly resolved: %+v", addRes0)
					}
				}

				// Mutate package.json (v1.d.ts -> v2.d.ts) and create src/added.ts.
				pkgJSONPath := tspath.ResolvePath(mutDir, "node_modules/shared-pkg/package.json")
				addedPath := tspath.ResolvePath(mutDir, "src/added.ts")
				updatedPkgJSON := `{"name":"shared-pkg","version":"2.0.0","types":"v2.d.ts"}`
				addedBody := "export const added = 1;\n"
				if tc.useSessionFSWrite {
					if err := rotSession.FS().WriteFile(tspath.RootedFilePathFromAbsolute(pkgJSONPath), updatedPkgJSON); err != nil {
						t.Fatalf("Session.FS().WriteFile(package.json): %v", err)
					}
					if err := rotSession.FS().WriteFile(tspath.RootedFilePathFromAbsolute(addedPath), addedBody); err != nil {
						t.Fatalf("Session.FS().WriteFile(added.ts): %v", err)
					}
				} else {
					if err := os.WriteFile(filepath.FromSlash(pkgJSONPath), []byte(updatedPkgJSON), 0o600); err != nil {
						t.Fatalf("WriteFile(package.json): %v", err)
					}
					if err := os.WriteFile(filepath.FromSlash(addedPath), []byte(addedBody), 0o600); err != nil {
						t.Fatalf("WriteFile(added.ts): %v", err)
					}
					rotSession.InvalidateSourceSnapshots()
				}

				if tc.coldBatch0 {
					// Cold Batch 0 published before the write must stay pinned to v1.d.ts and unresolved ./added.
					pkgRes0 := b0Rot.Programs[0].GetResolvedModule(sf0, "shared-pkg", b0Rot.Programs[0].GetModeForUsageLocation(sf0, sf0.Imports()[0]))
					if pkgRes0 == nil || pkgRes0.ResolvedFileName.AsString() != v1Path {
						t.Fatalf("cold batch 0 shared-pkg after write = %+v, want %q", pkgRes0, v1Path)
					}
					addRes0 := b0Rot.Programs[0].GetResolvedModule(sf0, "./added", b0Rot.Programs[0].GetModeForUsageLocation(sf0, sf0.Imports()[1]))
					if addRes0 != nil && addRes0.IsResolved() {
						t.Fatalf("cold batch 0 ./added after write unexpectedly resolved: %+v", addRes0)
					}
				}

				// Batch 1 must observe v2.d.ts and src/added.ts via a fresh resolver.
				b1Rot, err := rotLoads[1].Load()
				if err != nil || len(b1Rot.Programs) != 1 {
					t.Fatalf("batch 1 Load: %+v err=%v", b1Rot, err)
				}
				sf1 := b1Rot.Programs[0].GetSourceFile(mutPaths[mutFiles-1])
				if sf1 == nil || len(sf1.Imports()) != 2 {
					t.Fatalf("unexpected batch 1 source file: %+v", sf1)
				}
				v2Path := mutFS.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(mutDir, "node_modules/shared-pkg/v2.d.ts"))).AsString()
				if v2Path == "" {
					v2Path = tspath.ResolvePath(mutDir, "node_modules/shared-pkg/v2.d.ts")
				}
				pkgRes1 := b1Rot.Programs[0].GetResolvedModule(sf1, "shared-pkg", b1Rot.Programs[0].GetModeForUsageLocation(sf1, sf1.Imports()[0]))
				if pkgRes1 == nil || pkgRes1.ResolvedFileName.AsString() != v2Path {
					t.Fatalf("batch 1 shared-pkg = %+v, want %q", pkgRes1, v2Path)
				}
				addRes1 := b1Rot.Programs[0].GetResolvedModule(sf1, "./added", b1Rot.Programs[0].GetModeForUsageLocation(sf1, sf1.Imports()[1]))
				if addRes1 == nil || !addRes1.IsResolved() || addRes1.ResolvedFileName.AsString() != addedPath {
					t.Fatalf("batch 1 ./added = %+v, want %q", addRes1, addedPath)
				}
			})
		}

		// Verify wrapped non-comparable filesystems fall back cleanly to private resolvers without panicking.
		t.Run("wrapped_non_comparable_fs_fallback", func(t *testing.T) {
			type sliceBackedFS struct {
				vfs.FS
				tags []string
			}
			wrapped := struct{ vfs.FS }{sliceBackedFS{FS: baseFS, tags: []string{"x"}}}
			cache := &batchResolverCache{}
			wrappedHost := hostfs.CreateCompilerHost(dir, wrapped)
			opts := lintprogram.SourceOnlyCompilerOptions()
			if got := cache.get(wrappedHost, opts, batchResolverVersion{epoch: 1}); got != nil {
				t.Fatalf("expected nil shared resolver for wrapped non-comparable FS, got %p", got)
			}
			if hostfs.SameComparableFS(wrapped, wrapped) || hostfs.SameComparableFS(baseFS, wrapped) || hostfs.SameComparableFS(wrapped, baseFS) {
				t.Fatal("SameComparableFS returned true for wrapped non-comparable FS")
			}
			t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
			wrapSession := NewSession(wrapped)
			wrapLoads, wrapErr := wrapSession.PlanLoads(ProjectBuildRequest{
				Scope:          ActiveOwners,
				Targets:        plan,
				Policies:       policies,
				OneShot:        true,
				SingleThreaded: true,
			}, dir, false)
			if wrapErr != nil || len(wrapLoads) != 2 {
				t.Fatalf("PlanLoads(wrapped): loads=%d err=%v", len(wrapLoads), wrapErr)
			}
			for i, l := range wrapLoads {
				if _, err := l.Load(); err != nil {
					t.Fatalf("wrapped batch %d Load: %v", i, err)
				}
			}
		})

		// Verify batchResolverCache never regresses to an older generation/write epoch
		// and refuses to cache resolvers while a write is in flight.
		t.Run("older_epoch_does_not_regress_cache", func(t *testing.T) {
			cache := &batchResolverCache{}
			host := hostfs.CreateCompilerHost(dir, baseFS)
			opts := lintprogram.SourceOnlyCompilerOptions()

			if inFlight := cache.get(host, opts, batchResolverVersion{epoch: 2, writeStarts: 4, writeCompletions: 3, writeEpoch: 3, metaEpoch: 3}); inFlight != nil {
				t.Fatalf("in-flight write version unexpectedly obtained cached resolver: %p", inFlight)
			}
			newer := cache.get(host, opts, batchResolverVersion{epoch: 2, writeStarts: 3, writeCompletions: 3, writeEpoch: 3, metaEpoch: 3})
			if newer == nil {
				t.Fatal("expected non-nil resolver for newer version")
			}
			if regressed := cache.get(host, opts, batchResolverVersion{epoch: 1, writeStarts: 99, writeCompletions: 99, writeEpoch: 99}); regressed != nil {
				t.Fatalf("older epoch unexpectedly obtained/regressed cached resolver: %p", regressed)
			}
			if regressed := cache.get(host, opts, batchResolverVersion{epoch: 2, writeStarts: 2, writeCompletions: 2, writeEpoch: 2, metaEpoch: 3}); regressed != nil {
				t.Fatalf("older writeEpoch unexpectedly obtained/regressed cached resolver: %p", regressed)
			}
			if same := cache.get(host, opts, batchResolverVersion{epoch: 2, writeStarts: 3, writeCompletions: 3, writeEpoch: 3, metaEpoch: 3}); same != newer {
				t.Fatalf("newer cached resolver was clobbered: got %p, want %p", same, newer)
			}

			// evict only clears a matching resolver pointer and advances minVersion so
			// superseded versions cannot repopulate the cache, while the settled
			// post-write version cleanly obtains a fresh resolver.
			other, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
				FS:               baseFS,
				CurrentDirectory: dir,
				CompilerOptions:  opts,
			})
			if err != nil {
				t.Fatalf("NewSharedResolver(other): %v", err)
			}
			v2 := batchResolverVersion{epoch: 2, writeStarts: 3, writeCompletions: 3, writeEpoch: 3, metaEpoch: 3}
			v3InFlight := batchResolverVersion{epoch: 2, writeStarts: 4, writeCompletions: 3, writeEpoch: 3, metaEpoch: 3}
			v3Settled := batchResolverVersion{epoch: 2, writeStarts: 4, writeCompletions: 4, writeEpoch: 4, metaEpoch: 4}
			cache.evict(other, v2)
			if same := cache.get(host, opts, v2); same != newer {
				t.Fatalf("evict with non-matching resolver unexpectedly cleared cache: got %p, want %p", same, newer)
			}
			cache.evict(newer, v3InFlight)
			if stale := cache.get(host, opts, v2); stale != nil {
				t.Fatalf("superseded version repopulated cache after evict: %p", stale)
			}
			if inFlight := cache.get(host, opts, v3InFlight); inFlight != nil {
				t.Fatalf("in-flight version populated cache after evict: %p", inFlight)
			}
			fresh := cache.get(host, opts, v3Settled)
			if fresh == nil || fresh == newer {
				t.Fatalf("expected fresh resolver after evict, got %p (old %p)", fresh, newer)
			}
			if reused := cache.get(host, opts, v3Settled); reused != fresh {
				t.Fatalf("expected settled resolver reuse after evict: got %p, want %p", reused, fresh)
			}
		})
	})
}

func TestStreamedBatchDuringWrite(t *testing.T) {
	resolveImport := func(t *testing.T, p *lintprogram.Program, dir, name string) string {
		t.Helper()
		sf := p.GetSourceFile(tspath.ResolvePath(dir, name))
		if sf == nil || len(sf.Imports()) != 1 {
			t.Fatalf("missing import in %s", name)
		}
		res := p.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		if res == nil || !res.IsResolved() {
			t.Fatalf("unresolved import in %s", name)
		}
		return res.ResolvedFileName.AsString()
	}

	makeFixture := func(t *testing.T, extraBatches int, requiresCrossFile bool) (string, target.Plan, map[target.File]rslintconfig.ProjectPolicy, []string) {
		t.Helper()
		dir := tspath.NormalizePath(t.TempDir())
		names := []string{"a.ts", "sub/b.ts"}
		files := map[string]string{
			"a.ts":     "import './dep';",
			"sub/b.ts": "import '../dep';",
			"dep.js":   "export const value = 1;",
		}
		totalFiles := unboundRootBatchSize*(extraBatches) + 1
		var probeNames []string
		for i := 0; len(names) < totalFiles; i++ {
			name := fmt.Sprintf("z%03d.ts", i)
			names = append(names, name)
			files[name] = "export {};"
		}
		// Give each subsequent batch a file in dir importing './dep' (the exact
		// same resolver cache key as a.ts) so any stale SharedResolver leak from
		// batch 0 is immediately observable.
		for batch := 1; batch <= extraBatches; batch++ {
			idx := batch * unboundRootBatchSize
			if idx >= len(names) {
				idx = len(names) - 1
			}
			probeName := names[idx]
			files[probeName] = "import './dep';"
			probeNames = append(probeNames, probeName)
		}
		writeProgramTestFiles(t, dir, files)
		plan := rootProgramTestPlan(dir, names...)
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(plan.Files))
		for _, file := range plan.Files {
			policies[file] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: requiresCrossFile}
		}
		return dir, plan, policies, probeNames
	}

	t.Run("paused_write_overlaps_batch0", func(t *testing.T) {
		dir, plan, policies, probeNames := makeFixture(t, 1, false)
		base := bundled.WrapFS(osvfs.FS())
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		defer release()
		disk := &parallelProgramTestFS{
			FS: base,
			writeFile: func(path tspath.RootedFilePath, data string) error {
				close(entered)
				<-resume
				return base.WriteFile(path, data)
			},
		}
		session := NewSession(projectfs.CachedFS(disk))
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope: ActiveOwners, Targets: plan, Policies: policies, OneShot: true, SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}

		// Pause Session.FS().WriteFile before the underlying file appears on disk.
		done := make(chan error, 1)
		go func() {
			done <- session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "dep.ts")), "export const value = 2;")
		}()
		<-entered
		first, err := loads[0].Load()
		if err != nil || len(first.Programs) != 1 {
			t.Fatalf("first load: %v", err)
		}
		p0 := first.Programs[0]
		if got := resolveImport(t, p0, dir, "a.ts"); got != tspath.ResolvePath(dir, "dep.js") {
			t.Fatalf("before write: %s", got)
		}
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		second, err := loads[1].Load()
		if err != nil || len(second.Programs) != 1 {
			t.Fatalf("second load: %v", err)
		}
		if a, b := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts"); a != b || a != tspath.ResolvePath(dir, "dep.js") {
			t.Fatalf("same published Program after Session.FS().WriteFile: a.ts -> %s, sub/b.ts -> %s", a, b)
		}
		if got := resolveImport(t, second.Programs[0], dir, probeNames[0]); got != tspath.ResolvePath(dir, "dep.ts") {
			t.Fatalf("batch 1 after Session.FS().WriteFile: %s -> %s, want dep.ts", probeNames[0], got)
		}
	})

	// When a Session.FS().WriteFile starts mid-batch 0 (after a.ts already
	// populated SharedResolver with (dir, "./dep") -> dep.js) and remains in
	// flight until after batch 0 returns, batch 0 completes without blocking,
	// evicts the shared resolver immediately, and neither batch 1 (loaded while
	// the write is still in flight) nor batch 2 (loaded after the write finishes)
	// observes the stale dep.js entry. Batch 0 stays frozen after Load() returns.
	t.Run("write_starts_mid_batch0_and_evicts_shared_resolver", func(t *testing.T) {
		t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "")
		dir, plan, policies, probeNames := makeFixture(t, 2, false)
		base := projectfs.NewCachedDiskFS()
		depTSPath := tspath.ResolvePath(dir, "dep.ts")
		depJSPath := tspath.ResolvePath(dir, "dep.js")
		depTS := tspath.RootedFilePathFromAbsolute(depTSPath)
		subBPath := tspath.ResolvePath(dir, "sub/b.ts")

		visible, finish := make(chan struct{}), make(chan struct{})
		allowFinish := sync.OnceFunc(func() { close(finish) })
		defer allowFinish()
		var session *Session
		var startWriteOnce sync.Once
		writeDone := make(chan error, 1)

		disk := &parallelProgramTestFS{
			FS: base,
			writeFile: func(path tspath.RootedFilePath, body string) error {
				err := base.WriteFile(path, body)
				if path == depTS {
					close(visible)
					<-finish
				}
				return err
			},
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if path.AsString() == subBPath {
					startWriteOnce.Do(func() {
						go func() {
							writeDone <- session.FS().WriteFile(depTS, "export const value = 2;")
						}()
						<-visible
					})
				}
				return base.ReadFile(path)
			},
		}
		session = NewSession(disk)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope: ActiveOwners, Targets: plan, Policies: policies, OneShot: true, SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 3 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}

		first, err := loads[0].Load()
		if err != nil || len(first.Programs) != 1 {
			t.Fatalf("batch 0 Load: %v", err)
		}
		p0 := first.Programs[0]
		a0, b0 := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts")
		if a0 != depJSPath {
			t.Fatalf("expected batch 0 a.ts to observe pre-write dep.js, got %s", a0)
		}
		if b0 != depTSPath {
			t.Fatalf("expected batch 0 sub/b.ts to observe mid-batch dep.ts, got %s", b0)
		}

		// Batch 1 loads while WriteFile is still paused: SharedResolver was evicted
		// by batch 0 and writeInFlight() keeps batch 1 on a private resolver.
		second, err := loads[1].Load()
		if err != nil || len(second.Programs) != 1 {
			t.Fatalf("batch 1 Load: %v", err)
		}
		if got := resolveImport(t, second.Programs[0], dir, probeNames[0]); got != depTSPath {
			t.Fatalf("batch 1 during in-flight write: %s -> %s, want %s", probeNames[0], got, depTSPath)
		}

		// Complete the write, then verify batch 2 cleanly uses a fresh resolver.
		allowFinish()
		if err := <-writeDone; err != nil {
			t.Fatalf("Session.FS().WriteFile(dep.ts): %v", err)
		}
		third, err := loads[2].Load()
		if err != nil || len(third.Programs) != 1 {
			t.Fatalf("batch 2 Load: %v", err)
		}
		if got := resolveImport(t, third.Programs[0], dir, probeNames[1]); got != depTSPath {
			t.Fatalf("batch 2 after write completion: %s -> %s, want %s", probeNames[1], got, depTSPath)
		}

		// Batch 0's published Program must stay frozen even after later removals.
		if err := session.FS().Remove(depTS.AsPath()); err != nil {
			t.Fatalf("Session.FS().Remove(dep.ts): %v", err)
		}
		if gotA, gotB := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts"); gotA != a0 || gotB != b0 {
			t.Fatalf("published batch 0 mutated after Load(): (%s, %s), want (%s, %s)", gotA, gotB, a0, b0)
		}
	})

	// Verify the SharedResolver soundness invariant across mid-batch mutations:
	// overlapping writes or InvalidateSourceSnapshots() evict the shared resolver
	// so sibling batches never inherit stale dep.js resolutions, and batch 0's
	// published Program remains frozen after Load() returns.
	for _, tc := range []struct {
		name           string
		singleThreaded bool
		externalWrite  bool
		rawFS          bool
		toggleCount    int
	}{
		{name: "mid_batch_session_write_single_threaded", singleThreaded: true, toggleCount: 1},
		{name: "mid_batch_session_write_parallel", singleThreaded: false, toggleCount: 1},
		{name: "mid_batch_external_write_invalidate_single_threaded", singleThreaded: true, externalWrite: true, toggleCount: 1},
		{name: "mid_batch_external_write_invalidate_raw_fs_metadata_disabled", singleThreaded: true, externalWrite: true, rawFS: true, toggleCount: 1},
		{name: "mid_batch_repeated_writes_evict_shared_resolver", singleThreaded: true, toggleCount: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, plan, policies, probeNames := makeFixture(t, 1, false)
			base := bundled.WrapFS(osvfs.FS())
			depTSPath := tspath.ResolvePath(dir, "dep.ts")
			depJSPath := tspath.ResolvePath(dir, "dep.js")
			depTS := tspath.RootedFilePathFromAbsolute(depTSPath)
			subBPath := tspath.ResolvePath(dir, "sub/b.ts")
			var session *Session
			var writeOnce sync.Once
			var writeErr error
			disk := &parallelProgramTestFS{
				FS: base,
				readFile: func(path tspath.RootedFilePath) (string, bool) {
					if path.AsString() == subBPath {
						writeOnce.Do(func() {
							for step := 1; step <= tc.toggleCount; step++ {
								if tc.externalWrite {
									if step%2 == 1 {
										writeErr = os.WriteFile(filepath.FromSlash(depTSPath), []byte("export const value = 2;"), 0o600)
									} else {
										writeErr = os.Remove(filepath.FromSlash(depTSPath))
									}
									session.InvalidateSourceSnapshots()
								} else {
									if step%2 == 1 {
										writeErr = session.FS().WriteFile(depTS, "export const value = 2;")
									} else {
										writeErr = session.FS().Remove(depTS.AsPath())
									}
								}
								if writeErr != nil {
									return
								}
							}
						})
					}
					return base.ReadFile(path)
				},
			}
			if tc.rawFS {
				t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
				session = NewSession(disk)
			} else {
				session = NewSession(projectfs.CachedFS(disk))
			}
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope: ActiveOwners, Targets: plan, Policies: policies, OneShot: true, SingleThreaded: tc.singleThreaded,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
			}

			first, err := loads[0].Load()
			if err != nil || len(first.Programs) != 1 {
				t.Fatalf("first load: %v", err)
			}
			if writeErr != nil {
				t.Fatalf("mid-batch write failed: %v", writeErr)
			}
			p0 := first.Programs[0]
			a0, b0 := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts")
			for _, got := range []string{a0, b0} {
				if got != depJSPath && got != depTSPath {
					t.Fatalf("batch 0 resolved to unexpected path %q", got)
				}
			}

			// Batch 1 imports ./dep from the same directory as a.ts and must observe
			// dep.ts rather than a stale dep.js entry cached in SharedResolver.
			second, err := loads[1].Load()
			if err != nil || len(second.Programs) != 1 {
				t.Fatalf("second load: %v", err)
			}
			if got := resolveImport(t, second.Programs[0], dir, probeNames[0]); got != depTSPath {
				t.Fatalf("batch 1 after mid-batch write: %s -> %s, want %s", probeNames[0], got, depTSPath)
			}

			// Removing dep.ts after batch 0 returned must not mutate p0's resolutions.
			if tc.externalWrite {
				if err := os.Remove(filepath.FromSlash(depTSPath)); err != nil {
					t.Fatalf("os.Remove(dep.ts): %v", err)
				}
				session.InvalidateSourceSnapshots()
			} else {
				if err := session.FS().Remove(depTS.AsPath()); err != nil {
					t.Fatalf("Session.FS().Remove(dep.ts): %v", err)
				}
			}
			if gotA, gotB := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts"); gotA != a0 || gotB != b0 {
				t.Fatalf("published batch 0 mutated after Load(): (%s, %s), want (%s, %s)", gotA, gotB, a0, b0)
			}
		})
	}

	// RootUniverse (RequiresCrossFileAST: true) provides the explicit immutable
	// cross-file snapshot path: every file across all sibling batches resolves
	// against the single captured snapshot even if dep.ts changes later.
	t.Run("root_universe_snapshots_cross_file_batches", func(t *testing.T) {
		dir, plan, policies, probeNames := makeFixture(t, 1, true)
		base := bundled.WrapFS(osvfs.FS())
		depTSPath := tspath.ResolvePath(dir, "dep.ts")
		depTS := tspath.RootedFilePathFromAbsolute(depTSPath)
		subBPath := tspath.ResolvePath(dir, "sub/b.ts")
		var session *Session
		var writeOnce sync.Once
		var writeErr error
		disk := &parallelProgramTestFS{
			FS: base,
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if path.AsString() == subBPath {
					writeOnce.Do(func() {
						writeErr = session.FS().WriteFile(depTS, "export const value = 2;")
					})
				}
				return base.ReadFile(path)
			},
		}
		session = NewSession(projectfs.CachedFS(disk))
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope: ActiveOwners, Targets: plan, Policies: policies, OneShot: true, SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}

		first, err := loads[0].Load()
		if err != nil || len(first.Programs) != 1 {
			t.Fatalf("batch 0 Load: %v", err)
		}
		if writeErr != nil {
			t.Fatalf("mid-snapshot write failed: %v", writeErr)
		}
		p0 := first.Programs[0]
		a0, b0 := resolveImport(t, p0, dir, "a.ts"), resolveImport(t, p0, dir, "sub/b.ts")
		if a0 != depTSPath || b0 != depTSPath {
			t.Fatalf("RootUniverse batch 0 expected consistent snapshot %s, got a.ts -> %s, sub/b.ts -> %s", depTSPath, a0, b0)
		}

		// Delete dep.ts before batch 1: batch 1 must still observe the exact same
		// RootUniverse snapshot as batch 0.
		if err := session.FS().Remove(depTS.AsPath()); err != nil {
			t.Fatalf("Session.FS().Remove(dep.ts): %v", err)
		}
		second, err := loads[1].Load()
		if err != nil || len(second.Programs) != 1 {
			t.Fatalf("batch 1 Load: %v", err)
		}
		if got := resolveImport(t, second.Programs[0], dir, probeNames[0]); got != depTSPath {
			t.Fatalf("RootUniverse batch 1 drifted from snapshot: %s -> %s, want %s", probeNames[0], got, depTSPath)
		}
	})
}

func TestLoadAPIMatchesLoadCLIForLocallyDeclaredAmbientModuleAndConsistentLookups(t *testing.T) {
	t.Run("no_restricted_paths_locally_declared_ambient_module", func(t *testing.T) {
		rawDir := t.TempDir()
		if evalDir, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = evalDir
		}
		dir := tspath.NormalizePath(rawDir)
		writeProgramTestFiles(t, dir, map[string]string{
			"node_modules/dep/package.json": `{"name":"dep","version":"1.0.0","main":"index.js"}`,
			"node_modules/dep/index.js":     "export const value = 1;\n",
			"src/main.ts":                   "declare module 'dep';\nvoid import('dep');\n",
		})
		plan := rootProgramTestPlan(dir, "src/main.ts")
		opts := []any{
			map[string]any{
				"basePath": dir,
				"zones": []any{
					map[string]any{
						"target": "./src",
						"from":   "./node_modules/dep",
					},
				},
			},
		}
		rules := []rule.ConfiguredRule{{
			Name:                 import_no_restricted_paths.NoRestrictedPathsRule.Name,
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: import_no_restricted_paths.NoRestrictedPathsRule.RequiresCrossFileAST,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return import_no_restricted_paths.NoRestrictedPathsRule.Run(ctx, opts)
			},
		}}

		cliBinding, err := NewSession(projectfs.NewCachedDiskFS()).LoadCLI(ProjectSet{}, plan, dir, true)
		if err != nil {
			t.Fatalf("LoadCLI: %v", err)
		}
		apiBinding, err := NewSession(projectfs.NewCachedDiskFS()).LoadAPI(ProjectSet{}, plan, dir, true)
		if err != nil {
			t.Fatalf("LoadAPI: %v", err)
		}
		cliDiags := canonicalizeDiagnostics(lintProgramsWithRules(t, cliBinding.Programs, cliBinding.TargetsByProgram, rules, true))
		apiDiags := canonicalizeDiagnostics(lintProgramsWithRules(t, apiBinding.Programs, apiBinding.TargetsByProgram, rules, true))
		if len(cliDiags) != 1 {
			t.Fatalf("LoadCLI diagnostics = %+v, want 1", cliDiags)
		}
		if !slices.Equal(apiDiags, cliDiags) {
			t.Fatalf("LoadAPI diagnostics diverged from LoadCLI: api=%+v cli=%+v", apiDiags, cliDiags)
		}
	})

	t.Run("load_api_resolve_module_name_consistent_after_write", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"main.ts":  "import './dep';\n",
			"other.ts": "import './dep?raw';\n",
			"dep.js":   "export const v = 1;\n",
		})
		session := NewSession(projectfs.NewCachedDiskFS())
		plan := rootProgramTestPlan(dir, "main.ts", "other.ts")
		binding, err := session.LoadAPI(ProjectSet{}, plan, dir, true)
		if err != nil || len(binding.Programs) != 1 {
			t.Fatalf("LoadAPI: programs=%d err=%v", len(binding.Programs), err)
		}
		prog := binding.Programs[0]

		depJS := tspath.ResolvePath(dir, "dep.js")
		depTS := tspath.ResolvePath(dir, "dep.ts")
		if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(depTS), "export const v = 2;\n"); err != nil {
			t.Fatalf("WriteFile(dep.ts): %v", err)
		}
		session.InvalidateSourceSnapshots()

		mainPath := tspath.ResolvePath(dir, "main.ts")
		otherPath := tspath.ResolvePath(dir, "other.ts")
		mainSF := prog.GetSourceFile(mainPath)
		otherSF := prog.GetSourceFile(otherPath)
		if mainSF == nil || len(mainSF.Imports()) != 1 || otherSF == nil || len(otherSF.Imports()) != 1 {
			t.Fatalf("missing source files/imports: main=%v other=%v", mainSF, otherSF)
		}
		mode := prog.GetModeForUsageLocation(mainSF, mainSF.Imports()[0])

		gotRecorded := prog.GetResolvedModule(mainSF, "./dep", mode)
		if gotRecorded == nil || gotRecorded.ResolvedFileName.AsString() != depJS {
			t.Fatalf("GetResolvedModule(./dep) = %+v, want %q", gotRecorded, depJS)
		}
		gotByName := prog.ResolveModuleName("./dep", mainPath, mode)
		if gotByName == nil || gotByName.ResolvedFileName.AsString() != depJS {
			t.Fatalf("ResolveModuleName(./dep, main.ts) = %+v, want %q", gotByName, depJS)
		}
		gotAtSibling, _, ok := prog.ResolveModuleNameAt(otherSF, "./dep", modules.SourceFromSpecifier(otherSF.Imports()[0]))
		if !ok || gotAtSibling != depJS {
			t.Fatalf("ResolveModuleNameAt(other.ts, ./dep) = (%q, %v), want (%q, true)", gotAtSibling, ok, depJS)
		}
	})
}

func TestPlanLoadsCaseInsensitiveOverlayDistinctAncestorManifests(t *testing.T) {
	// On a case-insensitive filesystem with an overlay serving distinct
	// package.json manifests under case-colliding ancestor spellings (src/Pkg vs
	// src/pkg), streamed batches must not share a batch resolver whose
	// packagejson.InfoCache would let the first loaded batch win.
	const root = "/case-overlay"
	virtualFiles := map[string]string{
		root + "/src/Pkg/package.json": `{"name":"upper-pkg","imports":{"#impl":"./upper.js"}}`,
		root + "/src/Pkg/upper.js":     "export const side = 'upper';\n",
		root + "/src/Pkg/a.ts":         "import '#impl';\n",
		root + "/src/pkg/package.json": `{"name":"lower-pkg","imports":{"#impl":"./lower.js"}}`,
		root + "/src/pkg/lower.js":     "export const side = 'lower';\n",
		root + "/src/pkg/b.ts":         "import '#impl';\n",
	}
	upperPath := root + "/src/Pkg/upper.js"
	lowerPath := root + "/src/pkg/lower.js"

	for _, fillerLayout := range []struct {
		name      string
		fillerDir string
	}{
		// 191 fillers inside src/Pkg alongside src/Pkg/a.ts and src/pkg/b.ts:
		// balanced batching must isolate conflicting ancestor spellings into
		// separate batches instead of mixing src/Pkg and src/pkg into one batch.
		{name: "pkg_fillers", fillerDir: root + "/src/Pkg"},
		{name: "neutral_fillers", fillerDir: root + "/src/mid"},
	} {
		t.Run(fillerLayout.name, func(t *testing.T) {
			caseFiles := make(map[string]string, len(virtualFiles)+unboundRootBatchSize)
			for k, v := range virtualFiles {
				caseFiles[k] = v
			}
			names := make([]string, 0, unboundRootBatchSize+1)
			names = append(names, root+"/src/Pkg/a.ts")
			for i := range unboundRootBatchSize - 1 {
				p := fmt.Sprintf("%s/filler_%03d.ts", fillerLayout.fillerDir, i)
				caseFiles[p] = "export {};\n"
				names = append(names, p)
			}
			names = append(names, root+"/src/pkg/b.ts")

			targets := make([]target.File, len(names))
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(names))
			for i, name := range names {
				tf := target.File{
					PathIdentity:    rslintconfig.PathIdentity{Path: name, CanonicalPath: name},
					ConfigDirectory: root,
				}
				targets[i] = tf
				policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: false}
			}
			plan := target.Plan{Files: targets}

			for _, reverse := range []bool{false, true} {
				name := "batch0_then_batch1"
				if reverse {
					name = "batch1_then_batch0"
				}
				t.Run(name, func(t *testing.T) {
					baseFS := bundled.WrapFS(iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive))
					overlay := hostfs.NewOverlayVFS(baseFS, caseFiles)
					session := NewOverlaySession(overlay)
					loads, err := session.PlanLoads(ProjectBuildRequest{
						Scope:          ActiveOwners,
						Targets:        plan,
						Policies:       policies,
						OneShot:        true,
						SingleThreaded: true,
					}, root, false)
					if err != nil || len(loads) != 2 {
						t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
					}

					order := []int{0, 1}
					if reverse {
						order = []int{1, 0}
					}
					results := make([]LoadResult, 2)
					for _, idx := range order {
						res, loadErr := loads[idx].Load()
						if loadErr != nil || len(res.Programs) != 1 {
							t.Fatalf("batch %d Load: programs=%d err=%v", idx, len(res.Programs), loadErr)
						}
						results[idx] = res
					}

					checkImport := func(prog *lintprogram.Program, filePath, want string) {
						t.Helper()
						sf := prog.GetSourceFile(filePath)
						if sf == nil || len(sf.Imports()) != 1 {
							t.Fatalf("missing source file or import for %s", filePath)
						}
						res := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
						if res == nil || !res.IsResolved() || res.ResolvedFileName.AsString() != want {
							t.Fatalf("%s (#impl) = %+v, want %q", filePath, res, want)
						}
					}
					checkImport(results[0].Programs[0], root+"/src/Pkg/a.ts", upperPath)
					checkImport(results[1].Programs[0], root+"/src/pkg/b.ts", lowerPath)
				})
			}
		})
	}

	t.Run("contiguous run splitting preserves sorted target and first-error order vs LoadCLI", func(t *testing.T) {
		caseFiles := make(map[string]string, len(virtualFiles)+unboundRootBatchSize)
		for k, v := range virtualFiles {
			caseFiles[k] = v
		}
		names := make([]string, 0, unboundRootBatchSize+1)
		names = append(names, root+"/src/Pkg/a.ts", root+"/src/pkg/b.ts")
		for i := range unboundRootBatchSize - 1 {
			p := fmt.Sprintf("%s/src/z/f_%03d.ts", root, i)
			caseFiles[p] = "export {};\n"
			names = append(names, p)
		}
		targets := make([]target.File, len(names))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(names))
		for i, name := range names {
			tf := target.File{
				PathIdentity:    rslintconfig.PathIdentity{Path: name, CanonicalPath: name},
				ConfigDirectory: root,
			}
			targets[i] = tf
			policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: false}
		}
		plan := target.Plan{Files: targets}

		// Target order parity: contiguous run splitting keeps [src/Pkg/a.ts]
		// and [src/pkg/b.ts, src/z/f_000..190.ts] without moving src/z/ ahead
		// of src/pkg/b.ts, matching LoadCLI's exact sorted target order.
		baseFS := bundled.WrapFS(iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive))
		overlay := hostfs.NewOverlayVFS(baseFS, caseFiles)
		cliBinding, err := NewOverlaySession(overlay).LoadCLI(ProjectSet{}, plan, root, true)
		if err != nil {
			t.Fatalf("LoadCLI: %v", err)
		}
		var wantOrder []string
		for _, progTargets := range cliBinding.TargetsByProgram {
			wantOrder = append(wantOrder, progTargets...)
		}

		loads, err := NewOverlaySession(overlay).PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, root, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}
		var gotOrder []string
		for idx, load := range loads {
			res, loadErr := load.Load()
			if loadErr != nil || len(res.Programs) != 1 {
				t.Fatalf("batch %d Load: %v", idx, loadErr)
			}
			for _, progTargets := range res.TargetsByProgram {
				gotOrder = append(gotOrder, progTargets...)
			}
		}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("streamed target order diverged from LoadCLI:\ngot[:4]:  %v\nwant[:4]: %v", gotOrder[:4], wantOrder[:4])
		}

		// First-error parity: when both src/pkg/b.ts and src/z/f_000.ts are
		// missing, streamed PlanLoads fails on src/pkg/b.ts first just like LoadCLI.
		missingFiles := make(map[string]string, len(caseFiles))
		for k, v := range caseFiles {
			missingFiles[k] = v
		}
		delete(missingFiles, root+"/src/pkg/b.ts")
		delete(missingFiles, root+"/src/z/f_000.ts")
		missingOverlay := hostfs.NewOverlayVFS(baseFS, missingFiles)

		_, cliErr := NewOverlaySession(missingOverlay).LoadCLI(ProjectSet{}, plan, root, true)
		if cliErr == nil || !strings.Contains(cliErr.Error(), root+"/src/pkg/b.ts") {
			t.Fatalf("LoadCLI err = %v, want error for %s/src/pkg/b.ts", cliErr, root)
		}
		missingLoads, err := NewOverlaySession(missingOverlay).PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, root, false)
		if err != nil || len(missingLoads) != 2 {
			t.Fatalf("missing PlanLoads: loads=%d err=%v", len(missingLoads), err)
		}
		var firstStreamErr error
		for _, load := range missingLoads {
			if _, loadErr := load.Load(); loadErr != nil {
				firstStreamErr = loadErr
				break
			}
		}
		if firstStreamErr == nil || firstStreamErr.Error() != cliErr.Error() {
			t.Fatalf("streamed first error = %v, want exact LoadCLI error %v", firstStreamErr, cliErr)
		}
	})
}

func TestPlanLoadsCaseInsensitiveOverlayDistinctImportedPackageDirs(t *testing.T) {
	// Put all 193 lint roots in src/ (neither Pkg nor pkg contains a lint root).
	// a.ts (batch 0) imports ./Pkg and z.ts (batch 1) imports ./pkg, with 191
	// filler files sorting between them. Each imported directory has its own
	// virtual package.json and entry file. On a case-insensitive overlay, both
	// load orders must keep resolvers private so batch 0 does not poison batch 1's
	// package.json cache (and vice versa).
	const root = "/case-imported-overlay"
	makePlan := func(names []string) (target.Plan, map[target.File]rslintconfig.ProjectPolicy) {
		targets := make([]target.File, len(names))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(names))
		for i, name := range names {
			tf := target.File{
				PathIdentity:    rslintconfig.PathIdentity{Path: name, CanonicalPath: name},
				ConfigDirectory: root,
			}
			targets[i] = tf
			policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: false}
		}
		return target.Plan{Files: targets}, policies
	}

	buildFixture := func(includeUpper bool) (map[string]string, []string) {
		virtualFiles := map[string]string{
			root + "/src/a.ts":             "import './Pkg';\n",
			root + "/src/z.ts":             "import './pkg';\n",
			root + "/src/pkg/package.json": `{"name":"lower-pkg","main":"./lower.js"}`,
			root + "/src/pkg/lower.js":     "export const side = 'lower';\n",
		}
		if includeUpper {
			virtualFiles[root+"/src/Pkg/package.json"] = `{"name":"upper-pkg","main":"./upper.js"}`
			virtualFiles[root+"/src/Pkg/upper.js"] = "export const side = 'upper';\n"
		}
		names := make([]string, 0, unboundRootBatchSize+1)
		names = append(names, root+"/src/a.ts")
		for i := range unboundRootBatchSize - 1 {
			p := fmt.Sprintf("%s/src/filler_%03d.ts", root, i)
			virtualFiles[p] = "export {};\n"
			names = append(names, p)
		}
		names = append(names, root+"/src/z.ts")
		return virtualFiles, names
	}

	upperPath := root + "/src/Pkg/upper.js"
	lowerPath := root + "/src/pkg/lower.js"

	type sessionMode struct {
		name                 string
		wrap                 func(vfs.FS) vfs.FS
		useNewSession        bool
		disableMetadataCache bool
		includeUpper         bool
	}
	modes := []sessionMode{
		{name: "cached_overlay", includeUpper: true, wrap: projectfs.CachedFS},
		{name: "bundled_overlay", includeUpper: true, wrap: projectfs.BundledFS},
		{name: "bundled_cached_overlay", includeUpper: true, wrap: func(fs vfs.FS) vfs.FS { return projectfs.BundledFS(projectfs.CachedFS(fs)) }},
		{name: "bundled_cached_overlay_plain_session", includeUpper: true, useNewSession: true, wrap: func(fs vfs.FS) vfs.FS { return projectfs.BundledFS(projectfs.CachedFS(fs)) }},
		{name: "overlay_session_distinct_manifests", includeUpper: true},
		{name: "plain_session_distinct_manifests", useNewSession: true, includeUpper: true},
		{name: "overlay_session_metadata_cache_disabled", disableMetadataCache: true, includeUpper: true},
		{name: "overlay_session_single_manifest_miss_vs_hit", includeUpper: false},
	}

	for _, mode := range modes {
		for _, reverse := range []bool{false, true} {
			orderName := "batch0_then_batch1"
			if reverse {
				orderName = "batch1_then_batch0"
			}
			t.Run(mode.name+"/"+orderName, func(t *testing.T) {
				if mode.disableMetadataCache {
					t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
				}
				virtualFiles, names := buildFixture(mode.includeUpper)
				plan, policies := makePlan(names)
				baseFS := bundled.WrapFS(iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive))
				overlay := hostfs.NewOverlayVFS(baseFS, virtualFiles)
				if mode.wrap != nil {
					overlay = mode.wrap(overlay)
				}

				var session *Session
				if mode.useNewSession {
					session = NewSession(overlay)
				} else {
					session = NewOverlaySession(overlay)
				}
				loads, err := session.PlanLoads(ProjectBuildRequest{
					Scope:          ActiveOwners,
					Targets:        plan,
					Policies:       policies,
					OneShot:        true,
					SingleThreaded: true,
				}, root, false)
				if err != nil || len(loads) != 2 || loads[0].TargetCount != 97 || loads[1].TargetCount != 96 {
					t.Fatalf("PlanLoads expected 2 balanced streamed batches (97 + 96), got loads=%d err=%v", len(loads), err)
				}

				order := []int{0, 1}
				if reverse {
					order = []int{1, 0}
				}
				results := make([]LoadResult, 2)
				for _, idx := range order {
					res, loadErr := loads[idx].Load()
					if loadErr != nil || len(res.Programs) != 1 {
						t.Fatalf("batch %d Load: programs=%d err=%v", idx, len(res.Programs), loadErr)
					}
					results[idx] = res
				}

				checkImport := func(prog *lintprogram.Program, filePath, want string) {
					t.Helper()
					sf := prog.GetSourceFile(filePath)
					if sf == nil || len(sf.Imports()) != 1 {
						t.Fatalf("missing source file or import for %s", filePath)
					}
					res := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
					if want == "" {
						if res != nil && res.IsResolved() {
							t.Fatalf("%s resolved %q, want unresolved", filePath, res.ResolvedFileName)
						}
						return
					}
					if res == nil || !res.IsResolved() || res.ResolvedFileName.AsString() != want {
						t.Fatalf("%s = %+v, want %q", filePath, res, want)
					}
				}

				wantUpper := ""
				if mode.includeUpper {
					wantUpper = upperPath
				}
				checkImport(results[0].Programs[0], root+"/src/a.ts", wantUpper)
				checkImport(results[1].Programs[0], root+"/src/z.ts", lowerPath)
			})
		}
	}
}

type manifestCheckCountingFS struct {
	vfs.FS
	checks *atomic.Int32
}

func (f *manifestCheckCountingFS) BaseFS() vfs.FS {
	f.checks.Add(1)
	return f.FS
}

func (f *manifestCheckCountingFS) NextSourceFS() vfs.FS {
	return &manifestCheckCountingFS{
		FS:     hostfs.NextSourceFS(f.FS),
		checks: f.checks,
	}
}

func (f *manifestCheckCountingFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
}

func TestPlanLoadsOverlayManifestCheckCachedPerGeneration(t *testing.T) {
	const root = "/manifest-scan-cache"
	const batches = 10
	const count = unboundRootBatchSize * batches

	makeFixture := func() (map[string]string, target.Plan, map[target.File]rslintconfig.ProjectPolicy) {
		names := make([]string, count)
		files := make(map[string]string, count)
		for i := range count {
			names[i] = fmt.Sprintf("src/m%04d.ts", i)
			files[tspath.ResolvePath(root, names[i])] = "export {};\n"
		}
		plan := rootProgramTestPlan(root, names...)
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(plan.Files))
		for _, file := range plan.Files {
			policies[file] = rslintconfig.ProjectPolicy{}
		}
		return files, plan, policies
	}

	t.Run("overlay_session_caches_negative_across_batches_and_recomputes_on_invalidation", func(t *testing.T) {
		files, plan, policies := makeFixture()
		base := bundled.WrapFS(iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive))
		var checks atomic.Int32
		counter := &manifestCheckCountingFS{FS: base, checks: &checks}
		session := NewOverlaySession(hostfs.NewOverlayVFS(counter, files))

		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, root, false)
		if err != nil || len(loads) != batches {
			t.Fatalf("PlanLoads: loads=%d err=%v, want %d", len(loads), err, batches)
		}
		if got := checks.Load(); got != 1 {
			t.Fatalf("manifest checks after PlanLoads = %d, want 1", got)
		}

		g := session.refreshSnapshots()
		for i, load := range loads {
			if _, loadErr := load.Load(); loadErr != nil {
				t.Fatalf("batch %d Load: %v", i, loadErr)
			}
			if session.refreshSnapshots() != g {
				t.Fatalf("batch %d unexpectedly rotated generation", i)
			}
			if got := checks.Load(); got != 1 {
				t.Fatalf("batch %d manifest checks = %d, want 1 (cached negative result)", i, got)
			}
		}

		// Case-sensitive query must short-circuit without checking.
		session.InvalidateSourceSnapshots()
		g2 := session.refreshSnapshots()
		if g2 == g {
			t.Fatal("InvalidateSourceSnapshots did not install a fresh generation")
		}
		if g2.hasCaseInsensitiveOverlayManifest(tspath.CaseSensitive) {
			t.Fatal("CaseSensitive query unexpectedly returned true")
		}
		if got := checks.Load(); got != 1 {
			t.Fatalf("CaseSensitive query triggered manifest check: %d, want 1", got)
		}

		// Case-insensitive query on fresh generation recomputes once and caches.
		if g2.hasCaseInsensitiveOverlayManifest(tspath.CaseInsensitive) {
			t.Fatal("expected false before adding package.json")
		}
		if got := checks.Load(); got != 2 {
			t.Fatalf("manifest checks after first query on new generation = %d, want 2", got)
		}
		if g2.hasCaseInsensitiveOverlayManifest(tspath.CaseInsensitive) {
			t.Fatal("expected cached false on repeat query")
		}
		if got := checks.Load(); got != 2 {
			t.Fatalf("repeat query on same generation recomputed: %d, want 2", got)
		}

		// Adding a virtual package.json and invalidating must recompute to true.
		files[tspath.ResolvePath(root, "src/Pkg/package.json")] = `{"name":"upper"}`
		session.InvalidateSourceSnapshots()
		g3 := session.refreshSnapshots()
		if g3 == g2 {
			t.Fatal("second InvalidateSourceSnapshots did not install a fresh generation")
		}
		if !g3.hasCaseInsensitiveOverlayManifest(tspath.CaseInsensitive) {
			t.Fatal("expected true after adding virtual package.json and invalidating")
		}
	})

	t.Run("bundled_cached_raw_overlay_scans_once_per_generation", func(t *testing.T) {
		files, plan, policies := makeFixture()
		base := iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive)
		var checks atomic.Int32
		overlay := hostfs.NewOverlayVFS(base, files)
		counter := &manifestCheckCountingFS{FS: overlay, checks: &checks}
		wrapped := projectfs.BundledFS(projectfs.CachedFS(counter))
		session := NewSession(wrapped)

		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, root, false)
		if err != nil || len(loads) != batches {
			t.Fatalf("PlanLoads: loads=%d err=%v, want %d", len(loads), err, batches)
		}
		if got := checks.Load(); got != 1 {
			t.Fatalf("manifest checks after PlanLoads = %d, want 1", got)
		}

		g := session.refreshSnapshots()
		for i, load := range loads {
			if _, loadErr := load.Load(); loadErr != nil {
				t.Fatalf("batch %d Load: %v", i, loadErr)
			}
			if session.refreshSnapshots() != g {
				t.Fatalf("batch %d unexpectedly rotated generation", i)
			}
			if got := checks.Load(); got != 1 {
				t.Fatalf("batch %d manifest checks = %d, want 1", i, got)
			}
		}

		// Adding a virtual manifest and invalidating rotates generation and recomputes once.
		files[tspath.ResolvePath(root, "src/Pkg/Package.JSON")] = `{"name":"upper"}`
		session.InvalidateSourceSnapshots()
		g2 := session.refreshSnapshots()
		if g2 == g {
			t.Fatal("InvalidateSourceSnapshots did not rotate generation")
		}
		if !g2.hasCaseInsensitiveOverlayManifest(tspath.CaseInsensitive) {
			t.Fatal("expected true after adding Package.JSON and invalidating")
		}
		if got := checks.Load(); got != 2 {
			t.Fatalf("manifest checks after recompute = %d, want 2", got)
		}
		if !g2.hasCaseInsensitiveOverlayManifest(tspath.CaseInsensitive) {
			t.Fatal("expected cached true on repeat query")
		}
		if got := checks.Load(); got != 2 {
			t.Fatalf("repeat query on positive generation recomputed: %d, want 2", got)
		}
	})

	t.Run("loader_local_wrappers_unwrap_cached_and_bundled_overlays", func(t *testing.T) {
		base := iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive)
		overlay := hostfs.NewOverlayVFS(base, map[string]string{
			root + "/src/Pkg/package.json": `{"name":"upper"}`,
		})
		wrapped := projectfs.BundledFS(projectfs.CachedFS(overlay))
		session := NewSession(wrapped)
		session.context.enableConcurrentProgramQueries()
		g := session.refreshSnapshots()

		candidates := []struct {
			name string
			fs   vfs.FS
		}{
			{"frozenIdentityFS", &frozenIdentityFS{FS: wrapped}},
			{"frozenFileSystem", &frozenFileSystem{FS: wrapped}},
			{"cached_over_frozenFileSystem", projectfs.CachedFS(&frozenFileSystem{FS: overlay})},
			{"programSourceFS", g.programSourceFS},
			{"programMetadataFS", g.metadata},
			{"parallelProgramFS", g.compilerFS()},
		}
		for _, candidate := range candidates {
			if !hasCaseInsensitiveOverlayManifest(candidate.fs, tspath.CaseInsensitive) {
				t.Fatalf("%s: hasCaseInsensitiveOverlayManifest(CaseInsensitive) = false, want true", candidate.name)
			}
			if hasCaseInsensitiveOverlayManifest(candidate.fs, tspath.CaseSensitive) {
				t.Fatalf("%s: hasCaseInsensitiveOverlayManifest(CaseSensitive) = true, want false", candidate.name)
			}
		}
	})

	t.Run("mid_stream_invalidation_recomputes_manifest_check_for_remaining_batch", func(t *testing.T) {
		names := make([]string, 0, unboundRootBatchSize+1)
		files := map[string]string{
			root + "/src/a.ts":         "import './Pkg';\n",
			root + "/src/z.ts":         "import './pkg';\n",
			root + "/src/pkg/lower.js": "export const side = 'lower';\n",
			root + "/src/Pkg/upper.js": "export const side = 'upper';\n",
		}
		names = append(names, "src/a.ts")
		for i := range unboundRootBatchSize - 1 {
			rel := fmt.Sprintf("src/filler_%03d.ts", i)
			files[tspath.ResolvePath(root, rel)] = "export {};\n"
			names = append(names, rel)
		}
		names = append(names, "src/z.ts")
		plan := rootProgramTestPlan(root, names...)
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(plan.Files))
		for _, file := range plan.Files {
			policies[file] = rslintconfig.ProjectPolicy{}
		}

		base := iovfs.From(fstest.MapFS{}, tspath.CaseInsensitive)
		var checks atomic.Int32
		overlay := hostfs.NewOverlayVFS(base, files)
		counter := &manifestCheckCountingFS{FS: overlay, checks: &checks}
		session := NewSession(projectfs.BundledFS(projectfs.CachedFS(counter)))

		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, root, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v, want 2", len(loads), err)
		}
		if got := checks.Load(); got != 1 {
			t.Fatalf("checks after PlanLoads = %d, want 1", got)
		}
		if _, err := loads[0].Load(); err != nil {
			t.Fatalf("batch 0 Load: %v", err)
		}
		if got := checks.Load(); got != 1 {
			t.Fatalf("checks after batch 0 Load = %d, want 1", got)
		}

		files[root+"/src/Pkg/package.json"] = `{"name":"upper-pkg","main":"./upper.js"}`
		files[root+"/src/pkg/package.json"] = `{"name":"lower-pkg","main":"./lower.js"}`
		session.InvalidateSourceSnapshots()

		res, err := loads[1].Load()
		if err != nil || len(res.Programs) != 1 {
			t.Fatalf("batch 1 Load: programs=%d err=%v", len(res.Programs), err)
		}
		if got := checks.Load(); got != 2 {
			t.Fatalf("checks after invalidated batch 1 Load = %d, want 2", got)
		}
		sf := res.Programs[0].GetSourceFile(root + "/src/z.ts")
		if sf == nil || len(sf.Imports()) != 1 {
			t.Fatal("missing source file or import for z.ts")
		}
		resolved := res.Programs[0].GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != root+"/src/pkg/lower.js" {
			t.Fatalf("z.ts resolved = %+v, want %q", resolved, root+"/src/pkg/lower.js")
		}
	})
}

func TestBalancedUnboundBatchingAndRightSizedFixPools(t *testing.T) {
	t.Run("partitionUnboundRootBatches distributes remainders evenly", func(t *testing.T) {
		const dir = "/balanced-batches"
		cases := []struct {
			total int
			want  []int
		}{
			{total: 193, want: []int{97, 96}},
			{total: 384, want: []int{192, 192}},
			{total: 385, want: []int{129, 128, 128}},
			{total: 400, want: []int{134, 133, 133}},
		}
		for _, tc := range cases {
			files := make([]target.File, tc.total)
			policies := make(map[target.File]rslintconfig.ProjectPolicy, tc.total)
			for i := range tc.total {
				p := fmt.Sprintf("%s/f_%04d.ts", dir, i)
				tf := target.File{
					PathIdentity:    rslintconfig.PathIdentity{Path: p, CanonicalPath: p},
					ConfigDirectory: dir,
				}
				files[i] = tf
				policies[tf] = rslintconfig.ProjectPolicy{}
			}
			batches, sorted := partitionUnboundRootBatches(files, policies, dir, tspath.CaseSensitive)
			if len(sorted) != tc.total {
				t.Fatalf("total=%d: len(sorted)=%d", tc.total, len(sorted))
			}
			got := make([]int, len(batches))
			for i, b := range batches {
				got[i] = len(b)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("total=%d: batch sizes = %v, want %v", tc.total, got, tc.want)
			}
		}
	})

	t.Run("disk-backed streamed root loads preserve load-time package.json resolution after post-Load manifest edit", func(t *testing.T) {
		for _, crossFile := range []bool{false, true} {
			name := "source_only"
			if crossFile {
				name = "root_universe"
			}
			t.Run(name, func(t *testing.T) {
				const totalFiles = unboundRootBatchSize + 2
				dir := tspath.NormalizePath(t.TempDir())
				diskFiles := make(map[string]string, totalFiles+5)
				diskFiles["package.json"] = `{"name":"pinned-loader","version":"1.0.0","type":"module"}`
				diskFiles["node_modules/dep-pkg/package.json"] = `{"name":"dep-pkg","version":"1.0.0","main":"./v1.js"}`
				diskFiles["node_modules/dep-pkg/v1.js"] = "export const dep = 1;\n"
				diskFiles["node_modules/dep-pkg/v2.js"] = "export const dep = 2;\n"
				paths := make([]string, 0, totalFiles)
				for i := range totalFiles {
					rel := fmt.Sprintf("src/m_%03d.ts", i)
					diskFiles[rel] = "import { dep } from 'dep-pkg';\nexport const v = dep;\n"
					paths = append(paths, tspath.ResolvePath(dir, rel))
				}
				writeProgramTestFiles(t, dir, diskFiles)

				fsys := bundled.WrapFS(osvfs.FS())
				targets := make([]target.File, len(paths))
				policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
				for i, p := range paths {
					tf := testLintTarget(fsys, dir, p)
					targets[i] = tf
					policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: crossFile}
				}
				loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
					Scope:          ActiveOwners,
					Targets:        target.Plan{Files: targets},
					Policies:       policies,
					OneShot:        true,
					SingleThreaded: true,
				}, dir, false)
				if err != nil || len(loads) != 2 {
					t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
				}
				res, err := loads[0].Load()
				if err != nil || len(res.Programs) != 1 {
					t.Fatalf("batch 0 Load: %v", err)
				}
				// Mutate dep-pkg/package.json on disk AFTER Load() returned; the
				// published Program must keep its load-time v1.js resolution.
				manifestPath := filepath.Join(filepath.FromSlash(dir), "node_modules", "dep-pkg", "package.json")
				if err := os.WriteFile(manifestPath, []byte(`{"name":"dep-pkg","version":"1.0.0","main":"./v2.js"}`), 0o600); err != nil {
					t.Fatalf("mutate dep-pkg/package.json: %v", err)
				}
				prog := res.Programs[0]
				sf := prog.GetSourceFile(paths[0])
				if sf == nil || len(sf.Imports()) != 1 {
					t.Fatalf("missing source file or import for %s", paths[0])
				}
				resolved := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
				want := fsys.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(dir, "node_modules/dep-pkg/v1.js"))).AsString()
				if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != want {
					t.Fatalf("post-Load resolution = %+v, want load-time %q", resolved, want)
				}
			})
		}
	})

	t.Run("entry-point project with more than 4 direct roots still gets reference-root estimation", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := make(map[string]string, 80)
		var appFiles, libFiles strings.Builder
		for i := range 8 {
			if i > 0 {
				appFiles.WriteByte(',')
			}
			name := fmt.Sprintf("entry_%02d.ts", i)
			fmt.Fprintf(&appFiles, "%q", name)
			diskFiles["app/"+name] = fmt.Sprintf("export const e%d = %d;\n", i, i)
		}
		for i := range 64 {
			if i > 0 {
				libFiles.WriteByte(',')
			}
			name := fmt.Sprintf("lib_%02d.ts", i)
			fmt.Fprintf(&libFiles, "%q", name)
			diskFiles["lib/"+name] = fmt.Sprintf("export const l%d = %d;\n", i, i)
		}
		diskFiles["app/tsconfig.json"] = fmt.Sprintf(`{"compilerOptions":{"strict":true,"noLib":true},"files":[%s],"references":[{"path":"../lib"}]}`, appFiles.String())
		diskFiles["lib/tsconfig.json"] = fmt.Sprintf(`{"compilerOptions":{"composite":true,"strict":true,"noLib":true},"files":[%s]}`, libFiles.String())
		writeProgramTestFiles(t, dir, diskFiles)

		fsys := bundled.WrapFS(osvfs.FS())
		cfg := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{
				"app/tsconfig.json",
				"lib/tsconfig.json",
			}},
		}}}
		loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
			Configs:         map[string]rslintconfig.RslintConfig{dir: cfg},
			Scope:           AllDeclared,
			SkipLintBinding: true,
			OneShot:         true,
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}
		if loads[0].RootFileCount != 8+64 {
			t.Fatalf("app RootFileCount = %d, want 72 (8 direct + 64 referenced)", loads[0].RootFileCount)
		}
	})

	t.Run("RightSizeCheckerPools without OneShot right-sizes targets while gating ShrinkToAnchor", func(t *testing.T) {
		previousGOMAXPROCS := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })

		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := make(map[string]string, 66)
		var fileList strings.Builder
		paths := make([]string, 0, 64)
		for i := range 64 {
			if i > 0 {
				fileList.WriteByte(',')
			}
			name := fmt.Sprintf("m_%02d.ts", i)
			fmt.Fprintf(&fileList, "%q", name)
			diskFiles[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			paths = append(paths, tspath.ResolvePath(dir, name))
		}
		diskFiles["tsconfig.json"] = fmt.Sprintf(`{"compilerOptions":{"strict":true,"noLib":true},"files":[%s]}`, fileList.String())
		writeProgramTestFiles(t, dir, diskFiles)

		fsys := bundled.WrapFS(osvfs.FS())
		decl := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"tsconfig.json"}}

		// 1-target build with RightSizeCheckerPools: true, OneShot: false -> 1 checker.
		oneTarget := testLintTarget(fsys, dir, paths[0])
		oneSet, err := NewSession(fsys).BuildProjects(ProjectBuildRequest{
			Scope:                 Targeted,
			Targets:               target.Plan{Files: []target.File{oneTarget}},
			Policies:              map[target.File]rslintconfig.ProjectPolicy{oneTarget: {ExplicitProject: decl}},
			OneShot:               false,
			RightSizeCheckerPools: true,
		})
		if err != nil || oneSet.Len() != 1 {
			t.Fatalf("BuildProjects(1 target): len=%d err=%v", oneSet.Len(), err)
		}
		if got := oneSet.Programs()[0].ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("1-target RightSizeCheckerPools ConfiguredCheckerCount = %d, want 1", got)
		}

		// 64-target build with RightSizeCheckerPools: true, OneShot: false -> 4 checkers and ShrinkCheckersAfterNative is a no-op.
		allTargets := make([]target.File, len(paths))
		allPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
		for i, p := range paths {
			tf := testLintTarget(fsys, dir, p)
			allTargets[i] = tf
			allPolicies[tf] = rslintconfig.ProjectPolicy{ExplicitProject: decl}
		}
		allSet, err := NewSession(fsys).BuildProjects(ProjectBuildRequest{
			Scope:                 Targeted,
			Targets:               target.Plan{Files: allTargets},
			Policies:              allPolicies,
			OneShot:               false,
			RightSizeCheckerPools: true,
		})
		if err != nil || allSet.Len() != 1 {
			t.Fatalf("BuildProjects(64 targets): len=%d err=%v", allSet.Len(), err)
		}
		prog := allSet.Programs()[0]
		wantAll := checkerpool.PlannedCheckerCount(false, len(paths), len(paths), nil)
		if got := prog.ConfiguredCheckerCount(); got != wantAll {
			t.Fatalf("64-target RightSizeCheckerPools ConfiguredCheckerCount = %d, want %d", got, wantAll)
		}
		prog.ShrinkCheckersAfterNative(prog.GetSourceFile(paths[0]))
		if got := prog.ConfiguredCheckerCount(); got != wantAll {
			t.Fatalf("post-shrink non-OneShot ConfiguredCheckerCount = %d, want %d", got, wantAll)
		}

		// Explicitly-4-checker tsconfig guarantees multi-checker no-shrink
		// verification even under constrained GOMEMLIMIT=256MiB.
		diskFiles["tsconfig.explicit.json"] = fmt.Sprintf(`{"compilerOptions":{"strict":true,"noLib":true,"checkers":4},"files":[%s]}`, fileList.String())
		writeProgramTestFiles(t, dir, map[string]string{"tsconfig.explicit.json": diskFiles["tsconfig.explicit.json"]})
		explicitDecl := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"tsconfig.explicit.json"}}
		explicitPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
		for _, tf := range allTargets {
			explicitPolicies[tf] = rslintconfig.ProjectPolicy{ExplicitProject: explicitDecl}
		}
		explicitSet, err := NewSession(fsys).BuildProjects(ProjectBuildRequest{
			Scope:                 Targeted,
			Targets:               target.Plan{Files: allTargets},
			Policies:              explicitPolicies,
			OneShot:               false,
			RightSizeCheckerPools: true,
		})
		if err != nil || explicitSet.Len() != 1 {
			t.Fatalf("BuildProjects(explicit checkers=4): len=%d err=%v", explicitSet.Len(), err)
		}
		explicitProg := explicitSet.Programs()[0]
		if got := explicitProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("explicit checkers=4 ConfiguredCheckerCount = %d, want 4", got)
		}
		explicitProg.ShrinkCheckersAfterNative(explicitProg.GetSourceFile(paths[0]))
		if got := explicitProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("post-shrink non-OneShot explicit checkers=4 ConfiguredCheckerCount = %d, want 4", got)
		}

		// ReclaimCheckers: true with OneShot: false (as used on --fix rounds)
		// enables ShrinkCheckersAfterNative and per-shard reclamation while
		// preserving non-OneShot Session AST/snapshot reuse.
		reclaimSet, err := NewSession(fsys).BuildProjects(ProjectBuildRequest{
			Scope:                 Targeted,
			Targets:               target.Plan{Files: allTargets},
			Policies:              explicitPolicies,
			OneShot:               false,
			RightSizeCheckerPools: true,
			ReclaimCheckers:       true,
		})
		if err != nil || reclaimSet.Len() != 1 {
			t.Fatalf("BuildProjects(ReclaimCheckers=true): len=%d err=%v", reclaimSet.Len(), err)
		}
		reclaimProg := reclaimSet.Programs()[0]
		if got := reclaimProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ReclaimCheckers=true initial ConfiguredCheckerCount = %d, want 4", got)
		}
		reclaimProg.EnableNativeShardReclamation()
		sf0 := reclaimProg.GetSourceFile(paths[0])
		_, rel := reclaimProg.TypeCheckerForFileExclusive(t.Context(), sf0)
		rel()
		if !reclaimProg.ReclaimNativeShardChecker(sf0) {
			t.Fatal("ReclaimCheckers=true did not reclaim materialized shard checker")
		}
		reclaimProg.ShrinkCheckersAfterNative(sf0)
		if got := reclaimProg.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ReclaimCheckers=true post-shrink ConfiguredCheckerCount = %d, want 1", got)
		}
	})
}

func TestPlanLoadsLazyModuleResolutionOptInVsDefaultImmutability(t *testing.T) {
	const totalFiles = unboundRootBatchSize + 2
	makeFixture := func(t *testing.T, crossFile bool) (string, target.Plan, map[target.File]rslintconfig.ProjectPolicy, []string) {
		t.Helper()
		dir := tspath.NormalizePath(t.TempDir())
		files := make(map[string]string, totalFiles+4)
		files["package.json"] = `{"name":"lazy-opt-in","version":"1.0.0","type":"module"}`
		files["node_modules/lazy-pkg/package.json"] = `{"name":"lazy-pkg","version":"1.0.0","main":"./index.js"}`
		files["node_modules/lazy-pkg/index.js"] = "export const v = 1;\n"
		files["src/dep.js"] = "export const dep = 1;\n"
		paths := make([]string, 0, totalFiles)
		for i := range totalFiles {
			rel := fmt.Sprintf("src/f_%03d.ts", i)
			files[rel] = "import { v } from 'lazy-pkg';\nimport { dep } from './dep';\nexport const out = v + dep;\n"
			paths = append(paths, tspath.ResolvePath(dir, rel))
		}
		writeProgramTestFiles(t, dir, files)
		base := bundled.WrapFS(osvfs.FS())
		targets := make([]target.File, len(paths))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
		for i, p := range paths {
			tf := testLintTarget(base, dir, p)
			targets[i] = tf
			policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: crossFile}
		}
		return dir, target.Plan{Files: targets}, policies, paths
	}

	for _, crossFile := range []bool{false, true} {
		label := "source_only"
		if crossFile {
			label = "root_universe"
		}
		t.Run("opt_in_defers_probes/"+label, func(t *testing.T) {
			dir, plan, policies, paths := makeFixture(t, crossFile)
			countingFS := &loaderProbeCountingFS{FS: bundled.WrapFS(osvfs.FS())}
			session := NewSession(countingFS)
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:                ActiveOwners,
				Targets:              plan,
				Policies:             policies,
				OneShot:              true,
				LazyModuleResolution: true,
				SingleThreaded:       true,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
			}

			countingFS.reset()
			res, err := loads[0].Load()
			if err != nil || len(res.Programs) != 1 {
				t.Fatalf("batch 0 Load: %v", err)
			}
			for _, probed := range countingFS.snapshot() {
				if strings.Contains(probed, "node_modules/lazy-pkg") {
					t.Fatalf("LazyModuleResolution=true eagerly probed %q during Load()", probed)
				}
			}
			// First query resolves lazily and matches exact disk resolution.
			prog := res.Programs[0]
			sf := prog.GetSourceFile(paths[0])
			if sf == nil || len(sf.Imports()) != 2 {
				t.Fatalf("missing source file or imports for %q", paths[0])
			}
			resolved := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
			want := bundled.WrapFS(osvfs.FS()).Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(dir, "node_modules/lazy-pkg/index.js"))).AsString()
			if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != want {
				t.Fatalf("lazy resolution = %+v, want %q", resolved, want)
			}
		})
	}

	// Default (LazyModuleResolution: false) keeps both OneShot and non-OneShot
	// published Programs frozen across post-Load Session.FS().WriteFile mutations.
	for _, oneShot := range []bool{false, true} {
		t.Run(fmt.Sprintf("default_immutability/oneShot=%t", oneShot), func(t *testing.T) {
			dir, plan, policies, paths := makeFixture(t, false)
			session := NewSession(projectfs.NewCachedDiskFS())
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:          ActiveOwners,
				Targets:        plan,
				Policies:       policies,
				OneShot:        oneShot,
				SingleThreaded: true,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
			}
			res, err := loads[0].Load()
			if err != nil || len(res.Programs) != 1 {
				t.Fatalf("batch 0 Load: %v", err)
			}
			depTS := tspath.ResolvePath(dir, "src/dep.ts")
			if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(depTS), "export const dep = 2;\n"); err != nil {
				t.Fatalf("Session.FS().WriteFile(dep.ts): %v", err)
			}
			prog := res.Programs[0]
			sf := prog.GetSourceFile(paths[0])
			resolved := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[1])
			want := tspath.ResolvePath(dir, "src/dep.js")
			if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != want {
				t.Fatalf("oneShot=%t post-Load resolution drifted to %+v, want load-time %q", oneShot, resolved, want)
			}
		})
	}
}

func TestLazyModuleResolutionSingleBatchBuildProjectsAndLoadCLI(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"package.json":                       `{"name":"lazy-single-batch","version":"1.0.0","type":"module"}`,
		"node_modules/lazy-pkg/package.json": `{"name":"lazy-pkg","version":"1.0.0","main":"./index.js"}`,
		"node_modules/lazy-pkg/index.js":     "export const v = 1;\n",
		"src/a.ts":                           "import { v } from 'lazy-pkg';\nexport const out = v;\n",
	})
	base := bundled.WrapFS(osvfs.FS())
	filePath := tspath.ResolvePath(dir, "src/a.ts")
	tf := testLintTarget(base, dir, filePath)
	plan := target.Plan{Files: []target.File{tf}}
	policies := map[target.File]rslintconfig.ProjectPolicy{tf: {}}

	t.Run("lazy_opt_in_defers_probes", func(t *testing.T) {
		countingFS := &loaderProbeCountingFS{FS: base}
		session := NewSession(countingFS)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:                ActiveOwners,
			Targets:              plan,
			Policies:             policies,
			OneShot:              true,
			LazyModuleResolution: true,
			SingleThreaded:       true,
		})
		if err != nil {
			t.Fatalf("BuildProjects: %v", err)
		}

		countingFS.reset()
		binding, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(binding.Programs) != 1 {
			t.Fatalf("LoadCLI: programs=%d err=%v", len(binding.Programs), err)
		}
		for _, probed := range countingFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				t.Fatalf("LazyModuleResolution=true eagerly probed %q during LoadCLI", probed)
			}
		}

		prog := binding.Programs[0]
		sf := prog.GetSourceFile(filePath)
		if sf == nil || len(sf.Imports()) != 1 {
			t.Fatalf("missing source file or import for %q", filePath)
		}
		resolved := prog.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		want := base.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(dir, "node_modules/lazy-pkg/index.js"))).AsString()
		if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != want {
			t.Fatalf("lazy resolution = %+v, want %q", resolved, want)
		}
	})

	t.Run("default_stays_eager", func(t *testing.T) {
		countingFS := &loaderProbeCountingFS{FS: base}
		session := NewSession(countingFS)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("BuildProjects: %v", err)
		}

		countingFS.reset()
		binding, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(binding.Programs) != 1 {
			t.Fatalf("LoadCLI: programs=%d err=%v", len(binding.Programs), err)
		}
		sawProbe := false
		for _, probed := range countingFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				sawProbe = true
				break
			}
		}
		if !sawProbe {
			t.Fatal("default LazyModuleResolution=false did not eagerly resolve lazy-pkg during LoadCLI")
		}
	})
}

func TestSharedFSCachePlanLoadsAndLoadCLISharingAndSoundness(t *testing.T) {
	t.Run("plan_loads_shares_across_configured_projects_and_unbound_batches", func(t *testing.T) {
		const unboundCount = unboundRootBatchSize + 8
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := map[string]string{
			"package.json":        `{"name":"shared-fs-mono","version":"1.0.0"}`,
			"tsconfig.base.json":  `{"compilerOptions":{"strict":true,"jsx":"react-jsx"}}`,
			"tsconfig.query.json": `{"extends":"./tsconfig.base.json","compilerOptions":{"target":"es2022"}}`,
			"a/tsconfig.json":     `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":              "export const a = 1;\n",
			"b/tsconfig.json":     `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":              "export const b = 2;\n",
		}
		for i := range unboundCount {
			diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
		}
		writeProgramTestFiles(t, dir, diskFiles)

		baseFS := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetA := testLintTarget(baseFS, dir, aPath)
		targetB := testLintTarget(baseFS, dir, bPath)

		targets := make([]target.File, 0, 2+unboundCount)
		targets = append(targets, targetA, targetB)
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: declA},
			targetB: {ExplicitProject: declB},
		}
		for i := range unboundCount {
			p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
			tf := testLintTarget(baseFS, dir, p)
			targets = append(targets, tf)
			policies[tf] = rslintconfig.ProjectPolicy{}
		}

		session := NewSession(baseFS)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        target.Plan{Files: targets},
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 4 {
			t.Fatalf("PlanLoads expected 4 loads (2 configured + 2 unbound), got %d err=%v", len(loads), err)
		}

		type customFSKey struct{}
		var builds atomic.Int32
		progs := make([]*lintprogram.Program, 0, len(loads))
		for i, load := range loads {
			res, loadErr := load.Load()
			if loadErr != nil || len(res.Programs) != 1 {
				t.Fatalf("load[%d]: programs=%d err=%v", i, len(res.Programs), loadErr)
			}
			progs = append(progs, res.Programs[0])
		}

		var firstTracker lintprogram.ExternalReadTracker
		queryConfigPath := tspath.ResolvePath(dir, "tsconfig.query.json")
		firstOpts := tsconfig.Read(progs[0].WithExternalReadTracker(&firstTracker), queryConfigPath)
		if firstOpts == nil || firstOpts.Jsx != core.JsxEmitReactJSX || !firstTracker.ObservedExternalFS() || firstTracker.ObservedProgram() {
			t.Fatalf("prog[0] tsconfig.Read = %#v ext=%v prog=%v", firstOpts, firstTracker.ObservedExternalFS(), firstTracker.ObservedProgram())
		}
		firstPkg := packagejson.Read(progs[0], dir)
		if firstPkg == nil {
			t.Fatal("prog[0] packagejson.Read returned nil")
		}
		firstVal := lintprogram.CachedByFS(progs[0], customFSKey{}, func() string {
			builds.Add(1)
			return "shared-payload"
		})
		if firstVal != "shared-payload" || builds.Load() != 1 {
			t.Fatalf("prog[0] CachedByFS = %q builds=%d", firstVal, builds.Load())
		}

		// Every sibling Program (second configured project AND both streamed
		// unbound batches) must hit the exact same SharedFSCache entries.
		for i := 1; i < len(progs); i++ {
			var tracker lintprogram.ExternalReadTracker
			tracked := progs[i].WithExternalReadTracker(&tracker)
			if got := tsconfig.Read(tracked, queryConfigPath); got != firstOpts {
				t.Fatalf("prog[%d] tsconfig.Read did not share SharedFSCache with prog[0]", i)
			}
			if !tracker.ObservedExternalFS() || tracker.ObservedProgram() {
				t.Fatalf("prog[%d] tracker: ext=%v prog=%v", i, tracker.ObservedExternalFS(), tracker.ObservedProgram())
			}
			if got := packagejson.Read(progs[i], dir); got != firstPkg {
				t.Fatalf("prog[%d] packagejson.Read did not share SharedFSCache with prog[0]", i)
			}
			if got := lintprogram.CachedByFS(progs[i], customFSKey{}, func() string {
				builds.Add(1)
				return "rebuilt"
			}); got != "shared-payload" {
				t.Fatalf("prog[%d] CachedByFS = %q, want shared-payload", i, got)
			}
		}
		if got := builds.Load(); got != 1 {
			t.Fatalf("CachedByFS built %d times across 4 sibling Programs, want 1", got)
		}
	})

	t.Run("plan_loads_isolates_root_universe_batches_from_configured_projects", func(t *testing.T) {
		const unboundCount = unboundRootBatchSize + 4
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := map[string]string{
			"package.json":    `{"name":"univ-isolated-fs","version":"1.0.0"}`,
			"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":          "export const a = 1;\n",
		}
		for i := range unboundCount {
			diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
		}
		writeProgramTestFiles(t, dir, diskFiles)

		baseFS := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		targetA := testLintTarget(baseFS, dir, aPath)

		targets := make([]target.File, 0, 1+unboundCount)
		targets = append(targets, targetA)
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: declA},
		}
		for i := range unboundCount {
			p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
			tf := testLintTarget(baseFS, dir, p)
			targets = append(targets, tf)
			policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
		}

		loads, err := NewSession(baseFS).PlanLoads(ProjectBuildRequest{
			Scope:    ActiveOwners,
			Targets:  target.Plan{Files: targets},
			Policies: policies,
			OneShot:  true,
		}, dir, false)
		if err != nil || len(loads) != 3 {
			t.Fatalf("PlanLoads expected 3 loads (1 configured + 2 RootUniverse batches), got %d err=%v", len(loads), err)
		}

		progs := make([]*lintprogram.Program, len(loads))
		var wg sync.WaitGroup
		errCh := make(chan error, len(loads))
		for i, load := range loads {
			wg.Add(1)
			go func(idx int, l ProgramLoad) {
				defer wg.Done()
				res, lErr := l.Load()
				if lErr != nil {
					errCh <- lErr
					return
				}
				progs[idx] = res.Programs[0]
			}(i, load)
		}
		wg.Wait()
		close(errCh)
		for lErr := range errCh {
			t.Fatal(lErr)
		}

		// Sibling RootUniverse batches still share CachedByFS through universeCache,
		// while remaining isolated from the configured project's live-FS SharedFSCache.
		pkgConfigured := packagejson.Read(progs[0], dir)
		pkgBatch0 := packagejson.Read(progs[1], dir)
		pkgBatch1 := packagejson.Read(progs[2], dir)
		if pkgConfigured == nil || pkgBatch0 == nil || pkgBatch1 == nil {
			t.Fatalf("unexpected nil package.json: configured=%v batch0=%v batch1=%v", pkgConfigured, pkgBatch0, pkgBatch1)
		}
		if pkgBatch0 != pkgBatch1 {
			t.Fatal("sibling RootUniverse batches did not share CachedByFS via universeCache")
		}
		if pkgBatch0 == pkgConfigured {
			t.Fatal("RootUniverse batch shared live-FS SharedFSCache with configured project")
		}
	})

	t.Run("load_cli_shares_across_configured_and_unbound_and_isolates_after_mutation", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"package.json":    `{"name":"load-cli-shared-v1","version":"1.0.0"}`,
			"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":          "export const a = 1;\n",
			"unbound.ts":      "export const u = 2;\n",
		})
		baseFS := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		uPath := tspath.ResolvePath(dir, "unbound.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		targetA := testLintTarget(baseFS, dir, aPath)
		targetU := testLintTarget(baseFS, dir, uPath)
		plan := target.Plan{Files: []target.File{targetA, targetU}}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: declA},
			targetU: {},
		}

		// Same immutable generation: single configured project + unbound root share SharedFSCache.
		session := NewSession(baseFS)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		})
		if err != nil || set.Len() != 1 {
			t.Fatalf("BuildProjects: len=%d err=%v", set.Len(), err)
		}
		binding, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(binding.Programs) != 2 {
			t.Fatalf("LoadCLI: programs=%d err=%v", len(binding.Programs), err)
		}
		pkg0 := packagejson.Read(binding.Programs[0], dir)
		pkg1 := packagejson.Read(binding.Programs[1], dir)
		if pkg0 == nil || pkg0 != pkg1 {
			t.Fatalf("LoadCLI configured and unbound Programs did not share SharedFSCache: pkg0=%p pkg1=%p", pkg0, pkg1)
		}

		// Mutate package.json through Session.FS().WriteFile between BuildProjects and LoadCLI:
		// unbound Program must NOT reuse set's pre-write SharedFSCache and must observe v2!
		pkgPath := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "package.json"))
		if err := session.FS().WriteFile(pkgPath, `{"name":"load-cli-shared-v2","version":"2.0.0"}`); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		bindingAfterWrite, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(bindingAfterWrite.Programs) != 2 {
			t.Fatalf("LoadCLI after write: programs=%d err=%v", len(bindingAfterWrite.Programs), err)
		}
		// Configured program still holds pre-write v1 entry in set.fsCache; newly built unbound program sees v2.
		if got := packagejson.Read(bindingAfterWrite.Programs[0], dir); got != pkg0 {
			t.Fatalf("pre-write configured Program lost its cached v1 manifest: %v", got)
		}
		pkgAfterWrite := packagejson.Read(bindingAfterWrite.Programs[1], dir)
		if pkgAfterWrite == nil || pkgAfterWrite == pkg0 || pkgAfterWrite.Field("name") != "load-cli-shared-v2" {
			t.Fatalf("post-write unbound Program observed stale manifest: %#v", pkgAfterWrite)
		}

		// InvalidateSourceSnapshots between BuildProjects and LoadCLI also isolates caches.
		if err := os.WriteFile(filepath.FromSlash(pkgPath.AsString()), []byte(`{"name":"load-cli-shared-v3","version":"3.0.0"}`), 0o600); err != nil {
			t.Fatalf("os.WriteFile: %v", err)
		}
		session.InvalidateSourceSnapshots()
		bindingAfterInv, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(bindingAfterInv.Programs) != 2 {
			t.Fatalf("LoadCLI after invalidate: programs=%d err=%v", len(bindingAfterInv.Programs), err)
		}
		pkgAfterInv := packagejson.Read(bindingAfterInv.Programs[1], dir)
		if pkgAfterInv == nil || pkgAfterInv == pkg0 || pkgAfterInv.Field("name") != "load-cli-shared-v3" {
			t.Fatalf("post-invalidate unbound Program observed stale manifest: %#v", pkgAfterInv)
		}
	})

	t.Run("plan_loads_mutation_and_invalidation_soundness", func(t *testing.T) {
		for _, tc := range []struct {
			name                 string
			disableMetadataCache bool
			useSessionFSWrite    bool
			useSourceViewFS      bool
		}{
			{name: "invalidate_default"},
			{name: "session_fs_write_default", useSessionFSWrite: true},
			{name: "session_fs_write_metadata_disabled_raw_fs", disableMetadataCache: true, useSessionFSWrite: true},
			{name: "session_fs_write_metadata_disabled_source_view", disableMetadataCache: true, useSessionFSWrite: true, useSourceViewFS: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.disableMetadataCache {
					t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
				}
				dir := tspath.NormalizePath(t.TempDir())
				writeProgramTestFiles(t, dir, map[string]string{
					"package.json":    `{"name":"manifest-v1","version":"1.0.0"}`,
					"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
					"a/a.ts":          "export const a = 1;\n",
					"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
					"b/b.ts":          "export const b = 2;\n",
				})
				var fsys vfs.FS
				if tc.useSourceViewFS {
					fsys = projectfs.NewCachedDiskFS()
				} else {
					fsys = bundled.WrapFS(osvfs.FS())
				}
				aPath := tspath.ResolvePath(dir, "a/a.ts")
				bPath := tspath.ResolvePath(dir, "b/b.ts")
				declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
				declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
				targetA := testLintTarget(fsys, dir, aPath)
				targetB := testLintTarget(fsys, dir, bPath)

				session := NewSession(fsys)
				loads, err := session.PlanLoads(ProjectBuildRequest{
					Scope:   ActiveOwners,
					Targets: target.Plan{Files: []target.File{targetA, targetB}},
					Policies: map[target.File]rslintconfig.ProjectPolicy{
						targetA: {ExplicitProject: declA},
						targetB: {ExplicitProject: declB},
					},
					OneShot:        true,
					SingleThreaded: true,
				}, dir, false)
				if err != nil || len(loads) != 2 {
					t.Fatalf("PlanLoads: len=%d err=%v", len(loads), err)
				}

				res0, err := loads[0].Load()
				if err != nil {
					t.Fatalf("loads[0]: %v", err)
				}
				pkg0 := packagejson.Read(res0.Programs[0], dir)
				if pkg0 == nil || pkg0.Field("name") != "manifest-v1" {
					t.Fatalf("loads[0] manifest = %#v, want manifest-v1", pkg0)
				}

				pkgPath := tspath.ResolvePath(dir, "package.json")
				const v2JSON = `{"name":"manifest-v2","version":"2.0.0"}`
				if tc.useSessionFSWrite {
					if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(pkgPath), v2JSON); err != nil {
						t.Fatalf("Session.FS().WriteFile: %v", err)
					}
				} else {
					if err := os.WriteFile(filepath.FromSlash(pkgPath), []byte(v2JSON), 0o600); err != nil {
						t.Fatalf("os.WriteFile: %v", err)
					}
					session.InvalidateSourceSnapshots()
				}

				res1, err := loads[1].Load()
				if err != nil {
					t.Fatalf("loads[1]: %v", err)
				}
				pkg1 := packagejson.Read(res1.Programs[0], dir)
				if pkg1 == nil || pkg1.Field("name") != "manifest-v2" {
					t.Fatalf("loads[1] observed stale manifest %#v, want manifest-v2", pkg1)
				}
			})
		}
	})

	t.Run("shared_fs_cache_state_invariants_concurrent_race_and_gc_release", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		type nonCompFS struct {
			vfs.FS
			tags []string
		}
		wrapped := struct{ vfs.FS }{nonCompFS{FS: baseFS, tags: []string{"x"}}}

		state := &sharedFSCacheState{}
		if got := state.get(wrapped, batchResolverVersion{epoch: 1}); got != nil {
			t.Fatalf("non-comparable FS unexpectedly obtained SharedFSCache: %p", got)
		}
		v1 := batchResolverVersion{epoch: 2, writeStarts: 1, writeCompletions: 1, writeEpoch: 1, metaEpoch: 1}
		v2InFlight := batchResolverVersion{epoch: 2, writeStarts: 2, writeCompletions: 1, writeEpoch: 1, metaEpoch: 1}
		v2Settled := batchResolverVersion{epoch: 2, writeStarts: 2, writeCompletions: 2, writeEpoch: 2, metaEpoch: 2}
		if got := state.get(baseFS, v2InFlight); got != nil {
			t.Fatalf("in-flight write version unexpectedly obtained SharedFSCache: %p", got)
		}
		c1 := state.get(baseFS, v1)
		if c1 == nil {
			t.Fatal("expected SharedFSCache for v1")
		}
		if same := state.get(baseFS, v1); same != c1 {
			t.Fatalf("v1 did not reuse SharedFSCache: %p != %p", same, c1)
		}
		// Evicting via in-flight observation clears c1 and blocks regression to v1.
		state.evict(nil, v2InFlight)
		if stale := state.get(baseFS, v1); stale != nil {
			t.Fatalf("older v1 repopulated cache after in-flight eviction: %p", stale)
		}
		c2 := state.get(baseFS, v2Settled)
		if c2 == nil || c2 == c1 {
			t.Fatalf("expected fresh SharedFSCache for v2Settled, got %p (old %p)", c2, c1)
		}
		state.release()
		if after := state.get(baseFS, v2Settled); after != nil {
			t.Fatalf("closed sharedFSCacheState returned %p", after)
		}

		// Verify completed PlanLoads releases coordinator's SharedFSCache reference so
		// cached payloads GC cleanly even while Session and loads slice stay alive.
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":          "export const a = 1;\n",
			"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":          "export const b = 2;\n",
		})
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetA := testLintTarget(baseFS, dir, aPath)
		targetB := testLintTarget(baseFS, dir, bPath)

		session := NewSession(baseFS)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:   ActiveOwners,
			Targets: target.Plan{Files: []target.File{targetA, targetB}},
			Policies: map[target.File]rslintconfig.ProjectPolicy{
				targetA: {ExplicitProject: declA},
				targetB: {ExplicitProject: declB},
			},
			OneShot: true,
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: len=%d err=%v", len(loads), err)
		}

		type gcPayload struct{ id int }
		type gcKey struct{}
		payloadRef := func() weak.Pointer[gcPayload] {
			var wg sync.WaitGroup
			results := make([]LoadResult, len(loads))
			errs := make([]error, len(loads))
			for i, l := range loads {
				wg.Add(1)
				go func(idx int, load ProgramLoad) {
					defer wg.Done()
					results[idx], errs[idx] = load.Load()
				}(i, l)
			}
			wg.Wait()
			for i, lErr := range errs {
				if lErr != nil {
					t.Fatalf("concurrent load[%d]: %v", i, lErr)
				}
			}
			p0 := lintprogram.CachedByFS(results[0].Programs[0], gcKey{}, func() *gcPayload { return &gcPayload{id: 1} })
			p1 := lintprogram.CachedByFS(results[1].Programs[0], gcKey{}, func() *gcPayload { return &gcPayload{id: 2} })
			if p0 != p1 || p0.id != 1 {
				t.Fatal("concurrent PlanLoads projects did not share SharedFSCache")
			}
			return weak.Make(p0)
		}()

		deadline := time.Now().Add(5 * time.Second)
		for payloadRef.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatal("SharedFSCache payload remained pinned after all PlanLoads completed")
			}
			runtime.GC()
			runtime.Gosched()
		}
		runtime.KeepAlive(session)
		runtime.KeepAlive(loads)

		// Concurrent multi-project PlanLoads overlapping Session.FS().WriteFile under -race.
		concDir := tspath.NormalizePath(t.TempDir())
		concDisk := map[string]string{
			"package.json": `{"name":"conc-v1","version":"1.0.0"}`,
		}
		concTargets := make([]target.File, 0, 4)
		concPolicies := make(map[target.File]rslintconfig.ProjectPolicy, 4)
		for i := range 4 {
			sub := fmt.Sprintf("p%d", i)
			concDisk[sub+"/tsconfig.json"] = fmt.Sprintf(`{"compilerOptions":{"noLib":true},"files":["%s.ts"]}`, sub)
			concDisk[sub+"/"+sub+".ts"] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		}
		writeProgramTestFiles(t, concDir, concDisk)
		for i := range 4 {
			sub := fmt.Sprintf("p%d", i)
			p := tspath.ResolvePath(concDir, sub+"/"+sub+".ts")
			tf := testLintTarget(baseFS, concDir, p)
			concTargets = append(concTargets, tf)
			concPolicies[tf] = rslintconfig.ProjectPolicy{
				ExplicitProject: &rslintconfig.ProjectDeclaration{
					BaseDirectory: concDir,
					Patterns:      rslintconfig.ProjectPaths{sub + "/tsconfig.json"},
				},
			}
		}
		concSession := NewSession(baseFS)
		concLoads, err := concSession.PlanLoads(ProjectBuildRequest{
			Scope:    ActiveOwners,
			Targets:  target.Plan{Files: concTargets},
			Policies: concPolicies,
			OneShot:  true,
		}, concDir, false)
		if err != nil || len(concLoads) != 4 {
			t.Fatalf("concurrent PlanLoads: len=%d err=%v", len(concLoads), err)
		}
		concPkgPath := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(concDir, "package.json"))
		var concWG sync.WaitGroup
		concErrCh := make(chan error, len(concLoads)+1)
		for _, l := range concLoads[:3] {
			concWG.Add(1)
			go func(load ProgramLoad) {
				defer concWG.Done()
				res, lErr := load.Load()
				if lErr != nil {
					concErrCh <- lErr
					return
				}
				_ = packagejson.Read(res.Programs[0], concDir)
			}(l)
		}
		concWG.Add(1)
		go func() {
			defer concWG.Done()
			if wErr := concSession.FS().WriteFile(concPkgPath, `{"name":"conc-v2","version":"2.0.0"}`); wErr != nil {
				concErrCh <- wErr
			}
		}()
		concWG.Wait()
		close(concErrCh)
		for cErr := range concErrCh {
			t.Fatal(cErr)
		}
		// Final load started strictly after the write must observe conc-v2, never stale conc-v1.
		finalRes, err := concLoads[3].Load()
		if err != nil {
			t.Fatalf("final concurrent load: %v", err)
		}
		if pkg := packagejson.Read(finalRes.Programs[0], concDir); pkg == nil || pkg.Field("name") != "conc-v2" {
			t.Fatalf("post-concurrent-write load observed stale manifest %#v, want conc-v2", pkg)
		}
	})
}

func TestOneShotMixedPlanSharedTargetCoherenceAndUniverseFSIsolation(t *testing.T) {
	planMixed := func(t *testing.T, crossFile bool, typedBody string) (string, *Session, []ProgramLoad) {
		t.Helper()
		tmp, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := tspath.NormalizePath(tmp)
		files := map[string]string{
			"tsconfig.json": `{"files":["typed.ts"],"compilerOptions":{"noLib":true}}`,
			"typed.ts":      typedBody,
			"shared.ts":     "export const x: number = 1;",
		}
		names := []string{"typed.ts", "shared.ts"}
		for i := range unboundRootBatchSize {
			name := fmt.Sprintf("u%03d.ts", i)
			files[name] = "export {};"
			names = append(names, name)
		}
		writeProgramTestFiles(t, dir, files)
		fs := projectfs.NewCachedDiskFS()
		plan := target.Plan{}
		policies := make(map[target.File]rslintconfig.ProjectPolicy)
		for _, name := range names {
			f := testLintTarget(fs, dir, tspath.ResolvePath(dir, name))
			plan.Files = append(plan.Files, f)
			policies[f] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: crossFile}
		}
		policies[plan.Files[0]] = rslintconfig.ProjectPolicy{
			ExplicitProject: &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"tsconfig.json"}},
		}
		frozen, err := WithFrozenIO(fs, plan.PathSpaces(), plan.Files)
		if err != nil {
			t.Fatal(err)
		}
		session := NewSession(frozen)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope: ActiveOwners, Targets: plan, Policies: policies, OneShot: true, SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 3 {
			t.Fatalf("expected one project and two batches, got %d loads, err=%v", len(loads), err)
		}
		return dir, session, loads
	}

	loadProgram := func(t *testing.T, load ProgramLoad) *lintprogram.Program {
		t.Helper()
		result, err := load.Load()
		if err != nil || len(result.Programs) != 1 {
			t.Fatalf("expected one Program, got %d, err=%v", len(result.Programs), err)
		}
		return result.Programs[0]
	}

	// Regression 1: configured project transitively imports shared.ts which is
	// also an unbound lint target in a later batch. After configured projects
	// complete, non-overlapping configured raw texts (typed.ts) must still be
	// reclaimed immediately, while shared.ts stays coherent across disk edits
	// for both crossFile=false and crossFile=true, and is released once its
	// consuming batch completes.
	for _, crossFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared_target_coherence_crossFile=%v", crossFile), func(t *testing.T) {
			padding := strings.Repeat("p", 64*1024)
			typedBody := fmt.Sprintf("import { x } from \"./shared\";\nexport const y: number = x;\nexport const pad = %q;\n", padding)
			dir, session, loads := planMixed(t, crossFile, typedBody)
			typedPath := tspath.ResolvePath(dir, "typed.ts")
			sharedPath := tspath.ResolvePath(dir, "shared.ts")

			var originalShared string
			typedTextRef := func() weak.Pointer[byte] {
				project := loadProgram(t, loads[0])
				imported := project.GetSourceFile(sharedPath)
				if imported == nil || imported.Text() != "export const x: number = 1;" {
					t.Fatal("missing original import")
				}
				originalShared = strings.Clone(imported.Text())
				typedSF := project.GetSourceFile(typedPath)
				if typedSF == nil {
					t.Fatal("missing typed.ts")
				}
				return weak.Make(unsafe.StringData(typedSF.Text()))
			}()

			// Non-overlapping configured project raw source text must already be
			// released from g.sources before unbound batches load.
			deadline := time.Now().Add(5 * time.Second)
			for typedTextRef.Value() != nil {
				if time.Now().After(deadline) {
					t.Fatal("non-overlapping configured project typed.ts remained pinned in g.sources")
				}
				runtime.GC()
				runtime.Gosched()
			}

			if err := os.WriteFile(filepath.FromSlash(sharedPath), []byte("export const x: string = 'edit';"), 0o600); err != nil {
				t.Fatal(err)
			}
			batch0 := loadProgram(t, loads[1])
			root := batch0.GetSourceFile(sharedPath)
			if root == nil {
				t.Fatal("missing unbound target shared.ts")
			}
			if root.Text() != originalShared {
				t.Fatalf("same load plan read two versions of shared.ts, project=%q batch=%q", originalShared, root.Text())
			}
			loadProgram(t, loads[2])
			runtime.KeepAlive(session)
		})
	}

	// Regression 2: RootUniverse snapshot FS hides files created after capture
	// (late.js). Configured projects observing the live FS must never pollute
	// RootUniverse batches via SharedFSCache.
	t.Run("root_universe_fs_isolated_from_configured_project_shared_fs_cache", func(t *testing.T) {
		dir, _, loads := planMixed(t, true, `import { x } from "./shared"; export const y: number = x;`)
		project := loadProgram(t, loads[0])
		batch0 := loadProgram(t, loads[1])
		latePath := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "late.js"))
		if err := os.WriteFile(filepath.FromSlash(latePath.AsString()), []byte("export {};"), 0o600); err != nil {
			t.Fatal(err)
		}
		if batch0.FS().FileExists(latePath) || !project.FS().FileExists(latePath) {
			t.Fatal("expected late.js to be visible only to the configured project")
		}
		resolve := func(p *lintprogram.Program, from string) string {
			return moduleresolver.ResolveModule(p, "./late.js", tspath.ResolvePath(dir, from), moduleresolver.Options{})
		}
		isolated := batch0.WithSharedFSCache(lintprogram.NewSharedFSCache())
		if got := resolve(isolated, "shared.ts"); got != "" {
			t.Fatalf("expected an isolated miss, got %q", got)
		}
		if got := resolve(project, "typed.ts"); got != latePath.AsString() {
			t.Fatalf("configured lookup got %q, want %q", got, latePath)
		}
		if got := resolve(batch0, "shared.ts"); got != "" {
			t.Fatalf("batch FS and isolated lookup both miss, shared lookup resolved %q", got)
		}
		batch1 := loadProgram(t, loads[2])
		if got := resolve(batch1, "u191.ts"); got != "" {
			t.Fatalf("second RootUniverse batch unexpectedly resolved late.js: %q", got)
		}
	})

	t.Run("retained_reader_during_one_shot", func(t *testing.T) {
		dir, session, loads := planMixed(t, false, "import './shared'; import './u191';")
		path := tspath.ResolvePath(dir, "shared.ts")
		project := loadProgram(t, loads[0])
		imported := project.GetSourceFile(path)
		if imported == nil || imported.Text() != "export const x: number = 1;" {
			t.Fatal("missing original import")
		}
		other := tspath.ResolvePath(dir, "u191.ts")
		if project.GetSourceFile(other) == nil {
			t.Fatal("missing the second batch's import")
		}
		reader := session.SnapshotReader()
		before, ok := reader(path)
		if !ok || before != imported.Text() {
			t.Fatalf("reader did not capture the original import, got %q", before)
		}
		if err := os.WriteFile(filepath.FromSlash(path), []byte("export const x: string = 'edit';"), 0o600); err != nil {
			t.Fatal(err)
		}
		if text, ok := reader(path); !ok || text != before {
			t.Fatalf("reader changed before the batch ran, got %q", text)
		}
		batch := loadProgram(t, loads[1])
		if root := batch.GetSourceFile(path); root == nil || root.Text() != before {
			t.Fatal("batch lost the original text")
		}
		if batch.GetSourceFile(other) != nil {
			t.Fatal("u191.ts must be in the second batch")
		}
		// The second batch still needs u191.ts, so the pruned generation remains active;
		// the pinned SnapshotReader must stay immutable across both batch completions.
		if after, ok := reader(path); !ok || after != before {
			t.Fatalf("same reader changed from %q to %q after the first batch", before, after)
		}
		if loadProgram(t, loads[2]).GetSourceFile(other) == nil {
			t.Fatal("second batch did not include u191.ts")
		}
		if afterFinal, ok := reader(path); !ok || afterFinal != before {
			t.Fatalf("same reader changed from %q to %q after the final batch", before, afterFinal)
		}
	})

	// Regression 3: 1 configured project + 32 unbound batches of 192 files
	// (6,144 targets) where the configured project imports 1 file per batch.
	// Verify every batch observes its original pre-edit snapshot AND each
	// retained snapshot is released immediately in O(1) as soon as its
	// consuming batch completes (while remaining batches stay coherent).
	t.Run("one_project_32_batches_one_shared_per_batch_coherence_and_incremental_gc", func(t *testing.T) {
		const (
			batchCount = 32
			bodySize   = 64 * 1024
		)
		tmp, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := tspath.NormalizePath(tmp)
		sharedPaths := make([]string, batchCount)
		sharedOriginals := make([]string, batchCount)
		func() {
			padding := strings.Repeat("s", bodySize)
			var typedImports strings.Builder
			diskFiles := make(map[string]string, batchCount*unboundRootBatchSize+2)
			for b := range batchCount {
				sharedRel := fmt.Sprintf("b_%02d/shared_%02d.ts", b, b)
				sharedText := fmt.Sprintf("export const s%02d: number = %d;\nexport const pad%02d = %q;\n", b, b, b, padding)
				diskFiles[sharedRel] = sharedText
				sharedPaths[b] = tspath.ResolvePath(dir, sharedRel)
				sharedOriginals[b] = sharedText
				fmt.Fprintf(&typedImports, "import { s%02d } from \"./b_%02d/shared_%02d\";\n", b, b, b)
				for j := 1; j < unboundRootBatchSize; j++ {
					diskFiles[fmt.Sprintf("b_%02d/u_%03d.ts", b, j)] = "export {};\n"
				}
			}
			fmt.Fprintf(&typedImports, "export const sum = s00 + s31;\nexport const typedPad = %q;\n", padding)
			diskFiles["tsconfig.json"] = `{"files":["typed.ts"],"compilerOptions":{"noLib":true}}`
			diskFiles["typed.ts"] = typedImports.String()
			writeProgramTestFiles(t, dir, diskFiles)
		}()

		fs := projectfs.NewCachedDiskFS()
		typedPath := tspath.ResolvePath(dir, "typed.ts")
		typedTarget := testLintTarget(fs, dir, typedPath)
		plan := target.Plan{Files: make([]target.File, 0, 1+batchCount*unboundRootBatchSize)}
		plan.Files = append(plan.Files, typedTarget)
		policies := make(map[target.File]rslintconfig.ProjectPolicy, 1+batchCount*unboundRootBatchSize)
		policies[typedTarget] = rslintconfig.ProjectPolicy{
			ExplicitProject: &rslintconfig.ProjectDeclaration{
				BaseDirectory: dir,
				Patterns:      rslintconfig.ProjectPaths{"tsconfig.json"},
			},
		}
		unboundFiles := make([]target.File, 0, batchCount*unboundRootBatchSize)
		for b := range batchCount {
			st := testLintTarget(fs, dir, sharedPaths[b])
			unboundFiles = append(unboundFiles, st)
			for j := 1; j < unboundRootBatchSize; j++ {
				p := tspath.ResolvePath(dir, fmt.Sprintf("b_%02d/u_%03d.ts", b, j))
				unboundFiles = append(unboundFiles, testLintTarget(fs, dir, p))
			}
		}
		for _, tf := range unboundFiles {
			plan.Files = append(plan.Files, tf)
			policies[tf] = rslintconfig.ProjectPolicy{}
		}
		frozen, err := WithFrozenIO(fs, plan.PathSpaces(), plan.Files)
		if err != nil {
			t.Fatal(err)
		}
		session := NewSession(frozen)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:    ActiveOwners,
			Targets:  plan,
			Policies: policies,
			OneShot:  true,
		}, dir, false)
		if err != nil || len(loads) != 1+batchCount {
			t.Fatalf("PlanLoads expected %d loads (1 project + %d batches), got %d err=%v", 1+batchCount, batchCount, len(loads), err)
		}

		// Load configured project and drop it; capture weak refs to typed.ts and
		// all 32 shared_XX.ts raw buffers.
		typedRef, sharedRefs := func() (weak.Pointer[byte], []weak.Pointer[byte]) {
			project := loadProgram(t, loads[0])
			typedSF := project.GetSourceFile(typedPath)
			if typedSF == nil || len(typedSF.Text()) < bodySize {
				t.Fatal("missing typed.ts")
			}
			refs := make([]weak.Pointer[byte], batchCount)
			for b := range batchCount {
				sf := project.GetSourceFile(sharedPaths[b])
				if sf == nil || sf.Text() != sharedOriginals[b] {
					t.Fatalf("configured project missing expected shared_%02d.ts", b)
				}
				refs[b] = weak.Make(unsafe.StringData(sf.Text()))
			}
			return weak.Make(unsafe.StringData(typedSF.Text())), refs
		}()

		// Non-overlapping typed.ts must already be GC-reclaimed before batch 0 loads.
		waitWeakByteReclaimed := func(ref weak.Pointer[byte], label string) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for ref.Value() != nil {
				if time.Now().After(deadline) {
					t.Fatalf("%s remained pinned after release", label)
				}
				runtime.GC()
				runtime.Gosched()
			}
		}
		waitWeakByteReclaimed(typedRef, "configured project typed.ts")

		// Mutate all 32 shared_XX.ts files on disk.
		for b := range batchCount {
			if err := os.WriteFile(filepath.FromSlash(sharedPaths[b]), []byte(fmt.Sprintf("export const s%02d: string = 'edited';\n", b)), 0o600); err != nil {
				t.Fatalf("overwrite shared_%02d.ts: %v", b, err)
			}
		}

		// Load all 32 unbound batches sequentially: each batch must observe its
		// original pre-edit shared_XX.ts snapshot AND release that snapshot from
		// g.sources immediately upon completion.
		for b := range batchCount {
			func(batchIdx int) {
				prog := loadProgram(t, loads[1+batchIdx])
				sf := prog.GetSourceFile(sharedPaths[batchIdx])
				if sf == nil {
					t.Fatalf("batch %d missing shared_%02d.ts", batchIdx, batchIdx)
				}
				if sf.Text() != sharedOriginals[batchIdx] {
					t.Fatalf("batch %d read drifted shared_%02d.ts: got %q", batchIdx, batchIdx, sf.Text())
				}
			}(b)
			// Check immediate O(1) per-batch reclamation on sampled batches
			// (first, middle, last) to keep GC pauses fast while proving
			// snapshots release incrementally before later batches run.
			if b == 0 || b == batchCount/2 || b == batchCount-1 {
				sharedOriginals[b] = ""
				waitWeakByteReclaimed(sharedRefs[b], fmt.Sprintf("retained shared_%02d.ts after batch %d", b, b))
			}
		}
		runtime.KeepAlive(session)
		runtime.KeepAlive(loads)
	})
}

func TestOneShotSnapshotTrackerLinearPruneAndPerBatchDeletion(t *testing.T) {
	const (
		batchCount = 32
		batchSize  = unboundRootBatchSize
	)
	dir := tspath.NormalizePath(t.TempDir())
	files := make(map[string]string, batchCount+1)
	files["typed.ts"] = "export const typed = 1;\n"
	sharedPaths := make([]string, batchCount)
	for b := range batchCount {
		rel := fmt.Sprintf("b_%02d/shared_%02d.ts", b, b)
		files[rel] = fmt.Sprintf("export const s%02d = %d;\n", b, b)
		sharedPaths[b] = tspath.ResolvePath(dir, rel)
	}
	writeProgramTestFiles(t, dir, files)

	fs := bundled.WrapFS(osvfs.FS())
	session := NewSession(fs)
	// Seed g.sources with typed.ts + all 32 shared_XX.ts files (simulating configured project reads).
	read := session.SnapshotReader()
	if _, ok := read(tspath.ResolvePath(dir, "typed.ts")); !ok {
		t.Fatal("failed to seed typed.ts")
	}
	for b := range batchCount {
		if _, ok := read(sharedPaths[b]); !ok {
			t.Fatalf("failed to seed shared_%02d.ts", b)
		}
	}

	tracker := newOneShotSnapshotTracker(true, session, dir)
	slotIndexes := make([]int, batchCount)
	for b := range batchCount {
		batch := make([]target.File, 0, batchSize)
		// Include canonical path identical to Path on batch 0 and distinct alias on batch 1
		// to verify per-slot key deduplication.
		st := testLintTarget(fs, dir, sharedPaths[b])
		batch = append(batch, st)
		for j := 1; j < batchSize; j++ {
			p := tspath.ResolvePath(dir, fmt.Sprintf("b_%02d/u_%03d.ts", b, j))
			batch = append(batch, target.File{
				PathIdentity:    rslintconfig.PathIdentity{Path: p, CanonicalPath: p},
				ConfigDirectory: dir,
			})
		}
		slotIndexes[b] = tracker.registerUnboundSlot(batch)
	}
	// Add one extra slot referencing sharedPaths[0] to exercise multi-consumer reference counting.
	extraConsumerSlot := tracker.registerUnboundSlot([]target.File{testLintTarget(fs, dir, sharedPaths[0])})
	tracker.setConfiguredLoads(1)

	// Completing the configured project triggers the single O(N) prune.
	tracker.endConfigured()
	if tracker.pruneCalls != 1 {
		t.Fatalf("pruneCalls after configured completion = %d, want 1", tracker.pruneCalls)
	}
	if len(tracker.retainedConsumers) != batchCount {
		t.Fatalf("retainedConsumers len = %d, want %d", len(tracker.retainedConsumers), batchCount)
	}
	if tracker.retainedConsumers[sharedPaths[0]] != 2 {
		t.Fatalf("retainedConsumers[shared_00] = %d, want 2", tracker.retainedConsumers[sharedPaths[0]])
	}
	for i := range tracker.slots {
		if tracker.slots[i].files != nil {
			t.Fatalf("slot %d still retained full files slice after initial prune", i)
		}
		if len(tracker.slots[i].retainedKeys) != 1 {
			t.Fatalf("slot %d retainedKeys len = %d, want 1", i, len(tracker.slots[i].retainedKeys))
		}
	}

	// Complete batch 0: shared_00 still has extraConsumerSlot pending (count 2 -> 1),
	// so it must NOT be deleted yet.
	mode0 := tracker.beginUnbound()
	if mode0 != unboundSnapshotsReadOnly {
		t.Fatalf("batch 0 mode = %v, want unboundSnapshotsReadOnly", mode0)
	}
	tracker.endUnbound(slotIndexes[0], mode0)
	if tracker.pruneCalls != 1 {
		t.Fatalf("batch 0 triggered extra prune: pruneCalls = %d, want 1", tracker.pruneCalls)
	}
	if tracker.slotKeyDeletes != 0 || tracker.retainedConsumers[sharedPaths[0]] != 1 {
		t.Fatalf("shared_00 deleted prematurely: deletes=%d remaining=%d", tracker.slotKeyDeletes, tracker.retainedConsumers[sharedPaths[0]])
	}

	// Complete batches 1..31 and extraConsumerSlot: every completion must delete
	// its key in O(1) without ever running pruneLocked again!
	for b := 1; b < batchCount; b++ {
		mode := tracker.beginUnbound()
		if mode != unboundSnapshotsReadOnly {
			t.Fatalf("batch %d mode = %v, want unboundSnapshotsReadOnly", b, mode)
		}
		tracker.endUnbound(slotIndexes[b], mode)
	}
	extraMode := tracker.beginUnbound()
	if extraMode != unboundSnapshotsReadOnly {
		t.Fatalf("extraConsumerSlot mode = %v, want unboundSnapshotsReadOnly", extraMode)
	}
	tracker.endUnbound(extraConsumerSlot, extraMode)

	if tracker.pruneCalls != 1 {
		t.Fatalf("total pruneCalls across %d batches = %d, want exactly 1 (O(N) linear)", batchCount+1, tracker.pruneCalls)
	}
	if tracker.slotKeyDeletes != batchCount {
		t.Fatalf("slotKeyDeletes = %d, want %d", tracker.slotKeyDeletes, batchCount)
	}
	if tracker.prunedGen != nil || tracker.retainedConsumers != nil {
		t.Fatalf("tracker did not release prunedGen/retainedConsumers after final consumer finished")
	}
	if afterMode := tracker.beginUnbound(); afterMode != unboundSnapshotsNone {
		t.Fatalf("mode after all retained consumers completed = %v, want unboundSnapshotsNone", afterMode)
	}

	// Purely unbound one-shot plans (configuredLoads == 0) must release
	// initialGen and slot file slices immediately instead of pinning an old
	// sourceGeneration struct.
	unboundOnly := newOneShotSnapshotTracker(true, session, dir)
	unboundOnly.registerUnboundSlot([]target.File{testLintTarget(fs, dir, sharedPaths[0])})
	if unboundOnly.initialGen == nil {
		t.Fatal("expected initialGen to be populated before setConfiguredLoads(0)")
	}
	unboundOnly.setConfiguredLoads(0)
	if unboundOnly.initialGen != nil {
		t.Fatal("setConfiguredLoads(0) retained initialGen")
	}
	if unboundOnly.slots[0].files != nil {
		t.Fatal("setConfiguredLoads(0) retained slot files")
	}
}

func TestLazyModuleResolutionForTargetLoadCLIAndPlanLoads(t *testing.T) {
	t.Run("LoadCLI_pure_lazy_vs_mixed_forces_eager", func(t *testing.T) {
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		dir := tspath.NormalizePath(rawDir)
		writeProgramTestFiles(t, dir, map[string]string{
			"package.json":                       `{"name":"loader-lazy-pred","version":"1.0.0","type":"module"}`,
			"node_modules/lazy-pkg/package.json": `{"name":"lazy-pkg","version":"1.0.0","main":"./index.js"}`,
			"node_modules/lazy-pkg/index.js":     "export const v = 1;\n",
			"src/a.ts":                           "import { v } from 'lazy-pkg';\nexport const a = v;\n",
			"src/b.ts":                           "import { v } from 'lazy-pkg';\nexport const b = v;\n",
		})
		base := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "src/a.ts")
		bPath := tspath.ResolvePath(dir, "src/b.ts")
		targetA := testLintTarget(base, dir, aPath)
		targetB := testLintTarget(base, dir, bPath)
		plan := target.Plan{Files: []target.File{targetA, targetB}}
		policies := map[target.File]rslintconfig.ProjectPolicy{targetA: {}, targetB: {}}
		wantResolved := base.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(dir, "node_modules/lazy-pkg/index.js"))).AsString()

		// 1. Pure lazy predicate -> zero node_modules/lazy-pkg probes during LoadCLI.
		lazyFS := &loaderProbeCountingFS{FS: base}
		lazySession := NewSession(lazyFS)
		lazySet, err := lazySession.BuildProjects(ProjectBuildRequest{
			Scope:                         ActiveOwners,
			Targets:                       plan,
			Policies:                      policies,
			OneShot:                       true,
			LazyModuleResolutionForTarget: func(target.File) bool { return true },
			SingleThreaded:                true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(pure lazy): %v", err)
		}
		lazyFS.reset()
		lazyRes, err := lazySession.LoadCLI(lazySet, plan, dir, true)
		if err != nil || len(lazyRes.Programs) != 1 {
			t.Fatalf("LoadCLI(pure lazy): programs=%d err=%v", len(lazyRes.Programs), err)
		}
		for _, probed := range lazyFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				t.Fatalf("pure lazy LoadCLI eagerly probed %q", probed)
			}
		}
		sf := lazyRes.Programs[0].GetSourceFile(aPath)
		resolved := lazyRes.Programs[0].GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != wantResolved {
			t.Fatalf("lazy query resolution = %+v, want %q", resolved, wantResolved)
		}

		// 2. Mixed batch (one target requires eager resolution) -> entire batch resolves eagerly during LoadCLI.
		mixedFS := &loaderProbeCountingFS{FS: base}
		mixedSession := NewSession(mixedFS)
		mixedSet, err := mixedSession.BuildProjects(ProjectBuildRequest{
			Scope:                         ActiveOwners,
			Targets:                       plan,
			Policies:                      policies,
			OneShot:                       true,
			LazyModuleResolutionForTarget: func(f target.File) bool { return f.Path != aPath },
			SingleThreaded:                true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(mixed): %v", err)
		}
		mixedFS.reset()
		mixedRes, err := mixedSession.LoadCLI(mixedSet, plan, dir, true)
		if err != nil || len(mixedRes.Programs) != 1 {
			t.Fatalf("LoadCLI(mixed): programs=%d err=%v", len(mixedRes.Programs), err)
		}
		sawLazyPkgProbe := false
		for _, probed := range mixedFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				sawLazyPkgProbe = true
				break
			}
		}
		if !sawLazyPkgProbe {
			t.Fatal("mixed batch expected eager node_modules/lazy-pkg probe during LoadCLI")
		}
	})

	t.Run("LoadCLI_canonical_mapping_overwrite_forces_eager", func(t *testing.T) {
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		dir := tspath.NormalizePath(rawDir)
		writeProgramTestFiles(t, dir, map[string]string{
			"package.json":                       `{"name":"loader-canon-eager","version":"1.0.0","type":"module"}`,
			"node_modules/lazy-pkg/package.json": `{"name":"lazy-pkg","version":"1.0.0","main":"./index.js"}`,
			"node_modules/lazy-pkg/index.js":     "export const v = 1;\n",
			"tsconfig.json":                      `{"compilerOptions":{"noLib":true},"files":["real.ts"]}`,
			"real.ts":                            "import { v } from 'lazy-pkg';\nexport const x = v;\n",
		})
		if err := os.Symlink(filepath.Join(filepath.FromSlash(dir), "real.ts"), filepath.Join(filepath.FromSlash(dir), "link.ts")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		base := bundled.WrapFS(osvfs.FS())
		realPath := tspath.ResolvePath(dir, "real.ts")
		linkPath := tspath.ResolvePath(dir, "link.ts")
		realTarget := testLintTarget(base, dir, realPath)
		linkTarget := testLintTarget(base, dir, linkPath)
		decl := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"tsconfig.json"}}
		plan := target.Plan{Files: []target.File{realTarget, linkTarget}}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			realTarget: {ProjectDisabled: true},
			linkTarget: {ExplicitProject: decl},
		}
		probeFS := &loaderProbeCountingFS{FS: base}
		session := NewSession(probeFS)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:                         Targeted,
			Targets:                       plan,
			Policies:                      policies,
			OneShot:                       true,
			LazyModuleResolutionForTarget: func(f target.File) bool { return f.Path == realPath },
			SingleThreaded:                true,
		})
		if err != nil {
			t.Fatalf("BuildProjects: %v", err)
		}
		probeFS.reset()
		res, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(res.Programs) != 2 {
			t.Fatalf("LoadCLI: programs=%d err=%v", len(res.Programs), err)
		}
		sawLazyPkgProbe := false
		for _, probed := range probeFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				sawLazyPkgProbe = true
				break
			}
		}
		if !sawLazyPkgProbe {
			t.Fatal("expected unbound program to resolve eagerly when canonical mapping target forbids lazy resolution")
		}
	})

	t.Run("streamed_PlanLoads_per_batch_eager_and_lazy", func(t *testing.T) {
		const totalFiles = unboundRootBatchSize + 4
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		dir := tspath.NormalizePath(rawDir)
		files := map[string]string{
			"package.json":                        `{"name":"stream-per-batch-lazy","version":"1.0.0","type":"module"}`,
			"node_modules/eager-pkg/package.json": `{"name":"eager-pkg","version":"1.0.0","main":"./index.js"}`,
			"node_modules/eager-pkg/index.js":     "export const e = 1;\n",
			"node_modules/lazy-only/package.json": `{"name":"lazy-only","version":"1.0.0","main":"./index.js"}`,
			"node_modules/lazy-only/index.js":     "export const l = 1;\n",
		}
		paths := make([]string, totalFiles)
		for i := range totalFiles {
			rel := fmt.Sprintf("src/f_%03d.ts", i)
			if i == 0 {
				files[rel] = "import { e } from 'eager-pkg';\nexport const v0 = e;\n"
			} else {
				files[rel] = fmt.Sprintf("import { l } from 'lazy-only';\nexport const v%d = l;\n", i)
			}
			paths[i] = tspath.ResolvePath(dir, rel)
		}
		writeProgramTestFiles(t, dir, files)
		base := bundled.WrapFS(osvfs.FS())
		targets := make([]target.File, totalFiles)
		policies := make(map[target.File]rslintconfig.ProjectPolicy, totalFiles)
		for i, p := range paths {
			targets[i] = testLintTarget(base, dir, p)
			policies[targets[i]] = rslintconfig.ProjectPolicy{}
		}
		probeFS := &loaderProbeCountingFS{FS: base}
		loads, err := NewSession(probeFS).PlanLoads(ProjectBuildRequest{
			Scope:                         ActiveOwners,
			Targets:                       target.Plan{Files: targets},
			Policies:                      policies,
			OneShot:                       true,
			SingleThreaded:                true,
			LazyModuleResolutionForTarget: func(f target.File) bool { return f.Path != paths[0] },
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}

		// Batch 1 contains only paths[len(batch0):] (all permit lazy resolution)
		// -> zero node_modules/lazy-only probes during Load().
		probeFS.reset()
		if _, err := loads[1].Load(); err != nil {
			t.Fatalf("batch 1 Load: %v", err)
		}
		for _, probed := range probeFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-only") {
				t.Fatalf("lazy batch 1 eagerly probed %q", probed)
			}
		}

		// Batch 0 contains paths[0] (forbids lazy resolution) -> eagerly probes eager-pkg during Load().
		probeFS.reset()
		if _, err := loads[0].Load(); err != nil {
			t.Fatalf("batch 0 Load: %v", err)
		}
		sawEagerProbe := false
		for _, probed := range probeFS.snapshot() {
			if strings.Contains(probed, "node_modules/eager-pkg") {
				sawEagerProbe = true
				break
			}
		}
		if !sawEagerProbe {
			t.Fatal("eager batch 0 did not eagerly probe node_modules/eager-pkg during Load()")
		}
	})

	t.Run("streamed_PlanLoads_cross_file_policy_preserves_load_time_cycle", func(t *testing.T) {
		const fillerCount = unboundRootBatchSize - 1 // 191 fillers + a.js + pkg/src/z.js = 193 -> 2 batches (97 + 96)
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		dir := tspath.NormalizePath(rawDir)
		files := map[string]string{
			"package.json":         `{"name":"cross-batch-cycle-loader","version":"1.0.0","type":"module"}`,
			"a.js":                 "import './pkg';\n",
			"pkg/package.json":     `{"main":"./src/z.js"}`,
			"pkg/src/package.json": `{"type":"module"}`,
			"pkg/src/z.js":         "import '../../a.js';\n",
			"pkg/src/leaf.js":      "export const leaf = 1;\n",
		}
		paths := make([]string, 0, fillerCount+2)
		aPath := tspath.ResolvePath(dir, "a.js")
		zPath := tspath.ResolvePath(dir, "pkg/src/z.js")
		paths = append(paths, aPath)
		for i := range fillerCount {
			rel := fmt.Sprintf("f_%03d.js", i)
			files[rel] = fmt.Sprintf("export const v%d = %d;\n", i, i)
			paths = append(paths, tspath.ResolvePath(dir, rel))
		}
		paths = append(paths, zPath)
		writeProgramTestFiles(t, dir, files)

		base := bundled.WrapFS(osvfs.FS())
		targets := make([]target.File, len(paths))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(paths))
		for i, p := range paths {
			tf := testLintTarget(base, dir, p)
			targets[i] = tf
			policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: p == zPath}
		}

		// Batch 0 contains a.js and has zero module-resolving targets, while
		// batch 1 contains pkg/src/z.js with RequiresCrossFileAST: true. Because
		// hasCrossFilePolicy is true, batch 0 must stay eager so a.js's ./pkg
		// resolution is frozen into the shared RootUniverse at load time.
		loads, err := NewSession(base).PlanLoads(ProjectBuildRequest{
			Scope:                         ActiveOwners,
			Targets:                       target.Plan{Files: targets},
			Policies:                      policies,
			OneShot:                       true,
			SingleThreaded:                true,
			LazyModuleResolutionForTarget: func(f target.File) bool { return f.Path != zPath },
		}, dir, false)
		if err != nil || len(loads) != 2 || loads[0].TargetCount != 97 || loads[1].TargetCount != 96 {
			t.Fatalf("PlanLoads expected 2 balanced batches (97 + 96), got loads=%d err=%v", len(loads), err)
		}

		res0, err := loads[0].Load()
		if err != nil || len(res0.Programs) != 1 {
			t.Fatalf("batch 0 Load: programs=%d err=%v", len(res0.Programs), err)
		}
		res1, err := loads[1].Load()
		if err != nil || len(res1.Programs) != 1 {
			t.Fatalf("batch 1 Load: programs=%d err=%v", len(res1.Programs), err)
		}

		// Redirect pkg/package.json after both batches have finished loading;
		// batch 1's cross-file import/no-cycle must still see the load-time cycle.
		if err := os.WriteFile(filepath.Join(rawDir, "pkg", "package.json"), []byte(`{"main":"./src/leaf.js"}`), 0o644); err != nil {
			t.Fatalf("redirect pkg/package.json: %v", err)
		}

		noCycleRules := []rule.ConfiguredRule{{
			Name:                     no_cycle.NoCycleRule.Name,
			Severity:                 rule.SeverityError,
			RequiresCrossFileAST:     no_cycle.NoCycleRule.RequiresCrossFileAST,
			RequiresModuleResolution: no_cycle.NoCycleRule.RequiresModuleResolution,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if ctx.SourceFile == nil || ctx.SourceFile.FileName().AsString() != zPath {
					return nil
				}
				return no_cycle.NoCycleRule.Run(ctx, nil)
			},
		}}
		diags := canonicalizeDiagnostics(lintProgramsWithRules(t, res1.Programs, res1.TargetsByProgram, noCycleRules, true))
		if len(diags) != 1 || diags[0].RuleName != no_cycle.NoCycleRule.Name || diags[0].FilePath != zPath {
			t.Fatalf("expected 1 load-time import/no-cycle diagnostic on %q after post-load manifest redirect, got %+v", zPath, diags)
		}
	})
}

func TestSkipSourceBindingLoadCLIAndPlanLoads(t *testing.T) {
	t.Run("single_batch_LoadCLI_pure_mixed_default_and_reuse", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"src/a.ts": "export const a = 1;\n",
			"src/b.ts": "export const b = 2;\n",
		})
		base := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "src/a.ts")
		bPath := tspath.ResolvePath(dir, "src/b.ts")
		targetA := testLintTarget(base, dir, aPath)
		targetB := testLintTarget(base, dir, bPath)
		plan := target.Plan{Files: []target.File{targetA, targetB}}
		policies := map[target.File]rslintconfig.ProjectPolicy{targetA: {}, targetB: {}}

		// Pure skip -> unbound.
		session := NewSession(base)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:             ActiveOwners,
			Targets:           plan,
			Policies:          policies,
			OneShot:           true,
			SkipSourceBinding: func(target.File) bool { return true },
			SingleThreaded:    true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(pure skip): %v", err)
		}
		res, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(res.Programs) != 1 {
			t.Fatalf("LoadCLI(pure skip): programs=%d err=%v", len(res.Programs), err)
		}
		for _, sf := range res.Programs[0].SourceFiles() {
			if sf.IsBound() {
				t.Fatalf("pure skip expected unbound %s", sf.FileName())
			}
		}

		// Mixed batch (a requires binding, b skips) -> entire batch bound.
		mixedSet, err := session.BuildProjects(ProjectBuildRequest{
			Scope:             ActiveOwners,
			Targets:           plan,
			Policies:          policies,
			OneShot:           true,
			SkipSourceBinding: func(f target.File) bool { return f.Path != aPath },
			SingleThreaded:    true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(mixed): %v", err)
		}
		mixedRes, err := session.LoadCLI(mixedSet, plan, dir, true)
		if err != nil || len(mixedRes.Programs) != 1 {
			t.Fatalf("LoadCLI(mixed): programs=%d err=%v", len(mixedRes.Programs), err)
		}
		for _, sf := range mixedRes.Programs[0].SourceFiles() {
			if !sf.IsBound() {
				t.Fatalf("mixed batch expected bound %s", sf.FileName())
			}
		}

		// Default (nil predicate) -> bound.
		defSet, err := session.BuildProjects(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(default): %v", err)
		}
		defRes, err := session.LoadCLI(defSet, plan, dir, true)
		if err != nil || len(defRes.Programs) != 1 {
			t.Fatalf("LoadCLI(default): programs=%d err=%v", len(defRes.Programs), err)
		}
		for _, sf := range defRes.Programs[0].SourceFiles() {
			if !sf.IsBound() {
				t.Fatalf("default LoadCLI expected bound %s", sf.FileName())
			}
		}

		// EnableASTReuse + SkipSourceBinding followed by a bound build on the
		// same Session must never serve an unbound AST.
		reuseSession := NewSession(base)
		reuseSession.EnableASTReuse()
		skipReuseSet, err := reuseSession.BuildProjects(ProjectBuildRequest{
			Scope:             ActiveOwners,
			Targets:           plan,
			Policies:          policies,
			SkipSourceBinding: func(target.File) bool { return true },
			SingleThreaded:    true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(reuse skip): %v", err)
		}
		if _, err := reuseSession.LoadCLI(skipReuseSet, plan, dir, true); err != nil {
			t.Fatalf("LoadCLI(reuse skip): %v", err)
		}
		boundReuseSet, err := reuseSession.BuildProjects(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        plan,
			Policies:       policies,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("BuildProjects(reuse bound): %v", err)
		}
		boundReuseRes, err := reuseSession.LoadCLI(boundReuseSet, plan, dir, true)
		if err != nil || len(boundReuseRes.Programs) != 1 {
			t.Fatalf("LoadCLI(reuse bound): programs=%d err=%v", len(boundReuseRes.Programs), err)
		}
		for _, sf := range boundReuseRes.Programs[0].SourceFiles() {
			if !sf.IsBound() {
				t.Fatalf("reuse bound build received unbound %s", sf.FileName())
			}
		}
	})

	t.Run("LoadCLI_canonical_mapping_overwrite_forces_binding", func(t *testing.T) {
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		dir := tspath.NormalizePath(rawDir)
		writeProgramTestFiles(t, dir, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["real.ts"]}`,
			"real.ts":       "export const x = 1;\n",
		})
		if err := os.Symlink(filepath.Join(filepath.FromSlash(dir), "real.ts"), filepath.Join(filepath.FromSlash(dir), "link.ts")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		base := bundled.WrapFS(osvfs.FS())
		realPath := tspath.ResolvePath(dir, "real.ts")
		linkPath := tspath.ResolvePath(dir, "link.ts")
		realTarget := testLintTarget(base, dir, realPath)
		linkTarget := testLintTarget(base, dir, linkPath)
		decl := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"tsconfig.json"}}
		// realTarget is unbound and skips binding, while linkTarget binds to
		// tsconfig.json's real.ts SourceFile via canonical lookup and overwrites
		// real.ts's exact entry in LintTargetBySourcePath with a target that
		// requires binding.
		plan := target.Plan{Files: []target.File{realTarget, linkTarget}}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			realTarget: {ProjectDisabled: true},
			linkTarget: {ExplicitProject: decl},
		}
		session := NewSession(base)
		set, err := session.BuildProjects(ProjectBuildRequest{
			Scope:             Targeted,
			Targets:           plan,
			Policies:          policies,
			OneShot:           true,
			SkipSourceBinding: func(f target.File) bool { return f.Path == realPath },
			SingleThreaded:    true,
		})
		if err != nil {
			t.Fatalf("BuildProjects: %v", err)
		}
		res, err := session.LoadCLI(set, plan, dir, true)
		if err != nil || len(res.Programs) != 2 {
			t.Fatalf("LoadCLI: programs=%d err=%v", len(res.Programs), err)
		}
		unboundProg := res.Programs[1]
		sf := unboundProg.GetSourceFile(realPath)
		if sf == nil || !sf.IsBound() {
			t.Fatalf("expected unbound program for %q to stay bound when canonical mapping target requires binding (sf=%v)", realPath, sf)
		}
	})

	t.Run("streamed_PlanLoads_pure_mixed_and_cross_file", func(t *testing.T) {
		const totalFiles = unboundRootBatchSize + 4
		dir := tspath.NormalizePath(t.TempDir())
		files := make(map[string]string, totalFiles)
		paths := make([]string, totalFiles)
		for i := range totalFiles {
			rel := fmt.Sprintf("src/f_%03d.ts", i)
			files[rel] = fmt.Sprintf("export const v%d = %d;\n", i, i)
			paths[i] = tspath.ResolvePath(dir, rel)
		}
		writeProgramTestFiles(t, dir, files)
		base := bundled.WrapFS(osvfs.FS())
		targets := make([]target.File, totalFiles)
		for i, p := range paths {
			targets[i] = testLintTarget(base, dir, p)
		}
		plan := target.Plan{Files: targets}

		// 1. Pure skip: every streamed batch has IsBound()==false.
		purePolicies := make(map[target.File]rslintconfig.ProjectPolicy, totalFiles)
		for _, tf := range targets {
			purePolicies[tf] = rslintconfig.ProjectPolicy{}
		}
		loads, err := NewSession(base).PlanLoads(ProjectBuildRequest{
			Scope:                ActiveOwners,
			Targets:              plan,
			Policies:             purePolicies,
			OneShot:              true,
			LazyModuleResolution: true,
			SkipSourceBinding:    func(target.File) bool { return true },
		}, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads(pure): loads=%d err=%v", len(loads), err)
		}
		for i, load := range loads {
			res, loadErr := load.Load()
			if loadErr != nil || len(res.Programs) != 1 {
				t.Fatalf("pure batch %d Load: %v", i, loadErr)
			}
			for _, sf := range res.Programs[0].SourceFiles() {
				if sf.IsBound() {
					t.Fatalf("pure batch %d expected unbound %s", i, sf.FileName())
				}
			}
		}

		// 2. Mixed batches: first file requires binding -> batch 0 bound, batch 1 unbound.
		mixedLoads, err := NewSession(base).PlanLoads(ProjectBuildRequest{
			Scope:                ActiveOwners,
			Targets:              plan,
			Policies:             purePolicies,
			OneShot:              true,
			LazyModuleResolution: true,
			SkipSourceBinding:    func(f target.File) bool { return f.Path != paths[0] },
		}, dir, false)
		if err != nil || len(mixedLoads) != 2 {
			t.Fatalf("PlanLoads(mixed): loads=%d err=%v", len(mixedLoads), err)
		}
		res0, err := mixedLoads[0].Load()
		if err != nil || len(res0.Programs) != 1 {
			t.Fatalf("mixed batch 0 Load: %v", err)
		}
		for _, sf := range res0.Programs[0].SourceFiles() {
			if !sf.IsBound() {
				t.Fatalf("mixed batch 0 expected bound %s", sf.FileName())
			}
		}
		res1, err := mixedLoads[1].Load()
		if err != nil || len(res1.Programs) != 1 {
			t.Fatalf("mixed batch 1 Load: %v", err)
		}
		for _, sf := range res1.Programs[0].SourceFiles() {
			if sf.IsBound() {
				t.Fatalf("mixed batch 1 expected unbound %s", sf.FileName())
			}
		}

		// 3. Cross-file RootUniverse policy forces binding even if SkipSourceBinding returns true.
		crossPolicies := make(map[target.File]rslintconfig.ProjectPolicy, totalFiles)
		for i, tf := range targets {
			crossPolicies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: i == 0}
		}
		crossLoads, err := NewSession(base).PlanLoads(ProjectBuildRequest{
			Scope:                ActiveOwners,
			Targets:              plan,
			Policies:             crossPolicies,
			OneShot:              true,
			LazyModuleResolution: true,
			SkipSourceBinding:    func(target.File) bool { return true },
		}, dir, false)
		if err != nil || len(crossLoads) != 2 {
			t.Fatalf("PlanLoads(cross-file): loads=%d err=%v", len(crossLoads), err)
		}
		for i, load := range crossLoads {
			res, loadErr := load.Load()
			if loadErr != nil || len(res.Programs) != 1 {
				t.Fatalf("cross-file batch %d Load: %v", i, loadErr)
			}
			for _, sf := range res.Programs[0].SourceFiles() {
				if !sf.IsBound() {
					t.Fatalf("cross-file RootUniverse batch %d expected bound %s", i, sf.FileName())
				}
			}
		}
	})
}

func TestPlanLoadsRootUniversePreservesOverlayIncompleteDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0111 readability check requires non-root Unix")
	}
	rawRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
		rawRoot = resolved
	}
	normRoot := tspath.NormalizePath(rawRoot)
	restrictedDir := filepath.Join(rawRoot, "restricted")
	if err := os.MkdirAll(restrictedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restrictedDir, "hidden.ts"), []byte("export const hidden = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(restrictedDir, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(restrictedDir, 0o755) })

	// Create > unboundRootBatchSize (192) virtual roots inside the unreadable
	// 0111 directory so PlanLoads constructs a shared RootUniverse across
	// streamed batches via load_plan.go.
	const totalFiles = 200
	virtualFiles := make(map[string]string, totalFiles)
	targets := make([]target.File, totalFiles)
	policies := make(map[target.File]rslintconfig.ProjectPolicy, totalFiles)
	for i := range totalFiles {
		p := tspath.ResolvePath(normRoot, fmt.Sprintf("restricted/v_%03d.ts", i))
		virtualFiles[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		tf := target.File{
			PathIdentity:    rslintconfig.PathIdentity{Path: p, CanonicalPath: p},
			ConfigDirectory: normRoot,
		}
		targets[i] = tf
		policies[tf] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: i == 0}
	}

	overlay := hostfs.NewTypedOverlayVFS(bundled.WrapFS(osvfs.FS()), virtualFiles).Snapshot()
	loads, err := NewOverlaySession(overlay).PlanLoads(ProjectBuildRequest{
		Scope:          ActiveOwners,
		Targets:        target.Plan{Files: targets},
		Policies:       policies,
		SingleThreaded: true,
		OneShot:        true,
	}, normRoot, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
	}
	res, err := loads[0].Load()
	if err != nil || len(res.Programs) != 1 {
		t.Fatalf("loads[0].Load: programs=%d err=%v", len(res.Programs), err)
	}
	snapFS := res.Programs[0].FS()
	hiddenPath := tspath.ResolvePath(normRoot, "restricted/hidden.ts")
	if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(hiddenPath)) {
		t.Fatal("streamed RootUniverse batch treated incomplete overlay listing over 0111 dir as authoritative and hid hidden.ts")
	}
}
