package loader

import (
	"fmt"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	importNamedRule "github.com/web-infra-dev/rslint/internal/plugins/import/rules/named"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	noDebuggerRule "github.com/web-infra-dev/rslint/internal/rules/no_debugger"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func testRuleCatalog() *ruleruntime.Catalog {
	return ruleruntime.NewCatalog(
		rule.Rule{Name: "no-console", Schema: rule.EmptyArraySchema},
		noDebuggerRule.NoDebuggerRule,
		importNamedRule.NamedRule,
	)
}

type bindingIndexTestFS struct {
	vfs.FS
	mu            sync.Mutex
	files         map[string]string
	entries       map[string]vfs.Entries
	realPaths     map[string]string
	calls         map[string]int
	caseSensitive bool
}

func (fsys *bindingIndexTestFS) CaseSensitivity() tspath.CaseSensitivity {
	if fsys.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func (fsys *bindingIndexTestFS) FileExists(filePath tspath.RootedFilePath) bool {
	_, ok := fsys.files[tspath.NormalizePath(filePath.AsString())]
	return ok
}

func (fsys *bindingIndexTestFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	content, ok := fsys.files[tspath.NormalizePath(filePath.AsString())]
	return content, ok
}

func (fsys *bindingIndexTestFS) GetAccessibleEntries(directoryPath tspath.RootedDirectoryPath) vfs.Entries {
	if entries, ok := fsys.entries[tspath.NormalizePath(directoryPath.AsString())]; ok {
		return entries
	}
	return fsys.FS.GetAccessibleEntries(directoryPath)
}

func (fsys *bindingIndexTestFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	fsys.mu.Lock()
	fsys.calls[normalized]++
	fsys.mu.Unlock()
	if realPath := fsys.realPaths[normalized]; realPath != "" {
		return tspath.RootedPathFromAbsolute(realPath)
	}
	return tspath.RootedPath(normalized)
}

func (fsys *bindingIndexTestFS) resetCalls() {
	fsys.mu.Lock()
	clear(fsys.calls)
	fsys.mu.Unlock()
}

func (fsys *bindingIndexTestFS) callCount(filePath string) int {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	return fsys.calls[tspath.NormalizePath(filePath)]
}

func newBindingIndexTestFS(files []string, realPaths map[string]string) *bindingIndexTestFS {
	contents := make(map[string]string, len(files))
	for _, filePath := range files {
		contents[tspath.NormalizePath(filePath)] = "export {};\n"
	}
	return &bindingIndexTestFS{
		FS:            osvfs.FS(),
		files:         contents,
		entries:       make(map[string]vfs.Entries),
		realPaths:     realPaths,
		calls:         make(map[string]int),
		caseSensitive: true,
	}
}

func createBindingIndexTestProgram(t *testing.T, fsys vfs.FS, rootFiles ...string) *compiler.Program {
	t.Helper()
	currentDirectory := "/"
	if len(rootFiles) > 0 {
		currentDirectory = tspath.GetDirectoryPath(rootFiles[0])
	}
	program, err := hostfs.CreateProgramFromOptionsLenient(
		true,
		&core.CompilerOptions{
			NoLib:     core.TSTrue,
			NoResolve: core.TSTrue,
		},
		rootFiles,
		hostfs.CreateCompilerHost(currentDirectory, fsys),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	return program
}

func TestExactProgramSourceFileKeepsLexicalBoundary(t *testing.T) {
	for _, test := range []struct {
		name, source, candidate string
		want, caseFolded        bool
	}{
		{name: "exact", source: "/repo/Source.ts", candidate: "/repo/Source.ts", want: true},
		{name: "normalized", source: "/repo/Source.ts", candidate: `/repo/src/../Source.ts`, want: true},
		{name: "different file casing", source: "/repo/Source.ts", candidate: "/repo/source.ts", caseFolded: true},
		{name: "different directory casing", source: "/Repo/Source.ts", candidate: "/repo/Source.ts", caseFolded: true},
		{name: "physical alias needs later binding", source: "/repo/Source.ts", candidate: "/alias/Source.ts"},
		{name: "Windows drive", source: "C:/Repo/Source.ts", candidate: `c:\Repo\Source.ts`, want: true},
		{name: "Windows file casing", source: "C:/Repo/Source.ts", candidate: "c:/Repo/source.ts", caseFolded: true},
		{name: "different Windows drive", source: "C:/Repo/Source.ts", candidate: "D:/Repo/Source.ts"},
		{name: "empty candidate", source: "/repo/Source.ts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fsys := newBindingIndexTestFS([]string{test.source, test.candidate}, map[string]string{
				test.candidate: test.source,
			})
			fsys.caseSensitive = false
			program := createBindingIndexTestProgram(t, fsys, test.source)
			if test.caseFolded && program.GetSourceFile(tspath.RootedFilePathFromAbsolute(test.candidate)) == nil {
				t.Fatal("fixture did not exercise a case-folded compiler hit")
			}
			fsys.resetCalls()
			source := exactProgramSourceFile(program, test.candidate)
			if (source != nil) != test.want {
				t.Fatalf("exact lookup = %v, want source=%v", source, test.want)
			}
			if len(fsys.calls) != 0 {
				t.Fatalf("exact lookup resolved physical identities: %v", fsys.calls)
			}
		})
	}
	if source := exactProgramSourceFile(nil, "/repo/Source.ts"); source != nil {
		t.Fatal("nil Program returned a source")
	}
}

