package inspector

import (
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
