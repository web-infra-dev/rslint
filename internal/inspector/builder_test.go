package inspector

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestBuilderRecursiveTypesAndSignatures(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "recursive_inspector.ts")
	code := `
interface Box<T> { value: T }
type Tree = { [key: string]: Tree };
type Rec = Rec[];
type Fn = () => Fn;
type Grow<T> = () => Grow<T[]>;
type GrowIdx<T> = { [key: string]: GrowIdx<Box<T>> };
type GrowArr<T> = GrowArr<T[]>[];
type GrowBranch<T> = [GrowBranch<[T, 0]>, GrowBranch<[T, 1]>];
type Pair = [number, number];

declare const tree: Tree;
declare const rec: Rec;
declare const fn: Fn;
declare const grow: Grow<number>;
declare const growIdx: GrowIdx<number>;
declare const growArr: GrowArr<number>;
declare const growBranch: GrowBranch<number>;
declare const pair: Pair;
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatal("missing source file")
	}
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	builder := NewBuilder(typeChecker, sourceFile)

	decls := map[string]*ast.Node{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			decls[node.Name().Text()] = node.Name()
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	t.Run("recursive index signature type", func(t *testing.T) {
		typ := GetTypeAtNode(typeChecker, decls["tree"])
		info := builder.BuildTypeInfo(typ)
		if info == nil || info.Id == 0 {
			t.Fatalf("expected full TypeInfo for Tree, got %+v", info)
		}
		if len(info.IndexInfos) == 0 || info.IndexInfos[0].ValueType == nil {
			t.Fatalf("expected IndexInfos[0].ValueType on Tree, got %+v", info.IndexInfos)
		}
		backEdge := info.IndexInfos[0].ValueType
		if backEdge.Id != 0 || len(backEdge.IndexInfos) != 0 {
			t.Fatalf("expected recursive IndexInfos value to degrade to shallow TypeInfo, got %+v", backEdge)
		}
		if backEdge.TypeString == "" {
			t.Fatalf("expected shallow back-edge TypeInfo to retain TypeString, got %+v", backEdge)
		}
	})

	t.Run("recursive array type", func(t *testing.T) {
		typ := GetTypeAtNode(typeChecker, decls["rec"])
		info := builder.BuildTypeInfo(typ)
		if info == nil || info.Id == 0 {
			t.Fatalf("expected full TypeInfo for Rec, got %+v", info)
		}
		if len(info.TypeArguments) != 1 || info.TypeArguments[0] == nil {
			t.Fatalf("expected TypeArguments[0] on Rec, got %+v", info.TypeArguments)
		}
		backEdge := info.TypeArguments[0]
		if backEdge.Id != 0 || len(backEdge.TypeArguments) != 0 {
			t.Fatalf("expected recursive TypeArguments[0] to degrade to shallow TypeInfo, got %+v", backEdge)
		}
		if backEdge.ObjectFlags == 0 {
			t.Fatalf("expected shallow back-edge TypeInfo to preserve ObjectFlags, got %+v", backEdge)
		}
		if backEdge.Pos != 0 || backEdge.FileName != "" {
			t.Fatalf("expected instantiated recursive array back-edge to omit generic Array<T> declaration Pos/FileName, got pos=%d fileName=%q", backEdge.Pos, backEdge.FileName)
		}
	})

	t.Run("recursive function signature type", func(t *testing.T) {
		typ := GetTypeAtNode(typeChecker, decls["fn"])
		info := builder.BuildTypeInfo(typ)
		if info == nil || info.Id == 0 {
			t.Fatalf("expected full TypeInfo for Fn, got %+v", info)
		}
		if len(info.CallSignatures) != 1 || info.CallSignatures[0] == nil || info.CallSignatures[0].ReturnType == nil {
			t.Fatalf("expected CallSignatures[0].ReturnType on Fn, got %+v", info.CallSignatures)
		}
		backEdge := info.CallSignatures[0].ReturnType
		if backEdge.Id != 0 || len(backEdge.CallSignatures) != 0 {
			t.Fatalf("expected recursive ReturnType to degrade to shallow TypeInfo, got %+v", backEdge)
		}

		// Calling BuildSignatureInfo directly on the recursive signature must also terminate.
		sigs := typeChecker.GetSignaturesOfType(typ, 0)
		if len(sigs) == 0 {
			t.Fatal("expected call signature for Fn")
		}
		sigInfo := builder.BuildSignatureInfo(sigs[0])
		if sigInfo == nil || sigInfo.ReturnType == nil {
			t.Fatalf("expected SignatureInfo with ReturnType, got %+v", sigInfo)
		}
		if len(sigInfo.ReturnType.CallSignatures) != 1 || sigInfo.ReturnType.CallSignatures[0].ReturnType != nil {
			t.Fatalf("expected recursive signature back-edge to degrade to shallow SignatureInfo, got %+v", sigInfo.ReturnType.CallSignatures)
		}
	})

	t.Run("infinitely growing generic types are bounded", func(t *testing.T) {
		for _, name := range []string{"grow", "growIdx", "growArr", "growBranch"} {
			typ := GetTypeAtNode(typeChecker, decls[name])
			info := builder.BuildTypeInfo(typ)
			if info == nil || info.Id == 0 {
				t.Fatalf("expected full top-level TypeInfo for %s, got %+v", name, info)
			}
		}
	})

	t.Run("non-cyclic sibling types keep full info", func(t *testing.T) {
		typ := GetTypeAtNode(typeChecker, decls["pair"])
		info := builder.BuildTypeInfo(typ)
		if info == nil || len(info.TypeArguments) != 2 {
			t.Fatalf("expected tuple TypeInfo with 2 TypeArguments, got %+v", info)
		}
		for i, arg := range info.TypeArguments {
			if arg == nil || arg.Id == 0 || arg.IntrinsicName != "number" {
				t.Fatalf("TypeArguments[%d] = %+v, want full number TypeInfo", i, arg)
			}
		}
	})
}

func TestBuilderCyclicSymbols(t *testing.T) {
	builder := NewBuilder(nil, nil)
	var arena ast.SymbolExtraArena

	t.Run("self-cyclic Members", func(t *testing.T) {
		sym := ast.NewSymbol()
		sym.SetName("SelfMember")
		sym.SetFlags(ast.SymbolFlagsInterface)
		sym.SetMembers(ast.SymbolTableOf("self", sym), &arena)

		info := builder.BuildSymbolInfo(sym)
		if info == nil || info.Id == 0 {
			t.Fatalf("expected full top-level SymbolInfo, got %+v", info)
		}
		if len(info.Members) != 1 || info.Members[0] == nil {
			t.Fatalf("expected one shallow member stub, got %+v", info.Members)
		}
		backEdge := info.Members[0]
		if backEdge.Id != 0 || len(backEdge.Members) != 0 || backEdge.Name != "SelfMember" {
			t.Fatalf("expected cyclic member to degrade to shallow SymbolInfo, got %+v", backEdge)
		}
	})

	t.Run("mutually cyclic Exports", func(t *testing.T) {
		symA := ast.NewSymbol()
		symA.SetName("ModA")
		symA.SetFlags(ast.SymbolFlagsValueModule)

		symB := ast.NewSymbol()
		symB.SetName("ModB")
		symB.SetFlags(ast.SymbolFlagsValueModule)

		symA.SetExports(ast.SymbolTableOf("ModB", symB), &arena)
		symB.SetExports(ast.SymbolTableOf("ModA", symA), &arena)

		info := builder.BuildSymbolInfo(symA)
		if info == nil || info.Id == 0 || len(info.Exports) != 1 {
			t.Fatalf("expected full SymbolInfo for ModA with ModB export, got %+v", info)
		}
		exportB := info.Exports[0]
		if exportB == nil || exportB.Id == 0 || len(exportB.Exports) != 1 {
			t.Fatalf("expected full SymbolInfo for ModB with back-edge export, got %+v", exportB)
		}
		backEdge := exportB.Exports[0]
		if backEdge == nil || backEdge.Id != 0 || len(backEdge.Exports) != 0 || backEdge.Name != "ModA" {
			t.Fatalf("expected cyclic export to degrade to shallow SymbolInfo, got %+v", backEdge)
		}
	})
}

func TestBuilderDepthBoundedTypesAndRefetchSafety(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "depth_bounded_inspector.ts")
	code := `interface Box<T> { value: T }
