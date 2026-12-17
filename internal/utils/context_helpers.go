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

// ContextualParameters tracks pending bindings for the file's single AST walk.
// A query can read captured parameters as well as local ones, so resolve pending
// functions from the outside in before the first rule needs them.
type ContextualParameters struct {
	checker  *checker.Checker
	pending  []*ast.Node
	active   bool
	onDemand bool
	guarded  collections.Set[ast.Kind]
}

func ContextualParametersFor(ctx rule.RuleContext) *ContextualParameters {
	return rule.CachedByFile(ctx, contextualParametersKey{}, func() *ContextualParameters {
		return &ContextualParameters{checker: ctx.TypeChecker}
	})
}

// DeferContextualParameters is called during rule setup by rules that can
// wait until their first type query to resolve pending callback parameters.
func DeferContextualParameters(ctx rule.RuleContext) *ContextualParameters {
	p := ContextualParametersFor(ctx)
	p.onDemand = true
	return p
}

// FinishRuleSetup records whether the rule that just ran manages its own
// queries. Listener registration starts after all rules have run their setup.
func (p *ContextualParameters) FinishRuleSetup() bool {
	if p == nil || !p.onDemand {
		return false
	}
	p.onDemand = false
	p.active = true
	return true
}

// RegisterListeners attaches one parameter stack for the file's AST walk.
func (p *ContextualParameters) RegisterListeners(add func(ast.Kind, func(*ast.Node))) {
	if p == nil || !p.active {
		return
	}
	for _, kind := range []ast.Kind{ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindMethodDeclaration} {
		add(kind, p.enter)
		add(rule.ListenerOnExit(kind), p.exit)
	}
}

// GuardListeners resolves pending bindings before the first typed listener
// of each kind that does not manage its own queries. Rules with optional
// type support resolve parameters at the query itself.
func (p *ContextualParameters) GuardListeners(listeners rule.RuleListeners, add func(ast.Kind, func(*ast.Node))) {
	if p == nil || !p.active {
		return
	}
	for kind := range listeners {
		if p.guarded.AddIfAbsent(kind) {
			add(kind, p.resolveEnclosing)
		}
	}
}

func (p *ContextualParameters) enter(fn *ast.Node) {
	if !ast.IsMethodDeclaration(fn) || ast.IsObjectLiteralMethod(fn) {
		p.pending = append(p.pending, fn)
	}
}

// A lookup on an arrow or function expression binds its own parameters.
// A method declaration lookup bypasses contextual checking, so bind the
// method as well before another rule can infer its return type.
func (p *ContextualParameters) resolveEnclosing(node *ast.Node) {
	n := len(p.pending)
	if n == 0 {
		return
	}
	if p.pending[n-1] != node || ast.IsMethodDeclaration(node) {
		p.Resolve()
	} else if n > 1 {
		p.pending = p.pending[:n-1]
		p.Resolve()
		p.pending = append(p.pending, node)
	}
}

func (p *ContextualParameters) exit(fn *ast.Node) {
	if n := len(p.pending); n != 0 && p.pending[n-1] == fn {
		p.pending = p.pending[:n-1]
	}
}

func (p *ContextualParameters) Resolve() {
	if len(p.pending) == 0 {
		return
	}
	for _, fn := range p.pending {
		checkContextualParameters(p.checker, ast.GetReparsedNodeForNode(fn))
	}
	p.pending = p.pending[:0]
}

// TypeAtLocation binds the enclosing parameters before the checker can
// cache a call signature using a widened parameter type.
func (p *ContextualParameters) TypeAtLocation(node *ast.Node) *checker.Type {
	p.Resolve()
	return p.checker.GetTypeAtLocation(node)
}

func (p *ContextualParameters) ConstrainedTypeAtLocation(node *ast.Node) *checker.Type {
	p.Resolve()
	return GetConstrainedTypeAtLocation(p.checker, node)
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
