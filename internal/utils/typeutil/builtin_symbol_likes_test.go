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

func TestBuiltinSymbolLikeSharedBases(t *testing.T) {
	root, resolve, baseFS := fixtureRoot()
	file := resolve("file.ts")
	fs := hostfs.NewOverlayVFS(baseFS, map[string]string{file: `
interface Shared {}
interface Left extends Shared {}
interface Right extends Shared {}
interface Diamond extends Left, Right {}
type Test = Diamond;
`})
	p, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
	assert.NilError(t, err)
	c, done := p.GetTypeChecker(t.Context())
	defer done()
	typ := typeOfTestAlias(t, p, c, file)

	// A miss explores both sides of the diamond, but only visits Shared once.
	visits := 0
	matched := matchesBuiltinType(c, typ, func(*checker.Type) builtinPredicateMatches {
		visits++
		return builtinPredicateMatches_Unknown
	})
	assert.Assert(t, !matched)
	assert.Equal(t, visits, 4)
}

func TestSymbolMayHaveBaseTypes(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface Plain { a: number; }
interface Extending extends Plain { b: string; }
interface Merged { x: number; }
interface Merged extends Plain { y: string; }
class Bare {}
class Sub extends Bare {}
declare const plain: Plain;
declare const extending: Extending;
declare const merged: Merged;
declare const bare: Bare;
declare const sub: Sub;
`
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	c, done := program.GetTypeChecker(t.Context())
	defer done()

	if SymbolMayHaveBaseTypes(nil) {
		t.Fatal("expected nil symbol to return false")
	}

	symbolsByName := map[string]*ast.Symbol{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			symbolsByName[node.Name().Text()] = checker.Type_symbol(c.GetTypeAtLocation(node.Name()))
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
		{name: "plain", expected: false},
		{name: "extending", expected: true},
		{name: "merged", expected: true},
		{name: "bare", expected: true},
		{name: "sub", expected: true},
	}

	for _, tc := range cases {
		sym, ok := symbolsByName[tc.name]
		if !ok || sym == nil {
			t.Fatalf("missing test symbol %q", tc.name)
		}
		if got := SymbolMayHaveBaseTypes(sym); got != tc.expected {
			t.Errorf("SymbolMayHaveBaseTypes(%q) = %v, want %v", tc.name, got, tc.expected)
		}
	}
}

func TestIsPromiseLikeAndMultiNameBuiltin(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface Derived<T> extends Promise<T> {}
class Child extends Promise<string> {}
class GrandChild extends Child {}
interface Effect<A, E, R> { a: A; e: E; r: R; }
class SubError extends Error {}

declare const nativePromise: Promise<number>;
declare const derivedPromise: Derived<number>;
declare const childPromise: Child;
declare const grandChildPromise: GrandChild;
declare const promiseCtor: typeof Promise;
declare const childCtor: typeof Child;
declare const grandChildCtor: typeof GrandChild;
declare const interPromise: Promise<number> & { tag: string };
declare const interDerived: Derived<number> & number;
declare const unionAllPromise: Promise<number> | Derived<string>;
declare const unionNullablePromise: Promise<number> | undefined;
declare const effectVal: Effect<number, string, never>;
declare const numVal: number;
declare const anyVal: any;
declare const unknownVal: unknown;
declare const mapVal: Map<string, number>;
declare const mapOrWeakMap: Map<string, number> | WeakMap<object, number>;
declare const subErr: SubError;

function genericCheck<T extends Promise<number>, U>(constrained: T, unconstrained: U) {
  return [constrained, unconstrained];
}
{
  interface Promise<T> { value: T; }
  const shadowedPromise: Promise<number> = { value: 1 };
  void shadowedPromise;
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

	if IsPromiseLike(lp, c, nil) {
		t.Fatal("expected nil type not to match IsPromiseLike")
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

	promiseCases := []struct {
		name     string
		expected bool
	}{
		{name: "nativePromise", expected: true},
		{name: "derivedPromise", expected: true},
		{name: "childPromise", expected: true},
		{name: "grandChildPromise", expected: true},
		{name: "promiseCtor", expected: false},
		{name: "childCtor", expected: false},
		{name: "grandChildCtor", expected: false},
		{name: "interPromise", expected: true},
		{name: "interDerived", expected: true},
		{name: "unionAllPromise", expected: true},
		{name: "unionNullablePromise", expected: false},
		{name: "constrained", expected: true},
		{name: "unconstrained", expected: false},
		{name: "shadowedPromise", expected: false},
		{name: "effectVal", expected: false},
		{name: "numVal", expected: false},
		{name: "anyVal", expected: false},
		{name: "unknownVal", expected: false},
	}

	for _, tc := range promiseCases {
		typ, ok := typesByName[tc.name]
		if !ok {
			t.Fatalf("missing test binding %q", tc.name)
		}
		if got := IsPromiseLike(lp, c, typ); got != tc.expected {
			t.Errorf("IsPromiseLike(%q) = %v, want %v", tc.name, got, tc.expected)
		}
	}

	if !IsBuiltinSymbolLike(lp, c, typesByName["mapVal"], "Map", "WeakMap") {
		t.Error("expected Map to match IsBuiltinSymbolLike(Map, WeakMap)")
	}
	if !IsBuiltinSymbolLike(lp, c, typesByName["mapOrWeakMap"], "Map", "WeakMap") {
		t.Error("expected Map | WeakMap to match IsBuiltinSymbolLike(Map, WeakMap)")
	}
	if IsBuiltinSymbolLike(lp, c, typesByName["mapOrWeakMap"], "Map") {
		t.Error("expected Map | WeakMap not to match single-name IsBuiltinSymbolLike(Map)")
	}
	if !IsErrorLike(lp, c, typesByName["subErr"]) {
		t.Error("expected SubError to match IsErrorLike")
	}
	if IsErrorLike(lp, c, typesByName["effectVal"]) {
		t.Error("expected Effect not to match IsErrorLike")
	}
}

func TestBuiltinSymbolLikePrimitivesAndClassHierarchyEdgeCases(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface LocalMarker { m: number; }
interface MergedLocal { a: number; }
interface MergedLocal { b: string; }
class BareClass {}
class ImplementsOnly implements PromiseLike<number> {
  then<TResult1 = number, TResult2 = never>(): PromiseLike<TResult1 | TResult2> { return this as any; }
}
class MergedClass {}
interface MergedClass extends Error {}
const ExprSubError = class extends Error {};
type ExprSubErrorInst = InstanceType<typeof ExprSubError>;
type ReadonlyErr = Readonly<Error>;
type NestedReadonlyErr = Readonly<Readonly<Error>>;
type ReadonlyPlain = Readonly<{ a: number }>;

declare const vAny: any;
declare const vUnknown: unknown;
declare const vVoid: void;
declare const vUndefined: undefined;
declare const vNull: null;
declare const vNever: never;
declare const vString: string;
declare const vNumber: number;
declare const vBigInt: bigint;
declare const vSymbol: symbol;
declare const vObject: object;
declare const vBool: boolean;
declare const vTrue: true;
declare const vFalse: false;
declare const vStrLit: "hello";
declare const vNumLit: 42;
declare const vBare: BareClass;
declare const vImpl: ImplementsOnly;
declare const vMergedClass: MergedClass;
declare const vExprSubErr: ExprSubErrorInst;
declare const vMergedLocal: MergedLocal;
declare const vReadonlyErr: ReadonlyErr;
declare const vNestedReadonlyErr: NestedReadonlyErr;
declare const vReadonlyPlain: ReadonlyPlain;
declare const vPromise: Promise<void>;
`
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	c, done := program.GetTypeChecker(t.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	typesByName := map[string]*checker.Type{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	for _, name := range []string{
		"vAny", "vUnknown", "vVoid", "vUndefined", "vNull", "vNever",
		"vString", "vNumber", "vBigInt", "vSymbol", "vObject",
		"vBool", "vTrue", "vFalse", "vStrLit", "vNumLit",
		"vBare", "vImpl", "vMergedLocal",
	} {
		typ := typesByName[name]
		assert.Assert(t, typ != nil, "missing %s", name)
		assert.Equal(t, IsPromiseLike(lp, c, typ), false, "IsPromiseLike(%s)", name)
		assert.Equal(t, IsPromiseConstructorLike(lp, c, typ), false, "IsPromiseConstructorLike(%s)", name)
		assert.Equal(t, IsErrorLike(lp, c, typ), false, "IsErrorLike(%s)", name)
		assert.Equal(t, IsAnyBuiltinSymbolLike(lp, c, typ), false, "IsAnyBuiltinSymbolLike(%s)", name)
	}

	assert.Equal(t, IsErrorLike(lp, c, typesByName["vMergedClass"]), true)
	assert.Equal(t, IsErrorLike(lp, c, typesByName["vExprSubErr"]), true)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["vReadonlyErr"]), true)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["vNestedReadonlyErr"]), true)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["vReadonlyPlain"]), false)
	assert.Equal(t, IsAnyBuiltinSymbolLike(lp, c, typesByName["vPromise"]), true)
	assert.Equal(t, IsAnyBuiltinSymbolLike(lp, c, typesByName["vMergedClass"]), true)
	assert.Equal(t, IsBuiltinSymbolLike(lp, c, typesByName["vPromise"]), false)
	assert.Equal(t, IsSymbolFromDefaultLibrary(lp, checker.Type_symbol(typesByName["vMergedLocal"])), false)
	assert.Equal(t, IsSymbolFromDefaultLibrary(lp, checker.Type_symbol(typesByName["vPromise"])), true)
	assert.Equal(t, IsSymbolFromDefaultLibrary(lp, nil), false)
}

