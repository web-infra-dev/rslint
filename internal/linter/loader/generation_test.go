package loader

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	programLoader "github.com/web-infra-dev/rslint/internal/program/loader"
)

func TestReleaseSnapshotsWhenComplete(t *testing.T) {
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

	if _, err := loads[0].Load(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "b.ts"), []byte("export const b = 99;"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Before the final load completes, snapshots remain frozen.
	secondBinding, err := loads[1].Load()
	if err != nil {
		t.Fatal(err)
	}
	if sf := secondBinding.Programs[0].GetSourceFile(tspath.ResolvePath(dir, "b.ts")); sf == nil || sf.Text() != "export const b = 2;" {
		t.Fatalf("second load observed mid-run edit before completion: %v", sf)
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
