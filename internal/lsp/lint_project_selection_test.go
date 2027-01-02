package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func lintProjectMetadataForTest(
	configPath string,
	rootFiles []string,
	options *core.CompilerOptions,
	fs vfs.FS,
) *lintProjectMetadata {
	if options == nil {
		options = &core.CompilerOptions{}
	}
	rootedFiles := make([]tspath.RootedFilePath, len(rootFiles))
	for i, file := range rootFiles {
		rootedFiles[i] = tspath.RootedFilePathFromAbsolute(file)
	}
	return newLintProjectMetadata(
		configPath,
		tsoptions.NewParsedCommandLine(
			options,
			rootedFiles,
			nil,
			tspath.RootedDirectoryPathFromAbsolute(tspath.GetDirectoryPath(configPath)),
			tspath.CaseSensitive,
		),
		fs,
	)
}

func TestSelectConfiguredLintProjectDirectRootOutranksEarlierImport(t *testing.T) {
	const (
		firstConfig  = "/repo/tsconfig.import.json"
		secondConfig = "/repo/tsconfig.direct.json"
		targetPath   = "/repo/src/target.ts"
	)
	metadata := map[string]*lintProjectMetadata{
		firstConfig:  lintProjectMetadataForTest(firstConfig, []string{"/repo/importer.ts"}, nil, nil),
		secondConfig: lintProjectMetadataForTest(secondConfig, []string{targetPath}, nil, nil),
	}
	sourceFile := &ast.SourceFile{}
	var programCalls []string
	selected, found, err := selectConfiguredLintProject(
		[]string{firstConfig, secondConfig},
		"",
		target.File{PathIdentity: config.PathIdentity{Path: targetPath, CanonicalPath: targetPath}},
		nil,
		lintProjectLoaders{
			metadata: func(configPath string) (*lintProjectMetadata, bool, error) {
				return metadata[configPath], true, nil
			},
			program: func(metadata *lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
				configPath := metadata.configPath
				programCalls = append(programCalls, configPath)
				return new(compiler.Program), sourceFile, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !found || selected.configPath != secondConfig {
		t.Fatalf("selected project = %+v, want direct %q", selected, secondConfig)
	}
	if len(programCalls) != 1 || programCalls[0] != secondConfig {
		t.Fatalf("Program calls = %v, want only direct winner", programCalls)
	}
}

func TestSelectConfiguredLintProjectMetadataBoundaries(t *testing.T) {
	const first = "/repo/first.json"
	const second = "/repo/second.json"
	const targetPath = "/repo/target.js"
	for _, test := range []struct {
		name          string
		firstMetadata *lintProjectMetadata
		available     bool
		metadataError bool
		missingSource bool
		wantConfig    string
		wantError     string
		wantMetadata  []string
		wantPrograms  []string
	}{
		{name: "unavailable metadata cannot select", wantConfig: second, wantMetadata: []string{first, second}, wantPrograms: []string{second}},
		{name: "nil metadata cannot select", available: true, wantConfig: second, wantMetadata: []string{first, second}, wantPrograms: []string{second}},
		{name: "missing root index cannot select", available: true,
			firstMetadata: &lintProjectMetadata{configPath: first}, wantConfig: second,
			wantMetadata: []string{first, second}, wantPrograms: []string{second}},
		{name: "metadata error retains precedence", metadataError: true, wantError: "metadata failed",
			wantMetadata: []string{first}},
		{name: "direct JS root skips extension guard and later error", available: true,
			firstMetadata: lintProjectMetadataForTest(first, []string{targetPath}, &core.CompilerOptions{AllowJs: core.TSFalse}, nil),
			wantConfig:    first, wantMetadata: []string{first}, wantPrograms: []string{first}},
		{name: "missing direct source cannot fall through", available: true, missingSource: true,
			firstMetadata: lintProjectMetadataForTest(first, []string{targetPath}, nil, nil),
			wantError:     "configured project root", wantMetadata: []string{first}, wantPrograms: []string{first}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var metadataCalls, programCalls []string
			selected, found, err := selectConfiguredLintProject(
				[]string{first, second}, "",
				target.File{PathIdentity: config.PathIdentity{Path: targetPath, CanonicalPath: targetPath}}, nil,
				lintProjectLoaders{
					metadata: func(path string) (*lintProjectMetadata, bool, error) {
						metadataCalls = append(metadataCalls, path)
						if path == first {
							if test.metadataError {
								return nil, false, errors.New("metadata failed")
							}
							return test.firstMetadata, test.available, nil
						}
						if test.wantConfig == first || test.missingSource {
							return nil, false, errors.New("unreached config must stay unobserved")
						}
						return lintProjectMetadataForTest(second, []string{targetPath}, nil, nil), true, nil
					},
					program: func(metadata *lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
						programCalls = append(programCalls, metadata.configPath)
						if test.missingSource {
							return new(compiler.Program), nil, nil
						}
						return new(compiler.Program), new(ast.SourceFile), nil
					},
				},
			)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) || found {
					t.Fatalf("found=%v, error=%v, want %q", found, err, test.wantError)
				}
			} else if err != nil || !found || selected.configPath != test.wantConfig {
				t.Fatalf("selected=%+v, found=%v, error=%v", selected, found, err)
			}
			if !slices.Equal(metadataCalls, test.wantMetadata) || !slices.Equal(programCalls, test.wantPrograms) {
				t.Fatalf("metadata=%v, Programs=%v; want %v, %v", metadataCalls, programCalls, test.wantMetadata, test.wantPrograms)
			}
		})
	}
}