interface Plain { count: number }
class Cls { value = 1 }
const Merged = 1;
interface Merged { tag: string }
enum Color { Red = "red", Blue = "blue" }
type Box5<T> = Box<Box<Box<Box<Box<T>>>>>;
type Box8<T> = Box<Box<Box<Box<Box<Box<Box<Box<T>>>>>>>>;
type Box10<T> = Box<Box<Box<Box<Box<Box<Box<Box<Box<Box<T>>>>>>>>>>;

declare const nested5: Box5<string>;
declare const nested10: Box10<string>;
declare const deepStr: Box8<string>;
declare const deepLitStr: Box8<"hello">;
declare const deepLitNum: Box8<42>;
declare const deepLitBool: Box8<true>;
declare const deepUnion: Box8<"a" | "b">;
declare const deepPlain: Box8<Plain>;
declare const deepCls: Box8<Cls>;
declare const deepClsCtor: Box8<typeof Cls>;
declare const deepMerged: Box8<Merged>;
declare const deepEnumLit: Box8<Color.Red>;
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatal("missing source file")
	}
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	builder := NewBuilder(typeChecker, sourceFile)

	decls := map[string]*ast.Node{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			decls[node.Name().Text()] = node.Name()
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	followTypeArg0 := func(t *testing.T, info *TypeInfo, steps int) *TypeInfo {
		t.Helper()
		cur := info
		for i := range steps {
			if cur == nil || len(cur.TypeArguments) == 0 || cur.TypeArguments[0] == nil {
				t.Fatalf("missing TypeArguments[0] at step %d: %+v", i, cur)
			}
			cur = cur.TypeArguments[0]
		}
		return cur
	}

	t.Run("Box^5<string> expands cleanly to Box<string> without reverting to Box<T>", func(t *testing.T) {
		info := builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["nested5"]))
		leafBox := followTypeArg0(t, info, 4)
		if leafBox.Id == 0 {
			t.Fatalf("expected full TypeInfo for Box<string> at depth 4, got shallow %+v", leafBox)
		}
		if leafBox.TypeString != "Box<string>" {
			t.Fatalf("TypeString = %q, want %q", leafBox.TypeString, "Box<string>")
		}
		if len(leafBox.TypeArguments) != 1 || leafBox.TypeArguments[0] == nil {
			t.Fatalf("expected TypeArguments[0] = string on Box<string>, got %+v", leafBox.TypeArguments)
		}
		arg := leafBox.TypeArguments[0]
		if arg.Id == 0 || arg.TypeString != "string" || arg.IntrinsicName != "string" {
			t.Fatalf("expected full string TypeArgument, got %+v", arg)
		}
	})

	t.Run("Box^10<string> beyond depth cap omits misleading generic declaration Pos", func(t *testing.T) {
		info := builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["nested10"]))
		truncated := followTypeArg0(t, info, maxInspectDepth)
		if truncated.Id != 0 || len(truncated.TypeArguments) != 0 {
			t.Fatalf("expected truncated TypeInfo at maxInspectDepth=%d, got %+v", maxInspectDepth, truncated)
		}
		if truncated.TypeString != "Box<Box<string>>" {
			t.Fatalf("TypeString = %q, want %q", truncated.TypeString, "Box<Box<string>>")
		}
		if truncated.ObjectFlags == 0 || len(truncated.ObjectFlagNames) == 0 {
			t.Fatalf("expected truncated object type to retain ObjectFlags, got %+v", truncated)
		}
		if truncated.Pos != 0 || truncated.FileName != "" {
			t.Fatalf("expected truncated instantiated Box<Box<string>> to omit declaration Pos/FileName, got pos=%d fileName=%q", truncated.Pos, truncated.FileName)
		}
	})

	t.Run("intrinsics and literals at depth cap keep full scalar details", func(t *testing.T) {
		strLeaf := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepStr"])), maxInspectDepth)
		if strLeaf.Id == 0 || strLeaf.TypeString != "string" || strLeaf.IntrinsicName != "string" || strLeaf.Flags&uint32(checker.TypeFlagsString) == 0 {
			t.Fatalf("expected complete string TypeInfo at depth cap, got %+v", strLeaf)
		}

		litStr := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepLitStr"])), maxInspectDepth)
		if litStr.Id == 0 || litStr.TypeString != `"hello"` || litStr.Value != "hello" || litStr.FreshType == nil || litStr.RegularType == nil {
			t.Fatalf("expected complete string literal TypeInfo at depth cap, got %+v", litStr)
		}

		litNum := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepLitNum"])), maxInspectDepth)
		if litNum.Id == 0 || litNum.TypeString != "42" || litNum.Value == nil || litNum.FreshType == nil || litNum.RegularType == nil {
			t.Fatalf("expected complete numeric literal TypeInfo at depth cap, got %+v", litNum)
		}

		litBool := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepLitBool"])), maxInspectDepth)
		if litBool.Id == 0 || litBool.TypeString != "true" || litBool.Value != true {
			t.Fatalf("expected complete boolean literal TypeInfo at depth cap, got %+v", litBool)
		}
	})

	t.Run("union at depth cap degrades cleanly without bogus Pos", func(t *testing.T) {
		u := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepUnion"])), maxInspectDepth)
		if u.Id != 0 || u.Flags&uint32(checker.TypeFlagsUnion) == 0 || u.Pos != 0 || u.FileName != "" {
			t.Fatalf("expected shallow union TypeInfo without Pos at depth cap, got %+v", u)
		}
		if u.TypeString == "" {
			t.Fatalf("expected union TypeString at depth cap, got %+v", u)
		}
	})

	t.Run("non-generic interface at depth cap round-trips to the same type", func(t *testing.T) {
		shallow := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepPlain"])), maxInspectDepth)
		if shallow.Id != 0 || shallow.TypeString != "Plain" || shallow.ObjectFlags == 0 || shallow.Pos == 0 {
			t.Fatalf("expected shallow Plain TypeInfo with resolvable Pos, got %+v", shallow)
		}
		node := FindNodeAtPosition(sourceFile, shallow.Pos, 0, 0)
		fetched := builder.BuildTypeInfo(GetTypeAtNode(typeChecker, node))
		if fetched == nil || fetched.Id == 0 || fetched.TypeString != "Plain" || len(fetched.Properties) != 1 {
			t.Fatalf("expected round-trip fetch to return full Plain TypeInfo, got %+v", fetched)
		}
	})

	t.Run("class instance and constructor at depth cap enforce refetch identity", func(t *testing.T) {
		clsInst := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepCls"])), maxInspectDepth)
		if clsInst.Id != 0 || clsInst.TypeString != "Cls" || clsInst.ObjectFlags == 0 {
			t.Fatalf("expected shallow Cls TypeInfo with ObjectFlags, got %+v", clsInst)
		}
		if clsInst.Pos != 0 {
			node := FindNodeAtPosition(sourceFile, clsInst.Pos, 0, 0)
			fetched := builder.BuildTypeInfo(GetTypeAtNode(typeChecker, node))
			if fetched == nil || fetched.TypeString != "Cls" {
				t.Fatalf("expected Cls Pos=%d to round-trip to Cls, got %+v", clsInst.Pos, fetched)
			}
		}

		clsCtor := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepClsCtor"])), maxInspectDepth)
		if clsCtor.Id != 0 || clsCtor.TypeString != "typeof Cls" || clsCtor.ObjectFlags == 0 {
			t.Fatalf("expected shallow typeof Cls TypeInfo with ObjectFlags, got %+v", clsCtor)
		}
		if clsCtor.Pos != 0 {
			t.Fatalf("expected typeof Cls to omit Pos (which resolves to instance Cls), got pos=%d", clsCtor.Pos)
		}

		merged := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepMerged"])), maxInspectDepth)
		if merged.Id != 0 || merged.TypeString != "Merged" || merged.ObjectFlags == 0 {
			t.Fatalf("expected shallow Merged TypeInfo with ObjectFlags, got %+v", merged)
		}
		if merged.Pos != 0 {
			t.Fatalf("expected declaration-merged interface Merged to omit Pos (which resolves to const Merged: 1), got pos=%d", merged.Pos)
		}
	})

	t.Run("enum literal at depth cap retains Value and safe Pos", func(t *testing.T) {
		shallow := followTypeArg0(t, builder.BuildTypeInfo(GetTypeAtNode(typeChecker, decls["deepEnumLit"])), maxInspectDepth)
		if shallow.Id != 0 || shallow.Value != "red" || shallow.FreshType == nil || shallow.RegularType == nil {
			t.Fatalf("expected shallow Color.Red TypeInfo with Value and fresh/regular twins, got %+v", shallow)
		}
		if shallow.Pos != 0 {
			node := FindNodeAtPosition(sourceFile, shallow.Pos, 0, 0)
			fetched := builder.BuildTypeInfo(GetTypeAtNode(typeChecker, node))
			if fetched == nil || fetched.Id == 0 || fetched.Value != "red" || fetched.TypeString != shallow.TypeString {
				t.Fatalf("expected round-trip fetch to return matching Color.Red TypeInfo, got %+v", fetched)
			}
		}
	})
}

