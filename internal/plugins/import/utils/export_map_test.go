package utils_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func TestGetLocalExportNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{"./named-exports", []string{"a", "bar", "foo", "b", "d", "ExportedClass", "deep"}},
		{"./re-export", nil},
		{"./default-export", []string{"default", "baz"}},
		{"./common", nil},
		{"./missing", nil},
	} {
		t.Run(tc.source, func(t *testing.T) {
			t.Parallel()
			ctx, specifier, raw := contextForImportWithCompiler(t, tc.source)
			got := import_utils.GetLocalExportNames(ctx, modules.SourceFromSpecifier(specifier))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("GetLocalExportNames(%q) = %v, want %v", tc.source, got, tc.want)
			}
			standalone, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
			if err != nil {
				t.Fatal(err)
			}
			sourceOnlyContext := lintprogram.BindContext(rule.RuleContext{SourceFile: ctx.SourceFile}, standalone)
			if got := import_utils.GetLocalExportNames(sourceOnlyContext, modules.SourceFromSpecifier(specifier)); !slices.Equal(got, tc.want) {
				t.Fatalf("source-only GetLocalExportNames(%q) = %v, want %v", tc.source, got, tc.want)
			}
		})
	}
	ctx, specifier := contextForImport(t, "./named-exports")
	ctx.Settings = map[string]interface{}{"import/ignore": []interface{}{"named-exports"}}
	if names := import_utils.GetLocalExportNames(ctx, modules.SourceFromSpecifier(specifier)); len(names) != 0 {
		t.Fatalf("ignored module exposes names: %v", names)
	}
	if names := import_utils.GetLocalExportNames(rule.RuleContext{}, modules.SourceFromSpecifier(nil)); len(names) != 0 {
		t.Fatalf("missing Program exposes names: %v", names)
	}
}

func TestFindExport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source, name string
		found        bool
		path         []string
	}{
		{"./named-exports", "foo", true, []string{"/named-exports.ts"}},
		{"./named-exports", "missing", false, []string{"/named-exports.ts"}},
		{"./reexport-missing-as-default", "default", false, []string{"/reexport-missing-as-default.ts", "/named-exports.ts"}},
		{"./multi-star-reexport", "missing", false, []string{"/multi-star-reexport.ts"}},
		{"./missing", "missing", false, nil},
		{"./common", "missing", false, nil},
	} {
		t.Run(tc.source+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, specifier, raw := contextForImportWithCompiler(t, tc.source)
			standalone, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
			if err != nil {
				t.Fatal(err)
			}
			for _, sourceProgram := range []*lintprogram.Program{lintprogram.FromContext(&ctx), standalone} {
				ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: ctx.SourceFile}, sourceProgram)
				found, path := import_utils.FindExport(ctx, modules.SourceFromSpecifier(specifier), tc.name)
				if found != tc.found || !slices.Equal(path, tc.path) {
					t.Fatalf("FindExport = (%v, %v), want (%v, %v)", found, path, tc.found, tc.path)
				}
			}
		})
	}
	if found, path := import_utils.FindExport(rule.RuleContext{}, modules.SourceFromSpecifier(nil), "missing"); found || path != nil {
		t.Fatalf("lookup without a Program = (%v, %v)", found, path)
	}
}

func TestDefaultExportsAcrossNodeModuleFormats(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/default-interop.txtar").Materialize(t, ""))
	for _, config := range []string{"tsconfig.json", "tsconfig.interop.json", "tsconfig.no-interop.json", "tsconfig.no-synthetic.json"} {
		t.Run(config, func(t *testing.T) {
			raw, err := hostfs.CreateProgram(true, osvfs.FS(), root, config, hostfs.CreateCompilerHost(root, osvfs.FS()))
			if err != nil {
				t.Fatal(err)
			}
			standalone, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
			if err != nil {
				t.Fatal(err)
			}
			for _, sourceProgram := range []*lintprogram.Program{lintprogram.NewFromCompiler(raw), standalone} {
				// Query both consumers in the same Program to catch defaults
				// leaking through the shared export map cache.
				for _, tc := range []struct {
					file string
					want []bool
				}{
					{"consumer.mts", []bool{true, false, true, true, false, true, true, false, false, true, true}},
					{"consumer.cts", []bool{false, false, config != "tsconfig.no-interop.json" && config != "tsconfig.no-synthetic.json", false, false, true, false, false, false, false, false}},
				} {
					source := sourceProgram.GetSourceFile(tspath.ResolvePath(root, tc.file))
					if source == nil || source.Statements == nil || len(source.Statements.Nodes) != len(tc.want) {
						t.Fatalf("expected %d imports in %s", len(tc.want), tc.file)
					}
					ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: source}, sourceProgram)
					for i, stmt := range source.Statements.Nodes {
						specifier := stmt.AsImportDeclaration().ModuleSpecifier
						if found, ok := import_utils.HasExport(ctx, modules.SourceFromSpecifier(specifier), "default"); !ok || found != tc.want[i] {
							t.Errorf("%s: HasExport(%s, default) = (%v, %v), want (%v, true)", tc.file, specifier.Text(), found, ok, tc.want[i])
						}
						// The fallback for ordinary ES modules still requires explicit
						// interop, independently of the native Node import-edge default.
						wantImportDefault := config == "tsconfig.interop.json" && i != 10
						if config == "tsconfig.json" {
							// NodeNext implies interop for CommonJS declarations,
							// but not the upstream fallback for ordinary ES modules.
							wantImportDefault = i == 2
						}
						if config == "tsconfig.no-synthetic.json" {
							// The opt-out applies to CommonJS declarations. Upstream's
							// explicit interop fallback for other modules is unchanged.
							wantImportDefault = i != 2 && i != 9 && i != 10
						}
						if found, ok := import_utils.HasDefaultExport(ctx, modules.SourceFromSpecifier(specifier)); !ok || found != wantImportDefault {
							t.Errorf("%s: HasDefaultExport(%s) = (%v, %v), want (%v, true)", tc.file, specifier.Text(), found, ok, wantImportDefault)
						}
						if exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier)); !ok || exports.HasDefault() != tc.want[i] {
							t.Errorf("%s: GetExportMap(%s).HasDefault = %v, want %v", tc.file, specifier.Text(), exports.HasDefault(), tc.want[i])
						}
						if found, path := import_utils.FindExport(ctx, modules.SourceFromSpecifier(specifier), "default"); found != tc.want[i] || len(path) == 0 {
							t.Errorf("%s: FindExport(%s, default) = (%v, %v), want (%v, nonempty path)", tc.file, specifier.Text(), found, path, tc.want[i])
						}
					}
				}
			}
		})
	}
}

func TestGetLocalExportNamesWithSyntaxErrors(t *testing.T) {
	t.Parallel()
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/local-export-syntax-errors.txtar").Materialize(t, ""))
	raw, err := hostfs.CreateProgramLenient(true, osvfs.FS(), root, "tsconfig.json", hostfs.CreateCompilerHost(root, osvfs.FS()))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
	if err != nil {
		t.Fatal(err)
	}
	for _, sourceProgram := range []*lintprogram.Program{lintprogram.NewFromCompiler(raw), standalone} {
		source := sourceProgram.GetSourceFile(tspath.ResolvePath(root, "consumer.ts"))
		if source == nil || source.Statements == nil || len(source.Statements.Nodes) != 2 {
			t.Fatal("expected both imports in the consumer")
		}
		ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: source}, sourceProgram)
		for i, targetName := range []string{"invalid-js.js", "invalid-ts.ts"} {
			target := sourceProgram.GetSourceFile(tspath.ResolvePath(root, targetName))
			if target == nil || len(sourceProgram.SyntacticDiagnostics(t.Context(), target)) == 0 {
				t.Fatalf("expected a parsed dependency with syntax errors: %s", targetName)
			}
			specifier := source.Statements.Nodes[i].AsImportDeclaration().ModuleSpecifier
			if names := import_utils.GetLocalExportNames(ctx, modules.SourceFromSpecifier(specifier)); len(names) != 0 {
				t.Errorf("invalid dependency %s exposes names: %v", targetName, names)
			}
			if _, path := import_utils.FindExport(ctx, modules.SourceFromSpecifier(specifier), "missing"); path != nil {
				t.Errorf("invalid dependency %s produces a named-export lookup: %v", targetName, path)
			}
		}
	}
}

func TestExportMapsGlobalNamespace(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/global-namespace.txtar").Materialize(t, ""))
	for _, interop := range []bool{false, true} {
		tsconfig := "tsconfig.json"
		if interop {
			tsconfig = "tsconfig.interop.json"
		}
		t.Run(tsconfig, func(t *testing.T) {
			raw, err := hostfs.CreateProgram(true, osvfs.FS(), root, tsconfig, hostfs.CreateCompilerHost(root, osvfs.FS()))
			if err != nil {
				t.Fatal(err)
			}
			source := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "consumer.ts")))
			ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: source}, lintprogram.NewFromCompiler(raw))
			specifier := source.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier
			exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
			if !ok || exports.Get("Lib") != nil || (exports.Get("foo") != nil) != interop {
				t.Fatalf("global alias must not be exported; its members require interop: %+v", exports)
			}
			names := import_utils.GetLocalExportNames(ctx, modules.SourceFromSpecifier(specifier))
			if slices.Contains(names, "Lib") || slices.Contains(names, "foo") != interop {
				t.Fatalf("unexpected local exports: %v", names)
			}
		})
	}
}