func TestBuiltinSymbolLikeClonedTypeReferenceDoesNotPanic(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "cloned_type_ref.ts")
	tsconfigPath := tspath.ResolvePath(rootDir.Dir, "tsconfig.no-lib-cloned-ref.json")
	code := `
class Base { b = 1; }
class Array<T> extends Base {
  m(x: T) {
    return [x];
  }
}
interface Function {}
interface Object {}
interface Boolean {}
interface Number {}
interface String {}
interface RegExp {}
interface IArguments {}
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		tsconfigPath: `{"compilerOptions":{"noLib":true,"strict":true,"types":[]},"files":["cloned_type_ref.ts"]}`,
		filePath:     code,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.no-lib-cloned-ref.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	c, done := program.GetTypeChecker(t.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	var arrayLiteral *ast.Node
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if node.Kind == ast.KindArrayLiteralExpression {
			arrayLiteral = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			if arrayLiteral == nil {
				walk(child)
			}
			return false
		})
	}
	walk(sourceFile.AsNode())
	assert.Assert(t, arrayLiteral != nil, "expected array literal expression")

	arrType := c.GetTypeAtLocation(arrayLiteral)
	assert.Assert(t, arrType != nil)
	// Confirm this fixture produces the cloned TypeReference shape whose objectFlags
	// include ObjectFlagsClassOrInterface while AsInterfaceType() is nil.
	assert.Assert(t, checker.Type_objectFlags(arrType)&checker.ObjectFlagsReference != 0)
	assert.Assert(t, checker.Type_objectFlags(arrType)&checker.ObjectFlagsClassOrInterface != 0)
	assert.Assert(t, arrType.AsInterfaceType() == nil)

	// Must not panic when resolving base types through declaredTypeForBaseLookup.
	assert.Equal(t, IsBuiltinSymbolLike(lp, c, arrType, "Base"), false)
	assert.Equal(t, IsBuiltinSymbolLike(lp, c, arrType, "Array"), false)
	assert.Equal(t, IsErrorLike(lp, c, arrType), false)
	assert.Equal(t, IsPromiseLike(lp, c, arrType), false)

	// Verify base-type traversal actually reaches both Array and Base via matchesBuiltinType.
	visited := map[string]bool{}
	matched := matchesBuiltinType(c, arrType, func(sub *checker.Type) builtinPredicateMatches {
		if sym := checker.Type_symbol(sub); sym != nil {
			visited[sym.Name()] = true
			if sym.Name() == "Base" {
				return builtinPredicateMatches_True
			}
		}
		return builtinPredicateMatches_Unknown
	})
	assert.Equal(t, matched, true)
	assert.Assert(t, visited["Array"], "expected Array to be visited")
	assert.Assert(t, visited["Base"], "expected Base to be visited through cloned TypeReference")
}

func TestBuiltinSymbolLikeCyclicTypes(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface PlainBase { a: number; }
interface SelfCycle<T extends SelfCycle<T>> extends T {}
interface MultiBranchCycle<T extends MultiBranchCycle<T>> extends PlainBase, T {}
interface CycleWithPromise<T extends CycleWithPromise<T>> extends T, Promise<void> {}
interface UnionCycle<T extends UnionCycle<T> | Promise<void>> extends T {}
interface InterCycle<T extends InterCycle<T> & Error> extends T {}
interface MutualA<T extends MutualB<T>> extends T {}
interface MutualB<U extends MutualA<U>> extends U {}

declare const selfCycle: SelfCycle<any>;
declare const multiCycle: MultiBranchCycle<any>;
declare const cyclePromise: CycleWithPromise<any>;
declare const unionCycle: UnionCycle<any>;
declare const interCycle: InterCycle<any>;
declare const mutualCycle: MutualA<any>;

function selfReadonly<T extends Readonly<T>>(x: T) {
  return Promise.reject(x);
}
function mutualReadonly<T extends Readonly<U>, U extends Readonly<T>>(y: T) {
  return y;
}
function cyclicReadonlyIntersection<T extends Readonly<T>>(z: T & Readonly<Error>) {
  return z;
}
`
	filePath := tspath.ResolvePath(rootDir.Dir, "cyclic_builtin.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)
	c, done := program.GetTypeChecker(t.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	typesByName := map[string]*checker.Type{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if (ast.IsVariableDeclaration(node) || ast.IsParameterDeclaration(node)) &&
			node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	for _, name := range []string{"selfCycle", "multiCycle", "unionCycle", "mutualCycle"} {
		typ := typesByName[name]
		assert.Assert(t, typ != nil, "missing %s", name)
		assert.Equal(t, IsPromiseLike(lp, c, typ), false, "IsPromiseLike(%s)", name)
		assert.Equal(t, IsPromiseConstructorLike(lp, c, typ), false, "IsPromiseConstructorLike(%s)", name)
		assert.Equal(t, IsErrorLike(lp, c, typ), false, "IsErrorLike(%s)", name)
		assert.Equal(t, IsBuiltinSymbolLike(lp, c, typ, "Error", "Promise"), false, "IsBuiltinSymbolLike(%s)", name)
		assert.Equal(t, IsAnyBuiltinSymbolLike(lp, c, typ), false, "IsAnyBuiltinSymbolLike(%s)", name)
		assert.Equal(t, matchesBuiltinType(c, typ, func(*checker.Type) builtinPredicateMatches {
			return builtinPredicateMatches_Unknown
		}), false, "matchesBuiltinType(%s)", name)
	}

	assert.Equal(t, IsPromiseLike(lp, c, typesByName["cyclePromise"]), true)
	assert.Equal(t, IsErrorLike(lp, c, typesByName["cyclePromise"]), false)
	assert.Equal(t, IsErrorLike(lp, c, typesByName["interCycle"]), true)
	assert.Equal(t, IsPromiseLike(lp, c, typesByName["interCycle"]), false)

	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["x"]), false)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["y"]), false)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["z"]), true)
}

