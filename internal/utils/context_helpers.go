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

type contextualMethodsKey struct{ object *ast.Node }

// CheckContextualParameterBindings lets TypeScript assign parameter types
// before a rule queries the function body. A direct parameter lookup can
// widen a unique symbol or miss a binding default. Use GetTypeAtLocation
// so errors during type instantiation retain their source location.
func CheckContextualParameterBindings(ctx *rule.RuleContext, fn *ast.Node) {
	isMethod := ast.IsObjectLiteralMethod(fn)
	if !isMethod && !ast.IsFunctionExpressionOrArrowFunction(fn) {
		return
	}
	// HasContextSensitiveParameters excludes generic functions. The checker
	// can still assign their parameter types through a context-sensitive yield.
	// For non-generic functions the parameter check avoids walking the body.
	if fn.TypeParameters() != nil {
		if !ctx.TypeChecker.IsContextSensitive(fn) {
			return
		}
	} else if !ast.HasContextSensitiveParameters(fn) {
		return
	}
	if isMethod {
		// Querying the method declaration only returns its symbol type.
		// Check the object once across all its methods and both rules.
		rule.CachedByFile(*ctx, contextualMethodsKey{fn.Parent}, func() *checker.Type {
			return ctx.TypeChecker.GetTypeAtLocation(fn.Parent)
		})
		return
	}
	ctx.TypeChecker.GetTypeAtLocation(fn)
}
