package programresolver

import (
	"testing"
	"testing/fstest"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type moduleResTestHost struct {
	fs  vfs.FS
	cwd tspath.RootedDirectoryPath
}

func (h *moduleResTestHost) FS() vfs.FS                                      { return h.fs }
func (h *moduleResTestHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.cwd }

func TestProgramModuleResolverBypassAndPackageScope(t *testing.T) {
	t.Parallel()

	const root = "/resolver-bypass"
	files := map[string]string{
		root + "/package.json":                  `{"name":"app","type":"module"}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":   `export declare const x: number;`,
		root + "/src/a/f1.ts":                   `import { x } from "dep"; export const a = x;`,
	}
	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	host := &moduleResTestHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)}

	t.Run("TraceResolution bypass", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolver(module.ResolverOptions{
			Host: host,
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindBundler,
				TraceResolution:  core.TSTrue,
			},
		})
		if _, wrapped := r.(*acceleratingModuleResolver); wrapped {
			t.Fatal("TraceResolution=true must bypass acceleratingModuleResolver")
		}
	})

	t.Run("ModuleResolutionKindClassic bypass", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolver(module.ResolverOptions{
			Host: host,
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindClassic,
			},
		})
		if _, wrapped := r.(*acceleratingModuleResolver); wrapped {
			t.Fatal("ModuleResolutionKindClassic must bypass acceleratingModuleResolver")
		}
	})

	t.Run("typed-nil ParsedCommandLine does not disable canonicalization", func(t *testing.T) {
		t.Parallel()
		var nilPCL *tsoptions.ParsedCommandLine
		var ref module.ResolvedProjectReference = nilPCL
		if hasRedirectedReference(ref) {
			t.Fatal("typed-nil *tsoptions.ParsedCommandLine should not count as an active redirect")
		}
		if hasRedirectedReference(nil) {
			t.Fatal("nil interface should not count as an active redirect")
		}
	})

	t.Run("acceleratingModuleResolver delegates GetPackageScopeForPath and detaches cached moduleName", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolverWithScope(module.ResolverOptions{
			Host:            host,
			CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
		})
		accel, ok := r.(*acceleratingModuleResolver)
		if !ok {
			t.Fatalf("expected *acceleratingModuleResolver, got %T", r)
		}
		scope := accel.GetPackageScopeForPath(tspath.RootedDirectoryPathFromAbsolute(root + "/src/a"))
		if scope == nil || !scope.Exists() || scope.PackageDirectory.AsDirectoryPath().AsString() != root {
			t.Fatalf("GetPackageScopeForPath = %+v, want root %q", scope, root)
		}

		backing := []byte("prefix:dep:suffix")
		rawName := string(backing[7:10])
		rawPtr := unsafe.StringData(rawName)
		resolved, _, err := accel.ResolveModuleName(
			rawName,
			tspath.RootedFilePathFromAbsolute(root+"/src/a/f1.ts"),
			core.ResolutionModeESM,
			nil,
		)
		if err != nil || resolved == nil || !resolved.IsResolved() {
			t.Fatalf("ResolveModuleName = (%+v, %v), want resolved", resolved, err)
		}
		found := false
		accel.localCache.Range(func(k localModuleResKey, _ localModuleResResult) bool {
			found = true
			if unsafe.StringData(k.moduleName) == rawPtr {
				t.Fatal("localCache retained caller backing pointer for moduleName")
			}
			return true
		})
		if !found {
			t.Fatal("expected resolved entry in localCache")
		}
	})
}

func TestNewProgramModuleResolverHandlesTypedNilHost(t *testing.T) {
	t.Parallel()

	var nilHost *moduleResTestHost
	for _, tc := range []struct {
		name string
		host module.ResolutionHost
	}{
		{name: "untyped nil host", host: nil},
		{name: "typed nil host", host: nilHost},
		{name: "host with nil FS", host: &moduleResTestHost{fs: nil, cwd: tspath.RootedDirectoryPathFromAbsolute("/repo")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := NewProgramModuleResolver(module.ResolverOptions{
				Host:            tc.host,
				CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
			})
			if r != nil {
				t.Fatalf("expected nil resolver for %s, got %T", tc.name, r)
			}
		})
	}
}

func TestWrapProgramModuleResolverNilInputs(t *testing.T) {
	t.Parallel()

	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), nil)
	opts := &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler}

	if got := WrapProgramModuleResolver(nil, fs, opts, ""); got != nil {
		t.Fatalf("WrapProgramModuleResolver(nil, fs, opts, \"\") = %T (%v), want untyped nil", got, got)
	}
	if got := WrapProgramModuleResolver(nil, nil, nil, ""); got != nil {
		t.Fatalf("WrapProgramModuleResolver(nil, nil, nil, \"\") = %T (%v), want untyped nil", got, got)
	}

	host := &moduleResTestHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute("/repo")}
	inner := module.NewResolver(module.ResolverOptions{
		Host:            host,
		CompilerOptions: opts,
	})
	var typedNilFS *hostfs.OverlayVFS
	for _, nilFS := range []vfs.FS{nil, typedNilFS} {
		if got := WrapProgramModuleResolver(inner, nilFS, opts, ""); got != inner {
			t.Fatalf("WrapProgramModuleResolver(inner, %T, opts, \"\") = %T, want original inner resolver", nilFS, got)
		}
	}
}