func TestBuilderDirectChildrenReservedWithinVisitBudget(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "direct_children_budget_inspector.ts")
	code := `
interface NamedResult { a: string }
type Point = [number, number];
type Triangle = [Point, Point, Point];
type GrowBranch<T> = [GrowBranch<[T, 0]>, GrowBranch<[T, 1]>];

declare const triangles: [Triangle[], { a: string }];
declare const trianglesFlipped: [{ a: string }, Triangle[]];
declare const unionOrder1: Triangle[] | { a: string };
declare const unionOrder2: { a: string } | Triangle[];
declare const interOrder1: Triangle[] & { a: string };
declare const interOrder2: { a: string } & Triangle[];
declare const overloaded: { (): Triangle[]; (x: number): { a: string } };
declare const pick: { (): Triangle[]; <T>(x: T): { a: T } };
declare const flipped: { <T>(x: T): { a: T }; (): Triangle[] };
declare const pickNamed: { (): Triangle[]; <T>(x: T): NamedResult };
declare const flippedNamed: { <T>(x: T): NamedResult; (): Triangle[] };
declare const ctorPick: { new (): Triangle[]; new <T>(x: T): { a: T } };
declare const ctorFlipped: { new <T>(x: T): { a: T }; new (): Triangle[] };
declare const predPick: { (): Triangle[]; <T>(x: unknown): x is { a: T } };
declare const predFlipped: { <T>(x: unknown): x is { a: T }; (): Triangle[] };
declare const manyOverloads: {
  <T>(x: T, k: 0): { a: T };
  <T>(x: T, k: 1): { a: T };
  <T>(x: T, k: 2): { a: T };
  <T>(x: T, k: 3): { a: T };
  <T>(x: T, k: 4): { a: T };
  <T>(x: T, k: 5): { a: T };
  <T>(x: T, k: 6): { a: T };
  <T>(x: T, k: 7): { a: T };
  <T>(x: T, k: 8): { a: T };
  <T>(x: T, k: 9): { a: T };
  <T>(x: T, k: 10): { a: T };
  <T>(x: T, k: 11): { a: T };
  <T>(x: T, k: 12): { a: T };
  <T>(x: T, k: 13): { a: T };
  <T>(x: T, k: 14): { a: T };
  <T>(x: T, k: 15): { a: T };
  <T>(x: T, k: 16): { a: T };
  <T>(x: T, k: 17): { a: T };
  <T>(x: T, k: 18): { a: T };
  <T>(x: T, k: 19): { a: T };
  <T>(x: T, k: 20): { a: T };
  <T>(x: T, k: 21): { a: T };
  <T>(x: T, k: 22): { a: T };
  <T>(x: T, k: 23): { a: T };
  <T>(x: T, k: 24): { a: T };
  <T>(x: T, k: 25): { a: T };
  <T>(x: T, k: 26): { a: T };
  <T>(x: T, k: 27): { a: T };
  <T>(x: T, k: 28): { a: T };
  <T>(x: T, k: 29): { a: T };
  <T>(x: T, k: 30): { a: T };
  <T>(x: T, k: 31): { a: T };
  <T>(x: T, k: 32): { a: T };
  <T>(x: T, k: 33): { a: T };
  <T>(x: T, k: 34): { a: T };
  <T>(x: T, k: 35): { a: T };
};
declare const growBranch: GrowBranch<number>;
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatal("missing source file")
	}
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	builder := NewBuilder(typeChecker, sourceFile)

	decls := map[string]*ast.Node{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			decls[node.Name().Text()] = node.Name()
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sourceFile.AsNode())

	assertObjectWithPropA := func(t *testing.T, label string, info *TypeInfo) {
		t.Helper()
		if info == nil || info.Id == 0 {
			t.Fatalf("%s: expected full TypeInfo with non-zero Id, got %+v", label, info)
		}
		if len(info.Properties) != 1 || info.Properties[0] == nil || info.Properties[0].Name != "a" || info.Properties[0].Id == 0 || info.Properties[0].Pos == 0 {
			t.Fatalf("%s: expected full property 'a' with non-zero Id and Pos, got %+v", label, info.Properties)
		}
	}

	splitGenericAndArraySigs := func(t *testing.T, label string, sigs []*SignatureInfo) (genSig, arrSig *SignatureInfo) {
		t.Helper()
		if len(sigs) != 2 {
			t.Fatalf("%s: expected 2 signatures, got %+v", label, sigs)
		}
		for _, sig := range sigs {
			if sig == nil {
				t.Fatalf("%s: nil signature in %+v", label, sigs)
			}
			if len(sig.TypeParameters) == 1 {
				genSig = sig
			} else {
				arrSig = sig
			}
		}
		if genSig == nil || arrSig == nil {
			t.Fatalf("%s: expected one generic and one non-generic signature, got %+v", label, sigs)
		}
		if genSig.TypeParameters[0] == nil || genSig.TypeParameters[0].Id == 0 || genSig.TypeParameters[0].Pos == 0 {
			t.Fatalf("%s: expected full generic TypeParameter with non-zero Id and Pos, got %+v", label, genSig.TypeParameters)
		}
		if arrSig.ReturnType == nil || arrSig.ReturnType.Id == 0 {
			t.Fatalf("%s: expected full array ReturnType with non-zero Id, got %+v", label, arrSig.ReturnType)
		}
		return genSig, arrSig
	}

	buildAndCheckBudget := func(t *testing.T, name string) *TypeInfo {
		t.Helper()
		state := &inspectState{}
		info := builder.buildTypeInfo(GetTypeAtNode(typeChecker, decls[name]), state, maxInspectDepth)
		if state.reserved != 0 {
			t.Fatalf("%s: expected state.reserved == 0 after traversal, got %d", name, state.reserved)
		}
		if state.typeVisits > maxInspectTypes {
			t.Fatalf("%s: expected state.typeVisits <= %d, got %d", name, maxInspectTypes, state.typeVisits)
		}
		return info
	}

	t.Run("tuple sibling order preserves object properties", func(t *testing.T) {
		triangles := buildAndCheckBudget(t, "triangles")
		if len(triangles.TypeArguments) != 2 {
			t.Fatalf("triangles: expected 2 TypeArguments, got %+v", triangles.TypeArguments)
		}
		assertObjectWithPropA(t, "triangles.TypeArguments[1]", triangles.TypeArguments[1])

		flipped := buildAndCheckBudget(t, "trianglesFlipped")
		if len(flipped.TypeArguments) != 2 {
			t.Fatalf("trianglesFlipped: expected 2 TypeArguments, got %+v", flipped.TypeArguments)
		}
		assertObjectWithPropA(t, "trianglesFlipped.TypeArguments[0]", flipped.TypeArguments[0])
	})

	t.Run("union and intersection sibling orders preserve object properties", func(t *testing.T) {
		for _, name := range []string{"unionOrder1", "unionOrder2", "interOrder1", "interOrder2"} {
			info := buildAndCheckBudget(t, name)
			var objMember *TypeInfo
			for _, member := range info.Types {
				if member != nil && member.TypeString == "{ a: string; }" {
					objMember = member
					break
				}
			}
			assertObjectWithPropA(t, name, objMember)
		}
	})

	t.Run("overloaded call signature preserves later return type", func(t *testing.T) {
		info := buildAndCheckBudget(t, "overloaded")
		if len(info.CallSignatures) != 2 || info.CallSignatures[1] == nil {
			t.Fatalf("overloaded: expected 2 CallSignatures, got %+v", info.CallSignatures)
		}
		assertObjectWithPropA(t, "overloaded.CallSignatures[1].ReturnType", info.CallSignatures[1].ReturnType)
	})

	t.Run("generic call signature overload order preserves return type properties", func(t *testing.T) {
		pickInfo := buildAndCheckBudget(t, "pick")
		flippedInfo := buildAndCheckBudget(t, "flipped")
		pickGen, _ := splitGenericAndArraySigs(t, "pick", pickInfo.CallSignatures)
		flippedGen, _ := splitGenericAndArraySigs(t, "flipped", flippedInfo.CallSignatures)
		assertObjectWithPropA(t, "pick.generic.ReturnType", pickGen.ReturnType)
		assertObjectWithPropA(t, "flipped.generic.ReturnType", flippedGen.ReturnType)
		if pickGen.ReturnType.Pos != flippedGen.ReturnType.Pos {
			t.Fatalf("expected matching ReturnType.Pos across overload orders, got pick=%d flipped=%d", pickGen.ReturnType.Pos, flippedGen.ReturnType.Pos)
		}

		pickNamedInfo := buildAndCheckBudget(t, "pickNamed")
		flippedNamedInfo := buildAndCheckBudget(t, "flippedNamed")
		pickNamedGen, _ := splitGenericAndArraySigs(t, "pickNamed", pickNamedInfo.CallSignatures)
		flippedNamedGen, _ := splitGenericAndArraySigs(t, "flippedNamed", flippedNamedInfo.CallSignatures)
		assertObjectWithPropA(t, "pickNamed.generic.ReturnType", pickNamedGen.ReturnType)
		assertObjectWithPropA(t, "flippedNamed.generic.ReturnType", flippedNamedGen.ReturnType)
		if pickNamedGen.ReturnType.Pos == 0 || pickNamedGen.ReturnType.Pos != flippedNamedGen.ReturnType.Pos {
			t.Fatalf("expected non-zero matching NamedResult ReturnType.Pos across overload orders, got pick=%d flipped=%d", pickNamedGen.ReturnType.Pos, flippedNamedGen.ReturnType.Pos)
		}
	})

	t.Run("generic construct signature overload order preserves return type properties", func(t *testing.T) {
		for _, name := range []string{"ctorPick", "ctorFlipped"} {
			info := buildAndCheckBudget(t, name)
			genSig, _ := splitGenericAndArraySigs(t, name, info.ConstructSignatures)
			assertObjectWithPropA(t, name+".generic.ReturnType", genSig.ReturnType)
		}
	})

	t.Run("generic type predicate signature overload order preserves predicate type properties", func(t *testing.T) {
		for _, name := range []string{"predPick", "predFlipped"} {
			info := buildAndCheckBudget(t, name)
			genSig, _ := splitGenericAndArraySigs(t, name, info.CallSignatures)
			if genSig.TypePredicate == nil {
				t.Fatalf("%s: expected TypePredicate on generic overload, got %+v", name, genSig)
			}
			assertObjectWithPropA(t, name+".generic.TypePredicate.Type", genSig.TypePredicate.Type)
		}
	})

	t.Run("many generic overloads respect visit budget without negative reservations", func(t *testing.T) {
		info := buildAndCheckBudget(t, "manyOverloads")
		if info == nil || info.Id == 0 || len(info.CallSignatures) != 36 {
			t.Fatalf("manyOverloads: expected 36 CallSignatures, got %+v", info)
		}
		// 1 visit for root + 31 generic overloads * 2 visits (T and { a: T }) = 63 visits,
		// plus T of overload 32 = 64 visits total.
		for i := range 31 {
			sig := info.CallSignatures[i]
			if sig == nil || len(sig.TypeParameters) != 1 || sig.TypeParameters[0] == nil || sig.TypeParameters[0].Id == 0 {
				t.Fatalf("manyOverloads.CallSignatures[%d]: expected full TypeParameter, got %+v", i, sig)
			}
			assertObjectWithPropA(t, "manyOverloads.CallSignatures.ReturnType", sig.ReturnType)
		}
	})

	t.Run("exponentially branching generic remains strictly bounded", func(t *testing.T) {
		info := buildAndCheckBudget(t, "growBranch")
		if info == nil || info.Id == 0 || len(info.TypeArguments) != 2 {
			t.Fatalf("growBranch: expected full root tuple with 2 TypeArguments, got %+v", info)
		}
		for i, arg := range info.TypeArguments {
			if arg == nil || arg.Id == 0 {
				t.Fatalf("growBranch.TypeArguments[%d]: expected reserved direct child to have full TypeInfo, got %+v", i, arg)
			}
		}
	})
}

func TestBuilderFlowCrossFileAndBoundedTraversal(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	shortPath := tspath.ResolvePath(rootDir.Dir, "flow_short.ts")
	longPath := tspath.ResolvePath(rootDir.Dir, "flow_long.ts")
	shortCode := `const s = 1;`
	// Place the inspected function far past len(shortCode) so reading from the
	// wrong SourceFile would slice out of bounds and panic.
	longCode := strings.Repeat("// padding line for cross-file offset separation\n", 10) + `
