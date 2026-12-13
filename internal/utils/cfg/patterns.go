package cfg

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// An assignment keeps its evaluated reference across the RHS or a
// destructuring default. A computed key must not replace the receiver.
type assignmentReference struct {
	target   *ast.Node
	receiver expressionValue
}

func (b *Builder[E]) readWriteTarget(node *ast.Node) assignmentReference {
	ref := b.patternTarget(node, true)
	if id := ref.target; b.needsCatchThrow() && id != nil && ast.IsIdentifier(id) &&
		(b.withDepth > 0 || b.safeRead == nil || !b.safeRead(id)) {
		b.emitCatchThrow()
	}
	return ref
}

func (b *Builder[E]) identifierTarget(node *ast.Node) {
	if !isThrowableIdentifier(node) || !b.needsThrowableFork() {
		return
	}
	if b.withDepth > 0 || b.safeWrite == nil || !b.safeWrite(node) {
		b.firstThrowableFork()
		return
	}
	if cf := b.catchFinally; cf != nil && cf.activeFrame != nil && cf.activeFrame.catchEntry != nil &&
		!cf.activeFrame.thrownForked && b.cur == cf.activeFrame.catchEntry {
		cf.activeFrame.thrownForked = true
		b.emitCall(b.internCall(cf.activeFrame.finallyID, -1, nil))
	}
}

// patternTarget emits evaluation of an assignment target before the RHS.
// When readsValue is false (plain `=`), member targets only evaluate their base
// receiver and key expression before the RHS — neither null-receiver dereference,
// `ToPropertyKey`, nor setters run until `PutValue` in patternWrites.
func (b *Builder[E]) patternTarget(node *ast.Node, readsValue bool) assignmentReference {
	ref := assignmentReference{target: node}
	if node == nil {
		return ref
	}
	switch node.Kind {
	case ast.KindIdentifier:
		// A compound-assignment or update-expression target reads the
		// variable before writing it; a plain assignment target does not,
		// but ESLint still counts naming it as a point where the enclosing
		// `try` block can throw — so the handler sees the value the target
		// had before the assignment.
		b.read(node)
		b.identifierTarget(node)
		if b.withDepth > 0 {
			// `ResolveBinding` inside `with` invokes `HasBinding` (Proxy `has`).
			b.emitCatchThrow()
		}

	case ast.KindParenthesizedExpression:
		return b.patternTarget(node.AsParenthesizedExpression().Expression, readsValue)

	case ast.KindNonNullExpression:
		return b.patternTarget(node.AsNonNullExpression().Expression, readsValue)

	case ast.KindAsExpression:
		asExpr := node.AsAsExpression()
		ref = b.patternTarget(asExpr.Expression, readsValue)
		b.visitType(asExpr.Type)

	case ast.KindSatisfiesExpression:
		satExpr := node.AsSatisfiesExpression()
		ref = b.patternTarget(satExpr.Expression, readsValue)
		b.visitType(satExpr.Type)

	case ast.KindTypeAssertionExpression:
		taExpr := node.AsTypeAssertion()
		b.visitType(taExpr.Type)
		return b.patternTarget(taExpr.Expression, readsValue)

	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if readsValue || (b.catchFinally == nil && b.dataflow == nil) {
			b.expr(node)
			return ref
		}
		b.expr(node.Expression())
		ref.receiver = b.lastValue
		if ast.IsElementAccessExpression(node) {
			b.expr(node.AsElementAccessExpression().ArgumentExpression)
		}

	default:
		// Other targets fall back to general expression evaluation.
		b.expr(node)
	}
	return ref
}

// patternWrites applies PutValue after the assigned expression has run.
func (b *Builder[E]) patternWrites(ref assignmentReference) {
	node := ref.target
	if node == nil {
		return
	}
	if ast.IsIdentifier(node) {
		if b.needsCatchThrow() && (b.withDepth > 0 || b.safeWrite == nil || !b.safeWrite(node)) {
			b.emitCatchThrow()
		}
		b.write(node)
		return
	}
	if b.dataflow != nil && ref.receiver == nullishValue && b.typeDepth == 0 {
		b.makeTypeError()
		return
	}
	// A member store can invoke a setter or a Proxy set trap.
	b.recordThrow()
}

func (b *Builder[E]) destructure(target, source *ast.Node) {
	b.expr(source)
	b.bindDestructured(target, b.bindingFacts(target, b.lastValue, source, false))
}

func nestedBinding(element *ast.Node) bool {
	target := ast.GetTargetOfBindingOrAssignmentElement(element)
	return target != nil && (ast.IsBindingPattern(target) || isDestructuringTarget(target))
}