func TestBuiltinSymbolLikeSCCMemoInvalidation(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	code := `
interface ErrSccA<T extends ErrSccB<any>> extends T, Error {}
interface ErrSccB<U extends ErrSccA<any>> extends U {}
declare const errSccUnion: ErrSccA<any> | ErrSccB<any>;
function errSccWrap<X extends ErrSccA<any> | ErrSccB<any>>(errWrapped: X) {
  return errWrapped;
}

interface PromSccA<T extends PromSccB<any>> extends T, Promise<void> {}
interface PromSccB<U extends PromSccA<any>> extends U {}
declare const promSccUnion: PromSccA<any> | PromSccB<any>;
function promSccWrap<X extends PromSccA<any> | PromSccB<any>>(promWrapped: X) {
  return promWrapped;
}

function readonlyScc<
  A extends Readonly<B> & Readonly<Error>,
  B extends Readonly<A>,
>(roWrappedUnion: Readonly<A> | Readonly<B>, roDirectUnion: A | B) {
  return [roWrappedUnion, roDirectUnion];
}
`
	filePath := tspath.ResolvePath(rootDir.Dir, "scc_builtin.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)
	c, done := program.GetTypeChecker(t.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	typesByName := map[string]*checker.Type{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if (ast.IsVariableDeclaration(node) || ast.IsParameterDeclaration(node)) &&
			node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	assert.Equal(t, IsErrorLike(lp, c, typesByName["errSccUnion"]), true)
	assert.Equal(t, IsErrorLike(lp, c, typesByName["errWrapped"]), true)

	assert.Equal(t, IsPromiseLike(lp, c, typesByName["promSccUnion"]), true)
	assert.Equal(t, IsPromiseLike(lp, c, typesByName["promWrapped"]), true)
	promisePred := func(sub *checker.Type) builtinPredicateMatches {
		sym := checker.Type_symbol(sub)
		if sym != nil && sym.Name() == "Promise" && IsSymbolFromDefaultLibrary(lp, sym) {
			return builtinPredicateMatches_True
		}
		return builtinPredicateMatches_Unknown
	}
	assert.Equal(t, matchesBuiltinType(c, typesByName["promSccUnion"], promisePred), true)
	assert.Equal(t, matchesBuiltinType(c, typesByName["promWrapped"], promisePred), true)

	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["roWrappedUnion"]), true)
	assert.Equal(t, IsReadonlyErrorLike(lp, c, typesByName["roDirectUnion"]), true)
}

func BenchmarkIsPromiseLike(b *testing.B) {
	rootDir := fixtures.GetRootDir()
	code := `
interface Effect<A, E, R> { a: A; e: E; r: R; }
interface Derived<T> extends Promise<T> {}
declare const effectVal: Effect<number, string, never>;
declare const promiseVal: Promise<number>;
declare const derivedVal: Derived<number>;
`
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(b, err, "couldn't create program")
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	c, done := program.GetTypeChecker(b.Context())
	defer done()
	lp := lintprogram.NewFromCompiler(program)

	typesByName := map[string]*checker.Type{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			typesByName[node.Name().Text()] = c.GetTypeAtLocation(node.Name())
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	for _, name := range []string{"effectVal", "promiseVal", "derivedVal"} {
		typ := typesByName[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = IsPromiseLike(lp, c, typ)
			}
		})
	}
}
