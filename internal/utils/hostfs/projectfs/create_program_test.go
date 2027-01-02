package projectfs

import (
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestCreateProgramLenientWithFactoriesInvokesCustomModuleResolver(t *testing.T) {
	t.Parallel()

	const root = "/factories-test"
	base := iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)
	fs := hostfs.NewOverlayVFS(base, map[string]string{
		root + "/tsconfig.json":                    `{"compilerOptions":{"moduleResolution":"bundler","noLib":true}}`,
		root + "/src/entry.ts":                     `import { v } from "dep"; export const x = v;`,
		root + "/node_modules/dep/package.json":    `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":      `export declare const v: number;`,
		root + "/node_modules/dep/alt-target.d.ts": `export declare const v: string;`,
	})
	host := hostfs.CreateCompilerHost(root, fs)

	t.Run("parsed config with custom CreateModuleResolver", func(t *testing.T) {
		t.Parallel()
		var called atomic.Int32
		cfg, _ := tsoptions.GetParsedCommandLineOfConfigFile(
			tspath.RootedFilePathFromAbsolute(root+"/tsconfig.json"),
			&core.CompilerOptions{},
			nil,
			tsoptions.NewDefaultParseConfigHost(fs),
			nil,
		)
		prog, err := CreateProgramFromParsedConfigLenientWithFactories(
			true,
			cfg,
			host,
			false,
			compiler.ProgramFactories{
				CreateModuleResolver: func(opts module.ResolverOptions) module.Resolver {
					called.Add(1)
					return module.NewResolver(opts)
				},
			},
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithFactories: %v", err)
		}
		if called.Load() != 1 {
			t.Fatalf("CreateModuleResolver called %d times, want 1", called.Load())
		}
		if prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/index.d.ts")) == nil {
			t.Fatal("expected dep/index.d.ts to be resolved and loaded")
		}
	})

	t.Run("options with custom CreateModuleResolver", func(t *testing.T) {
		t.Parallel()
		var called atomic.Int32
		prog, err := CreateProgramFromOptionsLenientWithFactories(
			true,
			&core.CompilerOptions{
				NoLib:            core.TSTrue,
				ModuleResolution: core.ModuleResolutionKindBundler,
			},
			[]string{root + "/src/entry.ts"},
			host,
			compiler.ProgramFactories{
				CreateModuleResolver: func(opts module.ResolverOptions) module.Resolver {
					called.Add(1)
					return module.NewResolver(opts)
				},
			},
		)
		if err != nil {
			t.Fatalf("CreateProgramFromOptionsLenientWithFactories: %v", err)
		}
		if called.Load() != 1 {
			t.Fatalf("CreateModuleResolver called %d times, want 1", called.Load())
		}
		if prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/index.d.ts")) == nil {
			t.Fatal("expected dep/index.d.ts to be resolved and loaded")
		}
	})
}