func TestSelectConfiguredLintProjectUnmatchedRootsNeverLoadPrograms(t *testing.T) {
	const (
		firstConfig  = "/repo/tsconfig.ts.json"
		secondConfig = "/repo/tsconfig.js.json"
		targetPath   = "/repo/src/target.js"
	)
	metadata := map[string]*lintProjectMetadata{
		firstConfig: lintProjectMetadataForTest(
			firstConfig,
			[]string{"/repo/first.ts"},
			&core.CompilerOptions{AllowJs: core.TSFalse},
			nil,
		),
		secondConfig: lintProjectMetadataForTest(
			secondConfig,
			[]string{"/repo/second.ts"},
			&core.CompilerOptions{AllowJs: core.TSTrue},
			nil,
		),
	}
	sourceFile := &ast.SourceFile{}
	var programCalls []string
	selected, found, err := selectConfiguredLintProject(
		[]string{firstConfig, secondConfig},
		"",
		target.File{PathIdentity: config.PathIdentity{Path: targetPath, CanonicalPath: targetPath}},
		nil,
		lintProjectLoaders{
			metadata: func(configPath string) (*lintProjectMetadata, bool, error) {
				return metadata[configPath], true, nil
			},
			program: func(metadata *lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
				configPath := metadata.configPath
				programCalls = append(programCalls, configPath)
				return new(compiler.Program), sourceFile, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if found || selected.program != nil || len(programCalls) != 0 {
		t.Fatalf("unmatched roots must stay source-only: selected=%+v, calls=%v", selected, programCalls)
	}
}

type configReadCountingFS struct {
	vfs.FS
	target     string
	reads      int
	unreadable bool
}

func (fs *configReadCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if lintProgramLexicalPathID(path.AsString(), fs.FS) == lintProgramLexicalPathID(fs.target, fs.FS) {
		fs.reads++
		if fs.unreadable {
			return "", false
		}
	}
	return fs.FS.ReadFile(path)
}

func TestStandaloneLintProjectRequestReusesParsedConfigSnapshot(t *testing.T) {
	dir := t.TempDir()
	firstSource := filepath.Join(dir, "first.ts")
	secondSource := filepath.Join(dir, "second.ts")
	for _, source := range []string{firstSource, secondSource} {
		if err := os.WriteFile(source, []byte("export const value = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(dir, "tsconfig.json")
	if err := os.WriteFile(configPath, []byte(`{"files":["first.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := &configReadCountingFS{
		FS:     bundled.WrapFS(osvfs.FS()),
		target: tspath.NormalizePath(configPath),
	}
	request := newStandaloneLintProjectRequestWithFS(
		target.File{
			PathIdentity: config.PathIdentity{
				Path:          firstSource,
				CanonicalPath: firstSource,
			},
		},
		fs,
	)
	metadata, err := request.metadata(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !metadata.Contains(firstSource, "") {
		t.Fatal("initial parsed metadata does not contain its configured root")
	}
	authoredCheckerCount := 4
	metadata.commandLine.CompilerOptions().Checkers = &authoredCheckerCount
	if err := os.WriteFile(configPath, []byte(`{"files":["second.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	program, sourceFile, err := request.program(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if program.SingleThreaded() || program.Options().Checkers == nil || *program.Options().Checkers != 1 {
		t.Fatal("standalone Program must load in parallel with one checker")
	}
	if got := metadata.commandLine.CompilerOptions().Checkers; got == nil || *got != 4 {
		t.Fatal("Program construction changed the authored checker options")
	}
	if sourceFile == nil || lintProgramLexicalPathID(sourceFile.FileName().AsString(), fs) != lintProgramLexicalPathID(firstSource, fs) {
		t.Fatalf("Program did not use the selected parsed snapshot: %v", sourceFile)
	}
	if program.GetSourceFile(tspath.RootedFilePathFromAbsolute(secondSource)) != nil {
		t.Fatal("Program reparsed the changed config during the same selection request")
	}
	if fs.reads != 1 {
		t.Fatalf("tsconfig read count = %d, want 1", fs.reads)
	}
}

func TestStandaloneLintProjectRequestKeepsReferenceSnapshot(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "snapshot-references"))
	rootPath := tspath.ResolvePath(directory, "app/tsconfig.json")
	refPath := tspath.ResolvePath(directory, "lib/tsconfig.json")
	initial, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatal(err)
	}
	// Include a reference cycle: the compiler's root identity must remain its
	// service clone even though the request also retains the authored root.
	cyclic := strings.TrimSpace(string(initial))
	cyclic = strings.TrimSuffix(cyclic, "}") + `,"references":[{"path":"../app"}]}`
	if err := os.WriteFile(refPath, []byte(cyclic), 0o644); err != nil {
		t.Fatal(err)
	}
	fsys := bundled.WrapFS(osvfs.FS())
	target := lspConfigTarget(tspath.ResolvePath(directory, "app/target.ts"), directory, fsys)
	request := newStandaloneLintProjectRequestWithFS(target, fsys)

	metadata, err := request.metadata(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := request.metadata(refPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refPath, []byte(strings.ReplaceAll(cyclic, "unsafe.d.ts", "safe.d.ts")), 0o644); err != nil {
		t.Fatal(err)
	}
	program, source, err := request.program(metadata)
	if err != nil || source == nil {
		t.Fatalf("Program source=%v error=%v", source, err)
	}
	found := false
	program.RangeResolvedProjectReference(func(_ tspath.PathKey, parsed, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if parsed != nil && lintProgramLexicalPathID(parsed.ConfigName().AsString(), fsys) == lintProgramLexicalPathID(refPath, fsys) {
			found = true
			if parsed != reference.commandLine {
				t.Error("construction reparsed a selected reference snapshot")
			}
		}
		return true
	})
	if !found {
		t.Fatal("Program omitted its selected reference")
	}
}

func TestLintProjectSnapshotNormalizesWindowsDrive(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	files := make(map[string]string)
	names, err := archive.FileNames("snapshot-options")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		content, err := archive.ReadFile("snapshot-options/" + name)
		if err != nil {
			t.Fatal(err)
		}
		files[tspath.ResolvePath("c:/Repo", name)] = string(content)
	}
	fsys := hostfs.NewOverlayVFS(&caseInsensitiveLSPTestFS{}, files)
	upper, err := parseStandaloneLintProject("C:/Repo/tsconfig.json", fsys, fsys)
	if err != nil {
		t.Fatal(err)
	}
	lower, err := parseStandaloneLintProject("c:/Repo/tsconfig.json", fsys, fsys)
	if err != nil {
		t.Fatal(err)
	}
	if upper.configPath != "C:/Repo/tsconfig.json" {
		t.Fatal("normalization changed the declared project identity")
	}
	if !lintProjectSnapshotsEqual(upper.commandLine, lower.commandLine, fsys) {
		t.Fatal("Drive normalization made unchanged roots or path options incompatible")
	}
	request := newStandaloneLintProjectRequestWithFS(lspConfigTarget("c:/Repo/target.ts", "c:/Repo", fsys), fsys)
	program, _, err := request.program(lower)
	if err != nil {
		t.Fatal(err)
	}
	upperProgram, _, err := request.program(upper)
	if err != nil {
		t.Fatal(err)
	}
	if !lintProjectSnapshotsEqual(upperProgram.CommandLine(), program.CommandLine(), fsys) {
		t.Fatal("equivalent Windows configuration could not reuse its Program")
	}
}

func TestRunConfiguredLintForContentDirectRootSkipsEarlierImportProgram(t *testing.T) {
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "src", "target.ts")
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const targetContent = "export const target = 1;\n"
	if err := os.WriteFile(targetPath, []byte(targetContent), 0o644); err != nil {
		t.Fatal(err)
	}
	importerPath := filepath.Join(dir, "importer.ts")
	if err := os.WriteFile(
		importerPath,
		[]byte(`import "./src/target";`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	importConfig := filepath.Join(dir, "tsconfig.import.json")
	directConfig := filepath.Join(dir, "tsconfig.direct.json")
	if err := os.WriteFile(importConfig, []byte(`{"files":["importer.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(directConfig, []byte(`{"files":["src/target.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := &configReadCountingFS{
		FS:     bundled.WrapFS(osvfs.FS()),
		target: tspath.NormalizePath(importerPath),
	}
	server := newTestServer()
	server.cwd = dir
	server.fs = fs
	uri := documentURIFromPath(targetPath)
	server.documents[uri] = targetContent

	if _, err := configuredSpeculativePipelineResultForTest(server,
		uri,
		context.Background(),
		targetContent,
		config.RslintConfig{{}},
		dir,
		false,
		[]string{importConfig, directConfig},
	); err != nil {
		t.Fatal(err)
	}
	if fs.reads != 0 {
		t.Fatalf("fix-all built the earlier import-only Program %d times", fs.reads)
	}
}

func TestDocumentProjectPolicyPreservesSymlinkDeclarationPath(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	aliasDir := filepath.Join(root, "alias")
	for _, dir := range []string{realDir, aliasDir} {
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	realSource := filepath.Join(realDir, "src", "real.ts")
	aliasSource := filepath.Join(aliasDir, "src", "alias.ts")
	for _, source := range []string{realSource, aliasSource} {
		if err := os.WriteFile(source, []byte("export const value = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	realConfig := filepath.Join(realDir, "tsconfig.json")
	if err := os.WriteFile(realConfig, []byte(`{"include":["src/**/*.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	aliasConfig := filepath.Join(aliasDir, "tsconfig.json")
	if err := os.Symlink(realConfig, aliasConfig); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	fs := bundled.WrapFS(osvfs.FS())
	server := newTestServer()
	server.fs = fs
	entries := config.RslintConfig{{
		LanguageOptions: &config.LanguageOptions{
			ParserOptions: &config.ParserOptions{Project: []string{"./tsconfig.json"}},
		},
	}}
	installJSConfigsForTest(server, map[string]config.RslintConfig{tspath.NormalizePath(aliasDir): entries})
	snapshot := server.documentLintSnapshot(documentURIFromPath(aliasSource))
	if snapshot.projectPolicyError != nil {
		t.Fatal(snapshot.projectPolicyError)
	}
	paths := snapshot.typeScriptConfigPaths
	if len(paths) != 1 || paths[0] != tspath.NormalizePath(aliasConfig) {
		t.Fatalf("resolved project paths = %v, want lexical %q", paths, aliasConfig)
	}
	metadata, err := parseStandaloneLintProject(paths[0], fs, fs)
	if err != nil {
		t.Fatal(err)
	}
	if !metadata.Contains(aliasSource, "") || metadata.Contains(realSource, "") {
		t.Fatal("symlinked tsconfig did not resolve includes from its declared directory")
	}
}

func TestProjectServiceLSPGenerationParity(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name         string
		fixture      string
		target       string
		configDir    string
		rootDir      string
		wantConfig   string
		wantRoots    int
		project      []string
		unreadConfig string
		failConfig   string
		wantError    string
	}{
		{name: "nearest complete project", fixture: "nested", target: "pkg/src/target.ts", wantConfig: "pkg/tsconfig.json", wantRoots: 3, unreadConfig: "tsconfig.json"},
		{name: "external lint config", fixture: "nested", target: "pkg/src/target.ts", configDir: "tooling", wantConfig: "pkg/tsconfig.json", wantRoots: 3, unreadConfig: "tsconfig.json"},
		{name: "ancestor after nearest exclusion", fixture: "ancestor", target: "pkg/target.ts", wantConfig: "tsconfig.json", wantRoots: 1},
		{name: "root boundary gap", fixture: "ancestor", target: "pkg/target.ts", rootDir: "pkg", wantRoots: 1},
		{name: "disabled solution search gap", fixture: "disabled-search", target: "pkg/target.ts", wantRoots: 1},
		{name: "custom reference", fixture: "solution", target: "pkg/src/target.ts", wantConfig: "pkg/tsconfig.app.json", wantRoots: 1},
		{name: "unowned target gap", fixture: "unowned", target: "target.ts", wantRoots: 1},
		// rslint intentionally requires config roots, even when an upstream
		// service Program would contain these targets through source references.
		{name: "imported target gap", fixture: "imported-gap", target: "target.ts", wantRoots: 1},
		{name: "triple slash target gap", fixture: "triple-slash-gap", target: "target.js", wantRoots: 1},
		{name: "overlapping reference chooses child", fixture: "overlapping-reference", target: "target.ts", wantConfig: "leaf.json", wantRoots: 1},
		{name: "disabled source redirect remains an error", fixture: "disabled-source-redirect", target: "target.ts", wantError: "configured project root"},
		{name: "explicit JS root without allowJs", fixture: "explicit-js", target: "target.js", wantConfig: "tsconfig.json", wantRoots: 1},
		{name: "unreadable config remains an error", fixture: "unowned", target: "target.ts", failConfig: "tsconfig.json", wantError: "no parsed config returned"},
		{name: "conflicting explicit project", fixture: "nested", target: "pkg/src/target.ts", project: []string{}, wantError: "enabling parserOptions.project"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, test.fixture))
			fileName := tspath.ResolvePath(directory, test.target)
			configDirectory := tspath.ResolvePath(directory, test.configDir)
			fsys := &configReadCountingFS{FS: bundled.WrapFS(osvfs.FS())}
			if test.unreadConfig != "" {
				fsys.target = tspath.ResolvePath(directory, test.unreadConfig)
			}
			if test.failConfig != "" {
				fsys.target = tspath.ResolvePath(directory, test.failConfig)
				fsys.unreadable = true
			}
			server := newTestServer()
			server.cwd = directory
			server.fs = fsys
			uri := documentURIFromPath(fileName)
			const editorText = "export const editor = 1;\n"
			server.documents[uri] = editorText
			options := &config.ParserOptions{ProjectService: config.BoolPtr(true), Project: test.project}
			if test.rootDir != "" {
				rootDir := tspath.ResolvePath(directory, test.rootDir)
				options.TsconfigRootDir = &rootDir
			}
			entries := config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: options},
				Rules: config.Rules{
					"no-debugger": "error", "@typescript-eslint/no-unsafe-member-access": "error",
				},
			}}
			snapshot := documentLintSnapshotForTest(server, uri, entries, configDirectory, false, nil)
			for _, speculative := range []bool{false, true} {
				var generation linter.Generation
				var release linter.ReleaseFunc
				var err error
				text := editorText
				if speculative {
					text = "export const preview = 2;\n"
					generation, release, err = acquireSpeculativeGeneration(
						context.Background(), text, snapshot,
						server.freezeSpeculativeLintEnvironment(uri, snapshot.target),
					)
				} else {
					provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
					generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
				}
				if release != nil {
					defer release()
				}
				if test.wantError != "" {
					if err == nil || !strings.Contains(err.Error(), test.wantError) {
						t.Fatalf("speculative=%v: error=%v, want %q", speculative, err, test.wantError)
					}
					continue
				}
				if err != nil {
					t.Fatalf("speculative=%v: %v", speculative, err)
				}
				if len(generation.Native.Programs) != 1 {
					t.Fatalf("speculative=%v: programs=%d, want 1", speculative, len(generation.Native.Programs))
				}
				program := generation.Native.Programs[0]
				wantConfig := test.wantConfig
				if wantConfig != "" {
					wantConfig = tspath.ResolvePath(directory, wantConfig)
				}
				if got := program.Options().ConfigFilePath; lintProgramLexicalPathID(got.AsString(), fsys) != lintProgramLexicalPathID(wantConfig, fsys) {
					t.Fatalf("speculative=%v: config=%q, want %q", speculative, got, test.wantConfig)
				}
				if len(program.RootFileNames()) != test.wantRoots {
					t.Fatalf("speculative=%v: roots=%v", speculative, program.RootFileNames())
				}
				source := program.GetSourceFile(fileName)
				if source == nil || source.Text() != text {
					t.Fatalf("speculative=%v: generation did not use its editor text", speculative)
				}
				wantRules := 2
				if wantConfig == "" {
					wantRules = 1
					if !program.Options().NoResolve.IsTrue() || !program.Options().NoLib.IsTrue() {
						t.Fatal("project gap used a dependency-resolving type context")
					}
				}
				if rules := generation.Native.RulesForFile(source); len(rules) != wantRules {
					t.Fatalf("speculative=%v: configured rules=%v, want %d", speculative, rules, wantRules)
				}
				if targets := generation.Native.TargetsByProgram; len(targets) != 1 || len(targets[0]) != 1 ||
					config.ExactPathID(targets[0][0]) != config.ExactPathID(fileName) {
					t.Fatalf("speculative=%v: extra lint targets=%v", speculative, targets)
				}
				if server.documents[uri] != editorText {
					t.Fatal("speculative generation changed resident editor content")
				}
			}
			if test.unreadConfig != "" && fsys.reads != 0 {
				t.Fatalf("read unrelated root config %d times", fsys.reads)
			}
		})
	}
}

func TestLSPWindowsAbsoluteRootsKeepGenerationContext(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	globalBytes, err := archive.ReadFile("javascript-reference/globals.js")
	if err != nil {
		t.Fatal(err)
	}
	globalText := string(globalBytes)
	for _, test := range []struct {
		name        string
		service     bool
		resident    bool
		jsReference bool
	}{
		{name: "ordinary fresh request"},
		{name: "service fresh request", service: true},
		{name: "service fresh fallback", service: true, jsReference: true},
		{name: "service resident fallback", service: true, resident: true, jsReference: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const configPath = "C:/Repo/tsconfig.json"
			const sourcePath = "C:/Repo/new.ts"
			const uri = lsproto.DocumentUri("file:///C:/Repo/new.ts")
			roots := []string{sourcePath}
			content := "export function value() { var local = 1; return local; }\n"
			if test.jsReference {
				roots = append(roots, "C:/Repo/globals.js")
				content = "/// <reference path=\"./globals.js\" />\nexport function value() { var local = globalValue; return local; }\n"
			}
			configText, err := json.Marshal(map[string]any{
				"compilerOptions": map[string]any{"noLib": true, "allowJs": false},
				"files":           roots,
			})
			if err != nil {
				t.Fatal(err)
			}
			// Both drive spellings address the same disk files. The target is
			// absent from disk, so Realpath preserves the spelling it receives.
			files := make(map[string]string)
			for _, drive := range []string{"C:", "c:"} {
				files[drive+"/Repo/tsconfig.json"] = string(configText)
				files[drive+"/Repo/globals.js"] = globalText
			}
			server := newTestServer()
			server.cwd = "C:/Repo"
			server.fs = &exactCaseLSPProgramFS{FS: hostfs.NewOverlayVFS(&mockFS{}, files), files: files}
			server.backgroundCtx = context.Background()
			server.initializeParams = &lsproto.InitializeParams{}
			if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
				t.Fatal(err)
			}

			if test.resident {
				server.lintPrograms = newLintProgramStore(server)
				server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
					return nil
				}
			}
			if server.fs.FileExists(sourcePath) {
				t.Fatal("fixture target must exist only in the editor overlay")
			}
			server.documents[uri] = content

			options := &config.ParserOptions{}
			if test.service {
				options.ProjectService = config.BoolPtr(true)
			} else {
				options.Project = config.ProjectPaths{"./tsconfig.json"}
			}
			entries := config.RslintConfig{{
				LanguageOptions: &config.LanguageOptions{ParserOptions: options},
				Rules:           config.Rules{"no-var": "error"},
			}}
			snapshot := documentLintSnapshotForTest(server, uri, entries, server.cwd, false, nil)
			for _, speculative := range []bool{false, true} {
				var generation linter.Generation
				var release linter.ReleaseFunc
				if speculative {
					generation, release, err = acquireSpeculativeGeneration(context.Background(), content, snapshot,
						server.freezeSpeculativeLintEnvironment(uri, snapshot.target))
				} else {
					provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
					generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
				}
				if release != nil {
					defer release()
				}
				if err != nil || len(generation.Native.Programs) != 1 {
					t.Fatalf("speculative=%v: Programs=%d error=%v", speculative, len(generation.Native.Programs), err)
				}
				program := generation.Native.Programs[0]
				if got := program.Options().ConfigFilePath; config.ExactPathID(got.AsString()) != config.ExactPathID(configPath) {
					t.Fatalf("speculative=%v: selected config=%q, want %q", speculative, got, configPath)
				}
				source := program.GetSourceFile(snapshot.target.Path)
				if source == nil || source.Text() != content {
					t.Fatalf("speculative=%v: selected Program lost editor content", speculative)
				}
				if test.jsReference {
					if reference := program.GetSourceFile("C:/Repo/globals.js"); reference == nil || reference.Text() != globalText {
						t.Fatalf("speculative=%v: fallback lost the selected Program's JavaScript context", speculative)
					}
				}
				result, err := runLSPGenerationForTest(context.Background(), generation, nil,
					linter.ArtifactDemand{Native: rule.EditDemandAutofix})
				if err != nil {
					t.Fatal(err)
				}
				diagnostics := result.Observation.Native.Diagnostics
				if len(diagnostics) != 1 || diagnostics[0].RuleName != "no-var" || len(diagnostics[0].Fixes()) != 1 {
					t.Fatalf("speculative=%v: lost native diagnostic or fix: %+v", speculative, diagnostics)
				}
				if diagnostics[0].Fixes()[0].Text != "let" {
					t.Fatalf("speculative=%v: unexpected native fix: %+v", speculative, diagnostics[0].Fixes())
				}
				if diagnostics[0].SourceFile.Text() != content || server.documents[uri] != content {
					t.Fatalf("speculative=%v: diagnostic or resident document used the wrong content", speculative)
				}
			}
		})
	}
}

func TestSelectConfiguredLintProjectServiceDoesNotProbePrograms(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		fixture, file, wantConfig string
	}{
		{fixture: "imported-gap", file: "target.ts"},
		{fixture: "triple-slash-gap", file: "target.js"},
		{fixture: "solution", file: "pkg/src/target.ts", wantConfig: "pkg/tsconfig.app.json"},
		{fixture: "overlapping-reference", file: "target.ts", wantConfig: "leaf.json"},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, test.fixture))
			fsys := bundled.WrapFS(osvfs.FS())
			target := lspConfigTarget(tspath.ResolvePath(directory, test.file), directory, fsys)
			request := newStandaloneLintProjectRequestWithFS(target, fsys)

			loaders := request.loaders()
			var built []string
			loaders.program = func(metadata *lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
				configPath := metadata.configPath
				built = append(built, configPath)
				return request.program(metadata)
			}
			selected, found, err := selectConfiguredLintProject(nil, directory, target, fsys, loaders)
			if err != nil {
				t.Fatal(err)
			}
			if test.wantConfig == "" {
				if found || selected.program != nil || len(built) != 0 {
					t.Fatalf("gap constructed a project: selected=%s Programs=%v", selected.configPath, built)
				}
				return
			}
			wantConfig := tspath.ResolvePath(directory, test.wantConfig)
			if !found || lintProgramLexicalPathID(selected.configPath, fsys) != lintProgramLexicalPathID(wantConfig, fsys) ||
				len(built) != 1 || lintProgramLexicalPathID(built[0], fsys) != lintProgramLexicalPathID(wantConfig, fsys) {
				t.Fatalf("selection=%s Programs=%v, want only %s", selected.configPath, built, wantConfig)
			}
		})
	}
}

func TestProjectServiceLSPDoesNotUseIndirectMembership(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "imported-gap"))
	fileName := tspath.ResolvePath(directory, "target.ts")
	uri := documentURIFromPath(fileName)
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	server.backgroundCtx = context.Background()
	server.defaultLibraryPath = bundled.LibPath().AsString()
	server.initializeParams = &lsproto.InitializeParams{}
	if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
		t.Fatal(err)
	}

	const content = "export const value = 2;\ndebugger;\n"
	server.documents[uri] = content
	entries := config.RslintConfig{{
		LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
		Rules:           config.Rules{"no-debugger": "error"},
	}}
	snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
	request := newStandaloneLintProjectRequestWithFS(snapshot.target, server.fs)
	provider := &documentGenerationProvider{
		server: server, uri: uri, snapshot: snapshot,
		requestPrograms: func(context.Context, lsproto.DocumentUri, target.File) (lintProjectLoaders, linter.ReleaseFunc) {
			return lintProjectLoaders{
				program: func(*lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
					t.Fatal("gap discovery attempted standalone Program construction")
					return nil, nil, nil
				},
				metadata: request.loadMetadata,
			}, nil
		},
	}
	assertGap := func() {
		t.Helper()
		generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
		if release != nil {
			release()
		}
		if err != nil || len(generation.Native.Programs) != 1 {
			t.Fatalf("gap generation Programs=%d error=%v", len(generation.Native.Programs), err)
		}
		gap := generation.Native.Programs[0]
		if gap.Options().ConfigFilePath != "" || !gap.Options().NoResolve.IsTrue() || gap.GetSourceFile(fileName).Text() != content {
			t.Fatal("indirect project membership replaced the frozen gap source")
		}
	}
	assertGap()

}

func TestProjectServiceLSPFrozenRootDirectory(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name         string
		owner        string
		explicitRoot string
		resetRoot    bool
	}{
		{name: "parent owner uses workspace", owner: "."},
		{name: "explicit root narrows parent owner", owner: ".", explicitRoot: "pkg"},
		{name: "null restores workspace with parent owner", owner: ".", explicitRoot: "pkg", resetRoot: true},
		{name: "nested owner uses workspace", owner: "pkg"},
		{name: "explicit root expands nested owner", owner: "pkg", explicitRoot: "."},
		{name: "null restores workspace with nested owner", owner: "pkg", explicitRoot: ".", resetRoot: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, "ancestor"))
			workspace := tspath.ResolvePath(directory, "pkg")
			fileName := tspath.ResolvePath(workspace, "target.ts")
			owner := tspath.ResolvePath(directory, test.owner)
			for _, cwdName := range []string{".", "pkg"} {
				t.Run("cwd="+cwdName, func(t *testing.T) {
					boundary := cwdName
					if test.explicitRoot != "" && !test.resetRoot {
						boundary = test.explicitRoot
					}
					wantTyped := boundary == "."
					server := newTestServer()
					server.cwd = tspath.ResolvePath(directory, cwdName)
					server.fs = bundled.WrapFS(osvfs.FS())
					server.lintPrograms = newLintProgramStore(server)
					server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
					uri := documentURIFromPath(fileName)
					const editorText = "debugger;\ndeclare const value: any;\nexport const result = value.member;\n"
					server.documents[uri] = editorText
					options := &config.ParserOptions{ProjectService: config.BoolPtr(true)}
					if test.explicitRoot != "" {
						rootDir := tspath.ResolvePath(directory, test.explicitRoot)
						options.TsconfigRootDir = &rootDir
					}
					entries := config.RslintConfig{{
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: options},
						Rules: config.Rules{
							"no-debugger": "error", "@typescript-eslint/no-unsafe-member-access": "error",
						},
					}}
					if test.resetRoot {
						var reset config.RslintConfig
						if err := json.Unmarshal([]byte(`[{"languageOptions":{"parserOptions":{"tsconfigRootDir":null}}}]`), &reset); err != nil {
							t.Fatal(err)
						}
						entries = append(entries, reset...)
					}
					installJSConfigsForTest(server, map[string]config.RslintConfig{owner: entries})
					snapshot := server.documentLintSnapshot(uri)
					if snapshot.target.ConfigDirectory != owner || snapshot.projectPolicyError != nil {
						t.Fatalf("snapshot owner=%q error=%v, want %q", snapshot.target.ConfigDirectory, snapshot.projectPolicyError, owner)
					}
					environment := server.freezeSpeculativeLintEnvironment(uri, snapshot.target)

					// Later workspace and owner changes leave this operation's
					// target and effective project policy frozen.
					changedOwner := directory
					if owner == directory {
						changedOwner = workspace
					}
					server.cwd = changedOwner
					installJSConfigsForTest(server, map[string]config.RslintConfig{changedOwner: entries})
					server.invalidateLintProjectCaches()
					if next := server.documentLintSnapshot(uri); next.target.ConfigDirectory != changedOwner {
						t.Fatalf("new snapshot owner=%q, want changed owner %q", next.target.ConfigDirectory, changedOwner)
					}
					for _, speculative := range []bool{false, true} {
						var generation linter.Generation
						var release linter.ReleaseFunc
						var err error
						wantText := editorText
						if speculative {
							wantText = "// speculative text\n" + editorText
							generation, release, err = acquireSpeculativeGeneration(context.Background(), wantText, snapshot, environment)
						} else {
							provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
							generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
						}
						if release != nil {
							defer release()
						}
						if err != nil || len(generation.Native.Programs) != 1 {
							t.Fatalf("speculative=%v: programs=%d error=%v", speculative, len(generation.Native.Programs), err)
						}
						program := generation.Native.Programs[0]
						wantConfig := ""
						if wantTyped {
							wantConfig = tspath.ResolvePath(directory, "tsconfig.json")
						}
						if lintProgramLexicalPathID(program.Options().ConfigFilePath.AsString(), server.fs) != lintProgramLexicalPathID(wantConfig, server.fs) {
							t.Fatalf("speculative=%v: config=%q, want %q", speculative, program.Options().ConfigFilePath, wantConfig)
						}
						source := program.GetSourceFile(fileName)
						if source == nil || source.Text() != wantText {
							t.Fatalf("speculative=%v: generation did not use its editor text", speculative)
						}
						foundSyntax, foundTyped := false, false
						for _, configured := range generation.Native.RulesForFile(source) {
							foundSyntax = foundSyntax || configured.Name == "no-debugger"
							foundTyped = foundTyped || configured.RequiresTypeInfo
						}
						if !foundSyntax || foundTyped != wantTyped {
							t.Fatalf("speculative=%v: syntax=%v typed=%v, want typed=%v", speculative, foundSyntax, foundTyped, wantTyped)
						}
					}
					if server.documents[uri] != editorText {
						t.Fatal("speculative generation changed resident editor content")
					}
				})
			}
		})
	}
}

func TestStandaloneFallbackProgramKeepsSourceBoundary(t *testing.T) {
	for _, extension := range []string{"ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs"} {
		t.Run(extension, func(t *testing.T) {
			directory := tspath.NormalizePath(t.TempDir())
			fileName := tspath.ResolvePath(directory, "target."+extension)
			dependency := tspath.ResolvePath(directory, "dependency.ts")
			fileTarget := target.File{
				PathIdentity:    config.PathIdentity{Path: fileName, CanonicalPath: fileName},
				ConfigDirectory: directory,
			}
			content := "/// <reference path=\"./dependency.ts\" />\nimport './dependency';\nexport const value = 1;\n"
			if extension == "jsx" || extension == "tsx" {
				content += "export const view = <div />;\n"
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				fileName: content, dependency: "export const dependency = 1;\n",
			})
			for generation := range 2 {
				program, source, err := createStandaloneFallbackProgram(fileTarget, fs)
				if err != nil {
					t.Fatal(err)
				}
				if source == nil || !source.IsBound() || source.Text() != content {
					t.Fatalf("generation %d lost its bound overlay source", generation)
				}
				if len(program.SourceFiles()) != 1 || program.GetSourceFile(tspath.RootedFilePathFromAbsolute(dependency)) != nil {
					t.Fatalf("generation %d materialized an import, reference or library outside the gap target", generation)
				}
				if diagnostics := program.GetSyntacticDiagnostics(context.Background(), source); len(diagnostics) != 0 {
					t.Fatalf("generation %d lost syntax support: %v", generation, diagnostics)
				}
				specifier := source.Imports()[0]
				mode := program.GetModeForUsageLocation(source, specifier)
				resolved := program.GetResolvedModule(source, specifier.Text(), mode)
				if resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != dependency {
					t.Fatalf("generation %d lost direct import resolution: %+v", generation, resolved)
				}
				// One generation's compiler options must not become shared state.
				program.Options().NoResolve = core.TSFalse
				program.Options().NoLib = core.TSFalse
			}
		})
	}
}

func TestLSPUnmatchedRootsKeepDiagnosticsAndFixes(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, service := range []bool{false, true} {
		for _, resident := range []bool{false, true} {
			for _, sourceKind := range []string{"syntax-rule", "syntax-error", "unsaved-file"} {
				malformed := sourceKind == "syntax-error"
				name := "standalone"
				if resident {
					name = "resident"
				}
				if service {
					name += "/service"
				} else {
					name += "/explicit"
				}
				name += "/" + sourceKind
				t.Run(name, func(t *testing.T) {
					directory := tspath.NormalizePath(archive.Materialize(t, "imported-gap"))
					fileName := tspath.ResolvePath(directory, "target.ts")
					if sourceKind == "unsaved-file" {
						if err := os.Remove(fileName); err != nil {
							t.Fatal(err)
						}
					}
					server := newTestServer()
					server.cwd = directory
					server.fs = bundled.WrapFS(osvfs.FS())
					if resident {
						server.lintPrograms = newLintProgramStore(server)
						server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
					}
					uri := documentURIFromPath(fileName)
					content := "declare const opaque: any;\nexport const result = (() => { var value = opaque.member; return value; })();\n"
					if malformed {
						content = "var value = ;\n"
					}
					server.documents[uri] = content
					options := &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}
					if service {
						options = &config.ParserOptions{ProjectService: config.BoolPtr(true)}
					}
					entries := config.RslintConfig{{
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: options},
						Rules:           config.Rules{"no-var": "error", "@typescript-eslint/no-unsafe-member-access": "error"},
					}}
					snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
					preview := "// speculative text\n" + content
					for _, speculative := range []bool{false, true} {
						var result linter.PipelineResult
						var err error
						if speculative {
							result, err = speculativePipelineResultForTest(server, context.Background(), uri, preview, snapshot)
						} else {
							result, err = configuredDocumentPipelineResultForTest(server, context.Background(), uri, entries, directory, false, nil)
						}
						if err != nil {
							t.Fatalf("speculative=%v: %v", speculative, err)
						}
						observation := result.Observation.Native
						if observation.HasTargetSyntaxErrors != malformed || len(observation.Diagnostics) != 1 {
							t.Fatalf("speculative=%v: unexpected gap diagnostics %+v", speculative, observation.Diagnostics)
						}
						diagnostic := observation.Diagnostics[0]
						if malformed {
							if !strings.HasPrefix(diagnostic.RuleName, "TypeScript(TS") {
								t.Fatalf("speculative=%v: syntax diagnostic was lost: %+v", speculative, diagnostic)
							}
						} else if diagnostic.RuleName != "no-var" {
							t.Fatalf("speculative=%v: expected only the syntax rule, got %+v", speculative, diagnostic)
						}
					}
					wantFixed := preview
					if !malformed {
						wantFixed = strings.Replace(preview, "var value", "let value", 1)
					}
					if fixed := runSpeculativeFixAllForTest(t, server, context.Background(), uri, preview, snapshot); fixed != wantFixed {
						t.Fatalf("gap fix-all=%q, want %q", fixed, wantFixed)
					}
					if server.documents[uri] != content {
						t.Fatal("gap fix-all mutated the resident editor text")
					}
					if resident && len(server.lintPrograms.programs) != 0 {
						t.Fatal("a source-only fallback became a resident configured Program")
					}
				})
			}
		}
	}
}

func TestLSPDisabledProjectKeepsDiagnosticAndFixContext(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name       string
		project    string
		wantCycles int
		javascript bool
	}{
		{name: "no project"},

		{name: "JavaScript without project", javascript: true},

		{name: "JavaScript configured control", javascript: true, project: `["tsconfig.json"]`, wantCycles: 1},
		{name: "false", project: "false"},
		{name: "null", project: "null"},

		{name: "empty projects", project: `[]`},
		{name: "unmatched project", project: `["tsconfig.other.json"]`},
		{name: "configured control", project: `["tsconfig.json"]`, wantCycles: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, source := "disabled-binding", "target.ts"
			if test.javascript {
				fixture, source = "disabled-binding-js", "target.js"
			}
			directory := tspath.NormalizePath(archive.Materialize(t, fixture))
			fileName := tspath.ResolvePath(directory, source)
			server := newTestServer()
			server.cwd = directory
			server.fs = bundled.WrapFS(osvfs.FS())
			server.backgroundCtx = context.Background()
			server.defaultLibraryPath = bundled.LibPath().AsString()
			server.initializeParams = &lsproto.InitializeParams{}
			if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
				t.Fatal(err)
			}

			content, ok := server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(fileName))
			if !ok {
				t.Fatal("missing target fixture")
			}
			uri := documentURIFromPath(fileName)
			server.documents[uri] = content
			options := `{}`
			if test.project != "" {
				options = `{"project":` + test.project + `}`
			}
			var entries config.RslintConfig
			if err := json.Unmarshal([]byte(`[{"plugins":["import"],"languageOptions":{"parserOptions":`+options+`},"rules":{"import/no-cycle":"error","no-var":"error"}}]`), &entries); err != nil {
				t.Fatal(err)
			}
			snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
			for _, speculative := range []bool{false, true} {
				var result linter.PipelineResult
				var err error
				if speculative {
					result, err = speculativePipelineResultForTest(server, context.Background(), uri, content, snapshot)
				} else {
					result, err = configuredDocumentPipelineResultForTest(server, context.Background(), uri, entries, directory, false, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				cycles, vars := 0, 0
				for _, diagnostic := range result.Observation.Native.Diagnostics {
					switch diagnostic.RuleName {
					case "import/no-cycle":
						cycles++
					case "no-var":
						vars++
					default:
						t.Errorf("unexpected diagnostic: %+v", diagnostic)
					}
				}
				if cycles != test.wantCycles || vars != 1 {
					t.Errorf("speculative=%v: cycles=%d no-var=%d, want %d/1", speculative, cycles, vars, test.wantCycles)
				}
			}
			wantFixed := strings.Replace(content, "var local", "let local", 1)
			if got := runSpeculativeFixAllForTest(t, server, context.Background(), uri, content, snapshot); got != wantFixed {
				t.Errorf("fix-all=%q, want %q", got, wantFixed)
			}
			if server.documents[uri] != content {
				t.Fatal("fix-all changed editor text")
			}

		})
	}
}

func TestProjectServiceLSPConfigSnapshot(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name, fixture, directory, editFile, replacement string
		extends                                         bool
	}{
		{name: "other roots change", fixture: "flat-policy", directory: "pkg[1]", editFile: "tsconfig.json",
			replacement: `{"compilerOptions":{"noLib":true},"files":["target.ts","safe.d.ts"]}`},
		{name: "extended config changes", fixture: "flat-policy", directory: "pkg[1]", editFile: "base.json", extends: true,
			replacement: `{"compilerOptions":{"noLib":true},"files":["target.ts","safe.d.ts"]}`},
		{name: "paths change", fixture: "snapshot-options", editFile: "tsconfig.json",
			replacement: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"payload":["./safe.d.ts"]}},"files":["target.ts"]}`},
		{name: "second referenced config changes", fixture: "snapshot-references", directory: "app", editFile: "../lib/tsconfig.json",
			replacement: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","composite":true,"outDir":"dist","paths":{"payload":["./safe.d.ts"]}},"files":["value.ts"]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := tspath.ResolvePath(tspath.NormalizePath(archive.Materialize(t, test.fixture)), test.directory)
			fileName := tspath.ResolvePath(directory, "target.ts")
			configPath := tspath.ResolvePath(directory, "tsconfig.json")
			if test.extends {
				initial, err := os.ReadFile(configPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tspath.ResolvePath(directory, "base.json"), initial, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(configPath, []byte(`{"extends":"./base.json"}`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			server := newTestServer()
			server.cwd = directory
			server.fs = bundled.WrapFS(osvfs.FS())
			server.backgroundCtx = context.Background()
			server.defaultLibraryPath = bundled.LibPath().AsString()
			// Without dynamic watched-file registration, each lint request reads
			// the current configuration instead of retaining a Program.
			server.initializeParams = &lsproto.InitializeParams{}
			if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
				t.Fatal(err)
			}

			content, ok := server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(fileName))
			if !ok {
				t.Fatal("missing target fixture")
			}
			uri := documentURIFromPath(fileName)
			server.documents[uri] = content

			entries := config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}}
			for _, phase := range []struct {
				name       string
				wantUnsafe int
			}{
				{name: "initial", wantUnsafe: 1},
				{name: "changed"},
			} {
				t.Run(phase.name, func(t *testing.T) {
					if phase.name == "changed" {
						if err := os.WriteFile(tspath.ResolvePath(directory, test.editFile), []byte(test.replacement), 0o644); err != nil {
							t.Fatal(err)
						}
						content += "// edited after disk config changed\n"
						server.documents[uri] = content

					}
					snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
					for _, speculative := range []bool{false, false, true} {
						var result linter.PipelineResult
						var err error
						if speculative {
							result, err = speculativePipelineResultForTest(server, context.Background(), uri, content, snapshot)
						} else {
							provider := &documentGenerationProvider{
								server: server, uri: uri, snapshot: snapshot,
								buildGeneration: func(program *compiler.Program, source *ast.SourceFile, lintTarget target.File, cwd string, typed bool, snapshot documentLintSnapshot) linter.Generation {
									return buildDocumentGeneration(program, source, lintTarget, cwd, typed, snapshot)
								},
							}
							result, err = linter.RunPipeline(context.Background(), linter.NewLintRequest(
								provider,
								linter.ObservationPolicy{
									Demand:        linter.ArtifactDemand{Native: rule.EditDemandAll, Plugin: rule.EditDemandAll},
									Plugin:        linter.PluginAfterNativeJoined,
									PluginFailure: linter.PluginDiscardOnFailure,
								},
								nil,
							))

						}
						if err != nil {
							t.Fatal(err)
						}
						if got := len(result.Observation.Native.Diagnostics); got != phase.wantUnsafe {
							t.Errorf("speculative=%v: unsafe diagnostics=%d, want %d: %+v", speculative, got, phase.wantUnsafe, result.Observation.Native.Diagnostics)
						}
						for _, diagnostic := range result.Observation.Native.Diagnostics {
							if _, retained := diagnostic.SourceFile.(*ast.SourceFile); retained {
								t.Error("completed observation retained a compiler AST")
							}
							if diagnostic.SourceFile == nil || diagnostic.SourceFile.Text() != content {
								t.Error("diagnostic source did not preserve the current editor text")
							}
						}
					}
				})
			}
		})
	}
}

func TestLSPRootMembershipTypedGapTyped(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, service := range []bool{false, true} {
		name := "explicit"
		if service {
			name = "service"
		}
		t.Run(name, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, "ancestor"))
			fileName := tspath.ResolvePath(directory, "pkg/target.ts")
			configPath := tspath.ResolvePath(directory, "tsconfig.json")
			server := newTestServer()
			server.cwd = directory
			fsys := &configReadCountingFS{FS: bundled.WrapFS(osvfs.FS()), target: configPath}
			server.fs = fsys
			server.lintPrograms = newLintProgramStore(server)
			server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			uri := documentURIFromPath(fileName)
			const content = "declare const opaque: any;\nexport const result = (() => { var value = opaque.member; return value; })();\n"
			server.documents[uri] = content
			options := &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}
			if service {
				options = &config.ParserOptions{ProjectService: config.BoolPtr(true)}
			}
			entries := config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: options},
				Rules:           config.Rules{"no-var": "error", "@typescript-eslint/no-unsafe-member-access": "error"},
			}}
			if err := os.WriteFile(tspath.ResolvePath(directory, "pkg/importer.ts"), []byte(`import "./target";`), 0o644); err != nil {
				t.Fatal(err)
			}
			snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
			var firstTypedSource *ast.SourceFile
			for _, phase := range []struct {
				name       string
				config     string
				typed      bool
				unreadable bool
			}{
				{name: "typed", config: `{"compilerOptions":{"noLib":true},"files":["pkg/target.ts"]}`, typed: true},
				{name: "gap", config: `{"compilerOptions":{"noLib":true},"files":["pkg/importer.ts"]}`},
				{name: "unreadable-config", config: `{"compilerOptions":{"noLib":true},"files":["pkg/target.ts"]}`, unreadable: true},
				{name: "typed-again", config: `{"compilerOptions":{"noLib":true,"strict":true},"files":["pkg/target.ts"]}`, typed: true},
			} {
				t.Run(phase.name, func(t *testing.T) {
					if err := os.WriteFile(configPath, []byte(phase.config), 0o644); err != nil {
						t.Fatal(err)
					}
					fsys.unreadable = phase.unreadable
					server.lintPrograms.DidChangeWatchedFiles([]*lsproto.FileEvent{{Uri: documentURIFromPath(configPath), Type: lsproto.FileChangeTypeChanged}})
					var previousSource *ast.SourceFile
					for _, speculative := range []bool{false, false, true} {
						var generation linter.Generation
						var release linter.ReleaseFunc
						var err error
						wantText := content
						if speculative {
							wantText = "// speculative generation\n" + content
							generation, release, err = acquireSpeculativeGeneration(context.Background(), wantText, snapshot,
								server.freezeSpeculativeLintEnvironment(uri, snapshot.target))
						} else {
							provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
							generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
						}
						if release != nil {
							defer release()
						}
						if phase.unreadable {
							if err == nil || !strings.Contains(err.Error(), "no parsed config returned") {
								t.Fatalf("speculative=%v: unreadable config was reduced to a gap: %v", speculative, err)
							}
							continue
						}
						if err != nil || len(generation.Native.Programs) != 1 {
							t.Fatalf("speculative=%v: programs=%d error=%v", speculative, len(generation.Native.Programs), err)
						}
						program := generation.Native.Programs[0]
						wantConfig := ""
						if phase.typed {
							wantConfig = configPath
						}
						if lintProgramLexicalPathID(program.Options().ConfigFilePath.AsString(), server.fs) != lintProgramLexicalPathID(wantConfig, server.fs) {
							t.Fatalf("speculative=%v: config=%s, want %s", speculative, program.Options().ConfigFilePath, wantConfig)
						}
						source := program.GetSourceFile(fileName)
						if source == nil || source.Text() != wantText {
							t.Fatalf("speculative=%v: generation used stale editor text", speculative)
						}
						foundSyntax, foundTyped := false, false
						for _, configured := range generation.Native.RulesForFile(source) {
							foundSyntax = foundSyntax || configured.Name == "no-var"
							foundTyped = foundTyped || configured.RequiresTypeInfo
						}
						if !foundSyntax || foundTyped != phase.typed {
							t.Fatalf("speculative=%v: syntax=%v typed=%v, want typed=%v", speculative, foundSyntax, foundTyped, phase.typed)
						}
						if !speculative && phase.typed {
							if previousSource != nil && previousSource != source {
								t.Fatal("cache hit rebuilt an unchanged configured Program")
							}
							previousSource = source
							if firstTypedSource == nil {
								firstTypedSource = source
							} else if phase.name == "typed-again" && (source == firstTypedSource || !program.Options().Strict.IsTrue()) {
								t.Fatal("restored membership reused the old configured generation")
							}
						}
					}
					if server.documents[uri] != content {
						t.Fatal("speculative transition changed editor text")
					}
					if !phase.typed && len(server.lintPrograms.programs) != 0 {
						t.Fatal("gap retained a configured Program after membership invalidation")
					}
				})
			}
		})
	}
}

func TestLSPUsesReferencedEditorSources(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		fixture, target, reference, targetContent, referenceContent string
		wantMismatch                                                bool
	}{
		{
			fixture: "reference-sources", target: "app/src/main.ts", reference: "lib/src/value.ts",
			targetContent:    "import { value } from '../../lib/src/value';\nexport const result: number = value;\n",
			referenceContent: "export const value = 42;\n",
		},
		{
			fixture: "javascript-reference", target: "target.ts", reference: "globals.js",
			targetContent:    "/// <reference path=\"./globals.js\" />\nexport const result: number = globalValue;\n",
			referenceContent: "var globalValue = 'editor';\n", wantMismatch: true,
		},
	} {
		for _, service := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/service=%t", test.fixture, service), func(t *testing.T) {
				directory := tspath.NormalizePath(archive.Materialize(t, test.fixture))
				targetPath := tspath.ResolvePath(directory, test.target)
				referencePath := tspath.ResolvePath(directory, test.reference)
				server := newTestServer()
				server.cwd = directory
				server.fs = bundled.WrapFS(osvfs.FS())
				server.backgroundCtx = context.Background()
				server.defaultLibraryPath = bundled.LibPath().AsString()
				server.initializeParams = &lsproto.InitializeParams{}
				if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
					t.Fatal(err)
				}

				uri := documentURIFromPath(targetPath)
				referenceURI := documentURIFromPath(referencePath)
				server.documents[uri] = test.targetContent
				server.documents[referenceURI] = test.referenceContent
				server.lintPrograms = newLintProgramStore(server)
				server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
				parserOptions := &config.ParserOptions{ProjectService: config.BoolPtr(true)}
				if !service {
					projectPath := "./tsconfig.json"
					if test.fixture == "reference-sources" {
						projectPath = "./app/tsconfig.json"
					}
					parserOptions = &config.ParserOptions{Project: config.ProjectPaths{projectPath}}
				}
				entries := config.RslintConfig{{LanguageOptions: &config.LanguageOptions{ParserOptions: parserOptions}}}
				snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
				for _, speculative := range []bool{false, true} {
					var generation linter.Generation
					var release linter.ReleaseFunc
					var err error
					if speculative {
						generation, release, err = acquireSpeculativeGeneration(context.Background(), test.targetContent, snapshot,
							server.freezeSpeculativeLintEnvironment(uri, snapshot.target))
					} else {
						provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
						generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
					}
					if release != nil {
						defer release()
					}
					if err != nil || len(generation.Native.Programs) != 1 {
						t.Fatalf("speculative=%v: Programs=%d error=%v", speculative, len(generation.Native.Programs), err)
					}
					program := generation.Native.Programs[0]
					if source := program.GetSourceFile(referencePath); source == nil || source.Text() != test.referenceContent {
						t.Fatalf("speculative=%v: did not load unsaved referenced source", speculative)
					}
					if test.wantMismatch {
						foundMismatch := false
						for _, diagnostic := range program.NoEmitDiagnostics(context.Background()) {
							foundMismatch = foundMismatch || diagnostic.Code() == 2322
							if diagnostic.Code() == 2304 {
								t.Fatalf("speculative=%v: JS global was missing from the type context", speculative)
							}
						}
						if !foundMismatch {
							t.Fatalf("speculative=%v: lost the JS global's string-to-number type mismatch", speculative)
						}
					} else if program.GetSourceFile(tspath.ResolvePath(directory, "lib/dist/value.d.ts")) != nil {
						t.Fatalf("speculative=%v: used stale declaration output", speculative)
					}
				}
			})
		}
	}
}

func TestDocumentServiceBoundaryUsesWorkspaceForDiagnosticsAndFixes(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "workspace-boundary"))
	server := newTestServer()
	server.cwd = "/unrelated-server-directory"
	server.fs = bundled.WrapFS(osvfs.FS())
	folders := []*lsproto.WorkspaceFolder{
		{Uri: lsproto.URI(documentURIFromPath(root))},
		{Uri: lsproto.URI(documentURIFromPath(root + "/other"))},
		{Uri: lsproto.URI(documentURIFromPath(root + "/pkg"))},
	}
	server.initializeParams = &lsproto.InitializeParams{WorkspaceFolders: &lsproto.WorkspaceFoldersOrNull{WorkspaceFolders: &folders}}
	for _, phase := range []string{"default", "explicit", "reset"} {
		options := &config.ParserOptions{ProjectService: config.BoolPtr(true)}
		entries := config.RslintConfig{{
			Plugins: []string{"@typescript-eslint"}, LanguageOptions: &config.LanguageOptions{ParserOptions: options},
			Rules: config.Rules{"no-var": "error", "no-debugger": "error", "@typescript-eslint/no-unnecessary-type-assertion": "error"},
		}}
		if phase != "default" {
			options.TsconfigRootDir = &root
		}
		if phase == "reset" {
			var reset config.RslintConfig
			if err := json.Unmarshal([]byte(`[{"languageOptions":{"parserOptions":{"tsconfigRootDir":null}}}]`), &reset); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, reset...)
		}
		installJSConfigsForTest(server, map[string]config.RslintConfig{root: entries})
		for _, pkg := range []string{"pkg", "other"} {
			path := root + "/" + pkg + "/target.ts"
			uri := documentURIFromPath(path)
			content, ok := server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(path))
			if !ok {
				t.Fatal("missing fixture source")
			}
			snapshot := server.documentLintSnapshot(uri)
			wantTypes := pkg == "other" || phase == "explicit"
			provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
			generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := runLSPGenerationForTest(context.Background(), generation, release, linter.ArtifactDemand{})
			if err != nil {
				t.Fatal(err)
			}
			var typed bool
			for _, diagnostic := range result.Observation.Native.Diagnostics {
				typed = typed || diagnostic.RuleName == "@typescript-eslint/no-unnecessary-type-assertion"
			}
			fixed := runSpeculativeFixAllForTest(t, server, context.Background(), uri, content, snapshot)
			if typed != wantTypes || strings.Contains(fixed, " as number") == wantTypes || strings.Contains(fixed, "var ") {
				t.Fatalf("%s/%s: typed=%v want=%v fixed=%q", phase, pkg, typed, wantTypes, fixed)
			}
		}
	}
}

