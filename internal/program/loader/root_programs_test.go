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
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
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
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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

		programAST, programErr := api.EncodeAST(programFile, target.Path)
		directAST, directErr := api.EncodeAST(directFile, target.Path)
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
	program, err := context.createCompatibilityProgram(
		singleThreaded,
		currentDirectory,
		lintprogram.SourceOnlyCompilerOptions(),
		rootFileNames,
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

	fsys := hostfs.NewCachedDiskFS()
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
	if err != nil || len(loads) != 2 || loads[0].TargetCount != unboundRootBatchSize || loads[1].TargetCount != totalFiles-unboundRootBatchSize {
		t.Fatalf("PlanLoads expected 2 streamed batches (192 + %d), got loads=%d err=%v", totalFiles-unboundRootBatchSize, len(loads), err)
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
	if err != nil || len(loads) != 2 || loads[0].TargetCount != unboundRootBatchSize || loads[1].TargetCount != 3 {
		t.Fatalf("PlanLoads expected 2 streamed batches (192 + 3), got loads=%d err=%v", len(loads), err)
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
	if err != nil || len(loads) != 2 || loads[0].TargetCount != unboundRootBatchSize || loads[1].TargetCount != 2 {
		t.Fatalf("PlanLoads expected 2 streamed batches (192 + 2), got loads=%d err=%v", len(loads), err)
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
				nfdFileName:           "export const present = 1;\n",
				nfcDirName + "/index.js": "export const other = 2;\n",
				"y.js":                "import { present } from './" + nfcDirName + "';\nexport const y = present;\n",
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

				fsys := hostfs.NewCachedDiskFS()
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

	fsys := hostfs.NewCachedDiskFS()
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
	if err != nil || len(loads) != 2 || loads[0].TargetCount != unboundRootBatchSize || loads[1].TargetCount != 1 {
		t.Fatalf("PlanLoads expected 2 streamed batches (192 + 1), got loads=%d err=%v", len(loads), err)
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
