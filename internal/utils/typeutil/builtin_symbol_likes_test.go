package typeutil

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

func TestIsSymbolFromDefaultLibrary(t *testing.T) {
	rootDir := fixtures.GetRootDir()

	getTypes := func(code string) (*compiler.Program, *ast.Symbol) {
		filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})

		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		c, done := program.GetTypeChecker(t.Context())
		defer done()
		t := c.GetTypeAtLocation(sourceFile.Statements.Nodes[0].AsTypeAliasDeclaration().Name())
		return program, checker.Type_symbol(t)
	}

	runTestForAliasDeclaration := func(code string, expected bool) {
		program, symbol := getTypes(code)
		result := IsSymbolFromDefaultLibrary(lintprogram.NewFromCompiler(program), symbol)
		if result != expected {
			t.Errorf("Expected %v. Actual %v", expected, result)
		}
	}

	t.Run("is symbol from default library", func(t *testing.T) {
		cases := []string{
			"type Test = Array<number>;",
			"type Test = Map<string,number>;",
			"type Test = Promise<void>",
			"type Test = Error",
			"type Test = Object",
		}
		for _, code := range cases {
			t.Run(code, func(t *testing.T) {
				runTestForAliasDeclaration(code, true)
			})
		}
	})

	t.Run("is not symbol from default library", func(t *testing.T) {
		cases := []string{
			// "const test: Array<number> = [1,2,3];",
			"type Test = number;",
			"type Test = { bar: string; };",
		}
		for _, code := range cases {
			t.Run(code, func(t *testing.T) {
				runTestForAliasDeclaration(code, false)
			})
		}
	})
}

func TestAddDefaultLibraryGlobals(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: "export {}; const top = 1; const localOnly = 1;"})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")

	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	globals := map[string]bool{}
	AddDefaultLibraryGlobals(globals, lintprogram.NewFromCompiler(program), typeChecker)

	for _, name := range []string{"Object", "Promise", "top"} {
		if !globals[name] {
			t.Errorf("expected %q to be collected from the active default libraries", name)
		}
	}
	if globals["localOnly"] {
		t.Error("module-local declaration was collected as a default-library global")
	}
}

func TestAddDefaultLibraryTypeGlobalNames(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: "export {}; type NodeListOf = 1; const localOnly = 1;"})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")

	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	typeGlobals := map[string]bool{}
	AddDefaultLibraryTypeGlobalNames(typeGlobals, lintprogram.NewFromCompiler(program), typeChecker)

	for _, name := range []string{"Object", "NodeListOf", "ImportMeta"} {
		if !typeGlobals[name] {
			t.Errorf("expected %q to be collected from the default-library type space", name)
		}
	}
	for _, name := range []string{"top", "document", "localOnly"} {
		if typeGlobals[name] {
			t.Errorf("did not expect value-only/local name %q in the default-library type space", name)
		}
	}
}

func TestIsBuiltinSymbolLike(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface SubFn extends Function {}
class FnClass extends Function {}
declare const fn: Function;
declare const subFn: SubFn;
declare const fnClass: FnClass;
declare const interFn: Function & { tag: string };
declare const unionAllFn: Function | SubFn;
declare const unionMixed: Function | (() => void);
declare const plainFn: () => void;
declare const num: number;
function genericFn<T extends Function, U>(a: T, b: U) {
  return [a, b];
}
{
  type Function = () => void;
  const shadowed: Function = () => {};
  void shadowed;
}
`
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	c, done := program.GetTypeChecker(t.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	if IsBuiltinSymbolLike(lp, c, nil, "Function") {
		t.Fatal("expected nil type not to match IsBuiltinSymbolLike")
	}

	typesByName := map[string]*checker.Type{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		if ast.IsParameterDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	cases := []struct {
		name     string
		expected bool
	}{
		{name: "fn", expected: true},
		{name: "subFn", expected: true},
		{name: "fnClass", expected: true},
		{name: "interFn", expected: true},
		{name: "unionAllFn", expected: true},
		{name: "a", expected: true},
		{name: "b", expected: false},
		{name: "unionMixed", expected: false},
		{name: "plainFn", expected: false},
		{name: "num", expected: false},
		{name: "shadowed", expected: false},
	}

	for _, tc := range cases {
		typ, ok := typesByName[tc.name]
		if !ok {
			t.Fatalf("missing test binding %q", tc.name)
		}
		got := IsBuiltinSymbolLike(lp, c, typ, "Function")
		if got != tc.expected {
			t.Errorf("IsBuiltinSymbolLike(%q, Function) = %v, want %v", tc.name, got, tc.expected)
		}
	}
}
