package program

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func parseMemoryWeightTestFile(fileName, text string, isDeclaration bool) *ast.SourceFile {
	rooted := tspath.RootedFilePathFromAbsolute(fileName)
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.CaseSensitive.PathKey(rooted.AsPath()),
	}, text, core.EnsureScriptKindFromFileName(rooted))
	sf.IsDeclarationFile = isDeclaration
	return sf
}

func TestFileSyntaxWeight(t *testing.T) {
	t.Parallel()

	if got := FileSyntaxWeight(nil); got != 0 {
		t.Fatalf("FileSyntaxWeight(nil) = %d, want 0", got)
	}
	sf := parseMemoryWeightTestFile("/repo/src/index.ts", strings.Repeat(" ", 500), false)
	sf.NodeCount = 12
	want := int64(12 + 500/SyntaxTextWeightDivisor)
	if got := FileSyntaxWeight(sf); got != want {
		t.Fatalf("FileSyntaxWeight(sf) = %d, want %d", got, want)
	}
	if got := SumFileSyntaxWeight([]*ast.SourceFile{nil, sf, nil}); got != want {
		t.Fatalf("SumFileSyntaxWeight([nil, sf, nil]) = %d, want %d", got, want)
	}
}

func TestExternalDeclarationWeightEighths(t *testing.T) {
	t.Parallel()

	if got := ExternalDeclarationWeightEighths(nil); got != 0 {
		t.Fatalf("ExternalDeclarationWeightEighths(nil) = %d, want 0", got)
	}

	nonDecl := parseMemoryWeightTestFile("/repo/src/index.ts", "export const x = 1;\n", false)
	if got := ExternalDeclarationWeightEighths(nonDecl); got != SourceFileWeightUnitEighths {
		t.Fatalf("non-declaration weight = %d, want %d", got, SourceFileWeightUnitEighths)
	}

	// Empty declaration file keeps the 1/8-unit metadata floor.
	emptyDecl := parseMemoryWeightTestFile("/repo/node_modules/pkg/empty.d.ts", "", true)
	emptyDecl.NodeCount = 0
	if got := ExternalDeclarationWeightEighths(emptyDecl); got != 1 {
		t.Fatalf("empty .d.ts weight = %d, want 1", got)
	}

	// Negative NodeCount is clamped to 0.
	negNodeDecl := parseMemoryWeightTestFile("/repo/node_modules/pkg/neg.d.ts", "", true)
	negNodeDecl.NodeCount = -500
	if got := ExternalDeclarationWeightEighths(negNodeDecl); got != 1 {
		t.Fatalf("negative NodeCount .d.ts weight = %d, want 1", got)
	}

	// Exact rounding boundaries on syntaxWeight = NodeCount + len(text)/100
	// with declarationSyntaxWeightPerEighth == 500 (half == 250).
	for _, tc := range []struct {
		name      string
		nodeCount int
		textLen   int
		want      int
	}{
		{name: "just below first half-step", nodeCount: 249, textLen: 0, want: 1},
		{name: "exact first half-step rounds up", nodeCount: 250, textLen: 0, want: 2},
		{name: "just below second half-step", nodeCount: 749, textLen: 0, want: 2},
		{name: "exact second half-step rounds up", nodeCount: 750, textLen: 0, want: 3},
		{name: "text length drives syntax weight", nodeCount: 0, textLen: 25_000, want: 2},
		{name: "combined nodes and text cross boundary", nodeCount: 200, textLen: 5_000, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := strings.Repeat(" ", tc.textLen)
			sf := parseMemoryWeightTestFile("/repo/node_modules/pkg/boundary.d.ts", text, true)
			sf.NodeCount = tc.nodeCount
			if got := ExternalDeclarationWeightEighths(sf); got != tc.want {
				t.Fatalf("ExternalDeclarationWeightEighths(nodes=%d, textLen=%d) = %d, want %d", tc.nodeCount, tc.textLen, got, tc.want)
			}
		})
	}
}

func TestSourceFileWeightUnitsFromEighths(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		eighths int
		want    int
	}{
		{eighths: -16, want: 0},
		{eighths: -1, want: 0},
		{eighths: 0, want: 0},
		{eighths: 1, want: 1},
		{eighths: 7, want: 1},
		{eighths: 8, want: 1},
		{eighths: 9, want: 2},
		{eighths: 16, want: 2},
		{eighths: 17, want: 3},
	} {
		if got := SourceFileWeightUnitsFromEighths(tc.eighths); got != tc.want {
			t.Errorf("SourceFileWeightUnitsFromEighths(%d) = %d, want %d", tc.eighths, got, tc.want)
		}
	}
}