func TestHasExport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		source     string
		exportName string
		wantFound  bool
		wantOK     bool
	}{
		{
			name:       "direct named export",
			source:     "./named-exports",
			exportName: "foo",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "direct TypeScript type export",
			source:     "./typescript",
			exportName: "MyType",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "direct TypeScript namespace export",
			source:     "./typescript",
			exportName: "MyNamespace",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "star export includes named exports",
			source:     "./re-export",
			exportName: "baz",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "multiple star exports continue after a miss",
			source:     "./multi-star-reexport",
			exportName: "baz",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "star export does not include default",
			source:     "./re-export",
			exportName: "default",
			wantFound:  false,
			wantOK:     true,
		},
		{
			name:       "explicit default re-export resolves deeply",
			source:     "./default-export-from",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "TypeScript export assignment re-export is default-visible",
			source:     "./typescript-export-assign-default-reexport",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "TypeScript export assignment property expression is default-visible",
			source:     "./typescript-export-assign-property",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "explicit re-export validates remote local name",
			source:     "./reexport-missing-as-default",
			exportName: "default",
			wantFound:  false,
			wantOK:     true,
		},
		{
			name:       "explicit unresolved re-export is treated as present",
			source:     "./reexport-unresolved-as-default",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "namespace export as default",
			source:     "./namespace-default",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "commonjs target has no export map",
			source:     "./common",
			exportName: "default",
			wantFound:  false,
			wantOK:     false,
		},
		{
			name:       "cycle without local default terminates",
			source:     "./cycle-default-a",
			exportName: "default",
			wantFound:  false,
			wantOK:     true,
		},
		{
			name:       "cycle with local default wins before dependency walk",
			source:     "./cycle-with-local-default-a",
			exportName: "default",
			wantFound:  true,
			wantOK:     true,
		},
		{
			name:       "exported destructuring binding",
			source:     "./destructured-exports",
			exportName: "renamed",
			wantFound:  true,
			wantOK:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, specifier := contextForImport(t, tc.source)
			gotFound, gotOK := import_utils.HasExport(ctx, modules.SourceFromSpecifier(specifier), tc.exportName)
			if gotFound != tc.wantFound || gotOK != tc.wantOK {
				t.Fatalf("HasExport(%q, %q) = (%v, %v), want (%v, %v)", tc.source, tc.exportName, gotFound, gotOK, tc.wantFound, tc.wantOK)
			}
		})
	}
}

func TestExportQueriesSupportSourceOnlyProgram(t *testing.T) {
	programContext, specifier, raw := contextForImportWithCompiler(t, "./re-export")
	if lintprogram.FromContext(&programContext) == nil || raw == nil {
		t.Fatal("fixture did not create a Program")
	}

	standalone, err := lintprogram.NewFromBoundSources(
		raw,
		raw.SourceFiles(),
	)
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	standaloneContext := lintprogram.BindContext(rule.RuleContext{
		SourceFile: programContext.SourceFile,
	}, standalone)

	if found, ok := import_utils.HasExport(standaloneContext, modules.SourceFromSpecifier(specifier), "baz"); !ok || !found {
		t.Fatalf("standalone HasExport = (%v, %v), want (true, true)", found, ok)
	}
	exportMap, ok := import_utils.GetExportMap(standaloneContext, modules.SourceFromSpecifier(specifier))
	if !ok || exportMap == nil || !exportMap.Has("baz") {
		t.Fatalf("standalone GetExportMap = (%v, %v), want map containing baz", exportMap, ok)
	}
	projectMap, ok := import_utils.GetExportMap(programContext, modules.SourceFromSpecifier(specifier))
	if !ok || exportMap.HasDefault() != projectMap.HasDefault() || exportMap.ReexportSource("baz") != projectMap.ReexportSource("baz") {
		t.Fatal("default and re-export metadata must agree across Program providers")
	}

	t.Run("root selection bounds dependency visibility", func(t *testing.T) {
		root := fixtures.GetRootDir()
		consumer := tspath.ResolvePath(root.Dir, "source-only-consumer.ts")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
			consumer: `import foo from "./bar";`,
		})
		for _, includeDependency := range []bool{false, true} {
			roots := []string{consumer}
			if includeDependency {
				roots = append(roots, tspath.ResolvePath(root.Dir, "bar.ts"))
			}
			sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:   roots,
				Host:            hostfs.CreateCompilerHost(root.Dir, fs),
				CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
			})
			if err != nil {
				t.Fatal(err)
			}
			file := sourceProgram.GetSourceFile(consumer)
			ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: file}, sourceProgram)
			exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(firstImportSpecifier(t, file)))
			if ok != includeDependency {
				t.Fatalf("export map available = %v, dependency selected = %v", ok, includeDependency)
			}
			if includeDependency && (!exports.HasDefault() || exports.Get("foo") == nil) {
				t.Fatal("selected dependency must expose its default and named exports")
			}
		}
	})
}

func TestExportQueriesRespectIgnoredResolvedPathWithoutTargetAST(t *testing.T) {
	t.Parallel()

	root := fixtures.GetRootDir()
	consumer := tspath.ResolvePath(root.Dir, "ignored-source-only-consumer.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		consumer: `import { value } from "./bar" with { type: "text" };`,
	})
	sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{consumer},
		Host:            hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	file := sourceProgram.GetSourceFile(consumer)
	ctx := lintprogram.BindContext(rule.RuleContext{
		SourceFile: file,
		Settings:   map[string]interface{}{"import/ignore": []interface{}{`bar\.ts$`}},
	}, sourceProgram)
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, file))
	path, target, ok := sourceProgram.ResolveModule(file, source)
	if !ok || path == "" || target != nil {
		t.Fatalf("resolution = (%q, %v, %v), want nonempty path, nil target, true", path, target, ok)
	}
	if exports, ok := import_utils.GetExportMap(ctx, source); ok || exports != nil {
		t.Fatalf("ignored request returned export map (%v, %v)", exports, ok)
	}
}

func TestGetExportMap(t *testing.T) {
	t.Parallel()

	t.Run("default availability follows re-exports without losing declared names", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			source      string
			wantDefault bool
			wantSource  string
		}{
			{"./default-export", true, ""},
			{"./default-export-from", true, "default-export.ts"},
			{"./default-export-from-named", true, "named-exports.ts"},
			{"./reexport-missing-as-default", false, "named-exports.ts"},
			{"./reexport-unresolved-as-default", false, ""},
			{"./unresolved-star-export", false, ""},
		} {
			t.Run(tc.source, func(t *testing.T) {
				ctx, specifier := contextForImportWithCompilerOptions(t, tc.source, &core.CompilerOptions{
					ESModuleInterop: core.TSFalse, //nolint:staticcheck
				})
				exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
				if !ok || exports.HasDefault() != tc.wantDefault {
					t.Fatalf("HasDefault = %v, want %v (map available: %v)", exports.HasDefault(), tc.wantDefault, ok)
				}
				wantSource := tc.wantSource
				if wantSource != "" {
					wantSource = tspath.ResolvePath(fixtures.GetRootDir().Dir, wantSource)
				}
				if got := exports.ReexportSource("default"); got != wantSource {
					t.Fatalf("ReexportSource(default) = %q, want %q", got, wantSource)
				}
			})
		}
	})

	t.Run("enumeration preserves declared aliases without their target", func(t *testing.T) {
		t.Parallel()
		ctx, specifier := contextForImport(t, "./reexport-missing-as-default")
		exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok || !slices.Equal(slices.Collect(exports.Names()), []string{"default"}) || !exports.Has("default") {
			t.Fatal("an explicit re-export must retain its declared name")
		}
	})

	t.Run("enumeration does not invent unresolved star names", func(t *testing.T) {
		t.Parallel()
		ctx, specifier := contextForImport(t, "./unresolved-star-export")
		exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok || len(slices.Collect(exports.Names())) != 0 || !exports.Has("unknown") {
			t.Fatal("unknown exports must remain open for lookups but absent from enumeration")
		}
	})

	t.Run("direct exports and export-all namespace alias", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./named-exports")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		for _, name := range []string{"a", "b", "d", "ExportedClass"} {
			if !exportMap.Has(name) {
				t.Fatalf("expected export %q to exist", name)
			}
		}
		deep := exportMap.Get("deep")
		if deep == nil {
			t.Fatal("expected export-all namespace alias to expose deep")
		}
		if deep.Namespace != nil {
			t.Fatal("expected export-all namespace alias not to carry namespace metadata")
		}
	})

	t.Run("star export excludes default", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./re-export")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		if !exportMap.Has("baz") {
			t.Fatal("expected star export to include baz")
		}
		if exportMap.Has("default") {
			t.Fatal("expected star export not to include default")
		}
	})

	t.Run("nested export-all namespace aliases expose names without namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./deep-namespace-chain/entry")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		b := exportMap.Get("b")
		if b == nil {
			t.Fatal("expected b namespace export alias")
		}
		if b.Namespace != nil {
			t.Fatal("expected export-all namespace alias not to carry namespace metadata")
		}
	})

	t.Run("unresolved star export keeps map open", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./unresolved-star-export")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		if !exportMap.Has("anything") {
			t.Fatal("expected unresolved star export to make unknown names valid")
		}
		if exportMap.Get("anything") != nil {
			t.Fatal("expected unknown export to have no namespace metadata")
		}
	})

	t.Run("ambient namespace declaration exposes name without namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./typescript-ambient-namespace")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		ambient := exportMap.Get("ambient")
		if ambient == nil {
			t.Fatal("expected ambient namespace export")
		}
		if ambient.Namespace != nil {
			t.Fatal("expected ambient namespace declaration not to carry namespace metadata")
		}
	})

	t.Run("string literal default export name", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-export-string")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		if !exportMap.Has("default") {
			t.Fatal("expected string-literal default export to be visible")
		}
	})

	t.Run("string literal namespace export name exposes default without namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-export-namespace-string")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		def := exportMap.Get("default")
		if def == nil {
			t.Fatal("expected string-literal namespace default to be visible")
		}
		if def.Namespace != nil {
			t.Fatal("expected string-literal namespace default not to carry namespace metadata")
		}
	})

	t.Run("default export of namespace import carries namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-from-namespace-import")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		def := exportMap.Get("default")
		if def == nil || def.Namespace == nil || !def.Namespace.Has("a") {
			t.Fatal("expected default export of namespace import to expose a")
		}
	})

	t.Run("declaration default export of namespace import carries namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-from-namespace-import-declaration")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		def := exportMap.Get("default")
		if def == nil || def.Namespace == nil || !def.Namespace.Has("a") {
			t.Fatal("expected declaration default export of namespace import to expose a")
		}
	})

	t.Run("default export of default import does not carry namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-chain-from-namespace-import")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		def := exportMap.Get("default")
		if def == nil {
			t.Fatal("expected default export to be visible")
		}
		if def.Namespace != nil {
			t.Fatal("expected default-import re-export not to carry namespace metadata")
		}
	})

	t.Run("default export of named class expression does not carry namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./default-named-class-expression")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		def := exportMap.Get("default")
		if def == nil {
			t.Fatal("expected default export to be visible")
			return
		}
		if def.Namespace != nil {
			t.Fatal("expected named class expression default not to carry namespace metadata")
		}
	})

	t.Run("local export of namespace import carries namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./namespace-import-local-reexport")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		forwarded := exportMap.Get("forwarded")
		if forwarded == nil || forwarded.Namespace == nil || !forwarded.Namespace.Has("a") {
			t.Fatal("expected local namespace import re-export to expose a")
		}
	})

	t.Run("source re-export preserves remote namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./namespace-import-source-reexport")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		forwarded := exportMap.Get("forwardedAgain")
		if forwarded == nil || forwarded.Namespace == nil || !forwarded.Namespace.Has("a") {
			t.Fatal("expected source re-export to preserve namespace metadata")
		}
	})

	t.Run("local export of namespace-valued named import does not carry namespace metadata", func(t *testing.T) {
		t.Parallel()

		ctx, specifier := contextForImport(t, "./namespace-import-local-reexport-chain")
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
		if !ok {
			t.Fatal("GetExportMap returned no map")
		}
		forwarded := exportMap.Get("forwardedLocal")
		if forwarded == nil {
			t.Fatal("expected local re-export to be visible")
		}
		if forwarded.Namespace != nil {
			t.Fatal("expected named-import re-export not to carry namespace metadata")
		}
	})
}