export function check(x: string | number) {
  let y = x;
  if (typeof y === "string") {
    return y.length;
  }
  return y;
}
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		shortPath: shortCode,
		longPath:  longCode,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	shortSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(shortPath))
	longSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(longPath))
	if shortSF == nil || longSF == nil {
		t.Fatalf("missing source files: short=%v long=%v", shortSF != nil, longSF != nil)
	}
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	var targetFlow *ast.FlowNode
	var walk func(*ast.Node)
	walk = func(node *ast.Node) {
		if targetFlow != nil {
			return
		}
		if ast.IsIdentifier(node) && node.Text() == "y" && node.Parent != nil && ast.IsReturnStatement(node.Parent) {
			targetFlow = GetFlowNodeOfNode(node)
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(longSF.AsNode())
	if targetFlow == nil {
		t.Fatal("failed to locate flow node in flow_long.ts")
	}

	t.Run("cross-file flow node reads text from its own SourceFile without panicking", func(t *testing.T) {
		builder := NewBuilder(typeChecker, shortSF)
		info := builder.BuildFlowInfo(targetFlow)
		if info == nil || info.Graph == nil || len(info.Graph.Nodes) == 0 {
			t.Fatalf("expected non-empty FlowInfo and FlowGraph, got %+v", info)
		}
		foundText := false
		for _, n := range info.Graph.Nodes {
			if strings.Contains(n.NodeText, "typeof y") || strings.Contains(n.NodeText, "y = x") {
				foundText = true
				break
			}
		}
		if !foundText {
			t.Fatalf("expected FlowGraph nodes to extract source text from flow_long.ts, got %+v", info.Graph.Nodes)
		}
	})

	t.Run("nil builder SourceFile still extracts text from flow node SourceFile", func(t *testing.T) {
		builder := NewBuilder(nil, nil)
		graph := builder.BuildFlowGraph(targetFlow)
		if graph == nil || len(graph.Nodes) == 0 {
			t.Fatalf("expected non-empty FlowGraph with nil builder SourceFile, got %+v", graph)
		}
	})

	t.Run("cyclic flow graph terminates cleanly in BuildFlowInfoWithDepth and BuildFlowGraph", func(t *testing.T) {
		builder := NewBuilder(nil, nil)
		a := &ast.FlowNode{Flags: ast.FlowFlagsBranchLabel}
		b := &ast.FlowNode{Flags: ast.FlowFlagsAssignment, Antecedent: a}
		a.Antecedent = b

		info := builder.BuildFlowInfoWithDepth(a, 10000)
		if info == nil || info.Antecedent == nil || info.Antecedent.Antecedent == nil {
			t.Fatalf("expected cycle to expand a -> b -> a(leaf), got %+v", info)
		}
		if info.Antecedent.Antecedent.Antecedent != nil {
			t.Fatalf("expected cycle back-edge to stop at leaf FlowInfo, got %+v", info.Antecedent.Antecedent)
		}

		graph := builder.BuildFlowGraph(a)
		if graph == nil || len(graph.Nodes) != 2 || len(graph.Edges) != 2 || graph.Truncated {
			t.Fatalf("expected 2 nodes, 2 edges, Truncated=false for 2-node cycle, got %+v", graph)
		}
	})

	assertFlowGraphConnected := func(t *testing.T, graph *FlowGraph, startID uint64) {
		t.Helper()
		nodeIDs := make(map[uint64]struct{}, len(graph.Nodes))
		for _, n := range graph.Nodes {
			nodeIDs[n.Id] = struct{}{}
		}
		if _, ok := nodeIDs[startID]; !ok {
			t.Fatalf("start node %d missing from graph.Nodes", startID)
		}
		// Build reverse adjacency (To -> From) to verify every node reaches startID.
		reverseAdj := make(map[uint64][]uint64, len(graph.Nodes))
		for _, e := range graph.Edges {
			if _, ok := nodeIDs[e.From]; !ok {
				t.Fatalf("dangling edge.From %d not in Nodes", e.From)
			}
			if _, ok := nodeIDs[e.To]; !ok {
				t.Fatalf("dangling edge.To %d not in Nodes", e.To)
			}
			reverseAdj[e.To] = append(reverseAdj[e.To], e.From)
		}
		reachable := map[uint64]struct{}{startID: {}}
		q := []uint64{startID}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			for _, prev := range reverseAdj[cur] {
				if _, seen := reachable[prev]; !seen {
					reachable[prev] = struct{}{}
					q = append(q, prev)
				}
			}
		}
		if len(reachable) != len(graph.Nodes) {
			t.Fatalf("found %d disconnected/isolated flow nodes (reachable=%d, total=%d)", len(graph.Nodes)-len(reachable), len(reachable), len(graph.Nodes))
		}
	}

	t.Run("exact node and edge limits report Truncated=false and +1 reports Truncated=true", func(t *testing.T) {
		builder := NewBuilder(nil, nil)

		// Exact node limit: 512 nodes (511 edges) must NOT be marked truncated.
		exactNodesHead := &ast.FlowNode{Flags: ast.FlowFlagsStart}
		for range maxFlowGraphNodes - 1 {
			exactNodesHead = &ast.FlowNode{Flags: ast.FlowFlagsAssignment, Antecedent: exactNodesHead}
		}
		exactNodesGraph := builder.BuildFlowGraph(exactNodesHead)
		if len(exactNodesGraph.Nodes) != maxFlowGraphNodes || exactNodesGraph.Truncated {
			t.Fatalf("exact node limit: len(Nodes)=%d Truncated=%v, want %d false", len(exactNodesGraph.Nodes), exactNodesGraph.Truncated, maxFlowGraphNodes)
		}
		assertFlowGraphConnected(t, exactNodesGraph, flowNodeId(exactNodesHead))

		// One node past limit: must cap at maxFlowGraphNodes and mark Truncated=true.
		overNodesHead := &ast.FlowNode{Flags: ast.FlowFlagsAssignment, Antecedent: exactNodesHead}
		overNodesGraph := builder.BuildFlowGraph(overNodesHead)
		if len(overNodesGraph.Nodes) != maxFlowGraphNodes || !overNodesGraph.Truncated {
			t.Fatalf("over node limit: len(Nodes)=%d Truncated=%v, want %d true", len(overNodesGraph.Nodes), overNodesGraph.Truncated, maxFlowGraphNodes)
		}
		assertFlowGraphConnected(t, overNodesGraph, flowNodeId(overNodesHead))

		// Exact edge limit: root -> 32 layer1 nodes, each -> 63 layer2 nodes
		// => 32 + 32*63 = 2048 edges, 1 + 32 + 63 = 96 nodes (< maxFlowGraphNodes).
		buildBipartite := func(l1Count, l2Count, extraL2OnFirst int) *ast.FlowNode {
			l2 := make([]*ast.FlowNode, l2Count+extraL2OnFirst)
			for i := range l2 {
				l2[i] = &ast.FlowNode{Flags: ast.FlowFlagsStart}
			}
			var rootList *ast.FlowList
			for i := range l1Count {
				var list *ast.FlowList
				limit := l2Count
				if i == 0 {
					limit += extraL2OnFirst
				}
				for j := range limit {
					list = &ast.FlowList{Flow: l2[j], Next: list}
				}
				node := &ast.FlowNode{Flags: ast.FlowFlagsBranchLabel, Antecedents: list}
				rootList = &ast.FlowList{Flow: node, Next: rootList}
			}
			return &ast.FlowNode{Flags: ast.FlowFlagsBranchLabel, Antecedents: rootList}
		}

		exactEdgesRoot := buildBipartite(32, 63, 0)
		exactEdgesGraph := builder.BuildFlowGraph(exactEdgesRoot)
		if len(exactEdgesGraph.Edges) != maxFlowGraphEdges || exactEdgesGraph.Truncated {
			t.Fatalf("exact edge limit: len(Edges)=%d Truncated=%v, want %d false", len(exactEdgesGraph.Edges), exactEdgesGraph.Truncated, maxFlowGraphEdges)
		}
		assertFlowGraphConnected(t, exactEdgesGraph, flowNodeId(exactEdgesRoot))

		// One edge past limit (with < maxFlowGraphNodes nodes): must cap edges,
		// mark Truncated=true, and admit NO isolated nodes.
		overEdgesRoot := buildBipartite(32, 63, 1)
		overEdgesGraph := builder.BuildFlowGraph(overEdgesRoot)
		if len(overEdgesGraph.Edges) != maxFlowGraphEdges || !overEdgesGraph.Truncated {
			t.Fatalf("over edge limit: len(Edges)=%d Truncated=%v, want %d true", len(overEdgesGraph.Edges), overEdgesGraph.Truncated, maxFlowGraphEdges)
		}
		assertFlowGraphConnected(t, overEdgesGraph, flowNodeId(overEdgesRoot))
	})

	t.Run("50 nested labeled blocks with breaks produce a fully connected bounded graph", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("export function nestedLabeledBreaks(c: number) {\n  let x = 0;\n")
		const blocks = 50
		for i := range blocks {
			fmt.Fprintf(&sb, "L%d: {\n", i)
		}
		for i := range blocks {
			fmt.Fprintf(&sb, "  if (c === %d) { x = %d; break L%d; }\n", i, i, i)
		}
		for i := blocks - 1; i >= 0; i-- {
			sb.WriteString("}\n")
			if i > 0 {
				fmt.Fprintf(&sb, "if (c === %d) { x = %d; break L0; }\n", blocks+i, blocks+i)
			}
		}
		sb.WriteString("  return x;\n}\n")

		nestedPath := tspath.ResolvePath(rootDir.Dir, "flow_nested_breaks.ts")
		nestedFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{nestedPath: sb.String()})
		nestedProg, nestedErr := hostfs.CreateProgram(true, nestedFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, nestedFS))
		if nestedErr != nil {
			t.Fatalf("CreateProgram failed: %v", nestedErr)
		}
		nestedSF := nestedProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(nestedPath))
		if nestedSF == nil {
			t.Fatal("missing nested source file")
		}
		nestedTC, nestedDone := nestedProg.GetTypeChecker(t.Context())
		defer nestedDone()

		var retFlow *ast.FlowNode
		var findRet func(*ast.Node)
		findRet = func(n *ast.Node) {
			if retFlow != nil {
				return
			}
			if ast.IsIdentifier(n) && n.Text() == "x" && n.Parent != nil && ast.IsReturnStatement(n.Parent) {
				retFlow = GetFlowNodeOfNode(n)
				return
			}
			n.ForEachChild(func(child *ast.Node) bool {
				findRet(child)
				return false
			})
		}
		findRet(nestedSF.AsNode())
		if retFlow == nil {
			t.Fatal("missing return flow node in nestedLabeledBreaks")
		}

		nestedBuilder := NewBuilder(nestedTC, nestedSF)
		graph := nestedBuilder.BuildFlowGraph(retFlow)
		if graph == nil || len(graph.Nodes) == 0 {
			t.Fatalf("expected non-empty FlowGraph for nestedLabeledBreaks, got %+v", graph)
		}
		if len(graph.Nodes) > maxFlowGraphNodes || len(graph.Edges) > maxFlowGraphEdges {
			t.Fatalf("nestedLabeledBreaks exceeded caps: nodes=%d edges=%d", len(graph.Nodes), len(graph.Edges))
		}
		assertFlowGraphConnected(t, graph, flowNodeId(retFlow))
	})

	t.Run("deep and wide flow graphs respect caps with no dangling or isolated nodes", func(t *testing.T) {
		builder := NewBuilder(nil, nil)

		// Deep chain exceeding maxFlowGraphNodes and maxFlowInfoDepth.
		const chainLen = maxFlowGraphNodes + 500
		head := &ast.FlowNode{Flags: ast.FlowFlagsStart}
		for range chainLen {
			head = &ast.FlowNode{Flags: ast.FlowFlagsAssignment, Antecedent: head}
		}

		graph := builder.BuildFlowGraph(head)
		if len(graph.Nodes) != maxFlowGraphNodes || !graph.Truncated {
			t.Fatalf("chain len(Nodes) = %d Truncated=%v, want %d true", len(graph.Nodes), graph.Truncated, maxFlowGraphNodes)
		}
		assertFlowGraphConnected(t, graph, flowNodeId(head))

		depthCount := 0
		for cur := builder.BuildFlowInfoWithDepth(head, 10000); cur != nil; cur = cur.Antecedent {
			depthCount++
		}
		if depthCount != maxFlowInfoDepth {
			t.Fatalf("clamped FlowInfo chain depth = %d, want %d", depthCount, maxFlowInfoDepth)
		}

		// Wide dense fan-in exceeding maxFlowInfoNodes and maxFlowGraphEdges
		// while total distinct nodes (1 + 80 + 80 = 161) stays well below maxFlowGraphNodes.
		const fanWidth = 80
		layer1 := make([]*ast.FlowNode, fanWidth)
		layer2 := make([]*ast.FlowNode, fanWidth)
		for i := range fanWidth {
			layer2[i] = &ast.FlowNode{Flags: ast.FlowFlagsStart}
		}
		for i := range fanWidth {
			var list *ast.FlowList
			for j := range fanWidth {
				list = &ast.FlowList{Flow: layer2[j], Next: list}
			}
			layer1[i] = &ast.FlowNode{Flags: ast.FlowFlagsBranchLabel, Antecedents: list}
		}
		var rootList *ast.FlowList
		for i := range fanWidth {
			rootList = &ast.FlowList{Flow: layer1[i], Next: rootList}
		}
		root := &ast.FlowNode{Flags: ast.FlowFlagsBranchLabel, Antecedents: rootList}

		wideGraph := builder.BuildFlowGraph(root)
		if len(wideGraph.Nodes) > maxFlowGraphNodes {
			t.Fatalf("wide len(Nodes) = %d, want <= %d", len(wideGraph.Nodes), maxFlowGraphNodes)
		}
		if len(wideGraph.Edges) != maxFlowGraphEdges || !wideGraph.Truncated {
			t.Fatalf("wide len(Edges) = %d Truncated=%v, want %d true", len(wideGraph.Edges), wideGraph.Truncated, maxFlowGraphEdges)
		}
		assertFlowGraphConnected(t, wideGraph, flowNodeId(root))

		var countFlowInfo func(*FlowInfo) int
		countFlowInfo = func(f *FlowInfo) int {
			if f == nil {
				return 0
			}
			total := 1 + countFlowInfo(f.Antecedent)
			for _, ant := range f.Antecedents {
				total += countFlowInfo(ant)
			}
			return total
		}
		wideInfo := builder.BuildFlowInfoWithDepth(root, 4)
		if total := countFlowInfo(wideInfo); total > maxFlowInfoNodes {
			t.Fatalf("wide FlowInfo total nodes = %d, want <= %d", total, maxFlowInfoNodes)
		}
	})
}

