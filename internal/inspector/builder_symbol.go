package inspector

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// BuildShallowSymbolInfo builds minimal SymbolInfo for nested symbols
// Returns nil for internal/synthetic symbols (compiler-generated virtual symbols)
func (b *Builder) BuildShallowSymbolInfo(symbol *ast.Symbol) *SymbolInfo {
	if symbol == nil {
		return nil
	}

	// Skip internal symbols - they are compiler-generated virtual symbols
	if IsInternalSymbol(symbol) {
		return nil
	}

	info := &SymbolInfo{
		Name:      symbol.Name(),
		Flags:     uint32(symbol.Flags()),
		FlagNames: GetSymbolFlagNames(symbol.Flags()),
	}

	// Set Pos from declaration (for fetching full info later)
	var decl *ast.Node
	if symbol.ValueDeclaration() != nil {
		decl = symbol.ValueDeclaration()
	} else if len(symbol.Declarations()) > 0 {
		decl = symbol.Declarations()[0]
	}
	if decl != nil {
		// Use name position if available, otherwise declaration position
		if name := decl.Name(); name != nil {
			info.Pos = b.GetTokenPos(name.AsNode())
		} else {
			info.Pos = b.GetTokenPos(decl)
		}
		// Check if declaration is from external file
		declFile := ast.GetSourceFileOfNode(decl)
		if declFile != nil && declFile != b.sourceFile {
			info.FileName = declFile.FileName().AsString()
		}
	}

	return info
}

// BuildSymbolInfo builds SymbolInfo from a Symbol
// Returns nil for internal/synthetic symbols (compiler-generated virtual symbols)
func (b *Builder) BuildSymbolInfo(symbol *ast.Symbol) *SymbolInfo {
	return b.buildSymbolInfo(symbol, &inspectState{}, maxInspectDepth)
}

func hasVisibleChildSymbol(members, exports ast.SymbolTable) bool {
	for _, member := range members.All() {
		if member != nil && !IsInternalSymbol(member) {
			return true
		}
	}
	for _, exp := range exports.All() {
		if exp != nil && !IsInternalSymbol(exp) {
			return true
		}
	}
	return false
}