func TestHasDefaultExportRespectsDefaultImportOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		source            string
		esModuleInterop   core.Tristate
		syntheticDefaults core.Tristate
		module            core.ModuleKind
		moduleResolution  core.ModuleResolutionKind
		wantDefaultExport bool
		wantDefaultImport bool
	}{
		{
			name:              "named TypeScript exports supply an interop default import",
			source:            "./typescript",
			esModuleInterop:   core.TSTrue,
			wantDefaultExport: false,
			wantDefaultImport: true,
		},
		{
			name:              "named TypeScript exports do not synthesize default with inferred interop",
			source:            "./typescript",
			module:            core.ModuleKindNodeNext,
			wantDefaultExport: false,
		},
		{
			name:              "synthetic opt-out preserves explicit interop for named TypeScript exports",
			source:            "./typescript",
			esModuleInterop:   core.TSTrue,
			syntheticDefaults: core.TSFalse,
			wantDefaultImport: true,
		},
		{
			name:              "named TypeScript exports do not synthesize default when disabled",
			source:            "./typescript",
			esModuleInterop:   core.TSFalse,
			wantDefaultExport: false,
		},
		{
			name:              "export equals namespace synthesizes default when enabled",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSTrue,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "export equals namespace does not synthesize default when disabled",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSFalse,
			wantDefaultExport: false,
		},
		{
			name:              "export equals namespace synthesizes default with inferred interop",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNodeNext,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "node16 enables synthetic defaults for export equals namespaces",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNode16,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "node18 enables synthetic defaults for export equals namespaces",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNode18,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "node20 enables synthetic defaults for export equals namespaces",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNode20,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:            "explicit interop opt-out overrides the Node18 default",
			source:          "./typescript-export-assign-default-namespace",
			module:          core.ModuleKindNode18,
			esModuleInterop: core.TSFalse,
		},
		{
			name:              "explicit synthetic opt-out overrides inferred Node20 interop",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNode20,
			syntheticDefaults: core.TSFalse,
		},
		{
			name:              "explicit synthetic opt-out overrides inferred NodeNext interop",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindNodeNext,
			syntheticDefaults: core.TSFalse,
		},
		{
			name:            "explicit interop opt-out overrides the NodeNext default",
			source:          "./typescript-export-assign-default-namespace",
			module:          core.ModuleKindNodeNext,
			esModuleInterop: core.TSFalse,
		},
		{
			name:              "export equals local variable is default-visible when disabled",
			source:            "./typescript-export-assign-local",
			esModuleInterop:   core.TSFalse,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "namespace re-export supplies an interop default import",
			source:            "./export-namespace-alias-chain/namespace-alias",
			esModuleInterop:   core.TSTrue,
			wantDefaultExport: false,
			wantDefaultImport: true,
		},
		{
			name:              "namespace re-export does not synthesize default when disabled",
			source:            "./export-namespace-alias-chain/namespace-alias",
			esModuleInterop:   core.TSFalse,
			wantDefaultExport: false,
		},
		{
			name:              "CommonJS declaration can supply a default when interop is enabled",
			source:            "./typescript-export-as-default-namespace",
			esModuleInterop:   core.TSTrue,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "legacy module defaults do not implicitly enable synthetic defaults",
			source:            "./typescript-export-assign-default-namespace",
			wantDefaultExport: false,
		},
		{
			name:              "bundler enables synthetic defaults for export equals namespaces",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindESNext,
			moduleResolution:  core.ModuleResolutionKindBundler,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "bundler enables synthetic defaults even without interop",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSFalse,
			moduleResolution:  core.ModuleResolutionKindBundler,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "explicit synthetic defaults work without interop",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSFalse,
			syntheticDefaults: core.TSTrue,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "explicitly disabling synthetic defaults overrides interop",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSTrue,
			syntheticDefaults: core.TSFalse,
			wantDefaultExport: false,
		},
		{
			name:              "explicitly disabling synthetic defaults overrides bundler",
			source:            "./typescript-export-assign-default-namespace",
			syntheticDefaults: core.TSFalse,
			moduleResolution:  core.ModuleResolutionKindBundler,
			wantDefaultExport: false,
		},
		{
			name:              "preserve implies bundler even without interop",
			source:            "./typescript-export-assign-default-namespace",
			esModuleInterop:   core.TSFalse,
			module:            core.ModuleKindPreserve,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "system enables synthetic defaults",
			source:            "./typescript-export-assign-default-namespace",
			module:            core.ModuleKindSystem,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "bundler enables synthetic defaults for CommonJS declarations",
			source:            "./typescript-export-as-default-namespace",
			moduleResolution:  core.ModuleResolutionKindBundler,
			wantDefaultExport: true,
			wantDefaultImport: true,
		},
		{
			name:              "CommonJS declarations respect explicitly disabled synthetic defaults",
			source:            "./typescript-export-as-default-namespace",
			esModuleInterop:   core.TSTrue,
			syntheticDefaults: core.TSFalse,
			wantDefaultExport: false,
		},
		{
			name:              "bundler does not synthesize defaults for named TypeScript exports",
			source:            "./typescript",
			moduleResolution:  core.ModuleResolutionKindBundler,
			wantDefaultExport: false,
		},
		{
			name:              "explicit synthetic defaults do not supply defaults for named TypeScript exports",
			source:            "./typescript",
			syntheticDefaults: core.TSTrue,
			wantDefaultExport: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, specifier := contextForImportWithCompilerOptions(t, tc.source, &core.CompilerOptions{
				ESModuleInterop:              tc.esModuleInterop,   //nolint:staticcheck
				AllowSyntheticDefaultImports: tc.syntheticDefaults, //nolint:staticcheck
				Module:                       tc.module,
				ModuleResolution:             tc.moduleResolution,
			})
			gotDefaultExport, gotOK := import_utils.HasDefaultExport(ctx, modules.SourceFromSpecifier(specifier))
			if gotDefaultExport != tc.wantDefaultImport || !gotOK {
				t.Fatalf("HasDefaultExport = (%v, %v), want (%v, true)", gotDefaultExport, gotOK, tc.wantDefaultImport)
			}
			exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(specifier))
			if !ok || exports.HasDefault() != tc.wantDefaultExport {
				t.Fatalf("export map HasDefault = %v, want %v", exports.HasDefault(), tc.wantDefaultExport)
			}
			if slices.Contains(slices.Collect(exports.Names()), "default") {
				t.Fatal("synthetic defaults must not become authored export names")
			}
			if found, path := import_utils.FindExport(ctx, modules.SourceFromSpecifier(specifier), "default"); found != tc.wantDefaultExport || len(path) == 0 {
				t.Fatalf("FindExport(default) = (%v, %v), want (%v, nonempty path)", found, path, tc.wantDefaultExport)
			}
		})
	}
}

