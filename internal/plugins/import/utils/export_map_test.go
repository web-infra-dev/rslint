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
			_, hasLib := exports.Get("Lib")
			_, hasFoo := exports.Get("foo")
			if !ok || hasLib || hasFoo != interop {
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
			_, hasFoo := exports.Get("foo")
			if includeDependency && (!exports.HasDefault() || !hasFoo) {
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
		deep, hasDeep := exportMap.Get("deep")
		if !hasDeep {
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
		b, hasB := exportMap.Get("b")
		if !hasB {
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
		if _, hasAnything := exportMap.Get("anything"); hasAnything {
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
		ambient, hasAmbient := exportMap.Get("ambient")
		if !hasAmbient {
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
		def, hasDef := exportMap.Get("default")
		if !hasDef {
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
		def, hasDef := exportMap.Get("default")
		if !hasDef || def.Namespace == nil || !def.Namespace.Has("a") {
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
		def, hasDef := exportMap.Get("default")
		if !hasDef || def.Namespace == nil || !def.Namespace.Has("a") {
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
		def, hasDef := exportMap.Get("default")
		if !hasDef {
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
		def, hasDef := exportMap.Get("default")
		if !hasDef {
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
		forwarded, hasForwarded := exportMap.Get("forwarded")
		if !hasForwarded || forwarded.Namespace == nil || !forwarded.Namespace.Has("a") {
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
		forwarded, hasForwarded := exportMap.Get("forwardedAgain")
		if !hasForwarded || forwarded.Namespace == nil || !forwarded.Namespace.Has("a") {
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
		forwarded, hasForwarded := exportMap.Get("forwardedLocal")
		if !hasForwarded {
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
