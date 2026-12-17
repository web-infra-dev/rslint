package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type shadowCacheFileKey struct{}

// ShadowCacheFor returns the per-file scope-shadowing cache for ctx.SourceFile.
// Contexts without a FileCache construct a fresh cache.
func ShadowCacheFor(ctx rule.RuleContext) *ShadowCache {
	return rule.CachedByFile(ctx, shadowCacheFileKey{}, func() *ShadowCache {
		return NewShadowCache(ctx.SourceFile)
	})
}

type contextualParametersKey struct{}

// ResolveContextualParameters binds captured parameters before a type query
// can widen them. A method symbol lookup skips contextual typing, so include
// the method itself. Return the function for callers that need its signature.
func ResolveContextualParameters(ctx *rule.RuleContext, node *ast.Node) *ast.Node {
	if node == nil || node.Parent == nil || ast.IsSourceFile(node.Parent) {
		return nil
	}
	if !ast.IsObjectLiteralMethod(node) {
		node = node.Parent
	}
	enclosing := rule.CachedByFile(*ctx, contextualParametersKey{}, func() map[*ast.Node]*ast.Node {
		return make(map[*ast.Node]*ast.Node)
	})
	return resolveEnclosingParameters(ctx.TypeChecker, node, enclosing)
}

// Cache the nearest function for every ancestor on the path, including nil
// at top level. Sibling queries can stop at their first shared ancestor.
func resolveEnclosingParameters(tc *checker.Checker, node *ast.Node, enclosing map[*ast.Node]*ast.Node) *ast.Node {
	if node.Parent == nil {
		return nil
	}
	if fn, ok := enclosing[node]; ok {
		return fn
	}
	// Bind captured parameters before checking an inner function.
	fn := resolveEnclosingParameters(tc, node.Parent, enclosing)
	if ast.IsFunctionLikeDeclaration(node) {
		fn = node
		if ast.IsFunctionExpressionOrArrowFunction(node) || ast.IsObjectLiteralMethod(node) {
			checkContextualParameters(tc, ast.GetReparsedNodeForNode(node))
		}
	}
	enclosing[node] = fn
	return fn
}

// A direct parameter lookup can widen a unique symbol or miss a binding
// default, even for a destructured parameter without a contextual signature.
func checkContextualParameters(tc *checker.Checker, fn *ast.Node) {
	// HasContextSensitiveParameters excludes generic functions. The checker
	// can still assign their parameter types through a context-sensitive yield.
	// For non-generic functions the parameter check avoids walking the body.
	if fn.TypeParameters() != nil {
		if !tc.IsContextSensitive(fn) {
			return
		}
	} else if !ast.HasContextSensitiveParameters(fn) {
		return
	}
	if ast.IsObjectLiteralMethod(fn) {
		checker.Checker_checkObjectLiteralMethodParameters(tc, fn)
	} else {
		tc.GetTypeAtLocation(fn)
	}
}