func TestHasExportRespectsImportIgnore(t *testing.T) {
	t.Parallel()

	ctx, specifier := contextForImport(t, "./ignored-missing-default")
	ctx.Settings = map[string]interface{}{
		"import/ignore": []interface{}{"ignored-missing-default"},
	}

	gotDefaultExport, gotOK := import_utils.HasDefaultExport(ctx, modules.SourceFromSpecifier(specifier))
	if gotDefaultExport || gotOK {
		t.Fatalf("HasDefaultExport for ignored import = (%v, %v), want (false, false)", gotDefaultExport, gotOK)
	}
}

func TestHasExportNamespaceAssignmentAndExplicitShadowing(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	files := map[string]string{
		"ns-members.d.ts": `
declare namespace NS {
  export const Component: () => void;
  function createElement(): void;
  import Alias = Other.Sub;
}
declare namespace NS {
  export const SecondBlock: number;
}
export = NS;
`,
		"ns-reexport-default.ts":         `export { Component as default } from "./ns-members";`,
		"ns-reexport-merged-default.ts":  `export { SecondBlock as default } from "./ns-members";`,
		"ns-reexport-alias-default.ts":   `export { Alias as default } from "./ns-members";`,
		"ns-reexport-missing-default.ts": `export { Missing as default } from "./ns-members";`,
		"ns-dotted-inner.ts": `
namespace NS {
  export const own = 1;
  /** @deprecated private dotted must not poison sibling */
  namespace own.Bar { export const x = 1; }
  namespace Foo.Bar { export const x = 1; }
  export namespace DottedExport.Sub { export const y = 1; }
  export namespace Simple { export const z = 1; }
}
export = NS;
`,
		"ns-reexport-dotted-private.ts": `export { Foo as default } from "./ns-dotted-inner";`,
		"ns-reexport-dotted-export.ts":  `export { DottedExport as default } from "./ns-dotted-inner";`,
		"ns-reexport-simple-inner.ts":   `export { Simple as default } from "./ns-dotted-inner";`,
		"ns-reexport-own-inner.ts":      `export { own as default } from "./ns-dotted-inner";`,
		"ns-only-dotted.ts": `
namespace NS {
  export namespace Foo.Bar { export const x = 1; }
}
export = NS;
`,
		"ns-only-dotted-decl.d.ts": `
declare namespace NS {
  export namespace Foo.Bar { const x: number; }
}
export = NS;
`,
		"barrel-only-dotted.ts": `export * from "./ns-only-dotted";`,
		"umd-global.d.ts": `
declare namespace Lib {
  const helper: () => void;
}
export as namespace Lib;
export {};
`,
		"umd-reexport-default.ts": `export { helper as default } from "./umd-global";`,
		"empty-target.ts":         `export const unrelated = 1;`,
		"has-foo.ts":              `export const foo = 1;`,
		"shadow-explicit-before-star.ts": `
export { missing as foo } from "./empty-target";
export * from "./has-foo";
`,
		"shadow-star-before-explicit.ts": `
export * from "./has-foo";
export { missing as foo } from "./empty-target";
`,
		"shadow-local-after-broken-explicit.ts": `
export { missing as foo } from "./empty-target";
export const foo = 2;
`,
		"shadow-default-via-explicit-before-star.ts": `export { foo as default } from "./shadow-explicit-before-star";`,
		"shadow-default-via-star-before-explicit.ts": `export { foo as default } from "./shadow-star-before-explicit";`,
		"consumer.ts": `
import a from "./ns-reexport-default";
import b from "./ns-reexport-merged-default";
import c from "./ns-reexport-alias-default";
import d from "./ns-reexport-missing-default";
import e from "./ns-members";
import f from "./umd-reexport-default";
import g from "./shadow-explicit-before-star";
import h from "./shadow-star-before-explicit";
import i from "./shadow-local-after-broken-explicit";
import j from "./shadow-default-via-explicit-before-star";
import k from "./shadow-default-via-star-before-explicit";
import l from "./ns-reexport-dotted-private";
import m from "./ns-reexport-dotted-export";
import n from "./ns-reexport-simple-inner";
import o from "./ns-reexport-own-inner";
import p from "./ns-dotted-inner";
import q from "./ns-only-dotted";
import r from "./ns-only-dotted-decl";
import s from "./barrel-only-dotted";
`,
	}

	buildConsumer := func(options *core.CompilerOptions) (rule.RuleContext, []*ast.Node) {
		t.Helper()
		overlay := make(map[string]string, len(files))
		for name, code := range files {
			overlay[tspath.ResolvePath(rootDir.Dir, name)] = code
		}
		fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)
		consumerPath := tspath.ResolvePath(rootDir.Dir, "consumer.ts")
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		raw, err := hostfs.CreateProgramFromOptions(true, options, []string{consumerPath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(consumerPath))
		var specs []*ast.Node
		for _, stmt := range sf.Statements.Nodes {
			if stmt != nil && stmt.Kind == ast.KindImportDeclaration {
				specs = append(specs, stmt.AsImportDeclaration().ModuleSpecifier)
			}
		}
		return lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, lintprogram.NewFromCompiler(raw)), specs
	}

	noInteropCtx, noInteropSpecs := buildConsumer(&core.CompilerOptions{
		Module:                       core.ModuleKindCommonJS,
		ESModuleInterop:              core.TSFalse, //nolint:staticcheck
		AllowSyntheticDefaultImports: core.TSFalse, //nolint:staticcheck
	})

	// Bug 1(a): export = Namespace member exports resolve through re-exports and direct HasExport.
	for _, tc := range []struct {
		index int
		name  string
		want  bool
	}{
		{0, "default", true},
		{1, "default", true},
		{2, "default", true},
		{3, "default", false},
		{4, "Component", true},
		{4, "createElement", true},
		{4, "Alias", true},
		{4, "SecondBlock", true},
		{4, "Missing", false},
		{5, "default", false}, // UMD global alias requires interop
		// Bug 1(b): explicit re-exports shadow star exports regardless of statement order.
		{6, "foo", false},
		{7, "foo", false},
		{8, "foo", true},
		{9, "default", false},
		{10, "default", false},
		// Dotted inner namespace members have no simple identifier name upstream;
		// ordinary inner namespaces and sibling exports stay visible.
		{11, "default", false},
		{12, "default", false},
		{13, "default", true},
		{14, "default", true},
		{15, "Foo", false},
		{15, "DottedExport", false},
		{15, "Simple", true},
		{15, "own", true},
	} {
		source := modules.SourceFromSpecifier(noInteropSpecs[tc.index])
		if found, ok := import_utils.HasExport(noInteropCtx, source, tc.name); !ok || found != tc.want {
			t.Errorf("no-interop HasExport(%s, %q) = (%v, %v), want (%v, true)", noInteropSpecs[tc.index].Text(), tc.name, found, ok, tc.want)
		}
		if tc.name == "default" {
			if found, ok := import_utils.HasDefaultExport(noInteropCtx, source); !ok || found != tc.want {
				t.Errorf("no-interop HasDefaultExport(%s) = (%v, %v), want (%v, true)", noInteropSpecs[tc.index].Text(), found, ok, tc.want)
			}
		}
	}

	// Verify ExportMap and export docs agree with HasExport on dotted inner namespaces.
	dottedMap, ok := import_utils.GetExportMap(noInteropCtx, modules.SourceFromSpecifier(noInteropSpecs[15]))
	if !ok || dottedMap == nil {
		t.Fatal("GetExportMap(ns-dotted-inner) returned nil")
	}
	if dottedMap.Has("Foo") || dottedMap.Has("DottedExport") {
		t.Errorf("GetExportMap(ns-dotted-inner) unexpectedly exposed dotted inner namespace: Foo=%v, DottedExport=%v", dottedMap.Has("Foo"), dottedMap.Has("DottedExport"))
	}
	if !dottedMap.Has("Simple") || !dottedMap.Has("own") {
		t.Errorf("GetExportMap(ns-dotted-inner) missing expected members: Simple=%v, own=%v", dottedMap.Has("Simple"), dottedMap.Has("own"))
	}
	if dep := dottedMap.Get("own").Deprecation(noInteropCtx); dep != nil {
		t.Errorf("GetExportMap(ns-dotted-inner).Get(own) inherited deprecation %q from dotted inner namespace", dep.Description)
	}

	// A namespace whose only member is a dotted inner namespace still reports a
	// non-zero Size (matching upstream's `undefined` map entry) while keeping
	// named lookups false and Names() free of synthetic keys.
	for _, tc := range []struct {
		name  string
		index int
	}{
		{"ns-only-dotted.ts", 16},
		{"ns-only-dotted-decl.d.ts", 17},
		{"barrel-only-dotted.ts", 18},
	} {
		source := modules.SourceFromSpecifier(noInteropSpecs[tc.index])
		exports, ok := import_utils.GetExportMap(noInteropCtx, source)
		if !ok || exports == nil {
			t.Fatalf("GetExportMap(%s) returned nil", tc.name)
		}
		if exports.Size() != 1 {
			t.Errorf("GetExportMap(%s).Size() = %d, want 1", tc.name, exports.Size())
		}
		if exports.Has("Foo") || exports.Has("missing") {
			t.Errorf("GetExportMap(%s) matched unexpected names: Foo=%v, missing=%v", tc.name, exports.Has("Foo"), exports.Has("missing"))
		}
		if gotNames := slices.Collect(exports.Names()); len(gotNames) != 0 {
			t.Errorf("GetExportMap(%s).Names() = %v, want empty", tc.name, gotNames)
		}
		if found, ok := import_utils.HasExport(noInteropCtx, source, "Foo"); !ok || found {
			t.Errorf("HasExport(%s, Foo) = (%v, %v), want (false, true)", tc.name, found, ok)
		}
	}

	// UMD global aliases expose members only with explicit esModuleInterop,
	// not inferred Node18/Node20 module interop.
	for _, mod := range []core.ModuleKind{core.ModuleKindNode18, core.ModuleKindNode20} {
		ctx, specs := buildConsumer(&core.CompilerOptions{Module: mod})
		source := modules.SourceFromSpecifier(specs[5])
		if found, ok := import_utils.HasExport(ctx, source, "default"); !ok || found {
			t.Errorf("module=%v HasExport(umd-reexport-default, default) = (%v, %v), want (false, true)", mod, found, ok)
		}
		if found, ok := import_utils.HasDefaultExport(ctx, source); !ok || found {
			t.Errorf("module=%v HasDefaultExport(umd-reexport-default) = (%v, %v), want (false, true)", mod, found, ok)
		}
	}
	explicitInteropCtx, explicitInteropSpecs := buildConsumer(&core.CompilerOptions{
		Module:          core.ModuleKindCommonJS,
		ESModuleInterop: core.TSTrue, //nolint:staticcheck
	})
	umdSource := modules.SourceFromSpecifier(explicitInteropSpecs[5])
	if found, ok := import_utils.HasExport(explicitInteropCtx, umdSource, "default"); !ok || !found {
		t.Errorf("explicit interop HasExport(umd-reexport-default, default) = (%v, %v), want (true, true)", found, ok)
	}
	if found, ok := import_utils.HasDefaultExport(explicitInteropCtx, umdSource); !ok || !found {
		t.Errorf("explicit interop HasDefaultExport(umd-reexport-default) = (%v, %v), want (true, true)", found, ok)
	}
}