func TestLoadProgramsPreservesExactAndProjectOrder(t *testing.T) {
	const (
		configDir  = "/repo"
		targetPath = "/repo/target.ts"
		aliasPath  = "/aliases/target.ts"
	)
	fsys := newBindingIndexTestFS(
		[]string{targetPath, aliasPath},
		map[string]string{aliasPath: targetPath},
	)

	t.Run("earlier alias beats later exact", func(t *testing.T) {
		aliasProgram := createBindingIndexTestProgram(t, fsys, aliasPath)
		exactProgram := createBindingIndexTestProgram(t, fsys, targetPath)
		set := ProjectSet{
			compilerPrograms: []*compiler.Program{aliasProgram, exactProgram},
			configOrders: []configOrders{
				{configDir: 0},
				{configDir: 1},
			},
		}
		plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath,
			CanonicalPath: targetPath}, ConfigDirectory: configDir,
		}}}

		binding, err := loadAPIForTest(set, plan, configDir, newBuildContext(fsys), true)
		if err != nil {
			t.Fatalf("loadAPIForTest: %v", err)
		}
		if len(binding.TargetsByProgram[0]) != 1 || binding.TargetsByProgram[0][0] != aliasPath {
			t.Fatalf("earlier alias Program must win, got %v", binding.TargetsByProgram)
		}
		if len(binding.TargetsByProgram[1]) != 0 {
			t.Fatalf("later exact Program must remain unused, got %v", binding.TargetsByProgram)
		}
	})

	t.Run("exact beats alias within one Program", func(t *testing.T) {
		program := createBindingIndexTestProgram(t, fsys, aliasPath, targetPath)
		set := ProjectSet{
			compilerPrograms: []*compiler.Program{program},
			configOrders:     []configOrders{{configDir: 0}},
		}
		plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath,
			CanonicalPath: targetPath}, ConfigDirectory: configDir,
		}}}
		fsys.resetCalls()

		binding, err := loadAPIForTest(set, plan, configDir, newBuildContext(fsys), true)
		if err != nil {
			t.Fatalf("loadAPIForTest: %v", err)
		}
		if got := binding.TargetsByProgram[0]; len(got) != 1 || got[0] != targetPath {
			t.Fatalf("exact source must beat its alias, got %v", got)
		}
		if calls := fsys.callCount(aliasPath); calls != 0 {
			t.Fatalf("exact hit unexpectedly built the alias index: alias realpath calls=%d", calls)
		}
	})
}

func TestProgramFileIndex_IsTargetAwareAndLazyPerGoverningGroup(t *testing.T) {
	const (
		targetPath     = "/physical/target.ts"
		targetAlias    = "/caller/target.ts"
		sourceAlias    = "/sources/target.ts"
		otherSource    = "/sources/dependency.ts"
		otherCanonical = "/physical/dependency.ts"
	)
	fsys := newBindingIndexTestFS(
		[]string{targetPath, sourceAlias, otherSource},
		map[string]string{
			sourceAlias: sourceAlias,
			otherSource: otherCanonical,
		},
	)
	targetProgram := createBindingIndexTestProgram(t, fsys, targetPath, otherSource)
	aliasProgram := createBindingIndexTestProgram(t, fsys, sourceAlias)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{targetProgram, aliasProgram},
		[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetAlias,
			CanonicalPath: targetPath},
		}},
		fsys,
		true,
	)
	sourceFile := index.sourceFile([]int{0}, 0, targetPath)
	if sourceFile == nil || sourceFile.FileName() != targetPath {
		t.Fatalf("target-backed source lookup returned %v", sourceFile)
	}
	if calls := fsys.callCount(targetPath); calls != 0 {
		t.Fatalf("known target identity unexpectedly called Realpath %d time(s)", calls)
	}
	if !index.builtByProgram[0] || index.builtByProgram[1] {
		t.Fatalf("only the requested Program may be built: %v", index.builtByProgram)
	}
	if sources := index.sourcesByProgram[0]; len(sources) != 1 {
		t.Fatalf("per-Program index retained non-target identities: %v", sources)
	}
}

