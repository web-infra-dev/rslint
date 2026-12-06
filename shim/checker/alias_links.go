package checker

import (
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/internal/ast"
	"github.com/microsoft/TypeScript/tsc/internal/checker"
)

// Checker_hasAliasTarget reports whether symbol already has a cached or
// compiler-synthesized aliasTarget in c.aliasSymbolLinks without mutating it.
func Checker_hasAliasTarget(c *checker.Checker, symbol *ast.Symbol) bool {
	if c == nil || symbol == nil {
		return false
	}
	links := ((*extra_Checker)(unsafe.Pointer(c))).aliasSymbolLinks.TryGet(symbol)
	return links != nil && AliasSymbolLinks_aliasTarget(links) != nil
}

// Checker_hasImmediateAliasTarget reports whether symbol already has a cached
// immediateTarget in c.aliasSymbolLinks without mutating it.
func Checker_hasImmediateAliasTarget(c *checker.Checker, symbol *ast.Symbol) bool {
	if c == nil || symbol == nil {
		return false
	}
	links := ((*extra_Checker)(unsafe.Pointer(c))).aliasSymbolLinks.TryGet(symbol)
	return links != nil && AliasSymbolLinks_immediateTarget(links) != nil
}
