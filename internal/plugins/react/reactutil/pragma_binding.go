package reactutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// IsDestructuredFromPragmaImport mirrors upstream eslint-plugin-react's
// `lib/util/isDestructuredFromPragmaImport.js`: reports whether the
// Identifier `ident` (a bare callee like `memo`) was bound from the
// pragma module. Returns true when ident's local binding originated from
// any of:
//
//   - `import { memo } from 'react'` (named import)
//   - `import { memo as m } from 'react'` (named-import rename — checks
//     the imported name, not the local alias)
//   - `import * as React from 'react'`'s namespace + `const memo = React.memo`
//   - `const { memo } = React` (object destructure of the pragma binding)
//   - `const memo = React.memo` (member access via pragma binding)
//   - `const { memo } = require('react')` (require destructure)
//   - `const memo = require('react').memo` (require member access)
//
// `pragma` is the React pragma name (e.g. "React") — the comparison
// against ImportDeclaration / require argument uses
// `ecmascript.StringToLowerCase(pragma)` to match upstream's
// `pragma.toLocaleLowerCase()` semantic. `tc` may be nil — when no TypeChecker
// is available the function uses rslint's shared lexical scope model so every
// local binding shape is resolved before checking its import origin.
func IsDestructuredFromPragmaImport(
	ident *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier {
		return false
	}
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	pragmaLower := ecmascript.StringToLowerCase(pragma)

	if tc == nil {
		return sourceOnlyPragmaBinding(ident, pragma, pragmaLower, scopes)
	}

	symbol := tc.GetSymbolAtLocation(ident)
	if symbol == nil {
		return false
	}

	return isDestructuredFromPragmaSymbol(symbol, pragma, pragmaLower)
}

func isDestructuredFromPragmaDeclaration(decl *ast.Node, pragma, pragmaLower string) bool {
	if decl == nil {
		return false
	}
	if decl.Kind == ast.KindImportDeclaration {
		return importDeclarationFromPragma(decl, pragmaLower)
	}
	if decl.Kind == ast.KindImportSpecifier || decl.Kind == ast.KindImportClause ||
		decl.Kind == ast.KindNamespaceImport {
		for parent := decl.Parent; parent != nil; parent = parent.Parent {
			if parent.Kind == ast.KindImportDeclaration {
				return importDeclarationFromPragma(parent, pragmaLower)
			}
		}
		return false
	}
	return isDestructuredFromPragmaDefinition(decl, pragma, pragmaLower)
}

func isDestructuredFromPragmaDefinition(decl *ast.Node, pragma, pragmaLower string) bool {
	switch decl.Kind {
	case ast.KindBindingElement:
		varDecl := findEnclosingVariableDeclaration(decl)
		if varDecl == nil {
			return false
		}
		return initializerMatchesPragma(varDecl.AsVariableDeclaration().Initializer, pragma, pragmaLower)
	case ast.KindVariableDeclaration:
		return initializerMatchesPragma(decl.AsVariableDeclaration().Initializer, pragma, pragmaLower)
	}
	return false
}

func importDeclarationFromPragma(decl *ast.Node, pragmaLower string) bool {
	if decl == nil || decl.Kind != ast.KindImportDeclaration {
		return false
	}
	moduleSpecifier := decl.AsImportDeclaration().ModuleSpecifier
	return moduleSpecifier != nil && moduleSpecifier.Kind == ast.KindStringLiteral &&
		moduleSpecifier.Text() == pragmaLower
}

func isDestructuredFromPragmaSymbol(symbol *ast.Symbol, pragma, pragmaLower string) bool {
	if symbol == nil {
		return false
	}

	// This checker-only fallback has no reference scope with which to model
	// ESLint's definitions. Preserve the declaration order supplied by the
	// checker instead of comparing Pos values from potentially different files.
	for i := len(symbol.Declarations()) - 1; i >= 0; i-- {
		if declaration := symbol.Declarations()[i]; declaration != nil {
			return isDestructuredFromPragmaDeclaration(declaration, pragma, pragmaLower)
		}
	}
	if symbol.ValueDeclaration() != nil {
		return isDestructuredFromPragmaDeclaration(symbol.ValueDeclaration(), pragma, pragmaLower)
	}
	return false
}

