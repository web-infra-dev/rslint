package loader

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	programLoader "github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestReleaseSnapshotsWhenComplete(t *testing.T) {
	t.Run("disk", func(t *testing.T) { testReleaseSnapshots(t, false) })
	t.Run("overlay", func(t *testing.T) { testReleaseSnapshots(t, true) })
}

func testReleaseSnapshots(t *testing.T, overlay bool) {
	rawDir := t.TempDir()
	dir := tspath.NormalizePath(rawDir)
	for name, content := range map[string]string{
		"a.json": `{"files":["a.ts"]}`,
		"b.json": `{"files":["b.ts"]}`,
		"a.ts":   "import './b';\nexport const a = 1;",
		"b.ts":   "export const b = 2;",
	} {
		if err := os.WriteFile(filepath.Join(rawDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fsys := bundled.WrapFS(osvfs.FS())
	session := programLoader.NewSession(fsys)
	if overlay {
		ov := hostfs.NewTypedOverlayVFS(fsys, map[string]string{
			tspath.ResolvePath(dir, "a.ts"): "import './b'; export const a = 10;",
		})
		session = programLoader.NewOverlaySession(ov)
	}
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a.json", "b.json"}},
	}}}
	req := programLoader.ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config},
		Scope:   programLoader.AllDeclared,
	}
	loads, err := session.PlanLoads(req, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("loads=%d err=%v", len(loads), err)
	}
	ReleaseSnapshotsWhenComplete(loads, session)

	first, err := loads[0].Load()
	if err != nil {
		t.Fatal(err)
	}
	configPath := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(dir, "a.json"))
	firstFS := first.Programs[0].FS()
	original, ok := firstFS.ReadFile(configPath)
	if !ok {
		t.Fatal("first project config missing")
	}
	if err := os.WriteFile(configPath.AsString(), []byte(`{"files":["a.ts"],"compilerOptions":{"strict":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(rawDir, "b.ts"), []byte("export const b = 99;"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Before the final load completes, snapshots remain frozen.
	// A completed project can still be queried while the last load
	// drops the session's raw snapshots. Keep both reads unordered.
	read := make(chan string, 1)
	go func() { text, _ := firstFS.ReadFile(configPath); read <- text }()
	secondBinding, err := loads[1].Load()
	if got := <-read; got != original {
		t.Fatalf("concurrent config read = %q", got)
	}
	if err != nil {
		t.Fatal(err)
	}
	if sf := secondBinding.Programs[0].GetSourceFile(tspath.ResolvePath(dir, "b.ts")); sf == nil || sf.Text() != "export const b = 2;" {
		t.Fatalf("second load observed mid-run edit before completion: %v", sf)
	}

	if got, ok := firstFS.ReadFile(configPath); !ok || got != original {
		t.Fatalf("published Program re-read its config after source release: %q", got)
	}

	// After the final load completes, ReleaseSnapshotsWhenComplete invalidates
	// the request-local Session's source snapshots.
	rebuilt, err := session.BuildProjects(req)
	if err != nil {
		t.Fatal(err)
	}
	if sf := rebuilt.Programs()[1].GetSourceFile(tspath.ResolvePath(dir, "b.ts")); sf == nil || sf.Text() != "export const b = 99;" {
		t.Fatalf("snapshots were not released on final load completion: %v", sf)
	}
}

func TestReleaseSnapshotsWhenCompletePreservesPublishedProgramPaths(t *testing.T) {
	t.Run("uncached-disk", func(t *testing.T) {
		verifyOneShotCompletionKeepsPublishedPaths(t, bundled.WrapFS(osvfs.FS()))
	})
	t.Run("default-cached-disk", func(t *testing.T) {
		verifyOneShotCompletionKeepsPublishedPaths(t, hostfs.NewCachedDiskFS())
	})
}

func verifyOneShotCompletionKeepsPublishedPaths(t *testing.T, disk vfs.FS) {
	t.Helper()

	rawDir := t.TempDir()
	root := tspath.NormalizePath(rawDir)
	for name, content := range map[string]string{
		"a.json":    `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json":    `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"a.ts":      `import { value } from "./linked/dep"; export { value };`,
		"b.ts":      "export const b = 1;",
		"v1/dep.ts": "export const value = 1;",
		"v2/dep.ts": "export const value = 2;",
	} {
		full := filepath.FromSlash(tspath.ResolvePath(root, name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.FromSlash(tspath.ResolvePath(root, "linked"))
	v1Dir := filepath.FromSlash(tspath.ResolvePath(root, "v1"))
	v2Dir := filepath.FromSlash(tspath.ResolvePath(root, "v2"))
	if err := os.Symlink(v1Dir, linked); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	session := programLoader.NewSession(disk)
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"a.json", "b.json"}},
	}}}
	request := programLoader.ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{root: config},
		Scope:   programLoader.AllDeclared,
		OneShot: true,
	}
	loads, err := session.PlanLoads(request, root, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("expected two planned loads: got %d, err %v", len(loads), err)
	}
	ReleaseSnapshotsWhenComplete(loads, session)

	first, err := loads[0].Load()
	if err != nil || len(first.Programs) != 1 {
		t.Fatalf("first load returned %d programs, err %v", len(first.Programs), err)
	}
	program := first.Programs[0]
	path := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "linked/dep.ts"))
	source := program.GetSourceFile(path.AsString())
	if source == nil || source.Text() != "export const value = 1;" {
		t.Fatal("first program did not load the v1 dependency")
	}
	before := program.FS().Realpath(path)
	if before != disk.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "v1/dep.ts"))) {
		t.Fatalf("unexpected initial real path %q", before)
	}

	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v2Dir, linked); err != nil {
		t.Fatal(err)
	}
	if got := program.FS().Realpath(path); got != before {
		t.Fatalf("path changed before the second project finished: %s", got)
	}
	if _, err := loads[1].Load(); err != nil {
		t.Fatal(err)
	}
	if got := program.FS().Realpath(path); got != before {
		t.Fatalf("completing the final load changed the first program's path from %s to %s while source is still %q", before, got, source.Text())
	}
}

