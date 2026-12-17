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

// CheckContextualParameterBindings lets TypeScript assign parameter types
// before a rule queries the function body. A direct parameter lookup can
// widen a unique symbol or miss a binding default. Use GetTypeAtLocation
// so errors during type instantiation retain their source location.
func CheckContextualParameterBindings(tc *checker.Checker, fn *ast.Node) {
	fn = ast.GetReparsedNodeForNode(fn)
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
	// Checking an object can bind methods on nested initializers too. Use
	// the checker's own per-function flag, including work done by other rules.
	links := checker.Checker_nodeLinks(tc)
	if link := links.TryGet(fn); link != nil && checker.NodeLinks_flags(link)&checker.NodeCheckFlagsContextChecked != 0 {
		return
	}
	if ast.IsObjectLiteralMethod(fn) {
		// Querying a method declaration only returns its symbol type.
		tc.GetTypeAtLocation(fn.Parent)
	} else {
		tc.GetTypeAtLocation(fn)
	}
}