func (b *Builder) buildSymbolInfo(symbol *ast.Symbol, state *inspectState, depth int) *SymbolInfo {
	if symbol == nil {
		return nil
	}

	// Skip internal symbols - they are compiler-generated virtual symbols
	if IsInternalSymbol(symbol) {
		return nil
	}
	if depth <= 0 {
		return b.BuildShallowSymbolInfo(symbol)
	}
	if _, seen := state.symbols[symbol]; seen {
		return b.BuildShallowSymbolInfo(symbol)
	}

	members := symbol.Members()
	exports := symbol.Exports()
	childEntries := members.Len() + exports.Len()
	isRoot := state.symbolVisits == 0 && depth == maxInspectDepth
	hasDecl := symbol.ValueDeclaration() != nil || len(symbol.Declarations()) > 0
	remEntries := maxInspectSymbolEntries - state.symbolEntries

	if childEntries > 0 {
		if !isRoot {
			if state.symbolVisits+state.symbolReserved >= maxInspectSymbols || remEntries <= 0 {
				shallow := b.BuildShallowSymbolInfo(symbol)
				if shallow != nil && !hasDecl && hasVisibleChildSymbol(members, exports) {
					shallow.Truncated = true
				}
				return shallow
			}
			// Symbols with a declaration position can be lazy-fetched in full on
			// demand, so degrade them to a shallow stub rather than returning a
			// partial preview when their entries exceed the remaining budget.
			// Symbols without a declaration position (such as `globalThis` via
			// Type.Symbol) cannot be lazy-fetched, so keep a bounded preview.
			if hasDecl && childEntries > remEntries {
				return b.BuildShallowSymbolInfo(symbol)
			}
		}

		state.symbolVisits++
		if state.symbols == nil {
			state.symbols = make(map[*ast.Symbol]struct{})
		}
		state.symbols[symbol] = struct{}{}
		defer delete(state.symbols, symbol)
	}

	info := &SymbolInfo{
		Id:             uint64(ast.GetSymbolId(symbol)),
		Name:           symbol.Name(),
		Flags:          uint32(symbol.Flags()),
		FlagNames:      GetSymbolFlagNames(symbol.Flags()),
		CheckFlags:     uint32(symbol.CheckFlags()),
		CheckFlagNames: GetCheckFlagNames(symbol.CheckFlags()),
	}

	// Position for on-demand fetch
	var decl *ast.Node
	if symbol.ValueDeclaration() != nil {
		decl = symbol.ValueDeclaration()
	} else if len(symbol.Declarations()) > 0 {
		decl = symbol.Declarations()[0]
	}
	if decl != nil {
		if name := decl.Name(); name != nil {
			info.Pos = b.GetTokenPos(name.AsNode())
		} else {
			info.Pos = b.GetTokenPos(decl)
		}
		// Check if declaration is from external file
		declFile := ast.GetSourceFileOfNode(decl)
		if declFile != nil && declFile != b.sourceFile {
			info.FileName = declFile.FileName().AsString()
		}
	}

	// Declarations (as NodeInfo for lazy loading)
	if decls := symbol.Declarations(); len(decls) > 0 {
		info.Declarations = make([]*NodeInfo, 0, len(decls))
		for _, decl := range decls {
			info.Declarations = append(info.Declarations, b.BuildShallowNodeInfo(decl))
		}
	}

	// Value declaration (as NodeInfo for lazy loading)
	if symbol.ValueDeclaration() != nil {
		info.ValueDeclaration = b.BuildShallowNodeInfo(symbol.ValueDeclaration())
	}

	if childEntries == 0 {
		return info
	}

	// Collect up to remEntries non-internal member/export children before
	// recursing so state.symbolEntries accounts for this symbol's own emitted
	// entries upfront and truncation is strictly accurate.
	allowedEntries := remEntries
	if allowedEntries < 0 {
		allowedEntries = 0
	}
	var memberSymbols []*ast.Symbol
	if members.Len() > 0 {
		capHint := min(members.Len(), allowedEntries)
		memberSymbols = make([]*ast.Symbol, 0, capHint)
		for _, member := range members.All() {
			if member == nil || IsInternalSymbol(member) {
				continue
			}
			if len(memberSymbols) >= allowedEntries {
				info.Truncated = true
				break
			}
			memberSymbols = append(memberSymbols, member)
		}
	}
	exportBudget := allowedEntries - len(memberSymbols)
	var exportSymbols []*ast.Symbol
	if exports.Len() > 0 {
		capHint := min(exports.Len(), exportBudget)
		exportSymbols = make([]*ast.Symbol, 0, capHint)
		for _, exp := range exports.All() {
			if exp == nil || IsInternalSymbol(exp) {
				continue
			}
			if len(exportSymbols) >= exportBudget {
				info.Truncated = true
				break
			}
			exportSymbols = append(exportSymbols, exp)
		}
	}
	state.symbolEntries += len(memberSymbols) + len(exportSymbols)

	childDepth := depth - 1
	directCount := 0
	if childDepth > 0 && state.symbolVisits+state.symbolReserved < maxInspectSymbols {
		for _, member := range memberSymbols {
			if state.canVisitSymbol(member, childDepth) {
				directCount++
			}
		}
		for _, exp := range exportSymbols {
			if state.canVisitSymbol(exp, childDepth) {
				directCount++
			}
		}
	}

	reserved := state.reserveSymbolVisits(directCount)
	defer func() {
		state.symbolReserved -= reserved
	}()
	buildChild := func(child *ast.Symbol) *SymbolInfo {
		if reserved > 0 && state.canVisitSymbol(child, childDepth) {
			reserved--
			state.symbolReserved--
		}
		return b.buildSymbolInfo(child, state, childDepth)
	}

	// Members (full for detailed info, degrading to shallow when capped)
	if len(memberSymbols) > 0 {
		info.Members = make([]*SymbolInfo, 0, len(memberSymbols))
		for _, member := range memberSymbols {
			info.Members = append(info.Members, buildChild(member))
		}
	}

	// Exports (full for detailed info, degrading to shallow when capped)
	if len(exportSymbols) > 0 {
		info.Exports = make([]*SymbolInfo, 0, len(exportSymbols))
		for _, exp := range exportSymbols {
			info.Exports = append(info.Exports, buildChild(exp))
		}
	}

	return info
}