func TestPlanLoadsProjectReferencesRootCountLowerBound(t *testing.T) {
	rawDir := t.TempDir()
	dir := tspath.NormalizePath(rawDir)
	files := map[string]string{
		"shared/tsconfig.json": `{"compilerOptions":{"composite":true},"files":["s1.ts","s2.ts","s3.ts"]}`,
		"shared/s1.ts":         "export const s1 = 1;",
		"shared/s2.ts":         "export const s2 = 2;",
		"shared/s3.ts":         "export const s3 = 3;",
		"midA/tsconfig.json":   `{"compilerOptions":{"composite":true},"files":["a1.ts","a2.ts"],"references":[{"path":"../shared"}]}`,
		"midA/a1.ts":           "export const a1 = 1;",
		"midA/a2.ts":           "export const a2 = 2;",
		"midB/tsconfig.json":   `{"compilerOptions":{"composite":true},"files":["b1.ts"],"references":[{"path":"../shared"}]}`,
		"midB/b1.ts":           "export const b1 = 1;",
		"app/tsconfig.json":    `{"files":["entry.ts"],"references":[{"path":"../midA"},{"path":"../midB"}]}`,
		"app/entry.ts":         "export const app = 1;",
	}
	for rel, content := range files {
		full := filepath.Join(rawDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fsys := bundled.WrapFS(osvfs.FS())
	session := programLoader.NewSession(fsys)
	config := rslintconfig.RslintConfig{{LanguageOptions: &rslintconfig.LanguageOptions{
		ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{
			"shared/tsconfig.json",
			"midA/tsconfig.json",
			"midB/tsconfig.json",
			"app/tsconfig.json",
		}},
	}}}
	req := programLoader.ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config},
		Scope:   programLoader.AllDeclared,
	}
	loads, err := session.PlanLoads(req, dir, false)
	if err != nil || len(loads) != 4 {
		t.Fatalf("loads=%d err=%v", len(loads), err)
	}
	// shared=3, midA=2+3=5, midB=1+3=4, app=1+2+1+3=7 (shared counted once despite diamond!).
	want := []int{3, 5, 4, 7}
	for i, w := range want {
		if loads[i].RootFileCount != w {
			t.Fatalf("loads[%d].RootFileCount = %d, want %d", i, loads[i].RootFileCount, w)
		}
		if !loads[i].ThinRoot {
			t.Fatalf("loads[%d].ThinRoot = false, want true even when reference boost raises RootFileCount=%d", i, loads[i].RootFileCount)
		}
	}
	genLoads := GenerationLoads(loads, fsys, func(programLoader.LoadResult, vfs.FS) linter.Generation {
		return linter.Generation{}
	})
	for i := range genLoads {
		if !genLoads[i].ThinRoot {
			t.Fatalf("genLoads[%d].ThinRoot = false, want true", i)
		}
	}
}

