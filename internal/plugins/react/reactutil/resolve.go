package reactutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// ResolveIdentifierInitializer returns the value-side AST node that an
// Identifier reference is bound to, or nil when the binding cannot be
// determined.
//
// Matches upstream `eslint-plugin-react`'s `variableUtil.findVariableByName`:
// follows the first same-file value definition in source order and returns its
// `VariableDeclaration.Initializer`, stopping with nil if that first
// definition lacks an initializer (e.g. an uninitialized `var el;` before a
// conditional `var el = <div />;`) or is not a `VariableDeclaration`
// (parameter, destructuring binding, function/class/import declaration).
//
//   - When `tc` is non-nil, resolves `ident` via [utils.GetReferenceSymbol]
//     and inspects the earliest same-file value declaration on that symbol.
//     When the checker resolves a symbol, resolution stops there instead of
//     falling through past shadowing or foreign-file bindings.
//
//   - When `tc` is nil (or the checker has no symbol), resolves `ident` in
//     value space through `scopes.Declarations()` (`ResolveValueAt`), which
//     respects `var` hoisting, evaluation scopes (e.g. computed method keys),
//     function-header visibility, and lexical shadowing.
func ResolveIdentifierInitializer(ident *ast.Node, tc *checker.Checker, scopes scopeAnalysis.Provider) *ast.Node {
	if ident == nil || ident.Kind != ast.KindIdentifier {
		return nil
	}
	if tc != nil {
		if init, resolved := resolveIdentifierViaChecker(ident, tc); resolved {
			return init
		}
	}
	return resolveIdentifierViaScopes(ident, scopes)
}

// resolveIdentifierViaChecker resolves an Identifier through the
// TypeChecker. Returns (initializer, true) when the checker resolved a symbol
// — with a nil initializer when the earliest same-file value declaration is
// absent, is not a VariableDeclaration, or lacks an Initializer — so the
// caller knows not to walk past a shadowing binding. Returns (nil, false) only
// when the checker is nil or did not resolve a symbol at all.
//
// All `checker.Checker` access on rslint runs without `--type-check` is
// nil; this function MUST be defensive even though its callers already
// gate on a non-nil `tc`. The double guard keeps the file safe to call
// from any future site that forgets the gate.
func resolveIdentifierViaChecker(ident *ast.Node, tc *checker.Checker) (*ast.Node, bool) {
	if tc == nil || ident == nil {
		return nil, false
	}
	symbol := utils.GetReferenceSymbol(ident, tc)
	if symbol == nil {
		return nil, false
	}
	identSF := ast.GetSourceFileOfNode(ident)
	sameFileValueDecl := func(decl *ast.Node) bool {
		if decl == nil || (identSF != nil && ast.GetSourceFileOfNode(decl) != identSF) {
			return false
		}
		if utils.IsJSDocSyntaxNode(decl) {
			return false
		}
		switch decl.Kind {
		case ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration,
			ast.KindInterfaceDeclaration, ast.KindTypeParameter:
			return false
		}
		return true
	}
	var earliest *ast.Node
	for _, decl := range symbol.Declarations() {
		if !sameFileValueDecl(decl) {
			continue
		}
		if earliest == nil || decl.Pos() < earliest.Pos() {
			earliest = decl
		}
	}
	if earliest == nil {
		if vd := symbol.ValueDeclaration(); sameFileValueDecl(vd) {
			earliest = vd
		}
	}
	if earliest != nil && earliest.Kind == ast.KindVariableDeclaration {
		return earliest.AsVariableDeclaration().Initializer, true
	}
	return nil, true
}

// resolveIdentifierViaScopes resolves `ident` in value space using rslint's
// cached lexical scope graph (`scopes.Declarations()`). Inspects the first
// value-space declaration in source order (`variable.defs[0]` upstream) and
// stops immediately if it is not a VariableDeclaration or lacks an initializer.
func resolveIdentifierViaScopes(ident *ast.Node, scopes scopeAnalysis.Provider) *ast.Node {
	if ident == nil || ident.Kind != ast.KindIdentifier {
		return nil
	}
	manager := scopes.Declarations()
	if manager == nil {
		return nil
	}
	for _, decl := range manager.ResolveValueAt(ident, ident.AsIdentifier().Text) {
		if decl == nil || !decl.Kind.DeclaresValue() {
			continue
		}
		if decl.Kind == scope.DefVariable && decl.DefNode != nil && decl.DefNode.Kind == ast.KindVariableDeclaration {
			return decl.DefNode.AsVariableDeclaration().Initializer
		}
		return nil
	}
	return nil
}