func TestProgramFileIndex_BuildsGoverningGroupInOneBatch(t *testing.T) {
	const (
		firstAlias   = "/sources/first.ts"
		firstTarget  = "/physical/first.ts"
		secondAlias  = "/sources/second.ts"
		secondTarget = "/physical/second.ts"
	)
	fsys := newBindingIndexTestFS(
		[]string{firstAlias, secondAlias},
		map[string]string{
			firstAlias:  firstTarget,
			secondAlias: secondTarget,
		},
	)
	first := createBindingIndexTestProgram(t, fsys, firstAlias)
	second := createBindingIndexTestProgram(t, fsys, secondAlias)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{first, second},
		[]target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: firstTarget, CanonicalPath: firstTarget}},
			{PathIdentity: rslintconfig.PathIdentity{Path: secondTarget, CanonicalPath: secondTarget}},
		},
		fsys,
		false,
	)
	if sourceFile := index.sourceFile([]int{0, 1}, 0, firstTarget); sourceFile == nil ||
		sourceFile.FileName() != firstAlias {
		t.Fatalf("first Program lookup returned %v", sourceFile)
	}
	if !index.builtByProgram[0] || !index.builtByProgram[1] {
		t.Fatalf("governing Program group was not built together: %v", index.builtByProgram)
	}
	if sourceFile := index.sourceFile([]int{0, 1}, 1, secondTarget); sourceFile == nil ||
		sourceFile.FileName() != secondAlias {
		t.Fatalf("second Program lookup returned %v", sourceFile)
	}
	if calls := fsys.callCount(firstAlias); calls != 1 {
		t.Fatalf("first source resolved %d times, want 1", calls)
	}
	if calls := fsys.callCount(secondAlias); calls != 1 {
		t.Fatalf("second source resolved %d times, want 1", calls)
	}
}

func TestProgramFileIndex_CanonicalizesRegularFilesByDirectory(t *testing.T) {
	const (
		sourceDirectory = "/aliases"
		firstSource     = "/aliases/first.ts"
		firstTarget     = "/physical/first.ts"
		secondSource    = "/aliases/second.ts"
		secondTarget    = "/physical/second.ts"
	)
	fsys := newBindingIndexTestFS([]string{firstSource, secondSource}, map[string]string{
		sourceDirectory: "/physical",
		firstSource:     firstTarget,
		secondSource:    secondTarget,
	})
	fsys.entries[sourceDirectory] = vfs.Entries{
		Files:    []string{"first.ts", "second.ts"},
		Symlinks: map[string]struct{}{},
	}
	program := createBindingIndexTestProgram(t, fsys, firstSource, secondSource)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{program},
		[]target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: firstTarget, CanonicalPath: firstTarget}},
			{PathIdentity: rslintconfig.PathIdentity{Path: secondTarget, CanonicalPath: secondTarget}},
		},
		fsys,
		false,
	)
	for targetPath, sourcePath := range map[string]string{
		firstTarget:  firstSource,
		secondTarget: secondSource,
	} {
		sourceFile := index.sourceFile([]int{0}, 0, targetPath)
		if sourceFile == nil || sourceFile.FileName().AsString() != sourcePath {
			t.Fatalf("directory-derived canonical lookup for %q returned %v", targetPath, sourceFile)
		}
	}
	if calls := fsys.callCount(sourceDirectory); calls != 1 {
		t.Fatalf("source directory resolved %d times, want 1", calls)
	}
	for _, sourcePath := range []string{firstSource, secondSource} {
		if calls := fsys.callCount(sourcePath); calls != 0 {
			t.Fatalf("regular source %q unexpectedly resolved per file %d time(s)", sourcePath, calls)
		}
	}
}