func TestGenerationLoadsFiveExplicitRootsSetsThinRoot(t *testing.T) {
	rawDir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
		rawDir = resolved
	}
	dir := tspath.NormalizePath(rawDir)
	files := map[string]string{
		"pkgA/tsconfig.json": `{"files":["a1.ts","a2.ts","a3.ts","a4.ts","a5.ts"]}`,
		"pkgA/a1.ts":         `import { p1 } from "./priv1"; export const a1 = p1;`,
		"pkgA/a2.ts":         "export const a2 = 2;",
		"pkgA/a3.ts":         "export const a3 = 3;",
		"pkgA/a4.ts":         "export const a4 = 4;",
		"pkgA/a5.ts":         "export const a5 = 5;",
		"pkgA/priv1.ts":      "export const p1 = 10;",
		"pkgB/tsconfig.json": `{"include":["src"]}`,
		"pkgB/src/b1.ts":     "export const b1 = 1;",
	}
	for rel, content := range files {
		full := filepath.Join(rawDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fsys := bundled.WrapFS(osvfs.FS())
	session := programLoader.NewSession(fsys)
	req := programLoader.ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{
			dir: {{LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{
						"pkgA/tsconfig.json",
						"pkgB/tsconfig.json",
					},
				},
			}}},
		},
		Scope: programLoader.AllDeclared,
	}
	loads, err := session.PlanLoads(req, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("loads=%d err=%v", len(loads), err)
	}
	genLoads := GenerationLoads(loads, fsys, func(binding programLoader.LoadResult, _ vfs.FS) linter.Generation {
		return linter.Generation{Native: linter.NativeGeneration{Programs: binding.Programs}}
	})
	// Explicit "files" list with 5 entries (and narrow direct roots <= 32) sets ThinRoot=true.
	if !genLoads[0].ThinRoot {
		t.Fatal("5-root explicit files config should set ThinRoot=true on GenerationLoad")
	}
	genA, _, err := genLoads[0].Acquire(t.Context())
	if err != nil {
		t.Fatalf("Acquire pkgA: %v", err)
	}
	if got := len(genA.Native.Programs[0].FirstPartySourceFiles()); got != 6 {
		t.Fatalf("pkgA FirstPartySourceFiles = %d, want 6", got)
	}
}

func TestGenerationLoadsCapsExplicitCheckersAtUpperBound(t *testing.T) {
	huge := 1000
	zero := 0
	loads := []programLoader.ProgramLoad{
		{Options: &core.CompilerOptions{Checkers: &huge}},
		{Options: &core.CompilerOptions{Checkers: &zero}},
		{Options: &core.CompilerOptions{}},
	}
	genLoads := GenerationLoads(loads, nil, func(programLoader.LoadResult, vfs.FS) linter.Generation {
		return linter.Generation{}
	})
	want := []int{256, 1, 4}
	for i, w := range want {
		if genLoads[i].CheckerCount != w {
			t.Errorf("genLoads[%d].CheckerCount = %d, want %d", i, genLoads[i].CheckerCount, w)
		}
	}
}
