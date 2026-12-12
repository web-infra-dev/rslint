package cfg

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// patternReads emits what an identifier or member assignment target evaluates
// before the assigned expression when the target is also read (compound,
// logical, or update assignments, or non-plain targets).
func (b *Builder[E]) patternReads(node *ast.Node) {
	b.patternTarget(node, true)
}

// patternTarget emits evaluation of an assignment target before the RHS.
// When readsValue is false (plain `=`), member targets only evaluate their base
// receiver and key expression before the RHS — neither null-receiver dereference,
// `ToPropertyKey`, nor setters run until `PutValue` in patternWrites.
func (b *Builder[E]) patternTarget(node *ast.Node, readsValue bool) {
	if node == nil {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		// A compound-assignment or update-expression target reads the
		// variable before writing it; a plain assignment target does not,
		// but ESLint still counts naming it as a point where the enclosing
		// `try` block can throw — so the handler sees the value the target
		// had before the assignment.
		b.read(node)
		if isThrowableIdentifier(node) {
			if cf := b.catchFinally; cf == nil ||
				b.withDepth > 0 || cf.safeWrite == nil || !cf.safeWrite(node) {
				b.firstThrowableFork()
			} else if cf.activeFrame != nil && cf.activeFrame.catchEntry != nil &&
				!cf.activeFrame.thrownForked && b.cur == cf.activeFrame.catchEntry {
				cf.activeFrame.thrownForked = true
				b.emitCall(b.internCall(cf.activeFrame.finallyID, -1, nil))
			}
		}
		if b.withDepth > 0 {
			// `ResolveBinding` inside `with` invokes `HasBinding` (Proxy `has`).
			b.emitCatchThrow()
		}

	case ast.KindParenthesizedExpression:
		b.patternTarget(node.AsParenthesizedExpression().Expression, readsValue)

	case ast.KindNonNullExpression:
		b.patternTarget(node.AsNonNullExpression().Expression, readsValue)

	case ast.KindAsExpression:
		asExpr := node.AsAsExpression()
		b.patternTarget(asExpr.Expression, readsValue)
		b.visitType(asExpr.Type)

	case ast.KindSatisfiesExpression:
		satExpr := node.AsSatisfiesExpression()
		b.patternTarget(satExpr.Expression, readsValue)
		b.visitType(satExpr.Type)

	case ast.KindTypeAssertionExpression:
		taExpr := node.AsTypeAssertion()
		b.visitType(taExpr.Type)
		b.patternTarget(taExpr.Expression, readsValue)

	case ast.KindPropertyAccessExpression:
		if !readsValue && b.catchFinally != nil {
			b.expr(node.AsPropertyAccessExpression().Expression)
			return
		}
		b.expr(node)

	case ast.KindElementAccessExpression:
		if !readsValue && b.catchFinally != nil {
			access := node.AsElementAccessExpression()
			b.expr(access.Expression)
			b.expr(access.ArgumentExpression)
			return
		}
		b.expr(node)

	default:
		// Other targets fall back to general expression evaluation.
		b.expr(node)
	}
}

// emitReadWriteTargetThrow records a catch-throw point when a compound,
// logical-assignment, or update target is an identifier whose read can throw
// (TDZ, unresolved global, or `with`). Member targets already threw in
// patternReads via accessOrCall.
func (b *Builder[E]) emitReadWriteTargetThrow(node *ast.Node) {
	if !b.needsCatchThrow() {
		return
	}
	id := unwrapAssignmentTarget(node)
	if id != nil && id.Kind == ast.KindIdentifier &&
		(b.withDepth > 0 || b.safeRead == nil || !b.safeRead(id)) {
		b.emitCatchThrow()
	}
}

func unwrapAssignmentTarget(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
		case ast.KindNonNullExpression:
			node = node.AsNonNullExpression().Expression
		case ast.KindAsExpression:
			node = node.AsAsExpression().Expression
		case ast.KindSatisfiesExpression:
			node = node.AsSatisfiesExpression().Expression
		case ast.KindTypeAssertionExpression:
			node = node.AsTypeAssertion().Expression
		default:
			return node
		}
	}
	return nil
}

// patternWrites emits the write of an identifier assignment target after its
// assigned expression. Member targets write no variable, but `PutValue` on a
// member target can invoke a setter or Proxy `set` trap after the RHS runs.
func (b *Builder[E]) patternWrites(node *ast.Node) {
	if node == nil {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		if b.needsCatchThrow() && (b.withDepth > 0 || b.catchFinally.safeWrite == nil || !b.catchFinally.safeWrite(node)) {
			b.emitCatchThrow()
		}
		b.write(node)

	case ast.KindParenthesizedExpression:
		b.patternWrites(node.AsParenthesizedExpression().Expression)

	case ast.KindNonNullExpression:
		b.patternWrites(node.AsNonNullExpression().Expression)

	case ast.KindAsExpression:
		b.patternWrites(node.AsAsExpression().Expression)

	case ast.KindSatisfiesExpression:
		b.patternWrites(node.AsSatisfiesExpression().Expression)

	case ast.KindTypeAssertionExpression:
		b.patternWrites(node.AsTypeAssertion().Expression)

	default:
		b.recordThrow()
	}
}

