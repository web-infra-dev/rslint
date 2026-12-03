package scope

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// Acquire returns the innermost scope associated with node's ESTree position.
// This is a syntactic query like SourceCode.getScope, not reference resolution:
// it does not skip type-only definitions or function bodies for parameter
// defaults. The index is built lazily for consumers that need this query.
func (m *Manager) Acquire(node *ast.Node) *Scope {
	m.ensureByBlock()
	var child *ast.Node
	for current := node; current != nil; current = current.Parent {
		if acquired := m.byBlock[current]; acquired != nil && !outsideRuntimeMethodScope(current, child) {
			return acquired
		}
		child = current
	}
	return m.Global
}

func (m *Manager) ensureByBlock() {
	if m.byBlock != nil {
		return
	}
	m.byBlock = make(map[*ast.Node]*Scope, len(m.Scopes))
	for _, current := range m.Scopes {
		if current.Block != nil {
			// A named function expression owns both a name scope and a
			// function scope. The later, inner scope is acquired first.
			m.byBlock[current.Block] = current
		}
	}
}

// EvaluationScope returns the lexical scope in which an expression at `node`
// is evaluated, matching the scope the builder walks that child in. Unlike
// [Manager.Acquire], it skips scopes whose block node syntactically contains
// expressions evaluated in an enclosing scope (class and parameter decorators,
// switch discriminants, with objects, and computed method/signature names).
func (m *Manager) EvaluationScope(node *ast.Node) *Scope {
	m.ensureByBlock()
	var child *ast.Node
	fromParamDecorator := false
	for current := node; current != nil; current = current.Parent {
		if current.Kind == ast.KindParameter && child != nil && child.Kind == ast.KindDecorator {
			fromParamDecorator = true
		}
		if acquired := m.byBlock[current]; acquired != nil {
			if fromParamDecorator && acquired.Kind == KindFunction {
				fromParamDecorator = false
			} else if !outsideEvaluationScope(current, child) {
				return acquired
			}
		}
		child = current
	}
	return m.Global
}

func outsideEvaluationScope(owner, child *ast.Node) bool {
	if child == nil {
		return false
	}
	if outsideRuntimeMethodScope(owner, child) {
		return true
	}
	switch owner.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression:
		return child.Kind == ast.KindDecorator
	case ast.KindMethodSignature:
		// scope-manager visits a computed signature key before nesting the
		// function-type scope, although `getScope` still acquires that scope.
		return child == owner.Name()
	case ast.KindSwitchStatement:
		sw := owner.AsSwitchStatement()
		return sw != nil && child == sw.Expression
	case ast.KindWithStatement:
		ws := owner.AsWithStatement()
		return ws != nil && child == ws.Expression
	case ast.KindConditionalType:
		ct := owner.AsConditionalTypeNode()
		return ct != nil && child == ct.FalseType
	default:
		return false
	}
}

// ESTree methods wrap a FunctionExpression. Their computed keys and member
// decorators sit outside that function, while parameters and their decorators
// sit inside. tsgo combines both parts into one runtime method node.
func outsideRuntimeMethodScope(method, child *ast.Node) bool {
	if child == nil {
		return false
	}
	switch method.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		return child == method.Name() || child.Kind == ast.KindDecorator
	default:
		return false
	}
}