func TestWeightedSourceFileUnits(t *testing.T) {
	t.Parallel()

	if got := WeightedSourceFileUnits(nil); got != 0 {
		t.Fatalf("WeightedSourceFileUnits(nil) = %d, want 0", got)
	}
	if got := WeightedSourceFileUnits(&Program{}); got != 0 {
		t.Fatalf("WeightedSourceFileUnits(zero Program) = %d, want 0", got)
	}

	t.Run("first-party only excludes bundled libs", func(t *testing.T) {
		t.Parallel()

		const root = "/weight-first-party-only"
		files := map[string]string{
			tspath.ResolvePath(root, "tsconfig.json"): `{"compilerOptions":{"lib":["es2022"],"module":"ESNext","moduleResolution":"Bundler"},"files":["index.ts","types.d.ts"]}`,
			tspath.ResolvePath(root, "index.ts"):      `export const x = 1;`,
			tspath.ResolvePath(root, "types.d.ts"):    `export interface T { a: number }`,
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		raw, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := NewFromCompiler(raw)
		if len(prog.SourceFiles()) <= 2 {
			t.Fatalf("expected bundled libs in SourceFiles, got %d", len(prog.SourceFiles()))
		}
		if got := WeightedSourceFileUnits(prog); got != 2 {
			t.Fatalf("WeightedSourceFileUnits = %d, want 2 (first-party files only)", got)
		}
	})

	t.Run("first-party plus small external dts and non-declaration external js", func(t *testing.T) {
		t.Parallel()

		const root = "/weight-mixed-external"
		files := map[string]string{
			tspath.ResolvePath(root, "tsconfig.json"): `{
				"compilerOptions": {
					"lib": ["es2022"],
					"allowJs": true,
					"maxNodeModuleJsDepth": 1,
					"module": "ESNext",
					"moduleResolution": "Bundler"
				},
				"files": ["index.ts", "root.d.ts"]
			}`,
			tspath.ResolvePath(root, "index.ts"): `
				import { a } from "ext-pkg/a";
				import { b } from "ext-pkg/b";
				import { c } from "ext-pkg/c";
				import { jsVal } from "ext-js/mod";
				export const total = a + b + c + jsVal;
			`,
			tspath.ResolvePath(root, "root.d.ts"):                         `export declare const rootDecl: string;`,
			tspath.ResolvePath(root, "node_modules/ext-pkg/package.json"): `{"name":"ext-pkg","version":"1.0.0"}`,
			tspath.ResolvePath(root, "node_modules/ext-pkg/a.d.ts"):       `export declare const a: number;`,
			tspath.ResolvePath(root, "node_modules/ext-pkg/b.d.ts"):       `export declare const b: number;`,
			tspath.ResolvePath(root, "node_modules/ext-pkg/c.d.ts"):       `export declare const c: number;`,
			tspath.ResolvePath(root, "node_modules/ext-js/package.json"):  `{"name":"ext-js","version":"1.0.0"}`,
			tspath.ResolvePath(root, "node_modules/ext-js/mod.js"):        `export const jsVal = 42;`,
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		raw, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := NewFromCompiler(raw)
		if got := len(prog.FirstPartySourceFiles()); got != 2 {
			t.Fatalf("len(FirstPartySourceFiles) = %d, want 2", got)
		}
		if got := len(prog.NonDefaultLibrarySourceFiles()); got != 6 {
			t.Fatalf("len(NonDefaultLibrarySourceFiles) = %d, want 6", got)
		}
		extJS := prog.GetSourceFile(tspath.ResolvePath(root, "node_modules/ext-js/mod.js"))
		if extJS == nil || extJS.IsDeclarationFile || !prog.IsSourceFileFromExternalLibrary(extJS) {
			t.Fatalf("expected external non-declaration mod.js, got sf=%v isDecl=%v isExt=%v", extJS, extJS != nil && extJS.IsDeclarationFile, extJS != nil && prog.IsSourceFileFromExternalLibrary(extJS))
		}
		// 2 first-party (16 eighths) + 1 non-declaration external .js (8 eighths)
		// + 3 tiny external .d.ts (3 * 1 eighth = 3 eighths) = 27 eighths -> ceil(27/8) = 4 units.
		if got := WeightedSourceFileUnits(prog); got != 4 {
			t.Fatalf("WeightedSourceFileUnits = %d, want 4", got)
		}
	})

	t.Run("large external dts scales above floor weight", func(t *testing.T) {
		t.Parallel()

		const root = "/weight-large-external-dts"
		var bigDecl strings.Builder
		for i := range 250 {
			fmt.Fprintf(&bigDecl, "export declare const sym_%03d: { a: string; b: number; c: boolean };\n", i)
		}
		files := map[string]string{
			tspath.ResolvePath(root, "tsconfig.json"):                     `{"compilerOptions":{"noLib":true,"module":"ESNext","moduleResolution":"Bundler"},"files":["index.ts"]}`,
			tspath.ResolvePath(root, "index.ts"):                          `import { sym_000 } from "big-pkg"; export const x = sym_000;`,
			tspath.ResolvePath(root, "node_modules/big-pkg/package.json"): `{"name":"big-pkg","types":"./index.d.ts"}`,
			tspath.ResolvePath(root, "node_modules/big-pkg/index.d.ts"):   bigDecl.String(),
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		raw, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := NewFromCompiler(raw)
		extSF := prog.GetSourceFile(tspath.ResolvePath(root, "node_modules/big-pkg/index.d.ts"))
		if extSF == nil {
			t.Fatal("missing external big-pkg/index.d.ts")
		}
		extEighths := ExternalDeclarationWeightEighths(extSF)
		if extEighths <= 2 {
			t.Fatalf("large external .d.ts weight = %d eighths, want > 2", extEighths)
		}
		want := SourceFileWeightUnitsFromEighths(SourceFileWeightUnitEighths + extEighths)
		if got := WeightedSourceFileUnits(prog); got != want {
			t.Fatalf("WeightedSourceFileUnits = %d, want %d (extEighths=%d)", got, want, extEighths)
		}
	})
}
