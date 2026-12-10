package cfg

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// IsRoot reports whether node owns a control-flow graph of its own.
func IsRoot(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindSourceFile,
		ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindConstructor,
		ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindClassStaticBlockDeclaration:
		return true
	case ast.KindPropertyDeclaration:
		return node.AsPropertyDeclaration().Initializer != nil
	}
	return false
}

// RootOf returns the code path root node executes in.
func RootOf(node *ast.Node) *ast.Node {
	return rootOf(node, false)
}

// SyncRootOf returns the enclosing code path root node executes in
// synchronously, treating class static blocks and static field initializers as
// part of their enclosing root while keeping functions, methods, accessors, and
// instance field initializers as separate roots.
func SyncRootOf(node *ast.Node) *ast.Node {
	return rootOf(node, true)
}

func rootOf(node *ast.Node, inlineStatic bool) *ast.Node {
	previous := node
	var decorator *ast.Node
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindDecorator {
			decorator = current
		}
		if current.Kind == ast.KindSourceFile {
			return current
		}
		if IsRoot(current) && (!inlineStatic || !isStaticClassInitializer(current)) && runsInsideRoot(current, previous, decorator) {
			return current
		}
		previous = current
	}
	return nil
}

func isStaticClassInitializer(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindClassStaticBlockDeclaration:
		return true
	case ast.KindPropertyDeclaration:
		return ast.HasStaticModifier(node) && node.AsPropertyDeclaration().Initializer != nil
	}
	return false
}

// runsInsideRoot reports whether a direct child of a code path root runs in
// that root rather than in the surrounding one. A member's name runs where the
// member is declared, and so do the decorators on the member and on each of its
// parameters.
func runsInsideRoot(root *ast.Node, child *ast.Node, decorator *ast.Node) bool {
	switch root.Kind {
	case ast.KindPropertyDeclaration:
		return root.AsPropertyDeclaration().Initializer == child
	case ast.KindClassStaticBlockDeclaration:
		return root.AsClassStaticBlockDeclaration().Body == child
	}
	if root.Name() == child {
		return false
	}
	if decorator != nil && (decorator.Parent == root || decorator.Parent == child) {
		return false
	}
	return true
}
