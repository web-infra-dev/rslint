package inspector

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestBuilderRecursiveTypesAndSignatures(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "recursive_inspector.ts")
	code := `
type Tree = { [key: string]: Tree };
type Rec = Rec[];
type Fn = () => Fn;
type Grow<T> = () => Grow<T[]>;
type Pair = [number, number];

declare const tree: Tree;
declare const rec: Rec;
declare const fn: Fn;
declare const grow: Grow<number>;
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

	t.Run("infinitely growing generic type is depth-bounded", func(t *testing.T) {
		typ := GetTypeAtNode(typeChecker, decls["grow"])
		info := builder.BuildTypeInfo(typ)
		if info == nil || info.Id == 0 {
			t.Fatalf("expected full TypeInfo for Grow<number>, got %+v", info)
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