func TestProgramFileIndex_FallsBackForUncertainFileIdentity(t *testing.T) {
	const (
		sourceDirectory = "/aliases"
		sourcePath      = "/aliases/target.ts"
		otherSource     = "/aliases/other.ts"
		targetPath      = "/physical/target.ts"
	)
	tests := []struct {
		name       string
		ignoreCase bool
		entries    vfs.Entries
	}{
		{
			name: "file symlink",
			entries: vfs.Entries{
				Files:    []string{"other.ts", "target.ts"},
				Symlinks: map[string]struct{}{"target.ts": {}},
			},
		},
		{
			name: "metadata unavailable",
			entries: vfs.Entries{
				Files: []string{"other.ts", "target.ts"},
			},
		},
		{
			name: "entry unavailable",
			entries: vfs.Entries{
				Files:    []string{"other.ts"},
				Symlinks: map[string]struct{}{},
			},
		},
		{
			name:       "ambiguous case",
			ignoreCase: true,
			entries: vfs.Entries{
				Files:    []string{"other.ts", "Target.ts", "target.ts"},
				Symlinks: map[string]struct{}{},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fsys := newBindingIndexTestFS([]string{sourcePath, otherSource}, map[string]string{
				sourceDirectory: "/physical",
				sourcePath:      targetPath,
				otherSource:     "/physical/other.ts",
			})
			fsys.caseSensitive = !test.ignoreCase
			fsys.entries[sourceDirectory] = test.entries
			program := createBindingIndexTestProgram(t, fsys, sourcePath, otherSource)
			fsys.resetCalls()

			index := newProgramFileIndex(
				[]*compiler.Program{program},
				[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath, CanonicalPath: targetPath}}},
				fsys,
				true,
			)
			sourceFile := index.sourceFile([]int{0}, 0, targetPath)
			if sourceFile == nil || sourceFile.FileName() != sourcePath {
				t.Fatalf("canonical lookup returned %v", sourceFile)
			}
			if calls := fsys.callCount(sourcePath); calls != 1 {
				t.Fatalf("uncertain source identity resolved %d times, want 1", calls)
			}
		})
	}
}

func TestProgramFileIndex_UsesPerFileIdentityForSingletonDirectory(t *testing.T) {
	const (
		sourceDirectory = "/aliases"
		sourcePath      = "/aliases/target.ts"
		targetPath      = "/physical/target.ts"
	)
	fsys := newBindingIndexTestFS([]string{sourcePath}, map[string]string{
		sourceDirectory: "/physical",
		sourcePath:      targetPath,
	})
	fsys.entries[sourceDirectory] = vfs.Entries{
		Files:    []string{"target.ts"},
		Symlinks: map[string]struct{}{},
	}
	program := createBindingIndexTestProgram(t, fsys, sourcePath)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{program},
		[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath, CanonicalPath: targetPath}}},
		fsys,
		false,
	)
	sourceFile := index.sourceFile([]int{0}, 0, targetPath)
	if sourceFile == nil || sourceFile.FileName() != sourcePath {
		t.Fatalf("singleton canonical lookup returned %v", sourceFile)
	}
	if calls := fsys.callCount(sourceDirectory); calls != 0 {
		t.Fatalf("singleton source unexpectedly resolved its directory %d time(s)", calls)
	}
	if calls := fsys.callCount(sourcePath); calls != 1 {
		t.Fatalf("singleton source resolved per file %d time(s), want 1", calls)
	}
}

func TestProgramFileIndex_UsesFilesystemCasingForDirectoryIdentity(t *testing.T) {
	const (
		sourceDirectory = "C:/repo"
		sourcePath      = "C:/repo/target.ts"
		otherSource     = "C:/repo/other.ts"
		targetPath      = "C:/Physical/Target.ts"
		otherTarget     = "C:/Physical/Other.ts"
	)
	fsys := newBindingIndexTestFS([]string{sourcePath, otherSource}, map[string]string{
		sourceDirectory: "C:/Physical",
	})
	fsys.caseSensitive = false
	fsys.entries[sourceDirectory] = vfs.Entries{
		Files:    []string{"Other.ts", "Target.ts"},
		Symlinks: map[string]struct{}{},
	}
	program := createBindingIndexTestProgram(t, fsys, sourcePath, otherSource)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{program},
		[]target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: targetPath, CanonicalPath: targetPath}},
			{PathIdentity: rslintconfig.PathIdentity{Path: otherTarget, CanonicalPath: otherTarget}},
		},
		fsys,
		true,
	)
	sourceFile := index.sourceFile([]int{0}, 0, targetPath)
	if sourceFile == nil || sourceFile.FileName() != sourcePath {
		t.Fatalf("case-corrected canonical lookup returned %v", sourceFile)
	}
	for _, path := range []string{sourcePath, otherSource} {
		if calls := fsys.callCount(path); calls != 0 {
			t.Fatalf("case-corrected regular source %q unexpectedly used per-file Realpath %d time(s)", path, calls)
		}
	}
}

func TestProgramFileIndex_ResolvesSharedUnknownSourceOnce(t *testing.T) {
	const (
		sourceAlias = "/sources/target.ts"
		targetPath  = "/physical/target.ts"
	)
	fsys := newBindingIndexTestFS(
		[]string{sourceAlias},
		map[string]string{sourceAlias: targetPath},
	)
	first := createBindingIndexTestProgram(t, fsys, sourceAlias)
	second := createBindingIndexTestProgram(t, fsys, sourceAlias)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{first, second},
		[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath, CanonicalPath: targetPath}}},
		fsys,
		true,
	)
	for programIndex := range index.programs {
		sourceFile := index.sourceFile([]int{programIndex}, programIndex, targetPath)
		if sourceFile == nil || sourceFile.FileName() != sourceAlias {
			t.Fatalf("Program %d lookup returned %v", programIndex, sourceFile)
		}
	}
	if calls := fsys.callCount(sourceAlias); calls != 1 {
		t.Fatalf("shared source identity resolved %d times, want 1", calls)
	}
}