// Check the receiver separately from keys, defaults and assignment targets,
// which patternBind evaluates in order. Branch and liveness analyses also
// allow downlevel helpers and patched iterators to throw.
func (b *Builder[E]) bindingFacts(target *ast.Node, value expressionValue, source *ast.Node, forOf bool) staticeval.BindingFacts {
	pattern := ast.SkipOuterExpressions(target, ast.OEKAll)
	if emptyObjectPattern(pattern) {
		return staticeval.BindingFacts{Safe: value&nullishValue == 0}
	}
	if b.branches != nil || b.catchFinally != nil {
		return staticeval.BindingFacts{}
	}
	if ast.IsObjectBindingPattern(pattern) && len(pattern.Elements()) == 1 &&
		pattern.Elements()[0].AsBindingElement().DotDotDotToken != nil {
		return staticeval.BindingFacts{Safe: value&(nullishValue|ownAccessors) == 0}
	}
	simple := b.intrinsicIterable(value) && !slices.ContainsFunc(ast.GetElementsOfBindingOrAssignmentPattern(pattern), nestedBinding)
	if source == nil || b.safeRead == nil && b.openCatches == 0 || simple && b.dataflow == nil {
		return staticeval.BindingFacts{Safe: simple}
	}
	var evaluator *staticeval.StaticStringEvaluator
	if b.dataflow != nil {
		// Dynamic scope can replace a key or initializer. Never prune
		// a default with a less restrictive evaluator.
		if b.withDepth != 0 || b.dataflow.Values == nil {
			return staticeval.BindingFacts{}
		}
		evaluator = b.dataflow.Values
	} else {
		evaluator = staticeval.NewStaticStringEvaluatorWithoutScope()
	}
	facts := evaluator.EvalBinding(pattern, source, forOf)
	// A built-in iterator only proves array binding safe. Object
	// patterns still read properties, including inherited getters.
	if ast.IsArrayBindingPattern(pattern) || ast.IsArrayLiteralExpression(pattern) {
		facts.Safe = facts.Safe || simple
	}
	return facts
}

func emptyObjectPattern(pattern *ast.Node) bool {
	return ast.IsObjectBindingPattern(pattern) && len(pattern.Elements()) == 0 ||
		ast.IsObjectLiteralExpression(pattern) && len(pattern.Properties()) == 0
}

func (b *Builder[E]) bindDestructured(target *ast.Node, facts staticeval.BindingFacts) {
	if !facts.Safe && (b.branches != nil || b.safeRead != nil || b.openCatches != 0) {
		b.firstThrowableFork()
	}
	if !facts.Safe || !emptyObjectPattern(ast.SkipOuterExpressions(target, ast.OEKAll)) {
		saved := b.skippedDefaults
		if b.dataflow != nil {
			b.skippedDefaults = facts.SkippedDefaults
		}
		b.patternBind(target)
		b.skippedDefaults = saved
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
		b.identifierTarget(node)
		if b.needsCatchThrow() && (b.withDepth > 0 || b.safeWrite == nil || !b.safeWrite(node)) {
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
					b.expr(binding.PropertyName)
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
					b.expr(name)
				}
				b.assignmentElement(assignment.Initializer)
			case ast.KindShorthandPropertyAssignment:
				shorthand := property.AsShorthandPropertyAssignment()
				b.emitCatchThrow()
				b.bindWithDefault(shorthand.Name(), shorthand.ObjectAssignmentInitializer)
			case ast.KindSpreadAssignment:
				b.assignmentElement(property.AsSpreadAssignment().Expression)
			}
		}

	case ast.KindArrayLiteralExpression:
		b.emitCatchThrow()
		for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
			b.assignmentElement(element)
		}
		b.emitCatchThrow()

	default:
		b.patternWrites(b.patternTarget(node, false))
	}
}

// An assignment element evaluates its destination reference before the source
// getter or iterator step. A nested pattern, in contrast, receives the value
// (including any default) before it starts evaluating its own elements.
func (b *Builder[E]) assignmentElement(target *ast.Node) {
	var fallback *ast.Node
	if ast.IsAssignmentExpression(target, true) {
		assignment := target.AsBinaryExpression()
		target, fallback = assignment.Left, assignment.Right
	} else if ast.IsSpreadElement(target) {
		target = target.AsSpreadElement().Expression
	}
	if isDestructuringTarget(target) || ast.IsOmittedExpression(target) {
		b.emitCatchThrow()
		b.bindWithDefault(target, fallback)
		return
	}
	ref := b.patternTarget(target, false)
	b.emitCatchThrow()
	b.defaultValue(fallback)
	b.patternWrites(ref)
}

func (b *Builder[E]) bindWithDefault(target *ast.Node, fallback *ast.Node) {
	b.defaultValue(fallback)
	b.patternBind(target)
}

// A default runs only when the incoming value is undefined.
func (b *Builder[E]) defaultValue(fallback *ast.Node) {
	if fallback == nil || b.skippedDefaults[fallback] {
		return
	}
	join := b.newBlock()
	b.link(b.cur, join)
	withFallback := b.newBlock()
	b.link(b.cur, withFallback)

	b.enter(withFallback)
	b.expr(fallback)
	b.link(b.cur, join)
	b.enter(join)
}

// isDestructuringTarget reports whether an assignment's left-hand side is an
// object or array pattern.
func isDestructuringTarget(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	return node != nil &&
		(node.Kind == ast.KindObjectLiteralExpression || node.Kind == ast.KindArrayLiteralExpression)
}