func TestExportAssignmentMergedNonAmbientDeclarations(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	files := map[string]string{
		"fn-then-ns.ts": `
function foo() { return 1; }
namespace foo { export const bar = 2; }
export = foo;
`,
		"ns-then-fn.ts": `
namespace foo { export const bar = 2; }
function foo() { return 1; }
export = foo;
`,
		"ns-then-overloads.ts": `
namespace foo { export const bar = 2; }
function foo(x: string): void;
function foo(x: number): void;
function foo(x: any) {}
export = foo;
`,
		"class-and-ns.ts": `
namespace foo { export const bar = 2; }
class foo {}
export = foo;
`,
		"enum-and-ns.ts": `
namespace foo { export const bar = 2; }
enum foo { A }
export = foo;
`,
		"ns-only.ts": `
namespace foo { export const bar = 2; }
export = foo;
`,
		"consumer.ts": `
import a from "./fn-then-ns";
import b from "./ns-then-fn";
import c from "./ns-then-overloads";
import d from "./class-and-ns";
import e from "./enum-and-ns";
import f from "./ns-only";
`,
	}

	overlay := make(map[string]string, len(files))
	for name, code := range files {
		overlay[tspath.ResolvePath(rootDir.Dir, name)] = code
	}
	fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)
	consumerPath := tspath.ResolvePath(rootDir.Dir, "consumer.ts")
	runChecks := func(label string, options *core.CompilerOptions, wants []bool) {
		t.Helper()
		raw, err := hostfs.CreateProgramFromOptions(true, options, []string{consumerPath}, hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatalf("CreateProgramFromOptions(%s): %v", label, err)
		}
		sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(consumerPath))
		ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, lintprogram.NewFromCompiler(raw))

		for i, stmt := range sf.Statements.Nodes {
			spec := stmt.AsImportDeclaration().ModuleSpecifier
			source := modules.SourceFromSpecifier(spec)
			if found, ok := import_utils.HasDefaultExport(ctx, source); !ok || found != wants[i] {
				t.Errorf("%s %s: HasDefaultExport = (%v, %v), want (%v, true)", label, spec.Text(), found, ok, wants[i])
			}
			if found, ok := import_utils.HasExport(ctx, source, "default"); !ok || found != wants[i] {
				t.Errorf("%s %s: HasExport(default) = (%v, %v), want (%v, true)", label, spec.Text(), found, ok, wants[i])
			}
			if exports, ok := import_utils.GetExportMap(ctx, source); !ok || exports.HasDefault() != wants[i] {
				t.Errorf("%s %s: GetExportMap.HasDefault = %v (ok=%v), want %v", label, spec.Text(), exports.HasDefault(), ok, wants[i])
			}
			if found, path := import_utils.FindExport(ctx, source, "default"); found != wants[i] || len(path) == 0 {
				t.Errorf("%s %s: FindExport(default) = (%v, %v), want (%v, nonempty path)", label, spec.Text(), found, path, wants[i])
			}
		}
	}

	// Without synthetic defaults, only bodyless function declarations (ambient
	// declarations / overload signatures), classes, and enums bypass the
	// namespace interop check; runtime function implementations require interop.
	runChecks("no-synthetic", &core.CompilerOptions{
		Module:                       core.ModuleKindCommonJS,
		ESModuleInterop:              core.TSFalse, //nolint:staticcheck
		AllowSyntheticDefaultImports: core.TSFalse, //nolint:staticcheck
	}, []bool{false, false, true, true, true, false})

	runChecks("synthetic", &core.CompilerOptions{
		Module:                       core.ModuleKindCommonJS,
		ESModuleInterop:              core.TSFalse, //nolint:staticcheck
		AllowSyntheticDefaultImports: core.TSTrue,  //nolint:staticcheck
	}, []bool{true, true, true, true, true, true})
}