func TestDocumentServiceBoundaryDistinguishesFileAndDirectoryLinks(t *testing.T) {
	for _, test := range []struct {
		name      string
		link      string
		linkTo    string
		workspace string
		file      string
		wantRoot  string
		wantTyped bool
		retarget  string
		outer     bool
		childLink string
	}{
		{name: "file link outside workspace", link: "pkg/target.ts", linkTo: "other/target.ts", workspace: "other", file: "pkg/target.ts", wantRoot: "pkg"},
		{name: "directory workspace alias", link: "workspace", linkTo: "other", workspace: "workspace", file: "other/target.ts", wantRoot: "other", wantTyped: true},
		{name: "closer alias inside outer workspace", link: "workspace", linkTo: "pkg", workspace: "workspace", file: "pkg/target.ts", wantRoot: "pkg", outer: true},
		{name: "workspace alias retargeted after snapshot", link: "workspace", linkTo: "pkg", workspace: "workspace", file: "pkg/target.ts", wantRoot: "pkg", retarget: "other"},
		{name: "workspace alias with outgoing child link", link: "workspace", linkTo: "pkg", workspace: "workspace", file: "pkg/link/target.ts", wantRoot: "pkg", wantTyped: true, childLink: "other"},
		{name: "workspace alias with child link back to root", link: "workspace", linkTo: "pkg", workspace: "workspace", file: "pkg/link/target.ts", wantRoot: "pkg", wantTyped: true, childLink: "pkg"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "workspace-boundary"))
			link := tspath.ResolvePath(root, test.link)
			if test.link == test.file {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(tspath.ResolvePath(root, test.linkTo), link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if test.childLink != "" {
				if err := os.Symlink(root+"/"+test.childLink, root+"/pkg/link"); err != nil {
					t.Fatal(err)
				}
				for path, content := range map[string]string{
					root + "/pkg/tsconfig.json":   `{"files":["link/target.ts"]}`,
					root + "/other/tsconfig.json": `{"files":[]}`,
				} {
					if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			server := newTestServer()
			server.cwd = "/unrelated-server-directory"
			server.fs = bundled.WrapFS(osvfs.FS())
			folders := []*lsproto.WorkspaceFolder{{Uri: lsproto.URI(documentURIFromPath(tspath.ResolvePath(root, test.workspace)))}}
			if test.outer {
				folders = append(folders, &lsproto.WorkspaceFolder{Uri: lsproto.URI(documentURIFromPath(root))})
			}
			server.initializeParams = &lsproto.InitializeParams{WorkspaceFolders: &lsproto.WorkspaceFoldersOrNull{WorkspaceFolders: &folders}}
			entries := config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
				Rules:           config.Rules{"no-var": "error", "@typescript-eslint/no-unnecessary-type-assertion": "error"},
			}}
			path := tspath.ResolvePath(root, test.file)
			owner := tspath.GetDirectoryPath(path)
			if test.childLink != "" {
				owner = root + "/pkg"
			}
			installJSConfigsForTest(server, map[string]config.RslintConfig{owner: entries})
			uri := documentURIFromPath(path)
			content, ok := server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(path))
			if !ok {
				t.Fatal("missing fixture source")
			}
			snapshot := server.documentLintSnapshot(uri)
			if snapshot.projectPolicyError != nil {
				t.Fatal(snapshot.projectPolicyError)
			}
			if want := tspath.ResolvePath(root, test.wantRoot); config.ExactPathID(snapshot.projectPolicy.ServiceRootDirectory) != config.ExactPathID(want) {
				t.Errorf("service root = %q, want %q", snapshot.projectPolicy.ServiceRootDirectory, want)
			}
			if test.retarget != "" {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(tspath.ResolvePath(root, test.retarget), link); err != nil {
					t.Fatal(err)
				}
			}
			provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
			generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := runLSPGenerationForTest(context.Background(), generation, release, linter.ArtifactDemand{})
			if err != nil {
				t.Fatal(err)
			}
			var typed bool
			for _, diagnostic := range result.Observation.Native.Diagnostics {
				typed = typed || diagnostic.RuleName == "@typescript-eslint/no-unnecessary-type-assertion"
			}
			fixed := runSpeculativeFixAllForTest(t, server, context.Background(), uri, content, snapshot)
			if typed != test.wantTyped || strings.Contains(fixed, " as number") == test.wantTyped || strings.Contains(fixed, "var ") {
				t.Fatalf("typed=%v want=%v fixed=%q", typed, test.wantTyped, fixed)
			}
		})
	}
}