func TestBuilderBoundedSymbolsAndGlobalThis(t *testing.T) {
	builder := NewBuilder(nil, nil)

	t.Run("wide multi-level symbol tree is strictly bounded", func(t *testing.T) {
		var arena ast.SymbolExtraArena
		const width = 60

		makeContainer := func(name string, children []*ast.Symbol) *ast.Symbol {
			sym := ast.NewSymbol()
			sym.SetName(name)
			sym.SetFlags(ast.SymbolFlagsValueModule)
			tbl := ast.NewSymbolTableWithCapacity(len(children))
			for i, child := range children {
				tbl.Set(fmt.Sprintf("c%d", i), child)
			}
			sym.SetExports(tbl, &arena)
			return sym
		}

		leaves := make([]*ast.Symbol, width)
		for i := range width {
			s := ast.NewSymbol()
			s.SetName(fmt.Sprintf("Leaf%d", i))
			s.SetFlags(ast.SymbolFlagsVariable)
			leaves[i] = s
		}
		level2 := make([]*ast.Symbol, width)
		for i := range width {
			level2[i] = makeContainer(fmt.Sprintf("L2_%d", i), leaves)
		}
		level1 := make([]*ast.Symbol, width)
		for i := range width {
			level1[i] = makeContainer(fmt.Sprintf("L1_%d", i), level2)
		}
		root := makeContainer("Root", level1)

		state := &inspectState{}
		info := builder.buildSymbolInfo(root, state, maxInspectDepth)
		if info == nil || info.Id == 0 || len(info.Exports) != width {
			t.Fatalf("expected full root SymbolInfo with %d exports, got %+v", width, info)
		}
		if state.symbolReserved != 0 {
			t.Fatalf("expected state.symbolReserved == 0, got %d", state.symbolReserved)
		}
		if state.symbolVisits > maxInspectSymbols {
			t.Fatalf("state.symbolVisits = %d, want <= %d", state.symbolVisits, maxInspectSymbols)
		}
		if state.symbolEntries > maxInspectSymbolEntries {
			t.Fatalf("state.symbolEntries = %d, want <= %d", state.symbolEntries, maxInspectSymbolEntries)
		}
	})

	t.Run("deep symbol chain and 3-node export cycle terminate cleanly", func(t *testing.T) {
		var arena ast.SymbolExtraArena
		const depth = 20
		chain := make([]*ast.Symbol, depth)
		for i := range depth {
			s := ast.NewSymbol()
			s.SetName(fmt.Sprintf("M%d", i))
			s.SetFlags(ast.SymbolFlagsValueModule)
			chain[i] = s
		}
		for i := range depth - 1 {
			chain[i].SetExports(ast.SymbolTableOf("next", chain[i+1]), &arena)
		}
		info := builder.BuildSymbolInfo(chain[0])
		cur := info
		expanded := 0
		for cur != nil && cur.Id != 0 {
			expanded++
			if len(cur.Exports) == 0 {
				break
			}
			cur = cur.Exports[0]
		}
		if expanded != maxInspectDepth {
			t.Fatalf("deep chain expanded %d full levels, want %d", expanded, maxInspectDepth)
		}
		if cur == nil || cur.Id != 0 {
			t.Fatalf("expected depth-capped symbol to degrade to shallow stub, got %+v", cur)
		}

		// 3-node export cycle: A -> B -> C -> A.
		symA := ast.NewSymbol()
		symA.SetName("A")
		symA.SetFlags(ast.SymbolFlagsValueModule)
		symB := ast.NewSymbol()
		symB.SetName("B")
		symB.SetFlags(ast.SymbolFlagsValueModule)
		symC := ast.NewSymbol()
		symC.SetName("C")
		symC.SetFlags(ast.SymbolFlagsValueModule)
		symA.SetExports(ast.SymbolTableOf("B", symB), &arena)
		symB.SetExports(ast.SymbolTableOf("C", symC), &arena)
		symC.SetExports(ast.SymbolTableOf("A", symA), &arena)

		ringInfo := builder.BuildSymbolInfo(symA)
		backEdge := ringInfo.Exports[0].Exports[0].Exports[0]
		if backEdge == nil || backEdge.Id != 0 || backEdge.Name != "A" {
			t.Fatalf("expected 3-node cycle back-edge A to degrade to shallow stub, got %+v", backEdge)
		}
	})

	t.Run("direct container sibling is preserved via symbol visit reservation", func(t *testing.T) {
		var arena ast.SymbolExtraArena
		// Build a heavy first child with 70 nested containers (exceeding maxInspectSymbols=64).
		deepLeaf := ast.NewSymbol()
		deepLeaf.SetName("leaf")
		deepLeaf.SetFlags(ast.SymbolFlagsVariable)

		heavyTbl := ast.NewSymbolTableWithCapacity(70)
		for i := range 70 {
			c := ast.NewSymbol()
			name := fmt.Sprintf("Sub%d", i)
			c.SetName(name)
			c.SetFlags(ast.SymbolFlagsValueModule)
			c.SetExports(ast.SymbolTableOf("leaf", deepLeaf), &arena)
			heavyTbl.Set(name, c)
		}
		heavy := ast.NewSymbol()
		heavy.SetName("Heavy")
		heavy.SetFlags(ast.SymbolFlagsValueModule)
		heavy.SetExports(heavyTbl, &arena)

		small := ast.NewSymbol()
		small.SetName("Small")
		small.SetFlags(ast.SymbolFlagsValueModule)
		small.SetExports(ast.SymbolTableOf("leaf", deepLeaf), &arena)

		root := ast.NewSymbol()
		root.SetName("Root")
		root.SetFlags(ast.SymbolFlagsValueModule)
		rootTbl := ast.NewSymbolTableWithCapacity(2)
		rootTbl.Set("Heavy", heavy)
		rootTbl.Set("Small", small)
		root.SetExports(rootTbl, &arena)

		state := &inspectState{}
		info := builder.buildSymbolInfo(root, state, maxInspectDepth)
		if state.symbolReserved != 0 || state.symbolVisits > maxInspectSymbols {
			t.Fatalf("budget invariant violated: reserved=%d visits=%d", state.symbolReserved, state.symbolVisits)
		}
		var smallInfo *SymbolInfo
		for _, exp := range info.Exports {
			if exp != nil && exp.Name == "Small" {
				smallInfo = exp
				break
			}
		}
		if smallInfo == nil || smallInfo.Id == 0 || len(smallInfo.Exports) != 1 {
			t.Fatalf("expected direct sibling Small to keep full SymbolInfo, got %+v", smallInfo)
		}
	})

	t.Run("globalThis type and symbol inspection stays bounded", func(t *testing.T) {
		rootDir := fixtures.GetRootDir()
		filePath := tspath.ResolvePath(rootDir.Dir, "global_this_inspector.ts")
		code := `declare const g: typeof globalThis;
export const ref = g;
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatalf("CreateProgram failed: %v", err)
		}
		sf := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		if sf == nil {
			t.Fatal("missing source file")
		}
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()

		var gIdent *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if gIdent != nil {
				return
			}
			if ast.IsIdentifier(n) && n.Text() == "g" && n.Parent != nil && ast.IsVariableDeclaration(n.Parent) && n.Parent.AsVariableDeclaration().Initializer == n {
				gIdent = n
				return
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return false
			})
		}
		walk(sf.AsNode())
		if gIdent == nil {
			t.Fatal("missing g reference")
		}

		b := NewBuilder(typeChecker, sf)
		typ := GetTypeAtNode(typeChecker, gIdent)
		state := &inspectState{}
		typeInfo := b.buildTypeInfo(typ, state, maxInspectDepth)
		if typeInfo == nil || typeInfo.Id == 0 {
			t.Fatalf("expected full TypeInfo for typeof globalThis, got %+v", typeInfo)
		}
		if state.reserved != 0 || state.symbolReserved != 0 {
			t.Fatalf("unbalanced reservations: type=%d symbol=%d", state.reserved, state.symbolReserved)
		}
		if state.typeVisits > maxInspectTypes || state.symbolVisits > maxInspectSymbols {
			t.Fatalf("exceeded bounds: typeVisits=%d symbolVisits=%d", state.typeVisits, state.symbolVisits)
		}
		if state.symbolEntries > maxInspectSymbolEntries {
			t.Fatalf("exceeded symbolEntries cap: %d > %d", state.symbolEntries, maxInspectSymbolEntries)
		}

		// Inspecting g: typeof globalThis must retain a bounded non-empty
		// exports preview on Type.Symbol (which has no declaration position and
		// cannot be lazy-fetched via pos), with Truncated accurately reflecting
		// whether any non-internal exports were omitted.
		if typeInfo.Symbol == nil || typeInfo.Symbol.Id == 0 || typeInfo.Symbol.Name != "globalThis" {
			t.Fatalf("expected full bounded preview for Type.Symbol(globalThis), got %+v", typeInfo.Symbol)
		}
		if typeInfo.Symbol.Pos != 0 {
			t.Fatalf("expected undeclared globalThis symbol (Pos=0), got Pos=%d", typeInfo.Symbol.Pos)
		}
		if len(typeInfo.Symbol.Exports) == 0 || len(typeInfo.Symbol.Exports) > maxInspectSymbolEntries {
			t.Fatalf("expected bounded non-empty exports on Type.Symbol(globalThis), got %d", len(typeInfo.Symbol.Exports))
		}
		rawGlobalSym := typ.Symbol()
		nonInternalExports := 0
		for _, exp := range rawGlobalSym.Exports().All() {
			if exp != nil && !IsInternalSymbol(exp) {
				nonInternalExports++
			}
		}
		wantTruncated := nonInternalExports > maxInspectSymbolEntries
		if typeInfo.Symbol.Truncated != wantTruncated {
			t.Fatalf("Type.Symbol(globalThis).Truncated = %v, want %v (nonInternalExports=%d, cap=%d)", typeInfo.Symbol.Truncated, wantTruncated, nonInternalExports, maxInspectSymbolEntries)
		}
		if wantTruncated && len(typeInfo.Symbol.Exports) != maxInspectSymbolEntries {
			t.Fatalf("truncated Type.Symbol(globalThis) exports = %d, want %d", len(typeInfo.Symbol.Exports), maxInspectSymbolEntries)
		}

		symState := &inspectState{}
		symInfo := b.buildSymbolInfo(rawGlobalSym, symState, maxInspectDepth)
		if symInfo == nil || symInfo.Id == 0 || len(symInfo.Exports) == 0 || len(symInfo.Exports) > maxInspectSymbolEntries {
			t.Fatalf("expected bounded non-empty SymbolInfo for globalThis, got %+v", symInfo)
		}
		if symInfo.Truncated != wantTruncated {
			t.Fatalf("BuildSymbolInfo(globalThis).Truncated = %v, want %v", symInfo.Truncated, wantTruncated)
		}
		if symState.symbolReserved != 0 || symState.symbolVisits > maxInspectSymbols || symState.symbolEntries > maxInspectSymbolEntries {
			t.Fatalf("exceeded symbol bounds: reserved=%d visits=%d entries=%d", symState.symbolReserved, symState.symbolVisits, symState.symbolEntries)
		}
	})

	t.Run("undeclared symbol exceeding maxInspectSymbolEntries returns bounded truncated preview", func(t *testing.T) {
		var arena ast.SymbolExtraArena
		makeUndeclaredWithExports := func(name string, count int) *ast.Symbol {
			sym := ast.NewSymbol()
			sym.SetName(name)
			sym.SetFlags(ast.SymbolFlagsValueModule)
			tbl := ast.NewSymbolTableWithCapacity(count)
			for i := range count {
				child := ast.NewSymbol()
				cname := fmt.Sprintf("E%d", i)
				child.SetName(cname)
				child.SetFlags(ast.SymbolFlagsVariable)
				tbl.Set(cname, child)
			}
			sym.SetExports(tbl, &arena)
			return sym
		}

		// Exact cap: not truncated.
		exactSym := makeUndeclaredWithExports("ExactGlobal", maxInspectSymbolEntries)
		exactState := &inspectState{}
		exactInfo := builder.buildSymbolInfo(exactSym, exactState, maxInspectDepth-1)
		if exactInfo == nil || exactInfo.Id == 0 || len(exactInfo.Exports) != maxInspectSymbolEntries || exactInfo.Truncated {
			t.Fatalf("exact cap undeclared symbol: id=%d exports=%d truncated=%v", exactInfo.Id, len(exactInfo.Exports), exactInfo.Truncated)
		}

		// Over cap: nested undeclared symbol (like Type.Symbol for globalThis)
		// keeps a bounded preview of maxInspectSymbolEntries exports with Truncated=true.
		overSym := makeUndeclaredWithExports("HugeGlobal", maxInspectSymbolEntries+250)
		overState := &inspectState{}
		overInfo := builder.buildSymbolInfo(overSym, overState, maxInspectDepth-1)
		if overInfo == nil || overInfo.Id == 0 || len(overInfo.Exports) != maxInspectSymbolEntries || !overInfo.Truncated {
			t.Fatalf("over cap undeclared symbol: id=%d exports=%d truncated=%v, want non-zero id, %d exports, true", overInfo.Id, len(overInfo.Exports), overInfo.Truncated, maxInspectSymbolEntries)
		}
		if overState.symbolEntries != maxInspectSymbolEntries || overState.symbolReserved != 0 {
			t.Fatalf("over cap state: entries=%d reserved=%d", overState.symbolEntries, overState.symbolReserved)
		}

		// When the shared budget is already exhausted, an undeclared symbol with
		// zero visible entries (only internal symbols) stays Truncated=false.
		internalOnly := ast.NewSymbol()
		internalOnly.SetName("InternalOnly")
		internalOnly.SetFlags(ast.SymbolFlagsInterface)
		internalChild := ast.NewSymbol()
		internalChild.SetName("\xFEcall")
		internalChild.SetFlags(ast.SymbolFlagsMethod)
		internalOnly.SetMembers(ast.SymbolTableOf("\xFEcall", internalChild), &arena)

		exhaustedState := &inspectState{symbolEntries: maxInspectSymbolEntries}
		internalInfo := builder.buildSymbolInfo(internalOnly, exhaustedState, maxInspectDepth-1)
		if internalInfo == nil || internalInfo.Truncated {
			t.Fatalf("undeclared symbol with zero visible entries should keep Truncated=false, got %+v", internalInfo)
		}
		exhaustedOverInfo := builder.buildSymbolInfo(overSym, exhaustedState, maxInspectDepth-1)
		if exhaustedOverInfo == nil || len(exhaustedOverInfo.Exports) != 0 || !exhaustedOverInfo.Truncated {
			t.Fatalf("exhausted undeclared symbol with visible exports should return truncated stub, got %+v", exhaustedOverInfo)
		}
	})

	t.Run("tuple of two typeof globalThis marks exhausted second stub as Truncated", func(t *testing.T) {
		rootDir := fixtures.GetRootDir()
		filePath := tspath.ResolvePath(rootDir.Dir, "global_this_tuple_inspector.ts")
		code := `declare const pair: [typeof globalThis, typeof globalThis];
export const ref = pair;
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatalf("CreateProgram failed: %v", err)
		}
		sf := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		if sf == nil {
			t.Fatal("missing source file")
		}
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()

		var pairIdent *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if pairIdent != nil {
				return
			}
			if ast.IsIdentifier(n) && n.Text() == "pair" && n.Parent != nil && ast.IsVariableDeclaration(n.Parent) && n.Parent.AsVariableDeclaration().Initializer == n {
				pairIdent = n
				return
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return false
			})
		}
		walk(sf.AsNode())
		if pairIdent == nil {
			t.Fatal("missing pair reference")
		}

		b := NewBuilder(typeChecker, sf)
		pairType := GetTypeAtNode(typeChecker, pairIdent)
		state := &inspectState{}
		info := b.buildTypeInfo(pairType, state, maxInspectDepth)
		if info == nil || len(info.TypeArguments) != 2 {
			t.Fatalf("expected tuple TypeInfo with 2 TypeArguments, got %+v", info)
		}
		if state.symbolEntries > maxInspectSymbolEntries || state.symbolReserved != 0 || state.reserved != 0 {
			t.Fatalf("budget invariant violated: entries=%d symbolReserved=%d reserved=%d", state.symbolEntries, state.symbolReserved, state.reserved)
		}

		firstSym := info.TypeArguments[0].Symbol
		secondSym := info.TypeArguments[1].Symbol
		if firstSym == nil || secondSym == nil {
			t.Fatalf("expected globalThis symbols on both tuple elements, got first=%+v second=%+v", firstSym, secondSym)
		}
		if len(firstSym.Exports) == 0 || len(firstSym.Exports) > maxInspectSymbolEntries {
			t.Fatalf("expected bounded non-empty exports on first globalThis, got %d", len(firstSym.Exports))
		}
		// Standard lib.dom + ES libs exceed maxInspectSymbolEntries exports on
		// globalThis, so the first tuple element exhausts the shared cap and
		// the second element's undeclared stub must report Truncated=true.
		if !secondSym.Truncated {
			t.Fatalf("expected second globalThis symbol in tuple to have Truncated=true (entries=%d, firstExports=%d, secondExports=%d), got %+v", state.symbolEntries, len(firstSym.Exports), len(secondSym.Exports), secondSym)
		}
	})
}