func TestExportQueriesRespectImportExtensionsAndParsers(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	files := map[string]string{
		"leaf.js":       `export const value = 1;`,
		"cjs-leaf.js":   `module.exports = { real: 1 };`,
		"barrel.ts":     "export const own = 1;\nexport * from \"./leaf.js\";",
		"cjs-barrel.ts": "export const own = 1;\nexport * from \"./cjs-leaf.js\";",
		"facade.ts":     `export { typo as default } from "./barrel";`,
		"cjs-facade.ts": `export { typo as default } from "./cjs-barrel";`,
		"data.json":     `{"a": 1}`,
		"consumer.ts": `
import a from "./leaf.js";
import b from "./barrel";
import c from "./data.json" with { type: "json" };
import d from "./facade";
import e from "./cjs-barrel";
import f from "./cjs-facade";
`,
	}
	overlay := make(map[string]string, len(files))
	for name, code := range files {
		overlay[tspath.ResolvePath(rootDir.Dir, name)] = code
	}
	fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)
	consumerPath := tspath.ResolvePath(rootDir.Dir, "consumer.ts")
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		AllowJs:                      core.TSTrue,
		ResolveJsonModule:            core.TSTrue,
		Module:                       core.ModuleKindESNext,
		ModuleResolution:             core.ModuleResolutionKindBundler,
		ESModuleInterop:              core.TSFalse, //nolint:staticcheck
		AllowSyntheticDefaultImports: core.TSFalse, //nolint:staticcheck
	}, []string{consumerPath}, hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(consumerPath))
	sourceProgram := lintprogram.NewFromCompiler(raw)
	leafSource := modules.SourceFromSpecifier(sf.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
	barrelSource := modules.SourceFromSpecifier(sf.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier)
	jsonSource := modules.SourceFromSpecifier(sf.Statements.Nodes[2].AsImportDeclaration().ModuleSpecifier)
	facadeSource := modules.SourceFromSpecifier(sf.Statements.Nodes[3].AsImportDeclaration().ModuleSpecifier)
	cjsBarrelSource := modules.SourceFromSpecifier(sf.Statements.Nodes[4].AsImportDeclaration().ModuleSpecifier)
	cjsFacadeSource := modules.SourceFromSpecifier(sf.Statements.Nodes[5].AsImportDeclaration().ModuleSpecifier)

	// Warm the unrestricted ModuleIndex first to verify restricted settings do
	// not reuse cached export maps or local exports from unrestricted queries.
	unrestrictedCtx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, sourceProgram)
	if exports, ok := import_utils.GetExportMap(unrestrictedCtx, leafSource); !ok || !exports.Has("value") {
		t.Fatalf("unrestricted GetExportMap(leaf.js) = (%v, %v), want map with value", exports, ok)
	}
	if exports, ok := import_utils.GetExportMap(unrestrictedCtx, barrelSource); !ok || !exports.Has("own") || !exports.Has("value") || len(slices.Collect(exports.Names())) != 2 {
		t.Fatalf("unrestricted GetExportMap(barrel.ts) = (%v, %v), want [own, value]", exports, ok)
	}

	restrictedCtx := lintprogram.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   map[string]interface{}{"import/extensions": []interface{}{".ts"}},
	}, sourceProgram)
	if found, ok := import_utils.HasDefaultExport(restrictedCtx, leafSource); found || ok {
		t.Fatalf("restricted HasDefaultExport(leaf.js) = (%v, %v), want (false, false)", found, ok)
	}
	if found, ok := import_utils.HasExport(restrictedCtx, leafSource, "value"); found || ok {
		t.Fatalf("restricted HasExport(leaf.js, value) = (%v, %v), want (false, false)", found, ok)
	}
	if exports, ok := import_utils.GetExportMap(restrictedCtx, leafSource); exports != nil || ok {
		t.Fatalf("restricted GetExportMap(leaf.js) = (%v, %v), want (nil, false)", exports, ok)
	}
	// An extension-excluded star export (ESM or CommonJS) is skipped for
	// ExportMap.Has/Get and HasExport/HasDefaultExport without hiding missing
	// names in the barrel, while FindExport (hasDeep) stays permissive for import/named.
	for _, tc := range []struct {
		name         string
		barrelSource modules.Source
		facadeSource modules.Source
	}{
		{"esm-star", barrelSource, facadeSource},
		{"cjs-star", cjsBarrelSource, cjsFacadeSource},
	} {
		if exports, ok := import_utils.GetExportMap(restrictedCtx, tc.barrelSource); !ok || !slices.Equal(slices.Collect(exports.Names()), []string{"own"}) || !exports.Has("own") || exports.Has("value") || exports.Has("typo") {
			t.Fatalf("%s restricted GetExportMap = (names=%v, hasOwn=%v, hasValue=%v, hasTypo=%v, ok=%v), want only [own]", tc.name, slices.Collect(exports.Names()), exports.Has("own"), exports.Has("value"), exports.Has("typo"), ok)
		}
		if found, ok := import_utils.HasExport(restrictedCtx, tc.barrelSource, "typo"); !ok || found {
			t.Fatalf("%s restricted HasExport(typo) = (%v, %v), want (false, true)", tc.name, found, ok)
		}
		if found, ok := import_utils.HasDefaultExport(restrictedCtx, tc.facadeSource); !ok || found {
			t.Fatalf("%s restricted HasDefaultExport(facade) = (%v, %v), want (false, true)", tc.name, found, ok)
		}
		if found, path := import_utils.FindExport(restrictedCtx, tc.barrelSource, "value"); !found || len(path) == 0 {
			t.Fatalf("%s restricted FindExport(value) = (%v, %v), want (true, nonempty path)", tc.name, found, path)
		}
	}

	// Extension exclusion must also apply when a resolved path has no parsed
	// SourceFile (link.Target == nil, e.g., allowJs: false).
	t.Run("excluded resolved path without target AST", func(t *testing.T) {
		t.Parallel()
		noJSProgram, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
			AllowJs:                      core.TSFalse,
			Module:                       core.ModuleKindESNext,
			ModuleResolution:             core.ModuleResolutionKindBundler,
			ESModuleInterop:              core.TSFalse, //nolint:staticcheck
			AllowSyntheticDefaultImports: core.TSFalse, //nolint:staticcheck
		}, []string{consumerPath}, hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatalf("CreateProgramFromOptions(allowJs=false): %v", err)
		}
		noJSProg := lintprogram.NewFromCompiler(noJSProgram)
		noJSFile := noJSProg.GetSourceFile(consumerPath)
		noJSLeaf := modules.SourceFromSpecifier(noJSFile.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
		noJSBarrel := modules.SourceFromSpecifier(noJSFile.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier)
		noJSFacade := modules.SourceFromSpecifier(noJSFile.Statements.Nodes[3].AsImportDeclaration().ModuleSpecifier)

		path, target, ok := noJSProg.ResolveModule(noJSFile, noJSLeaf)
		if !ok || path == "" || target != nil {
			t.Fatalf("ResolveModule(leaf.js with allowJs=false) = (%q, %v, %v), want nonempty path, nil target, true", path, target, ok)
		}

		restrictedNoJSCtx := lintprogram.BindContext(rule.RuleContext{
			SourceFile: noJSFile,
			Settings:   map[string]interface{}{"import/extensions": []interface{}{".ts"}},
		}, noJSProg)
		if exports, ok := import_utils.GetExportMap(restrictedNoJSCtx, noJSBarrel); !ok || !slices.Equal(slices.Collect(exports.Names()), []string{"own"}) || exports.Has("typo") {
			t.Fatalf("allowJs=false restricted GetExportMap(barrel) = (names=%v, hasTypo=%v, ok=%v), want only [own]", slices.Collect(exports.Names()), exports.Has("typo"), ok)
		}
		if found, ok := import_utils.HasExport(restrictedNoJSCtx, noJSBarrel, "typo"); !ok || found {
			t.Fatalf("allowJs=false restricted HasExport(barrel, typo) = (%v, %v), want (false, true)", found, ok)
		}
		if found, ok := import_utils.HasDefaultExport(restrictedNoJSCtx, noJSFacade); !ok || found {
			t.Fatalf("allowJs=false restricted HasDefaultExport(facade) = (%v, %v), want (false, true)", found, ok)
		}

		// When the extension is allowed, a missing target AST still leaves the star open.
		unrestrictedNoJSCtx := lintprogram.BindContext(rule.RuleContext{SourceFile: noJSFile}, noJSProg)
		if exports, ok := import_utils.GetExportMap(unrestrictedNoJSCtx, noJSBarrel); !ok || !exports.Has("typo") {
			t.Fatalf("allowJs=false unrestricted GetExportMap(barrel).Has(typo) = %v (ok=%v), want true", exports.Has("typo"), ok)
		}
	})
	// Explicit default-only loader views still succeed even when .json is not in import/extensions.
	if found, ok := import_utils.HasDefaultExport(restrictedCtx, jsonSource); !found || !ok {
		t.Fatalf("restricted HasDefaultExport(data.json with type json) = (%v, %v), want (true, true)", found, ok)
	}
	if exports, ok := import_utils.GetExportMap(restrictedCtx, jsonSource); !ok || !exports.HasDefault() {
		t.Fatalf("restricted GetExportMap(data.json with type json) = (%v, %v), want default-only map", exports, ok)
	}

	// Explicit empty import/extensions excludes everything unless listed in import/parsers.
	emptyCtx := lintprogram.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   map[string]interface{}{"import/extensions": []interface{}{}},
	}, sourceProgram)
	if found, ok := import_utils.HasDefaultExport(emptyCtx, leafSource); found || ok {
		t.Fatalf("empty-extensions HasDefaultExport(leaf.js) = (%v, %v), want (false, false)", found, ok)
	}
	if exports, ok := import_utils.GetExportMap(emptyCtx, barrelSource); exports != nil || ok {
		t.Fatalf("empty-extensions GetExportMap(barrel.ts) = (%v, %v), want (nil, false)", exports, ok)
	}

	// import/parsers augments import/extensions.
	parserCtx := lintprogram.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings: map[string]interface{}{
			"import/extensions": []interface{}{".ts"},
			"import/parsers":    map[string]interface{}{"custom-parser": []interface{}{".js"}},
		},
	}, sourceProgram)
	if found, ok := import_utils.HasDefaultExport(parserCtx, leafSource); found || !ok {
		t.Fatalf("parser-allowed HasDefaultExport(leaf.js) = (%v, %v), want (false, true)", found, ok)
	}
	if found, ok := import_utils.HasExport(parserCtx, leafSource, "value"); !found || !ok {
		t.Fatalf("parser-allowed HasExport(leaf.js, value) = (%v, %v), want (true, true)", found, ok)
	}
	if exports, ok := import_utils.GetExportMap(parserCtx, leafSource); !ok || !exports.Has("value") {
		t.Fatalf("parser-allowed GetExportMap(leaf.js) = (%v, %v), want map with value", exports, ok)
	}
}