func TestDocumentServiceBoundaryVerifiesDirectoryCaseIdentity(t *testing.T) {
	for _, root := range []string{"/repo", "c:/Repo", "//server/share/Repo"} {
		for _, test := range []struct {
			name          string
			workspace     string
			sameDirectory bool
			nested        bool
		}{
			{name: "distinct directories", workspace: "/APP/pkg"},
			{name: "same directory alias", workspace: "/APP", sameDirectory: true},
			{name: "nested directory alias", workspace: "/APP/pkg", sameDirectory: true, nested: true},
		} {
			t.Run(root+"/"+test.name, func(t *testing.T) {
				const content = "declare const value: number;\nvar result = value as number;\n"
				file := root + "/app/pkg/target.ts"
				fsys := &configBoundaryIdentityFS{FS: &mockFS{}, caseSensitive: false}
				workspace := root + test.workspace
				wantRoot := root
				folders := []*lsproto.WorkspaceFolder{{Uri: lsproto.URI(documentURIFromPath(root))}}
				if test.sameDirectory {
					wantRoot = root + strings.ReplaceAll(test.workspace, "APP", "app")
					if !test.nested {
						folders = nil
					}
					fsys.realPaths = map[string]string{workspace: root + strings.ReplaceAll(test.workspace, "APP", "app")}
				}
				folders = append(folders, &lsproto.WorkspaceFolder{Uri: lsproto.URI(documentURIFromPath(workspace))})
				server := newTestServer()
				server.cwd = root
				server.fs = bundled.WrapFS(hostfs.NewOverlayVFS(fsys, map[string]string{
					root + "/app/tsconfig.json":     `{"files":["pkg/target.ts"]}`,
					root + "/app/pkg/tsconfig.json": `{"files":[]}`,
					root + "/APP/pkg/tsconfig.json": `{"files":[]}`,
					file:                            content,
				}))
				server.initializeParams = &lsproto.InitializeParams{WorkspaceFolders: &lsproto.WorkspaceFoldersOrNull{WorkspaceFolders: &folders}}
				entries := config.RslintConfig{{
					Plugins:         []string{"@typescript-eslint"},
					LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
					Rules:           config.Rules{"no-var": "error", "@typescript-eslint/no-unnecessary-type-assertion": "error"},
				}}
				installJSConfigsForTest(server, map[string]config.RslintConfig{root + "/app": entries})
				if root == "//server/share/Repo" {
					// TypeScript 7.1+ blocks UNC/network paths from compiler loading,
					// so verify boundary resolution directly without running a Program.
					snapshot := server.documentLintSnapshot(documentURIFromPath(file))
					if snapshot.projectPolicy.ServiceRootDirectory != wantRoot {
						t.Fatalf("ServiceRootDirectory = %q, want %q", snapshot.projectPolicy.ServiceRootDirectory, wantRoot)
					}
					return
				}
				assertDocumentServiceBoundaryForTest(t, server, file, wantRoot, !test.nested)
			})
		}
	}
}

