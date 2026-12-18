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

// Parent links connect values checked as part of the same expression.
// Save a frame only for a function or an independent initializer.
type contextualParameters struct {
	last    *ast.Node
	scope   parameterScope
	parents []parameterScope
}

type parameterScope struct {
	function        *ast.Node
	root, container *ast.Node
	// The outermost method that needs a full check determines which object
	// to check. Unrelated properties of its ancestors stay unevaluated.
	methodRoot       *ast.Node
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

// ResolveObjectLiteralContext accepts a literal or one of its methods.
// For a nested untyped literal, push its known nil context to stop repeated
// parent walks when checking properties or parameter defaults.
func ResolveObjectLiteralContext(ctx *rule.RuleContext, node *ast.Node) (untyped, pushContext bool) {
	p := contextualParametersFor(ctx)
	p.moveTo(ctx.TypeChecker, node)
	s := &p.scope
	if ast.IsObjectLiteralMethod(node) {
		// Stay in the method. Re-entering it for every default would recheck
		// its entire parameter list each time.
		s = &p.parents[len(p.parents)-1]
	}
	return s.untyped, s.untyped && s.container != s.root
}

// Return the declaration or container that checks this value. A wrapper can
// supply a contextual type even when the container itself is untyped.
func contextualParent(node *ast.Node) (parent *ast.Node, typed bool) {
	parent = node.Parent
	for parent != nil && ast.IsOuterExpression(parent, ast.OEKParentheses|ast.OEKAssertions) {
		if ast.IsSatisfiesExpression(parent) || ast.IsAssertionExpression(parent) && !ast.IsConstAssertion(parent) {
			typed = true
		}
		node, parent = parent, parent.Parent
	}
	if parent == nil {
		return nil, typed
	}
	switch parent.Kind {
	case ast.KindPropertyAssignment:
		return parent.Parent, typed || parent.Type() != nil
	case ast.KindSpreadAssignment, ast.KindSpreadElement:
		return parent.Parent, typed
	case ast.KindBinaryExpression:
		// With no surrounding context, TypeScript uses the left operand's
		// type for the right operand of || and ??. Keep that lookup intact.
		binary := parent.AsBinaryExpression()
		fromLeft := node == binary.Right && ast.NodeKindIs(binary.OperatorToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken)
		return parent, typed || binary.Type != nil || fromLeft
	}
	return parent, typed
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
	}
	return s.untyped && parent == s.container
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
		case p.scope.container:
			if p.last == p.scope.methodRoot {
				p.scope.methodRoot, p.scope.checked = nil, false
			}
			p.scope.container, _ = contextualParent(p.last)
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
	} else if ast.IsObjectLiteralExpression(node) || ast.IsArrayLiteralExpression(node) ||
		ast.IsConditionalExpression(node) || ast.IsLogicalOrCoalescingBinaryExpression(node) {
		parent, typed := contextualParent(node)
		untyped := !typed && !ast.IsInJSFile(node) && p.scope.untypedInitializer(parent)
		nested := p.scope.container != nil && parent == p.scope.container
		if !nested || untyped != p.scope.untyped {
			if p.scope.container != nil {
				p.parents = append(p.parents, p.scope)
			}
			p.scope = parameterScope{
				function: p.scope.function,
				root:     node,
				untyped:  untyped,
				checked:  nested && p.scope.checked,
			}
		}
		p.scope.container = node
		if p.scope.methodRoot == nil && !p.scope.checked && ast.IsObjectLiteralExpression(node) && needsObjectCheck(tc, node, untyped) {
			p.scope.methodRoot = node
		}
	}
	p.last = node
}

func (s parameterScope) hasUntypedReceiver(fn *ast.Node) bool {
	if ast.IsObjectLiteralMethod(fn) {
		return s.untyped && fn.Parent == s.container
	}
	parent, typed := contextualParent(fn)
	return !typed && s.untypedInitializer(parent)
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

// TypeScript assigns a destructured parameter's type before checking its
// elements. Checking the declaration first can report errors on the raw
// type before widening or inferring a type from the binding pattern.
func hasDestructuredParameter(fn *ast.Node) bool {
	for _, param := range fn.Parameters() {
		if ast.IsBindingPattern(param.Name()) {
			return true
		}
	}
	return false
}

// A contextual return or yield can trigger binding even when every
// parameter has an annotation. Only inspect the body when that can affect
// destructuring or the parameters of a generic function.
func needsParameterBinding(tc *checker.Checker, fn *ast.Node, destructured bool) bool {
	if destructured || fn.TypeParameters() != nil {
		return tc.IsContextSensitive(fn)
	}
	return ast.HasContextSensitiveParameters(fn)
}

// A method can follow its child property in source order. Identify its
// enclosing object before descending so either order checks the tree once.
func needsObjectCheck(tc *checker.Checker, node *ast.Node, untyped bool) bool {
	for _, prop := range node.Properties() {
		if prop.Kind != ast.KindMethodDeclaration {
			continue
		}
		fn := ast.GetReparsedNodeForNode(prop)
		destructured := hasDestructuredParameter(fn)
		if (!untyped || destructured) && needsParameterBinding(tc, fn, destructured) {
			return true
		}
	}
	return false
}

// A direct parameter lookup can widen a unique symbol or miss a binding
// default, even for a destructured parameter without a contextual signature.
func (s *parameterScope) checkContextualParameters(tc *checker.Checker, fn *ast.Node) {
	method := ast.IsObjectLiteralMethod(fn)
	if fn.Flags&ast.NodeFlagsInWithStatement != 0 || method && s.checked {
		return
	}
	destructured := hasDestructuredParameter(fn)
	if !needsParameterBinding(tc, fn, destructured) {
		return
	}
	// A signature lookup bypasses the checker's ordinary contextual type
	// cache. Supply the known absence of a type for this query only, so
	// each nested method need not walk all the way back to the declaration.
	if s.untyped && s.container != s.root {
		checker.Checker_pushContextualType(tc, s.container, nil, false)
		defer checker.Checker_popContextualType(tc)
	}
	if !destructured && s.hasUntypedReceiver(fn) {
		simple := HasSimpleUntypedSignature(fn)
		if simple || method {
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
		tc.GetTypeAtLocation(s.methodRoot)
		s.checked = true
	} else {
		tc.GetTypeAtLocation(fn)
	}
}