func TestExportMapStarDoesNotOverwriteLocalOrExplicitMetadata(t *testing.T) {
	t.Parallel()

	ctx := contextsForFiles(t, map[string]string{
		"entry.ts": `
import * as localBeforeStar from "./local-before-star";
import * as starBeforeLocal from "./star-before-local";
import * as explicitBeforeStar from "./explicit-before-star";
import * as starBeforeExplicit from "./star-before-explicit";
import * as brokenExplicitBeforeStar from "./broken-explicit-before-star";
import * as twoStars from "./two-stars";
import * as brokenStarThenValidStar from "./broken-star-then-valid-star";
import * as brokenStarThenExplicitThenValidStar from "./broken-star-then-explicit-then-valid-star";
`,
		"leaf-a.ts": `export const onlyA = 1;`,
		"leaf-b.ts": `export const onlyB = 1;`,
		"dep-deprecated.ts": `
import * as nsA from "./leaf-a";
/** @deprecated from dep */
export const value = 1;
/** @deprecated other dep */
export const onlyDep = 2;
export { nsA as sub };
`,
		"dep-only-value-sub.ts": `
import * as nsA from "./leaf-a";
/** @deprecated from second star */
export const value = 1;
export { nsA as sub };
`,
		"dep-clean.ts": `
import * as nsB from "./leaf-b";
export const value = 10;
export { nsB as sub };
`,
		"empty-dep.ts": `export const unrelated = 1;`,
		"first-broken-star.ts": `
export { missing as value, missing as sub } from "./empty-dep";
`,
		"local-before-star.ts": `
import * as nsB from "./leaf-b";
export const value = 2;
export { nsB as sub };
export * from "./dep-deprecated";
`,
		"star-before-local.ts": `
import * as nsB from "./leaf-b";
export * from "./dep-deprecated";
export const value = 2;
export { nsB as sub };
`,
		"explicit-before-star.ts": `
export { value, sub } from "./dep-clean";
export * from "./dep-deprecated";
`,
		"star-before-explicit.ts": `
export * from "./dep-deprecated";
export { value, sub } from "./dep-clean";
`,
		"broken-explicit-before-star.ts": `
export { missing as value, missing as sub } from "./empty-dep";
export * from "./dep-deprecated";
`,
		"two-stars.ts": `
export * from "./dep-deprecated";
export * from "./dep-clean";
`,
		"broken-star-then-valid-star.ts": `
export * from "./first-broken-star";
export * from "./dep-only-value-sub";
`,
		"broken-star-then-explicit-then-valid-star.ts": `
export * from "./first-broken-star";
export { missing as value, missing as sub } from "./empty-dep";
export * from "./dep-only-value-sub";
`,
	}, "entry.ts")[0]

	getMap := func(index int) *import_utils.ExportMap {
		t.Helper()
		spec := ctx.SourceFile.Statements.Nodes[index].AsImportDeclaration().ModuleSpecifier
		exports, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(spec))
		if !ok || exports == nil {
			t.Fatalf("GetExportMap(%s) returned nil", spec.Text())
		}
		return exports
	}

	// Local and explicit exports must win over export * regardless of statement order.
	for _, tc := range []struct {
		name  string
		index int
	}{
		{"local-before-star", 0},
		{"star-before-local", 1},
		{"explicit-before-star", 2},
		{"star-before-explicit", 3},
	} {
		exports := getMap(tc.index)
		if dep := exports.Get("value").Deprecation(ctx); dep != nil {
			t.Errorf("%s: value was overwritten with deprecation %q", tc.name, dep.Description)
		}
		if dep := exports.Get("onlyDep").Deprecation(ctx); dep == nil || dep.Description != "other dep" {
			t.Errorf("%s: unshadowed star export lost deprecation: %#v", tc.name, dep)
		}
		sub := exports.Get("sub")
		if sub == nil || sub.Namespace == nil || !sub.Namespace.Has("onlyB") || sub.Namespace.Has("onlyA") {
			t.Errorf("%s: sub namespace metadata was overwritten by star export", tc.name)
		}
	}

	// Missing explicit re-export before export * must keep its unresolved metadata.
	broken := getMap(4)
	if dep := broken.Get("value").Deprecation(ctx); dep != nil {
		t.Errorf("broken-explicit-before-star: missing explicit re-export got star deprecation %q", dep.Description)
	}
	if sub := broken.Get("sub"); sub == nil || sub.Namespace != nil {
		t.Errorf("broken-explicit-before-star: missing explicit re-export got star namespace metadata")
	}

	// Multiple export * statements preserve first-star metadata (matching upstream ExportMap).
	twoStars := getMap(5)
	if dep := twoStars.Get("value").Deprecation(ctx); dep == nil || dep.Description != "from dep" {
		t.Errorf("two-stars: first star deprecation = %#v, want 'from dep'", dep)
	}
	if sub := twoStars.Get("sub"); sub == nil || sub.Namespace == nil || !sub.Namespace.Has("onlyA") || sub.Namespace.Has("onlyB") {
		t.Errorf("two-stars: first star namespace metadata was overwritten by second star")
	}

	// A missing re-export in the first star must let a later star fill in valid
	// metadata, even when the second star introduces no new export names.
	filled := getMap(6)
	if dep := filled.Get("value").Deprecation(ctx); dep == nil || dep.Description != "from second star" {
		t.Errorf("broken-star-then-valid-star: value deprecation = %#v, want 'from second star'", dep)
	}
	if sub := filled.Get("sub"); sub == nil || sub.Namespace == nil || !sub.Namespace.Has("onlyA") {
		t.Errorf("broken-star-then-valid-star: sub namespace metadata was not filled by second star")
	}

	// An explicit re-export in the current barrel remains authoritative even
	// after an earlier missing star export of the same name.
	shadowedAfterBrokenStar := getMap(7)
	if dep := shadowedAfterBrokenStar.Get("value").Deprecation(ctx); dep != nil {
		t.Errorf("broken-star-then-explicit-then-valid-star: explicit re-export got star deprecation %q", dep.Description)
	}
	if sub := shadowedAfterBrokenStar.Get("sub"); sub == nil || sub.Namespace != nil {
		t.Errorf("broken-star-then-explicit-then-valid-star: explicit re-export got star namespace metadata")
	}

	t.Run("excluded explicit re-export stops later star fallback", func(t *testing.T) {
		t.Parallel()
		rootDir := fixtures.GetRootDir()
		overlay := map[string]string{
			tspath.ResolvePath(rootDir.Dir, "excl-fallback.ts"): `/** @deprecated from fallback */
export const old = 2;
`,
			tspath.ResolvePath(rootDir.Dir, "excl-private.js"): `export { old } from "./excl-fallback";`,
			tspath.ResolvePath(rootDir.Dir, "excl-first.ts"):   `export { old } from "./excl-private.js";`,
			tspath.ResolvePath(rootDir.Dir, "excl-mid.ts"):     `export { old } from "./excl-first";`,
			tspath.ResolvePath(rootDir.Dir, "excl-empty.ts"):   `export {};`,
			tspath.ResolvePath(rootDir.Dir, "excl-missing.ts"): `export { missing as old } from "./excl-empty";`,
			tspath.ResolvePath(rootDir.Dir, "excl-last.ts"): `import { old } from "./excl-fallback";
export { old };
`,
			tspath.ResolvePath(rootDir.Dir, "excl-barrel.ts"): `export * from "./excl-first";
export * from "./excl-fallback";
export * from "./excl-last";
`,
			tspath.ResolvePath(rootDir.Dir, "excl-missing-then-excluded.ts"): `export * from "./excl-missing";
export * from "./excl-first";
export * from "./excl-fallback";
`,
			tspath.ResolvePath(rootDir.Dir, "excl-transitive-barrel.ts"): `export * from "./excl-mid";
export * from "./excl-fallback";
`,
			tspath.ResolvePath(rootDir.Dir, "cjs-private.cjs"): `module.exports = require("./excl-fallback");`,
			tspath.ResolvePath(rootDir.Dir, "cjs-first.ts"):    `export { old } from "./cjs-private.cjs";`,
			tspath.ResolvePath(rootDir.Dir, "cjs-barrel.ts"): `export * from "./cjs-first";
export * from "./excl-fallback";
export * from "./excl-last";
`,
			tspath.ResolvePath(rootDir.Dir, "cjs-legacy.cjs"): `exports.real = 1;`,
			tspath.ResolvePath(rootDir.Dir, "cjs-star-barrel.mjs"): `export const own = 1;
export * from "./cjs-legacy.cjs";
`,
			tspath.ResolvePath(rootDir.Dir, "dyn-loader.mjs"): `/**
 * @module loader
 * @deprecated use next
 */
void import("./excl-empty");
`,
			tspath.ResolvePath(rootDir.Dir, "excl-entry.ts"): `import * as barrel from "./excl-barrel";
import * as missingThenExcluded from "./excl-missing-then-excluded";
import * as transitive from "./excl-transitive-barrel";
import * as cjsBarrel from "./cjs-barrel";
import * as cjsDirect from "./cjs-private.cjs";
import * as cjsStarBarrel from "./cjs-star-barrel.mjs";
import * as dynLoader from "./dyn-loader.mjs";
`,
		}
		fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)
		entryPath := tspath.ResolvePath(rootDir.Dir, "excl-entry.ts")
		host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
		raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{AllowJs: core.TSTrue}, []string{entryPath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
		baseCtx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, lintprogram.NewFromCompiler(raw))

		tsOnlyCtx := baseCtx
		tsOnlyCtx.Settings = map[string]any{"import/extensions": []any{".ts"}}
		for i, name := range []string{"excl-barrel", "excl-missing-then-excluded", "excl-transitive-barrel"} {
			spec := sf.Statements.Nodes[i].AsImportDeclaration().ModuleSpecifier
			exports, ok := import_utils.GetExportMap(tsOnlyCtx, modules.SourceFromSpecifier(spec))
			if !ok || exports == nil {
				t.Fatalf("ts-only GetExportMap(%s) returned nil", name)
			}
			if !exports.Has("old") {
				t.Fatalf("ts-only %s missing declared re-export 'old'", name)
			}
			if dep := exports.Get("old").Deprecation(tsOnlyCtx); dep != nil {
				t.Errorf("ts-only %s inherited later star deprecation %q across excluded re-export", name, dep.Description)
			}
		}

		tsAndJSCtx := baseCtx
		tsAndJSCtx.Settings = map[string]any{"import/extensions": []any{".ts", ".js"}}
		spec := sf.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier
		exports, ok := import_utils.GetExportMap(tsAndJSCtx, modules.SourceFromSpecifier(spec))
		if !ok || exports == nil {
			t.Fatal("ts+js GetExportMap(excl-barrel) returned nil")
		}
		if dep := exports.Get("old").Deprecation(tsAndJSCtx); dep == nil || dep.Description != "from fallback" {
			t.Errorf("ts+js excl-barrel deprecation = %#v, want 'from fallback'", dep)
		}

		// CommonJS-only .cjs files have no authored ES module syntax, so
		// GetExportMap returns unavailable and explicit re-exports from them
		// stop later stars even when .cjs is in import/extensions.
		allExtCtx := baseCtx
		allExtCtx.Settings = map[string]any{"import/extensions": []any{".ts", ".js", ".cjs", ".mjs"}}
		cjsDirectSpec := sf.Statements.Nodes[4].AsImportDeclaration().ModuleSpecifier
		if cjsMap, ok := import_utils.GetExportMap(allExtCtx, modules.SourceFromSpecifier(cjsDirectSpec)); ok || cjsMap != nil {
			t.Errorf("GetExportMap(cjs-private.cjs) = (%v, %v), want (nil, false)", cjsMap, ok)
		}
		cjsBarrelSpec := sf.Statements.Nodes[3].AsImportDeclaration().ModuleSpecifier
		cjsBarrel, ok := import_utils.GetExportMap(allExtCtx, modules.SourceFromSpecifier(cjsBarrelSpec))
		if !ok || cjsBarrel == nil {
			t.Fatal("GetExportMap(cjs-barrel) returned nil")
		}
		if !cjsBarrel.Has("old") {
			t.Fatal("cjs-barrel missing declared re-export 'old'")
		}
		if dep := cjsBarrel.Get("old").Deprecation(allExtCtx); dep != nil {
			t.Errorf("cjs-barrel inherited later star deprecation %q across CommonJS re-export", dep.Description)
		}

		// A CommonJS star re-export must not open ExportMap.Has/HasExport to typos,
		// while FindExport (hasDeep) stays permissive for import/named.
		cjsStarSpec := sf.Statements.Nodes[5].AsImportDeclaration().ModuleSpecifier
		cjsStarSource := modules.SourceFromSpecifier(cjsStarSpec)
		cjsStarMap, ok := import_utils.GetExportMap(allExtCtx, cjsStarSource)
		if !ok || cjsStarMap == nil {
			t.Fatal("GetExportMap(cjs-star-barrel.mjs) returned nil")
		}
		if !cjsStarMap.Has("own") || cjsStarMap.Has("typo") || cjsStarMap.Size() != 1 {
			t.Errorf("cjs-star-barrel.mjs map = (own=%v, typo=%v, size=%d), want (true, false, 1)", cjsStarMap.Has("own"), cjsStarMap.Has("typo"), cjsStarMap.Size())
		}
		if found, ok := import_utils.HasExport(allExtCtx, cjsStarSource, "typo"); !ok || found {
			t.Errorf("HasExport(cjs-star-barrel.mjs, typo) = (%v, %v), want (false, true)", found, ok)
		}
		if found, path := import_utils.FindExport(allExtCtx, cjsStarSource, "real"); !found || len(path) == 0 {
			t.Errorf("FindExport(cjs-star-barrel.mjs, real) = (%v, %v), want (true, nonempty)", found, path)
		}

		// A module that only uses runtime dynamic import() builds an empty
		// ExportMap (exposing @module docs and Size()==0) while FindExport
		// keeps import/named's ambiguous-module skip.
		dynLoaderSpec := sf.Statements.Nodes[6].AsImportDeclaration().ModuleSpecifier
		dynLoaderSource := modules.SourceFromSpecifier(dynLoaderSpec)
		dynLoaderMap, ok := import_utils.GetExportMap(allExtCtx, dynLoaderSource)
		if !ok || dynLoaderMap == nil {
			t.Fatal("GetExportMap(dyn-loader.mjs) returned nil")
		}
		if dynLoaderMap.Size() != 0 {
			t.Errorf("dyn-loader.mjs Size() = %d, want 0", dynLoaderMap.Size())
		}
		if dep := dynLoaderMap.Deprecation(allExtCtx); dep == nil || dep.Description != "use next" {
			t.Errorf("dyn-loader.mjs module Deprecation = %#v, want 'use next'", dep)
		}
		if found, path := import_utils.FindExport(allExtCtx, dynLoaderSource, "missing"); !found || path != nil {
			t.Errorf("FindExport(dyn-loader.mjs, missing) = (%v, %v), want (true, nil)", found, path)
		}
	})
}