func TestDocumentServiceBoundaryUsesNativeDirectoryCaseIdentity(t *testing.T) {
	for _, test := range []struct {
		name          string
		actual        string
		alias         string
		nested        bool
		caseSensitive bool
	}{
		{name: "case alias", actual: "app", alias: "APP"},
		{name: "nested case alias", actual: "app", alias: "APP", nested: true},
		{name: "mixed filesystem policy", actual: "app", alias: "APP", nested: true, caseSensitive: true},
		{name: "unicode alias", actual: "Caf\u00e9", alias: "Cafe\u0301"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			app, alias := root+"/"+test.actual, root+"/"+test.alias
			file := app + "/pkg/target.ts"
			if err := os.MkdirAll(tspath.GetDirectoryPath(file), 0o755); err != nil {
				t.Fatal(err)
			}
			actual, err := os.Stat(app)
			if err != nil {
				t.Fatal(err)
			}
			aliased, err := os.Stat(alias)
			if err != nil || !os.SameFile(actual, aliased) {
				t.Skip("native directory case aliases unavailable")
			}
			for path, text := range map[string]string{
				app + "/tsconfig.json":     `{"files":["pkg/target.ts"]}`,
				app + "/pkg/tsconfig.json": `{"files":[]}`,
				file:                       "declare const value: number;\nvar result = value as number;\n",
			} {
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			server := newTestServer()
			server.cwd = root
			server.fs = bundled.WrapFS(osvfs.FS())
			if test.caseSensitive {
				server.fs = &configBoundaryIdentityFS{FS: server.fs, caseSensitive: true}
			}
			workspace := alias
			wantRoot := app
			var folders []*lsproto.WorkspaceFolder
			if test.nested {
				workspace += "/pkg"
				wantRoot += "/pkg"
				folders = append(folders, &lsproto.WorkspaceFolder{Uri: lsproto.URI(documentURIFromPath(root))})
			}
			folders = append(folders, &lsproto.WorkspaceFolder{Uri: lsproto.URI(documentURIFromPath(workspace))})
			server.initializeParams = &lsproto.InitializeParams{WorkspaceFolders: &lsproto.WorkspaceFoldersOrNull{WorkspaceFolders: &folders}}
			installJSConfigsForTest(server, map[string]config.RslintConfig{app: {{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
				Rules:           config.Rules{"no-var": "error", "@typescript-eslint/no-unnecessary-type-assertion": "error"},
			}}})
			assertDocumentServiceBoundaryForTest(t, server, file, wantRoot, !test.nested)
		})
	}
}