func TestProgramFileIndex_PreservesLexicalAliasTieBreak(t *testing.T) {
	const targetPath = "/physical/target.ts"
	aliases := []string{"/aliases/z.ts", "/aliases/a.ts"}
	fsys := newBindingIndexTestFS(
		aliases,
		map[string]string{
			aliases[0]: targetPath,
			aliases[1]: targetPath,
		},
	)
	program := createBindingIndexTestProgram(t, fsys, aliases...)
	fsys.resetCalls()

	index := newProgramFileIndex(
		[]*compiler.Program{program},
		[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: targetPath, CanonicalPath: targetPath}}},
		fsys,
		false,
	)
	sourceFile := index.sourceFile([]int{0}, 0, targetPath)
	if sourceFile == nil || sourceFile.FileName().AsString() != aliases[1] {
		t.Fatalf("canonical alias tie-break returned %v, want %q", sourceFile, aliases[1])
	}
}

func TestProgramFileIndex_UsesTspathIdentityAcrossFilesystemRoots(t *testing.T) {
	tests := []struct {
		name        string
		sourcePath  string
		targetPath  string
		networkRoot bool
	}{
		{
			name:       "drive",
			sourcePath: "C:/Repo/Alias.ts",
			targetPath: "C:/Physical/Alias.ts",
		},
		{
			name:        "unc",
			sourcePath:  "//server/share/repo/Alias.ts",
			targetPath:  "//server/share/physical/Alias.ts",
			networkRoot: true,
		},
		{
			name:       "drive to unc reparse target",
			sourcePath: "C:/Repo/Alias.ts",
			targetPath: "//server/share/physical/Alias.ts",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceDirectory := tspath.GetDirectoryPath(test.sourcePath)
			targetDirectory := tspath.GetDirectoryPath(test.targetPath)
			otherSource := tspath.CombinePaths(sourceDirectory, "Other.ts")
			fsys := newBindingIndexTestFS(
				[]string{test.sourcePath, otherSource},
				map[string]string{sourceDirectory: targetDirectory},
			)
			fsys.entries[sourceDirectory] = vfs.Entries{
				Files:    []string{"Alias.ts", "Other.ts"},
				Symlinks: map[string]struct{}{},
			}
			if test.networkRoot {
				// TypeScript-Go v7.1 rejects UNC network paths as Program roots
				// (Network_path_0_is_not_supported), so exercise programFileIndex's
				// tspath directory-identity logic directly for UNC sources.
				index := newProgramFileIndex(nil, nil, fsys, true)
				got := index.canonicalSourcePathIDs([]string{test.sourcePath, otherSource})
				if len(got) != 2 || got[0] != exactPathID(test.targetPath) {
					t.Fatalf("canonicalSourcePathIDs = %q, want first=%q", got, exactPathID(test.targetPath))
				}
			} else {
				program := createBindingIndexTestProgram(t, fsys, test.sourcePath, otherSource)
				fsys.resetCalls()

				index := newProgramFileIndex(
					[]*compiler.Program{program},
					[]target.File{{PathIdentity: rslintconfig.PathIdentity{Path: test.targetPath, CanonicalPath: test.targetPath}}},
					fsys,
					true,
				)
				sourceFile := index.sourceFile([]int{0}, 0, test.targetPath)
				if sourceFile == nil || sourceFile.FileName().AsString() != test.sourcePath {
					t.Fatalf("lookup returned %v, want %q", sourceFile, test.sourcePath)
				}
			}
			if calls := fsys.callCount(sourceDirectory); calls != 1 {
				t.Fatalf("source directory resolved %d times, want 1", calls)
			}
			for _, sourcePath := range []string{test.sourcePath, otherSource} {
				if calls := fsys.callCount(sourcePath); calls != 0 {
					t.Fatalf("regular source %q unexpectedly used per-file Realpath %d time(s)", sourcePath, calls)
				}
			}
		})
	}
}

