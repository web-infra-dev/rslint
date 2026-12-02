package rule

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestDefaultTypeScriptTypeGlobals(t *testing.T) {
	t.Parallel()

	if got, want := len(defaultTypeScriptTypeGlobals), 194; got != want {
		t.Fatalf("len(defaultTypeScriptTypeGlobals) = %d, want %d", got, want)
	}
	if !slices.IsSorted(defaultTypeScriptTypeGlobals[:]) {
		t.Fatal("defaultTypeScriptTypeGlobals must be sorted for binary search")
	}
	if got, want := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(defaultTypeScriptTypeGlobals[:], "\n")))), "ed4f69d96156ce34f2d1e402a13f234744bb9e26fdb3eec2eda444bfa2272745"; got != want {
		t.Fatalf("defaultTypeScriptTypeGlobals SHA-256 = %s, want @typescript-eslint/scope-manager 8.69 esnext set %s", got, want)
	}

	for _, name := range []string{
		"Record",
		"Intl",
		"Reflect",
		"Temporal",
		"IteratorObjectConstructor",
		"const",
	} {
		if !IsDefaultTypeScriptTypeGlobal(name) {
			t.Errorf("defaultTypeScriptTypeGlobals is missing %q", name)
		}
	}

	for _, name := range []string{
		"globalThis",
		"IteratorConstructor",
		"HTMLElement",
		"NodeJS",
		"Buffer",
	} {
		if IsDefaultTypeScriptTypeGlobal(name) {
			t.Errorf("defaultTypeScriptTypeGlobals unexpectedly contains %q", name)
		}
	}
}

func TestDefaultLibraryTypeGlobalsFor(t *testing.T) {
	t.Run("es5 lib includes Array but excludes Set and value-only parseInt", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-es5/tsconfig.json": `{"compilerOptions":{"target":"es5","lib":["es5"],"types":[]},"files":["index.ts"]}`,
			"/virtual-es5/index.ts":      `type Set = { size: number };`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-es5", fsys)
		cp, err := utils.CreateProgram(true, fsys, "/virtual-es5", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp))
		if !globals.Configured() {
			t.Fatal("expected Configured() == true")
		}
		if !globals.Has("Array") {
			t.Fatal("expected Array to be present")
		}
		if globals.Has("Set") {
			t.Fatal("expected Set to be absent under es5 lib")
		}
		if globals.Has("parseInt") {
			t.Fatal("expected value-only parseInt to be absent")
		}
	})

	t.Run("bound-sources facade preserves transitive default libraries", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-es2015/tsconfig.json": `{"compilerOptions":{"target":"es2015","lib":["es2015"],"types":[]},"files":["index.ts"]}`,
			"/virtual-es2015/index.ts":      `interface Array<T> { custom(): T }`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-es2015", fsys)
		cp, err := utils.CreateProgram(true, fsys, "/virtual-es2015", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		boundProg, err := lintprogram.NewFromBoundSources(cp, cp.SourceFiles())
		if err != nil {
			t.Fatalf("NewFromBoundSources: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(boundProg)
		if !globals.Configured() || !globals.Has("Array") || !globals.Has("Set") || globals.Has("Window") {
			t.Fatalf("unexpected bound-sources globals: configured=%t Array=%t Set=%t Window=%t",
				globals.Configured(), globals.Has("Array"), globals.Has("Set"), globals.Has("Window"))
		}
	})

	t.Run("explicit noLib tsconfig reports configured with no globals", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-no-lib/tsconfig.json": `{"compilerOptions":{"noLib":true,"types":[]},"files":["index.ts"]}`,
			"/virtual-no-lib/index.ts":      `type Array = { length: number };`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-no-lib", fsys)
		cp, err := utils.CreateProgram(true, fsys, "/virtual-no-lib", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp))
		if !globals.Configured() || globals.Has("Array") {
			t.Fatalf("noLib globals: configured=%t Array=%t, want (true, false)", globals.Configured(), globals.Has("Array"))
		}
	})

	t.Run("source-only roots without tsconfig fall back to static table", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-source-only/index.ts": `type Set = { size: number };`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-source-only", fsys)
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{"/virtual-source-only/index.ts"},
			Host:            host,
			CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(prog)
		if globals.Configured() {
			t.Fatal("expected Configured() == false for source-only program")
		}
		if !globals.Has("Array") || !globals.Has("Set") {
			t.Fatal("expected unconfigured fallback to consult static default TypeScript globals")
		}
	})

	t.Run("external-module replacement lib collects only declare global and export as namespace", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-lib-replace/tsconfig.json":                                 `{"compilerOptions":{"target":"es5","lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
			"/virtual-lib-replace/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"/virtual-lib-replace/node_modules/@typescript/lib-dom/index.d.ts": `export {};
interface InternalOptions { value: string }
type PrivateHelper = number;
export as namespace GlobalFromUmd;
declare global {
  interface Window { options: InternalOptions }
}
`,
			"/virtual-lib-replace/index.ts": `type InternalOptions = string;`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-lib-replace", fsys)
		cp, err := utils.CreateProgram(true, fsys, "/virtual-lib-replace", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		boundProg, err := lintprogram.NewFromBoundSources(cp, cp.SourceFiles())
		if err != nil {
			t.Fatalf("NewFromBoundSources: %v", err)
		}
		for _, prog := range []*lintprogram.Program{lintprogram.NewFromCompiler(cp), boundProg} {
			globals := DefaultLibraryTypeGlobalsFor(prog)
			if !globals.Configured() || !globals.Has("Window") || !globals.Has("GlobalFromUmd") {
				t.Fatalf("expected Window & GlobalFromUmd global, got configured=%t Window=%t GlobalFromUmd=%t",
					globals.Configured(), globals.Has("Window"), globals.Has("GlobalFromUmd"))
			}
			if globals.Has("InternalOptions") || globals.Has("PrivateHelper") {
				t.Fatalf("expected module-private types excluded, got InternalOptions=%t PrivateHelper=%t",
					globals.Has("InternalOptions"), globals.Has("PrivateHelper"))
			}
		}
	})

	t.Run("script replacement lib collects global blocks inside ambient module declarations", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-lib-ambient-mod/tsconfig.json":                                 `{"compilerOptions":{"target":"es5","lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
			"/virtual-lib-ambient-mod/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"/virtual-lib-ambient-mod/node_modules/@typescript/lib-dom/index.d.ts": `declare module "some-pkg" {
  interface ModuleLocal { a: number }
  global {
    interface GlobalFromAmbientModule { b: string }
  }
}
`,
			"/virtual-lib-ambient-mod/index.ts": `type ModuleLocal = string;`,
		}
		fsys := utils.NewOverlayVFS(baseFS, virtualFiles)
		host := utils.CreateCompilerHost("/virtual-lib-ambient-mod", fsys)
		cp, err := utils.CreateProgram(true, fsys, "/virtual-lib-ambient-mod", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp))
		if !globals.Configured() || !globals.Has("GlobalFromAmbientModule") {
			t.Fatalf("expected GlobalFromAmbientModule global, got configured=%t matched=%t",
				globals.Configured(), globals.Has("GlobalFromAmbientModule"))
		}
		if globals.Has("ModuleLocal") {
			t.Fatal("expected ModuleLocal inside declare module to remain private")
		}
	})
}
