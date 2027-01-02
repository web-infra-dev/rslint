package loader

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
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
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func (s *Session) buildProjectsWithOptionsForTest(
	t *testing.T,
	configs map[string]rslintconfig.RslintConfig,
	plan target.Plan,
	scope ProjectScope,
	singleThreaded bool,
) (ProjectSet, error) {
	t.Helper()
	return s.buildProjectsForTest(t, ProjectBuildRequest{
		Configs: configs, Targets: plan, Scope: scope, SingleThreaded: singleThreaded,
	})
}

func (s *Session) buildProjectsForTest(t *testing.T, request ProjectBuildRequest) (ProjectSet, error) {
	t.Helper()
	if len(request.Targets.Files) > 0 && request.Policies == nil {
		pathSpaces := request.Targets.PathSpaces()
		if pathSpaces == nil {
			pathSpaces = rslintconfig.NewPathSpaceSnapshot(request.Configs, s.FS())
		}
		resolver := configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner: request.Configs, DefaultRootDirectory: request.Targets.Files[0].ConfigDirectory,
			FS: s.FS(), PathSpaces: pathSpaces, Catalog: ruleruntime.NewCatalog(),
		})
		var err error
		request.Policies, err = resolver.ProjectPolicies(request.Targets.Files, request.SingleThreaded)
		if err != nil {
			return ProjectSet{}, err
		}
	}
	return s.BuildProjects(request)
}

func TestBuildProjectsOwnsCacheAndPreservesItAcrossBindings(t *testing.T) {
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		for _, singleThreaded := range []bool{true, false} {
			t.Run(strconv.Itoa(int(scope))+"/serial="+strconv.FormatBool(singleThreaded), func(t *testing.T) {
				dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
				config := rslintconfig.RslintConfig{{
					Files: []string{"**/*.ts"},
					LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
						Project: rslintconfig.ProjectPaths{"a/tsconfig.json", "b/tsconfig.json"},
					}},
				}}
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{
					Config: config, ConfigDirectory: dir, FS: fsys,
					Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/src/file.ts"), tspath.ResolvePath(dir, "b/src/file.ts")}, fsys),
				}))
				if err != nil {
					t.Fatal(err)
				}
				session := NewSession(fsys)
				configs := map[string]rslintconfig.RslintConfig{dir: config}
				first, err := session.buildProjectsWithOptionsForTest(t, configs, plan, scope, singleThreaded)
				if err != nil {
					t.Fatal(err)
				}
				if first.Len() != 2 {
					t.Fatalf("got %d configured Programs, want 2", first.Len())
				}
				type key struct{}
				builds := 0
				cached := func(program *lintprogram.Program) *int {
					return lintprogram.Cached(program, key{}, func() *int { builds++; value := builds; return &value })
				}
				answers := []*int{cached(first.Programs()[0]), cached(first.Programs()[1])}
				runtime.GC()
				for _, load := range []struct {
					name string
					bind func(ProjectSet, target.Plan, string, bool) (LoadResult, error)
				}{{"CLI", session.LoadCLI}, {"API", session.LoadAPI}} {
					for range 2 {
						binding, err := load.bind(first, plan, dir, singleThreaded)
						if err != nil {
							t.Fatal(err)
						}
						if len(binding.Programs) != first.Len() {
							t.Fatalf("%s binding changed the configured Program set", load.name)
						}
						for index, program := range binding.Programs {
							if program != first.Programs()[index] || cached(program) != answers[index] {
								t.Fatalf("%s binding replaced Program %d or its cached answer", load.name, index)
							}
						}
					}
				}
				second, err := session.buildProjectsWithOptionsForTest(t, configs, plan, scope, singleThreaded)
				if err != nil {
					t.Fatal(err)
				}
				if second.Len() != first.Len() {
					t.Fatal("rebuilding the same Session changed the configured Program count")
				}
				for index, program := range second.Programs() {
					if program == first.Programs()[index] || second.compilerPrograms[index] == first.compilerPrograms[index] || cached(program) == answers[index] {
						t.Fatalf("a new build reused Program %d or its derived cache", index)
					}
					if cached(first.Programs()[index]) != answers[index] {
						t.Fatalf("a new build displaced the first Program's answer %d", index)
					}
				}
				if builds != 4 {
					t.Fatalf("built %d cached answers, want one per Program in each set", builds)
				}

				// Session keeps the initial raw Programs for parse-cache retention.
				// That bookkeeping must not retain the facades' derived caches.
				raw := first.compilerPrograms[0]
				facade := weak.Make(first.Programs()[0])
				type lifetimeKey struct{}
				payload := weak.Make(lintprogram.Cached(first.Programs()[0], lifetimeKey{}, func() *[128]byte { return &[128]byte{} }))
				first, second = ProjectSet{}, ProjectSet{}
				collected := false
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					runtime.GC()
					if facade.Value() == nil && payload.Value() == nil {
						collected = true
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				runtime.KeepAlive(raw)
				runtime.KeepAlive(session)
				if !collected {
					t.Fatal("loader retained a derived cache after its complete facade set was discarded")
				}
			})
		}
	}
}

func TestSessionReleaseBuildCachePreservesSnapshotsAndReuse(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(dir, "source.ts")
	original := `export const value: number = "wrong";`
	replacement := `export const value: number = 1;`
	writeProgramTestFiles(t, dir, map[string]string{
		"source.ts": original, "tsconfig.json": `{"files":["source.ts"]}`,
	})
	fsys := bundled.WrapFS(osvfs.FS())
	session := NewSession(fsys)
	request := ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig.json")}, Scope: AllDeclared, SingleThreaded: true}
	load := func() *lintprogram.Program {
		t.Helper()
		set, err := session.BuildProjects(request)
		if err != nil {
			t.Fatal(err)
		}
		binding, err := session.LoadCLI(set, target.Plan{Files: []target.File{testLintTarget(fsys, dir, path)}}, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		return binding.Programs[0]
	}
	first := load()
	source := first.GetSourceFile(path)
	if err := os.WriteFile(path, []byte(replacement), 0o644); err != nil {
		t.Fatal(err)
	}
	session.ReleaseBuildCache()
	second := load()
	if second.GetSourceFile(path) == source || second.GetSourceFile(path).Text() != original {
		t.Fatal("releasing AST reuse must allow a fresh parse without invalidating frozen source text")
	}
	if first.GetSourceFile(path) != source || source.Text() != original {
		t.Fatal("releasing construction references invalidated a published Program")
	}
	session.InvalidateSourceSnapshots()
	third := load()
	if third.GetSourceFile(path).Text() != replacement || source.Text() != original {
		t.Fatal("Session reuse did not separate the new source generation from published sources")
	}
	for _, prog := range []*lintprogram.Program{first, second} {
		found := false
		for _, diagnostic := range prog.NoEmitDiagnostics(context.Background()) {
			found = found || diagnostic.Code() == 2322
		}
		if !found {
			t.Fatal("published Program lost its type-check capability after cache release and Session reuse")
		}
	}
}

func TestSessionReleaseBuildCachePreservesPublishedProgramRealpath(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previousGOMAXPROCS)
	})

	t.Run("uncached", func(t *testing.T) {
		verifyProgramGenerationPaths(t, bundled.WrapFS(osvfs.FS()), false)
	})
	t.Run("cached disk", func(t *testing.T) {
		verifyProgramGenerationPaths(t, projectfs.NewCachedDiskFS(), false)
	})
	t.Run("serial cached disk", func(t *testing.T) {
		verifyProgramGenerationPaths(t, projectfs.NewCachedDiskFS(), true)
	})
	t.Run("cached disk without compiler metadata", func(t *testing.T) {
		t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
		verifyProgramGenerationPaths(t, projectfs.NewCachedDiskFS(), true)
	})
	t.Run("overlay and frozen IO", func(t *testing.T) {
		frozen, err := WithFrozenIO(projectfs.NewCachedDiskFS(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		verifyProgramGenerationPaths(t, hostfs.NewOverlayVFS(frozen, nil), false)
	})
}

func verifyProgramGenerationPaths(t *testing.T, disk vfs.FS, serial bool) {
	t.Helper()
	root := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, root, map[string]string{
		"a.json":    `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json":    `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"a.ts":      `import { value } from "./linked/dep"; export { value };`,
		"b.ts":      "export const b = 1;",
		"v1/dep.ts": sourcebom.BOM + "export const value = 1;",
		"v2/dep.ts": "export const value = 2;",
	})
	linked := filepath.FromSlash(tspath.ResolvePath(root, "linked"))
	v1Dir := filepath.FromSlash(tspath.ResolvePath(root, "v1"))
	v2Dir := filepath.FromSlash(tspath.ResolvePath(root, "v2"))
	if err := os.Symlink(v1Dir, linked); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	session := NewSession(disk)
	request := ProjectBuildRequest{
		Configs:        map[string]rslintconfig.RslintConfig{root: projectConfig("./a.json", "./b.json")},
		Scope:          AllDeclared,
		SingleThreaded: serial,
	}
	set, err := session.BuildProjects(request)
	if err != nil || set.Len() != 2 {
		t.Fatalf("initial Programs = %d, err = %v", set.Len(), err)
	}
	program := set.Programs()[0]
	ref := tspath.ResolvePath(root, "linked/dep.ts")
	source := program.GetSourceFile(ref)
	if source == nil || source.Text() != "export const value = 1;" {
		t.Fatal("initial Program is missing its v1 dependency")
	}
	path := tspath.RootedPathFromAbsolute(ref)
	original := program.FS().Realpath(path)
	wantV1 := disk.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "v1/dep.ts")))
	wantV2 := disk.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "v2/dep.ts")))
	if original != wantV1 {
		t.Fatalf("initial Realpath = %s, want %s", original, wantV1)
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v2Dir, linked); err != nil {
		t.Fatal(err)
	}
	if got := program.FS().Realpath(path); got != original {
		t.Fatalf("Realpath before release already changed to %s", got)
	}

	session.ReleaseBuildCache()
	if got := program.FS().Realpath(path); got != original {
		t.Fatalf("published Program still has source %q but Realpath changed to %s after ReleaseBuildCache", source.Text(), got)
	}

	// Advancing the Session's source generation rotates resolved paths for new
	// builds without mutating the already-published Program's path observations.
	session.InvalidateSourceSnapshots()
	if got := program.FS().Realpath(path); got != original {
		t.Fatalf("InvalidateSourceSnapshots mutated published Program Realpath from %s to %s while source is still %q", original, got, source.Text())
	}
	rebuilt, err := session.BuildProjects(request)
	if err != nil || rebuilt.Len() != 2 {
		t.Fatalf("rebuilt Programs = %d, err = %v", rebuilt.Len(), err)
	}
	if got := program.FS().Realpath(path); got != original {
		t.Fatalf("rebuilding Session mutated earlier published Program Realpath from %s to %s", original, got)
	}
	rebuiltProgram := rebuilt.Programs()[0]
	if _, tracked := disk.(sourcebom.BOMSource); tracked {
		before, oldErr := sourcebom.ReadSourceBOM(program.FS(), ref)
		after, newErr := sourcebom.ReadSourceBOM(rebuiltProgram.FS(), ref)
		if !before || after || oldErr != nil || newErr != nil {
			t.Fatalf("BOM observations crossed source generations: v1=(%t,%v) v2=(%t,%v)", before, oldErr, after, newErr)
		}
	}
	if got := rebuiltProgram.GetSourceFile(ref); got == nil || got.Text() != "export const value = 2;" {
		t.Fatalf("rebuilt Program did not read v2 dependency: %v", got)
	}
	if got := rebuiltProgram.FS().Realpath(path); got != wantV2 {
		t.Fatalf("rebuilt Program Realpath = %s, want %s", got, wantV2)
	}
}

func TestSessionWithOverlayReusesServiceConfiguration(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	fs := bundled.WrapFS(osvfs.FS())
	a := testLintTarget(fs, root, tspath.ResolvePath(root, "a/src/file.ts"))
	b := testLintTarget(fs, root, tspath.ResolvePath(root, "b/src/file.ts"))
	req := ProjectBuildRequest{
		Targets: target.Plan{Files: []target.File{a, b}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{
			a: {ServiceRootDirectory: root},
			b: {ServiceRootDirectory: root},
		},
		Scope: ActiveOwners, SingleThreaded: true,
	}
	load := func(session *Session) *lintprogram.Program {
		t.Helper()
		set, err := session.BuildProjects(req)
		if err != nil || set.Len() != 2 {
			t.Fatalf("expected two service projects, got %d, err=%v", set.Len(), err)
		}
		for _, p := range set.Programs() {
			if p.GetSourceFile(b.Path) != nil {
				return p
			}
		}
		t.Fatal("missing unchanged project")
		return nil
	}
	session := NewSession(fs)
	session.EnableASTReuse()
	first := load(session)
	overlay := hostfs.NewTypedOverlayVFS(fs, map[string]string{a.Path: "export const selected = 2;"})
	second := load(session.WithOverlay(overlay))
	if first.ProjectKey() == (lintprogram.ProjectKey{}) || first.ProjectKey() != second.ProjectKey() ||
		first.GetSourceFile(b.Path) != second.GetSourceFile(b.Path) {
		t.Fatal("editing a different project invalidated the unchanged service project's inputs")
	}
}

func TestSessionWithOverlayReusesRejectedServiceSelection(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	fs := bundled.WrapFS(osvfs.FS())
	file := testLintTarget(fs, root, tspath.ResolvePath(root, "outside/file.ts"))
	req := ProjectBuildRequest{
		Targets:  target.Plan{Files: []target.File{file}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ServiceRootDirectory: root}},
		Scope:    ActiveOwners, SingleThreaded: true,
	}
	s := NewSession(fs)
	s.EnableASTReuse()
	if set, err := s.BuildProjects(req); err != nil || set.Len() != 0 {
		t.Fatalf("initial projects %d, err=%v", set.Len(), err)
	}
	edit := hostfs.NewTypedOverlayVFS(fs, map[string]string{file.Path: "export {};"})
	if s.WithOverlay(edit).takePlannedFallback(req) == nil {
		t.Fatal("unchanged service exclusion should be reusable")
	}
	cfg := hostfs.NewTypedOverlayVFS(fs, map[string]string{tspath.ResolvePath(root, "tsconfig.json"): `{"files":["outside/file.ts"]}`})
	if set, err := s.WithOverlay(cfg).BuildProjects(req); err != nil || set.Len() != 1 {
		t.Fatalf("updated service selection %d, err=%v", set.Len(), err)
	}
}

func TestBuildProjectsSeparatesProjectPolicies(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := rslintconfig.RslintConfig{
		{Files: []string{"**/*.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}}},
		{Files: []string{"b/**"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), Project: rslintconfig.ProjectPaths{"b/custom.json"}}}},
		{Files: []string{"**/disabled.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), ProjectDisabled: true}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	session := NewSession(fsys)
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{dir + "/a/src/file.ts", dir + "/a/src/disabled.ts", dir + "/b/src/file.ts"}, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, Targeted, true)
	if err != nil {
		t.Fatal(err)
	}
	if projects.Len() != 2 {
		t.Fatalf("expected two owning projects, got %d", projects.Len())
	}
	binding, err := session.LoadAPI(projects, plan, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(binding.Programs) != 3 {
		t.Fatalf("disabled target must get its own source-only Program: %d", len(binding.Programs))
	}
	for index, sources := range binding.TargetsByProgram {
		if len(sources) != 1 {
			t.Fatalf("exact target scope changed: %v", binding.TargetsByProgram)
		}
		if strings.HasSuffix(sources[0], "/disabled.ts") {
			if index < projects.Len() {
				t.Fatal("disabled target borrowed a configured Program")
			}
			continue
		}
		program := projects.compilerPrograms[index]
		wantConfig := dir + "/a/tsconfig.json"
		if strings.Contains(sources[0], "/b/") {
			wantConfig = dir + "/b/custom.json"
		} else if len(program.CommandLine().FileNames()) != 3 {
			t.Fatal("single-target lint truncated the owning project's roots")
		}
		if program.Options().ConfigFilePath.AsString() != wantConfig || !program.Options().Strict.IsTrue() {
			t.Fatalf("wrong project/options: %+v", program.Options())
		}
	}
}

func TestBuildProjectsKeepsServiceGapsSourceOnly(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := rslintconfig.RslintConfig{
		{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}}},
		{Files: []string{"b/**"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), Project: rslintconfig.ProjectPaths{"gap-overlap.json"}}}},
	}
	files := []string{tspath.ResolvePath(dir, "b/src/file.ts"), tspath.ResolvePath(dir, "a/src/file.ts")}
	for _, extension := range []string{"ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs"} {
		files = append(files, tspath.ResolvePath(dir, "outside/file."+extension))
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		for _, mode := range []string{"cli", "api"} {
			t.Run(strconv.Itoa(int(scope))+"/"+mode, func(t *testing.T) {
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				session := NewSession(fsys)
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities(files, fsys)}))
				if err != nil {
					t.Fatal(err)
				}
				projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
				if err != nil || projects.Len() != 2 {
					t.Fatalf("owning projects = %d, error = %v", projects.Len(), err)
				}
				// The explicit target's complete Program also contains the gaps.
				// Those files must retain their own service policy's miss.
				var overlap bool
				for _, program := range projects.compilerPrograms {
					overlap = overlap || program.GetSourceFile(tspath.RootedFilePathFromAbsolute(files[2])) != nil
				}
				if !overlap {
					t.Fatal("fixture did not create overlapping project membership")
				}
				load := session.LoadAPI
				if mode == "cli" {
					load = session.LoadCLI
				}
				binding, err := load(projects, plan, dir, true)
				if err != nil {
					t.Fatal(err)
				}
				seen := make(map[string]int)
				for index, sources := range binding.TargetsByProgram {
					program := binding.Programs[index]
					for _, source := range sources {
						seen[source]++
						file := program.GetSourceFile(source)
						wantTypes := !strings.Contains(source, "/outside/")
						if file == nil || program.CanProvideTypeChecker(file) != wantTypes {
							t.Fatalf("%s: wrong checker capability, want types=%v", source, wantTypes)
						}
					}
				}
				if len(seen) != len(files) {
					t.Fatalf("target scope changed: %v", seen)
				}
				for _, file := range files {
					if seen[file] != 1 {
						t.Fatalf("%s linted %d times", file, seen[file])
					}
				}
			})
		}
	}
}

type serviceBoundaryFS struct {
	vfs.FS
	mu    sync.Mutex
	reads map[string]int
	dirs  map[string]int
}

func (fsys *serviceBoundaryFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	fsys.mu.Lock()
	fsys.reads[path.AsString()]++
	fsys.mu.Unlock()
	return fsys.FS.ReadFile(path)
}

func (fsys *serviceBoundaryFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	fsys.mu.Lock()
	fsys.dirs[path.AsString()]++
	fsys.mu.Unlock()
	return fsys.FS.GetAccessibleEntries(path)
}

func TestBuildProjectsServiceInvocationBoundary(t *testing.T) {
	for _, scope := range []ProjectScope{ActiveOwners, Targeted, AllDeclared} {
		for _, explicitRoot := range []bool{false, true} {
			t.Run(fmt.Sprintf("scope=%d/explicitRoot=%v", scope, explicitRoot), func(t *testing.T) {
				root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service_boundary.txtar").Materialize(t, ""))
				cwd := tspath.ResolvePath(root, "packages/pkg")
				options := &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}
				if explicitRoot {
					options.TsconfigRootDir = &root
				}
				entries := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: options}}}
				fsys := &serviceBoundaryFS{FS: bundled.WrapFS(osvfs.FS()), reads: make(map[string]int), dirs: make(map[string]int)}
				files := []string{cwd + "/src/main.ts", cwd + "/src/__tests__/main.test.ts", cwd + "/.storybook/main.ts"}
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{
					Config: entries, ConfigDirectory: root, ScanRoot: cwd, FS: fsys,
					Files: rslintconfig.ResolveFileIdentities(files, fsys),
				}))
				if err != nil || len(plan.Files) != len(files) {
					t.Fatalf("targets=%v error=%v", plan.Files, err)
				}
				resolver := configLint.NewResolver(configLint.ResolverOptions{
					Config: entries, ConfigDirectory: root, DefaultRootDirectory: cwd,
					FS: fsys, PathSpaces: plan.PathSpaces(), GitPolicy: plan.GitPolicy(), Catalog: ruleruntime.NewCatalog(),
				})
				policies, err := resolver.ProjectPolicies(plan.Files, true)
				if err != nil {
					t.Fatal(err)
				}
				session := NewSession(fsys)
				projects, err := session.BuildProjects(ProjectBuildRequest{
					Configs: map[string]rslintconfig.RslintConfig{root: entries}, Targets: plan,
					Policies: policies, Scope: scope, SingleThreaded: true,
				})
				wantPrograms := 1
				if explicitRoot {
					wantPrograms = 2
				}
				if err != nil || projects.Len() != wantPrograms {
					t.Fatalf("Programs=%d want=%d error=%v", projects.Len(), wantPrograms, err)
				}
				for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadCLI, session.LoadAPI} {
					binding, err := load(projects, plan, root, true)
					if err != nil {
						t.Fatal(err)
					}
					seen := make(map[string]int)
					for index, sources := range binding.TargetsByProgram {
						program := binding.Programs[index]
						for _, path := range sources {
							seen[path]++
							wantTypes := path == files[0] || explicitRoot && path == files[1]
							if file := program.GetSourceFile(path); file == nil || program.CanProvideTypeChecker(file) != wantTypes {
								t.Fatalf("%s: expected types=%v", path, wantTypes)
							}
						}
					}
					for _, file := range files {
						if seen[file] != 1 {
							t.Fatalf("target %s bound %d times", file, seen[file])
						}
					}
				}
				if !explicitRoot {
					if fsys.reads[root+"/tsconfig.json"] != 0 {
						t.Fatal("invocation boundary parsed the ancestor tsconfig")
					}
					for _, counts := range []map[string]int{fsys.reads, fsys.dirs} {
						for path, count := range counts {
							if count > 0 && strings.HasPrefix(path, root+"/packages/other") {
								t.Fatalf("invocation boundary read unrelated input %s", path)
							}
						}
					}
				}
			})
		}
	}
}

func TestBuildProjectsKeepsProgramModesSeparate(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service_modes.txtar")
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		for _, output := range []string{"stale", "missing"} {
			for _, mode := range []string{"explicit", "mixed", "service"} {
				t.Run(strconv.Itoa(int(scope))+"/"+output+"/"+mode, func(t *testing.T) {
					dir := tspath.NormalizePath(archive.Materialize(t, ""))
					if output == "missing" {
						if err := os.Remove(tspath.ResolvePath(dir, "dist/value.d.ts")); err != nil {
							t.Fatal(err)
						}
					}
					var config rslintconfig.RslintConfig
					files := []string{tspath.ResolvePath(dir, "a.ts"), tspath.ResolvePath(dir, "b.ts")}
					serviceForFile := []bool{mode == "service", mode != "explicit"}
					for index, name := range []string{"a.ts", "b.ts"} {
						options := &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(serviceForFile[index])}
						if !serviceForFile[index] {
							options.Project = rslintconfig.ProjectPaths{"tsconfig.json"}
						}
						config = append(config, rslintconfig.ConfigEntry{
							Files: []string{name}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: options},
						})
					}
					fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
					plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities(files, fsys)}))
					if err != nil {
						t.Fatal(err)
					}
					session := NewSession(fsys)
					projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
					if err != nil {
						t.Fatal(err)
					}
					wantPrograms := 1
					if mode == "mixed" {
						wantPrograms = 2
					}
					if projects.Len() != wantPrograms {
						t.Fatalf("got %d Programs for one tsconfig, want %d", projects.Len(), wantPrograms)
					}
					binding, err := session.LoadAPI(projects, plan, dir, true)
					if err != nil {
						t.Fatal(err)
					}
					programForFile := make(map[string]*compiler.Program)
					for index, sources := range binding.TargetsByProgram {
						program := projects.compilerPrograms[index]
						if program.Options().ConfigFilePath.AsString() != tspath.ResolvePath(dir, "tsconfig.json") || len(program.CommandLine().FileNames()) != 3 {
							t.Fatal("selected project lost its config identity or complete roots")
						}
						for _, file := range sources {
							if programForFile[file] != nil {
								t.Fatalf("target %s was bound twice", file)
							}
							programForFile[file] = program
						}
						if program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "c.ts"))) == nil {
							t.Fatal("sibling outside lint targets must remain in the type context")
						}
					}
					if len(programForFile) != 2 {
						t.Fatalf("expected only the two requested lint targets, got %v", programForFile)
					}
					for index, file := range files {
						program := programForFile[file]
						if program == nil {
							t.Fatalf("target %s has no Program", file)
						}
						usesSource := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "lib/value.ts"))) != nil
						usesDeclaration := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "dist/value.d.ts"))) != nil
						if usesSource != serviceForFile[index] || usesDeclaration != (!serviceForFile[index] && output == "stale") {
							t.Fatalf("target %s borrowed the wrong reference context: source=%v, declaration=%v", file, usesSource, usesDeclaration)
						}
						var codes []int
						for _, diagnostic := range program.GetSemanticDiagnostics(context.Background(), program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file))) {
							codes = append(codes, int(diagnostic.Code()))
						}
						var wantCodes []int
						if serviceForFile[index] {
							wantCodes = []int{2322}
						} else if output == "missing" {
							wantCodes = []int{6305}
						}
						if !slices.Equal(codes, wantCodes) {
							t.Fatalf("target %s: semantic codes = %v, want %v", file, codes, wantCodes)
						}
					}
				})
			}
		}
	}
}

func TestBuildProjectsValidatesServiceSourcesBeforePublishing(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service_modes.txtar")
	for _, test := range []struct {
		name, fixture, file string
		wantProjects        int
		wantError           bool
	}{
		{name: "configured root", file: "a.ts", wantProjects: 1},
		{name: "selected source absent", fixture: "disabled-source-redirect", file: "target.ts", wantError: true},
		{name: "no configured owner", fixture: "no-config", file: "target.ts"},
	} {
		for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
			t.Run(test.name+"/"+strconv.Itoa(int(scope)), func(t *testing.T) {
				dir := tspath.NormalizePath(archive.Materialize(t, test.fixture))
				file := tspath.ResolvePath(dir, test.file)
				config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
					ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)},
				}}}
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{file}, fsys)}))
				if err != nil || len(plan.Files) != 1 {
					t.Fatalf("target selection: files=%v, error=%v", plan.Files, err)
				}
				session := NewSession(fsys)
				projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
				if test.wantError {
					// AllDeclared may be consumed without LoadCLI/LoadAPI by
					// --type-check-only, so construction must report this failure.
					if err == nil || !strings.Contains(err.Error(), "was absent") || !strings.Contains(err.Error(), file) {
						t.Fatalf("selected source failure became a published project/gap: projects=%d, error=%v", projects.Len(), err)
					}
					return
				}
				if err != nil || projects.Len() != test.wantProjects {
					t.Fatalf("project construction: projects=%d, error=%v; want %d", projects.Len(), err, test.wantProjects)
				}
				binding, err := session.LoadAPI(projects, plan, dir, true)
				if err != nil {
					t.Fatal(err)
				}
				if len(binding.Programs) != 1 || len(binding.TargetsByProgram) != 1 || !slices.Equal(binding.TargetsByProgram[0], []string{file}) {
					t.Fatalf("target binding changed: %v", binding.TargetsByProgram)
				}
				program := binding.Programs[0]
				source := program.GetSourceFile(file)
				if source == nil || program.CanProvideTypeChecker(source) != (test.wantProjects != 0) {
					t.Fatalf("wrong source/type capability for %s", file)
				}
				if test.wantProjects == 0 && (!program.Options().NoResolve.IsTrue() || !program.Options().NoLib.IsTrue()) {
					t.Fatal("unowned target did not use the existing source-only gap Program")
				}
			})
		}
	}
}

func TestBuildProjectsScopesInactiveOwners(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	configs := map[string]rslintconfig.RslintConfig{
		dir + "/a": {{Files: []string{"src/**/*.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}}}},
		dir + "/b": {{Ignores: []string{"**"}}, {LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"custom.json"}}}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{ConfigMap: configs, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{dir + "/a/src/file.ts"}, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
			projects, err := NewSession(fsys).buildProjectsWithOptionsForTest(t, configs, plan, scope, true)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if scope == AllDeclared {
				want = 2
			}
			if projects.Len() != want {
				t.Fatalf("scope %d built %d Programs, want %d", scope, projects.Len(), want)
			}
			if !containsTSDiagnostic(collectProgramTypeDiagnostics(t, projects.Programs()), "TS2322") {
				t.Fatal("complete selected projects must retain sibling type errors")
			}
		})
	}
}

func TestBuildProjectsSkipsOwnersWithoutTargets(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	for _, reset := range []string{"false", "null"} {
		for _, withActiveOwner := range []bool{false, true} {
			t.Run(reset+"/active-owner="+strconv.FormatBool(withActiveOwner), func(t *testing.T) {
				projectOwner := tspath.ResolvePath(dir, "b")
				otherOwner := tspath.ResolvePath(dir, "a")
				var override rslintconfig.RslintConfig
				if err := json.Unmarshal([]byte(`[{"languageOptions":{"parserOptions":{"projectService":`+reset+`}}}]`), &override); err != nil {
					t.Fatal(err)
				}
				config := rslintconfig.RslintConfig{{Ignores: []string{"**"}}}
				config = append(config, rslintconfig.ConfigWithAuthoredPathBase(rslintconfig.RslintConfig{{
					LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
						ProjectService: rslintconfig.BoolPtr(true), Project: rslintconfig.ProjectPaths{"missing.json"},
					}},
				}}, projectOwner)...)
				config = append(config, rslintconfig.ConfigWithAuthoredPathBase(override, otherOwner)...)
				configs := map[string]rslintconfig.RslintConfig{projectOwner: config}
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				request := target.Request{ConfigMap: configs, ConfigDirectory: dir, FS: fsys, Directories: rslintconfig.ResolveDirectoryIdentities([]string{projectOwner}, fsys)}
				wantPrograms := 0
				if withActiveOwner {
					configs[otherOwner] = rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
						ProjectService: rslintconfig.BoolPtr(true),
					}}}}
					request.Files = rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(otherOwner, "src/file.ts")}, fsys)
					wantPrograms++
				}
				plan, err := target.Resolve(withGitPolicyForTest(request))
				if err != nil {
					t.Fatal(err)
				}
				if len(plan.Files) != wantPrograms {
					t.Fatalf("inactive owner selected lint targets: %+v", plan.Files)
				}
				projects, err := NewSession(fsys).buildProjectsWithOptionsForTest(t, configs, plan, Targeted, true)
				if err != nil {
					t.Fatal(err)
				}
				if projects.Len() != wantPrograms {
					t.Fatalf("unselected declarations created Programs: %d", projects.Len())
				}
				foundProject := false
				for _, program := range projects.compilerPrograms {
					foundProject = foundProject || program.Options().ConfigFilePath.AsString() == tspath.ResolvePath(projectOwner, "missing.json")
				}
				if foundProject {
					t.Fatal("an owner without targets loaded its project declaration")
				}
			})
		}
	}
}

func TestBuildProjectsKeepsEffectiveCandidatesSeparateFromTypeCheckScope(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := rslintconfig.RslintConfig{
		{Files: []string{"**/*.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false)}}},
		{Files: []string{"b/**"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a/tsconfig.json", "b/custom.json"}}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	files := []string{dir + "/a/src/file.ts", dir + "/b/src/file.ts"}
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities(files, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
			session := NewSession(fsys)
			projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
			wantProjects := 1
			if scope == AllDeclared {
				wantProjects = 2
			}
			if err != nil || projects.Len() != wantProjects {
				t.Fatalf("projects=%d, want %d; error=%v", projects.Len(), wantProjects, err)
			}
			for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadCLI, session.LoadAPI} {
				binding, err := load(projects, plan, dir, true)
				if err != nil {
					t.Fatal(err)
				}
				seen := 0
				for index, boundFiles := range binding.TargetsByProgram {
					for _, file := range boundFiles {
						seen++
						typed := index < projects.Len()
						if typed != (file == files[1]) {
							t.Fatalf("target %s borrowed an inapplicable project: %v", file, binding.TargetsByProgram)
						}
					}
				}
				if seen != len(files) {
					t.Fatalf("project selection changed lint targets: %v", binding.TargetsByProgram)
				}
			}
		})
	}
}

func TestBuildProjectsDeduplicatesExplicitProjectsAcrossOwners(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	legacy := rslintconfig.RslintConfig{{Files: []string{"**/*.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"../shared.json"}}}}}
	configs := map[string]rslintconfig.RslintConfig{
		tspath.ResolvePath(dir, "a"):       legacy,
		tspath.ResolvePath(dir, "b"):       legacy,
		tspath.ResolvePath(dir, "service"): {{Files: []string{"**/*.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{
		ConfigMap: configs, ConfigDirectory: dir, FS: fsys,
		Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/src/file.ts"), tspath.ResolvePath(dir, "b/src/file.ts"), tspath.ResolvePath(dir, "service/file.ts")}, fsys),
	}))
	if err != nil {
		t.Fatal(err)
	}
	session := NewSession(fsys)
	projects, err := session.buildProjectsWithOptionsForTest(t, configs, plan, Targeted, false)
	if err != nil {
		t.Fatal(err)
	}
	if projects.Len() != 2 {
		t.Fatalf("duplicated the shared explicit project: %d", projects.Len())
	}
	binding, err := session.LoadAPI(projects, plan, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(binding.Programs) != 2 || len(binding.TargetsByProgram[0])+len(binding.TargetsByProgram[1]) != 3 {
		t.Fatalf("shared projects lost config ownership: %v", binding.TargetsByProgram)
	}
}

func TestBuildProjectPlanReusesCandidatesAcrossRuleConfigs(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	for _, separateRules := range []bool{false, true} {
		t.Run(strconv.FormatBool(separateRules), func(t *testing.T) {
			config := projectConfig("a/tsconfig*.json")
			if separateRules {
				config = append(config, rslintconfig.ConfigEntry{
					Files: []string{"**/disabled.ts"}, Rules: rslintconfig.Rules{"no-debugger": "error"},
				})
			}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{
				Config: config, ConfigDirectory: dir, FS: fsys,
				Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/src/file.ts"), tspath.ResolvePath(dir, "a/src/disabled.ts")}, fsys),
			}))
			if err != nil {
				t.Fatal(err)
			}
			resolver := configLint.NewResolver(configLint.ResolverOptions{
				Config: config, ConfigDirectory: dir, FS: fsys, PathSpaces: plan.PathSpaces(),
				GitPolicy: plan.GitPolicy(), Catalog: ruleruntime.NewCatalog(),
			})
			policies, err := resolver.ProjectPolicies(plan.Files, false)
			if err != nil {
				t.Fatal(err)
			}
			counting := &projectGlobCountingFS{FS: fsys}
			projects := buildProjectPlan(ProjectBuildRequest{Targets: plan, Policies: policies, Scope: Targeted}, counting)
			if projects.terminalErr != nil || len(projects.specs) != 1 {
				t.Fatalf("project plan: count=%d, error=%v", len(projects.specs), projects.terminalErr)
			}
			if counting.calls != 1 {
				t.Errorf("expanded one declaration %d times across rule configs, want 1", counting.calls)
			}
			groups := groupTargetsByProjects(plan.Files, projects.targetProjects, func(string) []int {
				t.Fatal("effective candidates must not fall back to owner declarations")
				return nil
			})
			if len(groups) != 1 || len(groups[0].targetIndexes) != 2 {
				t.Fatalf("one project request split into target groups: %+v", groups)
			}
		})
	}
}

type projectGlobCountingFS struct {
	vfs.FS
	calls int
}

func (fsys *projectGlobCountingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	fsys.calls++
	return fsys.FS.DirectoryExists(path)
}

func TestBuildProjectPlanKeepsProjectPathContextsSeparate(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	patterns := rslintconfig.ProjectPaths{"tsconfig*.json"}
	base := tspath.ResolvePath(dir, "a")
	otherBase := tspath.ResolvePath(dir, "b")
	first := rslintconfig.ProjectPolicy{ExplicitProject: &rslintconfig.ProjectDeclaration{Patterns: patterns, BaseDirectory: base}}
	longerPatterns := rslintconfig.ProjectPaths{"a/tsconfig.json", "b/tsconfig.json"}
	for _, test := range []struct {
		name          string
		first, second rslintconfig.ProjectPolicy
		wantSecond    []string
	}{
		{
			name: "authored base", first: first,
			second:     rslintconfig.ProjectPolicy{ExplicitProject: &rslintconfig.ProjectDeclaration{Patterns: patterns, BaseDirectory: otherBase}},
			wantSecond: []string{tspath.ResolvePath(otherBase, "tsconfig.json")},
		},
		{
			name: "root override", first: first,
			second:     rslintconfig.ProjectPolicy{ExplicitProject: first.ExplicitProject, TSConfigRootDirOverride: otherBase},
			wantSecond: []string{tspath.ResolvePath(otherBase, "tsconfig.json")},
		},
		{
			name: "disabled", first: first,
			second: rslintconfig.ProjectPolicy{ExplicitProject: first.ExplicitProject, ProjectDisabled: true},
		},
		{
			name:       "shared patterns with different lengths",
			first:      rslintconfig.ProjectPolicy{ExplicitProject: &rslintconfig.ProjectDeclaration{Patterns: longerPatterns[:1], BaseDirectory: dir}},
			second:     rslintconfig.ProjectPolicy{ExplicitProject: &rslintconfig.ProjectDeclaration{Patterns: longerPatterns, BaseDirectory: dir}},
			wantSecond: []string{tspath.ResolvePath(base, "tsconfig.json"), tspath.ResolvePath(otherBase, "tsconfig.json")},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := []target.File{
				testLintTarget(fsys, dir, tspath.ResolvePath(base, "src/file.ts")),
				testLintTarget(fsys, dir, tspath.ResolvePath(otherBase, "src/file.ts")),
			}
			plan := buildProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Scope: Targeted,
				Policies: map[target.File]rslintconfig.ProjectPolicy{files[0]: test.first, files[1]: test.second},
			}, fsys)
			if plan.terminalErr != nil {
				t.Fatal(plan.terminalErr)
			}
			for i, want := range [][]string{{tspath.ResolvePath(base, "tsconfig.json")}, test.wantSecond} {
				var paths []string
				for _, index := range plan.targetProjects[files[i]] {
					paths = append(paths, plan.specs[index].tsconfigPath)
				}
				if !slices.Equal(paths, want) {
					t.Errorf("target %d projects=%v, want %v", i, paths, want)
				}
			}
		})
	}
}

func TestBuildProjectsPreservesRawDeclarationsAfterEmptyArray(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := rslintconfig.RslintConfig{
		{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), Project: rslintconfig.ProjectPaths{"a/tsconfig.json"}}}},
		{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{}}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/src/file.ts")}, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
			session := NewSession(fsys)
			projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
			wantProjects := 0
			if scope == AllDeclared {
				wantProjects = 1
			}
			if err != nil || projects.Len() != wantProjects {
				t.Fatalf("cleared lint candidate changed type-check scope: count=%d error=%v", projects.Len(), err)
			}
			binding, err := session.LoadAPI(projects, plan, dir, true)
			if err != nil || len(binding.TargetsByProgram[wantProjects]) != 1 {
				t.Fatalf("cleared target did not use gap lint: %v, %v", binding.TargetsByProgram, err)
			}
		})
	}
}

func TestBuildProjectsPreservesProjectDeclarationOrder(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, test := range []struct {
		name       string
		options    string
		matched    bool
		restore    bool
		wantConfig string
	}{
		{"baseline", `{}`, false, false, "tsconfig.safe.json"},
		{"unmatched service true", `{"projectService":true}`, false, false, "tsconfig.safe.json"},
		{"unmatched service false", `{"projectService":false}`, false, false, "tsconfig.safe.json"},
		{"unmatched service null", `{"projectService":null}`, false, false, "tsconfig.safe.json"},
		{"unmatched root", `{"tsconfigRootDir":"."}`, false, false, "tsconfig.safe.json"},
		{"unmatched root null", `{"tsconfigRootDir":null}`, false, false, "tsconfig.safe.json"},
		{"unmatched project false", `{"project":false}`, false, false, "tsconfig.safe.json"},
		{"unmatched project null", `{"project":null}`, false, false, "tsconfig.safe.json"},
		{"unmatched missing project", `{"project":"missing.json"}`, false, false, "tsconfig.safe.json"},
		{"unmatched project and service", `{"projectService":false,"project":"missing.json"}`, false, false, "tsconfig.safe.json"},
		{"matched project array order", `{"project":["./tsconfig.unsafe.json","./tsconfig.safe.json"]}`, true, false, "tsconfig.unsafe.json"},
		{"matched reversed project array order", `{"project":["./tsconfig.safe.json","./tsconfig.unsafe.json"]}`, true, false, "tsconfig.safe.json"},
		{"matched false then restore", `{"project":false}`, true, true, "tsconfig.safe.json"},
		{"matched null then restore", `{"project":null}`, true, true, "tsconfig.safe.json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := tspath.ResolvePath(archive.Materialize(t, "legacy-policy"), "pkg[1]")
			file := tspath.ResolvePath(dir, "target.ts")
			var options rslintconfig.ParserOptions
			if err := json.Unmarshal([]byte(test.options), &options); err != nil {
				t.Fatal(err)
			}
			selector := "unused.ts"
			if test.matched {
				selector = "target.ts"
			}
			config := rslintconfig.RslintConfig{
				{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.unsafe.json"}}}},
				{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.safe.json"}}}},
				{Files: []string{selector}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &options}},
			}
			if strings.Contains(test.name, "array order") {
				config = config[2:]
			}
			wantConfig := test.wantConfig
			if test.restore {
				config = append(config, rslintconfig.ConfigEntry{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.safe.json"}}}})
				wantConfig = "tsconfig.safe.json"
			}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{file}, fsys)}))
			if err != nil {
				t.Fatal(err)
			}
			for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
				t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
					session := NewSession(fsys)
					projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
					if scope == AllDeclared && strings.Contains(test.options, "missing.json") {
						if err == nil || !strings.Contains(err.Error(), "missing.json") {
							t.Fatalf("type checking lost raw declaration validation: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadAPI, session.LoadCLI} {
						binding, err := load(projects, plan, dir, true)
						if err != nil {
							t.Fatal(err)
						}
						selected := -1
						for index, files := range binding.TargetsByProgram {
							if slices.Contains(files, file) {
								selected = index
							}
						}
						if selected < 0 || selected >= projects.Len() {
							t.Fatal("target lost its configured Program")
						}
						program := projects.compilerPrograms[selected]
						if program.Options().ConfigFilePath.AsString() != tspath.ResolvePath(dir, wantConfig) {
							t.Fatalf("target selected %q, want %s", program.Options().ConfigFilePath, wantConfig)
						}
						codes := program.GetSemanticDiagnostics(context.Background(), program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)))
						if wantConfig == "tsconfig.safe.json" && (len(codes) != 1 || codes[0].Code() != 2322) || wantConfig == "tsconfig.unsafe.json" && len(codes) != 0 {
							t.Fatalf("wrong typed context after policy merge: %v", codes)
						}
					}
				})
			}
		})
	}
}

func TestBuildProjectsPreservesRawProjectBases(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, pattern := range []string{"./tsconfig.unsafe.json", "./tsconfig.u*.json"} {
		t.Run(pattern, func(t *testing.T) {
			dir := tspath.ResolvePath(archive.Materialize(t, "legacy-policy"), "pkg[1]")
			config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), Project: rslintconfig.ProjectPaths{pattern}}}}}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "target.ts")}, fsys)}))
			if err != nil {
				t.Fatal(err)
			}
			projects, err := NewSession(fsys).buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, Targeted, true)
			if err != nil || projects.Len() != 1 || projects.compilerPrograms[0].Options().ConfigFilePath.AsString() != tspath.ResolvePath(dir, "tsconfig.unsafe.json") {
				t.Fatalf("literal directory was treated as a project glob: count=%d error=%v", projects.Len(), err)
			}
		})
	}
	t.Run("same raw path with different bases", func(t *testing.T) {
		dir := tspath.NormalizePath(archive.Materialize(t, ""))
		var config rslintconfig.RslintConfig
		for _, base := range []string{"a", "b"} {
			config = append(config, rslintconfig.ConfigEntry{BasePath: &base, Files: []string{"src/**"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false), Project: rslintconfig.ProjectPaths{"./tsconfig.json"}}}})
		}
		config = rslintconfig.ConfigWithResolvedBasePaths(config, dir)
		fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
		plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/src/file.ts"), tspath.ResolvePath(dir, "b/src/file.ts")}, fsys)}))
		if err != nil {
			t.Fatal(err)
		}
		session := NewSession(fsys)
		projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, Targeted, true)
		if err != nil || projects.Len() != 2 {
			t.Fatalf("raw paths with different bases merged into one group: count=%d error=%v", projects.Len(), err)
		}
		binding, err := session.LoadAPI(projects, plan, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		for index, files := range binding.TargetsByProgram {
			for _, file := range files {
				want := tspath.ResolvePath(tspath.GetDirectoryPath(tspath.GetDirectoryPath(file)), "tsconfig.json")
				if index >= projects.Len() || projects.compilerPrograms[index].Options().ConfigFilePath.AsString() != want {
					t.Fatalf("%s borrowed another entry's raw project base", file)
				}
			}
		}
	})
}

func TestBuildProjectsRootContextsShareExecution(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		for _, pattern := range []string{"config.json", "config*.json"} {
			t.Run(strconv.Itoa(int(scope))+"/"+pattern, func(t *testing.T) {
				dir := tspath.NormalizePath(archive.Materialize(t, "root-contexts"))
				owner := tspath.ResolvePath(dir, "owner")
				roots := []string{tspath.ResolvePath(dir, "a[1]"), tspath.ResolvePath(dir, "b")}
				config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{pattern}}}}}
				for index, file := range []string{"x.ts", "y.ts"} {
					config = append(config, rslintconfig.ConfigEntry{Files: []string{file}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{TsconfigRootDir: &roots[index]}}})
				}
				files := []string{tspath.ResolvePath(owner, "x.ts"), tspath.ResolvePath(owner, "y.ts")}
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: owner, FS: fsys, Files: rslintconfig.ResolveFileIdentities(files, fsys)}))
				if err != nil {
					t.Fatal(err)
				}
				session := NewSession(fsys)
				projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{owner: config}, plan, scope, false)
				if err != nil {
					t.Fatal(err)
				}
				if projects.Len() != 2 {
					t.Fatalf("root contexts built %d Programs, want 2", projects.Len())
				}
				for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadCLI, session.LoadAPI} {
					binding, err := load(projects, plan, owner, true)
					if err != nil {
						t.Fatal(err)
					}
					seen := 0
					for index, sources := range binding.TargetsByProgram {
						for _, file := range sources {
							seen++
							root := roots[0]
							if file == files[1] {
								root = roots[1]
							}
							if index >= projects.Len() || projects.compilerPrograms[index].Options().ConfigFilePath.AsString() != tspath.ResolvePath(root, "config.json") {
								t.Fatalf("%s borrowed the other root's Program: %v", file, binding.TargetsByProgram)
							}
							if file == files[1] {
								program := projects.compilerPrograms[index]
								diagnostics := program.GetSemanticDiagnostics(context.Background(), program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)))
								if len(diagnostics) != 1 || diagnostics[0].Code() != 2322 {
									t.Fatalf("later root lost its distinct typed context: %v", diagnostics)
								}
							}
						}
					}
					if seen != 2 {
						t.Fatalf("root contexts lost targets: %v", binding.TargetsByProgram)
					}
				}
			})
		}
	}
}

func TestBuildProjectsWithoutEffectiveProjectsKeepTargetsUnbound(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		for _, options := range []string{`{}`, `{"project":[]}`, `{"projectService":false}`, `{"projectService":null}`, `{"project":false}`, `{"project":null}`} {
			t.Run(strconv.Itoa(int(scope))+"/"+options, func(t *testing.T) {
				dir := tspath.NormalizePath(archive.Materialize(t, "a"))
				var disabled rslintconfig.ParserOptions
				if err := json.Unmarshal([]byte(options), &disabled); err != nil {
					t.Fatal(err)
				}
				config := rslintconfig.RslintConfig{{Files: []string{"**/disabled.ts"}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &disabled}}}
				files := []string{tspath.ResolvePath(dir, "src/file.ts"), tspath.ResolvePath(dir, "src/disabled.ts")}
				fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
				plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities(files, fsys)}))
				if err != nil {
					t.Fatal(err)
				}
				session := NewSession(fsys)
				projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, scope, true)
				wantProjects := 0
				if scope == AllDeclared {
					wantProjects = 1
					if options == `{"project":[]}` {
						wantProjects = 0
					}
				}
				if err != nil || projects.Len() != wantProjects {
					t.Fatalf("implicit project scope: count=%d, want %d, error=%v", projects.Len(), wantProjects, err)
				}
				if wantProjects > 0 && projects.compilerPrograms[0].GetSourceFile(tspath.RootedFilePathFromAbsolute(files[1])) == nil {
					t.Fatal("fixture must contain the disabled target in the ordinary Program")
				}
				for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadCLI, session.LoadAPI} {
					binding, err := load(projects, plan, dir, true)
					if err != nil {
						t.Fatal(err)
					}
					if len(binding.Programs) != wantProjects+1 || len(binding.TargetsByProgram[wantProjects]) != len(files) || !slices.Contains(binding.TargetsByProgram[wantProjects], files[0]) || !slices.Contains(binding.TargetsByProgram[wantProjects], files[1]) {
						t.Fatalf("disabled target borrowed the default Program: %v", binding.TargetsByProgram)
					}
				}
			})
		}
	}
}

func TestBuildProjectsAllDeclaredKeepsRootForServiceAndClear(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, mode := range []string{"ordinary", "clear", "service"} {
		t.Run(mode, func(t *testing.T) {
			dir := tspath.NormalizePath(archive.Materialize(t, "root-contexts"))
			owner := tspath.ResolvePath(dir, "owner")
			root := tspath.ResolvePath(dir, "a[1]")
			config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"config.json"}, TsconfigRootDir: &root}}}}
			if mode != "ordinary" {
				resetOptions := &rslintconfig.ParserOptions{ProjectDisabled: true}
				if mode == "service" {
					resetOptions.ProjectService = rslintconfig.BoolPtr(true)
				}
				config = append(config, rslintconfig.ConfigEntry{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: resetOptions}})
			}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: owner, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(owner, "x.ts")}, fsys)}))
			if err != nil {
				t.Fatal(err)
			}
			session := NewSession(fsys)
			projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{owner: config}, plan, AllDeclared, true)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if mode == "service" {
				want = 2
			}
			if projects.Len() != want || projects.compilerPrograms[0].Options().ConfigFilePath.AsString() != tspath.ResolvePath(root, "config.json") {
				t.Fatalf("%s changed the raw declaration's root: count=%d", mode, projects.Len())
			}
			binding, err := session.LoadAPI(projects, plan, owner, true)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "ordinary" && len(binding.TargetsByProgram[0]) != 0 {
				t.Fatalf("%s borrowed the program-wide explicit project: %v", mode, binding.TargetsByProgram)
			}
		})
	}
}

func TestBuildProjectsAllDeclaredWithoutTargets(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, options := range []string{`{}`, `{"projectService":true}`, `{"tsconfigRootDir":"/unused"}`, `{"projectService":true,"project":"missing.json"}`} {
		t.Run(options, func(t *testing.T) {
			dir := tspath.NormalizePath(archive.Materialize(t, "a"))
			var parsed rslintconfig.ParserOptions
			if err := json.Unmarshal([]byte(options), &parsed); err != nil {
				t.Fatal(err)
			}
			config := rslintconfig.RslintConfig{{Ignores: []string{"**"}}, {LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &parsed}}}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Directories: rslintconfig.ResolveDirectoryIdentities([]string{dir}, fsys)}))
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Files) != 0 {
				t.Fatal("fixture selected targets")
			}
			projects, err := NewSession(fsys).buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, plan, AllDeclared, true)
			if strings.Contains(options, "missing.json") {
				if err == nil || !strings.Contains(err.Error(), "missing.json") {
					t.Fatalf("program-wide declaration error was hidden: %v", err)
				}
				return
			}
			if err != nil || projects.Len() != 1 || projects.compilerPrograms[0].Options().ConfigFilePath.AsString() != tspath.ResolvePath(dir, "tsconfig.json") {
				t.Fatalf("zero targets changed program-wide default loading: %d, %v", projects.Len(), err)
			}
		})
	}
}

func TestBuildProjectsRootContextsDeduplicateSharedPath(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "root-contexts"))
	owner := tspath.ResolvePath(dir, "owner")
	sharedConfig := tspath.ResolvePath(owner, "tsconfig.json")
	roots := []string{tspath.ResolvePath(dir, "a[1]"), tspath.ResolvePath(dir, "b")}
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{sharedConfig}}}}}
	for index, name := range []string{"x.ts", "y.ts"} {
		config = append(config, rslintconfig.ConfigEntry{Files: []string{name}, LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{TsconfigRootDir: &roots[index]}}})
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: owner, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(owner, "x.ts"), tspath.ResolvePath(owner, "y.ts")}, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
			session := NewSession(fsys)
			projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{owner: config}, plan, scope, false)
			if err != nil || projects.Len() != 1 {
				t.Fatalf("root contexts duplicated the same explicit project: %d, %v", projects.Len(), err)
			}
			binding, err := session.LoadAPI(projects, plan, owner, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(binding.Programs) != 1 || len(binding.TargetsByProgram[0]) != 2 {
				t.Fatalf("shared project lost targets: %v", binding.TargetsByProgram)
			}
		})
	}
}

func TestLoadProgramsSingleCandidateRequiresRootMembership(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service_modes.txtar").Materialize(t, ""))
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}}}}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	requestPlan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: dir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a.ts")}, fsys)}))
	if err != nil {
		t.Fatal(err)
	}
	session := NewSession(fsys)
	projects, err := session.buildProjectsWithOptionsForTest(t, map[string]rslintconfig.RslintConfig{dir: config}, requestPlan, ActiveOwners, true)
	if err != nil || projects.Len() != 1 {
		t.Fatalf("service fixture did not select one Program: %d, %v", projects.Len(), err)
	}
	for _, name := range []string{"a.ts", "lib/value.ts", "outside.ts"} {
		t.Run(name, func(t *testing.T) {
			path := tspath.ResolvePath(dir, name)
			file := target.File{PathIdentity: rslintconfig.PathIdentity{Path: path, CanonicalPath: path, CanonicalParentPath: tspath.GetDirectoryPath(path)}, ConfigDirectory: dir}
			set := projects
			set.targetBinding = nil
			set.targetProjects = map[target.File][]int{file: {0}}
			counting := &targetPlanRealpathCountingFS{FS: fsys, calls: make(map[string]int)}
			owners := directRootProgramOwners(set, []target.File{file}, counting, true)
			wantOwner := -1
			if name == "a.ts" {
				wantOwner = 0
			}
			if !slices.Equal(owners, []int{wantOwner}) {
				t.Fatalf("single candidate bypassed root membership: owners=%v, want %d", owners, wantOwner)
			}
			plan := target.Plan{Files: []target.File{file}}
			binding, err := session.LoadAPI(set, plan, dir, true)
			if err != nil {
				t.Fatal(err)
			}
			if name != "a.ts" {
				if len(binding.Programs) != 2 || len(binding.TargetsByProgram[0]) != 0 || !slices.Equal(binding.TargetsByProgram[1], []string{path}) {
					t.Fatalf("a candidate without the source was treated as an owner: %v", binding.TargetsByProgram)
				}
			} else if len(binding.Programs) != 1 || !slices.Equal(binding.TargetsByProgram[0], []string{path}) {
				t.Fatalf("single direct-root candidate did not bind: %v", binding.TargetsByProgram)
			}
		})
	}
}

type targetPlanRealpathCountingFS struct {
	vfs.FS
	mu    sync.Mutex
	calls map[string]int
}

type retargetingFrozenTargetFS struct {
	vfs.FS
	targetPath        string
	liveCanonicalPath string
	targetCalls       int
}

func (fsys *retargetingFrozenTargetFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	if normalized == fsys.targetPath {
		fsys.targetCalls++
		return tspath.RootedPathFromAbsolute(fsys.liveCanonicalPath)
	}
	return fsys.FS.Realpath(filePath)
}

type blockingProgramConfigFS struct {
	vfs.FS
	paths      map[string]struct{}
	waitFor    int
	mu         sync.Mutex
	active     int
	peak       int
	allStarted chan struct{}
	release    chan struct{}
	startOnce  sync.Once
}

type streamingTargetProjectFS struct {
	vfs.FS
	firstSource  string
	laterConfig  string
	sourceRead   chan struct{}
	release      chan struct{}
	sourceOnce   sync.Once
	laterWaiting chan struct{}
	waitOnce     sync.Once
}

type unreadableProjectConfigFS struct {
	vfs.FS
	configPath string
}

func (fsys *unreadableProjectConfigFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	if tspath.NormalizePath(filePath.AsString()) == fsys.configPath {
		return "", false
	}
	return fsys.FS.ReadFile(filePath)
}

func (fsys *streamingTargetProjectFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	normalized := tspath.NormalizePath(filePath.AsString())
	if normalized == fsys.firstSource {
		fsys.sourceOnce.Do(func() { close(fsys.sourceRead) })
	}
	if normalized == fsys.laterConfig {
		fsys.waitOnce.Do(func() { close(fsys.laterWaiting) })
		select {
		case <-fsys.sourceRead:
		case <-fsys.release:
		}
	}
	return fsys.FS.ReadFile(filePath)
}

func (f *blockingProgramConfigFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	if _, blocks := f.paths[tspath.NormalizePath(filePath.AsString())]; !blocks {
		return f.FS.ReadFile(filePath)
	}

	f.mu.Lock()
	f.active++
	if f.active > f.peak {
		f.peak = f.active
	}
	if f.active == f.waitFor {
		f.startOnce.Do(func() { close(f.allStarted) })
	}
	f.mu.Unlock()

	<-f.release
	content, ok := f.FS.ReadFile(filePath)
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return content, ok
}

func (f *blockingProgramConfigFS) peakConcurrency() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak
}

func (f *targetPlanRealpathCountingFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	f.mu.Lock()
	f.calls[normalized]++
	f.mu.Unlock()
	return f.FS.Realpath(filePath)
}

func (f *targetPlanRealpathCountingFS) callCount(filePath string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[tspath.NormalizePath(filePath)]
}

func writeProgramTestFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
}

func collectProgramTypeDiagnostics(
	t *testing.T,
	programs []*lintprogram.Program,
) []rule.RuleDiagnostic {
	t.Helper()

	var diags []rule.RuleDiagnostic
	_, err := linter.RunLinter(linter.RunLinterOptions{
		TypeCheckOnlyPrograms: programs,
		SingleThreaded:        true,
		TypeCheck:             true,
		Consumer: rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	return diags
}

func containsTSDiagnostic(diags []rule.RuleDiagnostic, code string) bool {
	needle := "TypeScript(" + code + ")"
	for _, d := range diags {
		if d.RuleName == needle {
			return true
		}
	}
	return false
}

func resolveAndBindTestTargets(
	t *testing.T,
	set ProjectSet,
	cfg rslintconfig.RslintConfig,
	dir string,
	fsys vfs.FS,
	allowFiles []string,
	allowDirs []string,
	buildContext *buildContext,
) (target.Plan, LoadResult) {
	t.Helper()
	plan, err := resolveTargetPlanForTest(nil, cfg, dir, nil, fsys, allowFiles, allowDirs, true)
	if err != nil {
		t.Fatalf("resolveTargetPlanForTest: %v", err)
	}
	binding, err := loadAPIForTest(set, plan, dir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	return plan, binding
}

func TestTypeCheck_SkipsNoTsconfigSourceOnlyProgram(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"bad.ts": `const bad: number = "oops";
`,
	})

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fs)
	programSet, err := buildProjectsForConfig(
		dir,
		rslintconfig.RslintConfig{{Files: []string{"**/*.ts"}}},
		true,
		buildContext,
	)
	if err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	if len(programSet.compilerPrograms) != 0 {
		t.Fatalf("expected no tsconfig-backed programs, got %d", len(programSet.compilerPrograms))
	}

	_, binding := resolveAndBindTestTargets(
		t,
		programSet,
		rslintconfig.RslintConfig{{Files: []string{"**/*.ts"}}},
		dir,
		fs,
		nil,
		nil,
		buildContext,
	)
	programs := binding.compilerPrograms
	if len(programs) != 1 {
		t.Fatalf("expected one compatibility compiler Program, got %d", len(programs))
	}
	if len(binding.Programs) != 1 || binding.Programs[0].CanProvideProgramDiagnostics() {
		t.Fatalf("expected one source-only Program, got %+v", binding.Programs)
	}
	if got := programs[0].Options().ConfigFilePath; got != "" {
		t.Fatalf("expected compatibility Program to have no ConfigFilePath, got %q", got)
	}
	if !programs[0].Options().NoLib.IsTrue() || !programs[0].Options().NoResolve.IsTrue() {
		t.Fatalf("expected compatibility Program to stay non-project-backed, got options %+v", programs[0].Options())
	}
	if diags := collectProgramTypeDiagnostics(t, binding.Programs); containsTSDiagnostic(diags, "TS2322") {
		t.Fatalf("did not expect semantic diagnostics from a source-only Program: %+v", diags)
	}
}

func TestTypeCheck_TsconfigBackedProgramReportsCoveredDeclarationErrors(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"tsconfig.json": `{
  "compilerOptions": { "skipLibCheck": false },
  "include": ["rslint.config.ts"]
}
`,
		"rslint.config.ts": `import type { Bad } from './bad';
export const value: Bad | null = null;
`,
		"bad.d.ts": `export type Bad = MissingGlobalType;
`,
	})

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	programSet, err := buildProjectsForConfig(
		dir,
		rslintconfig.RslintConfig{{
			Files: []string{"**/*.ts"},
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
				},
			},
		}},
		true,
		newBuildContext(fs),
	)
	if err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	programs := programSet.compilerPrograms
	if len(programs) != 1 {
		t.Fatalf("expected one tsconfig-backed program, got %d", len(programs))
	}
	if got := programs[0].Options().ConfigFilePath; got == "" {
		t.Fatal("expected tsconfig-backed program to carry ConfigFilePath")
	}
	lintPrograms := lintprogram.NewFromCompilers(programs)
	if !lintPrograms[0].CanProvideProgramDiagnostics() {
		t.Fatal("expected tsconfig-backed Program to expose type-check capability")
	}

	diags := collectProgramTypeDiagnostics(t, lintPrograms)
	if !containsTSDiagnostic(diags, "TS2304") {
		var rendered []string
		for _, d := range diags {
			rendered = append(rendered, d.RuleName+": "+d.Message.Description)
		}
		t.Fatalf("expected TS2304 from the tsconfig-covered declaration graph, got:\n%s", strings.Join(rendered, "\n"))
	}
}

func TestTypeCheck_SkipsSourceOnlyPrograms(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"tsconfig.json": `{
  "compilerOptions": { "skipLibCheck": false },
  "include": ["src/in-project.ts"]
}
`,
		"src/in-project.ts": `export const bad: number = "oops";
`,
		"source-only.ts": `import type { Bad } from './bad';
export const value: Bad | null = null;
`,
		"bad.d.ts": `export type Bad = MissingGlobalType;
`,
	})

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fs)
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
			},
		},
	}}
	programSet, err := buildProjectsForConfig(
		dir,
		cfg,
		true,
		buildContext,
	)
	if err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	if len(programSet.compilerPrograms) != 1 {
		t.Fatalf("expected one tsconfig-backed program before source-only Program, got %d", len(programSet.compilerPrograms))
	}
	if !lintprogram.NewFromCompiler(programSet.compilerPrograms[0]).CanProvideProgramDiagnostics() {
		t.Fatal("expected tsconfig-backed Program to participate in type-check")
	}

	_, binding := resolveAndBindTestTargets(
		t,
		programSet,
		cfg,
		dir,
		fs,
		nil,
		nil,
		buildContext,
	)
	programs := binding.compilerPrograms
	if len(programs) != 2 {
		t.Fatalf("expected the source-only Program to be appended, got %d programs", len(programs))
	}
	sourceOnlyPath := filepath.ToSlash(filepath.Join(dir, "source-only.ts"))
	if !slices.Contains(binding.TargetsByProgram[1], sourceOnlyPath) {
		t.Fatalf("expected source-only.ts to target the source-only Program, got %v", binding.TargetsByProgram)
	}
	if got := programs[0].Options().ConfigFilePath; got == "" {
		t.Fatal("expected original tsconfig-backed program to carry ConfigFilePath")
	}
	if got := programs[1].Options().ConfigFilePath; got != "" {
		t.Fatalf("expected source-only Program to have no ConfigFilePath, got %q", got)
	}
	if !programs[1].Options().NoLib.IsTrue() || !programs[1].Options().NoResolve.IsTrue() {
		t.Fatalf("expected source-only Program to stay non-project-backed, got options %+v", programs[1].Options())
	}
	if len(binding.Programs) != 2 ||
		!binding.Programs[0].CanProvideProgramDiagnostics() ||
		binding.Programs[1].CanProvideProgramDiagnostics() {
		t.Fatalf("unexpected Program diagnostic capabilities: %+v", binding.Programs)
	}

	diags := collectProgramTypeDiagnostics(t, binding.Programs)
	if !containsTSDiagnostic(diags, "TS2322") {
		t.Fatalf("expected the tsconfig-backed Program to retain semantic diagnostics: %+v", diags)
	}
	if containsTSDiagnostic(diags, "TS2304") {
		t.Fatalf("did not expect declaration diagnostics from a source-only Program: %+v", diags)
	}
}

func TestLoadProgramsKeepsImportedNonRootFileSourceOnly(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"main.ts":       "import { value } from './lib';\nconsole.log(value);\n",
		"lib.ts":        "export const value = 1;\n",
		"tsconfig.json": `{"files": ["main.ts"], "compilerOptions": {"module": "ESNext"}}`,
	})

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fs)
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
			},
		},
		Rules: rslintconfig.Rules{"no-debugger": "error"},
	}}
	programSet, err := buildProjectsForConfig(dir, cfg, true, buildContext)
	if err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	if len(programSet.compilerPrograms) != 1 {
		t.Fatalf("expected one tsconfig-backed program, got %d", len(programSet.compilerPrograms))
	}
	if _, ok := programSet.configOrders[0][exactPathID(dir)]; !ok {
		t.Fatalf("config order was not keyed by normalized directory identity: %v", programSet.configOrders[0])
	}

	libPath := tspath.NormalizePath(filepath.Join(dir, "lib.ts"))
	plan, binding := resolveAndBindTestTargets(
		t,
		programSet,
		cfg,
		dir,
		fs,
		[]string{libPath},
		nil,
		buildContext,
	)
	programs := binding.compilerPrograms
	targetFiles := []string{plan.Files[0].Path}
	targetsByProgram := binding.TargetsByProgram
	if len(programs) != 2 || len(targetsByProgram[0]) != 0 {
		t.Fatalf("import-only lint target borrowed the checked Program: %v", targetsByProgram)
	}
	if binding.Programs[1].CanProvideTypeChecker(binding.Programs[1].GetSourceFile(libPath)) {
		t.Fatal("import-only target received type information")
	}
	if binding.Programs[0].GetSourceFile(libPath) == nil {
		t.Fatal("gap binding removed an import from the complete checked Program")
	}
	if len(targetFiles) != 1 || targetFiles[0] != libPath {
		t.Fatalf("expected lib.ts as the only target, got %v", targetFiles)
	}
	if len(targetsByProgram) != 2 || len(targetsByProgram[1]) != 1 ||
		canonicalPathID(targetsByProgram[1][0], fs) != canonicalPathID(libPath, fs) {
		t.Fatalf("expected lib.ts bound to the source-only Program, got %v", targetsByProgram)
	}
}

func TestOrderedProgramIndexesForConfig_NormalizesDirectorySeparators(t *testing.T) {
	set := ProjectSet{
		compilerPrograms: []*compiler.Program{nil},
		configOrders: []configOrders{{
			exactPathID(`C:\Repo`): 0,
		}},
	}
	indexes := orderedProgramIndexesForConfig(set, "C:/Repo")
	if len(indexes) != 1 || indexes[0] != 0 {
		t.Fatalf("normalized config directory did not find its Program: %v", indexes)
	}
	if indexes := orderedProgramIndexesForConfig(set, "c:/repo"); len(indexes) != 0 {
		t.Fatalf("config directory identity unexpectedly folded case: %v", indexes)
	}
}

func TestLoadProgramsBindsRealpathTargetToProgramSourceName(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(filepath.Dir(realDir), filepath.Base(realDir)+"-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	defer os.Remove(linkDir)

	writeProgramTestFiles(t, realDir, map[string]string{
		"src/a.ts":      "export const a = 1;\n",
		"tsconfig.json": `{"include": ["src/a.ts"]}`,
	})

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fs)
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
			},
		},
		Rules: rslintconfig.Rules{"no-debugger": "error"},
	}}

	linkDir = tspath.NormalizePath(linkDir)
	realTarget := tspath.NormalizePath(filepath.Join(realDir, "src/a.ts"))
	programSet, err := buildProjectsForConfig(linkDir, cfg, true, buildContext)
	if err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	programs := programSet.compilerPrograms
	if len(programs) != 1 {
		t.Fatalf("expected one tsconfig-backed program, got %d", len(programs))
	}

	var sourceName string
	for _, sf := range programs[0].GetSourceFiles() {
		if strings.HasSuffix(sf.FileName().AsString(), "/src/a.ts") {
			sourceName = sf.FileName().AsString()
			break
		}
	}
	if sourceName == "" {
		t.Fatal("expected program to include src/a.ts")
	}
	if sourceName == realTarget {
		t.Skip("compiler already canonicalized source file to realpath")
	}

	plan, binding := resolveAndBindTestTargets(
		t,
		programSet,
		cfg,
		linkDir,
		fs,
		[]string{realTarget},
		nil,
		buildContext,
	)
	programs = binding.compilerPrograms
	targetFiles := []string{plan.Files[0].Path}
	targetsByProgram := binding.TargetsByProgram
	lintTargetBySourcePath := binding.LintTargetBySourcePath
	if len(programs) != 1 {
		t.Fatalf("realpath target should reuse existing Program, got %d programs", len(programs))
	}
	if len(targetFiles) != 1 || targetFiles[0] != realTarget {
		t.Fatalf("expected realpath target as the only discovered target, got %v", targetFiles)
	}
	if len(targetsByProgram) != 1 || len(targetsByProgram[0]) != 1 || targetsByProgram[0][0] != sourceName {
		t.Fatalf("expected realpath target to bind back to source name %q, got %v", sourceName, targetsByProgram)
	}
	if target := lintTargetBySourcePath[exactPathID(sourceName)]; target.Path != realTarget {
		t.Fatalf("expected source path %q to retain lint target %q, got %+v", sourceName, realTarget, target)
	}
}

func TestLoadProgramsUsesPhysicalConfigSpaceForSymlinkedConfigRoot(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(filepath.Dir(realDir), filepath.Base(realDir)+"-config-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	defer os.Remove(linkDir)
	writeProgramTestFiles(t, realDir, map[string]string{
		"src/a.ts":      "debugger;\n",
		"tsconfig.json": `{"include":["src/a.ts"]}`,
	})

	linkDir = tspath.NormalizePath(linkDir)
	realTarget := tspath.NormalizePath(filepath.Join(realDir, "src/a.ts"))
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"src/**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
			Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
		}},
		Rules: rslintconfig.Rules{"no-debugger": "error"},
	}}
	buildContext := newBuildContext(fsys)
	set, err := buildProjectsForConfig(linkDir, cfg, true, buildContext)
	if err != nil || len(set.compilerPrograms) != 1 {
		t.Fatalf("create Program through symlinked config root: err=%v programs=%d", err, len(set.compilerPrograms))
	}
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, linkDir, realTarget)}}
	binding, err := loadAPIForTest(set, plan, linkDir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 1 {
		t.Fatalf("expected real target to bind to config Program, got %v", binding.TargetsByProgram)
	}
	sourcePath := binding.TargetsByProgram[0][0]
	lintTarget, ok := binding.LintTargetBySourcePath[exactPathID(sourcePath)]
	if !ok {
		t.Fatalf("missing lint target for Program source %q", sourcePath)
	}
	if canonicalPathID(lintTarget.CanonicalPath, fsys) != canonicalPathID(realTarget, fsys) {
		t.Fatalf("binding lost canonical target identity: source=%q binding=%+v target=%q", sourcePath, lintTarget, realTarget)
	}

	resolver := configLint.NewResolver(configLint.ResolverOptions{
		Config:                              cfg,
		ConfigDirectory:                     linkDir,
		TargetsBySourcePath:                 binding.LintTargetBySourcePath,
		SourceMappingsIncludeCanonicalPaths: true,
		Catalog:                             testRuleCatalog(),
		PathSpaces:                          rslintconfig.NewPathSpaceSnapshot(map[string]rslintconfig.RslintConfig{linkDir: cfg}, fsys),
		FS:                                  fsys,
	})
	rules := resolver.EnabledRulesForSourcePath(sourcePath)
	if len(rules) != 1 || rules[0].Name != "no-debugger" {
		t.Fatalf("expected files selector to match in physical config space, got %v", configuredRuleNameSet(rules))
	}
}

func TestLoadProgramsConfigMatchingDoesNotDependOnProgramSourcePath(t *testing.T) {
	rootDir := t.TempDir()
	writeProgramTestFiles(t, rootDir, map[string]string{
		"physical/index.ts": "console.log('value');\n",
		"tsconfig.json":     `{"files":["physical/index.ts"]}`,
	})
	linkPath := filepath.Join(rootDir, "link.ts")
	physicalPath := filepath.Join(rootDir, "physical/index.ts")
	if err := os.Symlink(physicalPath, linkPath); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}

	rootDir = tspath.NormalizePath(rootDir)
	linkPath = tspath.NormalizePath(linkPath)
	physicalPath = tspath.NormalizePath(physicalPath)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"link.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
			Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
		}},
		Rules: rslintconfig.Rules{"no-console": "error"},
	}}
	buildContext := newBuildContext(fsys)
	set, err := buildProjectsForConfig(rootDir, cfg, true, buildContext)
	if err != nil || len(set.compilerPrograms) != 1 {
		t.Fatalf("create Program: err=%v programs=%d", err, len(set.compilerPrograms))
	}
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, rootDir, linkPath)}}
	binding, err := loadAPIForTest(set, plan, rootDir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 1 {
		t.Fatalf("expected lexical target to bind to the physical Program source, got %v", binding.TargetsByProgram)
	}
	sourcePath := binding.TargetsByProgram[0][0]
	expectedSourcePath := authoritativePath(physicalPath, fsys)
	if canonicalPathID(sourcePath, fsys) != canonicalPathID(expectedSourcePath, fsys) {
		t.Fatalf("fixture must bind through physical Program source %q, got %q", expectedSourcePath, sourcePath)
	}
	expectedTargetPath := linkPath
	if target := binding.LintTargetBySourcePath[exactPathID(sourcePath)]; target.Path != expectedTargetPath {
		t.Fatalf("binding must retain lexical target %q, got %+v", expectedTargetPath, target)
	}

	resolver := configLint.NewResolver(configLint.ResolverOptions{
		Config:                              cfg,
		ConfigDirectory:                     rootDir,
		TargetsBySourcePath:                 binding.LintTargetBySourcePath,
		SourceMappingsIncludeCanonicalPaths: true,
		Catalog:                             testRuleCatalog(),
		PathSpaces:                          rslintconfig.NewPathSpaceSnapshot(map[string]rslintconfig.RslintConfig{rootDir: cfg}, fsys),
		FS:                                  fsys,
	})
	rules := resolver.EnabledRulesForSourcePath(sourcePath)
	if len(rules) != 1 || rules[0].Name != "no-console" {
		t.Fatalf("Program membership changed the lexical files match: %v", configuredRuleNameSet(rules))
	}
}

func TestLoadProgramsBindsFileSymlinkOutsideProgramRoot(t *testing.T) {
	sharedDir := t.TempDir()
	writeProgramTestFiles(t, sharedDir, map[string]string{
		"shared.ts": `export const value = 1;`,
	})
	repoDir := t.TempDir()
	linkedPath := filepath.Join(repoDir, "linked.ts")
	realTarget := filepath.Join(sharedDir, "shared.ts")
	if err := os.Symlink(realTarget, linkedPath); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}
	writeProgramTestFiles(t, repoDir, map[string]string{
		"tsconfig.json": `{"files":["linked.ts"]}`,
	})

	repoDir = tspath.NormalizePath(repoDir)
	realTarget = tspath.NormalizePath(realTarget)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fsys)
	cfg := projectConfig("./tsconfig.json")
	set, err := buildProjectsForConfig(repoDir, cfg, true, buildContext)
	if err != nil || len(set.compilerPrograms) != 1 {
		t.Fatalf("expected one Program for file-symlink fixture, err=%v programs=%d", err, len(set.compilerPrograms))
	}
	var sourceName string
	for _, sourceFile := range set.compilerPrograms[0].GetSourceFiles() {
		if strings.HasSuffix(sourceFile.FileName().AsString(), "/linked.ts") || sourceFile.FileName().AsString() == realTarget {
			sourceName = sourceFile.FileName().AsString()
			break
		}
	}
	if sourceName == "" {
		t.Fatal("expected Program to contain the symlinked source")
	}
	if sourceName == realTarget {
		t.Skip("compiler canonicalized the file symlink before Program lookup")
	}

	plan := target.Plan{Files: []target.File{testLintTarget(fsys, repoDir, realTarget)}}
	binding, err := loadAPIForTest(set, plan, repoDir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.compilerPrograms) != 1 || len(binding.TargetsByProgram[0]) != 1 {
		t.Fatalf("real target should bind through the Program's file symlink, targets=%v", binding.TargetsByProgram)
	}
	if len(binding.TargetsByProgram[0]) != 1 || binding.TargetsByProgram[0][0] != sourceName {
		t.Fatalf("expected target to bind to Program source %q, got %v", sourceName, binding.TargetsByProgram)
	}
	if target := binding.LintTargetBySourcePath[exactPathID(sourceName)]; target.ConfigDirectory != repoDir {
		t.Fatalf("expected bound source owner %q, got %+v", repoDir, target)
	}
}

func testLintTarget(fsys vfs.FS, ownerDir string, filePath string) target.File {
	filePath = tspath.NormalizePath(filePath)
	canonicalPath := filePath
	if realPath := fsys.Realpath(tspath.RootedPathFromAbsolute(filePath)); realPath != "" {
		canonicalPath = tspath.NormalizePath(realPath.AsString())
	}
	return target.File{PathIdentity: rslintconfig.PathIdentity{Path: filePath,
		CanonicalPath: canonicalPath}, ConfigDirectory: tspath.NormalizePath(ownerDir),
	}
}

func projectConfig(projects ...string) rslintconfig.RslintConfig {
	return rslintconfig.RslintConfig{{
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths(projects),
			},
		},
	}}
}

func TestLoadProgramsDoesNotBorrowParentConfigProgram(t *testing.T) {
	rootDir := t.TempDir()
	childDir := filepath.Join(rootDir, "child")
	writeProgramTestFiles(t, rootDir, map[string]string{
		"tsconfig.json":   `{"include":["child/target.ts"]}`,
		"child/target.ts": `export const value = 1;`,
	})

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fsys)
	configMap := map[string]rslintconfig.RslintConfig{
		tspath.NormalizePath(rootDir):  projectConfig("./tsconfig.json"),
		tspath.NormalizePath(childDir): rslintconfig.RslintConfig{{}},
	}
	set, err := buildProjectsForConfigs(configMap, true, buildContext)
	if err != nil {
		t.Fatalf("buildProjectsForConfigs: %v", err)
	}
	if len(set.compilerPrograms) != 1 {
		t.Fatalf("expected only the root tsconfig Program, got %d", len(set.compilerPrograms))
	}

	targetPath := filepath.Join(childDir, "target.ts")
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, childDir, targetPath)}}
	binding, err := loadAPIForTest(set, plan, rootDir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}

	if len(binding.compilerPrograms) != 2 || len(binding.TargetsByProgram[0]) != 0 || len(binding.TargetsByProgram[1]) != 1 {
		t.Fatalf("expected target only in a source-only Program, got targets=%v", binding.TargetsByProgram)
	}
	sourceOnlySource := binding.TargetsByProgram[1][0]
	if target := binding.LintTargetBySourcePath[exactPathID(sourceOnlySource)]; target.ConfigDirectory != tspath.NormalizePath(childDir) {
		t.Fatalf("expected source-only owner %q, got %+v", tspath.NormalizePath(childDir), target)
	}
	if binding.Programs[1].CanProvideTypeChecker(binding.Programs[1].SourceFiles()[0]) {
		t.Fatal("child-owned target unexpectedly received type services")
	}
}

func TestTypeCheckDeduplicatesSyntaxFromSourceOnlyAndParentProgram(t *testing.T) {
	rootDir := t.TempDir()
	childDir := filepath.Join(rootDir, "child")
	writeProgramTestFiles(t, rootDir, map[string]string{
		"tsconfig.json":   `{"include":["child/target.ts"]}`,
		"child/target.ts": `let value: ;`,
	})

	rootDir = tspath.NormalizePath(rootDir)
	childDir = tspath.NormalizePath(childDir)
	configMap := map[string]rslintconfig.RslintConfig{
		rootDir:  projectConfig("./tsconfig.json"),
		childDir: rslintconfig.RslintConfig{{}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fsys)
	set, err := buildProjectsForConfigs(configMap, true, buildContext)
	if err != nil {
		t.Fatalf("buildProjectsForConfigs: %v", err)
	}
	targetPath := tspath.NormalizePath(filepath.Join(childDir, "target.ts"))
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, childDir, targetPath)}}
	binding, err := loadAPIForTest(set, plan, rootDir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.compilerPrograms) != 2 || len(binding.TargetsByProgram[1]) != 1 {
		t.Fatalf("child-owned target must remain source-only, got targets %v", binding.TargetsByProgram)
	}

	diagnostics := collectTargetSyntacticDiagnostics(binding.Programs, binding.TargetsByProgram, true, false)
	if len(diagnostics) != 1 {
		t.Fatalf("expected one malformed source-only lint target, got %v", diagnostics)
	}
	diagnostics = append(diagnostics, collectProgramTypeDiagnostics(t, binding.Programs)...)
	for index := range diagnostics {
		if lintTarget, ok := target.LookupSourceTarget(binding.LintTargetBySourcePath, diagnostics[index].FilePath, fsys); ok {
			diagnostics[index].FilePath = lintTarget.Path
		}
	}
	if len(diagnostics) < 2 {
		t.Fatalf("fixture must exercise both source-only syntax and parent Program type-check paths, got %+v", diagnostics)
	}

	diagnostics = deduplicateTypeScriptDiagnostics(diagnostics, fsys)
	if len(diagnostics) != 1 || diagnostics[0].RuleName != "TypeScript(TS1110)" {
		t.Fatalf("expected one TS1110 diagnostic after cross-phase dedupe, got %+v", diagnostics)
	}
	if diagnostics[0].Origin != rule.DiagnosticOriginTypeScript {
		t.Fatalf("deduplicated TypeScript diagnostic lost its origin: %+v", diagnostics[0])
	}
}

func TestBuildProjectsDeduplicatesSharedTsconfigAndRetainsOwners(t *testing.T) {
	rootDir := t.TempDir()
	childDir := filepath.Join(rootDir, "child")
	writeProgramTestFiles(t, rootDir, map[string]string{
		"tsconfig.json": `{"include":["src/**/*.ts"]}`,
		"src/a.ts":      `export const a = 1;`,
	})
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("mkdir child: %v", err)
	}

	rootKey := tspath.NormalizePath(rootDir)
	childKey := tspath.NormalizePath(childDir)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	set, err := buildProjectsForConfigs(map[string]rslintconfig.RslintConfig{
		rootKey:  projectConfig("./tsconfig.json"),
		childKey: projectConfig("../tsconfig.json"),
	}, true, newBuildContext(fsys))
	if err != nil {
		t.Fatalf("buildProjectsForConfigs: %v", err)
	}
	if len(set.compilerPrograms) != 1 || len(set.configOrders) != 1 {
		t.Fatalf("shared tsconfig must produce one Program, got programs=%d orders=%d", len(set.compilerPrograms), len(set.configOrders))
	}
	if order, ok := set.configOrders[0][exactPathID(rootKey)]; !ok || order != 0 {
		t.Fatalf("missing root config association: %v", set.configOrders[0])
	}
	if order, ok := set.configOrders[0][exactPathID(childKey)]; !ok || order != 0 {
		t.Fatalf("missing child config association: %v", set.configOrders[0])
	}
}

func TestBuildProjectsBoundsParallelBuildsAndPreservesOrder(t *testing.T) {
	rootDir := t.TempDir()
	const (
		testGOMAXPROCS = 16 // Exceeds maxOuterProjectProgramBuilds (4) so the outer build cap is always exercised.
		configCount    = testGOMAXPROCS + 4
	)
	previousGOMAXPROCS := runtime.GOMAXPROCS(testGOMAXPROCS)
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previousGOMAXPROCS)
	})

	files := make(map[string]string, configCount)
	projects := make([]string, 0, configCount)
	configPaths := make(map[string]struct{}, configCount)
	for index := range configCount {
		name := "tsconfig-" + strconv.Itoa(index) + ".json"
		files[name] = `{"compilerOptions":{"noLib":true},"files":["./shared.ts"]}`
		projects = append(projects, "./"+name)
		configPaths[tspath.NormalizePath(filepath.Join(rootDir, name))] = struct{}{}
	}
	files["shared.ts"] = "export const shared = true;\n"
	writeProgramTestFiles(t, rootDir, files)

	expectedConcurrency := maxConcurrentProjectProgramBuildsForResources(false, configCount, sysmem.EffectiveMemoryLimit(), testGOMAXPROCS)
	fsys := &blockingProgramConfigFS{
		FS:         bundled.WrapFS(osvfs.FS()),
		paths:      configPaths,
		waitFor:    expectedConcurrency,
		allStarted: make(chan struct{}),
		release:    make(chan struct{}),
	}
	type result struct {
		set ProjectSet
		err error
	}
	done := make(chan result, 1)
	go func() {
		set, err := buildProjectsForConfig(
			tspath.NormalizePath(rootDir),
			projectConfig(projects...),
			false,
			newBuildContext(fsys),
		)
		done <- result{set: set, err: err}
	}()

	select {
	case <-fsys.allStarted:
		close(fsys.release)
	case <-time.After(5 * time.Second):
		close(fsys.release)
		t.Fatalf("Program builds did not reach expected concurrency %d", expectedConcurrency)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("buildProjectsForConfig: %v", got.err)
	}
	if got := fsys.peakConcurrency(); got != expectedConcurrency {
		t.Fatalf("peak Program build concurrency = %d, want %d", got, expectedConcurrency)
	}
	if len(got.set.compilerPrograms) != configCount {
		t.Fatalf("Programs = %d, want %d", len(got.set.compilerPrograms), configCount)
	}
	for index, program := range got.set.compilerPrograms {
		want := tspath.ResolvePath(rootDir, projects[index])
		if got := tspath.NormalizePath(program.Options().ConfigFilePath.AsString()); got != want {
			t.Fatalf("Program %d config path = %q, want %q", index, got, want)
		}
	}
}

func TestMaxConcurrentProjectProgramBuildsForResources(t *testing.T) {
	const gib = uint64(1) << 30
	cases := []struct {
		name           string
		singleThreaded bool
		projects       int
		limit          sysmem.MemoryLimit
		gomaxprocs     int
		want           int
	}{
		{"single-threaded", true, 20, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 16, 1},
		{"single-project", false, 1, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 16, 1},
		{"single-cpu", false, 20, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1, 1},
		{"constrained-2GiB", false, 20, sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 8, 2},
		{"constrained-4GiB", false, 20, sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 8, 2},
		{"unresolved-constraint", false, 20, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 16, 2},
		{"standard-8GiB", false, 20, sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 16, 4},
		{"mid-16GiB", false, 20, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 16, 4},
		{"high-32GiB", false, 20, sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 4},
		{"high-64GiB", false, 20, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 18, 4},
		{"bounded-by-project-count", false, 3, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 18, 3},
		{"bounded-by-cpu", false, 20, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 3, 3},
	}
	for _, tc := range cases {
		if got := maxConcurrentProjectProgramBuildsForResources(tc.singleThreaded, tc.projects, tc.limit, tc.gomaxprocs); got != tc.want {
			t.Errorf("%s: maxConcurrentProjectProgramBuildsForResources = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestBuildProjectsSingleThreadedBuildsSerially(t *testing.T) {
	rootDir := t.TempDir()
	files := map[string]string{
		"tsconfig-a.json": `{"compilerOptions":{"noLib":true},"files":[]}`,
		"tsconfig-b.json": `{"compilerOptions":{"noLib":true},"files":[]}`,
	}
	writeProgramTestFiles(t, rootDir, files)
	configPaths := make(map[string]struct{}, len(files))
	for name := range files {
		configPaths[tspath.NormalizePath(filepath.Join(rootDir, name))] = struct{}{}
	}
	fsys := &blockingProgramConfigFS{
		FS:         bundled.WrapFS(osvfs.FS()),
		paths:      configPaths,
		waitFor:    1,
		allStarted: make(chan struct{}),
		release:    make(chan struct{}),
	}
	done := make(chan error, 1)
	go func() {
		_, err := buildProjectsForConfig(
			tspath.NormalizePath(rootDir),
			projectConfig("./tsconfig-a.json", "./tsconfig-b.json"),
			true,
			newBuildContext(fsys),
		)
		done <- err
	}()
	<-fsys.allStarted
	close(fsys.release)
	if err := <-done; err != nil {
		t.Fatalf("buildProjectsForConfig: %v", err)
	}
	if got := fsys.peakConcurrency(); got != 1 {
		t.Fatalf("--singleThreaded peak Program build concurrency = %d, want 1", got)
	}
}

func TestExecuteProjectPlanScopesConcurrentProgramQueries(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "")
	previousGOMAXPROCS := runtime.GOMAXPROCS(2)
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previousGOMAXPROCS)
	})

	rootDir := tspath.NormalizePath(t.TempDir())
	tests := []struct {
		name           string
		configCount    int
		singleThreaded bool
		wantDerivedFS  bool
	}{
		{name: "one Program", configCount: 1},
		{name: "parallel Programs", configCount: 2, wantDerivedFS: true},
		{name: "single-threaded Programs", configCount: 2, singleThreaded: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := projectPlan{specs: make([]projectSpec, test.configCount)}
			for index := range plan.specs {
				plan.specs[index] = projectSpec{
					tsconfigPath: tspath.ResolvePath(rootDir, "missing-"+strconv.Itoa(index)+".json"),
					programCwd:   rootDir,
				}
			}
			buildContext := newBuildContext(bundled.WrapFS(osvfs.FS()))
			_, _ = executeProjectPlanForTest(plan, test.singleThreaded, buildContext)

			gotDerivedFS := buildContext.newCompilerHostWithCache(rootDir).FS() != buildContext.FS()
			if gotDerivedFS != test.wantDerivedFS {
				t.Fatalf("compiler host derived FS = %t, want %t", gotDerivedFS, test.wantDerivedFS)
			}
		})
	}
}

func TestExecuteProjectPlanPreservesFirstErrorPrecedence(t *testing.T) {
	rootDir := tspath.NormalizePath(t.TempDir())
	first := tspath.ResolvePath(rootDir, "missing-first.json")
	second := tspath.ResolvePath(rootDir, "missing-second.json")
	plan := projectPlan{
		specs: []projectSpec{
			{tsconfigPath: first, programCwd: rootDir},
			{tsconfigPath: second, programCwd: rootDir},
		},
		terminalErr: os.ErrInvalid,
	}
	_, err := executeProjectPlanForTest(
		plan,
		false,
		newBuildContext(bundled.WrapFS(osvfs.FS())),
	)
	if err == nil || !strings.Contains(err.Error(), first) {
		t.Fatalf("error = %v, want first Program path %q", err, first)
	}
	if strings.Contains(err.Error(), second) || strings.Contains(err.Error(), os.ErrInvalid.Error()) {
		t.Fatalf("later error won over the first Program failure: %v", err)
	}
}

func TestBuildProjectsPreservesSymlinkedTsconfigBase(t *testing.T) {
	rootDir := t.TempDir()
	realDir := filepath.Join(rootDir, "z-real")
	aliasDir := filepath.Join(rootDir, "a-alias")
	writeProgramTestFiles(t, realDir, map[string]string{
		"tsconfig.json": `{"include":["src/**/*.ts"]}`,
		"src/real.ts":   `export const source = "real";`,
	})
	writeProgramTestFiles(t, aliasDir, map[string]string{
		"src/alias.ts": `export const source = "alias";`,
	})
	aliasConfig := filepath.Join(aliasDir, "tsconfig.json")
	if err := os.Symlink(filepath.Join(realDir, "tsconfig.json"), aliasConfig); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	realDir = tspath.NormalizePath(realDir)
	aliasDir = tspath.NormalizePath(aliasDir)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	set, err := buildProjectsForConfigs(map[string]rslintconfig.RslintConfig{
		aliasDir: projectConfig("./tsconfig.json"),
		realDir:  projectConfig("./tsconfig.json"),
	}, true, newBuildContext(fsys))
	if err != nil {
		t.Fatalf("buildProjectsForConfigs: %v", err)
	}
	if len(set.compilerPrograms) != 2 {
		t.Fatalf("distinct declared tsconfig paths must produce two Programs, got %d", len(set.compilerPrograms))
	}
	programByConfigPath := make(map[string]*compiler.Program, len(set.compilerPrograms))
	for _, program := range set.compilerPrograms {
		programByConfigPath[exactPathID(program.Options().ConfigFilePath.AsString())] = program
	}
	aliasConfigPath := tspath.ResolvePath(aliasDir, "tsconfig.json")
	realConfigPath := tspath.ResolvePath(realDir, "tsconfig.json")
	aliasProgram := programByConfigPath[exactPathID(aliasConfigPath)]
	realProgram := programByConfigPath[exactPathID(realConfigPath)]
	if aliasProgram == nil || realProgram == nil {
		t.Fatalf("missing lexical tsconfig Programs: %v", programByConfigPath)
		return
	}
	aliasSource := tspath.ResolvePath(aliasDir, "src/alias.ts")
	realSource := tspath.ResolvePath(realDir, "src/real.ts")
	if aliasProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(aliasSource)) == nil || aliasProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(realSource)) != nil {
		t.Fatalf("symlinked tsconfig must resolve includes from %q", aliasDir)
	}
	if realProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(realSource)) == nil || realProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(aliasSource)) != nil {
		t.Fatalf("real tsconfig must resolve includes from %q", realDir)
	}
}

func TestLoadProgramsUsesGoverningConfigProjectOrder(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"shared.ts":       `export const value = 1;`,
		"tsconfig-a.json": `{"files":["shared.ts"]}`,
		"tsconfig-b.json": `{"files":["shared.ts"]}`,
	})

	dir = tspath.NormalizePath(dir)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	buildContext := newBuildContext(fsys)
	set, err := buildProjectsForConfig(
		dir,
		projectConfig("./tsconfig-a.json", "./tsconfig-b.json"),
		true,
		buildContext,
	)
	if err != nil || len(set.compilerPrograms) != 2 {
		t.Fatalf("expected two ordered Programs, err=%v programs=%d", err, len(set.compilerPrograms))
	}

	targetPath := filepath.Join(dir, "shared.ts")
	plan := target.Plan{Files: []target.File{testLintTarget(fsys, dir, targetPath)}}
	binding, err := loadAPIForTest(set, plan, dir, buildContext, true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.TargetsByProgram[0]) != 1 || len(binding.TargetsByProgram[1]) != 0 {
		t.Fatalf("overlapping target must bind to the first declared project, got %v", binding.TargetsByProgram)
	}
	targetedContext := newBuildContext(fsys)
	targeted, err := sessionForTest(targetedContext).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-a.json", "./tsconfig-b.json")}, Targets: plan, Scope: Targeted, SingleThreaded: true})
	if err != nil {
		t.Fatalf("BuildTargetProject: %v", err)
	}
	if targeted.Len() != 1 || tspath.NormalizePath(targeted.compilerPrograms[0].Options().ConfigFilePath.AsString()) != tspath.ResolvePath(dir, "tsconfig-a.json") {
		t.Fatalf("targeted overlap did not retain only the first direct project")
	}
}

func TestLoadProgramsPrefersLaterDirectRootOverEarlierImport(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"target.ts":            `export const target = 1;`,
		"implicit-main.ts":     `import "./target";`,
		"unrelated-main.ts":    `export const unrelated = 1;`,
		"tsconfig-import.json": `{"files":["implicit-main.ts"]}`,
		"tsconfig-direct.json": `{"files":["target.ts"]}`,
		"tsconfig-later.json":  `{"files":["unrelated-main.ts"]}`,
	})

	dir = tspath.NormalizePath(dir)
	readCounter := &programReadCountingFS{
		FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		reads: make(map[string]int),
	}
	fsys := vfs.FS(readCounter)
	context := newBuildContext(fsys)
	config := projectConfig(
		"./tsconfig-import.json",
		"./tsconfig-direct.json",
		"./tsconfig-later.json",
	)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "target.ts")),
	}}

	set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: config}, Targets: plan, Scope: Targeted, SingleThreaded: true})
	if err != nil {
		t.Fatalf("BuildTargetProject: %v", err)
	}
	if set.Len() != 1 {
		t.Fatalf("targeted build produced %d Programs, want one direct project", set.Len())
	}
	wantConfig := tspath.ResolvePath(dir, "tsconfig-direct.json")
	if got := tspath.NormalizePath(set.compilerPrograms[0].Options().ConfigFilePath.AsString()); got != wantConfig {
		t.Fatalf("selected project = %q, want direct project %q", got, wantConfig)
	}
	implicitRoot := tspath.ResolvePath(dir, "implicit-main.ts")
	laterConfig := tspath.ResolvePath(dir, "tsconfig-later.json")
	if got := readCounter.readCount(implicitRoot); got != 0 {
		t.Fatalf("earlier import-only project source was read %d time(s)", got)
	}
	if got := readCounter.readCount(laterConfig); got != 0 {
		t.Fatalf("project after the direct winner was parsed %d time(s)", got)
	}
	binding, err := sessionForTest(context).LoadAPI(set, plan, dir, true)
	if err != nil {
		t.Fatalf("LoadAPI: %v", err)
	}
	if len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 1 {
		t.Fatalf("direct target was not bound to its selected project: %v", binding.TargetsByProgram)
	}

	// The same ownership rule must also hold when broad loading has already
	// materialized every configured Program.
	broadContext := newBuildContext(fsys)
	all, err := sessionForTest(broadContext).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: config}, Scope: AllDeclared, SingleThreaded: true})
	if err != nil {
		t.Fatalf("BuildProject: %v", err)
	}
	broadBinding, err := sessionForTest(broadContext).LoadAPI(all, plan, dir, true)
	if err != nil {
		t.Fatalf("broad LoadAPI: %v", err)
	}
	if len(broadBinding.TargetsByProgram) != 3 || len(broadBinding.TargetsByProgram[1]) != 1 {
		t.Fatalf("broad binding did not prefer the direct project: %v", broadBinding.TargetsByProgram)
	}
}

func TestBuildTargetProjectPredictionCannotOverrideEarlierDirectRoot(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"nested/target.ts":     `export const target = 1;`,
		"tsconfig-first.json":  `{"files":["nested/target.ts"],"compilerOptions":{"noLib":true}}`,
		"nested/tsconfig.json": `{"files":["target.ts"],"compilerOptions":{"noLib":true}}`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "nested/target.ts")),
	}}

	set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-first.json", "./nested/tsconfig.json")}, Targets: plan, Scope: Targeted, SingleThreaded: false})
	if err != nil {
		t.Fatalf("BuildTargetProject: %v", err)
	}
	if set.Len() != 1 {
		t.Fatalf("selected Programs = %d, want one", set.Len())
	}
	wantConfig := tspath.ResolvePath(dir, "tsconfig-first.json")
	if got := tspath.NormalizePath(set.compilerPrograms[0].Options().ConfigFilePath.AsString()); got != wantConfig {
		t.Fatalf("predicted nested project overrode declaration order: got %q, want %q", got, wantConfig)
	}
}

func TestBuildTargetProjectIgnoresUnreachedPredictedConfigError(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"nested/target.ts":       `export const target = 1;`,
		"nested/unreadable.json": `{}`,
		"tsconfig-first.json":    `{"files":["nested/target.ts"],"compilerOptions":{"noLib":true}}`,
	})
	configPath := tspath.ResolvePath(dir, "nested/unreadable.json")
	fsys := &unreadableProjectConfigFS{
		FS:         bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		configPath: configPath,
	}
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "nested/target.ts")),
	}}

	set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-first.json", "./nested/unreadable.json")}, Targets: plan, Scope: Targeted, SingleThreaded: false})
	if err != nil {
		t.Fatalf("unreached speculative parse became observable: %v", err)
	}
	if set.Len() != 1 {
		t.Fatalf("selected Programs = %d, want one", set.Len())
	}
	// Broad lint validates every active declaration even when its sources are
	// unnecessary. Its error and precedence must match full construction.
	for _, terminalError := range []bool{false, true} {
		for _, singleThreaded := range []bool{false, true} {
			configs := map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-first.json", "./nested/unreadable.json")}
			broadPlan := plan
			if terminalError {
				laterOwner := tspath.ResolvePath(dir, "z")
				configs[laterOwner] = projectConfig("./missing.json")
				broadPlan.Files = append(append([]target.File(nil), plan.Files...),
					testLintTarget(fsys, laterOwner, tspath.ResolvePath(laterOwner, "target.ts")))
			}
			_, err := NewSession(fsys).buildProjectsForTest(t, ProjectBuildRequest{
				Configs: configs, Targets: broadPlan, Scope: ActiveOwners, SingleThreaded: singleThreaded,
			})
			if err == nil || !strings.Contains(err.Error(), "unreadable.json") || !strings.Contains(err.Error(), "no parsed config returned") {
				t.Fatalf("terminal=%t serial=%t: lost active configuration failure: %v", terminalError, singleThreaded, err)
			}
		}
	}
}

func TestBuildProjectsPreservesBroadValidationPrecedence(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	// Model a declared config disappearing after path collection. A later
	// owner's path-resolution error must not hide that earlier build error.
	plan := projectPlan{
		specs:       []projectSpec{{tsconfigPath: tspath.ResolvePath(dir, "removed.json"), programCwd: dir}},
		terminalErr: os.ErrNotExist,
	}
	for _, singleThreaded := range []bool{false, true} {
		fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
		_, eagerError := NewSession(fsys).executeProjectPlan(plan, singleThreaded)
		_, err := NewSession(fsys).executeTargetProjectPlan(plan, ProjectBuildRequest{
			Scope: ActiveOwners, SingleThreaded: singleThreaded,
		})
		if eagerError == nil || err == nil || !strings.Contains(err.Error(), "removed.json") || err.Error() != eagerError.Error() {
			t.Fatalf("broad validation precedence changed: got %v, want %v", err, eagerError)
		}
	}
}

func TestBuildProjectsPreservesBroadRootFallback(t *testing.T) {
	for _, test := range []struct {
		name, target, wantProject string
		files                     map[string]string
		projects                  []string
	}{
		{
			name: "unsupported ordinary root remains a gap", target: "target.js",
			projects: []string{"./first.json"},
			files: map[string]string{
				"target.js":  `export const value = 1;`,
				"first.json": `{"files":["target.js"],"compilerOptions":{"noLib":true}}`,
			},
		},
		{
			name: "missing first root uses ordered source fallback", target: "target.js", wantProject: "import.json",
			projects: []string{"./first.json", "./import.json", "./direct.json"},
			files: map[string]string{
				"target.js":   `export const value = 1;`,
				"main.ts":     `import "./target.js";`,
				"first.json":  `{"files":["target.js"],"compilerOptions":{"noLib":true}}`,
				"import.json": `{"files":["main.ts"],"compilerOptions":{"noLib":true,"allowJs":true}}`,
				"direct.json": `{"files":["target.js"],"compilerOptions":{"noLib":true,"allowJs":true}}`,
			},
		},
		{
			name: "distinct physical root keeps later direct priority", target: "target.ts", wantProject: "direct.json",
			projects: []string{"./first.json", "./import.json", "./direct.json"},
			files: map[string]string{
				"Target.ts":   `export const upper = 1;`,
				"target.ts":   `export const lower = 2;`,
				"main.ts":     `import "./target";`,
				"first.json":  `{"files":["Target.ts"],"compilerOptions":{"noLib":true}}`,
				"import.json": `{"files":["main.ts"],"compilerOptions":{"noLib":true}}`,
				"direct.json": `{"files":["target.ts"],"compilerOptions":{"noLib":true}}`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := tspath.NormalizePath(t.TempDir())
			files := make(map[string]string, len(test.files))
			for name, content := range test.files {
				files[tspath.ResolvePath(dir, name)] = content
			}
			fsys := &exactCaseProgramFS{FS: bundled.WrapFS(osvfs.FS()), files: files}
			file := testLintTarget(fsys, dir, tspath.ResolvePath(dir, test.target))
			plan := target.Plan{Files: []target.File{file}}
			for _, scope := range []ProjectScope{AllDeclared, ActiveOwners} {
				for _, singleThreaded := range []bool{false, true} {
					session := NewSession(fsys)
					projects, err := session.buildProjectsForTest(t, ProjectBuildRequest{
						Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig(test.projects...)},
						Targets: plan, Scope: scope, SingleThreaded: singleThreaded,
					})
					if err != nil {
						t.Fatalf("scope=%d serial=%t: %v", scope, singleThreaded, err)
					}
					binding, err := session.LoadAPI(projects, plan, dir, singleThreaded)
					if err != nil {
						t.Fatal(err)
					}
					bound := 0
					for index, sources := range binding.TargetsByProgram {
						for _, sourceName := range sources {
							bound++
							program := binding.Programs[index]
							wantProject := ""
							if test.wantProject != "" {
								wantProject = tspath.ResolvePath(dir, test.wantProject)
							}
							if sourceName != file.Path || program.Options().ConfigFilePath.AsString() != wantProject ||
								program.CanProvideTypeChecker(program.GetSourceFile(sourceName)) != (test.wantProject != "") {
								t.Fatalf("scope=%d: wrong binding: source=%q project=%q, want %q", scope, sourceName, program.Options().ConfigFilePath, wantProject)
							}
						}
					}
					if bound != 1 {
						t.Fatalf("target was bound %d times", bound)
					}
				}
			}
			// Two independent owners exercise deferred construction as well.
			other := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "other.ts"))
			files[other.Path] = "export const other = 1;"
			files[tspath.ResolvePath(dir, "other.json")] = `{"files":["other.ts"],"compilerOptions":{"noLib":true}}`
			declaration := &rslintconfig.ProjectDeclaration{
				Patterns: append(append(rslintconfig.ProjectPaths(nil), test.projects...), "other.json"), BaseDirectory: dir,
			}
			request := ProjectBuildRequest{
				Scope: ActiveOwners, Targets: target.Plan{Files: []target.File{file, other}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{
					file: {ExplicitProject: declaration}, other: {ExplicitProject: declaration},
				},
			}
			loads, err := NewSession(fsys).PlanLoads(request, dir, false)
			if err != nil {
				t.Fatal(err)
			}
			if test.target == "target.js" {
				if len(loads) != 0 {
					t.Fatal("compatibility binding must be resolved before publishing work")
				}
			} else {
				if len(loads) != 2 {
					t.Fatalf("deferred root plan: loads=%d", len(loads))
				}
				if _, err := loads[0].Load(); err != nil {
					t.Fatal(err)
				}
			}

		})
	}
}

func TestBuildProjectsKeepsImportedSourceAliasesAsGaps(t *testing.T) {
	for _, aliasTarget := range []bool{false, true} {
		for _, singleThreaded := range []bool{false, true} {
			dir := tspath.NormalizePath(t.TempDir())
			source, alias := "real.js", "alias.ts"
			lintTarget, imported := source, alias
			if aliasTarget {
				source, alias = "real.ts", "alias.js"
				lintTarget, imported = alias, source
			}
			writeProgramTestFiles(t, dir, map[string]string{
				"tsconfig.json": `{"files":["main.ts"],"compilerOptions":{"noLib":true,"allowJs":false}}`,
				"main.ts":       `import "./` + imported + `";`,
				source:          `export const value = 1;`,
			})
			if err := os.Symlink(source, tspath.ResolvePath(dir, alias)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			file := testLintTarget(fsys, dir, tspath.ResolvePath(dir, lintTarget))
			plan := target.Plan{Files: []target.File{file}}
			for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
				session := NewSession(fsys)
				projects, err := session.buildProjectsForTest(t, ProjectBuildRequest{
					Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig.json")},
					Targets: plan, Scope: scope, SingleThreaded: singleThreaded,
				})
				if err != nil {
					t.Fatal(err)
				}
				binding, err := session.LoadAPI(projects, plan, dir, singleThreaded)
				if err != nil {
					t.Fatal(err)
				}
				gapIndex := len(binding.Programs) - 1
				if len(binding.TargetsByProgram[gapIndex]) != 1 {
					t.Fatalf("missing alias gap: %v", binding.TargetsByProgram)
				}
				name := binding.TargetsByProgram[gapIndex][0]
				if name != file.Path || binding.Programs[gapIndex].CanProvideTypeChecker(binding.Programs[gapIndex].GetSourceFile(name)) {
					t.Fatalf("wrong gap source/capability: %s", name)
				}
			}
		}
	}
}

func TestBuildProjectsUnmatchedRootsDoNotBorrowImports(t *testing.T) {
	for _, scope := range []ProjectScope{ActiveOwners, Targeted, AllDeclared} {
		for _, serial := range []bool{false, true} {
			for _, includeRoot := range []bool{false, true} {
				t.Run(strconv.Itoa(int(scope))+"/serial="+strconv.FormatBool(serial)+"/root="+strconv.FormatBool(includeRoot), func(t *testing.T) {
					dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_membership.txtar").Materialize(t, ""))
					fs := &programReadCountingFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS())), reads: make(map[string]int)}
					gap := testLintTarget(fs, dir, tspath.ResolvePath(dir, "target.ts"))
					plan := target.Plan{Files: []target.File{gap}}
					if includeRoot {
						plan.Files = append(plan.Files, testLintTarget(fs, dir, tspath.ResolvePath(dir, "main.ts")))
					}
					session := NewSession(fs)
					set, err := session.buildProjectsForTest(t, ProjectBuildRequest{
						Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./first.json", "./later.json")},
						Targets: plan, Scope: scope, SingleThreaded: serial,
					})
					if err != nil {
						t.Fatal(err)
					}
					wantProjects := 0
					if includeRoot {
						wantProjects = 1
					}
					if scope == AllDeclared {
						wantProjects = 2
					}
					if set.Len() != wantProjects {
						t.Fatalf("projects=%d, want %d", set.Len(), wantProjects)
					}
					if scope != AllDeclared {
						if fs.readCount(tspath.ResolvePath(dir, "unused.ts")) != 0 {
							t.Fatal("unmatched target constructed an import candidate")
						}
						if !includeRoot && fs.readCount(tspath.ResolvePath(dir, "main.ts")) != 0 {
							t.Fatal("gap-only request read project sources")
						}
					}
					if set.Len() > 0 && set.Programs()[0].GetSourceFile(gap.Path) == nil {
						t.Fatal("selected Program lost its imported dependency")
					}
					for _, load := range []func(ProjectSet, target.Plan, string, bool) (LoadResult, error){session.LoadCLI, session.LoadAPI} {
						binding, err := load(set, plan, dir, serial)
						if err != nil {
							t.Fatal(err)
						}
						seen := make(map[string]bool)
						for index, names := range binding.TargetsByProgram {
							for _, name := range names {
								if seen[name] {
									t.Fatalf("duplicate target %s", name)
								}
								seen[name] = true
								program := binding.Programs[index]
								if program.CanProvideTypeChecker(program.GetSourceFile(name)) != (name != gap.Path) {
									t.Fatalf("wrong checker capability for %s", name)
								}
							}
						}
						if len(seen) != len(plan.Files) || !seen[gap.Path] {
							t.Fatalf("lost lint targets: %v", seen)
						}
					}
				})
			}
		}
	}
}

func TestBuildTargetProjectJSAdmissionDoesNotAdmitImportedRoots(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"main.ts":                `import "./target.js";`,
		"target.js":              `export const target = 1;`,
		"tsconfig-no-js.json":    `{"files":["main.ts"],"compilerOptions":{"noLib":true}}`,
		"tsconfig-allow-js.json": `{"files":["main.ts"],"compilerOptions":{"allowJs":true,"noLib":true}}`,
		"tsconfig-check-js.json": `{"files":["main.ts"],"compilerOptions":{"checkJs":true,"noLib":true}}`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "target.js")),
	}}

	for _, test := range []struct {
		name         string
		project      string
		wantPrograms int
	}{
		{name: "allowJs disabled", project: "./tsconfig-no-js.json", wantPrograms: 0},
		{name: "allowJs enabled", project: "./tsconfig-allow-js.json", wantPrograms: 0},
		{name: "checkJs enabled", project: "./tsconfig-check-js.json", wantPrograms: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			context := newBuildContext(fsys)
			set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig(test.project)}, Targets: plan, Scope: Targeted, SingleThreaded: false})
			if err != nil {
				t.Fatalf("BuildTargetProject: %v", err)
			}
			if set.Len() != test.wantPrograms {
				t.Fatalf("selected Programs = %d, want %d", set.Len(), test.wantPrograms)
			}
		})
	}
}

func TestBuildTargetProjectKeepsDirectRootAndGapPerTarget(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"direct.ts":       `export const direct = 1;`,
		"fallback.ts":     `export const fallback = 1;`,
		"import-main.ts":  `import "./direct"; import "./fallback";`,
		"tsconfig-a.json": `{"files":["import-main.ts"]}`,
		"tsconfig-b.json": `{"files":["direct.ts"]}`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "direct.ts")),
		testLintTarget(fsys, dir, filepath.Join(dir, "fallback.ts")),
	}}
	set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-a.json", "./tsconfig-b.json")}, Targets: plan, Scope: Targeted, SingleThreaded: false})
	if err != nil {
		t.Fatalf("BuildTargetProject: %v", err)
	}
	if set.Len() != 1 {
		t.Fatalf("selected Programs = %d, want only the direct project", set.Len())
	}
	binding, err := sessionForTest(context).LoadAPI(set, plan, dir, false)
	if err != nil {
		t.Fatalf("LoadAPI: %v", err)
	}
	if len(binding.TargetsByProgram) != 2 ||
		len(binding.TargetsByProgram[0]) != 1 ||
		len(binding.TargetsByProgram[1]) != 1 ||
		!strings.HasSuffix(binding.TargetsByProgram[0][0], "/direct.ts") ||
		!strings.HasSuffix(binding.TargetsByProgram[1][0], "/fallback.ts") {
		t.Fatalf("target tiers were reordered by construction timing: %v", binding.TargetsByProgram)
	}
}

func TestBuildTargetProjectBuildsMultipleDirectWinnersInParallel(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"a.ts":            `export const a = 1;`,
		"b.ts":            `export const b = 1;`,
		"tsconfig-a.json": `{"files":["a.ts"],"compilerOptions":{"noLib":true}}`,
		"tsconfig-b.json": `{"files":["b.ts"],"compilerOptions":{"noLib":true}}`,
	})
	dir = tspath.NormalizePath(dir)
	aPath := tspath.ResolvePath(dir, "a.ts")
	bPath := tspath.ResolvePath(dir, "b.ts")
	fsys := &blockingProgramConfigFS{
		FS:         bundled.WrapFS(osvfs.FS()),
		paths:      map[string]struct{}{aPath: {}, bPath: {}},
		waitFor:    2,
		allStarted: make(chan struct{}),
		release:    make(chan struct{}),
	}
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, aPath),
		testLintTarget(fsys, dir, bPath),
	}}
	type result struct {
		set ProjectSet
		err error
	}
	done := make(chan result, 1)
	go func() {
		set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-a.json", "./tsconfig-b.json")}, Targets: plan, Scope: Targeted, SingleThreaded: false})
		done <- result{set: set, err: err}
	}()

	select {
	case <-fsys.allStarted:
		close(fsys.release)
	case <-time.After(5 * time.Second):
		close(fsys.release)
		t.Fatal("direct winner Programs were not built concurrently")
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("BuildTargetProject: %v", got.err)
	}
	if got.set.Len() != 2 {
		t.Fatalf("direct winner Programs = %d, want two", got.set.Len())
	}
	if peak := fsys.peakConcurrency(); peak < 2 {
		t.Fatalf("direct winner build concurrency = %d, want at least two", peak)
	}
}

func TestBuildTargetProjectsDeduplicatesSharedDirectWinnerAcrossOwners(t *testing.T) {
	rootDir := tspath.NormalizePath(t.TempDir())
	childDir := tspath.ResolvePath(rootDir, "child")
	writeProgramTestFiles(t, rootDir, map[string]string{
		"root.ts":        `export const root = 1;`,
		"child/child.ts": `export const child = 1;`,
		"tsconfig.json":  `{"files":["root.ts","child/child.ts"]}`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, rootDir, filepath.Join(rootDir, "root.ts")),
		testLintTarget(fsys, childDir, filepath.Join(childDir, "child.ts")),
	}}
	set, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{
		rootDir:  projectConfig("./tsconfig.json"),
		childDir: projectConfig("../tsconfig.json"),
	}, Targets: plan, Scope: Targeted, SingleThreaded: false})
	if err != nil {
		t.Fatalf("BuildTargetProjects: %v", err)
	}
	if set.Len() != 1 || !slices.Equal(set.targetProjects[plan.Files[0]], []int{0}) || !slices.Equal(set.targetProjects[plan.Files[1]], []int{0}) {
		t.Fatalf("shared direct winner was not deduplicated: Programs=%d candidates=%v", set.Len(), set.targetProjects)
	}
	binding, err := sessionForTest(context).LoadAPI(set, plan, rootDir, false)
	if err != nil {
		t.Fatalf("LoadAPI: %v", err)
	}
	if len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 2 {
		t.Fatalf("shared direct winner lost an owner's target: %v", binding.TargetsByProgram)
	}
}

func TestBuildTargetProjectStreamsConfirmedBuildsDuringRootScan(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a.ts":            `export const a = 1;`,
		"b.ts":            `export const b = 1;`,
		"tsconfig-a.json": `{"files":["a.ts"],"compilerOptions":{"noLib":true}}`,
		"tsconfig-b.json": `{"files":["b.ts"],"compilerOptions":{"noLib":true}}`,
	})
	aPath := tspath.ResolvePath(dir, "a.ts")
	bPath := tspath.ResolvePath(dir, "b.ts")
	fsys := &streamingTargetProjectFS{
		FS:           bundled.WrapFS(osvfs.FS()),
		firstSource:  aPath,
		laterConfig:  tspath.ResolvePath(dir, "tsconfig-b.json"),
		sourceRead:   make(chan struct{}),
		release:      make(chan struct{}),
		laterWaiting: make(chan struct{}),
	}
	context := newBuildContext(fsys)
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, aPath),
		testLintTarget(fsys, dir, bPath),
	}}
	done := make(chan error, 1)
	go func() {
		_, err := sessionForTest(context).buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: projectConfig("./tsconfig-a.json", "./tsconfig-b.json")}, Targets: plan, Scope: Targeted, SingleThreaded: false})
		done <- err
	}()

	select {
	case <-fsys.laterWaiting:
	case <-time.After(5 * time.Second):
		close(fsys.release)
		t.Fatal("root scan did not reach the later config")
	}
	select {
	case <-fsys.sourceRead:
		close(fsys.release)
	case <-time.After(5 * time.Second):
		close(fsys.release)
		t.Fatal("confirmed Program build did not overlap the later root scan")
	}
	if err := <-done; err != nil {
		t.Fatalf("BuildTargetProject: %v", err)
	}
}

func TestBuildTargetProjectUsesFrozenTargetIdentityForMembership(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
	}{
		{
			name: "direct root validation",
			files: map[string]string{
				"target.ts":     `export const target = 1;`,
				"tsconfig.json": `{"files":["target.ts"],"compilerOptions":{"noLib":true}}`,
			},
		},
		{
			name: "unmatched frozen identity stays a gap",
			files: map[string]string{
				"main.ts":       `import "./target";`,
				"target.ts":     `export const target = 1;`,
				"tsconfig.json": `{"files":["main.ts"],"compilerOptions":{"noLib":true}}`,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			projectDir := tspath.NormalizePath(t.TempDir())
			writeProgramTestFiles(t, projectDir, test.files)
			baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			frozenCanonicalPath := tspath.NormalizePath(
				baseFS.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(projectDir, "target.ts"))).AsString(),
			)
			frozenCanonicalParent := tspath.NormalizePath(baseFS.Realpath(tspath.RootedPathFromAbsolute(projectDir)).AsString())

			requestDir := tspath.NormalizePath(t.TempDir())
			requestedPath := tspath.ResolvePath(requestDir, "target.ts")
			liveDir := tspath.NormalizePath(t.TempDir())
			writeProgramTestFiles(t, liveDir, map[string]string{
				"target.ts": `export const replacement = 2;`,
			})
			fsys := &retargetingFrozenTargetFS{
				FS:         baseFS,
				targetPath: requestedPath,
				liveCanonicalPath: tspath.NormalizePath(
					baseFS.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(liveDir, "target.ts"))).AsString(),
				),
			}
			plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: requestedPath,
				CanonicalPath:       frozenCanonicalPath,
				CanonicalParentPath: frozenCanonicalParent}, ConfigDirectory: projectDir,
			}}}

			session := sessionForTest(newBuildContext(fsys))
			set, err := session.buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{projectDir: projectConfig("./tsconfig.json")}, Targets: plan, Scope: Targeted, SingleThreaded: true})
			if err != nil {
				t.Fatalf("BuildTargetProject: %v", err)
			}
			if test.name == "unmatched frozen identity stays a gap" {
				if set.Len() != 0 || fsys.targetCalls != 0 {
					t.Fatalf("unmatched identity selected a project or resolved target: %d / %d", set.Len(), fsys.targetCalls)
				}
				return
			}
			if set.Len() != 1 {
				t.Fatalf("selected projects = %d, want frozen project", set.Len())
			}
			binding, err := session.LoadAPI(set, plan, projectDir, true)
			if err != nil {
				t.Fatalf("LoadAPI: %v", err)
			}
			if len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 1 {
				t.Fatalf("frozen target binding = %v, want one project target", binding.TargetsByProgram)
			}
			if fsys.targetCalls != 0 {
				t.Fatalf("requested target Realpath calls = %d, want frozen identity only", fsys.targetCalls)
			}
		})
	}
}

func TestLoadProgramsKeepsGapAfterImportGraphChange(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"main.ts":       `import "./extra";`,
		"extra.ts":      `export const value = 1;`,
		"tsconfig.json": `{"files":["main.ts"]}`,
	})

	dir = tspath.NormalizePath(dir)
	config := projectConfig("./tsconfig.json")
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	session := NewSession(fsys)
	buildContext := session.context
	set, err := buildProjectsForConfig(dir, config, true, buildContext)
	if err != nil {
		t.Fatalf("initial buildProjectsForConfig: %v", err)
	}
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "extra.ts")),
	}}
	initial, err := loadAPIForTest(set, plan, dir, buildContext, true)
	if err != nil {
		t.Fatalf("initial loadAPIForTest: %v", err)
	}
	if len(initial.Programs) != 2 || len(initial.TargetsByProgram[0]) != 0 || len(initial.TargetsByProgram[1]) != 1 || initial.Programs[1].CanProvideTypeChecker(initial.Programs[1].SourceFiles()[0]) {
		t.Fatalf("import-only target must start as a gap, got targets=%v", initial.TargetsByProgram)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.ts"), []byte(`export const main = 1;`), 0644); err != nil {
		t.Fatalf("rewrite main.ts: %v", err)
	}
	// Production fix passes reuse the run-scoped filesystem and parse caches.
	// Replacing the source-snapshot generation before rebuilding makes the new
	// text/hash visible while retaining content-keyed AST entries for unchanged
	// files.
	session.InvalidateSourceSnapshots()
	rebuilt, err := buildProjectsForConfig(dir, config, true, buildContext)
	if err != nil {
		t.Fatalf("rebuilt buildProjectsForConfig: %v", err)
	}
	afterFix, err := loadAPIForTest(rebuilt, plan, dir, buildContext, true)
	if err != nil {
		t.Fatalf("rebuilt loadAPIForTest: %v", err)
	}
	if len(afterFix.Programs) != 2 || len(afterFix.TargetsByProgram[1]) != 1 {
		t.Fatalf("target must remain in a source-only Program after its importing edge is removed, got targets=%v", afterFix.TargetsByProgram)
	}
}

func TestBuildTargetProjectKeepsGapAfterImportFix(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"main.ts":       `import "./target";`,
		"target.ts":     `export const target = 1;`,
		"tsconfig.json": `{"files":["main.ts"]}`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	context := newBuildContext(fsys)
	session := sessionForTest(context)
	config := projectConfig("./tsconfig.json")
	plan := target.Plan{Files: []target.File{
		testLintTarget(fsys, dir, filepath.Join(dir, "target.ts")),
	}}

	initialSet, err := session.buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: config}, Targets: plan, Scope: Targeted, SingleThreaded: true})
	if err != nil {
		t.Fatalf("initial BuildTargetProject: %v", err)
	}
	initial, err := session.LoadAPI(initialSet, plan, dir, true)
	if err != nil {
		t.Fatalf("initial LoadAPI: %v", err)
	}
	if initialSet.Len() != 0 || len(initial.TargetsByProgram[0]) != 1 || initial.Programs[0].CanProvideTypeChecker(initial.Programs[0].SourceFiles()[0]) {
		t.Fatalf("import-only file was not initially a gap: %v", initial.TargetsByProgram)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.ts"), []byte(`export const main = 1;`), 0o644); err != nil {
		t.Fatalf("rewrite main.ts: %v", err)
	}
	session.InvalidateSourceSnapshots()
	afterFixSet, err := session.buildProjectsForTest(t, ProjectBuildRequest{Configs: map[string]rslintconfig.RslintConfig{dir: config}, Targets: plan, Scope: Targeted, SingleThreaded: true})
	if err != nil {
		t.Fatalf("post-fix BuildTargetProject: %v", err)
	}
	afterFix, err := session.LoadAPI(afterFixSet, plan, dir, true)
	if err != nil {
		t.Fatalf("post-fix LoadAPI: %v", err)
	}
	if afterFixSet.Len() != 0 || len(afterFix.Programs) != 1 || afterFix.Programs[0].CanProvideTypeChecker(afterFix.Programs[0].SourceFiles()[0]) {
		t.Fatalf("removed import did not retain source-only fallback: projects=%d targets=%v", afterFixSet.Len(), afterFix.TargetsByProgram)
	}
}

func TestTargetResolve_DirectoryWalkAvoidsPerTargetRealpath(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"src/a.ts": `export const a = 1;`,
		"src/b.ts": `export const b = 2;`,
	})
	dir = tspath.NormalizePath(dir)
	fileA := tspath.ResolvePath(dir, "src/a.ts")
	fileB := tspath.ResolvePath(dir, "src/b.ts")
	counter := &targetPlanRealpathCountingFS{FS: osvfs.FS(), calls: make(map[string]int)}
	fsys := bundled.WrapFS(cachedvfs.From(counter))

	plan, err := resolveTargetPlanForTest(
		nil,
		rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-debugger": "error"}}},
		dir,
		nil,
		fsys,
		nil,
		[]string{dir},
		true,
	)
	if err != nil {
		t.Fatalf("resolveTargetPlanForTest: %v", err)
	}
	if len(plan.Files) != 2 {
		t.Fatalf("targets = %v, want two files", plan.Files)
	}
	if counter.callCount(fileA) != 0 || counter.callCount(fileB) != 0 {
		t.Fatalf("regular targets performed realpath IO: a=%d b=%d", counter.callCount(fileA), counter.callCount(fileB))
	}
}

func TestTargetResolve_RejectsCanonicalTargetWithDifferentOwners(t *testing.T) {
	sharedDir := t.TempDir()
	writeProgramTestFiles(t, sharedDir, map[string]string{
		"target.ts": `export const value = 1;`,
	})
	ownersRoot := t.TempDir()
	ownerA := filepath.Join(ownersRoot, "owner-a")
	ownerB := filepath.Join(ownersRoot, "owner-b")
	if err := os.MkdirAll(ownerA, 0755); err != nil {
		t.Fatalf("mkdir owner A: %v", err)
	}
	if err := os.MkdirAll(ownerB, 0755); err != nil {
		t.Fatalf("mkdir owner B: %v", err)
	}
	sharedTarget := filepath.Join(sharedDir, "target.ts")
	targetA := filepath.Join(ownerA, "target.ts")
	targetB := filepath.Join(ownerB, "target.ts")
	if err := os.Symlink(sharedTarget, targetA); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(sharedTarget, targetB); err != nil {
		t.Skipf("second symlink unavailable: %v", err)
	}

	ownerA = tspath.NormalizePath(ownerA)
	ownerB = tspath.NormalizePath(ownerB)
	targetA = tspath.NormalizePath(targetA)
	targetB = tspath.NormalizePath(targetB)
	configMap := map[string]rslintconfig.RslintConfig{
		ownerA: {{Rules: rslintconfig.Rules{"no-debugger": "error"}}},
		ownerB: {{Rules: rslintconfig.Rules{"no-console": "error"}}},
	}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))

	_, err := resolveTargetPlanForTest(
		configMap,
		nil,
		tspath.NormalizePath(ownersRoot),
		nil,
		fsys,
		[]string{targetA, targetB},
		nil,
		true,
	)
	if err == nil {
		t.Fatal("expected aliases governed by different configs to be rejected")
		return
	}
	if !strings.Contains(err.Error(), "resolve to the same file") || !strings.Contains(err.Error(), ownerA) || !strings.Contains(err.Error(), ownerB) {
		t.Fatalf("unexpected ownership conflict error: %v", err)
	}
}

func TestPlainProgramSetSkipsInactiveConfigProjects(t *testing.T) {
	root := t.TempDir()
	activeDir := filepath.Join(root, "active")
	inactiveDir := filepath.Join(root, "inactive")
	writeProgramTestFiles(t, root, map[string]string{
		"active/index.ts":      "export const value = 1;\n",
		"active/tsconfig.json": `{"files":["index.ts"]}`,
	})
	if err := os.MkdirAll(inactiveDir, 0o755); err != nil {
		t.Fatalf("mkdir inactive config: %v", err)
	}
	activeDir = tspath.NormalizePath(activeDir)
	inactiveDir = tspath.NormalizePath(inactiveDir)
	configMap := map[string]rslintconfig.RslintConfig{
		activeDir:   projectConfig("./tsconfig.json"),
		inactiveDir: projectConfig("./missing.json"),
	}
	plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: tspath.ResolvePath(activeDir, "index.ts"),
		CanonicalPath: tspath.ResolvePath(activeDir, "index.ts")}, ConfigDirectory: activeDir,
	}}}
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	emptySet, err := sessionForTest(newBuildContext(fsys)).buildProjectsForTest(t, ProjectBuildRequest{Configs: configMap, Targets: target.Plan{}, Scope: ActiveOwners, SingleThreaded: true})
	if err != nil || len(emptySet.compilerPrograms) != 0 {
		t.Fatalf("an empty target plan must not build config projects: programs=%d err=%v", len(emptySet.compilerPrograms), err)
	}

	builders := []struct {
		name  string
		build func(*Session) (ProjectSet, error)
	}{
		{
			name: "all projects from active owners",
			build: func(session *Session) (ProjectSet, error) {
				return session.buildProjectsForTest(t, ProjectBuildRequest{Configs: configMap, Targets: plan, Scope: ActiveOwners, SingleThreaded: true})
			},
		},
		{
			name: "targeted projects from active owners",
			build: func(session *Session) (ProjectSet, error) {
				return session.buildProjectsForTest(t, ProjectBuildRequest{Configs: configMap, Targets: plan, Scope: Targeted, SingleThreaded: true})
			},
		},
	}
	for _, builder := range builders {
		t.Run(builder.name, func(t *testing.T) {
			set, err := builder.build(sessionForTest(newBuildContext(fsys)))
			if err != nil || len(set.compilerPrograms) != 1 {
				t.Fatalf("plain lint should build only the active config Program: programs=%d err=%v", len(set.compilerPrograms), err)
			}
		})
	}
	if _, err := sessionForTest(newBuildContext(fsys)).buildProjectsForTest(t, ProjectBuildRequest{Configs: configMap, Scope: AllDeclared, SingleThreaded: true}); err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Fatalf("the all-project type-check scope must still reject the inactive missing project, got %v", err)
	}
}

type canonicalIdentityTestFS struct {
	vfs.FS
	realPaths map[string]string
}

type exactCaseProgramFS struct {
	vfs.FS
	files map[string]string
}

func (fs *exactCaseProgramFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}
func (fs *exactCaseProgramFS) FileExists(filePath tspath.RootedFilePath) bool {
	if _, ok := fs.files[tspath.NormalizePath(filePath.AsString())]; ok {
		return true
	}
	return fs.FS.FileExists(filePath)
}
func (fs *exactCaseProgramFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	if content, ok := fs.files[tspath.NormalizePath(filePath.AsString())]; ok {
		return content, true
	}
	return fs.FS.ReadFile(filePath)
}
func (fs *exactCaseProgramFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	if _, ok := fs.files[normalized]; ok {
		return tspath.RootedPath(normalized)
	}
	return fs.FS.Realpath(filePath)
}

func (fs *canonicalIdentityTestFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}
func (fs *canonicalIdentityTestFS) FileExists(tspath.RootedFilePath) bool { return true }
func (fs *canonicalIdentityTestFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	if realPath := fs.realPaths[normalized]; realPath != "" {
		return tspath.RootedPathFromAbsolute(realPath)
	}
	return tspath.RootedPath(normalized)
}

func TestTargetResolve_UsesCanonicalIdentityInsteadOfGlobalCaseFlag(t *testing.T) {
	configDir := "C:/Repo"
	upper := "C:/Repo/Src/A.ts"
	lower := "c:/repo/src/a.ts"
	config := rslintconfig.RslintConfig{{}}

	t.Run("same canonical path is deduplicated", func(t *testing.T) {
		fsys := &canonicalIdentityTestFS{
			FS: osvfs.FS(),
			realPaths: map[string]string{
				upper: "C:/Repo/Src/A.ts",
				lower: "C:/Repo/Src/A.ts",
			},
		}
		plan, err := resolveTargetPlanForTest(nil, config, configDir, nil, fsys, []string{upper, lower}, nil, true)
		if err != nil || len(plan.Files) != 1 {
			t.Fatalf("same canonical target should be deduplicated: targets=%v err=%v", plan.Files, err)
		}
	})

	t.Run("distinct canonical paths remain distinct", func(t *testing.T) {
		fsys := &canonicalIdentityTestFS{
			FS: osvfs.FS(),
			realPaths: map[string]string{
				upper: upper,
				lower: lower,
			},
		}
		plan, err := resolveTargetPlanForTest(nil, config, configDir, nil, fsys, []string{upper, lower}, nil, true)
		if err != nil || len(plan.Files) != 2 {
			t.Fatalf("global case behavior must not merge distinct physical paths: targets=%v err=%v", plan.Files, err)
		}
	})
}

func TestLoadProgramsRejectsCaseFoldedSourceWithDifferentCanonicalIdentity(t *testing.T) {
	configDir := "/repo"
	upper := "/repo/Source.ts"
	lower := "/repo/source.ts"
	fsys := &exactCaseProgramFS{
		FS: osvfs.FS(),
		files: map[string]string{
			upper: "export const upper = 1;\n",
			lower: "export const lower = 2;\n",
		},
	}
	host := hostfs.CreateCompilerHost(configDir, fsys)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		NoLib:     core.TSTrue,
		NoResolve: core.TSTrue,
	}, []string{upper}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	if source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(lower)); source == nil || source.FileName().AsString() != upper {
		t.Fatalf("fixture must exercise case-folded Program lookup, got %v", source)
	}

	set := ProjectSet{
		compilerPrograms: []*compiler.Program{program},
		configOrders:     []configOrders{{configDir: 0}},
	}
	plan := target.Plan{Files: []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: lower,
		CanonicalPath: lower}, ConfigDirectory: configDir,
	}}}
	binding, err := loadAPIForTest(set, plan, configDir, newBuildContext(fsys), true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.compilerPrograms) != 2 || len(binding.TargetsByProgram[0]) != 0 {
		t.Fatalf("lower-case target must not bind to the distinct upper-case source: %+v", binding.TargetsByProgram)
	}
	if got := binding.TargetsByProgram[1]; len(got) != 1 || got[0] != lower {
		t.Fatalf("lower-case target must bind to its exact compatibility source, got %v", got)
	}
}

func TestBuildProjectsRejectsCaseFoldedServiceSourceWithDifferentCanonicalIdentity(t *testing.T) {
	configDir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	upper := tspath.ResolvePath(configDir, "Source.ts")
	lower := tspath.ResolvePath(configDir, "source.ts")
	safe := tspath.ResolvePath(configDir, "safe/file.ts")
	fsys := &exactCaseProgramFS{
		FS: osvfs.FS(),
		files: map[string]string{
			configDir + "/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["Source.ts"]}`,
			upper:                        "export const upper = 1;\n",
			lower:                        "export const lower = 2;\n",
			tspath.ResolvePath(configDir, "safe/tsconfig.json"): `{"compilerOptions":{"noLib":true},"files":["file.ts"]}`,
			safe: "export const safe = 3;\n",
		},
	}
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)},
	}}}
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{Config: config, ConfigDirectory: configDir, FS: fsys, Files: rslintconfig.ResolveFileIdentities([]string{lower, safe}, fsys)}))
	if err != nil || len(plan.Files) != 2 {
		t.Fatalf("fixture must retain the distinct physical target: files=%v error=%v", plan.Files, err)
	}
	configs := map[string]rslintconfig.RslintConfig{configDir: config}
	resolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner: configs, DefaultRootDirectory: configDir, FS: fsys,
		PathSpaces: plan.PathSpaces(), Catalog: ruleruntime.NewCatalog(),
	})
	policies, err := resolver.ProjectPolicies(plan.Files, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []ProjectScope{AllDeclared, ActiveOwners, Targeted} {
		t.Run(strconv.Itoa(int(scope)), func(t *testing.T) {
			projects, err := NewSession(fsys).buildProjectsWithOptionsForTest(t,
				map[string]rslintconfig.RslintConfig{configDir: config}, plan, scope, true)
			if err == nil || !strings.Contains(err.Error(), "was absent") || !strings.Contains(err.Error(), lower) {
				t.Fatalf("case-folded source escaped selected-root validation: projects=%d error=%v", projects.Len(), err)
			}
			loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
				Configs: configs, Targets: plan, Policies: policies, Scope: scope, SingleThreaded: true,
			}, configDir, false)
			if err != nil || len(loads) != 0 {
				t.Fatalf("deferred loading must retain authoritative service-source validation: loads=%d error=%v", len(loads), err)
			}
		})
	}
}

func TestLoadProgramsSplitsCompatibilityProgramsForCaseFoldedPathCollisions(t *testing.T) {
	configDir := "/repo"
	upper := "/repo/Source.ts"
	lower := "/repo/source.ts"
	fsys := &exactCaseProgramFS{
		FS: osvfs.FS(),
		files: map[string]string{
			upper: "export const upper = 1;\n",
			lower: "export const lower = 2;\n",
		},
	}
	plan := target.Plan{Files: []target.File{
		{PathIdentity: rslintconfig.PathIdentity{Path: upper, CanonicalPath: upper}, ConfigDirectory: configDir},
		{PathIdentity: rslintconfig.PathIdentity{Path: lower, CanonicalPath: lower}, ConfigDirectory: configDir},
	}}
	binding, err := loadAPIForTest(ProjectSet{}, plan, configDir, newBuildContext(fsys), true)
	if err != nil {
		t.Fatalf("loadAPIForTest: %v", err)
	}
	if len(binding.compilerPrograms) != 2 || len(binding.TargetsByProgram) != 2 {
		t.Fatalf("case-folded root names require separate compatibility Programs, got %d", len(binding.compilerPrograms))
	}
	bound := []string{binding.TargetsByProgram[0][0], binding.TargetsByProgram[1][0]}
	slices.Sort(bound)
	want := []string{upper, lower}
	slices.Sort(want)
	if !slices.Equal(bound, want) {
		t.Fatalf("compatibility Programs must preserve both exact source identities: got %v want %v", bound, want)
	}
}

func TestProgramInputsKeepFrozenDirectoryAcrossGenerations(t *testing.T) {
	for _, mode := range []string{"explicit", "service", "root override", "source only API", "source only CLI", "type-check-only"} {
		t.Run(mode, func(t *testing.T) {
			root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
			first, replacement := tspath.ResolvePath(root, "first"), tspath.ResolvePath(root, "replacement")
			const firstSource = "export const fromFirst: string = 1; debugger;\n"
			const replacementSource = "export const fromReplacement = 2;\n"
			for directory, content := range map[string]string{first: firstSource, replacement: replacementSource} {
				writeProgramTestFiles(t, directory, map[string]string{
					"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["source.ts"]}`,
					"source.ts":     content,
				})
			}
			alias := tspath.ResolvePath(root, "alias")
			if err := os.Symlink(first, alias); err != nil {
				t.Skipf("directory symlink unavailable: %v", err)
			}
			entry := rslintconfig.ConfigEntry{Rules: rslintconfig.Rules{"no-debugger": "error"}}
			if !strings.HasPrefix(mode, "source only") {
				options := &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"tsconfig.json"}}
				if mode == "service" {
					options.Project = nil
					options.ProjectService = rslintconfig.BoolPtr(true)
				}
				if mode == "root override" {
					options.TsconfigRootDir = &alias
				}
				entry.LanguageOptions = &rslintconfig.LanguageOptions{ParserOptions: options}
			}
			entries := rslintconfig.RslintConfig{entry}
			configs := map[string]rslintconfig.RslintConfig{alias: entries}
			fsys := bundled.WrapFS(osvfs.FS())
			input := rslintconfig.FreezeFileIdentity(tspath.ResolvePath(alias, "source.ts"), fsys)
			spaces := rslintconfig.NewPathSpaceSnapshot(configs, fsys, rslintconfig.ResolveDirectoryIdentities([]string{alias}, fsys)...)
			policy := rslintconfig.CollectGitPolicy(entries, alias, fsys, []rslintconfig.PathIdentity{input}, nil)
			plan, err := target.Resolve(target.Request{ConfigMap: configs, FS: fsys, Files: []rslintconfig.PathIdentity{input}, GitPolicy: policy, PathSpaces: spaces})
			if err != nil || len(plan.Files) != 1 {
				t.Fatalf("resolve frozen target: files=%v error=%v", plan.Files, err)
			}
			resolver := configLint.NewResolver(configLint.ResolverOptions{ConfigsByOwner: configs, DefaultRootDirectory: alias, FS: fsys, PathSpaces: plan.PathSpaces(), GitPolicy: plan.GitPolicy(), Catalog: testRuleCatalog()})
			policies, err := resolver.ProjectPolicies(plan.Files, true)
			if err != nil {
				t.Fatal(err)
			}
			request := ProjectBuildRequest{Configs: configs, Targets: plan, Policies: policies, Scope: Targeted, SingleThreaded: true}
			frozenFiles := plan.Files
			if mode == "type-check-only" {
				request.Scope = AllDeclared
				request.Targets = target.Plan{}
				request.Policies = nil
				frozenFiles = nil
			}
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(replacement, alias); err != nil {
				t.Fatal(err)
			}
			frozen, err := WithFrozenIO(fsys, spaces, frozenFiles)
			if err != nil {
				t.Fatal(err)
			}
			for _, directory := range []string{alias, alias + "/"} {
				if got := frozen.Realpath(tspath.RootedPath(directory)); got.AsString() != first {
					t.Fatalf("directory spelling escaped frozen input: Realpath(%q) = %q, want %q", directory, got, first)
				}
			}
			assertGeneration := func(generationFS vfs.FS, want string) {
				t.Helper()
				session := NewSession(generationFS)
				projects, err := session.BuildProjects(request)
				if err != nil {
					t.Fatal(err)
				}
				programs := projects.Programs()
				if mode != "type-check-only" {
					var binding LoadResult
					if mode == "source only CLI" {
						binding, err = session.LoadCLI(projects, plan, alias, true)
					} else {
						binding, err = session.LoadAPI(projects, plan, alias, true)
					}
					if err != nil {
						t.Fatal(err)
					}
					programs = binding.Programs
				}
				found := false
				for _, program := range programs {
					for _, source := range program.SourceFiles() {
						if tspath.GetBaseFileName(source.FileName().AsString()) != "source.ts" {
							continue
						}
						found = true
						if source.Text() != want || source.FileName().AsString() != input.Path {
							t.Errorf("generation crossed frozen input: source=%q text=%q; want source=%q text=%q", source.FileName(), source.Text(), input.Path, want)
						}
					}
				}
				if !found {
					t.Fatal("captured source absent from every Program")
				}
			}
			assertGeneration(frozen, firstSource)
			for _, text := range []string{sourcebom.BOM + "export const round = 1;\n", "export const round = 2;\n"} {
				overlay := hostfs.NewOverlayVFS(frozen, map[string]string{input.Path: text, input.CanonicalPath: text})
				assertGeneration(overlay, strings.TrimPrefix(text, sourcebom.BOM))
				for _, path := range []string{input.Path, input.CanonicalPath} {
					if sourcebom.SourceHasBOM(overlay, path) != strings.HasPrefix(text, sourcebom.BOM) {
						t.Errorf("generation lost BOM for %q", path)
					}
				}
			}
			if got, _ := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(replacement, "source.ts"))); got != replacementSource {
				t.Fatalf("memory generations changed replacement disk source: %q", got)
			}
		})
	}
}

func TestProgramInputsKeepFrozenLeafAndAuthoredLanguage(t *testing.T) {
	for _, mode := range []string{"source only API", "source only CLI", "physical project root"} {
		t.Run(mode, func(t *testing.T) {
			root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
			owner, original, replacement := tspath.ResolvePath(root, "owner"), tspath.ResolvePath(root, "original"), tspath.ResolvePath(root, "replacement")
			const text = "export const value: number = 1;\n"
			writeProgramTestFiles(t, owner, map[string]string{"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["source.ts"]}`})
			writeProgramTestFiles(t, original, map[string]string{"source.txt": text, "sibling.ts": "original sibling"})
			writeProgramTestFiles(t, replacement, map[string]string{"source.txt": "replacement source", "sibling.ts": "replacement sibling"})
			alias := tspath.ResolvePath(root, "alias")
			if err := os.Symlink(owner, alias); err != nil {
				t.Skipf("directory symlink unavailable: %v", err)
			}
			leaf := tspath.ResolvePath(owner, "source.ts")
			if err := os.Symlink(tspath.ResolvePath(original, "source.txt"), leaf); err != nil {
				t.Skipf("file symlink unavailable: %v", err)
			}
			entries := rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-debugger": "error"}}}
			if mode == "physical project root" {
				entries[0].LanguageOptions = &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{tspath.ResolvePath(owner, "tsconfig.json")},
				}}
			}
			configs := map[string]rslintconfig.RslintConfig{alias: entries}
			fsys := bundled.WrapFS(osvfs.FS())
			input := rslintconfig.FreezeFileIdentity(tspath.ResolvePath(alias, "source.ts"), fsys)
			spaces := rslintconfig.NewPathSpaceSnapshot(configs, fsys)
			plan, err := target.Resolve(target.Request{ConfigMap: configs, FS: fsys, Files: []rslintconfig.PathIdentity{input}, PathSpaces: spaces,
				GitPolicy: rslintconfig.CollectGitPolicy(entries, alias, fsys, []rslintconfig.PathIdentity{input}, nil)})
			if err != nil || len(plan.Files) != 1 {
				t.Fatalf("resolve frozen target: files=%v error=%v", plan.Files, err)
			}
			if err := os.Remove(leaf); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tspath.ResolvePath(replacement, "source.txt"), leaf); err != nil {
				t.Fatal(err)
			}
			frozen, err := WithFrozenIO(fsys, spaces, plan.Files)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{input.Path, leaf, input.CanonicalPath} {
				if got, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(path)); !ok || got != text || frozen.Realpath(tspath.RootedPathFromAbsolute(path)).AsString() != input.CanonicalPath {
					t.Errorf("frozen leaf IO for %q = %q, %v, %q", path, got, ok, frozen.Realpath(tspath.RootedPathFromAbsolute(path)))
				}
			}
			if got, _ := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(replacement, "sibling.ts"))); got != "replacement sibling" {
				t.Fatalf("canonical file identity leaked into unrelated directory mapping: %q", got)
			}
			assertGeneration := func(generationFS vfs.FS, want string) {
				t.Helper()
				session := NewSession(generationFS)
				projects, err := session.buildProjectsWithOptionsForTest(t, configs, plan, Targeted, true)
				if err != nil {
					t.Fatal(err)
				}
				var binding LoadResult
				if mode == "source only CLI" {
					binding, err = session.LoadCLI(projects, plan, alias, true)
				} else {
					binding, err = session.LoadAPI(projects, plan, alias, true)
				}
				if err != nil || len(binding.Programs) != 1 {
					t.Fatalf("bind frozen leaf: programs=%d error=%v", len(binding.Programs), err)
				}
				wantName := input.Path
				if mode == "physical project root" {
					wantName = leaf
				}
				source := binding.Programs[0].GetSourceFile(wantName)
				if source == nil || source.Text() != strings.TrimPrefix(want, sourcebom.BOM) || source.FileName().AsString() != wantName {
					t.Fatalf("authored .ts root lost its source/name: %v", source)
				}
				if diagnostics := binding.Programs[0].SyntacticDiagnostics(context.Background(), source); len(diagnostics) != 0 {
					t.Fatalf("authored .ts root was parsed using canonical .txt language: %v", diagnostics)
				}
				for _, path := range []string{input.Path, leaf, input.CanonicalPath} {
					if got, ok := session.FS().ReadFile(tspath.RootedFilePathFromAbsolute(path)); !ok || got != source.Text() || sourcebom.SourceHasBOM(session.FS(), path) != strings.HasPrefix(want, sourcebom.BOM) {
						t.Errorf("generation lost frozen leaf text/BOM at %q: text=%q readable=%v", path, got, ok)
					}
				}
			}
			assertGeneration(frozen, text)
			for _, fixed := range []string{sourcebom.BOM + "export const value: number = 2;\n", "export const value: number = 3;\n"} {
				// The physical project root uses the third, Git-coordinate spelling.
				// Its overlay lookup must follow the frozen realpath to these keys.
				assertGeneration(hostfs.NewOverlayVFS(frozen, map[string]string{input.Path: fixed, input.CanonicalPath: fixed}), fixed)
			}
		})
	}
}

func TestProgramInputsPreserveLexicalTsconfigExtendsSibling(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	physical := tspath.ResolvePath(root, "physical/project")
	lexical := tspath.ResolvePath(root, "lexical/project")
	writeProgramTestFiles(t, physical, map[string]string{
		"tsconfig.json": `{"extends":"../outside/base.json","files":["source.ts"]}`,
		"source.ts":     "export const value = 1;\n",
	})
	writeProgramTestFiles(t, tspath.ResolvePath(root, "physical/outside"), map[string]string{"base.json": `{"compilerOptions":{"strict":false,"noLib":true}}`})
	writeProgramTestFiles(t, tspath.ResolvePath(root, "lexical/outside"), map[string]string{"base.json": `{"compilerOptions":{"strict":true,"noLib":true}}`})
	if err := os.Symlink(physical, lexical); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	fsys := bundled.WrapFS(osvfs.FS())
	configs := map[string]rslintconfig.RslintConfig{lexical: projectConfig("tsconfig.json")}
	frozen, err := WithFrozenIO(fsys, rslintconfig.NewPathSpaceSnapshot(configs, fsys), nil)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := NewSession(frozen).BuildProjects(ProjectBuildRequest{Configs: configs, Scope: AllDeclared, SingleThreaded: true})
	if err != nil || len(projects.Programs()) != 1 {
		t.Fatalf("build aliased config: programs=%d error=%v", projects.Len(), err)
	}
	program := projects.Programs()[0]
	if program.Options().Strict != core.TSTrue || program.Options().ConfigFilePath.AsString() != tspath.ResolvePath(lexical, "tsconfig.json") {
		t.Fatalf("extends used physical sibling or flattened config name: strict=%v config=%q", program.Options().Strict, program.Options().ConfigFilePath)
	}
}

func TestProgramInputsKeepFrozenNativeCaseAliases(t *testing.T) {
	fsys := bundled.WrapFS(osvfs.FS())
	if fsys.CaseSensitivity().IsCaseSensitive() {
		t.Skip("filesystem is case-sensitive")
	}
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	first, second := tspath.ResolvePath(root, "first"), tspath.ResolvePath(root, "second")
	writeProgramTestFiles(t, first, map[string]string{"tsconfig.json": "FIRST", "only-first.ts": ""})
	writeProgramTestFiles(t, second, map[string]string{"tsconfig.json": "SECOND", "source.ts": "SECOND SOURCE", "only-second.ts": ""})
	original := tspath.ResolvePath(root, "original.txt")
	if err := os.WriteFile(original, []byte("FIRST SOURCE"), 0o644); err != nil {
		t.Fatal(err)
	}
	leaf := tspath.ResolvePath(first, "source.ts")
	if err := os.Symlink(original, leaf); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}
	alias, alternate := tspath.ResolvePath(root, "Alias"), tspath.ResolvePath(root, "alias")
	if err := os.Symlink(first, alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	if got, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(alias, "tsconfig.json"))); !ok || got != "FIRST" {
		t.Fatalf("initial alias does not read the first directory: %q, %v", got, ok)
	}
	if got, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(alternate, "tsconfig.json"))); !ok || got != "FIRST" {
		t.Skip("filesystem does not resolve the two alias spellings equivalently")
	}
	spaces := rslintconfig.NewPathSpaceSnapshot(map[string]rslintconfig.RslintConfig{alias: {{}}}, fsys)
	input := rslintconfig.FreezeFileIdentity(tspath.ResolvePath(alias, "source.ts"), fsys)
	withoutTargets, err := WithFrozenIO(fsys, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	withTargets, err := WithFrozenIO(fsys, spaces, []target.File{{PathIdentity: input, ConfigDirectory: alias}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(leaf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tspath.ResolvePath(second, "source.ts"), leaf); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, alternate, alias + "/", alternate + "/"} {
		if got := tspath.NormalizePath(fsys.Realpath(tspath.RootedPath(path)).AsString()); got != second {
			t.Fatalf("alias did not move to the second directory: %q", got)
		}
		if got, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(path, "tsconfig.json"))); !ok || got != "SECOND" {
			t.Fatalf("unfrozen control did not read the replacement: %q, %v", got, ok)
		}
		for _, frozen := range []vfs.FS{withoutTargets, withTargets} {
			if got, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(path, "tsconfig.json"))); !ok || got != "FIRST" {
				t.Errorf("case spelling escaped frozen directory: %q = %q, %v", path, got, ok)
			}
			entries := frozen.GetAccessibleEntries(tspath.RootedDirectoryPath(path))
			if !slices.Contains(entries.Files, "only-first.ts") || slices.Contains(entries.Files, "only-second.ts") || frozen.Realpath(tspath.RootedPath(path)).AsString() != first {
				t.Errorf("case spelling escaped frozen directory metadata: %q entries=%v realpath=%q", path, entries.Files, frozen.Realpath(tspath.RootedPath(path)))
			}
		}
	}
	mixedSource := tspath.ResolvePath(alternate, "SOURCE.ts")
	if got, ok := withTargets.ReadFile(tspath.RootedFilePathFromAbsolute(mixedSource)); !ok || got != "FIRST SOURCE" || withTargets.Realpath(tspath.RootedPathFromAbsolute(mixedSource)).AsString() != input.CanonicalPath {
		t.Fatalf("case spelling escaped frozen leaf identity: text=%q readable=%v realpath=%q", got, ok, withTargets.Realpath(tspath.RootedPathFromAbsolute(mixedSource)))
	}
}

type frozenCaseFlagFS struct {
	vfs.FS
	caseSensitive bool
}

func (fs *frozenCaseFlagFS) CaseSensitivity() tspath.CaseSensitivity {
	if fs.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func TestProgramInputsOnlyFoldUnambiguousNativeCaseIdentities(t *testing.T) {
	for _, caseSensitive := range []bool{true, false} {
		for _, conflicting := range []bool{false, true} {
			t.Run(fmt.Sprintf("caseSensitive=%v/conflicting=%v", caseSensitive, conflicting), func(t *testing.T) {
				directories := []rslintconfig.DirectoryIdentity{{LexicalPath: "/input/Anchor", CanonicalPath: "/captured/first"}}
				files := []target.File{{PathIdentity: rslintconfig.PathIdentity{Path: "/input/File.ts", CanonicalPath: "/captured/first.ts"}}}
				if conflicting {
					directories = append(directories, rslintconfig.DirectoryIdentity{LexicalPath: "/input/anchor", CanonicalPath: "/captured/second"})
					files = append(files, target.File{PathIdentity: rslintconfig.PathIdentity{Path: "/input/file.ts", CanonicalPath: "/captured/second.ts"}})
				}
				spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, directories...)
				values := spaces.DirectoryIdentities()
				values[0].CanonicalPath = "/unrelated"
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, files)
				if err != nil {
					t.Fatal(err)
				}
				view := frozen.(*frozenFileSystem)
				for _, directory := range directories {
					if got := view.ioPath(directory.LexicalPath + "/source.ts"); got != directory.CanonicalPath+"/source.ts" {
						t.Errorf("exact directory identity changed: %q", got)
					}
				}
				for _, file := range files {
					if got := view.ioPath(file.Path); got != file.CanonicalPath {
						t.Errorf("exact file identity changed: %q", got)
					}
				}
				wantDirectory, wantFile := "/input/aNcHoR/source.ts", "/input/fIlE.ts"
				if !caseSensitive && !conflicting {
					wantDirectory, wantFile = "/captured/first/source.ts", "/captured/first.ts"
				}
				if got := view.ioPath("/input/aNcHoR/source.ts"); got != wantDirectory {
					t.Errorf("directory case fallback = %q, want %q", got, wantDirectory)
				}
				if got := view.ioPath("/input/fIlE.ts"); got != wantFile {
					t.Errorf("file case fallback = %q, want %q", got, wantFile)
				}
			})
		}
	}
}

func TestProgramInputsPreserveFrozenMappingPrecedence(t *testing.T) {
	for _, test := range []struct {
		name        string
		directories []rslintconfig.DirectoryIdentity
		files       []target.File
		queries     map[string]string
	}{
		{
			name: "self directory shields descendants from outer alias",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/input", CanonicalPath: "/physical"},
				{LexicalPath: "/input/nested", CanonicalPath: "/input/nested"},
			},
			queries: map[string]string{"/input/nested/dependency.ts": "/input/nested/dependency.ts"},
		},
		{
			name: "canonical file wins over another lexical alias",
			files: []target.File{
				{PathIdentity: rslintconfig.PathIdentity{Path: "/input/source.ts", CanonicalPath: "/physical/source.ts"}},
				{PathIdentity: rslintconfig.PathIdentity{Path: "/physical/source.ts", CanonicalPath: "/other/source.ts"}},
			},
			queries: map[string]string{"/physical/source.ts": "/physical/source.ts", "/input/source.ts": "/physical/source.ts"},
		},
		{
			name: "nearest folded directory wins over exact ancestor",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/input", CanonicalPath: "/input"},
				{LexicalPath: "/input/Alias", CanonicalPath: "/captured"},
			},
			queries: map[string]string{"/input/alias/package.json": "/captured/package.json"},
		},
		{
			name: "ambiguous folded directory falls back to ancestor",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/input", CanonicalPath: "/fallback"},
				{LexicalPath: "/input/Anchor", CanonicalPath: "/input/Anchor"},
				{LexicalPath: "/input/anchor", CanonicalPath: "/other"},
			},
			queries: map[string]string{"/input/Anchor/source.ts": "/input/Anchor/source.ts", "/input/aNcHoR/source.ts": "/fallback/aNcHoR/source.ts"},
		},
		{
			name:        "Unicode folding changes prefix byte length",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "/input/k/Anchor", CanonicalPath: "/captured"}},
			queries:     map[string]string{"/input/\u212A/anchor/deep/source.ts": "/captured/deep/source.ts"},
		},
		{
			name: "normalize before selecting directory",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/input", CanonicalPath: "/input"},
				{LexicalPath: "/input/alias", CanonicalPath: "/physical"},
			},
			queries: map[string]string{"/input/alias/../outside/base.json": "/input/outside/base.json", "/input/child/": "/input/child"},
		},
		{
			name:        "trailing separator addresses the nearest alias",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "/input/alias", CanonicalPath: "/captured"}},
			queries:     map[string]string{"/input/alias/": "/captured"},
		},
		{
			name:        "relative directory keeps identity key normalization",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "relative/Src", CanonicalPath: "/captured"}},
			queries:     map[string]string{"relative/Src/": "/captured", "relative/src/dependency.ts": "/captured/dependency.ts"},
		},
		{
			name:        "drive identity retains directory casing",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "c:/Repo", CanonicalPath: "C:/Repo"}},
			queries:     map[string]string{`c:\Repo\child.ts`: "C:/Repo/child.ts", "c:/outside/child.ts": "c:/outside/child.ts"},
		},
		{
			name:        "UNC self directory keeps share boundary",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "//server/share", CanonicalPath: "//server/share"}},
			queries:     map[string]string{"//server/share/child.ts": "//server/share/child.ts", "//server/other/child.ts": "//server/other/child.ts"},
		},
		{
			name:        "filesystem root keeps its separator",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "/", CanonicalPath: "/"}},
			queries:     map[string]string{"/": "/", "/child/": "/child"},
		},
		{
			name: "compressed suffix does not introduce drive or dynamic roots",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/Users/Dev/C:", CanonicalPath: "/captured/drive"},
				{LexicalPath: "/Users/Dev/^", CanonicalPath: "/captured/dynamic"},
			},
			queries: map[string]string{"/Users/Dev/c:/child.ts": "/captured/drive/child.ts", "/users/dev/^/child.ts": "/captured/dynamic/child.ts"},
		},
		{
			name:        "compressed shortest anchor and trailing separator",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "/Users/Dev/Anchor", CanonicalPath: "/captured"}},
			queries:     map[string]string{"/Users/Dev/anchor": "/captured", "/Users/Dev/anchor/": "/captured", "/elsewhere/anchor/child.ts": "/elsewhere/anchor/child.ts"},
		},
		{
			name:        "compressed Unicode prefix changes byte length",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "/Users/\u212A/Anchor", CanonicalPath: "/captured"}},
			queries:     map[string]string{"/Users/k/anchor/child.ts": "/captured/child.ts", "/Users/\u212A/anchor/child.ts": "/captured/child.ts"},
		},
		{
			name: "compressed Unicode suffix changes byte length",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/Users/Dev/k/Anchor", CanonicalPath: "/captured"},
				{LexicalPath: "/Users/Dev/Other", CanonicalPath: "/other"},
			},
			queries: map[string]string{"/Users/Dev/\u212A/anchor/deep/child.ts": "/captured/deep/child.ts"},
		},
		{
			name: "compressed nearest folded anchor precedes exact ancestor",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/Users/Dev/Base", CanonicalPath: "/fallback"},
				{LexicalPath: "/Users/Dev/Base/Alias", CanonicalPath: "/captured"},
			},
			queries: map[string]string{"/Users/Dev/Base/alias/package.json": "/captured/package.json"},
		},
		{
			name: "compressed ambiguous parents retain exact priority and ancestor fallback",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/Users/Dev/Base", CanonicalPath: "/fallback"},
				{LexicalPath: "/Users/Dev/Base/Anchor", CanonicalPath: "/first"},
				{LexicalPath: "/Users/Dev/Base/anchor", CanonicalPath: "/second"},
			},
			queries: map[string]string{"/Users/Dev/Base/Anchor/child.ts": "/first/child.ts", "/Users/Dev/Base/aNcHoR/child.ts": "/fallback/aNcHoR/child.ts"},
		},
		{
			name: "compressed ambiguous files retain exact priority",
			files: []target.File{
				{PathIdentity: rslintconfig.PathIdentity{Path: "/Users/Dev/File.ts", CanonicalPath: "/Users/Dev/first.ts"}},
				{PathIdentity: rslintconfig.PathIdentity{Path: "/Users/Dev/file.ts", CanonicalPath: "/Users/Dev/second.ts"}},
			},
			queries: map[string]string{"/Users/Dev/File.ts": "/Users/Dev/first.ts", "/Users/Dev/fIlE.ts": "/Users/Dev/fIlE.ts", "/Users/Dev/first.ts": "/Users/Dev/first.ts"},
		},
		{
			name: "mixed POSIX and UNC server roots retain full keys",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/Repo", CanonicalPath: "/Repo"},
				{LexicalPath: "//Server/", CanonicalPath: "/captured"},
			},
			queries: map[string]string{"//server/share/child.ts": "/captured/share/child.ts"},
		},
		{
			name: "different UNC server roots retain full keys",
			directories: []rslintconfig.DirectoryIdentity{
				{LexicalPath: "//First/", CanonicalPath: "/first"},
				{LexicalPath: "//Second/", CanonicalPath: "/second"},
			},
			queries: map[string]string{"//first/share/child.ts": "/first/share/child.ts", "//second/share/child.ts": "/second/share/child.ts"},
		},
		{
			name:        "drive root retains full keys",
			directories: []rslintconfig.DirectoryIdentity{{LexicalPath: "C:/", CanonicalPath: "/captured"}},
			queries:     map[string]string{"c:/child.ts": "/captured/child.ts"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, test.directories...)
			frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS()}, spaces, test.files)
			if err != nil {
				t.Fatal(err)
			}
			view := frozen.(*frozenFileSystem)
			for path, want := range test.queries {
				if got := view.ioPath(path); got != want {
					t.Errorf("ioPath(%q) = %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestProgramInputsKeepSelfFileIdentityForFixOverlay(t *testing.T) {
	const source, alternate, replacement = "/repo/source.ts", "/repo/SOURCE.ts", "/replacement/source.ts"
	fsys := &canonicalIdentityTestFS{FS: osvfs.FS(), realPaths: make(map[string]string)}
	frozen, err := WithFrozenIO(fsys, rslintconfig.NewPathSpaceSnapshot(nil, nil), []target.File{{
		PathIdentity: rslintconfig.PathIdentity{Path: source, CanonicalPath: source, CanonicalParentPath: "/repo"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	fsys.realPaths[source], fsys.realPaths[alternate] = replacement, replacement
	if fsys.Realpath(alternate) != replacement || frozen.Realpath(alternate) != source {
		t.Fatal("self file identity was re-observed after the namespace changed")
	}
	const fixed = "export const fixed = 1;\n"
	overlay := hostfs.NewOverlayVFS(frozen, map[string]string{source: sourcebom.BOM + fixed})
	if text, ok := overlay.ReadFile(alternate); !ok || text != fixed || !sourcebom.SourceHasBOM(overlay, alternate) {
		t.Fatalf("case alias lost the frozen fix overlay: text=%q readable=%v", text, ok)
	}
}

func TestProgramInputsMapUnchangedPathsWithBoundedAllocations(t *testing.T) {
	for _, test := range []struct {
		name, root, path  string
		foldedAllocations float64
	}{
		{"changing suffix", "/Users/Developer/Repo", "/Users/Developer/Repo/node_modules/.pnpm/Package/lib/types.d.ts", 1},
		{"unchanged suffix", "/Users/Developer/repo", "/Users/Developer/repo/node_modules/.pnpm/package/lib/types.d.ts", 0},
	} {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, rslintconfig.DirectoryIdentity{LexicalPath: test.root, CanonicalPath: test.root})
		for _, caseSensitive := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/caseSensitive=%v", test.name, caseSensitive), func(t *testing.T) {
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, nil)
				if err != nil {
					t.Fatal(err)
				}
				view := frozen.(interface{ ioPath(path string) string })
				if got := view.ioPath(test.path); got != test.path {
					t.Fatalf("unchanged path = %q, want %q", got, test.path)
				}
				limit := 0.0
				if !caseSensitive {
					limit = test.foldedAllocations
				}
				if allocations := testing.AllocsPerRun(100, func() { view.ioPath(test.path) }); allocations > limit {
					t.Fatalf("unchanged IO allocated %.0f times, want at most %.0f", allocations, limit)
				}
			})
		}
	}
}

func frozenCachedStats(view *frozenFileSystem) (totalPaths, maxShardPaths, totalDirs, maxShardDirs int) {
	for i := range view.shards {
		shard := &view.shards[i]
		shard.mu.RLock()
		pathLen := len(shard.paths)
		dirLen := len(shard.dirs)
		shard.mu.RUnlock()
		totalPaths += pathLen
		if pathLen > maxShardPaths {
			maxShardPaths = pathLen
		}
		totalDirs += dirLen
		if dirLen > maxShardDirs {
			maxShardDirs = dirLen
		}
	}
	return totalPaths, maxShardPaths, totalDirs, maxShardDirs
}

func TestProgramInputsBoundProjectionCacheWithoutFreezingLiveIO(t *testing.T) {
	fsys := &canonicalIdentityTestFS{FS: osvfs.FS(), realPaths: map[string]string{"/captured/live.ts": "/first.ts"}}
	spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
		rslintconfig.DirectoryIdentity{LexicalPath: "/alias", CanonicalPath: "/captured"},
		rslintconfig.DirectoryIdentity{LexicalPath: "/Users/\u212A/Anchor", CanonicalPath: "/captured-unicode"},
		rslintconfig.DirectoryIdentity{LexicalPath: "/self", CanonicalPath: "/self"},
	)
	files := []target.File{{
		PathIdentity: rslintconfig.PathIdentity{
			Path:                "/alias/pinned.ts",
			CanonicalPath:       "/captured/pinned.ts",
			CanonicalParentPath: "/captured",
		},
	}}
	frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: fsys, caseSensitive: false}, spaces, files)
	if err != nil {
		t.Fatal(err)
	}
	if got := frozen.Realpath("/alias/live.ts"); got != "/first.ts" {
		t.Fatalf("initial live realpath = %q", got)
	}
	fsys.realPaths["/captured/live.ts"] = "/second.ts"
	if got := frozen.Realpath("/alias/live.ts"); got != "/second.ts" {
		t.Fatalf("path projection cached a live realpath: %q", got)
	}
	view := frozen.(*frozenFileSystem)
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for i := range 3000 {
				fileSuffix := fmt.Sprintf("/file-%d-%d.ts", worker, i)
				dirSuffix := fmt.Sprintf("/sub-%d-%d", worker, i)
				for range 2 {
					if got := view.ioPath("/alias" + fileSuffix); got != "/captured"+fileSuffix {
						t.Errorf("file projection changed at cache capacity: %q", got)
					}
					if got := view.ioPath("/alias" + dirSuffix + "/index.ts"); got != "/captured"+dirSuffix+"/index.ts" {
						t.Errorf("directory projection changed at cache capacity: %q", got)
					}
				}
				if i%100 == 0 {
					if got := view.ioPath("/Users/k/anchor/child.ts"); got != "/captured-unicode/child.ts" {
						t.Errorf("unicode-folded projection = %q", got)
					}
					if got := view.ioPath("/self/child/"); got != "/self/child" {
						t.Errorf("matched trailing-slash projection = %q", got)
					}
					if got := view.ioPath("/unmatched/child/"); got != "/unmatched/child/" {
						t.Errorf("unmatched trailing-slash projection = %q", got)
					}
					if got := frozen.Realpath("/ALIAS/PINNED.ts"); got != "/captured/pinned.ts" {
						t.Errorf("frozen file Realpath = %q", got)
					}
				}
			}
		})
	}
	group.Wait()
	totalPaths, maxShardPaths, totalDirs, maxShardDirs := frozenCachedStats(view)
	if maxShardPaths != frozenShardPathLimit || totalPaths > frozenPathShardCount*frozenShardPathLimit {
		t.Fatalf("cached paths total=%d maxShard=%d, want maxShard=%d and total<=%d", totalPaths, maxShardPaths, frozenShardPathLimit, frozenPathShardCount*frozenShardPathLimit)
	}
	if maxShardDirs != frozenShardDirLimit || totalDirs > frozenPathShardCount*frozenShardDirLimit {
		t.Fatalf("cached dirs total=%d maxShard=%d, want maxShard=%d and total<=%d", totalDirs, maxShardDirs, frozenShardDirLimit, frozenPathShardCount*frozenShardDirLimit)
	}
}

func BenchmarkFrozenIOPaths(b *testing.B) {
	const root = "/Users/Developer/repo"
	spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, rslintconfig.DirectoryIdentity{LexicalPath: root, CanonicalPath: root})
	for _, caseSensitive := range []bool{true, false} {
		for _, path := range []string{root + "/package.json", root + "/node_modules/.pnpm/package/lib/types.d.ts", root + "/node_modules/.pnpm/Package/lib/types.d.ts", "/external/node_modules/Package/lib/types.d.ts"} {
			b.Run(fmt.Sprintf("caseSensitive=%v/%s", caseSensitive, path), func(b *testing.B) {
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, nil)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				switch view := frozen.(type) {
				case *frozenIdentityFS:
					b.ResetTimer()
					for range b.N {
						view.ioPath(path)
					}
				case *frozenFileSystem:
					b.ResetTimer()
					for range b.N {
						view.ioPath(path)
					}
				default:
					b.Fatalf("unexpected frozen FS type %T", frozen)
				}
			})
		}
	}
}

type frozenRealpathSpyFS struct {
	vfs.FS
	caseSensitive bool
	mu            sync.Mutex
	realPaths     map[string]string
	realpathCalls map[string]int
}

func (fs *frozenRealpathSpyFS) CaseSensitivity() tspath.CaseSensitivity {
	if fs.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func (fs *frozenRealpathSpyFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	fs.mu.Lock()
	if fs.realpathCalls != nil {
		fs.realpathCalls[normalized]++
	}
	override := fs.realPaths[normalized]
	fs.mu.Unlock()
	if override != "" {
		return tspath.RootedPathFromAbsolute(override)
	}
	return fs.FS.Realpath(filePath)
}

func TestProgramInputsIdentityFastPath(t *testing.T) {
	for _, caseSensitive := range []bool{true, false} {
		t.Run(fmt.Sprintf("caseSensitive=%v", caseSensitive), func(t *testing.T) {
			root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
			writeProgramTestFiles(t, root, map[string]string{
				"src/source.ts": sourcebom.BOM + "export const value = 1;\n",
				"src/other.ts":  "export const other = 2;\n",
			})
			sourcePath := tspath.ResolvePath(root, "src/source.ts")
			sourceDir := tspath.ResolvePath(root, "src")
			otherPath := tspath.ResolvePath(root, "src/other.ts")
			sourceAltCase := tspath.ResolvePath(root, "src/SOURCE.ts")

			// Truly empty snapshot (0 directories, 0 files) uses *frozenIdentityFS with no maps on any platform.
			emptySpaces := rslintconfig.NewPathSpaceSnapshot(nil, nil)
			emptySpy := &frozenRealpathSpyFS{
				FS:            osvfs.FS(),
				caseSensitive: caseSensitive,
				realPaths:     map[string]string{otherPath: "/live/other.ts"},
				realpathCalls: make(map[string]int),
			}
			emptyFrozen, err := WithFrozenIO(emptySpy, emptySpaces, nil)
			if err != nil {
				t.Fatal(err)
			}
			emptyView, ok := emptyFrozen.(*frozenIdentityFS)
			if !ok || emptyView.files != nil || emptyView.identityDirs != nil {
				t.Fatalf("empty identity view allocated unexpected state: isIdentity=%v view=%#v", ok, emptyFrozen)
			}
			if got := emptyFrozen.Realpath(tspath.RootedPathFromAbsolute(otherPath)); got != "/live/other.ts" {
				t.Fatalf("empty identity Realpath(%q) = %q, want /live/other.ts", otherPath, got)
			}
			if got := emptyFrozen.Realpath(`C:\Repo\missing.ts`); got != "C:/Repo/missing.ts" {
				t.Fatalf("empty identity Realpath(Windows backslashes) = %q, want C:/Repo/missing.ts", got)
			}

			// Exact POSIX identity directories + files use the lock-free *frozenIdentityFS
			// fast path on case-sensitive filesystems; case-insensitive filesystems
			// retain folded parent/file maps so differently-cased directory/file
			// spellings canonicalize identically to aliased views.
			spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
				rslintconfig.DirectoryIdentity{LexicalPath: root, CanonicalPath: root},
				rslintconfig.DirectoryIdentity{LexicalPath: sourceDir, CanonicalPath: sourceDir},
			)
			spy := &frozenRealpathSpyFS{
				FS:            osvfs.FS(),
				caseSensitive: caseSensitive,
				realPaths:     make(map[string]string),
				realpathCalls: make(map[string]int),
			}
			frozenFiles := []target.File{
				{PathIdentity: rslintconfig.PathIdentity{Path: sourcePath, CanonicalPath: sourcePath, CanonicalParentPath: sourceDir}},
			}
			frozen, err := WithFrozenIO(spy, spaces, frozenFiles)
			if err != nil {
				t.Fatal(err)
			}
			view := frozen.(interface{ ioPath(path string) string })
			_, isIdentity := frozen.(*frozenIdentityFS)
			wantIdentityOnly := caseSensitive && tspath.GetRootLength(root) == 1
			if isIdentity != wantIdentityOnly {
				t.Fatalf("frozenIdentityFS = %v, want %v (caseSensitive=%v root=%q)", isIdentity, wantIdentityOnly, caseSensitive, root)
			}

			// Verify every VFS read/metadata/walk operation matches live FS.
			if !frozen.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(sourceDir)) || !frozen.DirectoryExists(tspath.RootedDirectoryPath(sourceDir+"/")) {
				t.Fatal("DirectoryExists failed on identity directory")
			}
			if !frozen.FileExists(tspath.RootedFilePathFromAbsolute(sourcePath)) || frozen.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "src/missing.ts"))) {
				t.Fatal("FileExists returned unexpected result on identity view")
			}
			if text, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(sourcePath)); !ok || text != "export const value = 1;\n" {
				t.Fatalf("ReadFile(%q) = %q, %v", sourcePath, text, ok)
			}
			if !sourcebom.SourceHasBOM(frozen, sourcePath) {
				t.Fatalf("ReadSourceBOM lost BOM for %q", sourcePath)
			}
			if info := frozen.Stat(tspath.RootedPathFromAbsolute(sourcePath)); info == nil || info.IsDir() {
				t.Fatalf("Stat(%q) = %v", sourcePath, info)
			}
			entries := frozen.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(sourceDir))
			if !slices.Contains(entries.Files, "source.ts") || !slices.Contains(entries.Files, "other.ts") {
				t.Fatalf("GetAccessibleEntries(%q) = %v", sourceDir, entries.Files)
			}
			var walked []string
			if err := vfs.WalkDir(frozen, tspath.RootedPathFromAbsolute(sourceDir), func(path tspath.RootedPath, entry vfs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !entry.IsDir() {
					walked = append(walked, tspath.GetBaseFileName(path.AsString()))
				}
				return nil
			}); err != nil {
				t.Fatalf("WalkDir: %v", err)
			}
			slices.Sort(walked)
			if !slices.Equal(walked, []string{"other.ts", "source.ts"}) {
				t.Fatalf("WalkDir files = %v, want [other.ts source.ts]", walked)
			}

			// Normalization and trailing separator handling in identity ioPath match aliased behavior:
			// unmatched paths preserve non-root trailing separators so file writes reject "file.ts/".
			for path, want := range map[string]string{
				"/":                      "/",
				`\`:                      "/",
				"/child/":                "/child/",
				"C:/":                    "C:/",
				`C:\`:                    "C:/",
				"C:/child/":              "C:/child/",
				`C:\Repo\App.ts`:         "C:/Repo/App.ts",
				`\\server\share\file.ts`: "//server/share/file.ts",
				"//server/":              "//server/",
				"//server/share/":        "//server/share/",
				"/a//b.ts":               "/a/b.ts",
				"/a/./b.ts":              "/a/b.ts",
				"/a/x/../b.ts":           "/a/b.ts",
				".":                      "",
				sourcePath:               sourcePath,
			} {
				if got := view.ioPath(path); got != want {
					t.Errorf("identity ioPath(%q) = %q, want %q", path, got, want)
				}
			}

			// Verify ReadFile and ReadSourceBOM resolve lexical .. identically across an unrecorded symlink.
			writeProgramTestFiles(t, root, map[string]string{
				"outside.ts":        sourcebom.BOM + "export const lexical = 1;\n",
				"target/outside.ts": "export const physical = 2;\n",
				"target/sub/keep":   "",
			})
			linkDir := tspath.ResolvePath(root, "link")
			if err := os.Symlink(tspath.ResolvePath(root, "target/sub"), linkDir); err == nil {
				unnormalized := linkDir + "/../outside.ts"
				if text, ok := frozen.ReadFile(tspath.RootedFilePath(unnormalized)); !ok || text != "export const lexical = 1;\n" {
					t.Fatalf("ReadFile(%q) = %q, %v, want lexical sibling", unnormalized, text, ok)
				}
				if !sourcebom.SourceHasBOM(frozen, unnormalized) {
					t.Fatalf("ReadSourceBOM(%q) diverged from ReadFile on unrecorded symlink .. path", unnormalized)
				}
			}

			// Realpath on frozen identity files must not invoke baseFS.Realpath,
			// even if the underlying filesystem later mutates.
			spy.mu.Lock()
			spy.realPaths[sourcePath] = "/replacement/source.ts"
			spy.realPaths[sourceAltCase] = "/replacement/source.ts"
			spy.realPaths[otherPath] = "/live/other-v1.ts"
			spy.mu.Unlock()

			if got := frozen.Realpath(tspath.RootedPathFromAbsolute(sourcePath)); got.AsString() != sourcePath {
				t.Fatalf("Realpath(%q) = %q, want %q", sourcePath, got, sourcePath)
			}
			spy.mu.Lock()
			exactCalls := spy.realpathCalls[sourcePath]
			spy.mu.Unlock()
			if exactCalls != 0 {
				t.Fatalf("frozen file Realpath called baseFS %d times, want 0", exactCalls)
			}

			// Identity fast path resolves case-alternate frozen files on case-insensitive
			// filesystems identically in both ioPath and Realpath, preventing split-brain
			// reads on mixed case-sensitive mounts under a case-insensitive host.
			wantAltIO := sourceAltCase
			wantAltRealpath := "/replacement/source.ts"
			if !caseSensitive {
				wantAltIO = sourcePath
				wantAltRealpath = sourcePath
			}
			if got := view.ioPath(sourceAltCase); got != wantAltIO {
				t.Fatalf("identity ioPath(%q) = %q, want %q", sourceAltCase, got, wantAltIO)
			}
			if got := frozen.Realpath(tspath.RootedPathFromAbsolute(sourceAltCase)); got.AsString() != wantAltRealpath {
				t.Fatalf("Realpath(%q) = %q, want %q", sourceAltCase, got, wantAltRealpath)
			}
			// Trailing slash on a frozen file path misses f.files before trimming,
			// delegating to baseFS.Realpath identically on *frozenIdentityFS and *frozenFileSystem.
			if got := frozen.Realpath(tspath.RootedPath(sourcePath + "/")); got != "/replacement/source.ts" {
				t.Fatalf("Realpath(%q) = %q, want /replacement/source.ts", sourcePath+"/", got)
			}
			// Non-frozen paths observe live Realpath updates.
			if got := frozen.Realpath(tspath.RootedPathFromAbsolute(otherPath)); got != "/live/other-v1.ts" {
				t.Fatalf("non-frozen Realpath = %q, want /live/other-v1.ts", got)
			}
			spy.mu.Lock()
			spy.realPaths[otherPath] = "/live/other-v2.ts"
			spy.mu.Unlock()
			if got := frozen.Realpath(tspath.RootedPathFromAbsolute(otherPath)); got != "/live/other-v2.ts" {
				t.Fatalf("updated non-frozen Realpath = %q, want /live/other-v2.ts", got)
			}

			// Concurrent reads, trailing-slash queries, and Realpath under -race.
			raceFrozen, err := WithFrozenIO(spy, spaces, frozenFiles)
			if err != nil {
				t.Fatal(err)
			}
			raceView := raceFrozen.(interface{ ioPath(path string) string })
			var group sync.WaitGroup
			for worker := range 8 {
				group.Go(func() {
					for i := range 600 {
						probe := fmt.Sprintf("%s/probe-%d-%d.ts", sourceDir, worker, i)
						if got := raceView.ioPath(probe); got != probe {
							t.Errorf("concurrent identity ioPath(%q) = %q", probe, got)
						}
						if i%50 == 0 {
							if got := raceView.ioPath(sourceDir + "/"); got != sourceDir {
								t.Errorf("concurrent trailing-slash ioPath = %q, want %q", got, sourceDir)
							}
							if got := raceFrozen.Realpath(tspath.RootedPathFromAbsolute(sourceAltCase)); got.AsString() != wantAltRealpath {
								t.Errorf("concurrent alt-case Realpath = %q, want %q", got, wantAltRealpath)
							}
							if got := raceFrozen.Realpath(tspath.RootedPathFromAbsolute(sourcePath)); got.AsString() != sourcePath {
								t.Errorf("concurrent frozen Realpath = %q, want %q", got, sourcePath)
							}
							if got := raceFrozen.Realpath(tspath.RootedPathFromAbsolute(otherPath)); got != "/live/other-v2.ts" {
								t.Errorf("concurrent live Realpath = %q, want /live/other-v2.ts", got)
							}
						}
					}
				})
			}
			group.Wait()
		})
	}

	// Virtual POSIX snapshot verifies frozenIdentityFS lock-free concurrent access
	// on every OS (including Windows where t.TempDir is drive-rooted).
	t.Run("virtual-posix-identity-fast-path-cross-platform", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo", CanonicalPath: "/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/src", CanonicalPath: "/repo/src"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/src/source.ts", CanonicalPath: "/repo/src/source.ts", CanonicalParentPath: "/repo/src"}},
		}
		spy := &frozenRealpathSpyFS{
			FS:            osvfs.FS(),
			caseSensitive: true,
			realPaths:     map[string]string{"/repo/src/source.ts": "/replaced/source.ts", "/repo/src/other.ts": "/live/other.ts"},
			realpathCalls: make(map[string]int),
		}
		frozen, err := WithFrozenIO(spy, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view, ok := frozen.(*frozenIdentityFS)
		if !ok {
			t.Fatalf("expected *frozenIdentityFS for virtual POSIX identity snapshot, got %T", frozen)
		}
		var group sync.WaitGroup
		for worker := range 8 {
			group.Go(func() {
				for i := range 200 {
					probe := fmt.Sprintf("/repo/src/probe-%d-%d.ts", worker, i)
					if got := view.ioPath(probe); got != probe {
						t.Errorf("ioPath(%q) = %q", probe, got)
					}
					if i%40 == 0 {
						if got := view.ioPath("/repo/src/"); got != "/repo/src" {
							t.Errorf("ioPath(/repo/src/) = %q, want /repo/src", got)
						}
						if got := view.ioPath("/outside/file.ts/"); got != "/outside/file.ts/" {
							t.Errorf("ioPath(/outside/file.ts/) = %q, want /outside/file.ts/", got)
						}
						if got := frozen.Realpath("/repo/src/source.ts"); got != "/repo/src/source.ts" {
							t.Errorf("Realpath(frozen) = %q, want /repo/src/source.ts", got)
						}
						if got := frozen.Realpath("/repo/src/other.ts"); got != "/live/other.ts" {
							t.Errorf("Realpath(live) = %q, want /live/other.ts", got)
						}
					}
				}
			})
		}
		group.Wait()
	})
}

func TestProgramInputsAliasedAndMixedPathProjections(t *testing.T) {
	for _, caseSensitive := range []bool{true, false} {
		t.Run(fmt.Sprintf("caseSensitive=%v", caseSensitive), func(t *testing.T) {
			directories := []rslintconfig.DirectoryIdentity{
				{LexicalPath: "/a", CanonicalPath: "/real_a"},
				{LexicalPath: "/a/sub", CanonicalPath: "/a/sub"},
				{LexicalPath: "/u/k", CanonicalPath: "/real_k"},
				{LexicalPath: "/u/\u212A/nested", CanonicalPath: "/u/\u212A/nested"},
				{LexicalPath: "/b/Anchor", CanonicalPath: "/b/Anchor"},
				{LexicalPath: "/b/anchor", CanonicalPath: "/real_anchor"},
				{LexicalPath: "/unrelated", CanonicalPath: "/unrelated"},
				{LexicalPath: "/unrelated/deep", CanonicalPath: "/unrelated/deep"},
			}
			files := []target.File{
				{PathIdentity: rslintconfig.PathIdentity{Path: "/unrelated/deep/file.ts", CanonicalPath: "/unrelated/deep/file.ts", CanonicalParentPath: "/unrelated/deep"}},
				{PathIdentity: rslintconfig.PathIdentity{Path: "/a/linked.ts", CanonicalPath: "/real_a/linked.ts", CanonicalParentPath: "/real_a"}},
			}
			spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, directories...)
			frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, files)
			if err != nil {
				t.Fatal(err)
			}
			view, ok := frozen.(*frozenFileSystem)
			if !ok {
				t.Fatalf("expected *frozenFileSystem for aliased snapshot, got %T", frozen)
			}
			// Identity directories remain in view.parents on *frozenFileSystem so
			// lookups under unaliased subtrees terminate at the nearest identity
			// parent instead of walking all the way to the filesystem root.
			for _, keptDir := range []string{"/unrelated", "/unrelated/deep", "/a/sub", "/u/\u212A/nested"} {
				if _, kept := view.parents[keptDir]; !kept {
					t.Errorf("identity parent %q was unexpectedly dropped", keptDir)
				}
			}

			queries := map[string]string{
				"/a/file.ts":            "/real_a/file.ts",
				"/a/sub/file.ts":        "/a/sub/file.ts",
				"/a/sub/deep/file.ts":   "/a/sub/deep/file.ts",
				"/b/Anchor/file.ts":     "/b/Anchor/file.ts",
				"/b/anchor/file.ts":     "/real_anchor/file.ts",
				"/b/aNcHoR/file.ts":     "/b/aNcHoR/file.ts",
				"/u/\u212A/nested/f.ts": "/u/\u212A/nested/f.ts",
				"/unrelated/deep/x.ts":  "/unrelated/deep/x.ts",
				"/unrelated/child/":     "/unrelated/child",
				"/unrecorded/child/":    "/unrecorded/child/",
			}
			if caseSensitive {
				queries["/u/\u212A/other.ts"] = "/u/\u212A/other.ts"
			} else {
				queries["/A/file.ts"] = "/real_a/file.ts"
				queries["/A/SUB/file.ts"] = "/a/sub/file.ts"
				queries["/u/\u212A/other.ts"] = "/real_k/other.ts"
				queries["/UNRELATED/DEEP/x.ts"] = "/unrelated/deep/x.ts"
			}
			for path, want := range queries {
				if got := view.ioPath(path); got != want {
					t.Errorf("ioPath(%q) = %q, want %q", path, got, want)
				}
			}
		})
	}

	t.Run("file-only alias retains identity parents and preserves unmatched trailing slash", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo", CanonicalPath: "/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/src", CanonicalPath: "/repo/src"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/src/link.ts", CanonicalPath: "/external/real.ts", CanonicalParentPath: "/repo/src"}},
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/src/normal.ts", CanonicalPath: "/repo/src/normal.ts", CanonicalParentPath: "/repo/src"}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view, ok := frozen.(*frozenFileSystem)
		if !ok || view.parents["/repo"] != "/repo" || view.parents["/repo/src"] != "/repo/src" {
			t.Fatalf("file-only alias dropped identity parents: type=%T parents=%v", frozen, view)
		}
		if got := view.ioPath("/repo/src/link.ts"); got != "/external/real.ts" {
			t.Fatalf("ioPath(link) = %q, want /external/real.ts", got)
		}
		if got := frozen.Realpath("/repo/src/LINK.ts"); got != "/external/real.ts" {
			t.Fatalf("Realpath(case-folded link) = %q, want /external/real.ts", got)
		}
		if got := view.ioPath("/outside/external.ts/"); got != "/outside/external.ts/" {
			t.Fatalf("ioPath(unmatched trailing slash) = %q, want /outside/external.ts/", got)
		}
	})

	t.Run("drive-case identity file retains aliased directory parent", func(t *testing.T) {
		for _, caseSensitive := range []bool{true, false} {
			t.Run(fmt.Sprintf("caseSensitive=%v", caseSensitive), func(t *testing.T) {
				spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
					rslintconfig.DirectoryIdentity{LexicalPath: "c:/Repo", CanonicalPath: "C:/Repo"},
				)
				files := []target.File{
					{PathIdentity: rslintconfig.PathIdentity{Path: "C:/Repo/file.ts", CanonicalPath: "C:/Repo/file.ts", CanonicalParentPath: "C:/Repo"}},
				}
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, files)
				if err != nil {
					t.Fatal(err)
				}
				view := frozen.(*frozenFileSystem)
				if got := view.parents["c:/Repo"]; got != "C:/Repo" {
					t.Fatalf("view.parents[%q] = %q, want %q (parents=%v)", "c:/Repo", got, "C:/Repo", view.parents)
				}
				if got := view.ioPath(`c:\Repo\child.ts`); got != "C:/Repo/child.ts" {
					t.Fatalf("ioPath(%q) = %q, want %q", `c:\Repo\child.ts`, got, "C:/Repo/child.ts")
				}
			})
		}
	})

	t.Run("mixed drive-cased files retain aliased parent regardless of order", func(t *testing.T) {
		fLower := target.File{PathIdentity: rslintconfig.PathIdentity{Path: "c:/Repo/a.ts", CanonicalPath: "C:/Repo/a.ts", CanonicalParentPath: "C:/Repo"}}
		fUpper := target.File{PathIdentity: rslintconfig.PathIdentity{Path: "C:/Repo/b.ts", CanonicalPath: "C:/Repo/b.ts", CanonicalParentPath: "C:/Repo"}}
		orders := []struct {
			name  string
			files []target.File
		}{
			{name: "lower-then-upper", files: []target.File{fLower, fUpper}},
			{name: "upper-then-lower", files: []target.File{fUpper, fLower}},
		}
		for _, caseSensitive := range []bool{true, false} {
			for _, order := range orders {
				t.Run(fmt.Sprintf("caseSensitive=%v/%s", caseSensitive, order.name), func(t *testing.T) {
					spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil)
					frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, order.files)
					if err != nil {
						t.Fatal(err)
					}
					view := frozen.(*frozenFileSystem)
					if got := view.parents["c:/Repo"]; got != "C:/Repo" {
						t.Fatalf("view.parents[%q] = %q, want %q (parents=%v)", "c:/Repo", got, "C:/Repo", view.parents)
					}
					if got := view.ioPath("c:/Repo/other.ts"); got != "C:/Repo/other.ts" {
						t.Fatalf("ioPath(%q) = %q, want %q", "c:/Repo/other.ts", got, "C:/Repo/other.ts")
					}
				})
			}
		}
	})

	t.Run("conflicting parent identity still errors after identity prefix", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo", CanonicalPath: "/repo"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/a.ts", CanonicalPath: "/repo/a.ts", CanonicalParentPath: "/other"}},
		}
		if _, err := WithFrozenIO(osvfs.FS(), spaces, files); err == nil {
			t.Fatal("expected error for conflicting frozen parent identities")
		}
	})
}

type mixedCaseVolumeFS struct {
	vfs.FS
	dirs  map[string]struct{}
	files map[string]string
}

func (f *mixedCaseVolumeFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}

func (f *mixedCaseVolumeFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if _, ok := f.dirs[tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(path.AsString()))]; ok {
		return true
	}
	return f.FS.DirectoryExists(path)
}

func (f *mixedCaseVolumeFS) FileExists(path tspath.RootedFilePath) bool {
	if _, ok := f.files[tspath.NormalizePath(path.AsString())]; ok {
		return true
	}
	return f.FS.FileExists(path)
}

func (f *mixedCaseVolumeFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if content, ok := f.files[tspath.NormalizePath(path.AsString())]; ok {
		return content, true
	}
	return f.FS.ReadFile(path)
}

func (f *mixedCaseVolumeFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(path.AsString())
	if _, ok := f.files[normalized]; ok {
		return tspath.RootedPath(normalized)
	}
	return f.FS.Realpath(path)
}

type frozenWriteRecorderFS struct {
	vfs.FS
	caseSensitive bool
	appendPaths   []string
	writePaths    []string
}

func (f *frozenWriteRecorderFS) CaseSensitivity() tspath.CaseSensitivity {
	if f.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func (f *frozenWriteRecorderFS) AppendFile(path tspath.RootedFilePath, _ string) error {
	f.appendPaths = append(f.appendPaths, path.AsString())
	return nil
}

func (f *frozenWriteRecorderFS) WriteFile(path tspath.RootedFilePath, _ string) error {
	f.writePaths = append(f.writePaths, path.AsString())
	return nil
}

func TestProgramInputsReviewRegressions(t *testing.T) {
	t.Run("mixed-volume case-sensitive sub-mount aligns ReadFile and Realpath", func(t *testing.T) {
		root := "/repo"
		modelUpper := "/repo/src/Model.ts"
		modelLower := "/repo/src/model.ts"
		base := &mixedCaseVolumeFS{
			FS: bundled.WrapFS(osvfs.FS()),
			dirs: map[string]struct{}{
				"/repo":     {},
				"/repo/src": {},
			},
			files: map[string]string{
				"/repo/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["src/model.ts"]}`,
				modelUpper:            "export const n: number = 'wrong';\n",
				modelLower:            "export const n: number = 2;\n",
			},
		}
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: root, CanonicalPath: root},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/src", CanonicalPath: "/repo/src"},
		)
		// Select only Model.ts while tsconfig.json lists model.ts.
		frozenFiles := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: modelUpper, CanonicalPath: modelUpper, CanonicalParentPath: "/repo/src"}},
		}
		frozen, err := WithFrozenIO(base, spaces, frozenFiles)
		if err != nil {
			t.Fatal(err)
		}
		// Both Realpath and ReadFile for model.ts must resolve to frozen Model.ts.
		if got := frozen.Realpath(tspath.RootedPathFromAbsolute(modelLower)); got.AsString() != modelUpper {
			t.Fatalf("Realpath(%q) = %q, want %q", modelLower, got, modelUpper)
		}
		if content, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(modelLower)); !ok || content != base.files[modelUpper] {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen Model.ts content", modelLower, content, ok)
		}
		host := hostfs.CreateCompilerHost(root, frozen)
		prog, err := hostfs.CreateProgram(true, frozen, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(modelLower))
		if sf == nil {
			t.Fatal("missing model.ts in Program")
		}
		var codes []int32
		for _, diag := range prog.GetSemanticDiagnostics(context.Background(), sf) {
			codes = append(codes, diag.Code())
		}
		if !slices.Contains(codes, 2322) {
			t.Fatalf("expected TS2322 from frozen Model.ts contents, got %v", codes)
		}
	})

	t.Run("append and write with trailing slash outside frozen dirs preserve separator", func(t *testing.T) {
		for _, rootCase := range []struct {
			name string
			root string
		}{
			{name: "posix", root: "/work"},
			{name: "drive", root: "C:/work"},
		} {
			for _, caseSensitive := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/caseSensitive=%v", rootCase.name, caseSensitive), func(t *testing.T) {
					frozenDir := tspath.ResolvePath(rootCase.root, "frozen")
					external := tspath.ResolvePath(rootCase.root, "external.ts")
					spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
						rslintconfig.DirectoryIdentity{LexicalPath: frozenDir, CanonicalPath: frozenDir},
					)
					recorder := &frozenWriteRecorderFS{FS: osvfs.FS(), caseSensitive: caseSensitive}
					frozen, err := WithFrozenIO(recorder, spaces, nil)
					if err != nil {
						t.Fatal(err)
					}
					_, isIdentity := frozen.(*frozenIdentityFS)
					if want := caseSensitive && tspath.GetRootLength(rootCase.root) == 1; isIdentity != want {
						t.Fatalf("frozenIdentityFS = %v, want %v", isIdentity, want)
					}
					wantPath := external + "/"
					if err := frozen.AppendFile(tspath.RootedFilePath(wantPath), "data"); err != nil {
						t.Fatalf("AppendFile(%q): %v", wantPath, err)
					}
					if err := frozen.WriteFile(tspath.RootedFilePath(wantPath), "data"); err != nil {
						t.Fatalf("WriteFile(%q): %v", wantPath, err)
					}
					if !slices.Equal(recorder.appendPaths, []string{wantPath}) {
						t.Fatalf("AppendFile received %v, want [%q]", recorder.appendPaths, wantPath)
					}
					if !slices.Equal(recorder.writePaths, []string{wantPath}) {
						t.Fatalf("WriteFile received %v, want [%q]", recorder.writePaths, wantPath)
					}
				})
			}
		}
	})

	t.Run("WalkDir with trailing slash on identity directory preserves root spelling", func(t *testing.T) {
		for _, caseSensitive := range []bool{true, false} {
			t.Run(fmt.Sprintf("caseSensitive=%v", caseSensitive), func(t *testing.T) {
				root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
				writeProgramTestFiles(t, root, map[string]string{
					"dir/inside.ts": "export const x = 1;\n",
				})
				dir := tspath.ResolvePath(root, "dir")
				spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
					rslintconfig.DirectoryIdentity{LexicalPath: root, CanonicalPath: root},
					rslintconfig.DirectoryIdentity{LexicalPath: dir, CanonicalPath: dir},
				)
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, isIdentity := frozen.(*frozenIdentityFS)
				if want := caseSensitive && tspath.GetRootLength(root) == 1; isIdentity != want {
					t.Fatalf("frozenIdentityFS = %v, want %v", isIdentity, want)
				}
				var visited []string
				rootWithSlash := dir + "/"
				if err := vfs.WalkDir(frozen, tspath.RootedPath(rootWithSlash), func(path tspath.RootedPath, entry vfs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					visited = append(visited, path.AsString())
					if entry.IsDir() && path.AsString() != rootWithSlash {
						return vfs.SkipDir
					}
					return nil
				}); err != nil {
					t.Fatalf("WalkDir(%q): %v", rootWithSlash, err)
				}
				wantFile := tspath.ResolvePath(dir, "inside.ts")
				if !slices.Contains(visited, rootWithSlash) || !slices.Contains(visited, wantFile) {
					t.Fatalf("WalkDir(%q) visited %v, want root %q and %q", rootWithSlash, visited, rootWithSlash, wantFile)
				}
			})
		}
	})

	t.Run("frozen file with non-root trailing separator keeps exact match in both ioPath and Realpath", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo", CanonicalPath: "/repo"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/dir/", CanonicalPath: "/repo/dir/", CanonicalParentPath: ""}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: true}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view, ok := frozen.(*frozenFileSystem)
		if !ok {
			t.Fatalf("frozen file with non-root trailing separator must not take *frozenIdentityFS, got %T", frozen)
		}
		if got := view.ioPath("/repo/dir/"); got != "/repo/dir/" {
			t.Fatalf("ioPath(/repo/dir/) = %q, want /repo/dir/", got)
		}
		if got := frozen.Realpath("/repo/dir/"); got != "/repo/dir/" {
			t.Fatalf("Realpath(/repo/dir/) = %q, want /repo/dir/", got)
		}
	})

	t.Run("aliased sibling retains identity parent for shallow lookup under unaliased subtree", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo", CanonicalPath: "/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/src", CanonicalPath: "/repo/src"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/vendor", CanonicalPath: "/real/vendor"},
		)
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: true}, spaces, nil)
		if err != nil {
			t.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)
		if got := view.parents["/repo/src"]; got != "/repo/src" {
			t.Fatalf("expected /repo/src identity parent to be retained, got %q (parents=%v)", got, view.parents)
		}
		if got := view.ioPath("/repo/src/a/b/c/file.ts"); got != "/repo/src/a/b/c/file.ts" {
			t.Fatalf("ioPath under unaliased subtree = %q", got)
		}
		if got := view.ioPath("/repo/vendor/pkg/index.ts"); got != "/real/vendor/pkg/index.ts" {
			t.Fatalf("ioPath under aliased sibling = %q", got)
		}
	})

	t.Run("mixed-volume directory casing canonicalizes on case-insensitive host", func(t *testing.T) {
		root := "/repo"
		upperDep := "/repo/Src/dep.ts"
		lowerDep := "/repo/src/dep.ts"
		base := &mixedCaseVolumeFS{
			FS: bundled.WrapFS(osvfs.FS()),
			dirs: map[string]struct{}{
				"/repo":     {},
				"/repo/Src": {},
				"/repo/src": {},
			},
			files: map[string]string{
				"/repo/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["src/dep.ts"]}`,
				upperDep:              "export const n: number = 'wrong';\n",
				lowerDep:              "export const n: number = 2;\n",
			},
		}
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: root, CanonicalPath: root},
			rslintconfig.DirectoryIdentity{LexicalPath: "/repo/Src", CanonicalPath: "/repo/Src"},
		)
		frozen, err := WithFrozenIO(base, spaces, nil)
		if err != nil {
			t.Fatal(err)
		}
		if content, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(lowerDep)); !ok || content != base.files[upperDep] {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen /repo/Src/dep.ts content", lowerDep, content, ok)
		}
		host := hostfs.CreateCompilerHost(root, frozen)
		prog, err := hostfs.CreateProgram(true, frozen, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(lowerDep))
		if sf == nil {
			t.Fatal("missing src/dep.ts in Program")
		}
		var codes []int32
		for _, diag := range prog.GetSemanticDiagnostics(context.Background(), sf) {
			codes = append(codes, diag.Code())
		}
		if !slices.Contains(codes, 2322) {
			t.Fatalf("expected TS2322 from frozen /repo/Src/dep.ts contents, got %v", codes)
		}
	})

	t.Run("Windows drive-letter casing on identity directories preserves canonical drive", func(t *testing.T) {
		for _, caseSensitive := range []bool{true, false} {
			t.Run(fmt.Sprintf("caseSensitive=%v", caseSensitive), func(t *testing.T) {
				spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
					rslintconfig.DirectoryIdentity{LexicalPath: "C:/Repo", CanonicalPath: "C:/Repo"},
				)
				frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: caseSensitive}, spaces, nil)
				if err != nil {
					t.Fatal(err)
				}
				view := frozen.(*frozenFileSystem)
				if got := view.ioPath("c:/Repo/child.ts"); got != "C:/Repo/child.ts" {
					t.Fatalf("ioPath(lowercase drive) = %q, want C:/Repo/child.ts", got)
				}
				if got := view.ioPath("c:/Repo/"); got != "C:/Repo" {
					t.Fatalf("ioPath(lowercase drive dir/) = %q, want C:/Repo", got)
				}
			})
		}
	})

	t.Run("ambiguous case-colliding identity directories preserve unmatched trailing slash", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/input/Anchor", CanonicalPath: "/input/Anchor"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/input/anchor", CanonicalPath: "/input/anchor"},
		)
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, nil)
		if err != nil {
			t.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)
		if got := view.ioPath("/input/aNcHoR/external.ts/"); got != "/input/aNcHoR/external.ts/" {
			t.Fatalf("ambiguous folded dir stripped trailing slash: got %q", got)
		}
	})

	t.Run("empty CanonicalPath does not add identityDirs entry", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/a.ts", CanonicalPath: "", CanonicalParentPath: "/repo"}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: true}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view, ok := frozen.(*frozenIdentityFS)
		if !ok {
			t.Fatalf("expected *frozenIdentityFS, got %T", frozen)
		}
		if got := view.ioPath("/repo/external.ts/"); got != "/repo/external.ts/" {
			t.Fatalf("file with empty CanonicalPath stripped trailing slash: got %q", got)
		}
	})

	t.Run("case-insensitive view with files retains zero-alloc node_modules prefix folding", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo", CanonicalPath: "/Users/Developer/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/src", CanonicalPath: "/Users/Developer/repo/src"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{Path: "/Users/Developer/repo/src/index.ts", CanonicalPath: "/Users/Developer/repo/src/index.ts", CanonicalParentPath: "/Users/Developer/repo/src"}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)
		probe := "/Users/Developer/repo/node_modules/.pnpm/pkg/lib/types.d.ts"
		if got, _ := view.computePath(probe); got != probe {
			t.Fatalf("computePath(%q) = %q", probe, got)
		}
		if allocs := testing.AllocsPerRun(50, func() {
			_, _ = view.computePath(probe)
		}); allocs != 0 {
			t.Fatalf("case-insensitive computePath under shared keyPrefix allocated %.0f times, want 0", allocs)
		}
	})

	t.Run("POSIX directory named c: under symlink resolves as literal child component", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("colon directory names are POSIX-specific")
		}
		workDir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
		realDir := filepath.Join(workDir, "real")
		aliasDir := filepath.Join(workDir, "alias")
		colonDir := filepath.Join(realDir, "src", "c:")
		if err := os.MkdirAll(colonDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(colonDir, "index.ts"), []byte("export const c = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realDir, aliasDir); err != nil {
			t.Fatal(err)
		}
		lexicalAlias := tspath.NormalizePath(aliasDir)
		canonicalReal := tspath.NormalizePath(realDir)
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: lexicalAlias, CanonicalPath: canonicalReal},
		)
		frozen, err := WithFrozenIO(osvfs.FS(), spaces, nil)
		if err != nil {
			t.Fatal(err)
		}
		aliasColonDir := lexicalAlias + "/src/c:"
		if !frozen.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(aliasColonDir)) {
			t.Fatalf("DirectoryExists(%q) = false, want true", aliasColonDir)
		}
		if !frozen.DirectoryExists(tspath.RootedDirectoryPath(aliasColonDir + "/")) {
			t.Fatalf("DirectoryExists(%q) = false, want true", aliasColonDir+"/")
		}
		aliasIndexFile := aliasColonDir + "/index.ts"
		if content, ok := frozen.ReadFile(tspath.RootedFilePathFromAbsolute(aliasIndexFile)); !ok || content != "export const c = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want index.ts content", aliasIndexFile, content, ok)
		}
	})
}

func TestProgramLoadsPreserveCompleteBindings(t *testing.T) {
	for _, test := range []struct {
		name          string
		scope         ProjectScope
		compilerRoots bool
		references    bool
	}{
		{"broad native roots", ActiveOwners, false, false},
		{"focused compiler roots", Targeted, true, false},
		{"declared native roots", AllDeclared, false, false},
		{"declared compiler roots", AllDeclared, true, false},
		{"broad referenced roots", ActiveOwners, false, true},
		{"focused referenced roots", Targeted, true, true},
		{"declared referenced roots", AllDeclared, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
			if test.references {
				writeProgramTestFiles(t, dir, map[string]string{
					"a/tsconfig.json": `{"compilerOptions":{"strict":true},"include":["src/**/*.ts"],"references":[{"path":"../b"}]}`,
				})
			}
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			config := rslintconfig.RslintConfig{{
				Files: []string{"**/*.ts"},
				LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"a/tsconfig.json", "b/tsconfig.json"},
				}},
			}}
			configs := map[string]rslintconfig.RslintConfig{dir: config}
			plan, err := target.Resolve(withGitPolicyForTest(target.Request{
				Config: config, ConfigDirectory: dir, FS: fsys,
				Files: rslintconfig.ResolveFileIdentities([]string{
					tspath.ResolvePath(dir, "a/src/file.ts"), tspath.ResolvePath(dir, "b/src/file.ts"),
					tspath.ResolvePath(dir, "outside/file.ts"), tspath.ResolvePath(dir, "unrelated.ts"),
				}, fsys),
			}))
			if err != nil {
				t.Fatal(err)
			}
			resolver := configLint.NewResolver(configLint.ResolverOptions{
				ConfigsByOwner: configs, DefaultRootDirectory: dir, FS: fsys,
				PathSpaces: plan.PathSpaces(), Catalog: ruleruntime.NewCatalog(),
			})
			policies, err := resolver.ProjectPolicies(plan.Files, false)
			if err != nil {
				t.Fatal(err)
			}
			request := ProjectBuildRequest{
				Configs: configs, Targets: plan, Policies: policies, Scope: test.scope,
				IncludeProgramRootIdentities: true,
			}
			materialized := NewSession(fsys)
			set, err := materialized.BuildProjects(request)
			if err != nil {
				t.Fatal(err)
			}
			loadBinding := materialized.LoadCLI
			if test.compilerRoots {
				loadBinding = materialized.LoadAPI
			}
			want, err := loadBinding(set, plan, dir, false)
			if err != nil {
				t.Fatal(err)
			}
			loads, err := NewSession(fsys).PlanLoads(request, dir, test.compilerRoots)
			if err != nil || len(loads) != 3 {
				t.Fatalf("loads=%d, err=%v", len(loads), err)
			}
			type projection struct {
				targets []string
				sources []string
				typed   bool
			}
			project := func(binding LoadResult) map[string]projection {
				result := make(map[string]projection)
				for index, program := range binding.Programs {
					sources := make([]string, 0)
					for _, source := range program.SourceFiles() {
						sources = append(sources, source.FileName().AsString())
					}
					targets := append([]string(nil), binding.TargetsByProgram[index]...)
					slices.Sort(targets)
					result[strings.Join(targets, "\n")] = projection{targets, sources, program.CanProvideProgramDiagnostics()}
				}
				return result
			}
			wantPrograms := project(want)
			gotPrograms := make(map[string]projection)
			gotMapping := make(map[string]target.File)
			var gotRootIdentities []string
			for _, load := range loads {
				binding, err := load.Load()
				if err != nil {
					t.Fatal(err)
				}
				for key, value := range project(binding) {
					gotPrograms[key] = value
				}
				for key, value := range binding.LintTargetBySourcePath {
					gotMapping[key] = value
				}
				gotRootIdentities = append(gotRootIdentities, binding.ProgramRootIdentities...)
			}
			if !reflect.DeepEqual(gotPrograms, wantPrograms) || !reflect.DeepEqual(gotMapping, want.LintTargetBySourcePath) {
				t.Fatal("admitted loads changed complete source graphs, target grouping, capabilities, or source identity")
			}
			if len(want.ProgramRootIdentities) == 0 || !slices.Equal(gotRootIdentities, want.ProgramRootIdentities) {
				t.Fatalf("admitted loads changed frozen root identities: got %v, want %v", gotRootIdentities, want.ProgramRootIdentities)
			}
		})
	}
}

func TestProgramLoadsKeepReferenceRedirectsCoherent(t *testing.T) {
	for _, test := range []struct {
		name        string
		b           string
		c           string
		independent bool
	}{
		{"unrelated roots", `{"files":["other.ts"]}`, "", true},
		{"nested unrelated roots", `{"files":["other.ts"],"references":[{"path":"./c.json"}]}`, `{"files":["dependency.ts"]}`, true},
		{"overlapping roots", `{"files":["target.ts","other.ts"]}`, "", false},
		{"nested overlapping roots", `{"files":["other.ts"],"references":[{"path":"./c.json"}]}`, `{"files":["target.ts"]}`, false},
		{"reference cycle", `{"files":["other.ts"],"references":[{"path":"./a.json"}]}`, "", false},
		{"unknown reference", `{"files":["other.ts"],"references":[{"path":"./missing.json"}]}`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := tspath.NormalizePath(t.TempDir())
			files := map[string]string{
				"a.json": `{"files":["target.ts"],"references":[{"path":"./b.json"}]}`,
				"b.json": test.b, "target.ts": "export const target = 1;",
				"other.ts": "export const other = 2;", "dependency.ts": "export const dependency = 3;",
			}
			if test.c != "" {
				files["c.json"] = test.c
			}
			writeProgramTestFiles(t, dir, files)
			fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			first := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "target.ts"))
			second := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "other.ts"))
			declaration := &rslintconfig.ProjectDeclaration{Patterns: rslintconfig.ProjectPaths{"a.json", "b.json"}, BaseDirectory: dir}
			loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
				Scope: ActiveOwners, Targets: target.Plan{Files: []target.File{first, second}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{
					first: {ExplicitProject: declaration}, second: {ExplicitProject: declaration},
				},
			}, dir, false)
			if err != nil {
				t.Fatal(err)
			}
			if (len(loads) == 2) != test.independent || (!test.independent && len(loads) != 0) {
				t.Fatalf("independent=%t, loads=%d", test.independent, len(loads))
			}
		})
	}
}

func TestProgramLoadsAllDeclaredWithoutLintTargets(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a.json": `{"files":["a.ts"]}`,
		"b.json": `{"files":["b.ts"]}`,
		"a.ts":   "interface Parent { value: string; } interface Child extends Parent { value: number; }",
		"b.ts":   `export const value: number = "wrong";`,
	})
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a.json", "b.json"}},
	}}}
	loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config}, Scope: AllDeclared,
	}, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("loads=%d, error=%v", len(loads), err)
	}
	var programs []*lintprogram.Program
	for index, load := range loads {
		if load.TargetCount != 0 || load.Options == nil || load.Options.Checkers != nil {
			t.Fatalf("zero-target Program changed compiler/checker metadata: %+v", load)
		}
		binding, err := load.Load()
		if err != nil || len(binding.Programs) != 1 || len(binding.TargetsByProgram) != 1 || len(binding.TargetsByProgram[0]) != 0 {
			t.Fatalf("load %d: binding=%+v, error=%v", index, binding, err)
		}
		want := tspath.ResolvePath(dir, []string{"a.json", "b.json"}[index])
		if binding.Programs[0].Options().ConfigFilePath.AsString() != want {
			t.Fatalf("declaration order changed: got %q, want %q", binding.Programs[0].Options().ConfigFilePath, want)
		}
		programs = append(programs, binding.Programs...)
	}
	diagnostics := collectProgramTypeDiagnostics(t, programs)
	if !containsTSDiagnostic(diagnostics, "TS2430") || !containsTSDiagnostic(diagnostics, "TS2322") {
		t.Fatalf("declared Programs lost type-check coverage: %+v", diagnostics)
	}

	t.Run("type-check-only reclaims completed project ASTs", func(t *testing.T) {
		session := NewSession(fsys)
		typeCheckLoads, err := session.PlanLoads(ProjectBuildRequest{
			Configs:         map[string]rslintconfig.RslintConfig{dir: config},
			Scope:           AllDeclared,
			SkipLintBinding: true,
		}, dir, false)
		if err != nil || len(typeCheckLoads) != 2 {
			t.Fatalf("loads=%d, error=%v", len(typeCheckLoads), err)
		}
		pathA := tspath.ResolvePath(dir, "a.ts")
		completedAST := func() weak.Pointer[ast.SourceFile] {
			first, loadErr := typeCheckLoads[0].Load()
			if loadErr != nil || len(first.Programs) != 1 || len(first.TargetsByProgram) != 0 {
				t.Fatalf("first load: %+v, error=%v", first, loadErr)
			}
			sf := first.Programs[0].GetSourceFile(pathA)
			if sf == nil {
				t.Fatalf("missing %q in first project Program", pathA)
			}
			if diags := collectProgramTypeDiagnostics(t, first.Programs); !containsTSDiagnostic(diags, "TS2430") {
				t.Fatalf("first project lost TS2430: %+v", diags)
			}
			return weak.Make(sf)
		}()
		waitWeakSourceReclaimed(t, completedAST, "completed type-check-only project AST")
		second, err := typeCheckLoads[1].Load()
		if err != nil || len(second.Programs) != 1 {
			t.Fatalf("second load: %+v, error=%v", second, err)
		}
		if diags := collectProgramTypeDiagnostics(t, second.Programs); !containsTSDiagnostic(diags, "TS2322") {
			t.Fatalf("second project lost TS2322: %+v", diags)
		}
		runtime.KeepAlive(session)
	})
}

func waitWeakSourceReclaimed(t *testing.T, ref weak.Pointer[ast.SourceFile], label string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for ref.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("loader retained %s after its Program completed", label)
		}
		runtime.GC()
		runtime.Gosched()
	}
}

func TestProgramLoadsStreamUnboundRootsWithSharedUniverse(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	const unboundCount = unboundRootBatchSize*2 + 16
	diskFiles := map[string]string{
		"a.json":            `{"files":["proj_a.ts"]}`,
		"b.json":            `{"files":["proj_b.ts"]}`,
		"proj_a.ts":         "export const a = 1;",
		"proj_b.ts":         "export const b = 2;",
		"ignored_extra.mts": "export const ignored = true;",
	}
	for i := range unboundCount {
		name := fmt.Sprintf("unbound_%03d.ts", i)
		if i == 0 {
			// Batch 0 file importing Batch 2 file via .mjs -> .ts fallback, plus
			// an extensionless import to an unlisted/ignored .mts file on disk.
			diskFiles[name] = fmt.Sprintf(
				"import './unbound_%03d.mjs';\nimport './ignored_extra';\nexport const v0 = 0;",
				unboundCount-1,
			)
			continue
		}
		diskFiles[name] = fmt.Sprintf("export const v%d = %d;", i, i)
	}
	writeProgramTestFiles(t, dir, diskFiles)
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))

	unboundTargets := make([]target.File, 0, unboundCount)
	basePolicies := make(map[target.File]rslintconfig.ProjectPolicy, unboundCount)
	for i := range unboundCount {
		file := testLintTarget(fsys, dir, tspath.ResolvePath(dir, fmt.Sprintf("unbound_%03d.ts", i)))
		unboundTargets = append(unboundTargets, file)
		basePolicies[file] = rslintconfig.ProjectPolicy{}
	}

	// 1. Pure source-only (>192 unbound roots, 0 tsconfigs, no cross-file rules)
	// streams into 3 bounded batches with identical cross-batch ResolveModule
	// and ResolveModuleTarget fallback behavior to monolithic LoadCLI.
	pureSession := NewSession(fsys)
	loads, err := pureSession.PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: unboundTargets},
		Policies: basePolicies,
	}, dir, false)
	if err != nil || len(loads) != 3 {
		t.Fatalf("pure source-only loads=%d (want 3), err=%v", len(loads), err)
	}
	if loads[0].TargetCount != 134 || loads[1].TargetCount != 133 || loads[2].TargetCount != 133 {
		t.Fatalf("unexpected batch sizes: %d, %d, %d", loads[0].TargetCount, loads[1].TargetCount, loads[2].TargetCount)
	}
	if loads[0].RootFileCount != 134 || loads[1].RootFileCount != 133 || loads[2].RootFileCount != 133 {
		t.Fatalf("unexpected batch RootFileCount: %d, %d, %d", loads[0].RootFileCount, loads[1].RootFileCount, loads[2].RootFileCount)
	}
	var streamedTargets []string
	var firstBatchProgram *lintprogram.Program
	for index, load := range loads {
		binding, loadErr := load.Load()
		if loadErr != nil || len(binding.Programs) != 1 {
			t.Fatalf("batch %d error=%v programs=%d", index, loadErr, len(binding.Programs))
		}
		if index == 0 {
			firstBatchProgram = binding.Programs[0]
		}
		streamedTargets = append(streamedTargets, binding.TargetsByProgram[0]...)
	}
	materialized, err := NewSession(fsys).LoadCLI(ProjectSet{}, target.Plan{Files: unboundTargets}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(streamedTargets, materialized.TargetsByProgram[0]) {
		t.Fatalf("streamed target order diverged from LoadCLI: got %d, want %d", len(streamedTargets), len(materialized.TargetsByProgram[0]))
	}
	wantCrossBatchTarget := tspath.ResolvePath(dir, fmt.Sprintf("unbound_%03d.ts", unboundCount-1))
	streamSF := firstBatchProgram.SourceFiles()[0]
	monoSF := materialized.Programs[0].SourceFiles()[0]
	firstSpec := modules.SourceFromSpecifier(streamSF.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
	monoSpec := modules.SourceFromSpecifier(monoSF.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
	streamResolved, _, streamOK := firstBatchProgram.ResolveModule(streamSF, firstSpec)
	monoResolved, _, monoOK := materialized.Programs[0].ResolveModule(monoSF, monoSpec)
	if !streamOK || !monoOK || streamResolved != wantCrossBatchTarget || monoResolved != wantCrossBatchTarget {
		t.Fatalf("cross-batch .mjs->.ts resolution mismatch: streamed=(%q,%t) mono=(%q,%t) want=%q",
			streamResolved, streamOK, monoResolved, monoOK, wantCrossBatchTarget)
	}
	_, _, streamIgnoredOK := firstBatchProgram.ResolveModule(
		streamSF,
		modules.SourceFromSpecifier(streamSF.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier),
	)
	_, _, monoIgnoredOK := materialized.Programs[0].ResolveModule(
		monoSF,
		modules.SourceFromSpecifier(monoSF.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier),
	)
	if streamIgnoredOK != monoIgnoredOK || streamIgnoredOK {
		t.Fatalf("unlisted/ignored .mts resolution diverged: streamed=%t mono=%t", streamIgnoredOK, monoIgnoredOK)
	}

	// 2. Enabling a cross-file AST rule on unbound files still streams into
	// 3 bounded batches backed by a shared RootUniverse with identical
	// ResolveModuleTarget and UniverseFiles to monolithic LoadCLI.
	crossFilePolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(basePolicies))
	for k, v := range basePolicies {
		crossFilePolicies[k] = v
	}
	crossFilePolicies[unboundTargets[len(unboundTargets)-1]] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	crossFileLoads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: unboundTargets},
		Policies: crossFilePolicies,
	}, dir, false)
	if err != nil || len(crossFileLoads) != 3 {
		t.Fatalf("cross-file unbound streaming loads=%d (want 3), err=%v", len(crossFileLoads), err)
	}
	if crossFileLoads[0].TargetCount != 134 || crossFileLoads[1].TargetCount != 133 || crossFileLoads[2].TargetCount != 133 {
		t.Fatalf("unexpected cross-file batch sizes: %d, %d, %d", crossFileLoads[0].TargetCount, crossFileLoads[1].TargetCount, crossFileLoads[2].TargetCount)
	}
	crossBatch0, err := crossFileLoads[0].Load()
	if err != nil || len(crossBatch0.Programs) != 1 {
		t.Fatalf("crossFileLoads[0].Load: %v", err)
	}
	crossSF := crossBatch0.Programs[0].SourceFiles()[0]
	crossSpec := modules.SourceFromSpecifier(crossSF.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
	streamTarget := crossBatch0.Programs[0].ResolveModuleTarget(crossSF, crossSpec)
	monoTarget := materialized.Programs[0].ResolveModuleTarget(monoSF, monoSpec)
	if streamTarget != monoTarget || !streamTarget.InUniverse {
		t.Fatalf("cross-batch .mjs->.ts ResolveModuleTarget mismatch: streamed=%+v mono=%+v", streamTarget, monoTarget)
	}
	if !slices.Equal(crossBatch0.Programs[0].ModuleGraph().UniverseFiles(), materialized.Programs[0].ModuleGraph().UniverseFiles()) {
		t.Fatalf("streamed UniverseFiles diverged from monolithic LoadCLI")
	}

	// 3. API compiler-backed roots (compilerRoots=true) never shard into root batches.
	apiLoads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    Targeted,
		Targets:  target.Plan{Files: unboundTargets},
		Policies: basePolicies,
	}, dir, true)
	if err != nil || len(apiLoads) != 0 {
		t.Fatalf("compilerRoots=true unexpectedly sharded unbound roots: loads=%d err=%v", len(apiLoads), err)
	}

	// 4. Single-project (1 tsconfig + >192 unbound roots): 1 + 3 = 4 loads both
	// without and with RequiresCrossFileAST enabled on unbound targets.
	projA := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "proj_a.ts"))
	singleDecl := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"a.json"},
		BaseDirectory: dir,
	}
	singleMixedTargets := append([]target.File{projA}, unboundTargets...)
	singleMixedPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(singleMixedTargets))
	for k, v := range basePolicies {
		singleMixedPolicies[k] = v
	}
	singleMixedPolicies[projA] = rslintconfig.ProjectPolicy{ExplicitProject: singleDecl}

	singleStreamed, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: singleMixedTargets},
		Policies: singleMixedPolicies,
	}, dir, false)
	if err != nil || len(singleStreamed) != 4 {
		t.Fatalf("1-project + unbound streamed loads=%d (want 4), err=%v", len(singleStreamed), err)
	}
	singleMixedPolicies[unboundTargets[0]] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	singleCrossFile, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: singleMixedTargets},
		Policies: singleMixedPolicies,
	}, dir, false)
	if err != nil || len(singleCrossFile) != 4 {
		t.Fatalf("1-project + cross-file unbound loads=%d (want 4), err=%v", len(singleCrossFile), err)
	}

	// 5. Multi-project (2 tsconfigs + >192 unbound roots): 2 + 3 = 5 loads both
	// without and with RequiresCrossFileAST enabled on unbound targets.
	projB := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "proj_b.ts"))
	decl := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"a.json", "b.json"},
		BaseDirectory: dir,
	}
	mixedTargets := append([]target.File{projA, projB}, unboundTargets...)
	mixedPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(mixedTargets))
	for k, v := range basePolicies {
		mixedPolicies[k] = v
	}
	mixedPolicies[projA] = rslintconfig.ProjectPolicy{ExplicitProject: decl}
	mixedPolicies[projB] = rslintconfig.ProjectPolicy{ExplicitProject: decl}

	mixedStreamed, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: mixedTargets},
		Policies: mixedPolicies,
	}, dir, false)
	if err != nil || len(mixedStreamed) != 5 {
		t.Fatalf("mixed streamed loads=%d (want 5), err=%v", len(mixedStreamed), err)
	}

	mixedPolicies[unboundTargets[0]] = rslintconfig.ProjectPolicy{RequiresCrossFileAST: true}
	mixedCrossFile, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
		Scope:    ActiveOwners,
		Targets:  target.Plan{Files: mixedTargets},
		Policies: mixedPolicies,
	}, dir, false)
	if err != nil || len(mixedCrossFile) != 5 ||
		mixedCrossFile[2].TargetCount != 134 ||
		mixedCrossFile[3].TargetCount != 133 ||
		mixedCrossFile[4].TargetCount != 133 {
		t.Fatalf("mixed cross-file loads=%d (want 5 with 3 balanced streamed unbound batches), err=%v", len(mixedCrossFile), err)
	}
}

func TestProgramLoadsShareSourceSnapshotAcrossProjectAndStreamedBatches(t *testing.T) {
	const (
		unboundCount = unboundRootBatchSize + 1
		originalText = "export const shared = 1;\n"
		editedText   = "export const shared = 2;\n"
	)

	for _, projectFirst := range []bool{true, false} {
		name := "project-before-batches"
		if !projectFirst {
			name = "batches-before-project"
		}
		t.Run(name, func(t *testing.T) {
			dir := tspath.NormalizePath(t.TempDir())
			diskFiles := map[string]string{
				"tsconfig.json": `{"files":["entry.ts"],"compilerOptions":{"noLib":true}}`,
				"entry.ts":      `import { shared } from "./shared"; export const entry = shared;`,
				"shared.ts":     originalText,
			}
			for i := 1; i < unboundCount; i++ {
				diskFiles[fmt.Sprintf("u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
			}
			writeProgramTestFiles(t, dir, diskFiles)

			rawFS := bundled.WrapFS(osvfs.FS())
			entryTarget := testLintTarget(rawFS, dir, tspath.ResolvePath(dir, "entry.ts"))
			sharedPath := tspath.ResolvePath(dir, "shared.ts")
			sharedTarget := testLintTarget(rawFS, dir, sharedPath)
			allTargets := make([]target.File, 0, 1+unboundCount)
			allTargets = append(allTargets, entryTarget, sharedTarget)
			for i := 1; i < unboundCount; i++ {
				allTargets = append(allTargets, testLintTarget(rawFS, dir, tspath.ResolvePath(dir, fmt.Sprintf("u_%03d.ts", i))))
			}

			decl := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"tsconfig.json"},
				BaseDirectory: dir,
			}
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(allTargets))
			for _, file := range allTargets {
				policies[file] = rslintconfig.ProjectPolicy{}
			}
			policies[entryTarget] = rslintconfig.ProjectPolicy{ExplicitProject: decl}

			plan := target.Plan{Files: allTargets}
			frozenFS, err := WithFrozenIO(rawFS, plan.PathSpaces(), plan.Files)
			if err != nil {
				t.Fatalf("WithFrozenIO: %v", err)
			}
			session := NewSession(frozenFS)
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:    ActiveOwners,
				Targets:  plan,
				Policies: policies,
			}, dir, false)
			if err != nil || len(loads) != 3 {
				t.Fatalf("loads=%d (want 3: 1 project + 2 batches), err=%v", len(loads), err)
			}

			var projectSharedText string
			var batchSharedText string
			recordBatch := func(index int) weak.Pointer[ast.SourceFile] {
				binding, loadErr := loads[index].Load()
				if loadErr != nil || len(binding.Programs) != 1 {
					t.Fatalf("batch load %d: %+v, err=%v", index, binding, loadErr)
				}
				prog := binding.Programs[0]
				if sf := prog.GetSourceFile(sharedPath); sf != nil {
					batchSharedText = sf.Text()
				}
				return weak.Make(prog.SourceFiles()[0])
			}
			recordProject := func() weak.Pointer[ast.SourceFile] {
				binding, loadErr := loads[0].Load()
				if loadErr != nil || len(binding.Programs) != 1 {
					t.Fatalf("project load: %+v, err=%v", binding, loadErr)
				}
				sf := binding.Programs[0].GetSourceFile(sharedPath)
				if sf == nil {
					t.Fatalf("configured project did not include imported %q", sharedPath)
				}
				projectSharedText = sf.Text()
				return weak.Make(sf)
			}

			if projectFirst {
				projAST := recordProject()
				waitWeakSourceReclaimed(t, projAST, "completed configured project AST")
				if err := os.WriteFile(sharedPath, []byte(editedText), 0o644); err != nil {
					t.Fatalf("overwrite shared.ts: %v", err)
				}
				batch1AST := recordBatch(1)
				waitWeakSourceReclaimed(t, batch1AST, "completed first streamed batch AST")
				batch2AST := recordBatch(2)
				waitWeakSourceReclaimed(t, batch2AST, "completed second streamed batch AST")
			} else {
				batch1AST := recordBatch(1)
				waitWeakSourceReclaimed(t, batch1AST, "completed first streamed batch AST")
				if err := os.WriteFile(sharedPath, []byte(editedText), 0o644); err != nil {
					t.Fatalf("overwrite shared.ts: %v", err)
				}
				batch2AST := recordBatch(2)
				waitWeakSourceReclaimed(t, batch2AST, "completed second streamed batch AST")
				projAST := recordProject()
				waitWeakSourceReclaimed(t, projAST, "completed configured project AST")
			}

			if projectSharedText != originalText || batchSharedText != originalText {
				t.Fatalf("split source versions within one Session: project=%q batch=%q want=%q",
					projectSharedText, batchSharedText, originalText)
			}
			// Completing PlanLoads releases only the AST construction cache; Session's
			// frozen source snapshots stay intact until explicit InvalidateSourceSnapshots.
			request := ProjectBuildRequest{
				Scope:    ActiveOwners,
				Targets:  plan,
				Policies: policies,
			}
			rebuiltSet, err := session.BuildProjects(request)
			if err != nil {
				t.Fatalf("BuildProjects reuse before invalidation: %v", err)
			}
			rebuiltBinding, err := session.LoadCLI(rebuiltSet, plan, dir, false)
			if err != nil {
				t.Fatalf("LoadCLI reuse before invalidation: %v", err)
			}
			if got := rebuiltBinding.Programs[0].GetSourceFile(sharedPath).Text(); got != originalText {
				t.Fatalf("completed PlanLoads implicitly invalidated Session source snapshots: got %q, want %q", got, originalText)
			}
			session.InvalidateSourceSnapshots()
			afterInvalidateSet, err := session.BuildProjects(request)
			if err != nil {
				t.Fatalf("BuildProjects reuse after invalidation: %v", err)
			}
			afterInvalidateBinding, err := session.LoadCLI(afterInvalidateSet, plan, dir, false)
			if err != nil {
				t.Fatalf("LoadCLI reuse after invalidation: %v", err)
			}
			if got := afterInvalidateBinding.Programs[0].GetSourceFile(sharedPath).Text(); got != editedText {
				t.Fatalf("InvalidateSourceSnapshots did not observe updated file: got %q, want %q", got, editedText)
			}
			runtime.KeepAlive(session)
		})
	}
}

func TestPureSourceOnlyStreamedBatchesReclaimSourceTextPerBatch(t *testing.T) {
	const (
		totalFiles = unboundRootBatchSize*2 + 1 // 385 files: 192 + 192 + 1
		bodySize   = 64 * 1024
	)
	dir := tspath.NormalizePath(t.TempDir())
	padding := strings.Repeat("x", bodySize)
	diskFiles := make(map[string]string, totalFiles+2)
	diskFiles["unrelated.json"] = `{"files":["unrelated.ts"],"compilerOptions":{"noLib":true}}`
	diskFiles["unrelated.ts"] = "export const unrelated = 1;\n"
	for i := range totalFiles {
		diskFiles[fmt.Sprintf("file_%03d.ts", i)] = fmt.Sprintf("export const payload_%03d = %q;\n", i, padding)
	}
	writeProgramTestFiles(t, dir, diskFiles)

	for _, buildProjectFirst := range []bool{false, true} {
		name := "fresh-session"
		if buildProjectFirst {
			name = "after-unrelated-project-build"
		}
		t.Run(name, func(t *testing.T) {
			rawFS := projectfs.NewCachedDiskFS()
			targets := make([]target.File, 0, totalFiles)
			policies := make(map[target.File]rslintconfig.ProjectPolicy, totalFiles)
			for i := range totalFiles {
				file := testLintTarget(rawFS, dir, tspath.ResolvePath(dir, fmt.Sprintf("file_%03d.ts", i)))
				targets = append(targets, file)
				policies[file] = rslintconfig.ProjectPolicy{}
			}
			unrelatedTarget := testLintTarget(rawFS, dir, tspath.ResolvePath(dir, "unrelated.ts"))
			allFrozenTargets := append(slices.Clone(targets), unrelatedTarget)
			frozenFS, err := WithFrozenIO(rawFS, target.Plan{Files: allFrozenTargets}.PathSpaces(), allFrozenTargets)
			if err != nil {
				t.Fatalf("WithFrozenIO: %v", err)
			}
			session := NewSession(frozenFS)
			if buildProjectFirst {
				unrelatedPlan := target.Plan{Files: []target.File{unrelatedTarget}}
				unrelatedDecl := &rslintconfig.ProjectDeclaration{
					Patterns:      rslintconfig.ProjectPaths{"unrelated.json"},
					BaseDirectory: dir,
				}
				unrelatedSet, buildErr := session.BuildProjects(ProjectBuildRequest{
					Scope:   Targeted,
					Targets: unrelatedPlan,
					Policies: map[target.File]rslintconfig.ProjectPolicy{
						unrelatedTarget: {ExplicitProject: unrelatedDecl},
					},
				})
				if buildErr != nil || unrelatedSet.Len() != 1 {
					t.Fatalf("unrelated BuildProjects len=%d err=%v", unrelatedSet.Len(), buildErr)
				}
				if _, loadErr := session.LoadCLI(unrelatedSet, unrelatedPlan, dir, false); loadErr != nil {
					t.Fatalf("unrelated LoadCLI: %v", loadErr)
				}
				session.ReleaseBuildCache()
			}

			plan := target.Plan{Files: targets}
			loads, err := session.PlanLoads(ProjectBuildRequest{
				Scope:    ActiveOwners,
				Targets:  plan,
				Policies: policies,
				OneShot:  true,
			}, dir, false)
			if err != nil || len(loads) != 3 {
				t.Fatalf("loads=%d (want 3), err=%v", len(loads), err)
			}
			if loads[0].TargetCount != 129 || loads[1].TargetCount != 128 || loads[2].TargetCount != 128 {
				t.Fatalf("unexpected batch target counts: %d, %d, %d", loads[0].TargetCount, loads[1].TargetCount, loads[2].TargetCount)
			}

			completedASTs, completedTextBuffers := func() ([]weak.Pointer[ast.SourceFile], []weak.Pointer[byte]) {
				astRefs := make([]weak.Pointer[ast.SourceFile], 0, loads[0].TargetCount+loads[1].TargetCount)
				textRefs := make([]weak.Pointer[byte], 0, loads[0].TargetCount+loads[1].TargetCount)
				for batchIdx := range 2 {
					binding, loadErr := loads[batchIdx].Load()
					if loadErr != nil || len(binding.Programs) != 1 {
						t.Fatalf("batch %d load: %+v, err=%v", batchIdx, binding, loadErr)
					}
					sfs := binding.Programs[0].SourceFiles()
					if len(sfs) != loads[batchIdx].TargetCount {
						t.Fatalf("batch %d SourceFiles=%d, want %d", batchIdx, len(sfs), loads[batchIdx].TargetCount)
					}
					for _, sf := range sfs {
						text := sf.Text()
						if len(text) < bodySize {
							t.Fatalf("unexpected source text length %d < %d", len(text), bodySize)
						}
						astRefs = append(astRefs, weak.Make(sf))
						textRefs = append(textRefs, weak.Make(unsafe.StringData(text)))
					}
				}
				return astRefs, textRefs
			}()

			// Before the 385th file's batch loads, all 384 completed ASTs and 64 KiB
			// source-text buffers must be unreachable even while Session and loads[2] live.
			deadline := time.Now().Add(5 * time.Second)
			for {
				liveASTs := 0
				for _, ref := range completedASTs {
					if ref.Value() != nil {
						liveASTs++
					}
				}
				liveBuffers := 0
				for _, ref := range completedTextBuffers {
					if ref.Value() != nil {
						liveBuffers++
					}
				}
				if liveASTs == 0 && liveBuffers == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("completed source-only batches retained %d/%d ASTs and %d/%d 64 KiB source buffers before final batch loaded",
						liveASTs, len(completedASTs), liveBuffers, len(completedTextBuffers))
				}
				runtime.GC()
				runtime.Gosched()
			}

			finalBinding, err := loads[2].Load()
			if err != nil || len(finalBinding.Programs) != 1 || len(finalBinding.Programs[0].SourceFiles()) != loads[2].TargetCount {
				t.Fatalf("final batch load: %+v, err=%v", finalBinding, err)
			}
			runtime.KeepAlive(session)
			runtime.KeepAlive(loads)
		})
	}
}

func TestReusableSessionPreservesSourceVersionAcrossUnboundBatchThreshold(t *testing.T) {
	const (
		v1Text = "export const version = 'v1';\n"
		v2Text = "export const version = 'v2';\n"
	)
	for _, targetCount := range []int{unboundRootBatchSize, unboundRootBatchSize + 1} {
		t.Run(fmt.Sprintf("targets-%d", targetCount), func(t *testing.T) {
			dir := tspath.NormalizePath(t.TempDir())
			diskFiles := make(map[string]string, targetCount)
			for i := range targetCount {
				if i == 0 {
					diskFiles["file_000.ts"] = v1Text
					continue
				}
				diskFiles[fmt.Sprintf("file_%03d.ts", i)] = fmt.Sprintf("export const n%d = %d;\n", i, i)
			}
			writeProgramTestFiles(t, dir, diskFiles)

			fsys := bundled.WrapFS(osvfs.FS())
			targets := make([]target.File, 0, targetCount)
			policies := make(map[target.File]rslintconfig.ProjectPolicy, targetCount)
			for i := range targetCount {
				file := testLintTarget(fsys, dir, tspath.ResolvePath(dir, fmt.Sprintf("file_%03d.ts", i)))
				targets = append(targets, file)
				policies[file] = rslintconfig.ProjectPolicy{}
			}
			plan := target.Plan{Files: targets}
			editedPath := targets[0].Path
			request := ProjectBuildRequest{
				Scope:    ActiveOwners,
				Targets:  plan,
				Policies: policies,
			}

			session := NewSession(fsys)
			loads, err := session.PlanLoads(request, dir, false)
			if err != nil {
				t.Fatalf("PlanLoads: %v", err)
			}
			var initialPrograms []*lintprogram.Program
			if targetCount <= unboundRootBatchSize {
				if len(loads) != 0 {
					t.Fatalf("expected whole-binding fallback for %d targets, got %d loads", targetCount, len(loads))
				}
				set, buildErr := session.BuildProjects(request)
				if buildErr != nil {
					t.Fatalf("BuildProjects: %v", buildErr)
				}
				binding, loadErr := session.LoadCLI(set, plan, dir, false)
				if loadErr != nil {
					t.Fatalf("LoadCLI: %v", loadErr)
				}
				session.ReleaseBuildCache()
				initialPrograms = binding.Programs
			} else {
				if len(loads) != 2 {
					t.Fatalf("expected 2 streamed batches for %d targets, got %d loads", targetCount, len(loads))
				}
				for idx, load := range loads {
					binding, loadErr := load.Load()
					if loadErr != nil {
						t.Fatalf("batch %d Load: %v", idx, loadErr)
					}
					initialPrograms = append(initialPrograms, binding.Programs...)
				}
			}
			if got := initialPrograms[0].GetSourceFile(editedPath).Text(); got != v1Text {
				t.Fatalf("initial load read %q, want %q", got, v1Text)
			}

			// Mutate disk while original Programs are still alive and before any
			// call to InvalidateSourceSnapshots. Same-session rebuilds must read v1
			// regardless of whether targetCount crossed unboundRootBatchSize.
			if err := os.WriteFile(editedPath, []byte(v2Text), 0o644); err != nil {
				t.Fatalf("overwrite %q: %v", editedPath, err)
			}
			rebuiltSet, err := session.BuildProjects(request)
			if err != nil {
				t.Fatalf("same-session BuildProjects: %v", err)
			}
			rebuiltBinding, err := session.LoadCLI(rebuiltSet, plan, dir, false)
			if err != nil {
				t.Fatalf("same-session LoadCLI: %v", err)
			}
			session.ReleaseBuildCache()
			if got := rebuiltBinding.Programs[0].GetSourceFile(editedPath).Text(); got != v1Text {
				t.Fatalf("same-session rebuild for %d targets read %q before InvalidateSourceSnapshots, want %q",
					targetCount, got, v1Text)
			}

			// Explicit invalidation begins the next source generation and reads v2.
			session.InvalidateSourceSnapshots()
			refreshedSet, err := session.BuildProjects(request)
			if err != nil {
				t.Fatalf("post-invalidation BuildProjects: %v", err)
			}
			refreshedBinding, err := session.LoadCLI(refreshedSet, plan, dir, false)
			if err != nil {
				t.Fatalf("post-invalidation LoadCLI: %v", err)
			}
			if got := refreshedBinding.Programs[0].GetSourceFile(editedPath).Text(); got != v2Text {
				t.Fatalf("post-invalidation rebuild for %d targets read %q, want %q", targetCount, got, v2Text)
			}
			runtime.KeepAlive(initialPrograms)
		})
	}
}

func TestPlanLoadsCompletionPreservesSessionSnapshotsForReuse(t *testing.T) {
	const (
		originalA = "export const a: number = 1;\n"
		editedA   = "export const a: number = 2;\n"
		originalB = "export const b: number = 10;\n"
	)
	dir := tspath.NormalizePath(t.TempDir())
	pathA := tspath.ResolvePath(dir, "a.ts")
	pathB := tspath.ResolvePath(dir, "b.ts")
	writeProgramTestFiles(t, dir, map[string]string{
		"a.json": `{"files":["a.ts"],"compilerOptions":{"noLib":true}}`,
		"b.json": `{"files":["b.ts"],"compilerOptions":{"noLib":true}}`,
		"a.ts":   originalA,
		"b.ts":   originalB,
	})
	fsys := bundled.WrapFS(osvfs.FS())
	config := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"a.json", "b.json"},
			},
		},
	}}
	configs := map[string]rslintconfig.RslintConfig{dir: config}
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          config,
		ConfigDirectory: dir,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities([]string{pathA, pathB}, fsys),
	}))
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	decl := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"a.json", "b.json"},
		BaseDirectory: dir,
	}
	policies := map[target.File]rslintconfig.ProjectPolicy{
		plan.Files[0]: {ExplicitProject: decl},
		plan.Files[1]: {ExplicitProject: decl},
	}
	request := ProjectBuildRequest{
		Configs:  configs,
		Targets:  plan,
		Policies: policies,
		Scope:    ActiveOwners,
	}

	t.Run("overlay preflight freezes disk sources", func(t *testing.T) {
		const overlayB = "export const b: number = 20;\n"
		overlay := hostfs.NewTypedOverlayVFS(fsys, map[string]string{pathB: overlayB})
		session := NewOverlaySession(overlay)
		loads, err := session.PlanLoads(request, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads loads=%d, err=%v", len(loads), err)
		}
		if err := os.WriteFile(pathA, []byte(editedA), 0o644); err != nil {
			t.Fatal(err)
		}
		for i, tc := range []struct{ path, want string }{{pathA, originalA}, {pathB, overlayB}} {
			binding, err := loads[i].Load()
			if err != nil {
				t.Fatal(err)
			}
			if got := binding.Programs[0].GetSourceFile(tc.path).Text(); got != tc.want {
				t.Fatalf("load %d observed %q, want %q", i, got, tc.want)
			}
		}
	})

	for _, serialPlan := range []bool{false, true} {
		t.Run(fmt.Sprintf("serialPlan=%t", serialPlan), func(t *testing.T) {
			if err := os.WriteFile(pathA, []byte(originalA), 0o644); err != nil {
				t.Fatalf("reset a.ts: %v", err)
			}
			session := NewSession(fsys)
			planReq := request
			planReq.SingleThreaded = serialPlan
			loads, err := session.PlanLoads(planReq, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("PlanLoads loads=%d (want 2), err=%v", len(loads), err)
			}
			for i, load := range loads {
				if _, loadErr := load.Load(); loadErr != nil {
					t.Fatalf("load %d: %v", i, loadErr)
				}
			}

			// Edit a.ts on disk after both planned loads have completed. Rebuilding
			// on the same Session ( via BuildProjects or a second PlanLoads ) without
			// InvalidateSourceSnapshots must still observe originalA.
			if err := os.WriteFile(pathA, []byte(editedA), 0o644); err != nil {
				t.Fatalf("overwrite a.ts: %v", err)
			}
			rebuilt, err := session.BuildProjects(request)
			if err != nil || rebuilt.Len() != 2 {
				t.Fatalf("BuildProjects reuse len=%d (want 2), err=%v", rebuilt.Len(), err)
			}
			if got := rebuilt.Programs()[0].GetSourceFile(pathA).Text(); got != originalA {
				t.Fatalf("reused Session BuildProjects observed disk edit without InvalidateSourceSnapshots: got %q, want %q", got, originalA)
			}
			session.ReleaseBuildCache()

			secondLoads, err := session.PlanLoads(request, dir, false)
			if err != nil || len(secondLoads) != 2 {
				t.Fatalf("second PlanLoads loads=%d (want 2), err=%v", len(secondLoads), err)
			}
			firstReusedBinding, err := secondLoads[0].Load()
			if err != nil {
				t.Fatalf("second PlanLoads load 0: %v", err)
			}
			if _, err := secondLoads[1].Load(); err != nil {
				t.Fatalf("second PlanLoads load 1: %v", err)
			}
			if got := firstReusedBinding.Programs[0].GetSourceFile(pathA).Text(); got != originalA {
				t.Fatalf("reused Session PlanLoads observed disk edit without InvalidateSourceSnapshots: got %q, want %q", got, originalA)
			}

			// Explicit invalidation begins the next source generation and reads editedA.
			session.InvalidateSourceSnapshots()
			refreshed, err := session.BuildProjects(request)
			if err != nil || refreshed.Len() != 2 {
				t.Fatalf("BuildProjects after InvalidateSourceSnapshots len=%d (want 2), err=%v", refreshed.Len(), err)
			}
			if got := refreshed.Programs()[0].GetSourceFile(pathA).Text(); got != editedA {
				t.Fatalf("Session after InvalidateSourceSnapshots did not read disk edit: got %q, want %q", got, editedA)
			}
		})
	}
}

type dirEntriesCountingFS struct {
	vfs.FS
	mu     sync.Mutex
	counts map[string]int
}

func (f *dirEntriesCountingFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	normalized := tspath.NormalizePath(path.AsString())
	f.mu.Lock()
	if f.counts == nil {
		f.counts = make(map[string]int)
	}
	f.counts[normalized]++
	f.mu.Unlock()
	return f.FS.GetAccessibleEntries(path)
}

func (f *dirEntriesCountingFS) ReadSourceBOM(path string) (bool, error) {
	return sourcebom.ReadSourceBOM(f.FS, path)
}

func (f *dirEntriesCountingFS) count(path string) int {
	normalized := tspath.NormalizePath(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[normalized]
}

func TestSingleProjectFallbackDoesNotRepeatDirectoryListing(t *testing.T) {
	const fileCount = unboundRootBatchSize + 1
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := map[string]string{
		"tsconfig.json": `{"include":["src"],"compilerOptions":{"noLib":true}}`,
	}
	for i := range fileCount {
		diskFiles[fmt.Sprintf("src/file_%03d.ts", i)] = fmt.Sprintf("export const v%d = %d;\n", i, i)
	}
	writeProgramTestFiles(t, dir, diskFiles)
	srcDir := tspath.ResolvePath(dir, "src")

	for _, scope := range []ProjectScope{Targeted, ActiveOwners, AllDeclared} {
		t.Run(fmt.Sprintf("scope-%d", scope), func(t *testing.T) {
			countingFS := &dirEntriesCountingFS{FS: bundled.WrapFS(osvfs.FS())}
			targets := make([]target.File, 0, fileCount)
			for i := range fileCount {
				targets = append(targets, testLintTarget(countingFS, dir, tspath.ResolvePath(srcDir, fmt.Sprintf("file_%03d.ts", i))))
			}
			decl := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"tsconfig.json"},
				BaseDirectory: dir,
			}
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targets))
			for _, file := range targets {
				policies[file] = rslintconfig.ProjectPolicy{ExplicitProject: decl}
			}
			plan := target.Plan{Files: targets}
			frozenFS, err := WithFrozenIO(countingFS, plan.PathSpaces(), plan.Files)
			if err != nil {
				t.Fatalf("WithFrozenIO: %v", err)
			}
			session := NewSession(frozenFS)
			configs := map[string]rslintconfig.RslintConfig{
				dir: projectConfig("./tsconfig.json"),
			}
			request := ProjectBuildRequest{
				Configs:  configs,
				Targets:  plan,
				Policies: policies,
				Scope:    scope,
			}

			planRequest := request
			planRequest.OneShot = true
			loads, err := session.PlanLoads(planRequest, dir, false)
			if err != nil || len(loads) != 0 {
				t.Fatalf("PlanLoads expected fallback (0 loads), got %d, err=%v", len(loads), err)
			}
			set, err := session.BuildProjects(request)
			if err != nil || set.Len() != 1 {
				t.Fatalf("BuildProjects len=%d (want 1), err=%v", set.Len(), err)
			}
			if session.plannedFallback != nil {
				t.Fatal("plannedFallback remained on Session after BuildProjects consumed it")
			}
			binding, err := session.LoadCLI(set, plan, dir, false)
			if err != nil || len(binding.Programs) != 1 || len(binding.TargetsByProgram[0]) != fileCount {
				t.Fatalf("LoadCLI programs=%d targets=%v err=%v", len(binding.Programs), len(binding.TargetsByProgram), err)
			}
			if got := countingFS.count(srcDir); got != 1 {
				t.Fatalf("GetAccessibleEntries(%q) called %d times, want 1", srcDir, got)
			}
		})
	}

	t.Run("all-declared-with-non-target-roots-and-gap-target", func(t *testing.T) {
		extraDir := tspath.NormalizePath(t.TempDir())
		extraFiles := map[string]string{
			"tsconfig.json":    `{"include":["src"],"compilerOptions":{"noLib":true}}`,
			"src/ignored_a.ts": "export const ia = 1;\n",
			"src/ignored_b.ts": "export const ib = 2;\n",
			"outside_gap.ts":   "export const gap = 3;\n",
		}
		for i := range fileCount {
			extraFiles[fmt.Sprintf("src/file_%03d.ts", i)] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		}
		writeProgramTestFiles(t, extraDir, extraFiles)
		extraSrc := tspath.ResolvePath(extraDir, "src")

		runPass := func(withPlanLoads bool) int {
			countingFS := &dirEntriesCountingFS{FS: bundled.WrapFS(osvfs.FS())}
			targets := make([]target.File, 0, fileCount+1)
			for i := range fileCount {
				targets = append(targets, testLintTarget(countingFS, extraDir, tspath.ResolvePath(extraSrc, fmt.Sprintf("file_%03d.ts", i))))
			}
			targets = append(targets, testLintTarget(countingFS, extraDir, tspath.ResolvePath(extraDir, "outside_gap.ts")))
			decl := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"tsconfig.json"},
				BaseDirectory: extraDir,
			}
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targets))
			for _, file := range targets {
				policies[file] = rslintconfig.ProjectPolicy{ExplicitProject: decl}
			}
			plan := target.Plan{Files: targets}
			frozenFS, err := WithFrozenIO(countingFS, plan.PathSpaces(), plan.Files)
			if err != nil {
				t.Fatalf("WithFrozenIO: %v", err)
			}
			session := NewSession(frozenFS)
			request := ProjectBuildRequest{
				Configs:  map[string]rslintconfig.RslintConfig{extraDir: projectConfig("./tsconfig.json")},
				Targets:  plan,
				Policies: policies,
				Scope:    AllDeclared,
			}
			if withPlanLoads {
				loads, err := session.PlanLoads(request, extraDir, false)
				if err != nil || len(loads) != 0 {
					t.Fatalf("PlanLoads expected fallback, got %d, err=%v", len(loads), err)
				}
			}
			set, err := session.BuildProjects(request)
			if err != nil || set.Len() != 1 {
				t.Fatalf("BuildProjects len=%d, err=%v", set.Len(), err)
			}
			binding, err := session.LoadCLI(set, plan, extraDir, false)
			if err != nil || len(binding.Programs) != 2 {
				t.Fatalf("LoadCLI programs=%d (want 2: 1 project + 1 gap), err=%v", len(binding.Programs), err)
			}
			return countingFS.count(extraSrc)
		}

		baseline := runPass(false)
		withPlanner := runPass(true)
		if withPlanner != baseline {
			t.Fatalf("PlanLoads+BuildProjects+LoadCLI listed %q %d times, want baseline %d", extraSrc, withPlanner, baseline)
		}
	})
}

func TestPlannedProjectFallbackInvalidationAndMultiProjectFallbacks(t *testing.T) {
	t.Run("fallback-invalidates-on-mutated-configs-or-policies", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"a.json": `{"files":["a.ts"],"compilerOptions":{"noLib":true}}`,
			"b.json": `{"files":["b.ts"],"compilerOptions":{"noLib":true}}`,
			"a.ts":   "export const a = 1;\n",
			"b.ts":   "export const b = 2;\n",
		})
		fsys := bundled.WrapFS(osvfs.FS())

		// 1. In-place Configs mutation in AllDeclared discards stale fallback.
		session := NewSession(fsys)
		configs := map[string]rslintconfig.RslintConfig{dir: projectConfig("./a.json")}
		req := ProjectBuildRequest{Configs: configs, Scope: AllDeclared}
		if loads, err := session.PlanLoads(req, dir, false); err != nil || len(loads) != 0 {
			t.Fatalf("PlanLoads loads=%d err=%v", len(loads), err)
		}
		configs[dir][0].LanguageOptions.ParserOptions.Project[0] = "./b.json"
		set, err := session.BuildProjects(req)
		if err != nil || set.Len() != 1 {
			t.Fatalf("BuildProjects len=%d err=%v", set.Len(), err)
		}
		if got, want := set.Programs()[0].Options().ConfigFilePath.AsString(), tspath.ResolvePath(dir, "b.json"); got != want {
			t.Fatalf("in-place Configs mutation reused stale fallback: got %q, want %q", got, want)
		}

		// 2. In-place ExplicitProject.Patterns mutation in Policies discards stale fallback.
		targetA := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "a.ts"))
		targetB := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "b.ts"))
		decl := &rslintconfig.ProjectDeclaration{
			Patterns:      rslintconfig.ProjectPaths{"a.json"},
			BaseDirectory: dir,
		}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: decl},
			targetB: {ExplicitProject: decl},
		}
		targetReq := ProjectBuildRequest{
			Targets:  target.Plan{Files: []target.File{targetA, targetB}},
			Policies: policies,
			Scope:    ActiveOwners,
		}
		session2 := NewSession(fsys)
		if loads, err := session2.PlanLoads(targetReq, dir, false); err != nil || len(loads) != 0 {
			t.Fatalf("PlanLoads loads=%d err=%v", len(loads), err)
		}
		decl.Patterns[0] = "b.json"
		set2, err := session2.BuildProjects(targetReq)
		if err != nil || set2.Len() != 1 {
			t.Fatalf("BuildProjects after pattern mutation len=%d err=%v", set2.Len(), err)
		}
		if got, want := set2.Programs()[0].Options().ConfigFilePath.AsString(), tspath.ResolvePath(dir, "b.json"); got != want {
			t.Fatalf("in-place ExplicitProject.Patterns mutation reused stale fallback: got %q, want %q", got, want)
		}

		// 3. 256 targets sharing 1 ProjectDeclaration with 32 patterns validate
		// the shared declaration pair once while still catching pattern mutation
		// and single-target declaration replacement.
		const (
			sharedTargetCount = 256
			patternCount      = 32
		)
		sharedTargets := make([]target.File, sharedTargetCount)
		for i := range sharedTargetCount {
			p := tspath.ResolvePath(dir, fmt.Sprintf("virtual_%03d.ts", i))
			sharedTargets[i] = target.File{Path: p, CanonicalPath: p, ConfigDirectory: dir}
		}
		patterns := make(rslintconfig.ProjectPaths, patternCount)
		for i := range patternCount {
			patterns[i] = fmt.Sprintf("p_%02d.json", i)
		}
		patterns[0] = "a.json"
		sharedDecl := &rslintconfig.ProjectDeclaration{
			Patterns:      patterns,
			BaseDirectory: dir,
		}
		sharedPolicies := make(map[target.File]rslintconfig.ProjectPolicy, sharedTargetCount)
		for _, tf := range sharedTargets {
			sharedPolicies[tf] = rslintconfig.ProjectPolicy{ExplicitProject: sharedDecl}
		}
		sharedReq := ProjectBuildRequest{
			Targets:  target.Plan{Files: sharedTargets},
			Policies: sharedPolicies,
			Scope:    ActiveOwners,
		}
		session3 := NewSession(fsys)
		session3.storePlannedFallback(sharedReq, projectPlan{}, nil, false, nil, nil, nil)
		if session3.plannedFallback == nil || !session3.plannedFallback.matches(sharedReq) {
			t.Fatal("expected fallback.matches to succeed for 256 targets sharing 1 declaration")
		}
		// Replacing only the last target's declaration pointer with distinct patterns must fail.
		otherPatterns := slices.Clone(patterns)
		otherPatterns[patternCount-1] = "b.json"
		sharedPolicies[sharedTargets[sharedTargetCount-1]] = rslintconfig.ProjectPolicy{
			ExplicitProject: &rslintconfig.ProjectDeclaration{
				Patterns:      otherPatterns,
				BaseDirectory: dir,
			},
		}
		if session3.plannedFallback.matches(sharedReq) {
			t.Fatal("expected fallback.matches to reject replacement declaration on last target")
		}
		sharedPolicies[sharedTargets[sharedTargetCount-1]] = rslintconfig.ProjectPolicy{ExplicitProject: sharedDecl}
		// Mutating the shared declaration's last pattern in place must also fail.
		sharedDecl.Patterns[patternCount-1] = "b.json"
		if session3.plannedFallback.matches(sharedReq) {
			t.Fatal("expected fallback.matches to reject in-place mutation of shared declaration patterns")
		}
	})

	t.Run("site-3-rejected-js-root-fallback-on-same-session", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"a.json":     `{"files":["legacy.js","ts_only.ts"],"compilerOptions":{"allowJs":false,"noLib":true}}`,
			"b.json":     `{"files":["legacy.js"],"compilerOptions":{"allowJs":true,"checkJs":false,"noEmit":true,"noLib":true}}`,
			"legacy.js":  "export const legacy = 1;\n",
			"ts_only.ts": "export const typed = 2;\n",
		})
		countingFS := &dirEntriesCountingFS{FS: bundled.WrapFS(osvfs.FS())}
		jsTarget := testLintTarget(countingFS, dir, tspath.ResolvePath(dir, "legacy.js"))
		tsTarget := testLintTarget(countingFS, dir, tspath.ResolvePath(dir, "ts_only.ts"))
		decl := &rslintconfig.ProjectDeclaration{
			Patterns:      rslintconfig.ProjectPaths{"a.json", "b.json"},
			BaseDirectory: dir,
		}
		plan := target.Plan{Files: []target.File{jsTarget, tsTarget}}
		request := ProjectBuildRequest{
			Targets: plan,
			Policies: map[target.File]rslintconfig.ProjectPolicy{
				jsTarget: {ExplicitProject: decl},
				tsTarget: {ExplicitProject: decl},
			},
			Scope: ActiveOwners,
		}
		session := NewSession(countingFS)
		loads, err := session.PlanLoads(request, dir, false)
		if err != nil || len(loads) != 0 {
			t.Fatalf("expected Site 3 fallback for rejected .js root, got loads=%d err=%v", len(loads), err)
		}
		set, err := session.BuildProjects(request)
		if err != nil || set.Len() != 2 {
			t.Fatalf("BuildProjects len=%d (want 2), err=%v", set.Len(), err)
		}
		binding, err := session.LoadCLI(set, plan, dir, false)
		if err != nil || len(binding.Programs) != 2 {
			t.Fatalf("LoadCLI programs=%d err=%v", len(binding.Programs), err)
		}
		if !slices.Equal(binding.TargetsByProgram[0], []string{tsTarget.Path}) ||
			!slices.Equal(binding.TargetsByProgram[1], []string{jsTarget.Path}) {
			t.Fatalf("rejected .js root fallback binding changed: %v", binding.TargetsByProgram)
		}
	})

	t.Run("site-4-unreadable-root-fallback-on-same-session", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		missingPath := tspath.ResolvePath(dir, "missing.ts")
		writeProgramTestFiles(t, dir, map[string]string{
			"a.json":     `{"files":["missing.ts"],"compilerOptions":{"noLib":true}}`,
			"b.json":     `{"files":["present.ts"],"compilerOptions":{"noLib":true}}`,
			"missing.ts": "export const gone = 1;\n",
			"present.ts": "export const here = 2;\n",
		})
		fsys := bundled.WrapFS(osvfs.FS())
		missingTarget := testLintTarget(fsys, dir, missingPath)
		presentTarget := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "present.ts"))
		if err := os.Remove(missingPath); err != nil {
			t.Fatalf("remove missing.ts: %v", err)
		}
		decl := &rslintconfig.ProjectDeclaration{
			Patterns:      rslintconfig.ProjectPaths{"a.json", "b.json"},
			BaseDirectory: dir,
		}
		plan := target.Plan{Files: []target.File{missingTarget, presentTarget}}
		request := ProjectBuildRequest{
			Targets: plan,
			Policies: map[target.File]rslintconfig.ProjectPolicy{
				missingTarget: {ExplicitProject: decl},
				presentTarget: {ExplicitProject: decl},
			},
			Scope: ActiveOwners,
		}

		baselineSession := NewSession(fsys)
		_, baselineErr := baselineSession.BuildProjects(request)

		plannedSession := NewSession(fsys)
		loads, planErr := plannedSession.PlanLoads(request, dir, false)
		if planErr != nil || len(loads) != 0 {
			t.Fatalf("expected Site 4 fallback on unreadable root, got loads=%d err=%v", len(loads), planErr)
		}
		_, fallbackErr := plannedSession.BuildProjects(request)
		if (baselineErr == nil) != (fallbackErr == nil) ||
			(baselineErr != nil && fallbackErr.Error() != baselineErr.Error()) {
			t.Fatalf("Site 4 fallback error mismatch: got %v, want %v", fallbackErr, baselineErr)
		}
	})

	t.Run("fallback-respects-current-build-request-one-shot-pool-lifetime", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"a.json":     `{"files":["legacy.js","ts_only.ts"],"compilerOptions":{"allowJs":false,"noLib":true}}`,
			"b.json":     `{"files":["legacy.js"],"compilerOptions":{"allowJs":true,"checkJs":false,"noEmit":true,"noLib":true}}`,
			"legacy.js":  "export const legacy = 1;\n",
			"ts_only.ts": "export const typed = 2;\n",
		})
		fsys := bundled.WrapFS(osvfs.FS())
		jsTarget := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "legacy.js"))
		tsTarget := testLintTarget(fsys, dir, tspath.ResolvePath(dir, "ts_only.ts"))

		// Exercise both Site 1 (single-project plan) and Site 3 (cached execution + owners).
		singleDecl := &rslintconfig.ProjectDeclaration{
			Patterns:      rslintconfig.ProjectPaths{"a.json"},
			BaseDirectory: dir,
		}
		multiDecl := &rslintconfig.ProjectDeclaration{
			Patterns:      rslintconfig.ProjectPaths{"a.json", "b.json"},
			BaseDirectory: dir,
		}
		fixtures := []struct {
			name    string
			req     ProjectBuildRequest
			wantLen int
		}{
			{
				name: "single-project-fallback",
				req: ProjectBuildRequest{
					Targets:  target.Plan{Files: []target.File{tsTarget}},
					Policies: map[target.File]rslintconfig.ProjectPolicy{tsTarget: {ExplicitProject: singleDecl}},
					Scope:    ActiveOwners,
				},
				wantLen: 1,
			},
			{
				name: "cached-execution-fallback",
				req: ProjectBuildRequest{
					Targets: target.Plan{Files: []target.File{jsTarget, tsTarget}},
					Policies: map[target.File]rslintconfig.ProjectPolicy{
						jsTarget: {ExplicitProject: multiDecl},
						tsTarget: {ExplicitProject: multiDecl},
					},
					Scope: ActiveOwners,
				},
				wantLen: 2,
			},
		}
		for _, fx := range fixtures {
			for _, planOneShot := range []bool{false, true} {
				for _, buildOneShot := range []bool{false, true} {
					session := NewSession(fsys)
					planReq := fx.req
					planReq.OneShot = planOneShot
					if loads, err := session.PlanLoads(planReq, dir, false); err != nil || len(loads) != 0 {
						t.Fatalf("%s plan=%v build=%v: expected fallback, got loads=%d err=%v", fx.name, planOneShot, buildOneShot, len(loads), err)
					}
					buildReq := fx.req
					buildReq.OneShot = buildOneShot
					set, err := session.BuildProjects(buildReq)
					if err != nil || set.Len() != fx.wantLen {
						t.Fatalf("%s plan=%v build=%v: BuildProjects len=%d (want %d) err=%v", fx.name, planOneShot, buildOneShot, set.Len(), fx.wantLen, err)
					}
					for idx, prog := range set.Programs() {
						if got := prog.HasReclaimableCheckerPool(); got != buildOneShot {
							t.Fatalf("%s plan=%v build=%v prog[%d]: HasReclaimableCheckerPool() = %v, want %v",
								fx.name, planOneShot, buildOneShot, idx, got, buildOneShot)
						}
					}
				}
			}
		}
	})
}

func TestCrossFileImportNamedOnlyOnImporterReachesExporterBeyondBatchBoundary(t *testing.T) {
	const middleCount = unboundRootBatchSize + 1 // total source-only targets = 195
	dir := tspath.NormalizePath(t.TempDir())
	diskFiles := map[string]string{
		"a.json":        `{"files":["proj_a.ts"],"compilerOptions":{"noLib":true}}`,
		"b.json":        `{"files":["proj_b.ts"],"compilerOptions":{"noLib":true}}`,
		"proj_a.ts":     "export const a = 1;\n",
		"proj_b.ts":     "export const b = 2;\n",
		"a_importer.ts": "import { present, missing } from './z_exporter';\nexport const pair = [present, missing];\n",
		"z_exporter.ts": "export const present = 1;\n",
	}
	filePaths := make([]string, 0, middleCount+2)
	importerPath := tspath.ResolvePath(dir, "a_importer.ts")
	filePaths = append(filePaths, importerPath)
	for i := 1; i <= middleCount; i++ {
		name := fmt.Sprintf("m_%03d.ts", i)
		diskFiles[name] = fmt.Sprintf("export const m%d = %d;\n", i, i)
		filePaths = append(filePaths, tspath.ResolvePath(dir, name))
	}
	exporterPath := tspath.ResolvePath(dir, "z_exporter.ts")
	filePaths = append(filePaths, exporterPath)
	writeProgramTestFiles(t, dir, diskFiles)

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	catalog := testRuleCatalog()
	// Enable import/named ONLY on a_importer.ts; all other 194 source-only files
	// (including z_exporter.ts beyond the 192-file boundary) do not enable it.
	baseConfig := rslintconfig.RslintConfig{
		{
			Files:   []string{"**/*.ts"},
			Plugins: []string{"import"},
			Rules: rslintconfig.Rules{
				"no-debugger":  "error",
				"import/named": "off",
			},
		},
		{
			Files:   []string{"a_importer.ts"},
			Plugins: []string{"import"},
			Rules: rslintconfig.Rules{
				"import/named": "error",
			},
		},
	}
	configs := map[string]rslintconfig.RslintConfig{dir: baseConfig}

	plan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          baseConfig,
		ConfigDirectory: dir,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities(filePaths, fsys),
	}))
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	resolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner:       configs,
		DefaultRootDirectory: dir,
		FS:                   fsys,
		PathSpaces:           plan.PathSpaces(),
		Catalog:              catalog,
	})
	policies, err := resolver.ProjectPolicies(plan.Files, false)
	if err != nil {
		t.Fatalf("ProjectPolicies: %v", err)
	}
	if !policies[plan.Files[0]].RequiresCrossFileAST {
		t.Fatal("expected a_importer.ts policy to set RequiresCrossFileAST")
	}
	if policies[plan.Files[len(plan.Files)-1]].RequiresCrossFileAST {
		t.Fatal("expected z_exporter.ts policy to have RequiresCrossFileAST == false")
	}

	assertMissingExportReported := func(t *testing.T, activeResolver *configLint.Resolver, session *Session, binding LoadResult) {
		t.Helper()
		mapped := activeResolver.WithSourceMappings(binding.LintTargetBySourcePath, session.FS(), true)
		lintPlan, planErr := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
			Programs:         binding.Programs,
			TargetsByProgram: binding.TargetsByProgram,
			GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return mapped.EnabledRulesForSourcePath(sf.FileName().AsString())
			},
		})
		if planErr != nil {
			t.Fatalf("PrepareLintPlan: %v", planErr)
		}
		var diags []rule.RuleDiagnostic
		if _, lintErr := linter.RunLinter(linter.RunLinterOptions{
			LintPlan: lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Report: func(d rule.RuleDiagnostic) {
					diags = append(diags, d)
				},
			},
		}); lintErr != nil {
			t.Fatalf("RunLinter: %v", lintErr)
		}
		if len(diags) != 1 || diags[0].RuleName != "import/named" ||
			!strings.Contains(diags[0].Message.Description, "missing") {
			t.Fatalf("expected 1 import/named diagnostic for missing export on %q, got %+v", importerPath, diags)
		}
		if sf, ok := diags[0].SourceFile.(*ast.SourceFile); !ok || sf.FileName().AsString() != importerPath {
			t.Fatalf("diagnostic SourceFile = %T (%v), want %q", diags[0].SourceFile, diags[0].SourceFile, importerPath)
		}
	}

	// 1. Pure source-only (0 tsconfigs, 195 unbound targets): PlanLoads streams
	// into 2 bounded batches (192 + 3) sharing one RootUniverse, and import/named
	// in batch 0 inspects z_exporter.ts in batch 1 before batch 1 even loads.
	pureSession := NewSession(fsys)
	pureReq := ProjectBuildRequest{
		Configs:  configs,
		Targets:  plan,
		Policies: policies,
		Scope:    ActiveOwners,
	}
	loads, err := pureSession.PlanLoads(pureReq, dir, false)
	if err != nil || len(loads) != 2 || loads[0].TargetCount != 98 || loads[1].TargetCount != 97 {
		t.Fatalf("PlanLoads expected 2 balanced streamed unbound batches (98 + 97), got loads=%d (%d, %d) err=%v", len(loads), loads[0].TargetCount, loads[1].TargetCount, err)
	}
	batch0Binding, err := loads[0].Load()
	if err != nil {
		t.Fatalf("loads[0].Load: %v", err)
	}
	assertMissingExportReported(t, resolver, pureSession, batch0Binding)
	if _, err := loads[1].Load(); err != nil {
		t.Fatalf("loads[1].Load: %v", err)
	}

	// 2. Multi-project (2 tsconfigs + 195 unbound targets): PlanLoads emits 4
	// units (2 configured projects + 2 streamed unbound batches) and batch 0
	// still inspects z_exporter.ts across the batch boundary.
	mixedConfig := append(slices.Clone(baseConfig), rslintconfig.ConfigEntry{
		Files: []string{"proj_*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"a.json", "b.json"},
			},
		},
	})
	mixedConfigs := map[string]rslintconfig.RslintConfig{dir: mixedConfig}
	mixedPaths := append([]string{
		tspath.ResolvePath(dir, "proj_a.ts"),
		tspath.ResolvePath(dir, "proj_b.ts"),
	}, filePaths...)
	mixedPlan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          mixedConfig,
		ConfigDirectory: dir,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities(mixedPaths, fsys),
	}))
	if err != nil {
		t.Fatalf("mixed target.Resolve: %v", err)
	}
	mixedResolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner:       mixedConfigs,
		DefaultRootDirectory: dir,
		FS:                   fsys,
		PathSpaces:           mixedPlan.PathSpaces(),
		Catalog:              catalog,
	})
	mixedPolicies, err := mixedResolver.ProjectPolicies(mixedPlan.Files, false)
	if err != nil {
		t.Fatalf("mixed ProjectPolicies: %v", err)
	}
	mixedSession := NewSession(fsys)
	mixedLoads, err := mixedSession.PlanLoads(ProjectBuildRequest{
		Configs:  mixedConfigs,
		Targets:  mixedPlan,
		Policies: mixedPolicies,
		Scope:    ActiveOwners,
	}, dir, false)
	if err != nil || len(mixedLoads) != 4 || mixedLoads[2].TargetCount != 98 || mixedLoads[3].TargetCount != 97 {
		t.Fatalf("mixedLoads=%d (want 4 with balanced streamed unbound batches 98 + 97), err=%v", len(mixedLoads), err)
	}
	unboundBatch0Binding, err := mixedLoads[2].Load()
	if err != nil {
		t.Fatalf("mixedLoads[2].Load: %v", err)
	}
	assertMissingExportReported(t, mixedResolver, mixedSession, unboundBatch0Binding)
	if _, err := mixedLoads[3].Load(); err != nil {
		t.Fatalf("mixedLoads[3].Load: %v", err)
	}
}

func TestProgramLoadsRootFileCountAndSnapshotRelease(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a.json": `{"files":["a.ts"]}`,
		"b.json": `{"files":["b.ts"]}`,
		"c.json": `{"files":["c.ts"]}`,
		"a.ts":   "export const a = 1;",
		"b.ts":   "export const b = 2;",
		"c.ts":   "export const c = 3;",
	})
	fsys := bundled.WrapFS(osvfs.FS())
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a.json", "b.json", "c.json"}},
	}}}
	session := NewSession(fsys)
	loads, err := session.PlanLoads(ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config},
		Scope:   AllDeclared,
	}, dir, false)
	if err != nil || len(loads) != 3 {
		t.Fatalf("loads=%d, error=%v", len(loads), err)
	}
	for index, load := range loads {
		if load.Options == nil || load.Options.Checkers != nil {
			t.Fatalf("load %d mutated authored CompilerOptions.Checkers: %+v", index, load.Options)
		}
		if load.RootFileCount != 1 {
			t.Fatalf("load %d RootFileCount = %d, want 1", index, load.RootFileCount)
		}
		binding, err := load.Load()
		if err != nil || len(binding.Programs) != 1 {
			t.Fatalf("load %d error=%v, programs=%d", index, err, len(binding.Programs))
		}
		if got := binding.Programs[0].Options().Checkers; got != nil {
			t.Fatalf("load %d mutated constructed Program Checkers = %v, want nil (compiler default)", index, got)
		}
	}

	// Completing PlanLoads drops construction caches while preserving the
	// Session's frozen source snapshots for subsequent builds on the same Session;
	// explicit InvalidateSourceSnapshots advances to the next source generation.
	if err := os.WriteFile(tspath.ResolvePath(dir, "a.ts"), []byte("export const a = 42;"), 0o644); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := session.BuildProjects(ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config},
		Scope:   AllDeclared,
	})
	if err != nil || len(rebuilt.Programs()) != 3 {
		t.Fatalf("rebuilt=%d, error=%v", len(rebuilt.Programs()), err)
	}
	if sf := rebuilt.Programs()[0].GetSourceFile(tspath.ResolvePath(dir, "a.ts")); sf == nil || sf.Text() != "export const a = 1;" {
		t.Fatalf("Session reuse read mutated disk instead of frozen snapshot: %v", sf)
	}
	session.InvalidateSourceSnapshots()
	text, ok := session.ReadSnapshotFile(tspath.ResolvePath(dir, "a.ts"))
	if !ok || text != "export const a = 42;" {
		t.Fatalf("InvalidateSourceSnapshots did not advance source snapshot: ok=%t text=%q", ok, text)
	}
}

func TestOneShotOverlappingProjectsRightSizeBoundCheckerCount(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })

	dir := tspath.NormalizePath(t.TempDir())
	fixtureFiles := map[string]string{
		"legacy.js": "export const legacy = 1;\n",
		"only_b.ts": "export const onlyB = 2;\n",
	}
	aFiles := make([]string, 0, 65)
	bFiles := make([]string, 0, 66)
	targetPaths := make([]string, 0, 66)
	for i := range 64 {
		rel := fmt.Sprintf("f_%02d.ts", i)
		fixtureFiles[rel] = fmt.Sprintf("export const x%d = %d;\n", i, i)
		quoted := fmt.Sprintf("%q", rel)
		aFiles = append(aFiles, quoted)
		bFiles = append(bFiles, quoted)
		targetPaths = append(targetPaths, tspath.ResolvePath(dir, rel))
	}
	aFiles = append(aFiles, `"legacy.js"`)
	bFiles = append(bFiles, `"legacy.js"`, `"only_b.ts"`)
	targetPaths = append(targetPaths, tspath.ResolvePath(dir, "legacy.js"), tspath.ResolvePath(dir, "only_b.ts"))

	fixtureFiles["a.json"] = fmt.Sprintf(`{"compilerOptions":{"allowJs":false,"noLib":true},"files":[%s]}`, strings.Join(aFiles, ","))
	fixtureFiles["b.json"] = fmt.Sprintf(`{"compilerOptions":{"allowJs":true,"checkJs":true,"noLib":true},"files":[%s]}`, strings.Join(bFiles, ","))
	writeProgramTestFiles(t, dir, fixtureFiles)

	fsys := bundled.WrapFS(osvfs.FS())
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a.json", "b.json"}},
	}}}
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          config,
		ConfigDirectory: dir,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities(targetPaths, fsys),
	}))
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	session := NewSession(fsys)
	resolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner:       map[string]rslintconfig.RslintConfig{dir: config},
		DefaultRootDirectory: dir,
		FS:                   fsys,
		PathSpaces:           plan.PathSpaces(),
		Catalog:              testRuleCatalog(),
	})
	policies, err := resolver.ProjectPolicies(plan.Files, false)
	if err != nil {
		t.Fatalf("ProjectPolicies: %v", err)
	}
	set, err := session.BuildProjects(ProjectBuildRequest{
		Configs:  map[string]rslintconfig.RslintConfig{dir: config},
		Targets:  plan,
		Policies: policies,
		Scope:    ActiveOwners,
		OneShot:  true,
	})
	if err != nil {
		t.Fatalf("BuildProjects: %v", err)
	}
	if len(set.Programs()) != 2 {
		t.Fatalf("len(set.Programs()) = %d, want 2", len(set.Programs()))
	}
	wantA := checkerpool.PlannedCheckerCount(false, 64, len(set.Programs()[0].SourceFiles()), nil)
	if got := set.Programs()[0].ConfiguredCheckerCount(); got != wantA {
		t.Fatalf("a.json ConfiguredCheckerCount = %d, want %d for 64 bound targets", got, wantA)
	}
	if got := set.Programs()[1].ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("b.json ConfiguredCheckerCount = %d, want 1 for 2 bound fallback targets (not inflated by 64 a.json targets)", got)
	}
	binding, err := session.LoadCLI(set, plan, dir, false)
	if err != nil {
		t.Fatalf("LoadCLI: %v", err)
	}
	if len(binding.Programs) != 2 {
		t.Fatalf("len(binding.Programs) = %d, want 2", len(binding.Programs))
	}
	if got := binding.Programs[1].ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("post-LoadCLI b.json ConfiguredCheckerCount = %d, want 1", got)
	}

	// Unmatched targets (import-only dependencies and outside files) must not
	// inflate preliminary checker sizing or trigger Realpath probes on unselected
	// dependencies during BuildProjects.
	singleRootDir := tspath.NormalizePath(t.TempDir())
	singleRootFiles := map[string]string{
		"tsconfig.json":     `{"compilerOptions":{"noLib":true},"files":["entry.ts"]}`,
		"outside.ts":        "export const outside = 1;\n",
		"unselected_dep.ts": "export const unselected = 2;\n",
	}
	var imports strings.Builder
	imports.WriteString("import { unselected } from './unselected_dep';\nexport const u = unselected;\n")
	selectedPaths := []string{tspath.ResolvePath(singleRootDir, "entry.ts")}
	for i := range 64 {
		depRel := fmt.Sprintf("dep_%02d.ts", i)
		singleRootFiles[depRel] = fmt.Sprintf("export const d%d = %d;\n", i, i)
		fmt.Fprintf(&imports, "import { d%d } from './dep_%02d';\nexport const r%d = d%d;\n", i, i, i, i)
		selectedPaths = append(selectedPaths, tspath.ResolvePath(singleRootDir, depRel))
	}
	selectedPaths = append(selectedPaths, tspath.ResolvePath(singleRootDir, "outside.ts"))
	singleRootFiles["entry.ts"] = imports.String()
	writeProgramTestFiles(t, singleRootDir, singleRootFiles)

	singleConfig := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"tsconfig.json"}},
	}}}
	singlePlan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          singleConfig,
		ConfigDirectory: singleRootDir,
		FS:              fsys,
		Files:           rslintconfig.ResolveFileIdentities(selectedPaths, fsys),
	}))
	if err != nil {
		t.Fatalf("singleRoot target.Resolve: %v", err)
	}
	singleResolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner:       map[string]rslintconfig.RslintConfig{singleRootDir: singleConfig},
		DefaultRootDirectory: singleRootDir,
		FS:                   fsys,
		PathSpaces:           singlePlan.PathSpaces(),
		Catalog:              testRuleCatalog(),
	})
	singlePolicies, err := singleResolver.ProjectPolicies(singlePlan.Files, false)
	if err != nil {
		t.Fatalf("singleRoot ProjectPolicies: %v", err)
	}
	countingFS := &targetPlanRealpathCountingFS{FS: fsys, calls: make(map[string]int)}
	singleSession := NewSession(countingFS)
	singleSet, err := singleSession.BuildProjects(ProjectBuildRequest{
		Configs:  map[string]rslintconfig.RslintConfig{singleRootDir: singleConfig},
		Targets:  singlePlan,
		Policies: singlePolicies,
		Scope:    ActiveOwners,
		OneShot:  true,
	})
	if err != nil {
		t.Fatalf("singleRoot BuildProjects: %v", err)
	}
	if len(singleSet.Programs()) != 1 {
		t.Fatalf("len(singleSet.Programs()) = %d, want 1", len(singleSet.Programs()))
	}
	if got := singleSet.Programs()[0].ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("single-root BuildProjects ConfiguredCheckerCount = %d, want 1 (not inflated to 4 by 64 import-only targets)", got)
	}
	unselectedDepPath := tspath.ResolvePath(singleRootDir, "unselected_dep.ts")
	if got := countingFS.callCount(unselectedDepPath); got != 0 {
		t.Fatalf("BuildProjects probed Realpath on unselected dependency %d times, want 0", got)
	}
}

func TestFrozenFileSystemLazyFoldingAndProportionalShardCapacity(t *testing.T) {
	t.Run("exact-case mixed-case parent hits make zero allocations while preserving case-folded parity", func(t *testing.T) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo", CanonicalPath: "/Users/Developer/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Packages/Alpha/Src", CanonicalPath: "/Users/Developer/repo/Packages/Alpha/Src"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Packages/Aliased/Src", CanonicalPath: "/Real/Aliased/Src"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Collision/Anchor", CanonicalPath: "/Users/Developer/repo/Collision/Anchor"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Collision/anchor", CanonicalPath: "/Real/Collision/anchor"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{
				Path:                "/Users/Developer/repo/Packages/Alpha/Src/App.tsx",
				CanonicalPath:       "/Users/Developer/repo/Packages/Alpha/Src/App.tsx",
				CanonicalParentPath: "/Users/Developer/repo/Packages/Alpha/Src",
			}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)

		const (
			exactDir      = "/Users/Developer/repo/Packages/Alpha/Src"
			exactDirSlash = "/Users/Developer/repo/Packages/Alpha/Src/"
		)
		if allocs := testing.AllocsPerRun(50, func() {
			if got := view.computeDirectory(exactDir); got != exactDir {
				t.Fatalf("computeDirectory(%q) = %q", exactDir, got)
			}
			if got := view.computeDirectory(exactDirSlash); got != exactDir {
				t.Fatalf("computeDirectory(%q) = %q, want %q", exactDirSlash, got, exactDir)
			}
		}); allocs != 0 {
			t.Fatalf("exact-case computeDirectory on case-insensitive frozenFileSystem allocated %.0f times, want 0", allocs)
		}

		cases := map[string]string{
			"/Users/Developer/repo/PACKAGES/ALPHA/SRC":                  "/Users/Developer/repo/Packages/Alpha/Src",
			"/Users/Developer/repo/PACKAGES/ALPHA/SRC/":                 "/Users/Developer/repo/Packages/Alpha/Src",
			"/Users/Developer/repo/PACKAGES/ALPHA/SRC/SubDir/Helper.ts": "/Users/Developer/repo/Packages/Alpha/Src/SubDir/Helper.ts",
			"/Users/Developer/repo/Packages/Aliased/Src/Util.ts":        "/Real/Aliased/Src/Util.ts",
			"/Users/Developer/repo/PACKAGES/ALIASED/SRC/Nested/Util.ts": "/Real/Aliased/Src/Nested/Util.ts",
			"/Users/Developer/repo/PACKAGES/ALIASED/SRC/":               "/Real/Aliased/Src",
			"/Users/Developer/repo/Collision/Anchor/file.ts":            "/Users/Developer/repo/Collision/Anchor/file.ts",
			"/Users/Developer/repo/Collision/anchor/file.ts":            "/Real/Collision/anchor/file.ts",
			"/Users/Developer/repo/Collision/aNcHoR/file.ts":            "/Users/Developer/repo/Collision/aNcHoR/file.ts",
			"/Users/Developer/repo/Collision/aNcHoR/file.ts/":           "/Users/Developer/repo/Collision/aNcHoR/file.ts",
			"/Outside/Unmatched/Deep/Path.ts/":                          "/Outside/Unmatched/Deep/Path.ts/",
		}
		for query, want := range cases {
			if got := view.ioPath(query); got != want {
				t.Errorf("ioPath(%q) = %q, want %q", query, got, want)
			}
		}
	})

	t.Run("snapshot-proportional shard capacity caches >16k files and >16k directories while remaining bounded", func(t *testing.T) {
		const (
			fileCount = 20000
			dirCount  = 20000
		)
		dirs := make([]rslintconfig.DirectoryIdentity, 0, dirCount+1)
		dirs = append(dirs, rslintconfig.DirectoryIdentity{
			LexicalPath:   "/Users/Developer/repo",
			CanonicalPath: "/Users/Developer/repo",
		})
		for d := range dirCount {
			dir := fmt.Sprintf("/Users/Developer/repo/Packages/Group_%05d/Src", d)
			dirs = append(dirs, rslintconfig.DirectoryIdentity{LexicalPath: dir, CanonicalPath: dir})
		}
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, dirs...)
		files := make([]target.File, fileCount)
		queries := make([]string, fileCount)
		nestedDirs := make([]string, dirCount)
		for i := range fileCount {
			parent := dirs[1+i].LexicalPath
			filePath := fmt.Sprintf("%s/File_%05d.tsx", parent, i)
			files[i] = target.File{
				PathIdentity: rslintconfig.PathIdentity{
					Path:                filePath,
					CanonicalPath:       filePath,
					CanonicalParentPath: parent,
				},
			}
			nestedDirs[i] = parent + "/Nested"
			queries[i] = nestedDirs[i] + "/Dep.ts"
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			t.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)

		for _, file := range files {
			if got, known := view.resolvePath(file.Path); !known || got != file.CanonicalPath {
				t.Fatalf("frozen target %q resolved to (%q, %v)", file.Path, got, known)
			}
		}
		if paths, _, _, _ := frozenCachedStats(view); paths != 0 {
			t.Fatalf("duplicated %d frozen targets in the projection cache", paths)
		}

		// Cold queries populate both shard.paths (20,000 > 16,384) and shard.dirs
		// (20,000 nested directories > 16,384).
		for _, q := range queries {
			if got := view.ioPath(q); got != q {
				t.Fatalf("cold ioPath(%q) = %q", q, got)
			}
		}

		// Behavioral reuse check: every one of the 20,000 paths and 20,000 nested
		// directories must hit its shard cache without recomputing case-folded keys.
		if allocs := testing.AllocsPerRun(5, func() {
			for _, q := range queries {
				if got := view.ioPath(q); got != q {
					t.Fatalf("warm ioPath(%q) = %q", q, got)
				}
			}
		}); allocs != 0 {
			t.Fatalf("warm ioPath across %d paths allocated %.0f times, want 0 (premature path-shard saturation)", fileCount, allocs)
		}
		if allocs := testing.AllocsPerRun(5, func() {
			for _, dir := range nestedDirs {
				if got := view.resolveDirectory(dir); got != dir {
					t.Fatalf("warm resolveDirectory(%q) = %q", dir, got)
				}
			}
		}); allocs != 0 {
			t.Fatalf("warm resolveDirectory across %d directories allocated %.0f times, want 0 (premature dir-shard saturation)", dirCount, allocs)
		}

		// Boundedness check: flooding a small snapshot with >32k unrecorded
		// paths and directories must cap each shard at the floor limit.
		smallSpaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo", CanonicalPath: "/Users/Developer/repo"},
		)
		smallFrozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, smallSpaces, files[:1])
		if err != nil {
			t.Fatal(err)
		}
		smallView := smallFrozen.(*frozenFileSystem)
		const floodCount = frozenPathShardCount * frozenShardPathLimit * 2
		for i := range floodCount {
			probe := fmt.Sprintf("/Users/Developer/repo/Flood_%05d/Item.ts", i)
			_ = smallView.ioPath(probe)
		}
		var smallCachedPaths, smallCachedDirs int
		for i := range smallView.shards {
			pLen := len(smallView.shards[i].paths)
			dLen := len(smallView.shards[i].dirs)
			if pLen > smallView.pathLimit || dLen > smallView.dirLimit {
				t.Fatalf("shard %d exceeded cap: paths=%d/%d dirs=%d/%d", i, pLen, smallView.pathLimit, dLen, smallView.dirLimit)
			}
			smallCachedPaths += pLen
			smallCachedDirs += dLen
		}
		maxFloorTotal := frozenPathShardCount * frozenShardPathLimit
		if smallCachedPaths > maxFloorTotal || smallCachedDirs > frozenPathShardCount*frozenShardDirLimit {
			t.Fatalf("small snapshot cache grew past floor bound: paths=%d dirs=%d (max %d)", smallCachedPaths, smallCachedDirs, maxFloorTotal)
		}
	})
}

func BenchmarkFrozenFileSystemResolve(b *testing.B) {
	b.Run("exact-case-parent-computeDirectory", func(b *testing.B) {
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo", CanonicalPath: "/Users/Developer/repo"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Packages/PkgA/Src", CanonicalPath: "/Users/Developer/repo/Packages/PkgA/Src"},
			rslintconfig.DirectoryIdentity{LexicalPath: "/Users/Developer/repo/Packages/PkgB/Src", CanonicalPath: "/Users/Developer/repo/Packages/PkgB/Src"},
		)
		files := []target.File{
			{PathIdentity: rslintconfig.PathIdentity{
				Path:                "/Users/Developer/repo/Packages/PkgA/Src/Index.ts",
				CanonicalPath:       "/Users/Developer/repo/Packages/PkgA/Src/Index.ts",
				CanonicalParentPath: "/Users/Developer/repo/Packages/PkgA/Src",
			}},
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			b.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)
		const exactParent = "/Users/Developer/repo/Packages/PkgA/Src"

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if got := view.computeDirectory(exactParent); got != exactParent {
				b.Fatalf("computeDirectory(%q) = %q", exactParent, got)
			}
		}
	})

	b.Run("large-snapshot-20k-paths-ioPath", func(b *testing.B) {
		const count = 20000
		dirs := make([]rslintconfig.DirectoryIdentity, 0, 201)
		dirs = append(dirs, rslintconfig.DirectoryIdentity{
			LexicalPath:   "/Users/Developer/repo",
			CanonicalPath: "/Users/Developer/repo",
		})
		for d := range 200 {
			dir := fmt.Sprintf("/Users/Developer/repo/packages/Pkg_%03d/Src", d)
			dirs = append(dirs, rslintconfig.DirectoryIdentity{LexicalPath: dir, CanonicalPath: dir})
		}
		spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil, dirs...)
		files := make([]target.File, count)
		queries := make([]string, count)
		for i := range count {
			parent := dirs[1+(i%200)].LexicalPath
			filePath := fmt.Sprintf("%s/Component_%05d.tsx", parent, i)
			files[i] = target.File{
				PathIdentity: rslintconfig.PathIdentity{
					Path:                filePath,
					CanonicalPath:       filePath,
					CanonicalParentPath: parent,
				},
			}
			queries[i] = fmt.Sprintf("%s/Helper_%05d.ts", parent, i)
		}
		frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: osvfs.FS(), caseSensitive: false}, spaces, files)
		if err != nil {
			b.Fatal(err)
		}
		view := frozen.(*frozenFileSystem)
		for _, q := range queries {
			_ = view.ioPath(q)
		}

		b.ReportAllocs()
		b.ResetTimer()
		var idx int
		for b.Loop() {
			q := queries[idx%count]
			idx++
			if got := view.ioPath(q); got != q {
				b.Fatalf("ioPath(%q) = %q", q, got)
			}
		}
	})
}

func TestAllDeclaredOneShotReclaimableCheckerPoolSizingAndDiagnosticParity(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })

	wantLarge := checkerpool.PlannedCheckerCount(false, 64, 64, nil)
	wantProgCheckers := func(prog *lintprogram.Program, demand int) int {
		return checkerpool.PlannedCheckerCount(false, demand, len(prog.SourceFiles()), nil)
	}

	dir := tspath.NormalizePath(t.TempDir())
	files := map[string]string{
		// Tiny project (4 roots): should use 1 checker instead of 4.
		"tiny/tsconfig.json": `{"compilerOptions":{"strict":true,"declaration":true,"lib":["es2022"],"skipLibCheck":true},"files":["t0.ts","t1.ts","t2.ts","t3.ts"]}`,
		"tiny/t0.ts":         "export const t0: number = 'bad';\n",
		"tiny/t1.ts":         "import { t0 } from './t0';\nexport const t1 = t0;\n",
		"tiny/t2.ts":         "export const leak = (() => { class Secret { private x = 1; } return new Secret(); })();\n",
		"tiny/t3.ts":         "export const t3 = 3;\n",
	}
	largeRoots := make([]string, 0, 64)
	largePaths := make([]string, 0, 64)
	for i := range 64 {
		rel := fmt.Sprintf("f_%02d.ts", i)
		largeRoots = append(largeRoots, fmt.Sprintf("%q", rel))
		largePaths = append(largePaths, tspath.ResolvePath(dir, "large/"+rel))
		if i == 63 {
			files["large/"+rel] = "export const bad: number = 'err';\n"
		} else {
			files["large/"+rel] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
	}
	files["large/tsconfig.json"] = fmt.Sprintf(
		`{"compilerOptions":{"strict":true,"declaration":true,"lib":["es2022"],"skipLibCheck":true},"files":[%s]}`,
		strings.Join(largeRoots, ","),
	)
	// Thin-root project: 1 direct root importing 64 local files. Give each
	// transitive dependency enough declarations so the 64 dependencies carry
	// the bulk of the workload rather than being overshadowed by entry.ts.
	var thinImports strings.Builder
	thinPaths := []string{tspath.ResolvePath(dir, "thin/entry.ts")}
	for i := range 64 {
		rel := fmt.Sprintf("dep_%02d.ts", i)
		var depBody strings.Builder
		fmt.Fprintf(&depBody, "export const d%d: number = %d;\n", i, i)
		for k := range 12 {
			fmt.Fprintf(&depBody, "export const d%d_extra_%d: number = %d;\n", i, k, k)
		}
		files["thin/"+rel] = depBody.String()
		fmt.Fprintf(&thinImports, "import { d%d } from './dep_%02d';\nexport const out%d = d%d;\n", i, i, i, i)
		thinPaths = append(thinPaths, tspath.ResolvePath(dir, "thin/"+rel))
	}
	files["thin/entry.ts"] = thinImports.String()
	files["thin/tsconfig.json"] = `{"compilerOptions":{"strict":true,"lib":["es2022"],"skipLibCheck":true},"files":["entry.ts"]}`
	// Project-reference fixture: 1-file app referencing a 64-root composite
	// library without importing from it. Scheduling estimates the reference's
	// roots, but the app's checker pool must still right-size to 1 checker.
	refLibRoots := make([]string, 0, 64)
	for i := range 64 {
		rel := fmt.Sprintf("lib_%02d.ts", i)
		refLibRoots = append(refLibRoots, fmt.Sprintf("%q", rel))
		files["ref-lib/"+rel] = fmt.Sprintf("export const libVal%d: number = %d;\n", i, i)
	}
	files["ref-lib/tsconfig.json"] = fmt.Sprintf(
		`{"compilerOptions":{"composite":true,"strict":true,"lib":["es2022"],"skipLibCheck":true},"files":[%s]}`,
		strings.Join(refLibRoots, ","),
	)
	files["ref-app/tsconfig.json"] = `{"compilerOptions":{"strict":true,"lib":["es2022"],"skipLibCheck":true},"files":["index.ts"],"references":[{"path":"../ref-lib"}]}`
	files["ref-app/index.ts"] = "export const appVal: number = 1;\n"
	writeProgramTestFiles(t, dir, files)

	fsys := bundled.WrapFS(osvfs.FS())

	type diagSummary struct {
		prog int
		file string
		code int32
		pos  int
	}
	collectDiagSummaries := func(progs []*lintprogram.Program) []diagSummary {
		var out []diagSummary
		for idx, prog := range progs {
			for _, d := range prog.NoEmitDiagnostics(t.Context()) {
				file := ""
				if d.File() != nil {
					file = d.File().FileName().AsString()
				}
				out = append(out, diagSummary{prog: idx, file: file, code: d.Code(), pos: d.Pos()})
			}
		}
		return out
	}

	t.Run("PlanLoads multi-project AllDeclared OneShot sizes by max(targets, roots) and matches diagnostics", func(t *testing.T) {
		config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"tiny/tsconfig.json", "large/tsconfig.json"}},
		}}}
		// Select only 1 file in tiny and 1 file in large: large must still get 4 checkers for --type-check!
		selected := []string{tspath.ResolvePath(dir, "tiny/t0.ts"), largePaths[0]}
		plan, err := target.Resolve(withGitPolicyForTest(target.Request{
			Config:          config,
			ConfigDirectory: dir,
			FS:              fsys,
			Files:           rslintconfig.ResolveFileIdentities(selected, fsys),
		}))
		if err != nil {
			t.Fatalf("target.Resolve: %v", err)
		}
		resolver := configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner:       map[string]rslintconfig.RslintConfig{dir: config},
			DefaultRootDirectory: dir,
			FS:                   fsys,
			PathSpaces:           plan.PathSpaces(),
			Catalog:              testRuleCatalog(),
		})
		policies, err := resolver.ProjectPolicies(plan.Files, false)
		if err != nil {
			t.Fatalf("ProjectPolicies: %v", err)
		}

		// Baseline (OneShot=false).
		baseSession := NewSession(fsys)
		baseSet, err := baseSession.BuildProjects(ProjectBuildRequest{
			Configs:  map[string]rslintconfig.RslintConfig{dir: config},
			Targets:  plan,
			Policies: policies,
			Scope:    AllDeclared,
			OneShot:  false,
		})
		if err != nil {
			t.Fatalf("baseline BuildProjects: %v", err)
		}
		for i, prog := range baseSet.Programs() {
			if prog.HasReclaimableCheckerPool() {
				t.Fatalf("baseline prog[%d] unexpectedly has reclaimable pool when OneShot=false", i)
			}
		}
		wantDiags := collectDiagSummaries(baseSet.Programs())
		tinyErrPath := tspath.ResolvePath(dir, "tiny/t0.ts")
		largeErrPath := largePaths[63]
		assertExpectedTypeErrors := func(label string, diags []diagSummary) {
			t.Helper()
			if len(diags) != 2 {
				t.Fatalf("%s: got %d diagnostics (%+v), want exactly 2 TS2322 diagnostics", label, len(diags), diags)
			}
			if diags[0].prog != 0 || diags[0].file != tinyErrPath || diags[0].code != 2322 {
				t.Fatalf("%s: diags[0] = %+v, want prog=0 file=%q code=2322", label, diags[0], tinyErrPath)
			}
			if diags[1].prog != 1 || diags[1].file != largeErrPath || diags[1].code != 2322 {
				t.Fatalf("%s: diags[1] = %+v, want prog=1 file=%q code=2322", label, diags[1], largeErrPath)
			}
		}
		assertExpectedTypeErrors("baseline", wantDiags)

		// Streamed PlanLoads with OneShot=true (both --type-check and --type-check-only).
		for _, skipLint := range []bool{false, true} {
			s := NewSession(fsys)
			loads, err := s.PlanLoads(ProjectBuildRequest{
				Configs:         map[string]rslintconfig.RslintConfig{dir: config},
				Targets:         plan,
				Policies:        policies,
				Scope:           AllDeclared,
				SkipLintBinding: skipLint,
				OneShot:         true,
			}, dir, false)
			if err != nil || len(loads) != 2 {
				t.Fatalf("skipLint=%v: PlanLoads = %d, err=%v", skipLint, len(loads), err)
			}
			if loads[0].CheckerCount != 1 {
				t.Fatalf("skipLint=%v: tiny PlannedCheckerCount = %d, want 1", skipLint, loads[0].CheckerCount)
			}
			if loads[1].CheckerCount != wantLarge {
				t.Fatalf("skipLint=%v: large PlannedCheckerCount = %d, want %d", skipLint, loads[1].CheckerCount, wantLarge)
			}
			loadedProgs := make([]*lintprogram.Program, 0, 2)
			for idx, load := range loads {
				res, loadErr := load.Load()
				if loadErr != nil || len(res.Programs) != 1 {
					t.Fatalf("skipLint=%v load[%d]: len=%d err=%v", skipLint, idx, len(res.Programs), loadErr)
				}
				prog := res.Programs[0]
				if !prog.HasReclaimableCheckerPool() {
					t.Fatalf("skipLint=%v load[%d]: expected HasReclaimableCheckerPool() == true", skipLint, idx)
				}
				wantCheckers := 1
				if idx == 1 {
					wantCheckers = wantProgCheckers(prog, 64)
				}
				if got := prog.ConfiguredCheckerCount(); got != wantCheckers {
					t.Fatalf("skipLint=%v load[%d]: ConfiguredCheckerCount = %d, want %d", skipLint, idx, got, wantCheckers)
				}
				loadedProgs = append(loadedProgs, prog)
			}
			gotDiags := collectDiagSummaries(loadedProgs)
			assertExpectedTypeErrors(fmt.Sprintf("skipLint=%v", skipLint), gotDiags)
			if !slices.Equal(gotDiags, wantDiags) {
				t.Fatalf("skipLint=%v: diagnostics mismatch:\ngot:  %+v\nwant: %+v", skipLint, gotDiags, wantDiags)
			}
			// Verify ShrinkCheckersAfterNative works on the 4-checker large project.
			loadedProgs[1].ShrinkCheckersAfterNative(loadedProgs[1].GetSourceFile(largePaths[0]))
			if got := loadedProgs[1].ConfiguredCheckerCount(); got != 1 {
				t.Fatalf("skipLint=%v: post-shrink ConfiguredCheckerCount = %d, want 1", skipLint, got)
			}
		}
	})

	t.Run("referenced composite library does not inflate 1-file app checker count in BuildProjects or PlanLoads", func(t *testing.T) {
		refCfg := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{
				"ref-app/tsconfig.json",
				"ref-lib/tsconfig.json",
			}},
		}}}
		req := ProjectBuildRequest{
			Configs:         map[string]rslintconfig.RslintConfig{dir: refCfg},
			Scope:           AllDeclared,
			SkipLintBinding: true,
			OneShot:         true,
		}

		// BuildProjects: 1 checker for app, 4 checkers for 64-root composite library.
		buildSession := NewSession(fsys)
		buildSet, err := buildSession.BuildProjects(req)
		if err != nil || buildSet.Len() != 2 {
			t.Fatalf("BuildProjects: len=%d err=%v", buildSet.Len(), err)
		}
		if diags := buildSet.Programs()[0].NoEmitDiagnostics(t.Context()); len(diags) != 0 {
			t.Fatalf("BuildProjects app unexpected diagnostics: %v", diags)
		}
		if diags := buildSet.Programs()[1].NoEmitDiagnostics(t.Context()); len(diags) != 0 {
			t.Fatalf("BuildProjects lib unexpected diagnostics: %v", diags)
		}
		if got := buildSet.Programs()[0].ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("BuildProjects app ConfiguredCheckerCount = %d, want 1", got)
		}
		if wantLib := wantProgCheckers(buildSet.Programs()[1], 64); buildSet.Programs()[1].ConfiguredCheckerCount() != wantLib {
			t.Fatalf("BuildProjects lib ConfiguredCheckerCount = %d, want %d", buildSet.Programs()[1].ConfiguredCheckerCount(), wantLib)
		}

		// PlanLoads: RootFileCount keeps the 65-file scheduling estimate, while
		// CheckerCount and the actual pool stay at 1 checker for app and right-sized checkers for lib.
		planSession := NewSession(fsys)
		loads, err := planSession.PlanLoads(req, dir, false)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads: len=%d err=%v", len(loads), err)
		}
		if loads[0].RootFileCount != 65 {
			t.Fatalf("PlanLoads app RootFileCount = %d, want 65 (scheduling estimate)", loads[0].RootFileCount)
		}
		if loads[0].CheckerCount != 1 {
			t.Fatalf("PlanLoads app PlannedCheckerCount = %d, want 1", loads[0].CheckerCount)
		}
		if loads[1].CheckerCount != wantLarge {
			t.Fatalf("PlanLoads lib PlannedCheckerCount = %d, want %d", loads[1].CheckerCount, wantLarge)
		}
		for i, load := range loads {
			res, loadErr := load.Load()
			if loadErr != nil || len(res.Programs) != 1 {
				t.Fatalf("PlanLoads load[%d]: len=%d err=%v", i, len(res.Programs), loadErr)
			}
			prog := res.Programs[0]
			if diags := prog.NoEmitDiagnostics(t.Context()); len(diags) != 0 {
				t.Fatalf("PlanLoads load[%d] unexpected diagnostics: %v", i, diags)
			}
			wantCheckers := 1
			if i == 1 {
				wantCheckers = wantProgCheckers(prog, 64)
			}
			if got := prog.ConfiguredCheckerCount(); got != wantCheckers {
				t.Fatalf("PlanLoads load[%d] ConfiguredCheckerCount = %d, want %d", i, got, wantCheckers)
			}
		}
	})

	t.Run("BuildProjects single-project AllDeclared OneShot preserves root demand across LoadCLI", func(t *testing.T) {
		// Single tiny project -> 1 checker (not 4), matching diagnostics.
		tinyCfg := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"tiny/tsconfig.json"}},
		}}}
		tinySession := NewSession(fsys)
		tinySet, err := tinySession.BuildProjects(ProjectBuildRequest{
			Configs:         map[string]rslintconfig.RslintConfig{dir: tinyCfg},
			Scope:           AllDeclared,
			SkipLintBinding: true,
			OneShot:         true,
		})
		if err != nil || tinySet.Len() != 1 {
			t.Fatalf("tiny BuildProjects: len=%d err=%v", tinySet.Len(), err)
		}
		if !tinySet.Programs()[0].HasReclaimableCheckerPool() || tinySet.Programs()[0].ConfiguredCheckerCount() != 1 {
			t.Fatalf("tiny BuildProjects: reclaimable=%v checkers=%d, want true/1",
				tinySet.Programs()[0].HasReclaimableCheckerPool(), tinySet.Programs()[0].ConfiguredCheckerCount())
		}

		// Single large project with 1 lint target -> stays 4 checkers after LoadCLI (not downgraded to 1).
		largeCfg := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"large/tsconfig.json"}},
		}}}
		largePlan, err := target.Resolve(withGitPolicyForTest(target.Request{
			Config:          largeCfg,
			ConfigDirectory: dir,
			FS:              fsys,
			Files:           rslintconfig.ResolveFileIdentities([]string{largePaths[0]}, fsys),
		}))
		if err != nil {
			t.Fatalf("large target.Resolve: %v", err)
		}
		largeResolver := configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner:       map[string]rslintconfig.RslintConfig{dir: largeCfg},
			DefaultRootDirectory: dir,
			FS:                   fsys,
			PathSpaces:           largePlan.PathSpaces(),
			Catalog:              testRuleCatalog(),
		})
		largePolicies, err := largeResolver.ProjectPolicies(largePlan.Files, false)
		if err != nil {
			t.Fatalf("large ProjectPolicies: %v", err)
		}
		largeSession := NewSession(fsys)
		largeSet, err := largeSession.BuildProjects(ProjectBuildRequest{
			Configs:  map[string]rslintconfig.RslintConfig{dir: largeCfg},
			Targets:  largePlan,
			Policies: largePolicies,
			Scope:    AllDeclared,
			OneShot:  true,
		})
		if err != nil || largeSet.Len() != 1 {
			t.Fatalf("large BuildProjects: len=%d err=%v", largeSet.Len(), err)
		}
		largeBinding, err := largeSession.LoadCLI(largeSet, largePlan, dir, false)
		if err != nil || len(largeBinding.Programs) != 1 {
			t.Fatalf("large LoadCLI: len=%d err=%v", len(largeBinding.Programs), err)
		}
		if wantLoaded := wantProgCheckers(largeBinding.Programs[0], 64); largeBinding.Programs[0].ConfiguredCheckerCount() != wantLoaded {
			t.Fatalf("large post-LoadCLI ConfiguredCheckerCount = %d, want %d", largeBinding.Programs[0].ConfiguredCheckerCount(), wantLoaded)
		}

		// Thin-root project (1 direct root transitively importing 64 local .ts files):
		// full-program checking counts all 65 checked implementation files so checker
		// pool scales to 4 checkers (not undersized to 1 by len(cmd.FileNames()) == 1),
		// and preserves 4 checkers after LoadCLI binds the single lint target.
		thinCfg := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"thin/tsconfig.json"}},
		}}}
		thinPlan, err := target.Resolve(withGitPolicyForTest(target.Request{
			Config:          thinCfg,
			ConfigDirectory: dir,
			FS:              fsys,
			Files:           rslintconfig.ResolveFileIdentities(thinPaths[:1], fsys),
		}))
		if err != nil {
			t.Fatalf("thin target.Resolve: %v", err)
		}
		thinResolver := configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner:       map[string]rslintconfig.RslintConfig{dir: thinCfg},
			DefaultRootDirectory: dir,
			FS:                   fsys,
			PathSpaces:           thinPlan.PathSpaces(),
			Catalog:              testRuleCatalog(),
		})
		thinPolicies, err := thinResolver.ProjectPolicies(thinPlan.Files, false)
		if err != nil {
			t.Fatalf("thin ProjectPolicies: %v", err)
		}
		thinSession := NewSession(fsys)
		thinSet, err := thinSession.BuildProjects(ProjectBuildRequest{
			Configs:  map[string]rslintconfig.RslintConfig{dir: thinCfg},
			Targets:  thinPlan,
			Policies: thinPolicies,
			Scope:    AllDeclared,
			OneShot:  true,
		})
		if err != nil || thinSet.Len() != 1 {
			t.Fatalf("thin BuildProjects: len=%d err=%v", thinSet.Len(), err)
		}
		wantThin := wantProgCheckers(thinSet.Programs()[0], 65)
		if got := thinSet.Programs()[0].ConfiguredCheckerCount(); got != wantThin {
			t.Fatalf("thin pre-LoadCLI ConfiguredCheckerCount = %d, want %d for 65 checked implementation files", got, wantThin)
		}
		thinBinding, err := thinSession.LoadCLI(thinSet, thinPlan, dir, false)
		if err != nil || len(thinBinding.Programs) != 1 {
			t.Fatalf("thin LoadCLI: len=%d err=%v", len(thinBinding.Programs), err)
		}
		if got := thinBinding.Programs[0].ConfiguredCheckerCount(); got != wantThin {
			t.Fatalf("thin post-LoadCLI ConfiguredCheckerCount = %d, want %d", got, wantThin)
		}
	})
}

func TestOneShotSnapshotCoherenceAcrossTransitiveProjectAndUnboundLoads(t *testing.T) {
	const (
		xOriginal = "export const x: number = 1;\n"
		xMutated  = "export const x: string = \"broken\";\n"
		bSource   = "import { x } from \"../a/x\";\nexport const y: number = x;\n"
	)

	t.Run("project_a_declares_x_then_project_b_transitively_imports_x", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{
			"a/tsconfig.json": `{"compilerOptions":{"strict":true,"noLib":true},"files":["x.ts"]}`,
			"a/x.ts":          xOriginal,
			"b/tsconfig.json": `{"compilerOptions":{"strict":true,"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":          bSource,
		})

		fsys := bundled.WrapFS(osvfs.FS())
		aXPath := tspath.ResolvePath(dir, "a/x.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetA := testLintTarget(fsys, dir, aXPath)
		targetB := testLintTarget(fsys, dir, bPath)

		loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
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
			t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
		}

		resA, err := loads[0].Load()
		if err != nil || len(resA.Programs) != 1 {
			t.Fatalf("load A: %v", err)
		}
		if sf := resA.Programs[0].GetSourceFile(aXPath); sf == nil || sf.Text() != xOriginal {
			t.Fatalf("load A a/x.ts = %v, want %q", sf, xOriginal)
		}

		// Mutate a/x.ts on disk after project A finishes loading; project B
		// transitively imports ../a/x without declaring it or referencing A and
		// must still observe the generation snapshot.
		if err := os.WriteFile(filepath.FromSlash(aXPath), []byte(xMutated), 0o600); err != nil {
			t.Fatalf("mutate a/x.ts: %v", err)
		}

		resB, err := loads[1].Load()
		if err != nil || len(resB.Programs) != 1 {
			t.Fatalf("load B: %v", err)
		}
		if sf := resB.Programs[0].GetSourceFile(aXPath); sf == nil || sf.Text() != xOriginal {
			t.Fatalf("load B observed drifted a/x.ts snapshot: got %v, want %q", sf, xOriginal)
		}
		if diags := collectProgramTypeDiagnostics(t, resB.Programs); containsTSDiagnostic(diags, "2322") {
			t.Fatalf("load B reported unexpected TS2322 after post-load edit of a/x.ts: %+v", diags)
		}
	})

	for _, unboundCount := range []int{1, unboundRootBatchSize + 2} {
		name := "single_unbound_batch_then_project_b"
		if unboundCount > 1 {
			name = "multi_unbound_batch_then_project_b"
		}
		t.Run(name, func(t *testing.T) {
			dir := tspath.NormalizePath(t.TempDir())
			diskFiles := map[string]string{
				"a/x.ts":          xOriginal,
				"b/tsconfig.json": `{"compilerOptions":{"strict":true,"noLib":true},"files":["b.ts"]}`,
				"b/b.ts":          bSource,
			}
			if unboundCount == 1 {
				// PlanLoads streams when projectCount >= 2 or len(unboundBatches) >= 2.
				// Add a second configured project so a single unbound file exercises
				// the single-batch unbound branch alongside project B.
				diskFiles["c/tsconfig.json"] = `{"compilerOptions":{"strict":true,"noLib":true},"files":["c.ts"]}`
				diskFiles["c/c.ts"] = "export const c = 1;\n"
			}
			for i := 1; i < unboundCount; i++ {
				diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
			}
			writeProgramTestFiles(t, dir, diskFiles)

			fsys := bundled.WrapFS(osvfs.FS())
			aXPath := tspath.ResolvePath(dir, "a/x.ts")
			bPath := tspath.ResolvePath(dir, "b/b.ts")
			declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}

			targetX := testLintTarget(fsys, dir, aXPath)
			targetB := testLintTarget(fsys, dir, bPath)
			targets := []target.File{targetX, targetB}
			policies := map[target.File]rslintconfig.ProjectPolicy{
				targetX: {},
				targetB: {ExplicitProject: declB},
			}
			unboundLoadStart := 1
			if unboundCount == 1 {
				cPath := tspath.ResolvePath(dir, "c/c.ts")
				targetC := testLintTarget(fsys, dir, cPath)
				declC := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"c/tsconfig.json"}}
				targets = append(targets, targetC)
				policies[targetC] = rslintconfig.ProjectPolicy{ExplicitProject: declC}
				unboundLoadStart = 2
			}
			for i := 1; i < unboundCount; i++ {
				p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
				tf := testLintTarget(fsys, dir, p)
				targets = append(targets, tf)
				policies[tf] = rslintconfig.ProjectPolicy{}
			}

			loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
				Scope:          ActiveOwners,
				Targets:        target.Plan{Files: targets},
				Policies:       policies,
				OneShot:        true,
				SingleThreaded: true,
			}, dir, false)
			if err != nil || len(loads) <= unboundLoadStart {
				t.Fatalf("PlanLoads: loads=%d err=%v", len(loads), err)
			}

			// Configured projects precede unbound owner -1 in loads; load the
			// unbound batch(es) containing a/x.ts FIRST so a/x.ts is read
			// through the unbound batch before project B loads.
			loadedAX := false
			for i := unboundLoadStart; i < len(loads); i++ {
				resU, err := loads[i].Load()
				if err != nil {
					t.Fatalf("unbound load %d: %v", i, err)
				}
				for _, prog := range resU.Programs {
					if sf := prog.GetSourceFile(aXPath); sf != nil {
						if sf.Text() != xOriginal {
							t.Fatalf("unbound load a/x.ts = %q, want %q", sf.Text(), xOriginal)
						}
						loadedAX = true
					}
				}
			}
			if !loadedAX {
				t.Fatal("unbound loads did not contain a/x.ts")
			}

			if err := os.WriteFile(filepath.FromSlash(aXPath), []byte(xMutated), 0o600); err != nil {
				t.Fatalf("mutate a/x.ts: %v", err)
			}

			resB, err := loads[0].Load()
			if err != nil || len(resB.Programs) != 1 {
				t.Fatalf("load B: %v", err)
			}
			if sf := resB.Programs[0].GetSourceFile(aXPath); sf == nil || sf.Text() != xOriginal {
				t.Fatalf("load B observed drifted a/x.ts snapshot: got %v, want %q", sf, xOriginal)
			}
			if diags := collectProgramTypeDiagnostics(t, resB.Programs); containsTSDiagnostic(diags, "2322") {
				t.Fatalf("load B reported unexpected TS2322 after post-unbound-load edit of a/x.ts: %+v", diags)
			}
		})
	}
}

func TestOneShotMixedPlanReleasesSourceSnapshotsAfterConfiguredProjectsComplete(t *testing.T) {
	const (
		unboundCount = unboundRootBatchSize + 8 // 200 -> 2 streamed unbound batches
		bodySize     = 64 * 1024
	)
	padding := strings.Repeat("z", bodySize)

	waitTextsReclaimed := func(t *testing.T, refs []weak.Pointer[byte], label string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			live := 0
			for _, ref := range refs {
				if ref.Value() != nil {
					live++
				}
			}
			if live == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s retained %d/%d raw source-text buffers", label, live, len(refs))
			}
			runtime.GC()
			runtime.Gosched()
		}
	}

	t.Run("configured_first_releases_snapshots_before_unbound_batches_load", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := map[string]string{
			"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":          fmt.Sprintf("export const a = %q;\n", padding),
			"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":          fmt.Sprintf("export const b = %q;\n", padding),
		}
		for i := range unboundCount {
			diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %q;\n", i, padding)
		}
		writeProgramTestFiles(t, dir, diskFiles)

		fsys := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetA := testLintTarget(fsys, dir, aPath)
		targetB := testLintTarget(fsys, dir, bPath)
		targets := make([]target.File, 0, 2+unboundCount)
		targets = append(targets, targetA, targetB)
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: declA},
			targetB: {ExplicitProject: declB},
		}
		for i := range unboundCount {
			p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
			tf := testLintTarget(fsys, dir, p)
			targets = append(targets, tf)
			policies[tf] = rslintconfig.ProjectPolicy{}
		}

		session := NewSession(fsys)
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

		// Load both configured projects first, then drop their LoadResults.
		// Once remainingConfigured == 0, g.sources must release their 64 KiB
		// raw source-text buffers BEFORE any unbound batch loads.
		configuredTextRefs := func() []weak.Pointer[byte] {
			refs := make([]weak.Pointer[byte], 0, 2)
			for i := range 2 {
				res, lErr := loads[i].Load()
				if lErr != nil || len(res.Programs) != 1 {
					t.Fatalf("configured load[%d]: %v", i, lErr)
				}
				for _, sf := range res.Programs[0].SourceFiles() {
					if len(sf.Text()) >= bodySize {
						refs = append(refs, weak.Make(unsafe.StringData(sf.Text())))
					}
				}
			}
			return refs
		}()
		if len(configuredTextRefs) != 2 {
			t.Fatalf("captured %d configured text refs, want 2", len(configuredTextRefs))
		}
		waitTextsReclaimed(t, configuredTextRefs, "configured project g.sources snapshots")

		// Subsequent unbound batch 0 must skip WithSourceSnapshots so its ASTs
		// AND 64 KiB raw source buffers reclaim BEFORE unbound batch 1 loads.
		batch0ASTs, batch0Texts := func() ([]weak.Pointer[ast.SourceFile], []weak.Pointer[byte]) {
			res, lErr := loads[2].Load()
			if lErr != nil || len(res.Programs) != 1 {
				t.Fatalf("unbound batch 0: %v", lErr)
			}
			sfs := res.Programs[0].SourceFiles()
			asts := make([]weak.Pointer[ast.SourceFile], 0, len(sfs))
			texts := make([]weak.Pointer[byte], 0, len(sfs))
			for _, sf := range sfs {
				asts = append(asts, weak.Make(sf))
				texts = append(texts, weak.Make(unsafe.StringData(sf.Text())))
			}
			return asts, texts
		}()
		waitTextsReclaimed(t, batch0Texts, "post-configured unbound batch 0 raw texts")
		for i, ref := range batch0ASTs {
			waitWeakSourceReclaimed(t, ref, fmt.Sprintf("unbound batch 0 AST[%d]", i))
		}

		res3, err := loads[3].Load()
		if err != nil || len(res3.Programs) != 1 {
			t.Fatalf("unbound batch 1: %v", err)
		}
		runtime.KeepAlive(session)
		runtime.KeepAlive(loads)
	})

	t.Run("unbound_before_configured_preserves_coherence_then_releases_for_remaining_batches", func(t *testing.T) {
		const (
			xOriginal = "export const x: number = 1;\n"
			xMutated  = "export const x: string = \"broken\";\n"
		)
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := map[string]string{
			"a/x.ts":          xOriginal + fmt.Sprintf("export const padX = %q;\n", padding),
			"b/tsconfig.json": `{"compilerOptions":{"strict":true,"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":          fmt.Sprintf("import { x } from \"../a/x\";\nexport const y: number = x;\nexport const padB = %q;\n", padding),
		}
		for i := 1; i < unboundCount; i++ {
			diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %q;\n", i, padding)
		}
		writeProgramTestFiles(t, dir, diskFiles)

		fsys := bundled.WrapFS(osvfs.FS())
		aXPath := tspath.ResolvePath(dir, "a/x.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetX := testLintTarget(fsys, dir, aXPath)
		targetB := testLintTarget(fsys, dir, bPath)

		targets := make([]target.File, 0, 1+unboundCount)
		targets = append(targets, targetX, targetB)
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetX: {},
			targetB: {ExplicitProject: declB},
		}
		for i := 1; i < unboundCount; i++ {
			p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
			tf := testLintTarget(fsys, dir, p)
			targets = append(targets, tf)
			policies[tf] = rslintconfig.ProjectPolicy{}
		}

		session := NewSession(fsys)
		loads, err := session.PlanLoads(ProjectBuildRequest{
			Scope:          ActiveOwners,
			Targets:        target.Plan{Files: targets},
			Policies:       policies,
			OneShot:        true,
			SingleThreaded: true,
		}, dir, false)
		if err != nil || len(loads) != 3 {
			t.Fatalf("PlanLoads expected 3 loads (1 configured + 2 unbound), got %d err=%v", len(loads), err)
		}

		// Load unbound batch 0 (contains a/x.ts, sorted before unbound/u_*) while
		// configured project B is still pending.
		batch0Texts := func() []weak.Pointer[byte] {
			res, lErr := loads[1].Load()
			if lErr != nil || len(res.Programs) != 1 {
				t.Fatalf("unbound batch 0: %v", lErr)
			}
			if sf := res.Programs[0].GetSourceFile(aXPath); sf == nil || !strings.HasPrefix(sf.Text(), xOriginal) {
				t.Fatalf("batch 0 missing expected a/x.ts")
			}
			refs := make([]weak.Pointer[byte], 0, len(res.Programs[0].SourceFiles()))
			for _, sf := range res.Programs[0].SourceFiles() {
				refs = append(refs, weak.Make(unsafe.StringData(sf.Text())))
			}
			return refs
		}()

		// Mutate a/x.ts on disk before project B loads: project B must still observe xOriginal.
		if err := os.WriteFile(filepath.FromSlash(aXPath), []byte(xMutated), 0o600); err != nil {
			t.Fatalf("mutate a/x.ts: %v", err)
		}

		projectBTexts := func() []weak.Pointer[byte] {
			resB, lErr := loads[0].Load()
			if lErr != nil || len(resB.Programs) != 1 {
				t.Fatalf("project B: %v", lErr)
			}
			if sf := resB.Programs[0].GetSourceFile(aXPath); sf == nil || !strings.HasPrefix(sf.Text(), xOriginal) {
				t.Fatalf("project B observed drifted a/x.ts snapshot")
			}
			if diags := collectProgramTypeDiagnostics(t, resB.Programs); containsTSDiagnostic(diags, "2322") {
				t.Fatalf("project B reported unexpected TS2322: %+v", diags)
			}
			refs := make([]weak.Pointer[byte], 0, len(resB.Programs[0].SourceFiles()))
			for _, sf := range resB.Programs[0].SourceFiles() {
				if len(sf.Text()) >= bodySize {
					refs = append(refs, weak.Make(unsafe.StringData(sf.Text())))
				}
			}
			return refs
		}()

		// Now that the sole configured project finished, BOTH batch 0's AND project B's
		// raw source texts in g.sources must reclaim before batch 1 loads!
		waitTextsReclaimed(t, batch0Texts, "early unbound batch 0 snapshots after configured project finished")
		waitTextsReclaimed(t, projectBTexts, "configured project B snapshots after completion")

		// Remaining unbound batch 1 must not pin its raw texts in g.sources either.
		batch1Texts := func() []weak.Pointer[byte] {
			res, lErr := loads[2].Load()
			if lErr != nil || len(res.Programs) != 1 {
				t.Fatalf("unbound batch 1: %v", lErr)
			}
			refs := make([]weak.Pointer[byte], 0, len(res.Programs[0].SourceFiles()))
			for _, sf := range res.Programs[0].SourceFiles() {
				refs = append(refs, weak.Make(unsafe.StringData(sf.Text())))
			}
			return refs
		}()
		waitTextsReclaimed(t, batch1Texts, "post-configured unbound batch 1 raw texts")

		runtime.KeepAlive(session)
		runtime.KeepAlive(loads)
	})

	t.Run("concurrent_mixed_one_shot_loads_race_free", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		diskFiles := map[string]string{
			"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"a/a.ts":          "export const a = 1;\n",
			"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
			"b/b.ts":          "export const b = 2;\n",
		}
		for i := range unboundCount {
			diskFiles[fmt.Sprintf("unbound/u_%03d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
		}
		writeProgramTestFiles(t, dir, diskFiles)

		fsys := bundled.WrapFS(osvfs.FS())
		aPath := tspath.ResolvePath(dir, "a/a.ts")
		bPath := tspath.ResolvePath(dir, "b/b.ts")
		declA := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json"}}
		declB := &rslintconfig.ProjectDeclaration{BaseDirectory: dir, Patterns: rslintconfig.ProjectPaths{"b/tsconfig.json"}}
		targetA := testLintTarget(fsys, dir, aPath)
		targetB := testLintTarget(fsys, dir, bPath)

		targets := make([]target.File, 0, 2+unboundCount)
		targets = append(targets, targetA, targetB)
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetA: {ExplicitProject: declA},
			targetB: {ExplicitProject: declB},
		}
		for i := range unboundCount {
			p := tspath.ResolvePath(dir, fmt.Sprintf("unbound/u_%03d.ts", i))
			tf := testLintTarget(fsys, dir, p)
			targets = append(targets, tf)
			policies[tf] = rslintconfig.ProjectPolicy{}
		}

		loads, err := NewSession(fsys).PlanLoads(ProjectBuildRequest{
			Scope:    ActiveOwners,
			Targets:  target.Plan{Files: targets},
			Policies: policies,
			OneShot:  true,
		}, dir, false)
		if err != nil || len(loads) != 4 {
			t.Fatalf("PlanLoads: len=%d err=%v", len(loads), err)
		}
		var wg sync.WaitGroup
		errCh := make(chan error, len(loads))
		for _, load := range loads {
			wg.Add(1)
			go func(l ProgramLoad) {
				defer wg.Done()
				if _, lErr := l.Load(); lErr != nil {
					errCh <- lErr
				}
			}(load)
		}
		wg.Wait()
		close(errCh)
		for lErr := range errCh {
			t.Fatal(lErr)
		}
	})
}

type panicInjectingLoaderFS struct {
	vfs.FS
	onReadFile func(path string)
}

func (f *panicInjectingLoaderFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if f.onReadFile != nil {
		f.onReadFile(path.AsString())
	}
	return f.FS.ReadFile(path)
}

func TestTargetedProjectBuildQueueWaitIdempotentAndPanicSafe(t *testing.T) {
	prevGOMAXPROCS := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })

	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"a/a.ts":          "export const a = 1;\n",
		"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"b/b.ts":          "export const b = 2;\n",
	})
	fsys := bundled.WrapFS(osvfs.FS())
	session := NewSession(fsys)
	plan := projectPlan{
		specs: []projectSpec{
			{tsconfigPath: tspath.ResolvePath(dir, "a/tsconfig.json"), programCwd: tspath.ResolvePath(dir, "a")},
			{tsconfigPath: tspath.ResolvePath(dir, "b/tsconfig.json"), programCwd: tspath.ResolvePath(dir, "b")},
		},
	}

	t.Run("double wait and enqueue after wait are safe", func(t *testing.T) {
		exec := newTargetedProjectExecution(session, plan, false)
		queue := newTargetedProjectBuildQueue(exec)
		queue.parallel = true
		queue.workersN = 2

		if err := queue.enqueue(0); err != nil {
			t.Fatalf("enqueue(0): %v", err)
		}
		queue.wait()
		// Second wait must not double-close jobs channel.
		queue.wait()
		// Enqueue after wait must be a clean no-op (no send on closed channel).
		if err := queue.enqueue(1); err != nil {
			t.Fatalf("enqueue(1) after wait: %v", err)
		}
		if exec.slots[0].program == nil {
			t.Fatal("expected slot 0 to be built before wait returned")
		}
	})

	t.Run("panic inside enqueue does not deadlock deferred wait", func(t *testing.T) {
		exec := newTargetedProjectExecution(session, plan, false)
		queue := newTargetedProjectBuildQueue(exec)
		queue.parallel = true
		queue.workersN = 2

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			defer queue.wait()
			if err := queue.enqueue(0); err != nil {
				t.Fatalf("enqueue(0): %v", err)
			}
			// Out-of-bounds index panics inside queue.mu critical section;
			// defer queue.mu.Unlock() must release the lock before defer queue.wait().
			_ = queue.enqueue(99)
		}()
		if recovered == nil {
			t.Fatal("expected out-of-bounds enqueue panic")
		}
		if exec.slots[0].program == nil {
			t.Fatal("expected already-enqueued slot 0 to finish in deferred wait")
		}
	})
}

func TestExecuteTargetProjectPlanPanicJoinsBackgroundBuilds(t *testing.T) {
	prevGOMAXPROCS := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })

	dir := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, dir, map[string]string{
		"a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"a/a.ts":          "export const a = 1;\n",
		"b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["../shared_b.ts"]}`,
		"shared_b.ts":     "export const b = 2;\n",
	})
	aTs := tspath.ResolvePath(dir, "a/a.ts")
	bTs := tspath.ResolvePath(dir, "shared_b.ts")
	aCfg := tspath.ResolvePath(dir, "a/tsconfig.json")
	bCfg := tspath.ResolvePath(dir, "b/tsconfig.json")

	var aBuildActive, aBuildFinished atomic.Int32
	aBuildStarted := make(chan struct{})
	var aBuildOnce sync.Once
	var armPanic atomic.Bool
	var waitForABuild atomic.Bool

	fsys := &panicInjectingLoaderFS{
		FS: bundled.WrapFS(osvfs.FS()),
		onReadFile: func(path string) {
			if !armPanic.Load() {
				return
			}
			normalized := tspath.NormalizePath(path)
			if normalized == aTs {
				aBuildActive.Add(1)
				defer func() {
					aBuildFinished.Add(1)
					aBuildActive.Add(-1)
				}()
				aBuildOnce.Do(func() { close(aBuildStarted) })
				if waitForABuild.Load() {
					time.Sleep(25 * time.Millisecond)
				}
			}
			if normalized == bCfg {
				if waitForABuild.Load() {
					<-aBuildStarted
				}
				panic("boom-loader-select-root-owners")
			}
		},
	}

	targetA := testLintTarget(fsys, dir, aTs)
	targetB := testLintTarget(fsys, dir, bTs)
	candidates := []int{0, 1}
	plan := projectPlan{
		specs: []projectSpec{
			{
				tsconfigPath: aCfg,
				programCwd:   tspath.ResolvePath(dir, "a"),
				configOrders: configOrders{exactPathID(dir): 0},
			},
			{
				tsconfigPath: bCfg,
				programCwd:   tspath.ResolvePath(dir, "b"),
				configOrders: configOrders{exactPathID(dir): 1},
			},
		},
		targetProjects: map[target.File][]int{
			targetA: candidates,
			targetB: candidates,
		},
	}

	session := NewSession(fsys)
	armPanic.Store(true)
	waitForABuild.Store(false)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = session.executeTargetProjectPlan(plan, ProjectBuildRequest{
			Targets:        target.Plan{Files: []target.File{targetA, targetB}},
			Scope:          Targeted,
			SingleThreaded: true,
		})
	}()
	if recovered != "boom-loader-select-root-owners" {
		t.Fatalf("serial recovered panic = %v, want boom-loader-select-root-owners", recovered)
	}
	if aBuildActive.Load() != 0 {
		t.Fatalf("serial build still active (%d)", aBuildActive.Load())
	}

	// Parallel build queue: targetA predicts project 0 only (targetB is outside
	// b/), so selectRootOwners enqueues project 0 asynchronously onto
	// directBuilds before scanning project 1 on the caller goroutine. Panicking
	// on project 1 must trigger defer directBuilds.wait() and join project 0's
	// background worker before unwinding.
	aBuildActive.Store(0)
	aBuildFinished.Store(0)
	aBuildStarted = make(chan struct{})
	aBuildOnce = sync.Once{}
	waitForABuild.Store(true)

	session2 := NewSession(fsys)
	recovered = nil
	func() {
		defer func() { recovered = recover() }()
		_, _ = session2.executeTargetProjectPlan(plan, ProjectBuildRequest{
			Targets:        target.Plan{Files: []target.File{targetA, targetB}},
			Scope:          Targeted,
			SingleThreaded: false,
		})
	}()
	if recovered != "boom-loader-select-root-owners" {
		t.Fatalf("parallel recovered panic = %v, want boom-loader-select-root-owners", recovered)
	}
	if aBuildActive.Load() != 0 {
		t.Fatalf("background directBuilds worker still active (%d) after panic unwind", aBuildActive.Load())
	}
	if aBuildFinished.Load() == 0 {
		t.Fatal("expected background directBuilds worker for project 0 to run and join before unwind")
	}
}