func TestSourceTargetMappingWindowsDrive(t *testing.T) {
	want := target.File{PathIdentity: rslintconfig.PathIdentity{Path: "c:/Repo/link.ts"}}
	mapping := make(map[string]target.File)
	storeSourceTargetMapping(mapping, make(map[string]struct{}), "C:/Repo/link.ts", "C:/Physical/a.ts", want)
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"link.ts"},
		Rules: rslintconfig.Rules{"no-debugger": "error"},
	}}
	resolver := configLint.NewResolver(configLint.ResolverOptions{
		Config:                              cfg,
		ConfigDirectory:                     "C:/Repo",
		TargetsBySourcePath:                 mapping,
		SourceMappingsIncludeCanonicalPaths: true,
		Catalog:                             testRuleCatalog(),
		PathSpaces:                          rslintconfig.NewPathSpaceSnapshot(map[string]rslintconfig.RslintConfig{"C:/Repo": cfg}, nil),
	})
	for _, path := range []string{"C:/Repo/link.ts", "c:/Repo/link.ts", "C:/Physical/a.ts", "c:/Physical/a.ts"} {
		if got, ok := mapping[exactPathID(path)]; !ok || got != want {
			t.Errorf("binding key for %q = (%+v, %v), want %+v", path, got, ok, want)
		}
		if got, ok := target.LookupSourceTarget(mapping, path, nil); !ok || got != want {
			t.Errorf("lookup %q = (%+v, %v), want %+v", path, got, ok, want)
		}
		if got := resolver.EnabledRulesForSourcePath(path); len(got) != 1 || got[0].Name != "no-debugger" {
			t.Errorf("source mapping %q lost the target's configured rule: %v", path, configuredRuleNameSet(got))
		}
	}
}

