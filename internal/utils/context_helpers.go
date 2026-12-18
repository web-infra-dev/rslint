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

// Parent links connect nested property values. Save a frame only across
// function boundaries or when a separate initializer hides an outer literal.
type contextualParameters struct {
	last    *ast.Node
	scope   parameterScope
	parents []parameterScope
}

type parameterScope struct {
	function *ast.Node
	// Checking the root also checks methods in its nested property values.
	root, literal    *ast.Node
	untyped, checked bool
}

func contextualParametersFor(ctx *rule.RuleContext) *contextualParameters {
	return rule.CachedByFile(*ctx, contextualParametersKey{}, func() *contextualParameters {
		return &contextualParameters{}
	})
}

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
	p := contextualParametersFor(ctx)
	p.moveTo(ctx.TypeChecker, node)
	return p.scope.function
}

// ResolveObjectLiteralContext binds enclosing parameters for all properties.
// An untyped literal has no contextual type. For a nested one, push that
// known nil type while checking its properties to stop repeated parent walks.
func ResolveObjectLiteralContext(ctx *rule.RuleContext, literal *ast.Node) (untyped, pushContext bool) {
	p := contextualParametersFor(ctx)
	p.moveTo(ctx.TypeChecker, literal)
	return p.scope.untyped, p.scope.untyped && literal != p.scope.root
}

// These wrappers pass the contextual type through to their operand.
func contextualParent(node *ast.Node) *ast.Node {
	parent := node.Parent
	for parent != nil && (ast.IsParenthesizedExpression(parent) || ast.IsNonNullExpression(parent) || ast.IsConstAssertion(parent)) {
		parent = parent.Parent
	}
	return parent
}

// The checker obtains context from an annotation on these declarations.
// A binding pattern, static property or enclosing object can supply its own
// context even when the declaration has no annotation.
func (s parameterScope) untypedInitializer(parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		return parent.Type() == nil && ast.IsIdentifier(parent.Name())
	case ast.KindPropertyDeclaration:
		return parent.Type() == nil && !ast.IsStatic(parent)
	case ast.KindExportAssignment:
		return parent.Type() == nil
	case ast.KindPropertyAssignment:
		return s.untyped && parent.Parent == s.literal && parent.Type() == nil
	}
	return false
}

func (p *contextualParameters) popScope() {
	n := len(p.parents) - 1
	p.scope, p.parents = p.parents[n], p.parents[:n]
}

func (p *contextualParameters) moveTo(tc *checker.Checker, node *ast.Node) {
	// Discard branches outside this node's range. Only a matching node
	// pointer proves shared ancestry, including for equal or reparsed spans.
	for p.last != nil && !node.Loc.ContainedBy(p.last.Loc) {
		switch p.last {
		case p.scope.function:
			p.popScope()
		case p.scope.root:
			// A saved frame in this function belongs to a separate initializer.
			if n := len(p.parents); n > 0 && p.parents[n-1].function == p.scope.function {
				p.popScope()
			} else {
				p.scope = parameterScope{function: p.scope.function}
			}
		case p.scope.literal:
			p.scope.literal = contextualParent(p.last).Parent
		}
		p.last = p.last.Parent
	}
	if p.last == node {
		return
	}
	if node.Parent == nil {
		p.scope = parameterScope{}
		p.parents = p.parents[:0]
		p.last = node
		return
	}
	// Bind captured parameters before checking an inner function.
	p.moveTo(tc, node.Parent)
	if ast.IsFunctionLikeDeclaration(node) {
		if ast.IsFunctionExpressionOrArrowFunction(node) || ast.IsObjectLiteralMethod(node) {
			p.scope.checkContextualParameters(tc, ast.GetReparsedNodeForNode(node))
		}
		p.parents = append(p.parents, p.scope)
		p.scope = parameterScope{function: node}
	} else if ast.IsObjectLiteralExpression(node) {
		parent := contextualParent(node)
		if parent == nil || !ast.IsPropertyAssignment(parent) || parent.Parent != p.scope.literal || parent.Type() != nil {
			if p.scope.literal != nil {
				p.parents = append(p.parents, p.scope)
			}
			p.scope = parameterScope{
				function: p.scope.function,
				root:     node,
				untyped:  !ast.IsInJSFile(node) && p.scope.untypedInitializer(parent),
			}
		}
		p.scope.literal = node
	}
	p.last = node
}

func (s parameterScope) hasUntypedReceiver(fn *ast.Node) bool {
	if ast.IsObjectLiteralMethod(fn) {
		return s.untyped && fn.Parent == s.literal
	}
	return s.untypedInitializer(contextualParent(fn))
}

// HasSimpleUntypedSignature reports whether a function without a contextual
// type needs only ordinary parameter binding. Annotations, binding patterns
// and defaults that can reference other code require a full signature check.
func HasSimpleUntypedSignature(fn *ast.Node) bool {
	if fn.Type() != nil || fn.TypeParameters() != nil || ast.IsInJSFile(fn) || fn.Flags&ast.NodeFlagsInWithStatement != 0 {
		return false
	}
	for _, param := range fn.Parameters() {
		if param.Type() != nil || !ast.IsIdentifier(param.Name()) ||
			(param.Initializer() != nil && !IsGuaranteedSafePrimitiveExpression(param.Initializer())) {
			return false
		}
	}
	return true
}

// A default or computed key inside a binding pattern can depend on an
// earlier element. TypeScript must bind and evaluate the pattern in order.
func bindingHasExpression(node *ast.Node) bool {
	return ast.IsComputedPropertyName(node) ||
		ast.IsBindingElement(node) && node.Initializer() != nil ||
		node.ForEachChild(bindingHasExpression)
}

func canBindMethodParametersSeparately(fn *ast.Node) bool {
	for _, param := range fn.Parameters() {
		if ast.IsBindingPattern(param.Name()) && bindingHasExpression(param.Name()) {
			return false
		}
	}
	return true
}

// A direct parameter lookup can widen a unique symbol or miss a binding
// default, even for a destructured parameter without a contextual signature.
func (s *parameterScope) checkContextualParameters(tc *checker.Checker, fn *ast.Node) {
	method := ast.IsObjectLiteralMethod(fn)
	if fn.Flags&ast.NodeFlagsInWithStatement != 0 || method && s.checked {
		return
	}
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
	// A signature lookup bypasses the checker's ordinary contextual type
	// cache. Supply the known absence of a type for this query only, so
	// each nested method need not walk all the way back to the declaration.
	if s.untyped && s.literal != s.root {
		checker.Checker_pushContextualType(tc, s.literal, nil, false)
		defer checker.Checker_popContextualType(tc)
	}
	if s.hasUntypedReceiver(fn) {
		simple := HasSimpleUntypedSignature(fn)
		if simple || method && canBindMethodParametersSeparately(fn) {
			// Check complex declarations at their own source locations. Bind
			// each parameter before the next default can read its bindings.
			for _, param := range fn.Parameters() {
				if !simple {
					checker.Checker_checkSourceElement(tc, param)
				}
				checker.Checker_assignParameterType(tc, param.Symbol(), nil)
			}
			if fn.Type() != nil {
				checker.Checker_checkSourceElement(tc, fn.Type())
			}
			return
		}
	}
	if method {
		// TypeScript binds method parameters while checking the object
		// expression. This also gives recursive types a diagnostic location.
		tc.GetTypeAtLocation(s.root)
		s.checked = true
	} else {
		tc.GetTypeAtLocation(fn)
	}
}