func assertDocumentServiceBoundaryForTest(t *testing.T, server *Server, file, wantRoot string, wantTyped bool) {
	t.Helper()
	content, ok := server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(file))
	if !ok {
		t.Fatal("missing fixture source")
	}
	uri := documentURIFromPath(file)
	snapshot := server.documentLintSnapshot(uri)
	if snapshot.projectPolicyError != nil {
		t.Fatal(snapshot.projectPolicyError)
	}
	if got := snapshot.projectPolicy.ServiceRootDirectory; config.ExactPathID(got) != config.ExactPathID(wantRoot) {
		t.Errorf("service root = %q, want %q", got, wantRoot)
	}
	provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
	generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := runLSPGenerationForTest(context.Background(), generation, release, linter.ArtifactDemand{})
	if err != nil {
		t.Fatal(err)
	}
	var typed bool
	for _, diagnostic := range result.Observation.Native.Diagnostics {
		typed = typed || diagnostic.RuleName == "@typescript-eslint/no-unnecessary-type-assertion"
	}
	fixed := runSpeculativeFixAllForTest(t, server, context.Background(), uri, content, snapshot)
	if typed != wantTyped || strings.Contains(fixed, " as number") == wantTyped || strings.Contains(fixed, "var ") {
		t.Fatalf("typed=%v want=%v fixed=%q", typed, wantTyped, fixed)
	}
}