func TestSourceTargetMappingExactPrecedenceOverCanonical(t *testing.T) {
	t.Parallel()

	targetA := target.File{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/a.ts", CanonicalPath: "/repo/c.ts"}}
	targetZ := target.File{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/z.ts", CanonicalPath: "/repo/a.ts"}}

	for _, tc := range []struct {
		name  string
		order []target.File
	}{
		{name: "exact before canonical alias", order: []target.File{targetA, targetZ}},
		{name: "canonical alias before exact", order: []target.File{targetZ, targetA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var binding LoadResult
			for _, file := range tc.order {
				binding.storeSourceTargetMapping(file.Path, file.CanonicalPath, file)
			}
			finalizeResult(&binding)
			if got := binding.LintTargetBySourcePath[exactPathID("/repo/a.ts")]; got != targetA {
				t.Fatalf("a.ts mapped to %+v, want %+v", got, targetA)
			}
			if got := binding.LintTargetBySourcePath[exactPathID("/repo/z.ts")]; got != targetZ {
				t.Fatalf("z.ts mapped to %+v, want %+v", got, targetZ)
			}
			if got := binding.LintTargetBySourcePath[exactPathID("/repo/c.ts")]; got != targetA {
				t.Fatalf("c.ts mapped to %+v, want %+v", got, targetA)
			}
		})
	}
}

func TestProgramDirectoryIdentityLargeDirectoryParityAndConcurrency(t *testing.T) {
	const (
		fileCount       = 500
		sourceDirectory = "/aliases/large"
		targetDirectory = "/physical/large"
	)
	baseNames := make([]string, 0, fileCount+6)
	for i := range fileCount {
		baseNames = append(baseNames, fmt.Sprintf("File_%03d.ts", i))
	}
	// Include tricky edge entries: symlink, duplicate identical name, case
	// collision (2 and 3 variants), symlink colliding by case, and empty entry.
	baseNames = append(baseNames,
		"Linked.ts",
		"File_000.ts",
		"Collided.ts",
		"collided.ts",
		"Tri.ts",
		"tri.ts",
		"TRI.ts",
		"Sym_Case.ts",
		"sym_case.ts",
		"",
	)
	symlinks := map[string]struct{}{
		"Linked.ts":   {},
		"sym_case.ts": {},
	}
	entries := vfs.Entries{Files: baseNames, Symlinks: symlinks}

	queries := []string{
		"File_000.ts",
		"file_000.ts",
		"File_249.ts",
		"FILE_249.TS",
		"File_499.ts",
		"Linked.ts",
		"linked.ts",
		"Collided.ts",
		"collided.ts",
		"Tri.ts",
		"TRI.ts",
		"Sym_Case.ts",
		"sym_case.ts",
		"missing.ts",
		"",
	}

	for _, cs := range []tspath.CaseSensitivity{tspath.CaseSensitive, tspath.CaseInsensitive} {
		label := "case-sensitive"
		if cs == tspath.CaseInsensitive {
			label = "case-insensitive"
		}
		t.Run(label, func(t *testing.T) {
			identity := newProgramDirectoryIdentity(targetDirectory, entries, cs)
			if identity.regularFiles == nil {
				t.Fatal("expected large directory to build per-directory lookup index")
			}
			for _, q := range queries {
				gotName, gotOK := identity.regularFileName(q, cs)
				wantName, wantOK := regularFileNameFromEntries(entries, q, cs)
				if gotName != wantName || gotOK != wantOK {
					t.Errorf("regularFileName(%q) = (%q, %v), want (%q, %v)", q, gotName, gotOK, wantName, wantOK)
				}
			}

			// Metadata unavailable (Symlinks == nil) must decline fast-path even on >8 files.
			noMeta := newProgramDirectoryIdentity(targetDirectory, vfs.Entries{Files: baseNames}, cs)
			if noMeta.regularFiles != nil {
				t.Fatal("expected nil regularFiles index when Symlinks metadata is unavailable")
			}
			if name, ok := noMeta.regularFileName("File_000.ts", cs); ok || name != "" {
				t.Fatalf("noMeta regularFileName = (%q, %v), want (\"\", false)", name, ok)
			}

			// Concurrent canonicalSourcePathIDs over 500 regular + edge files under -race.
			sourcePaths := make([]string, 0, fileCount+3)
			realPaths := map[string]string{
				sourceDirectory:                  targetDirectory,
				sourceDirectory + "/Linked.ts":   "/real-link/Linked.ts",
				sourceDirectory + "/Collided.ts": targetDirectory + "/Collided.ts",
				sourceDirectory + "/missing.ts":  targetDirectory + "/missing.ts",
			}
			for i := range fileCount {
				name := fmt.Sprintf("File_%03d.ts", i)
				if cs == tspath.CaseInsensitive && i%2 == 1 {
					name = fmt.Sprintf("file_%03d.ts", i)
				}
				sourcePaths = append(sourcePaths, sourceDirectory+"/"+name)
			}
			sourcePaths = append(sourcePaths,
				sourceDirectory+"/Linked.ts",
				sourceDirectory+"/Collided.ts",
				sourceDirectory+"/missing.ts",
			)
			fsys := newBindingIndexTestFS(sourcePaths, realPaths)
			fsys.caseSensitive = cs == tspath.CaseSensitive
			fsys.entries[sourceDirectory] = entries
			fsys.resetCalls()

			index := newProgramFileIndex(nil, nil, fsys, false)
			gotIDs := index.canonicalSourcePathIDs(sourcePaths)
			if len(gotIDs) != len(sourcePaths) {
				t.Fatalf("len(canonicalSourcePathIDs) = %d, want %d", len(gotIDs), len(sourcePaths))
			}
			for i := range fileCount {
				want := exactPathID(fmt.Sprintf("%s/File_%03d.ts", targetDirectory, i))
				if gotIDs[i] != want {
					t.Fatalf("gotIDs[%d] = %q, want %q", i, gotIDs[i], want)
				}
			}
			if gotIDs[fileCount] != exactPathID("/real-link/Linked.ts") {
				t.Fatalf("symlink canonical ID = %q, want /real-link/Linked.ts", gotIDs[fileCount])
			}
			if calls := fsys.callCount(sourceDirectory); calls != 1 {
				t.Fatalf("directory Realpath calls = %d, want 1", calls)
			}
			if calls := fsys.callCount(sourcePaths[0]); calls != 0 {
				t.Fatalf("regular file Realpath calls = %d, want 0", calls)
			}
			if calls := fsys.callCount(sourceDirectory + "/Linked.ts"); calls != 1 {
				t.Fatalf("symlink file Realpath calls = %d, want 1", calls)
			}
		})
	}
}

func TestCanonicalSourcePathIDsFastPathSymlinkAndNonSymlinkParity(t *testing.T) {
	for _, cs := range []tspath.CaseSensitivity{tspath.CaseSensitive, tspath.CaseInsensitive} {
		label := "case-sensitive"
		if cs == tspath.CaseInsensitive {
			label = "case-insensitive"
		}
		t.Run(label, func(t *testing.T) {
			const (
				skipDir   = "/repo/plain"
				linkDir   = "/repo/with_symlink"
				aliasDir  = "/repo/alias_dir"
				targetDir = "/repo/target_dir"
			)
			plainNames := make([]string, 32)
			plainPaths := make([]string, 32)
			for i := range 32 {
				plainNames[i] = fmt.Sprintf("p_%02d.ts", i)
				plainPaths[i] = fmt.Sprintf("%s/%s", skipDir, plainNames[i])
			}
			linkTarget := targetDir + "/via_file_link.ts"
			dirAliasTarget := targetDir + "/via_dir_link.ts"
			directTarget := targetDir + "/direct.ts"

			allFiles := append([]string{}, plainPaths...)
			allFiles = append(allFiles,
				linkDir+"/other.ts",
				linkDir+"/sym.ts",
				aliasDir+"/other.ts",
				aliasDir+"/via_dir_link.ts",
				directTarget,
				linkTarget,
				dirAliasTarget,
			)
			realPaths := map[string]string{
				skipDir:                   skipDir,
				linkDir:                   linkDir,
				linkDir + "/sym.ts":       linkTarget,
				aliasDir:                  targetDir,
				aliasDir + "/other.ts":    targetDir + "/other.ts",
				aliasDir + "/via_dir_link.ts": dirAliasTarget,
				targetDir:                 targetDir,
			}
			fsys := newBindingIndexTestFS(allFiles, realPaths)
			fsys.caseSensitive = cs == tspath.CaseSensitive
			fsys.entries[skipDir] = vfs.Entries{Files: plainNames, Symlinks: map[string]struct{}{}}
			fsys.entries[linkDir] = vfs.Entries{
				Files:    []string{"other.ts", "sym.ts"},
				Symlinks: map[string]struct{}{"sym.ts": {}},
			}
			fsys.entries[aliasDir] = vfs.Entries{
				Files:    []string{"other.ts", "via_dir_link.ts"},
				Symlinks: map[string]struct{}{},
			}
			fsys.entries[targetDir] = vfs.Entries{
				Files:    []string{"direct.ts", "via_dir_link.ts", "via_file_link.ts"},
				Symlinks: map[string]struct{}{},
			}

			targets := []target.File{
				{PathIdentity: rslintconfig.PathIdentity{Path: linkTarget, CanonicalPath: linkTarget}},
				{PathIdentity: rslintconfig.PathIdentity{Path: dirAliasTarget, CanonicalPath: dirAliasTarget}},
				{PathIdentity: rslintconfig.PathIdentity{Path: directTarget, CanonicalPath: directTarget}},
			}
			prog := createBindingIndexTestProgram(t, fsys,
				append(append([]string{}, plainPaths...),
					linkDir+"/other.ts",
					linkDir+"/sym.ts",
					aliasDir+"/other.ts",
					aliasDir+"/via_dir_link.ts",
					directTarget,
				)...,
			)
			fsys.resetCalls()

			index := newProgramFileIndex([]*compiler.Program{prog}, targets, fsys, false)
			if sf := index.sourceFile([]int{0}, 0, linkTarget); sf == nil || sf.FileName().AsString() != linkDir+"/sym.ts" {
				t.Fatalf("symlink file lookup = %v, want %q", sf, linkDir+"/sym.ts")
			}
			if sf := index.sourceFile([]int{0}, 0, dirAliasTarget); sf == nil || sf.FileName().AsString() != aliasDir+"/via_dir_link.ts" {
				t.Fatalf("symlink dir lookup = %v, want %q", sf, aliasDir+"/via_dir_link.ts")
			}
			if sf := index.sourceFile([]int{0}, 0, directTarget); sf == nil || sf.FileName().AsString() != directTarget {
				t.Fatalf("direct target lookup = %v, want %q", sf, directTarget)
			}

			// Canonical symlink-free non-target directory was marked skipNonTargetDir
			// and skipped per-file Realpath calls and canonical ID reconstruction.
			identity, ok := index.directoryIdentities[exactPathID(skipDir)]
			if !ok || !identity.skipNonTargetDir {
				t.Fatalf("skipDir identity = %+v (ok=%v), want skipNonTargetDir=true", identity, ok)
			}
			for _, p := range plainPaths {
				if got := index.canonicalBySourcePath[exactPathID(p)]; got != "" {
					t.Fatalf("skipped regular file %q unexpectedly materialized canonical ID %q", p, got)
				}
				if calls := fsys.callCount(p); calls != 0 {
					t.Fatalf("non-target regular file %q made %d per-file Realpath calls, want 0", p, calls)
				}
			}

			// directRootOwners parity: project 0 owns plainPaths + symlink aliases;
			// project 1 owns canonical targetDir paths directly. Project 0 must still
			// win for symlinked targets via canonical matching while skipping plainDir.
			fsys.resetCalls()
			roots := [][]string{
				append(append([]string{}, plainPaths...), linkDir+"/other.ts", linkDir+"/sym.ts", aliasDir+"/other.ts", aliasDir+"/via_dir_link.ts"),
				{linkTarget, dirAliasTarget, directTarget},
			}
			groups := []projectTargetGroup{{
				owner:          "/repo",
				targetIndexes:  []int{0, 1, 2},
				projectIndexes: []int{0, 1},
			}}
			gotOwners := directRootOwners(roots, targets, nil, groups, fsys, false)
			wantOwners := []int{0, 0, 1}
			for i, want := range wantOwners {
				if gotOwners[i] != want {
					t.Fatalf("directRootOwners[%d] = %d, want %d (got=%v)", i, gotOwners[i], want, gotOwners)
				}
			}
			for _, p := range plainPaths {
				if calls := fsys.callCount(p); calls != 0 {
					t.Fatalf("directRootOwners called Realpath %d times on skipped non-target file %q", calls, p)
				}
			}
		})
	}
}
