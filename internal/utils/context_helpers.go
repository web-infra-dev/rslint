package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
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
	fn := node
	if !ast.IsObjectLiteralMethod(node) {
		fn = GetParentFunctionNode(node)
	}
	if fn == nil {
		return nil
	}
	// Rules on a file share the checker. Walk each enclosing chain only
	// once, including the body scan needed for a generic generator.
	resolved := rule.CachedByFile(*ctx, contextualParametersKey{}, func() *collections.Set[*ast.Node] {
		return new(collections.Set[*ast.Node])
	})
	resolveEnclosingParameters(ctx.TypeChecker, fn, resolved)
	return fn
}

func resolveEnclosingParameters(tc *checker.Checker, fn *ast.Node, resolved *collections.Set[*ast.Node]) {
	if fn == nil || !resolved.AddIfAbsent(fn) {
		return
	}
	resolveEnclosingParameters(tc, GetParentFunctionNode(fn), resolved)
	if ast.IsFunctionExpressionOrArrowFunction(fn) || ast.IsObjectLiteralMethod(fn) {
		checkContextualParameters(tc, ast.GetReparsedNodeForNode(fn))
	}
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