func sourceOnlyPragmaBinding(ident *ast.Node, pragma, pragmaLower string, scopes scopeAnalysis.Provider) bool {
	sourceFile := ast.GetSourceFileOfNode(ident)
	if sourceFile == nil {
		return false
	}
	manager := scopes.Get(scope.Options{
		CollectReferences: true,
		ReferenceNames:    map[string]struct{}{ident.AsIdentifier().Text: {}},
	})
	for _, reference := range manager.References {
		if reference.Identifier != ident {
			continue
		}
		var declaration *scope.Variable
		for i := len(reference.Declarations) - 1; i >= 0; i-- {
			if reference.Declarations[i] != nil {
				declaration = reference.Declarations[i]
				break
			}
		}
		if declaration == nil {
			return false
		}
		if declaration.Kind != scope.DefImport && declaration.Kind != scope.DefVariable {
			return false
		}
		return isDestructuredFromPragmaDeclaration(declaration.DefNode, pragma, pragmaLower)
	}
	return false
}

// findEnclosingVariableDeclaration walks up from a BindingElement to its
// enclosing VariableDeclaration, or nil when not found (e.g. parameter
// bindings, which are not pragma imports).
func findEnclosingVariableDeclaration(node *ast.Node) *ast.Node {
	for p := node.Parent; p != nil; p = p.Parent {
		switch p.Kind {
		case ast.KindVariableDeclaration:
			return p
		case ast.KindParameter, ast.KindFunctionDeclaration,
			ast.KindArrowFunction, ast.KindFunctionExpression,
			ast.KindMethodDeclaration:
			return nil
		}
	}
	return nil
}

// initializerMatchesPragma reports whether the given initializer
// expression evaluates to the pragma binding (or to a property of it).
// Mirrors the four init shapes upstream's helper inspects.
func initializerMatchesPragma(init *ast.Node, pragma, pragmaLower string) bool {
	if init == nil {
		return false
	}
	init = utils.ESTreeRuntimeExpression(init)

	// `init` is the pragma identifier itself (`= React`).
	if init.Kind == ast.KindIdentifier && init.AsIdentifier().Text == pragma {
		return true
	}

	// `init` is `pragma.something` — `= React.memo`.
	if init.Kind == ast.KindPropertyAccessExpression || init.Kind == ast.KindElementAccessExpression {
		if ast.IsOptionalChain(init) {
			return false
		}
		var obj *ast.Node
		if init.Kind == ast.KindPropertyAccessExpression {
			obj = init.AsPropertyAccessExpression().Expression
		} else {
			obj = init.AsElementAccessExpression().Expression
		}
		obj = utils.ESTreeRuntimeExpression(obj)
		if obj != nil && obj.Kind == ast.KindIdentifier && obj.AsIdentifier().Text == pragma {
			return true
		}
		// `init` is `require('react').memo` — member access on a
		// require call.
		if obj != nil && obj.Kind == ast.KindCallExpression && isRequireCallOfPragma(obj, pragmaLower) {
			return true
		}
	}

	// `init` is `require('react')` directly (destructure case).
	if init.Kind == ast.KindCallExpression && isRequireCallOfPragma(init, pragmaLower) {
		return true
	}

	return false
}

// isRequireCallOfPragma reports whether `call` is `require('<pragmaLower>')`.
// Upstream's helper checks `callee.name === 'require'` and
// `arguments[0].value === pragma.toLocaleLowerCase()`.
func isRequireCallOfPragma(call *ast.Node, pragmaLower string) bool {
	if call == nil || call.Kind != ast.KindCallExpression || ast.IsOptionalChain(call) {
		return false
	}
	c := call.AsCallExpression()
	callee := utils.ESTreeRuntimeExpression(c.Expression)
	if callee == nil || callee.Kind != ast.KindIdentifier ||
		callee.AsIdentifier().Text != "require" {
		return false
	}
	if c.Arguments == nil || len(c.Arguments.Nodes) == 0 {
		return false
	}
	arg := utils.ESTreeRuntimeExpression(c.Arguments.Nodes[0])
	if arg == nil || arg.Kind != ast.KindStringLiteral {
		return false
	}
	return arg.AsStringLiteral().Text == pragmaLower
}
