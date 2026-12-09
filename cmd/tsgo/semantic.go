package main

import (
	"context"
	"strings"
	_ "unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

// sanitizeSymbolName replaces the internal symbol name prefix (\xFE) with "__"
// so that consumers receive valid UTF-8 symbol names.
func sanitizeSymbolName(name string) []byte {
	if strings.HasPrefix(name, ast.InternalSymbolNamePrefix) {
		return []byte("__" + name[len(ast.InternalSymbolNamePrefix):])
	}
	return []byte(name)
}

//go:linkname getAliasedSymbol github.com/microsoft/TypeScript/tsc/internal/checker.(*Checker).GetAliasedSymbol
func getAliasedSymbol(recv *checker.Checker, symbol *ast.Symbol) *ast.Symbol

type CString = []byte
type SourceFileId = int

// SymbolId is a dense per-program wire identifier (1..N; 0 means absent).
// TypeScript 7.1's SymbolIdGenerator assigns 49-bit block IDs (>= 0x1_0000_0000_0000),
// so cmd/tsgo assigns compact 32-bit IDs to keep the CBOR wire format and tsgo-client u32 API stable.
type SymbolId = uint32

// NodeReference uniquely identifies a node by file name and span.
type NodeReference struct {
	SourceFileId SourceFileId `json:"sourcefile_id"`
	Start        int          `json:"start"`
	End          int          `json:"end"`
}
type SymbolInfo struct {
	Id         SymbolId `json:"id"`
	Name       CString  `json:"name"`
	Flags      int      `json:"flags"`
	CheckFlags int      `json:"check_flags"`
	// Declaration node reference (if available)
	Decl *NodeReference `json:"decl,omitempty"`
}
type ExternalSymbol struct {
	SymbolId  SymbolId `json:"symbol_id"`
	Namespace CString  `json:"namespace"`
	Name      CString  `json:"name"`
}
type TypeInfo struct {
	Id          checker.TypeId `json:"id"`
	Flags       int            `json:"flags"`
	ObjectFlags int            `json:"object_flags,omitempty"`
	Symbol      SymbolId       `json:"symbol,omitempty"`
}
type SymbolTable = map[NodeReference]SymbolInfo
type TypeTable = map[NodeReference]TypeInfo

// getChildren is equivalent to TypeScript's token-inclusive node.getChildren.
// TypeScript-Go exposes the structural children through ForEachChild, so scan
// the gaps between them to materialize keyword and punctuation token nodes.
func getChildren(node *ast.Node, sourceFile *ast.SourceFile) []*ast.Node {
	var childNodes []*ast.Node
	node.ForEachChild(func(child *ast.Node) bool {
		childNodes = append(childNodes, child)
		return false
	})
	if len(childNodes) == 0 {
		return nil
	}
	if node.Flags&ast.NodeFlagsReparsed != 0 {
		return childNodes
	}

	var children []*ast.Node
	pos := node.Pos()
	appendTokensBefore := func(end int) {
		scanner := scanner.GetScannerForSourceFile(sourceFile, pos)
		for pos < end {
			token := sourceFile.GetOrCreateToken(
				scanner.Token(),
				scanner.TokenFullStart(),
				scanner.TokenEnd(),
				node,
				scanner.TokenFlags(),
			)
			children = append(children, token)
			pos = scanner.TokenEnd()
			scanner.Scan()
		}
	}

	for _, child := range childNodes {
		appendTokensBefore(child.Pos())
		children = append(children, child)
		pos = child.End()
	}
	appendTokensBefore(node.End())
	return children
}

// collect_symbol_table walks every AST node in the program once and records the
// symbol (if any) associated with that node keyed by its file/span tuple.
func CollectSemantic(program *compiler.Program) Semantic {
	semantic := NewSemantic()
	if program == nil {
		return semantic
	}

	tc, done := program.GetTypeChecker(context.Background())
	defer done()

	collectExternalSymbols(program, tc, &semantic)

	sourceFiles := program.GetSourceFiles()
	sourceFileIds := make(map[*ast.SourceFile]SourceFileId, len(sourceFiles))
	for id, sourceFile := range sourceFiles {
		sourceFileIds[sourceFile] = id
	}

	for id, sourceFile := range sourceFiles {
		CollectSemanticInFile(program, tc, sourceFile, &semantic, id, sourceFileIds)
	}
	return semantic
}

// primitive types from https://github.com/quininer/typescript-go/blob/da56f163200ee7880c2134cf821ef08372383f7b/internal/checker/checker.go#L892
type PrimTypes struct {
	String    checker.TypeId `json:"string"`
	Any       checker.TypeId `json:"any"`
	Error     checker.TypeId `json:"error"`
	Unknown   checker.TypeId `json:"unknown"`
	Undefined checker.TypeId `json:"undefined"`
	Null      checker.TypeId `json:"null"`
	Number    checker.TypeId `json:"number"`
	Bigint    checker.TypeId `json:"bigint"`
	False     checker.TypeId `json:"false"`
	True      checker.TypeId `json:"true"`
	Void      checker.TypeId `json:"void"`
	Bool      checker.TypeId `json:"bool"`
	Never     checker.TypeId `json:"never"`
}
type Semantic struct {
	Symtab       map[SymbolId]SymbolInfo     `json:"symtab"`
	Typetab      map[checker.TypeId]TypeInfo `json:"typetab"`
	Sym2type     map[SymbolId]checker.TypeId `json:"sym2type"`
	AliasSymbols map[SymbolId]SymbolId       `json:"alias_symbols"`
	// SymbolTargets maps instantiated symbols to their original merged declarations.
	// Node2sym and Sym2type retain the instantiated symbol and its concrete type.
	SymbolTargets map[SymbolId]SymbolId      `json:"symbol_targets"`
	Node2sym      map[NodeReference]SymbolId `json:"node2sym"`
	// Node2module maps import specifiers without module symbols to resolved source file IDs.
	Node2module map[NodeReference]SourceFileId   `json:"node2module"`
	Node2type   map[NodeReference]checker.TypeId `json:"node2type"`
	NodeFlags   map[NodeReference]uint32         `json:"node_flags"`
	Primtypes   PrimTypes                        `json:"primtypes"`
	// ShorthandSymbols maps node reference to the value symbol for shorthand property assignments
	// (node -> value_symbol_id)
	ShorthandSymbols map[NodeReference]SymbolId `json:"shorthand_symbols"`
	// ShorthandBindingSymbols maps local shorthand object binding symbols to the property symbols they read.
	ShorthandBindingSymbols map[SymbolId]SymbolId `json:"shorthand_binding_symbols"`
	// ParameterPropertySymbols maps a parameter property name node to the other symbol declared at that location.
	// The primary symbol remains recorded in Node2sym.
	ParameterPropertySymbols map[NodeReference]SymbolId `json:"parameter_property_symbols"`
	// ExternalSymbols contains shallow global names and qualified external declarations.
	// External declarations include standard library interface and constructor members.
	// Dependency declarations include private module, namespace and class members.
	// Dependency namespaces use package names, without import subpath suffixes.
	// Multiple entries can refer to the same symbol ID through aliases or re-exports.
	ExternalSymbols []ExternalSymbol `json:"external_symbols"`

	symbolIDs    map[*ast.Symbol]SymbolId
	nextSymbolID SymbolId
}

func (s *Semantic) symbolID(symbol *ast.Symbol) SymbolId {
	if symbol == nil {
		return 0
	}
	if s.symbolIDs == nil {
		s.symbolIDs = make(map[*ast.Symbol]SymbolId)
	}
	if id, ok := s.symbolIDs[symbol]; ok {
		return id
	}
	s.nextSymbolID++
	s.symbolIDs[symbol] = s.nextSymbolID
	return s.nextSymbolID
}

func NewSemantic() Semantic {
	return Semantic{
		Symtab:                   make(map[SymbolId]SymbolInfo),
		Typetab:                  make(map[checker.TypeId]TypeInfo),
		Sym2type:                 make(map[SymbolId]checker.TypeId),
		AliasSymbols:             make(map[SymbolId]SymbolId),
		SymbolTargets:            make(map[SymbolId]SymbolId),
		Node2sym:                 make(map[NodeReference]SymbolId),
		Node2module:              make(map[NodeReference]SourceFileId),
		Node2type:                make(map[NodeReference]checker.TypeId),
		NodeFlags:                make(map[NodeReference]uint32),
		ShorthandSymbols:         make(map[NodeReference]SymbolId),
		ShorthandBindingSymbols:  make(map[SymbolId]SymbolId),
		ParameterPropertySymbols: make(map[NodeReference]SymbolId),
		ExternalSymbols:          []ExternalSymbol{},
		Primtypes:                PrimTypes{},
		symbolIDs:                make(map[*ast.Symbol]SymbolId),
	}
}
func initPrimitiveTypes(tc *checker.Checker, semantic *Semantic) {
	semantic.Primtypes = PrimTypes{
		String:    tc.GetStringType().Id(),
		Number:    tc.GetNumberType().Id(),
		Any:       tc.GetAnyType().Id(),
		Error:     tc.GetErrorType().Id(),
		Unknown:   tc.GetUnknownType().Id(),
		Undefined: tc.GetUndefinedType().Id(),
		Null:      tc.GetNullType().Id(),
		Void:      tc.GetVoidType().Id(),
		Bool:      tc.GetBooleanType().Id(),
		Never:     tc.GetNeverType().Id(),
	}
}
func CollectSemanticInFile(program *compiler.Program, tc *checker.Checker, file *ast.SourceFile, semantic *Semantic, sourceFileId int, sourceFileIds map[*ast.SourceFile]SourceFileId) {
	if program == nil || tc == nil || file == nil {
		return
	}

	// The AST encoder converts positions to UTF-16 code units. We must use the
	// same encoding here so that the consumer can match semantic data to AST nodes.
	positionMap := file.GetPositionMap()
	utf16 := func(pos int) int {
		return positionMap.UTF8ToUTF16(pos)
	}
	nodeReference := func(node *ast.Node) *NodeReference {
		if node == nil || node.Pos() < 0 || node.End() < 0 {
			return nil
		}

		nodeSourceFile := ast.GetSourceFileOfNode(node)
		if nodeSourceFile == nil {
			return nil
		}
		nodeSourceFileId, ok := sourceFileIds[nodeSourceFile]
		if !ok {
			return nil
		}

		nodePositionMap := nodeSourceFile.GetPositionMap()
		return &NodeReference{
			SourceFileId: nodeSourceFileId,
			Start:        nodePositionMap.UTF8ToUTF16(node.Pos()),
			End:          nodePositionMap.UTF8ToUTF16(node.End()),
		}
	}
	isImportModuleSpecifier := func(node *ast.Node) bool {
		if node == nil || node.Parent == nil {
			return false
		}
		switch node.Parent.Kind {
		case ast.KindImportDeclaration, ast.KindJSImportDeclaration, ast.KindExportDeclaration:
			moduleSpecifier := node.Parent.ModuleSpecifier()
			return moduleSpecifier != nil && moduleSpecifier.AsNode() == node
		default:
			return false
		}
	}

	// Type symbols such as anonymous type literals are not necessarily returned by
	// GetSymbolAtLocation while walking the AST. Record them when they are reached
	// through a type so every non-zero TypeInfo.Symbol has a Symtab entry.
	var recordSymbolInfo func(symbol *ast.Symbol) SymbolId
	recordSymbolInfo = func(symbol *ast.Symbol) SymbolId {
		if symbol == nil {
			return 0
		}

		symbolID := semantic.symbolID(symbol)
		if _, exists := semantic.Symtab[symbolID]; !exists {
			semantic.Symtab[symbolID] = SymbolInfo{
				Id:         symbolID,
				Name:       sanitizeSymbolName(symbol.Name()),
				Flags:      int(symbol.Flags()),
				CheckFlags: int(symbol.CheckFlags()),
				Decl:       nodeReference(symbol.ValueDeclaration()),
			}
			if symbol.CheckFlags()&ast.CheckFlagsInstantiated != 0 {
				target := tc.GetMergedSymbol(tc.GetTargetSymbol(symbol))
				if target != nil && target != symbol {
					semantic.SymbolTargets[symbolID] = recordSymbolInfo(target)
				}
			}
		}
		return symbolID
	}

	recordType := func(ty *checker.Type) checker.TypeId {
		if ty == nil {
			return 0
		}

		typeID := ty.Id()
		var symbolID SymbolId
		if symbol := ty.Symbol(); symbol != nil {
			symbolID = recordSymbolInfo(symbol)
		}

		if _, exists := semantic.Typetab[typeID]; !exists {
			typeInfo := TypeInfo{
				Id:          typeID,
				Flags:       int(ty.Flags()),
				ObjectFlags: int(ty.ObjectFlags()),
				Symbol:      symbolID,
			}
			semantic.Typetab[typeID] = typeInfo
		} else if symbolID != 0 {
			typeInfo := semantic.Typetab[typeID]
			if typeInfo.Symbol == 0 {
				typeInfo.Symbol = symbolID
				semantic.Typetab[typeID] = typeInfo
			}
		}

		return typeID
	}
	recordSymbol := func(symbol *ast.Symbol) (SymbolId, checker.TypeId, bool) {
		if symbol == nil {
			return 0, 0, false
		}

		symbolID := semantic.symbolID(symbol)
		if typeID, exists := semantic.Sym2type[symbolID]; exists {
			recordSymbolInfo(symbol)
			return symbolID, typeID, true
		}
		ty := tc.GetTypeOfSymbol(symbol)
		if ty == nil {
			return symbolID, 0, false
		}
		recordSymbolInfo(symbol)
		typeID := recordType(ty)
		semantic.Sym2type[symbolID] = typeID
		return symbolID, typeID, true
	}

	var visit func(node *ast.Node)
	visit = func(node *ast.Node) {
		if node == nil {
			return
		}

		// Skip synthetic nodes without stable positions.
		if node.Pos() >= 0 && node.End() >= 0 {
			key := NodeReference{
				SourceFileId: sourceFileId,
				Start:        utf16(node.Pos()),
				End:          utf16(node.End()),
			}
			if node.Flags != 0 {
				semantic.NodeFlags[key] = uint32(node.Flags)
			}
			// typescript will panic if we pass typeDeclaration to GetTypeAtLocation
			if !ast.IsTypeDeclaration(node) {
				if tyAtNode := tc.GetTypeAtLocation(node); tyAtNode != nil {
					if typeID := recordType(tyAtNode); typeID != 0 {
						semantic.Node2type[key] = typeID
					}
				}
			}

			if symbol := tc.GetSymbolAtLocation(node); symbol != nil {
				if sym_id, typeID, ok := recordSymbol(symbol); ok {
					semantic.Node2sym[key] = sym_id
					semantic.Node2type[key] = typeID

					// A merged symbol can contain both a local value and an imported type.
					// Value references must keep the local symbol instead of resolving the alias.
					if symbol.Flags()&ast.SymbolFlagsAlias != 0 && symbol.Flags()&ast.SymbolFlagsValue == 0 {
						if aliasedSymbol := getAliasedSymbol(tc, symbol); aliasedSymbol != nil {
							aliased_id := semantic.symbolID(aliasedSymbol)
							if aliased_id != sym_id {
								semantic.AliasSymbols[sym_id] = aliased_id
								if _, _, ok := recordSymbol(aliasedSymbol); !ok {
									recordSymbolInfo(aliasedSymbol)
								}
							}
						}
					}
				} else if isImportModuleSpecifier(node) {
					sym_id := recordSymbolInfo(symbol)
					semantic.Node2sym[key] = sym_id
				}
			} else if ast.IsStringLiteralLike(node) && node.Parent != nil &&
				(node.Parent.Kind == ast.KindImportDeclaration || node.Parent.Kind == ast.KindJSImportDeclaration) &&
				node.Parent.ModuleSpecifier() == node {
				resolved := program.GetResolvedModuleFromModuleSpecifier(file, node)
				if resolved != nil && resolved.IsResolved() {
					if target := program.GetSourceFileForResolvedModule(resolved); target != nil {
						if targetID, ok := sourceFileIds[target]; ok {
							semantic.Node2module[key] = targetID
						}
					}
				}
			}

			// Collect shorthand assignment value symbol
			if valueSymbol := tc.GetShorthandAssignmentValueSymbol(node); valueSymbol != nil {
				value_sym_id := semantic.symbolID(valueSymbol)
				semantic.ShorthandSymbols[key] = value_sym_id
				recordSymbol(valueSymbol)
			}

			// In an object binding shorthand such as `const { y } = x`, the identifier's
			// primary symbol is the new local binding. Record the source property symbol
			// separately, matching the symbol returned for `y` in `x.y`.
			if ast.IsIdentifier(node) && node.Parent != nil && ast.IsBindingElement(node.Parent) {
				binding := node.Parent.AsBindingElement()
				pattern := node.Parent.Parent
				if binding.PropertyName == nil && binding.DotDotDotToken == nil &&
					node.Parent.Name() == node && ast.IsObjectBindingPattern(pattern) {
					if patternType := tc.GetTypeAtLocation(pattern); patternType != nil {
						if propertySymbol := tc.GetPropertyOfType(patternType, node.Text()); propertySymbol != nil {
							propertySymbolID := semantic.symbolID(propertySymbol)
							if localSymbolID, ok := semantic.Node2sym[key]; ok {
								semantic.ShorthandBindingSymbols[localSymbolID] = propertySymbolID
							}
							recordSymbol(propertySymbol)
						}
					}
				}
			}

			if ast.IsParameterPropertyDeclaration(node, node.Parent) {
				name := node.Name()
				if name != nil && ast.IsIdentifier(name) {
					if nameKey := nodeReference(name); nameKey != nil {
						parameterSymbol, _ := tc.GetSymbolsOfParameterPropertyDeclaration(node, name.Text())
						if parameterSymbol != nil {
							parameterSymbolID := semantic.symbolID(parameterSymbol)
							semantic.ParameterPropertySymbols[*nameKey] = parameterSymbolID
							recordSymbol(parameterSymbol)
						}
					}
				}
			}
		}

		for _, child := range getChildren(node, file) {
			visit(child)
		}
	}

	visit(file.AsNode())
}

func IsTypeFlagSet(t *checker.Type, flags checker.TypeFlags) bool {
	return t != nil && checker.Type_flags(t)&flags != 0
}

func IsIntrinsicType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsIntrinsic)
}