// patternBind lays out a destructuring target the way it evaluates at run
// time, after the assigned expression has produced its value: each element in
// source order evaluates its computed key, forks around its default, and
// writes its target.
func (b *Builder[E]) patternBind(node *ast.Node) {
	if node == nil {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		b.read(node)
		if isThrowableIdentifier(node) {
			if cf := b.catchFinally; cf == nil ||
				b.withDepth > 0 || cf.safeWrite == nil || !cf.safeWrite(node) {
				b.firstThrowableFork()
			} else if cf.activeFrame != nil && cf.activeFrame.catchEntry != nil &&
				!cf.activeFrame.thrownForked && b.cur == cf.activeFrame.catchEntry {
				cf.activeFrame.thrownForked = true
				b.emitCall(b.internCall(cf.activeFrame.finallyID, -1, nil))
			}
		}
		if b.needsCatchThrow() && (b.withDepth > 0 || b.catchFinally.safeWrite == nil || !b.catchFinally.safeWrite(node)) {
			b.emitCatchThrow()
		}
		b.write(node)

	case ast.KindOmittedExpression:
		// An array hole binds nothing.

	case ast.KindParenthesizedExpression:
		b.patternBind(node.AsParenthesizedExpression().Expression)

	case ast.KindNonNullExpression:
		b.patternBind(node.AsNonNullExpression().Expression)

	case ast.KindAsExpression:
		b.patternBind(node.AsAsExpression().Expression)

	case ast.KindSatisfiesExpression:
		b.patternBind(node.AsSatisfiesExpression().Expression)

	case ast.KindTypeAssertionExpression:
		b.patternBind(node.AsTypeAssertion().Expression)

	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		// Entering a destructuring pattern validates RequireObjectCoercible /
		// GetIterator before any computed key or nested element evaluates.
		b.emitCatchThrow()
		pattern := node.AsBindingPattern()
		if pattern.Elements != nil {
			for _, element := range pattern.Elements.Nodes {
				binding := element.AsBindingElement()
				if binding == nil {
					continue
				}
				if binding.PropertyName != nil && binding.PropertyName.Kind == ast.KindComputedPropertyName {
					b.expr(binding.PropertyName.AsComputedPropertyName().Expression)
					if !b.lastSafePrimitive {
						b.emitCatchThrow()
					}
				}
				// Property lookup / iterator.next() / rest copy can throw before binding.
				b.emitCatchThrow()
				b.bindWithDefault(binding.Name(), binding.Initializer)
			}
		}
		if node.Kind == ast.KindArrayBindingPattern {
			// Array destructuring invokes IteratorClose when leaving the pattern.
			b.emitCatchThrow()
		}

	case ast.KindObjectLiteralExpression:
		b.emitCatchThrow()
		for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
			switch property.Kind {
			case ast.KindPropertyAssignment:
				assignment := property.AsPropertyAssignment()
				if name := assignment.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					b.expr(name.AsComputedPropertyName().Expression)
					if !b.lastSafePrimitive {
						b.emitCatchThrow()
					}
				}
				b.emitCatchThrow()
				b.patternBind(assignment.Initializer)
			case ast.KindShorthandPropertyAssignment:
				shorthand := property.AsShorthandPropertyAssignment()
				b.emitCatchThrow()
				b.bindWithDefault(shorthand.Name(), shorthand.ObjectAssignmentInitializer)
			case ast.KindSpreadAssignment:
				b.emitCatchThrow()
				b.patternBind(property.AsSpreadAssignment().Expression)
			}
		}

	case ast.KindArrayLiteralExpression:
		b.emitCatchThrow()
		for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
			b.emitCatchThrow()
			b.patternBind(element)
		}
		b.emitCatchThrow()

	case ast.KindSpreadElement:
		b.emitCatchThrow()
		b.patternBind(node.AsSpreadElement().Expression)

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindEqualsToken {
			b.bindWithDefault(binary.Left, binary.Right)
			return
		}
		b.expr(node)

	default:
		// A member target such as `obj.x` or `obj[k]` evaluates its receiver
		// and then performs PutValue (which can invoke a setter or Proxy trap).
		b.expr(node)
		b.emitCatchThrow()
	}
}

// bindWithDefault lays out one pattern element: a fork around the default
// value, which only runs when the incoming value is undefined, then the
// target's own binding.
func (b *Builder[E]) bindWithDefault(target *ast.Node, fallback *ast.Node) {
	if fallback != nil {
		join := b.newBlock()
		b.link(b.cur, join)
		withFallback := b.newBlock()
		b.link(b.cur, withFallback)

		b.enter(withFallback)
		b.expr(fallback)
		b.link(b.cur, join)

		b.enter(join)
	}
	b.patternBind(target)
}

// isDestructuringTarget reports whether an assignment's left-hand side is an
// object or array pattern.
func isDestructuringTarget(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	return node != nil &&
		(node.Kind == ast.KindObjectLiteralExpression || node.Kind == ast.KindArrayLiteralExpression)
}
