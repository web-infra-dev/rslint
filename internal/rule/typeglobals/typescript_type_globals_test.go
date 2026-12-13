package typeglobals

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestDefaultTypeScriptTypeGlobals(t *testing.T) {
	t.Parallel()

	for i := 1; i < len(defaultTypeScriptTypeGlobals); i++ {
		if defaultTypeScriptTypeGlobals[i-1] >= defaultTypeScriptTypeGlobals[i] {
			t.Fatalf("defaultTypeScriptTypeGlobals must be strictly sorted and unique at index %d: %q >= %q",
				i, defaultTypeScriptTypeGlobals[i-1], defaultTypeScriptTypeGlobals[i])
		}
	}

	baseFS := bundled.WrapFS(osvfs.FS())
	virtualFiles := map[string]string{
		"/virtual-esnext/tsconfig.json": `{"compilerOptions":{"target":"esnext","lib":["esnext"],"libReplacement":false,"types":[]},"files":["index.ts"]}`,
		"/virtual-esnext/index.ts":      ``,
	}
	fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
	host := hostfs.CreateCompilerHost("/virtual-esnext", fsys)
	cp, err := hostfs.CreateProgram(true, fsys, "/virtual-esnext", "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(cp)
	if bundled.Embedded {
		for _, sf := range prog.SourceFiles() {
			if prog.IsSourceFileDefaultLibrary(sf) && !bundled.IsBundled(sf.FileName().AsString()) {
				t.Fatalf("expected only bundled default libraries, got %q", sf.FileName().AsString())
			}
		}
	}
	bundledGlobals := DefaultLibraryTypeGlobalsFor(prog, nil)
	if !bundledGlobals.Configured() {
		t.Fatal("expected bundled esnext libraries to be configured")
	}
	want := slices.Collect(maps.Keys(bundledGlobals.names))
	want = append(want, "const")
	slices.Sort(want)
	want = slices.Compact(want)

	if !slices.Equal(defaultTypeScriptTypeGlobals[:], want) {
		var missing, extra []string
		for _, name := range want {
			if !IsDefaultTypeScriptTypeGlobal(name) {
				missing = append(missing, name)
			}
		}
		for _, name := range defaultTypeScriptTypeGlobals {
			if name != "const" && !bundledGlobals.Has(name) {
				extra = append(extra, name)
			}
		}
		t.Fatalf("defaultTypeScriptTypeGlobals drifted from bundled esnext lib (got %d, want %d): missing=%v extra=%v",
			len(defaultTypeScriptTypeGlobals), len(want), missing, extra)
	}

	for _, name := range []string{
		"Record",
		"Intl",
		"Reflect",
		"Temporal",
		"IteratorConstructor",
		"RawJSON",
		"AbstractModuleSource",
		"const",
	} {
		if !IsDefaultTypeScriptTypeGlobal(name) {
			t.Errorf("defaultTypeScriptTypeGlobals is missing %q", name)
		}
	}

	for _, name := range []string{
		"globalThis",
		"IteratorObjectConstructor",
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
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-es5", fsys)
		cp, err := hostfs.CreateProgram(true, fsys, "/virtual-es5", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp), nil)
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
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-es2015", fsys)
		cp, err := hostfs.CreateProgram(true, fsys, "/virtual-es2015", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		boundProg, err := lintprogram.NewFromBoundSources(cp, cp.SourceFiles())
		if err != nil {
			t.Fatalf("NewFromBoundSources: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(boundProg, nil)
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
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-no-lib", fsys)
		cp, err := hostfs.CreateProgram(true, fsys, "/virtual-no-lib", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp), nil)
		if !globals.Configured() || globals.Has("Array") {
			t.Fatalf("noLib globals: configured=%t Array=%t, want (true, false)", globals.Configured(), globals.Has("Array"))
		}
	})

	t.Run("source-only roots without tsconfig fall back to static table", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-source-only/index.ts": `type Set = { size: number };`,
		}
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-source-only", fsys)
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{"/virtual-source-only/index.ts"},
			Host:            host,
			CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(prog, nil)
		if globals.Configured() {
			t.Fatal("expected Configured() == false for source-only program")
		}
		if !globals.Has("Array") || !globals.Has("Set") {
			t.Fatal("expected unconfigured fallback to consult static default TypeScript globals")
		}
	})

	t.Run("external-module replacement lib collects only declare global and type-bearing export as namespace", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		virtualFiles := map[string]string{
			"/virtual-lib-replace/tsconfig.json":                                 `{"compilerOptions":{"target":"es5","lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
			"/virtual-lib-replace/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"/virtual-lib-replace/node_modules/@typescript/lib-dom/index.d.ts": `export interface PublicOption { flag: boolean }
interface InternalOptions { value: string }
type PrivateHelper = number;
export as namespace GlobalFromUmd;
declare global {
  interface Window { options: InternalOptions }
}
`,
			"/virtual-lib-replace/index.ts": `type InternalOptions = string;`,
		}
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-lib-replace", fsys)
		cp, err := hostfs.CreateProgram(true, fsys, "/virtual-lib-replace", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		boundProg, err := lintprogram.NewFromBoundSources(cp, cp.SourceFiles())
		if err != nil {
			t.Fatalf("NewFromBoundSources: %v", err)
		}
		for _, prog := range []*lintprogram.Program{lintprogram.NewFromCompiler(cp), boundProg} {
			globals := DefaultLibraryTypeGlobalsFor(prog, nil)
			if !globals.Configured() || !globals.Has("Window") || !globals.Has("GlobalFromUmd") {
				t.Fatalf("expected Window & GlobalFromUmd global, got configured=%t Window=%t GlobalFromUmd=%t",
					globals.Configured(), globals.Has("Window"), globals.Has("GlobalFromUmd"))
			}
			if globals.Has("InternalOptions") || globals.Has("PrivateHelper") || globals.Has("PublicOption") {
				t.Fatalf("expected module-private types excluded, got InternalOptions=%t PrivateHelper=%t PublicOption=%t",
					globals.Has("InternalOptions"), globals.Has("PrivateHelper"), globals.Has("PublicOption"))
			}
		}
	})

	t.Run("value-only UMD export as namespace does not register a type global", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			libCode  string
			wantType bool
		}{
			{
				name: "export equals const value",
				libCode: `declare const runtime: { readonly version: string };
export = runtime;
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export equals function value",
				libCode: `declare function fn(): void;
export = fn;
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export equals parenthesized class is value-only in TS",
				libCode: `declare class Runtime {}
export = (Runtime);
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export equals qualified value property is value-only",
				libCode: `declare namespace NS { export const v: number; }
export = NS.v;
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export equals import-equals value alias is value-only",
				libCode: `declare namespace NS { export const v: number; }
import Alias = NS.v;
export = Alias;
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export as namespace inside declare module is invalid (TS1316)",
				libCode: `declare module "pkg" {
  export interface Foo {}
  export as namespace Toolkit;
}
`,
				wantType: false,
			},
			{
				name: "export as namespace inside declare global is invalid (TS1316)",
				libCode: `export {};
declare global {
  export interface Foo {}
  export as namespace Toolkit;
}
`,
				wantType: false,
			},
			{
				name: "ES module export as namespace exposes ValueModule namespace",
				libCode: `export const version: string;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals class supplies type",
				libCode: `declare class Runtime {}
export = Runtime;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals qualified class supplies type",
				libCode: `declare namespace NS { export class Sub {} }
export = NS.Sub;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals import-equals type alias supplies type",
				libCode: `declare namespace NS { export interface Sub {} }
import Alias = NS.Sub;
export = Alias;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals global type supplies type",
				libCode: `declare global { interface GlobalFoo { a: number } }
export = GlobalFoo;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals exported interface unwraps ExportSymbol",
				libCode: `export interface Runtime { version: string }
export = Runtime;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals local namespace alias member supplies type",
				libCode: `declare namespace RealNS { export interface Sub {} }
import NS = RealNS;
export = NS.Sub;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals namespace-scoped export import type alias supplies type",
				libCode: `declare namespace NS {
  export namespace Inner {
    export interface Sub {}
  }
  export import Alias = Inner.Sub;
}
export = NS.Alias;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals namespace-scoped export import value alias does not leak outer type",
				libCode: `interface Sub {}
declare namespace NS {
  export const Sub: number;
  export import Alias = Sub;
}
export = NS.Alias;
export as namespace Toolkit;
`,
				wantType: false,
			},
			{
				name: "export equals namespace supplies type",
				libCode: `declare namespace Runtime { export type Version = string; }
export = Runtime;
export as namespace Toolkit;
`,
				wantType: true,
			},
			{
				name: "export equals merged function and namespace supplies type",
				libCode: `declare function runtime(): void;
declare namespace runtime { export type Version = string; }
export = runtime;
export as namespace Toolkit;
`,
				wantType: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := "/virtual-umd-test"
				baseFS := bundled.WrapFS(osvfs.FS())
				virtualFiles := map[string]string{
					root + "/tsconfig.json":                                 `{"compilerOptions":{"target":"es5","lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
					root + "/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
					root + "/node_modules/@typescript/lib-dom/index.d.ts":   tc.libCode,
					root + "/index.ts":                                      `type Toolkit = string;`,
				}
				fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
				host := hostfs.CreateCompilerHost(root, fsys)
				cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
				if err != nil {
					t.Fatalf("CreateProgram: %v", err)
				}
				globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp), nil)
				if !globals.Configured() || globals.Has("Toolkit") != tc.wantType {
					t.Fatalf("Toolkit: configured=%t has=%t, want (true, %t)", globals.Configured(), globals.Has("Toolkit"), tc.wantType)
				}
			})
		}
	})

	t.Run("cross-file UMD re-exports follow resolved sibling declaration files", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			files    map[string]string
			wantType bool
		}{
			{
				name: "CJS require of ES module namespace supplies type without crashing on SourceFile parent",
				files: map[string]string{
					"api.d.ts": `export interface Options { enabled: boolean }
`,
					"index.d.ts": `import api = require('./api');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "CJS require of value-only sibling module is value-only",
				files: map[string]string{
					"runtime.d.ts": `declare const api: { readonly version: string };
export = api;
`,
					"index.d.ts": `import runtime = require('./runtime');
export = runtime;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "CJS require of class-exporting sibling module supplies type",
				files: map[string]string{
					"runtime.d.ts": `declare class Api { readonly version: string }
export = Api;
`,
					"index.d.ts": `import runtime = require('./runtime');
export = runtime;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "ES named import of value-only sibling export is value-only",
				files: map[string]string{
					"runtime.d.ts": `export declare const api: { readonly version: string };
`,
					"index.d.ts": `import { api } from './runtime';
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "ES named import of type sibling export supplies type",
				files: map[string]string{
					"runtime.d.ts": `export interface Api { readonly version: string }
`,
					"index.d.ts": `import { Api } from './runtime';
export = Api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "ES default import of value-only default export is value-only",
				files: map[string]string{
					"runtime.d.ts": `declare const api: { readonly version: string };
export default api;
`,
					"index.d.ts": `import api from './runtime';
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "ES namespace import qualified value member is value-only",
				files: map[string]string{
					"runtime.d.ts": `export declare const api: number;
`,
					"index.d.ts": `import * as NS from './runtime';
export = NS.api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "diamond export star does not poison shared leaf module",
				files: map[string]string{
					"leaf.d.ts":   `export class Api { x: number }`,
					"shared.d.ts": `export * from './leaf';`,
					"a.d.ts":      `export * from './shared';`,
					"b.d.ts":      `export { Api as Target } from './shared';`,
					"barrel.d.ts": "export * from './a';\nexport * from './b';\n",
					"index.d.ts": `import { Target } from './barrel';
export = Target;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "named namespace import value member is value-only",
				files: map[string]string{
					"runtime.d.ts": `export namespace NS { export const version: string; }`,
					"index.d.ts": `import { NS } from './runtime';
export = NS.version;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "named namespace import class member via alias hop supplies type",
				files: map[string]string{
					"runtime.d.ts": `export namespace NS { export class Sub {} }`,
					"index.d.ts": `import { NS } from './runtime';
import Alias = NS.Sub;
export = Alias;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "chained CJS export equals member access supplies type",
				files: map[string]string{
					"inner.d.ts": `export class Api { x: number }`,
					"runtime.d.ts": `import inner = require('./inner');
export = inner;
`,
					"index.d.ts": `import runtime = require('./runtime');
export = runtime.Api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "named default import of CJS export equals class supplies type",
				files: map[string]string{
					"runtime.d.ts": `declare class Api {}
export = Api;
`,
					"index.d.ts": `import { default as Api } from './runtime';
export = Api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "top-level export import re-exported by name supplies type",
				files: map[string]string{
					"runtime.d.ts": `export namespace NS { export class Sub {} }
export import Alias = NS.Sub;
export { Alias as Re };
`,
					"index.d.ts": `import { Re } from './runtime';
export = Re;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "import alias merged with local interface on value property stays value-only",
				files: map[string]string{
					"runtime.d.ts": `export declare const Foo: { bar: number };`,
					"index.d.ts": `import { Foo } from './runtime';
interface Foo { extra: string }
export = Foo.bar;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "merged export import and export interface preserves ExportSymbol declarations",
				files: map[string]string{
					"a.d.ts": `export namespace Inner { export class Bar {} }`,
					"helper.d.ts": `import { Inner } from './a';
export import Foo = Inner;
export interface Foo { extra: string }
export { Foo as Re };
`,
					"index.d.ts": `import { Re } from './helper';
export = Re.Bar;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "ES2022 string-literal module export name supplies type",
				files: map[string]string{
					"runtime.d.ts": `declare class Api { x: number }
export { Api as "my-api" };
`,
					"index.d.ts": `import { "my-api" as Api } from './runtime';
export = Api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "unresolved ambient export star supplies no type",
				files: map[string]string{
					"barrel.d.ts": `export * from "ambient-pkg";`,
					"index.d.ts": `import { Api } from './barrel';
export = Api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "named import of value-only global ambient module export is value-only",
				files: map[string]string{
					"ambient.d.ts": `declare module "host-runtime" {
  export const api: { readonly version: string };
}
`,
					"index.d.ts": `/// <reference path="./ambient.d.ts" />
import { api } from "host-runtime";
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "CJS require of global ambient module export equals value is value-only",
				files: map[string]string{
					"ambient.d.ts": `declare module "host-runtime" {
  const api: { readonly version: string };
  export = api;
}
`,
					"index.d.ts": `/// <reference path="./ambient.d.ts" />
import runtime = require("host-runtime");
export = runtime;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "named import of class from global ambient module supplies type",
				files: map[string]string{
					"ambient.d.ts": `declare module "host-runtime" {
  export class Api {}
}
`,
					"index.d.ts": `/// <reference path="./ambient.d.ts" />
import { Api } from "host-runtime";
export = Api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "ambient module merged across files resolves value export accurately",
				files: map[string]string{
					"ambient.d.ts": `declare module "host-runtime" {
  export const api: number;
}
`,
					"more.d.ts": `declare module "host-runtime" {
  export interface Extra {}
}
`,
					"index.d.ts": `/// <reference path="./ambient.d.ts" />
/// <reference path="./more.d.ts" />
import { api } from "host-runtime";
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "wildcard ambient module merged across files resolves value export accurately",
				files: map[string]string{
					"a.d.ts": `declare module "*.svg" {
  export const url: string;
}
`,
					"b.d.ts": `declare module "*.svg" {
  export const size: number;
}
`,
					"index.d.ts": `/// <reference path="./a.d.ts" />
/// <reference path="./b.d.ts" />
import { url } from "./logo.svg";
export = url;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "single matching wildcard with import attributes resolves value export accurately",
				files: map[string]string{
					"assets.d.ts": `declare module "asset/*" with { type: "text" } {
  export const api: string;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import { api } from "asset/logo.svg" with { type: "text" };
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "CJS require of a wildcard ambient module value is value-only",
				files: map[string]string{
					"assets.d.ts": `declare module "*.svg" {
  const content: string;
  export = content;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import api = require('./logo.svg');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "wildcard ambient module with the longest matching prefix wins",
				files: map[string]string{
					"assets.d.ts": `declare module "*.svg" {
  class Asset {}
  export = Asset;
}
declare module "icons/*.svg" {
  const content: string;
  export = content;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import api = require('icons/logo.svg');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "plain import skips a longer wildcard that requires import attributes",
				files: map[string]string{
					"assets.d.ts": `declare module "asset/*" with { type: "component" } {
  class Asset {}
  export = Asset;
}
declare module "*.svg" {
  const content: string;
  export = content;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import api = require('asset/logo.svg');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "plain import matches a longer wildcard with an empty attribute clause",
				files: map[string]string{
					"assets.d.ts": `declare module "asset/*" with {} {
  const content: string;
  export = content;
}
declare module "*.svg" {
  class Asset {}
  export = Asset;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import api = require('asset/logo.svg');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "wildcard ambient module exporting a class supplies type",
				files: map[string]string{
					"assets.d.ts": `declare module "*.svg" {
  class Asset {}
  export = Asset;
}
`,
					"index.d.ts": `/// <reference path="./assets.d.ts" />
import api = require('./logo.svg');
export = api;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
			{
				name: "circular CJS re-exports terminate safely",
				files: map[string]string{
					"a.d.ts": `import b = require('./b');
export = b;
`,
					"b.d.ts": `import a = require('./a');
export = a;
`,
					"index.d.ts": `import a = require('./a');
export = a;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, prog := range libDOMReplacementPrograms(t, tc.files) {
					globals := DefaultLibraryTypeGlobalsFor(prog, nil)
					if !globals.Configured() || globals.Has("Toolkit") != tc.wantType {
						t.Fatalf("Toolkit: configured=%t has=%t, want (true, %t)", globals.Configured(), globals.Has("Toolkit"), tc.wantType)
					}
				}
			})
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
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		host := hostfs.CreateCompilerHost("/virtual-lib-ambient-mod", fsys)
		cp, err := hostfs.CreateProgram(true, fsys, "/virtual-lib-ambient-mod", "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		globals := DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp), nil)
		if !globals.Configured() || !globals.Has("GlobalFromAmbientModule") {
			t.Fatalf("expected GlobalFromAmbientModule global, got configured=%t matched=%t",
				globals.Configured(), globals.Has("GlobalFromAmbientModule"))
		}
		if globals.Has("ModuleLocal") {
			t.Fatal("expected ModuleLocal inside declare module to remain private")
		}
	})

	t.Run("resolved JSON import with import attributes stays value-only unless overridden by a pattern", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			files    map[string]string
			wantType bool
		}{
			{
				name: "named JSON import with { type: json } is value-only",
				files: map[string]string{
					"settings.json": `{"url":"https://example.com"}`,
					"index.d.ts": `import { url } from './settings.json' with { type: "json" };
export = url;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "default JSON import with { type: json } is value-only",
				files: map[string]string{
					"settings.json": `{"url":"https://example.com"}`,
					"index.d.ts": `import settings from './settings.json' with { type: "json" };
export = settings;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "incompatible wildcard ambient module with different import attributes is skipped",
				files: map[string]string{
					"settings.json": `{"url":"https://example.com"}`,
					"override.d.ts": `declare module "*.json" with { type: "schema" } {
  export class url {}
}
`,
					"index.d.ts": `/// <reference path="./override.d.ts" />
import { url } from './settings.json' with { type: "json" };
export = url;
export as namespace Toolkit;
`,
				},
				wantType: false,
			},
			{
				name: "matching wildcard ambient module with import attributes stays conservative",
				files: map[string]string{
					"settings.json": `{"url":"https://example.com"}`,
					"override.d.ts": `declare module "*.json" with { type: "json" } {
  export class url {}
}
`,
					"index.d.ts": `/// <reference path="./override.d.ts" />
import { url } from './settings.json' with { type: "json" };
export = url;
export as namespace Toolkit;
`,
				},
				wantType: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := "/virtual-umd-json-attr"
				virtualFiles := map[string]string{
					root + "/tsconfig.json":                                 `{"compilerOptions":{"target":"esnext","module":"esnext","moduleResolution":"bundler","resolveJsonModule":true,"lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
					root + "/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
					root + "/index.ts":                                      `type Toolkit = string;`,
				}
				for rel, content := range tc.files {
					virtualFiles[root+"/node_modules/@typescript/lib-dom/"+rel] = content
				}
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), virtualFiles)
				host := hostfs.CreateCompilerHost(root, fsys)
				cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
				if err != nil {
					t.Fatalf("CreateProgram: %v", err)
				}
				prog := lintprogram.NewFromCompiler(cp)
				globals := DefaultLibraryTypeGlobalsFor(prog, nil)
				if !globals.Configured() || globals.Has("Toolkit") != tc.wantType {
					t.Fatalf("Toolkit: configured=%t has=%t, want (true, %t)", globals.Configured(), globals.Has("Toolkit"), tc.wantType)
				}
			})
		}
	})
}

// libDOMReplacementPrograms builds a compiler-backed Program whose `lib:
// ["dom"]` resolves to an @typescript/lib-dom package with files, and verifies
// both acquiring and reusing a caller-supplied checker.
func libDOMReplacementPrograms(t *testing.T, files map[string]string) []*lintprogram.Program {
	t.Helper()
	root := "/virtual-umd-cross-file"
	virtualFiles := map[string]string{
		root + "/tsconfig.json":                                 `{"compilerOptions":{"target":"es5","lib":["es5","dom"],"libReplacement":true,"types":[]},"files":["index.ts"]}`,
		root + "/node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
		root + "/index.ts":                                      `type Toolkit = string;`,
	}
	for rel, content := range files {
		virtualFiles[root+"/node_modules/@typescript/lib-dom/"+rel] = content
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), virtualFiles)
	host := hostfs.CreateCompilerHost(root, fsys)
	cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(cp)
	chk, done := prog.TypeCheckerForFileExclusive(context.Background(), prog.GetSourceFile(root+"/index.ts"))
	defer done()
	// Also verify reusing an already-held checker does not deadlock.
	_ = DefaultLibraryTypeGlobalsFor(lintprogram.NewFromCompiler(cp), chk)
	return []*lintprogram.Program{prog}
}