func TestDocumentProjectPolicyUsesMatchingEntries(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "nested"))
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	entries := config.RslintConfig{
		{LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)}}},
		{Files: []string{"**/*.js"}, LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{
			ProjectService: config.BoolPtr(false), Project: []string{"./missing.json"},
		}}},
	}
	server.jsConfigs = map[string]config.RslintConfig{directory: entries}
	uri := documentURIFromPath(tspath.ResolvePath(directory, "pkg/src/target.ts"))
	snapshot := resolveDocumentLintSnapshotConfig(documentLintSnapshotForTest(server, uri, entries, directory, false, nil), server.fs)
	if snapshot.projectPolicyError != nil || snapshot.projectPolicy.ServiceRootDirectory == "" || len(snapshot.typeScriptConfigPaths) != 0 {
		t.Fatalf("TypeScript policy=%+v paths=%v error=%v", snapshot.projectPolicy, snapshot.typeScriptConfigPaths, snapshot.projectPolicyError)
	}
	jsURI := documentURIFromPath(tspath.ResolvePath(directory, "target.js"))
	jsSnapshot := resolveDocumentLintSnapshotConfig(documentLintSnapshotForTest(server, jsURI, entries, directory, false, nil), server.fs)
	if jsSnapshot.projectPolicyError == nil || !strings.Contains(jsSnapshot.projectPolicyError.Error(), "missing.json") {
		t.Fatalf("matching explicit project error=%v", jsSnapshot.projectPolicyError)
	}
}

func TestDocumentProjectPolicyKeepsProjectOriginAfterMerging(t *testing.T) {
	directory := tspath.NormalizePath(t.TempDir())
	base := "packages/app"
	root := directory
	sharedDirectory := tspath.ResolvePath(directory, "shared")
	for _, test := range []struct {
		name       string
		suffix     config.ConfigEntry
		wantConfig string
	}{
		{name: "unrelated options keep basePath", suffix: config.ConfigEntry{Rules: config.Rules{"no-var": "error"}}, wantConfig: tspath.ResolvePath(directory, "packages/app/tsconfig.json")},
		{name: "later project uses its own origin", suffix: config.ConfigEntry{LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}}}, wantConfig: tspath.ResolvePath(sharedDirectory, "tsconfig.json")},
		{name: "explicit root rebases surviving project", suffix: config.ConfigEntry{LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{TsconfigRootDir: &root}}}, wantConfig: tspath.ResolvePath(directory, "tsconfig.json")},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer()
			server.cwd = directory
			server.fs = &mockFS{files: map[string]bool{test.wantConfig: true}}
			entries := config.RslintConfig{{
				BasePath: &base,
				Files:    []string{"**/*.ts"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{
					Project: config.ProjectPaths{"./tsconfig.json"},
				}},
			}}
			entries = append(entries, config.ConfigWithAuthoredPathBase(config.RslintConfig{test.suffix}, sharedDirectory)...)
			installJSConfigsForTest(server, map[string]config.RslintConfig{directory: entries})
			snapshot := server.documentLintSnapshot(documentURIFromPath(tspath.ResolvePath(directory, "packages/app/source.ts")))
			if snapshot.projectPolicyError != nil || len(snapshot.typeScriptConfigPaths) != 1 || snapshot.typeScriptConfigPaths[0] != test.wantConfig {
				t.Fatalf("project paths = %v, error = %v, want %q", snapshot.typeScriptConfigPaths, snapshot.projectPolicyError, test.wantConfig)
			}
		})
	}
}