func TestGetFlagNamesDeterministicAndZeroAllocOnEmpty(t *testing.T) {
	if got := GetNodeFlagNames(0); got != nil {
		t.Fatalf("GetNodeFlagNames(0) = %v, want nil", got)
	}
	if got := GetTypeFlagNames(0); got != nil {
		t.Fatalf("GetTypeFlagNames(0) = %v, want nil", got)
	}
	if got := GetObjectFlagNames(0); got != nil {
		t.Fatalf("GetObjectFlagNames(0) = %v, want nil", got)
	}
	if got := GetSymbolFlagNames(0); got != nil {
		t.Fatalf("GetSymbolFlagNames(0) = %v, want nil", got)
	}
	if got := GetCheckFlagNames(0); got != nil {
		t.Fatalf("GetCheckFlagNames(0) = %v, want nil", got)
	}
	if got := GetFlowFlagNames(0); got != nil {
		t.Fatalf("GetFlowFlagNames(0) = %v, want nil", got)
	}
	if got := GetSignatureFlagNames(0); got != nil {
		t.Fatalf("GetSignatureFlagNames(0) = %v, want nil", got)
	}

	if allocs := testing.AllocsPerRun(100, func() {
		_ = GetNodeFlagNames(0)
		_ = GetTypeFlagNames(0)
		_ = GetObjectFlagNames(0)
		_ = GetSymbolFlagNames(0)
		_ = GetCheckFlagNames(0)
		_ = GetFlowFlagNames(0)
		_ = GetSignatureFlagNames(0)
	}); allocs != 0 {
		t.Fatalf("empty flag lookups allocated %.1f times, want 0", allocs)
	}

	nodeFlags := ast.NodeFlagsConst | ast.NodeFlagsAmbient | ast.NodeFlagsExportContext
	wantNode := []string{"ast.NodeFlagsConst", "ast.NodeFlagsExportContext", "ast.NodeFlagsAmbient"}
	typeFlags := checker.TypeFlagsString | checker.TypeFlagsUnion | checker.TypeFlagsNumber
	wantType := []string{"checker.TypeFlagsString", "checker.TypeFlagsNumber", "checker.TypeFlagsUnion"}
	objectFlags := checker.ObjectFlagsInterface | checker.ObjectFlagsAnonymous | checker.ObjectFlagsClass
	wantObject := []string{"checker.ObjectFlagsClass", "checker.ObjectFlagsInterface", "checker.ObjectFlagsAnonymous"}
	symbolFlags := ast.SymbolFlagsClass | ast.SymbolFlagsProperty | ast.SymbolFlagsFunction
	wantSymbol := []string{"ast.SymbolFlagsProperty", "ast.SymbolFlagsFunction", "ast.SymbolFlagsClass"}
	checkFlags := ast.CheckFlagsReadonly | ast.CheckFlagsInstantiated | ast.CheckFlagsLate
	wantCheck := []string{"ast.CheckFlagsInstantiated", "ast.CheckFlagsReadonly", "ast.CheckFlagsLate"}
	flowFlags := ast.FlowFlagsAssignment | ast.FlowFlagsStart | ast.FlowFlagsReferenced | ast.FlowFlagsShared
	wantFlow := []string{"ast.FlowFlagsStart", "ast.FlowFlagsAssignment"}
	sigFlags := checker.SignatureFlagsAbstract | checker.SignatureFlagsConstruct
	wantSig := []string{"checker.SignatureFlagsConstruct", "checker.SignatureFlagsAbstract"}

	for range 16 {
		if got := GetNodeFlagNames(nodeFlags); !slices.Equal(got, wantNode) {
			t.Fatalf("GetNodeFlagNames = %v, want %v", got, wantNode)
		}
		if got := GetTypeFlagNames(typeFlags); !slices.Equal(got, wantType) {
			t.Fatalf("GetTypeFlagNames = %v, want %v", got, wantType)
		}
		if got := GetObjectFlagNames(objectFlags); !slices.Equal(got, wantObject) {
			t.Fatalf("GetObjectFlagNames = %v, want %v", got, wantObject)
		}
		if got := GetSymbolFlagNames(symbolFlags); !slices.Equal(got, wantSymbol) {
			t.Fatalf("GetSymbolFlagNames = %v, want %v", got, wantSymbol)
		}
		if got := GetCheckFlagNames(checkFlags); !slices.Equal(got, wantCheck) {
			t.Fatalf("GetCheckFlagNames = %v, want %v", got, wantCheck)
		}
		if got := GetFlowFlagNames(flowFlags); !slices.Equal(got, wantFlow) {
			t.Fatalf("GetFlowFlagNames = %v, want %v", got, wantFlow)
		}
		if got := GetSignatureFlagNames(sigFlags); !slices.Equal(got, wantSig) {
			t.Fatalf("GetSignatureFlagNames = %v, want %v", got, wantSig)
		}
	}
}