func TestHasDefaultExportFollowsHostCaseSensitivity(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	consumerPath := tspath.ResolvePath(rootDir.Dir, "case-consumer.ts")
	actualTargetPath := tspath.ResolvePath(rootDir.Dir, "case-target.ts")
	virtualFiles := map[string]string{
		consumerPath:     `import value from "./Case-Target";`,
		actualTargetPath: `export const named = 1;`,
	}

	tests := []struct {
		name        string
		fs          vfs.FS
		wantFound   bool
		wantOK      bool
		wantResolve bool
	}{
		{
			name:        "case-sensitive host leaves mismatched import unresolved",
			fs:          hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), virtualFiles),
			wantFound:   false,
			wantOK:      false,
			wantResolve: false,
		},
		{
			name:        "case-insensitive host resolves then checks exports",
			fs:          newCaseInsensitiveOverlayFS(virtualFiles),
			wantFound:   false,
			wantOK:      true,
			wantResolve: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, specifier := contextForImportWithFS(t, tc.fs, consumerPath)
			resolved := lintprogram.FromContext(&ctx).GetResolvedModuleFromModuleSpecifier(ctx.SourceFile, specifier)
			if (resolved != nil && resolved.ResolvedFileName != "") != tc.wantResolve {
				t.Fatalf("resolved = %#v, want resolved %v", resolved, tc.wantResolve)
			}

			gotFound, gotOK := import_utils.HasDefaultExport(ctx, modules.SourceFromSpecifier(specifier))
			if gotFound != tc.wantFound || gotOK != tc.wantOK {
				t.Fatalf("HasDefaultExport() = (%v, %v), want (%v, %v)", gotFound, gotOK, tc.wantFound, tc.wantOK)
			}
		})
	}
}

type caseInsensitiveOverlayFS struct {
	vfs.FS
	virtualFiles map[string]string
}

func newCaseInsensitiveOverlayFS(virtualFiles map[string]string) vfs.FS {
	base := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), virtualFiles)
	return &caseInsensitiveOverlayFS{
		FS:           base,
		virtualFiles: virtualFiles,
	}
}

func (fsys *caseInsensitiveOverlayFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}

func (fsys *caseInsensitiveOverlayFS) FileExists(path tspath.RootedFilePath) bool {
	if _, ok := fsys.findVirtualPath(path.AsString()); ok {
		return true
	}
	return fsys.FS.FileExists(path)
}

func (fsys *caseInsensitiveOverlayFS) ReadFile(path tspath.RootedFilePath) (contents string, ok bool) {
	if actualPath, ok := fsys.findVirtualPath(path.AsString()); ok {
		return fsys.virtualFiles[actualPath], true
	}
	return fsys.FS.ReadFile(path)
}

func (fsys *caseInsensitiveOverlayFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if actualPath, ok := fsys.findVirtualPath(path.AsString()); ok {
		return fsys.FS.Stat(tspath.RootedPathFromAbsolute(actualPath))
	}
	return fsys.FS.Stat(path)
}

func (fsys *caseInsensitiveOverlayFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if actualPath, ok := fsys.findVirtualPath(path.AsString()); ok {
		return tspath.RootedPathFromAbsolute(actualPath)
	}
	return fsys.FS.Realpath(path)
}

func (fsys *caseInsensitiveOverlayFS) findVirtualPath(path string) (string, bool) {
	for virtualPath := range fsys.virtualFiles {
		if strings.EqualFold(virtualPath, path) {
			return virtualPath, true
		}
	}
	return "", false
}

func contextForImport(t *testing.T, source string) (rule.RuleContext, *ast.Node) {
	ctx, specifier, _ := contextForImportWithCompiler(t, source)
	return ctx, specifier
}

func contextForImportWithCompiler(t *testing.T, source string) (rule.RuleContext, *ast.Node, *compiler.Program) {
	t.Helper()

	rootDir := fixtures.GetRootDir()
	fileName := "file.ts"
	filePath := tspath.ResolvePath(rootDir.Dir, fileName)
	code := `import value from "` + source + `";`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}

	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil || sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) == 0 {
		t.Fatal("test source file was not parsed")
	}
	importDecl := sourceFile.Statements.Nodes[0].AsImportDeclaration()
	if importDecl == nil || importDecl.ModuleSpecifier == nil {
		t.Fatal("test import declaration was not parsed")
	}

	return lintprogram.BindContext(rule.RuleContext{
		SourceFile: sourceFile,
	}, lintprogram.NewFromCompiler(program)), importDecl.ModuleSpecifier, program
}

func contextForImportWithFS(t *testing.T, fs vfs.FS, filePath string) (rule.RuleContext, *ast.Node) {
	t.Helper()

	host := hostfs.CreateCompilerHost(fixtures.GetRootDir().Dir, fs)
	program, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		ESModuleInterop: core.TSFalse, //nolint:staticcheck
		Module:          core.ModuleKindCommonJS,
	}, []string{filePath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	sourceFile := program.GetSourceFile(tspath.ToRootedFilePath(filePath, tspath.RootedDirectoryPathFromAbsolute(fixtures.GetRootDir().Dir)))
	if sourceFile == nil || sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) == 0 {
		t.Fatal("test source file was not parsed")
	}
	importDecl := sourceFile.Statements.Nodes[0].AsImportDeclaration()
	if importDecl == nil || importDecl.ModuleSpecifier == nil {
		t.Fatal("test import declaration was not parsed")
	}

	return lintprogram.BindContext(rule.RuleContext{
		SourceFile: sourceFile,
	}, lintprogram.NewFromCompiler(program)), importDecl.ModuleSpecifier
}

func contextForImportWithCompilerOptions(t *testing.T, source string, options *core.CompilerOptions) (rule.RuleContext, *ast.Node) {
	t.Helper()

	rootDir := fixtures.GetRootDir()
	fileName := "file.ts"
	filePath := tspath.ResolvePath(rootDir.Dir, fileName)
	code := `import value from "` + source + `";`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgramFromOptions(true, options, []string{filePath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil || sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) == 0 {
		t.Fatal("test source file was not parsed")
	}
	importDecl := sourceFile.Statements.Nodes[0].AsImportDeclaration()
	if importDecl == nil || importDecl.ModuleSpecifier == nil {
		t.Fatal("test import declaration was not parsed")
	}

	return lintprogram.BindContext(rule.RuleContext{
		SourceFile: sourceFile,
	}, lintprogram.NewFromCompiler(program)), importDecl.ModuleSpecifier
}