func TestDocumentProjectPolicyUsesFlatConfigAndAuthoredBases(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name         string
		options      string
		matched      bool
		restore      bool
		firstProject string
		omitSecond   bool
		wantConfig   string
		gap          bool
		wantError    string
		rootOverride bool
	}{
		{name: "last matching project wins", options: `{}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched service true", options: `{"projectService":true}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched service false", options: `{"projectService":false}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched service null", options: `{"projectService":null}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched root", options: `{"tsconfigRootDir":"."}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched root null", options: `{"tsconfigRootDir":null}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched project false", options: `{"project":false}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched project null", options: `{"project":null}`, wantConfig: "tsconfig.safe.json"},
		{name: "unmatched project", options: `{"project":"./tsconfig.safe.json"}`, omitSecond: true, wantConfig: "tsconfig.unsafe.json"},
		{name: "unmatched project and service", options: `{"projectService":false,"project":"./tsconfig.safe.json"}`, omitSecond: true, wantConfig: "tsconfig.unsafe.json"},
		{name: "unmatched missing project", options: `{"project":"./missing.json"}`, wantConfig: "tsconfig.safe.json"},
		{name: "overridden missing project", options: `{}`, firstProject: "./missing.json", wantConfig: "tsconfig.safe.json"},
		{name: "matched missing project", options: `{"project":"./missing.json"}`, matched: true, wantError: "doesn't exist"},
		{name: "matched service false retains project", options: `{"projectService":false}`, matched: true, wantConfig: "tsconfig.safe.json"},
		{name: "matched root retains project", options: `{}`, matched: true, rootOverride: true, wantConfig: "tsconfig.safe.json"},
		{name: "matched false", options: `{"project":false}`, matched: true, gap: true},
		{name: "matched null", options: `{"project":null}`, matched: true, gap: true},
		{name: "matched empty array clears project", options: `{"project":[]}`, matched: true, gap: true},
		{name: "matched false then restore", options: `{"project":false}`, matched: true, restore: true, wantConfig: "tsconfig.safe.json"},
		{name: "matched null then restore", options: `{"project":null}`, matched: true, restore: true, wantConfig: "tsconfig.safe.json"},
		{name: "literal project in literal directory", options: `{}`, omitSecond: true, wantConfig: "tsconfig.unsafe.json"},
		{name: "glob project in literal directory", options: `{}`, firstProject: "./tsconfig.u*.json", omitSecond: true, wantConfig: "tsconfig.unsafe.json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := tspath.ResolvePath(archive.Materialize(t, "flat-policy"), "pkg[1]")
			fileName := tspath.ResolvePath(directory, "target.ts")
			server := newTestServer()
			server.cwd = directory
			server.fs = bundled.WrapFS(osvfs.FS())
			server.backgroundCtx = context.Background()
			server.defaultLibraryPath = bundled.LibPath().AsString()
			server.initializeParams = &lsproto.InitializeParams{}
			if err := server.handleInitialized(context.Background(), &lsproto.InitializedParams{}); err != nil {
				t.Fatal(err)
			}

			server.lintPrograms = newLintProgramStore(server)
			server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			uri := documentURIFromPath(fileName)
			const content = "export const result = (() => { var output = value.member; return output; })();\n"
			server.documents[uri] = content

			first := test.firstProject
			if first == "" {
				first = "./tsconfig.unsafe.json"
			}
			entries := config.RslintConfig{{
				Plugins: []string{"@typescript-eslint"}, Rules: config.Rules{"no-var": "error", "@typescript-eslint/no-unsafe-member-access": "error"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{first}}},
			}}
			if !test.omitSecond {
				entries = append(entries, config.ConfigEntry{LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.safe.json"}}}})
			}
			var options config.ParserOptions
			if err := json.Unmarshal([]byte(test.options), &options); err != nil {
				t.Fatal(err)
			}
			if test.rootOverride {
				options.TsconfigRootDir = &directory
			}
			selector := "unused.ts"
			if test.matched {
				selector = "target.ts"
			}
			entries = append(entries, config.ConfigEntry{Files: []string{selector}, LanguageOptions: &config.LanguageOptions{ParserOptions: &options}})
			if test.restore {
				entries = append(entries, config.ConfigEntry{LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.safe.json"}}}})
			}
			installJSConfigsForTest(server, map[string]config.RslintConfig{directory: entries})
			snapshot := server.documentLintSnapshot(uri)
			if test.wantError != "" {
				if snapshot.projectPolicyError == nil || !strings.Contains(snapshot.projectPolicyError.Error(), test.wantError) {
					t.Fatalf("expected effective declaration error %q, got %v", test.wantError, snapshot.projectPolicyError)
				}
				return
			}
			if snapshot.projectPolicyError != nil || (len(snapshot.typeScriptConfigPaths) == 0) != test.gap {
				t.Fatalf("target paths=%v error=%v, gap=%v", snapshot.typeScriptConfigPaths, snapshot.projectPolicyError, test.gap)
			}
			for _, speculative := range []bool{false, true} {
				var generation linter.Generation
				var release linter.ReleaseFunc
				var err error
				if speculative {
					generation, release, err = acquireSpeculativeGeneration(context.Background(), content, snapshot,
						server.freezeSpeculativeLintEnvironment(uri, snapshot.target))
				} else {
					provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
					generation, release, err = provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
				}
				if err != nil || len(generation.Native.Programs) != 1 {
					t.Fatalf("speculative=%v: Programs=%d error=%v", speculative, len(generation.Native.Programs), err)
				}
				program := generation.Native.Programs[0]
				if !test.gap && lintProgramLexicalPathID(program.Options().ConfigFilePath.AsString(), server.fs) != lintProgramLexicalPathID(tspath.ResolvePath(directory, test.wantConfig), server.fs) {
					t.Fatalf("speculative=%v: selected %q, want %s", speculative, program.Options().ConfigFilePath, test.wantConfig)
				}
				result, err := runLSPGenerationForTest(context.Background(), generation, release, linter.ArtifactDemand{})
				if err != nil {
					t.Fatal(err)
				}
				counts := make(map[string]int)
				for _, diagnostic := range result.Observation.Native.Diagnostics {
					counts[diagnostic.RuleName]++
				}
				wantUnsafe := 0
				if test.wantConfig == "tsconfig.unsafe.json" {
					wantUnsafe = 1
				}
				if counts["@typescript-eslint/no-unsafe-member-access"] != wantUnsafe || counts["no-var"] != 1 {
					t.Fatalf("speculative=%v: diagnostics=%v, want unsafe=%d and no-var=1", speculative, counts, wantUnsafe)
				}
			}
		})
	}
}

func TestProjectServiceLSPLexicalAliases(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "aliases"))
	realFile := tspath.ResolvePath(directory, "real/file.ts")
	aliasFile := tspath.ResolvePath(directory, "alias/file.ts")
	if err := os.Symlink(realFile, aliasFile); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	server.lintPrograms = newLintProgramStore(server)
	server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	entries := config.RslintConfig{{LanguageOptions: &config.LanguageOptions{
		ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)},
	}}}
	sources := make(map[string]*ast.SourceFile)
	for _, fileName := range []string{aliasFile, realFile, aliasFile, realFile} {
		uri := documentURIFromPath(fileName)
		const content = "export const value = 1;\n"
		server.documents[uri] = content
		snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
		provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
		generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
		if release != nil {
			defer release()
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(generation.Native.Programs) != 1 {
			t.Fatalf("%s: programs=%d", fileName, len(generation.Native.Programs))
		}
		program := generation.Native.Programs[0]
		wantConfig := tspath.ResolvePath(tspath.GetDirectoryPath(fileName), "tsconfig.json")
		if lintProgramLexicalPathID(program.Options().ConfigFilePath.AsString(), server.fs) != lintProgramLexicalPathID(wantConfig, server.fs) {
			t.Fatalf("%s: config=%q, want %q", fileName, program.Options().ConfigFilePath, wantConfig)
		}
		if program.Options().Strict.IsTrue() != (fileName == realFile) {
			t.Fatalf("%s: selected the physical alias's compiler options", fileName)
		}
		source := program.GetSourceFile(fileName)
		if previous := sources[fileName]; previous != nil && previous != source {
			t.Fatalf("%s: unchanged lexical project was rebuilt", fileName)
		}
		sources[fileName] = source
	}
	if sources[aliasFile] == sources[realFile] {
		t.Fatal("lexical alias projects shared one source identity")
	}
}

func TestLintProjectSnapshotsEqualComparesContentMappers(t *testing.T) {
	const root = "/lsp-content-mapper-snapshot"
	const manifest = `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`
	parseWithInclude := func(includeGlob string) (*tsoptions.ParsedCommandLine, vfs.FS) {
		fsys := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tspath.ResolvePath(root, "node_modules/mapper/package.json"): manifest,
			tspath.ResolvePath(root, "tsconfig.json"): `{
				"compilerOptions": {"noLib": true, "module": "esnext", "moduleResolution": "bundler"},
				"contentMappers": [{"package": "mapper", "extensions": [".toml"], "include": ["` + includeGlob + `"]}],
				"include": ["app.ts"]
			}`,
			tspath.ResolvePath(root, "app.ts"): "export const ok = 1;\n",
		})
		project, err := parseStandaloneLintProject(tspath.ResolvePath(root, "tsconfig.json"), fsys, fsys)
		if err != nil {
			t.Fatalf("parseStandaloneLintProject(%q): %v", includeGlob, err)
		}
		return project.commandLine, fsys
	}

	first, fsys := parseWithInclude("config/**/*.toml")
	same, _ := parseWithInclude("config/**/*.toml")
	changed, _ := parseWithInclude("assets/**/*.toml")

	if !lintProjectSnapshotsEqual(first, same, fsys) {
		t.Fatal("identical contentMappers snapshots reported unequal")
	}
	if lintProjectSnapshotsEqual(first, changed, fsys) {
		t.Fatal("changed contentMappers include scope reported equal")
	}
}

func TestStandaloneLintProjectRequestProgramReusesExtendedConfigCache(t *testing.T) {
	rawRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
		rawRoot = resolved
	}
	root := tspath.NormalizePath(rawRoot)
	for rel, content := range map[string]string{
		"tsconfig.base.json": `{"compilerOptions":{"noLib":true,"strict":true}}`,
		"tsconfig.json":      `{"extends":"./tsconfig.base.json","include":["src/**/*.ts"],"references":[{"path":"./ref"}]}`,
		"src/index.ts":       "import { dep } from '../ref/dep';\nexport const out = dep;\n",
		"ref/tsconfig.json":  `{"extends":"../tsconfig.base.json","compilerOptions":{"composite":true},"include":["**/*.ts"]}`,
		"ref/dep.ts":         "export const dep = 1;\n",
	} {
		full := filepath.Join(rawRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseConfigPath := tspath.ResolvePath(root, "tsconfig.base.json")
	rootConfigPath := tspath.ResolvePath(root, "tsconfig.json")
	indexPath := tspath.ResolvePath(root, "src/index.ts")
	countingFS := &configReadCountingFS{
		FS:     bundled.WrapFS(osvfs.FS()),
		target: baseConfigPath,
	}
	tgt := lspConfigTarget(indexPath, root, countingFS)
	request := newStandaloneLintProjectRequestWithFS(tgt, countingFS)
	metadata, err := request.metadata(rootConfigPath)
	if err != nil {
		t.Fatalf("request.metadata: %v", err)
	}
	prog, sf, err := request.program(metadata)
	if err != nil || prog == nil || sf == nil {
		t.Fatalf("request.program: prog=%v sf=%v err=%v", prog, sf, err)
	}
	if countingFS.reads != 1 {
		t.Fatalf("tsconfig.base.json read count = %d, want 1 (shared via request.extendedConfigs)", countingFS.reads)
	}
}

func TestLSPSingleObservationCachedOverlaysKeepResidentOverlayUncached(t *testing.T) {
	rawRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
		rawRoot = resolved
	}
	root := tspath.NormalizePath(rawRoot)
	srcPath := tspath.ResolvePath(root, "src/index.ts")
	if err := os.MkdirAll(filepath.Join(rawRoot, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawRoot, "src/index.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := newTestServer()
	server.cwd = root
	server.fs = bundled.WrapFS(osvfs.FS())
	server.lintPrograms = newLintProgramStore(server)
	uri := documentURIFromPath(srcPath)
	server.documents[uri] = "export const a = 1;\n"
	tgt := lspConfigTarget(srcPath, root, server.fs)

	if editorFS := server.currentEditorOverlayFSForTarget(uri, tgt); !hostfs.HasCachedMetadata(editorFS) {
		t.Fatal("currentEditorOverlayFSForTarget must return a single-observation cached overlay")
	}

	req := server.lintPrograms.request(context.Background(), uri, tgt)
	req.prepareOverlay()
	if hostfs.HasCachedMetadata(req.overlayFS) {
		t.Fatal("resident request.overlayFS must remain uncached so resident state never retains stale Realpath")
	}
	if req.discoveryFS != nil {
		t.Fatal("prepareOverlay must not eagerly construct request.discoveryFS")
	}
	discoveryFS := req.discoveryFilesystem()
	if discoveryFS == nil || !hostfs.HasCachedMetadata(discoveryFS.Inner) {
		t.Fatal("lazy request.discoveryFilesystem() must wrap a cached overlay")
	}
	if req.discoveryFilesystem() != discoveryFS {
		t.Fatal("repeated request.discoveryFilesystem() calls must reuse the same tracker")
	}
}

func TestLSPExplicitProjectDefersUnusedDiscoveryAndFallbackSnapshots(t *testing.T) {
	rawRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
		rawRoot = resolved
	}
	root := tspath.NormalizePath(rawRoot)
	for rel, content := range map[string]string{
		"tsconfig.json":  `{"compilerOptions":{"noLib":true,"strict":true},"include":["src/**/*.ts"]}`,
		"src/index.ts":   "export const a = 1;\n",
		"outside/raw.ts": "export const b = 2;\n",
	} {
		full := filepath.Join(rawRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	server := newTestServer()
	server.cwd = root
	server.fs = bundled.WrapFS(osvfs.FS())
	server.lintPrograms = newLintProgramStore(server)
	server.lintPrograms.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
		return nil
	}

	indexPath := tspath.ResolvePath(root, "src/index.ts")
	indexURI := documentURIFromPath(indexPath)
	server.documents[indexURI] = "export const a = 1;\n"

	outsidePath := tspath.ResolvePath(root, "outside/raw.ts")
	outsideURI := documentURIFromPath(outsidePath)
	server.documents[outsideURI] = "export const b = 2;\n"

	acquire := func(uri lsproto.DocumentUri, entries config.RslintConfig) (*documentGenerationProvider, linter.Generation) {
		t.Helper()
		snapshot := documentLintSnapshotForTest(server, uri, entries, root, false, nil)
		provider := &documentGenerationProvider{server: server, uri: uri, snapshot: snapshot}
		gen, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
		if err != nil {
			t.Fatalf("AcquireGeneration(%s): %v", uri, err)
		}
		if release != nil {
			release()
		}
		return provider, gen
	}

	// 1. Explicit tsconfig: resident metadata + program loading leaves
	// discoveryFS nil and AcquireGeneration leaves sourceOnlyInputs nil.
	explicitReq := server.lintPrograms.request(
		context.Background(),
		indexURI,
		lspConfigTarget(indexPath, root, server.fs),
	)
	meta, ok, err := explicitReq.loadMetadata(tspath.ResolvePath(root, "tsconfig.json"))
	if err != nil || !ok {
		t.Fatalf("explicit loadMetadata: ok=%v err=%v", ok, err)
	}
	if _, sf, err := explicitReq.load(meta); err != nil || sf == nil {
		t.Fatalf("explicit load: sf=%v err=%v", sf, err)
	}
	if explicitReq.discoveryFS != nil {
		t.Fatal("explicit-tsconfig resident request must not allocate discoveryFS")
	}
	explicitReq.finalize()

	explicitEntries := config.RslintConfig{{
		LanguageOptions: &config.LanguageOptions{
			ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}},
		},
	}}
	explicitProvider, gen := acquire(indexURI, explicitEntries)
	if len(gen.Native.Programs) != 1 || !gen.Native.Programs[0].CanProvideProgramDiagnostics() {
		t.Fatalf("explicit tsconfig expected typed resident program, got %+v", gen.Native.Programs)
	}
	if explicitProvider.sourceOnlyInputs != nil {
		t.Fatal("explicit tsconfig AcquireGeneration must not construct source-only fallback tracker")
	}

	// 2. Source-only fallback (no project / ProjectDisabled): constructs the
	// fallback cached overlay lazily when fallback runs.
	sourceOnlyEntries := config.RslintConfig{{
		Rules: config.Rules{"no-debugger": "error"},
	}}
	fallbackProvider, fallbackGen := acquire(outsideURI, sourceOnlyEntries)
	if len(fallbackGen.Native.Programs) != 1 || fallbackGen.Native.Programs[0].CanProvideProgramDiagnostics() {
		t.Fatalf("source-only fallback expected untyped program, got %+v", fallbackGen.Native.Programs)
	}
	if fallbackProvider.sourceOnlyInputs == nil || !hostfs.HasCachedMetadata(fallbackProvider.sourceOnlyInputs.Inner) {
		t.Fatal("source-only fallback must wrap a cached single-observation overlay")
	}

	// 3. Project service: matches configured project cleanly without running
	// fallback while discoveryFilesystem() lazily supplies a cached tracker.
	serviceEntries := config.RslintConfig{{
		LanguageOptions: &config.LanguageOptions{
			ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)},
		},
	}}
	serviceProvider, serviceGen := acquire(indexURI, serviceEntries)
	if len(serviceGen.Native.Programs) != 1 || !serviceGen.Native.Programs[0].CanProvideProgramDiagnostics() {
		t.Fatalf("projectService expected typed resident program, got %+v", serviceGen.Native.Programs)
	}
	if serviceProvider.sourceOnlyInputs != nil {
		t.Fatal("projectService AcquireGeneration must not construct source-only fallback tracker")
	}
}
