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

// ContextualParameters tracks functions whose parameters a rule may need.
// A type query can read a captured parameter as well as a local one, so bind
// pending functions from the outside in. A function with no queries costs
// only an entry and exit, with no contextual signature or body inference.
type ContextualParameters struct {
	pending []*ast.Node
}

func (p *ContextualParameters) Enter(fn *ast.Node) {
	if fn.Kind != ast.KindMethodDeclaration || ast.IsObjectLiteralMethod(fn) {
		p.pending = append(p.pending, fn)
	}
}

func (p *ContextualParameters) Exit(fn *ast.Node) {
	if n := len(p.pending); n != 0 && p.pending[n-1] == fn {
		p.pending = p.pending[:n-1]
	}
}

func (p *ContextualParameters) Resolve(tc *checker.Checker) {
	if len(p.pending) == 0 {
		return
	}
	for _, fn := range p.pending {
		checkContextualParameters(tc, ast.GetReparsedNodeForNode(fn))
	}
	p.pending = p.pending[:0]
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
