package cfg

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

func (b *Builder[E]) expr(node *ast.Node) {
	b.lastSafePrimitive = false
	if node == nil {
		return
	}
	if b.hooks.Expression != nil {
		b.hooks.Expression(b, node)
	}

	switch node.Kind {
	case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		b.lastSafePrimitive = true

	case ast.KindThisKeyword:
		if b.inDerivedCtor && !b.cur.superCalled {
			// Evaluating `this` before `super()` in a derived constructor throws ReferenceError.
			b.recordThrow()
		}

	case ast.KindSuperKeyword:
		if b.inDerivedCtor && !b.cur.superCalled &&
			node.Parent != nil && node.Parent.Kind != ast.KindCallExpression {
			// `super.prop` / `super[key]` evaluates `GetThisBinding()` before the
			// property key or assignment RHS, throwing ReferenceError before `super()`.
			b.recordThrow()
		}

	case ast.KindIdentifier:
		b.read(node)
		if isThrowableIdentifier(node) && (b.needsThrowableFork() || b.needsCatchThrow()) &&
			(b.safeRead == nil || b.withDepth > 0 || !b.safeRead(node)) {
			b.recordThrow()
		}

	case ast.KindParenthesizedExpression:
		b.expr(node.AsParenthesizedExpression().Expression)

	case ast.KindAsExpression:
		asExpr := node.AsAsExpression()
		b.expr(asExpr.Expression)
		safe := b.lastSafePrimitive
		b.visitType(asExpr.Type)
		b.lastSafePrimitive = safe

	case ast.KindSatisfiesExpression:
		satExpr := node.AsSatisfiesExpression()
		b.expr(satExpr.Expression)
		safe := b.lastSafePrimitive
		b.visitType(satExpr.Type)
		b.lastSafePrimitive = safe

	case ast.KindTypeAssertionExpression:
		taExpr := node.AsTypeAssertion()
		b.visitType(taExpr.Type)
		b.expr(taExpr.Expression)

	case ast.KindNonNullExpression:
		b.expr(node.AsNonNullExpression().Expression)

	case ast.KindBinaryExpression:
		b.binaryExpression(node)

	case ast.KindConditionalExpression:
		b.conditionalExpression(node)

	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			b.updateExpression(unary.Operand)
			b.lastSafePrimitive = false
			return
		}
		b.expr(unary.Operand)
		safeOperand := b.lastSafePrimitive
		if unary.Operator == ast.KindExclamationToken {
			b.lastSafePrimitive = true
			return
		}
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if !safeOperand {
			if b.safeRead != nil {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
		}
		b.lastSafePrimitive = safeOperand

	case ast.KindPostfixUnaryExpression:
		b.updateExpression(node.AsPostfixUnaryExpression().Operand)
		b.lastSafePrimitive = false

	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
		ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression:
		b.accessOrCall(node)
		b.lastSafePrimitive = false

	case ast.KindYieldExpression:
		b.expr(node.AsYieldExpression().Expression)
		b.makeYield()
		b.lastSafePrimitive = false

	case ast.KindClassExpression:
		b.classLike(node)
		b.lastSafePrimitive = false

	case ast.KindTemplateExpression:
		allSafe := true
		isTagged := node.Parent != nil && node.Parent.Kind == ast.KindTaggedTemplateExpression
		for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
			b.expr(span.AsTemplateSpan().Expression)
			if !b.lastSafePrimitive {
				allSafe = false
				if !isTagged && (b.safeRead != nil || b.needsCatchThrow()) {
					// An untagged template coerces each span via ToString before
					// evaluating the next span, so an exception can occur here.
					b.recordThrow()
				}
			}
		}
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if b.safeRead != nil && !allSafe {
			b.firstThrowableFork()
		}
		b.lastSafePrimitive = true

	case ast.KindComputedPropertyName:
		b.expr(node.AsComputedPropertyName().Expression)
		safeKey := b.lastSafePrimitive
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if !safeKey {
			if b.safeRead != nil {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
		}
		b.lastSafePrimitive = false

	case ast.KindJsxElement, ast.KindJsxFragment:
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
		if b.branches == nil {
			b.emitCatchThrow()
		}
		b.lastSafePrimitive = false

	case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement, ast.KindJsxOpeningFragment:
		// A JSX expression invokes its implicit factory function (which can
		// throw on lookup before attributes/children or on call after them).
		// BranchAnalysis callers model JSX exceptions separately so terminal
		// attributes like `process.exit()` stop execution before the factory call.
		if b.branches == nil {
			b.recordThrow()
		}
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
		if node.Kind == ast.KindJsxSelfClosingElement && b.branches == nil {
			b.emitCatchThrow()
		}
		b.lastSafePrimitive = false

	default:
		if ast.IsTypeNode(node) || node.Kind == ast.KindTypeParameter ||
			node.Kind == ast.KindTypeAliasDeclaration || node.Kind == ast.KindInterfaceDeclaration {
			if b.branches != nil && (!ast.IsTypeNode(node) || ast.IsPartOfTypeNode(node)) {
				return
			}
			b.typeDepth++
			node.ForEachChild(func(child *ast.Node) bool {
				b.visitUnknown(child)
				return false
			})
			b.typeDepth--
			b.lastSafePrimitive = false
			return
		}
		if IsRoot(node) {
			b.nestedFunction(node)
			b.lastSafePrimitive = false
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
		switch node.Kind {
		case ast.KindAwaitExpression, ast.KindSpreadElement, ast.KindSpreadAssignment,
			ast.KindJsxSpreadAttribute, ast.KindDeleteExpression:
			if b.branches != nil || b.safeRead != nil || b.needsCatchThrow() {
				b.possibleExpressionThrow(node)
			}
		}
		b.lastSafePrimitive = false
	}
}

// condition evaluates node while keeping its truthy and falsy continuations
// separate. A plain expr may merge short-circuit branches because its value is
// all the consumer needs; a control-flow condition cannot merge them before it
// decides which statement executes, or impossible paths can appear across the
// join (for example, the short branch of `a || b` reaching an `else` body).
func (b *Builder[E]) condition(node *ast.Node, whenTrue, whenFalse *Block[E]) {
	if node == nil {
		b.link(b.cur, whenTrue)
		b.link(b.cur, whenFalse)
		return
	}

	if truthy, known := b.truthiness(node); known {
		if truthy {
			b.link(b.cur, whenTrue)
		} else {
			b.link(b.cur, whenFalse)
		}
		return
	}

	switch node.Kind {
	case ast.KindParenthesizedExpression:
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		b.condition(node.AsParenthesizedExpression().Expression, whenTrue, whenFalse)

	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator != ast.KindExclamationToken {
			b.expr(node)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			return
		}
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		b.condition(unary.Operand, whenFalse, whenTrue)

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		operator := binary.OperatorToken.Kind
		if operator != ast.KindAmpersandAmpersandToken &&
			operator != ast.KindBarBarToken &&
			operator != ast.KindQuestionQuestionToken {
			b.expr(node)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			return
		}
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		if evaluateRight, known := b.logicalRightOperand(operator, binary.Left); known {
			if evaluateRight {
				b.condition(binary.Right, whenTrue, whenFalse)
			} else {
				b.link(b.cur, whenTrue)
				b.link(b.cur, whenFalse)
			}
			return
		}
		right := b.newBlock()
		switch operator {
		case ast.KindAmpersandAmpersandToken:
			b.condition(binary.Left, right, whenFalse)
		case ast.KindBarBarToken:
			b.condition(binary.Left, whenTrue, right)
		case ast.KindQuestionQuestionToken:
			// A non-nullish left operand may itself be truthy or falsy; a
			// nullish one evaluates the right operand.
			b.expr(binary.Left)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			b.link(b.cur, right)
		}
		b.enter(right)
		b.condition(binary.Right, whenTrue, whenFalse)

	case ast.KindConditionalExpression:
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		conditional := node.AsConditionalExpression()
		trueEntry := b.newBlock()
		falseEntry := b.newBlock()
		b.condition(conditional.Condition, trueEntry, falseEntry)
		b.enter(trueEntry)
		b.condition(conditional.WhenTrue, whenTrue, whenFalse)
		b.enter(falseEntry)
		b.condition(conditional.WhenFalse, whenTrue, whenFalse)

	default:
		b.expr(node)
		b.link(b.cur, whenTrue)
		b.link(b.cur, whenFalse)
	}
}

// visitUnknown routes a child of a node the builder has no dedicated handler
// for. Statements and expressions are handled by their own walkers so control
// flow inside them is still modelled.
func (b *Builder[E]) visitUnknown(node *ast.Node) {
	if node == nil {
		return
	}
	if ast.IsStatement(node) {
		b.statement(node)
		return
	}
	b.expr(node)
}

func (b *Builder[E]) binaryExpression(node *ast.Node) {
	binary := node.AsBinaryExpression()
	operator := binary.OperatorToken.Kind

	switch {
	case operator == ast.KindAmpersandAmpersandToken ||
		operator == ast.KindBarBarToken ||
		operator == ast.KindQuestionQuestionToken:
		if evaluateRight, known := b.logicalRightOperand(operator, binary.Left); known {
			if evaluateRight {
				b.expr(binary.Right)
			}
			b.lastSafePrimitive = false
			return
		}
		b.expr(binary.Left)
		join := b.newBlock()
		b.link(b.cur, join)
		right := b.newBlock()
		b.link(b.cur, right)
		b.enter(right)
		b.expr(binary.Right)
		b.link(b.cur, join)
		b.enter(join)
		b.lastSafePrimitive = false

	case ast.IsLogicalOrCoalescingAssignmentOperator(operator):
		// `a ||= b` reads a, then conditionally evaluates b and writes a.
		b.patternReads(binary.Left)
		b.emitReadWriteTargetThrow(binary.Left)
		join := b.newBlock()
		b.link(b.cur, join)
		right := b.newBlock()
		b.link(b.cur, right)
		b.enter(right)
		b.expr(binary.Right)
		b.patternWrites(binary.Left)
		b.link(b.cur, join)
		b.enter(join)
		b.lastSafePrimitive = false

	case operator == ast.KindEqualsToken:
		if isDestructuringTarget(binary.Left) {
			// Run-time evaluation order: the right-hand side produces the
			// value first, then the pattern binds element by element.
			b.expr(binary.Right)
			if b.branches != nil || b.safeRead != nil {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
			b.patternBind(binary.Left)
			b.lastSafePrimitive = false
			return
		}
		b.patternTarget(binary.Left, false)
		b.expr(binary.Right)
		b.patternWrites(binary.Left)
		b.lastSafePrimitive = false

	case ast.IsAssignmentOperator(operator):
		// Compound assignment reads the target before writing it.
		b.patternReads(binary.Left)
		b.emitReadWriteTargetThrow(binary.Left)
		b.expr(binary.Right)
		b.recordThrow()
		b.patternWrites(binary.Left)
		b.lastSafePrimitive = false

	default:
		b.expr(binary.Left)
		leftSafe := b.lastSafePrimitive
		b.expr(binary.Right)
		rightSafe := b.lastSafePrimitive
		switch operator {
		case ast.KindCommaToken:
			b.lastSafePrimitive = rightSafe
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
			b.lastSafePrimitive = true
		default:
			safe := operator != ast.KindInKeyword && operator != ast.KindInstanceOfKeyword && leftSafe && rightSafe
			if b.branches != nil {
				b.possibleExpressionThrow(node)
			} else if !safe {
				if b.safeRead != nil {
					b.firstThrowableFork()
				}
				b.emitCatchThrow()
			}
			b.lastSafePrimitive = safe
		}
	}
}

func (b *Builder[E]) conditionalExpression(node *ast.Node) {
	cond := node.AsConditionalExpression()
	if truthy, known := b.truthiness(cond.Condition); known {
		if truthy {
			b.expr(cond.WhenTrue)
		} else {
			b.expr(cond.WhenFalse)
		}
		return
	}
	b.expr(cond.Condition)
	testEnd := b.cur
	join := b.newBlock()

	whenTrue := b.newBlock()
	b.link(testEnd, whenTrue)
	b.enter(whenTrue)
	b.expr(cond.WhenTrue)
	trueSafe := b.lastSafePrimitive
	b.link(b.cur, join)

	whenFalse := b.newBlock()
	b.link(testEnd, whenFalse)
	b.enter(whenFalse)
	b.expr(cond.WhenFalse)
	falseSafe := b.lastSafePrimitive
	b.link(b.cur, join)

	b.enter(join)
	b.lastSafePrimitive = trueSafe && falseSafe
}

func (b *Builder[E]) updateExpression(operand *ast.Node) {
	b.patternReads(operand)
	b.emitReadWriteTargetThrow(operand)
	b.recordThrow()
	b.patternWrites(operand)
}

// accessOrCall walks a member access or call and forks around each `?.` link so
// the rest of the chain can be skipped.
func (b *Builder[E]) accessOrCall(node *ast.Node) {
	outermost := ast.IsOptionalChain(node) && ast.IsOutermostOptionalChain(node)
	if outermost {
		b.chainJoins = append(b.chainJoins, b.newBlock())
	}

	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		b.expr(node.AsPropertyAccessExpression().Expression)
		b.forkOptionalChain(node)
	case ast.KindElementAccessExpression:
		access := node.AsElementAccessExpression()
		b.expr(access.Expression)
		b.forkOptionalChain(node)
		b.expr(access.ArgumentExpression)
	case ast.KindCallExpression:
		call := node.AsCallExpression()
		if b.branches != nil && b.branches.TerminalCall != nil && b.cur.Reachable &&
			!ast.IsOptionalChain(node) && b.branches.TerminalCall(node) {
			for _, arg := range node.Arguments() {
				b.expr(arg)
			}
			b.makeUnreachable()
			return
		}
		b.expr(call.Expression)
		b.forkOptionalChain(node)
		b.typeArguments(node)
		if call.Arguments != nil {
			for _, arg := range call.Arguments.Nodes {
				b.expr(arg)
			}
		}
	case ast.KindNewExpression:
		newExpr := node.AsNewExpression()
		b.expr(newExpr.Expression)
		b.typeArguments(node)
		if newExpr.Arguments != nil {
			for _, arg := range newExpr.Arguments.Nodes {
				b.expr(arg)
			}
		}
	case ast.KindTaggedTemplateExpression:
		tagged := node.AsTaggedTemplateExpression()
		b.expr(tagged.Tag)
		b.typeArguments(node)
		b.expr(tagged.Template)
	}

	b.recordThrow()

	if b.inDerivedCtor && node.Kind == ast.KindCallExpression && b.cur.Reachable {
		if expr := node.AsCallExpression().Expression; expr != nil && expr.Kind == ast.KindSuperKeyword {
			b.cur.superCalled = true
		}
	}

	if outermost {
		join := b.chainJoins[len(b.chainJoins)-1]
		b.chainJoins = b.chainJoins[:len(b.chainJoins)-1]
		b.link(b.cur, join)
		b.enter(join)
	}
}

func (b *Builder[E]) forkOptionalChain(node *ast.Node) {
	if len(b.chainJoins) == 0 || !ast.IsOptionalChainRoot(node) {
		return
	}
	b.link(b.cur, b.chainJoins[len(b.chainJoins)-1])
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
}

// typeArguments walks an explicit `<T>` argument list, so a `typeof x` inside
// it still counts as a read even though nothing in it runs.
func (b *Builder[E]) typeArguments(node *ast.Node) {
	for _, typeArg := range node.TypeArguments() {
		b.visitType(typeArg)
	}
}

// typeParameters walks a `<T extends U = D>` declaration list, so a `typeof x`
// inside a constraint or default still counts as a read even though nothing in
// it runs.
func (b *Builder[E]) typeParameters(node *ast.Node) {
	for _, typeParam := range node.TypeParameters() {
		param := typeParam.AsTypeParameterDeclaration()
		if param == nil {
			continue
		}
		b.visitType(param.Constraint)
		b.visitType(param.DefaultType)
	}
}

// nestedFunction keeps evaluating the parts of a nested function that belong to
// the enclosing code path — a computed member name and decorators — while its
// parameters and body form their own code path root.
func (b *Builder[E]) nestedFunction(node *ast.Node) {
	b.memberHeader(node)
}

func (b *Builder[E]) classLike(node *ast.Node) {
	class := node.ClassLikeData()
	if class == nil {
		return
	}
	hasDecorators := b.decorators(node)
	b.typeParameters(node)
	if class.HeritageClauses != nil {
		for _, clause := range class.HeritageClauses.Nodes {
			heritage := clause.AsHeritageClause()
			if heritage == nil || heritage.Types == nil {
				continue
			}
			for _, typeNode := range heritage.Types.Nodes {
				if heritage.Token == ast.KindImplementsKeyword {
					b.visitType(typeNode)
				} else {
					b.expr(typeNode)
				}
			}
			if heritage.Token == ast.KindExtendsKeyword {
				if b.branches != nil || (b.safeRead != nil && !isNullExtendsClause(heritage)) {
					b.firstThrowableFork()
				}
				if !isNullExtendsClause(heritage) {
					b.emitCatchThrow()
				}
			}
		}
	}
	if class.Members != nil {
		for _, member := range class.Members.Nodes {
			if b.memberHeader(member) {
				hasDecorators = true
			}
		}
		if b.branches != nil || b.inlineStatic {
			// All computed names are evaluated before any static initializer.
			// Static blocks and static field initializers bind `this` to the class
			// itself, not to an enclosing derived constructor.
			savedInDerivedCtor := b.inDerivedCtor
			b.inDerivedCtor = false
			staticMayMutateClass := hasDecorators
			for _, member := range class.Members.Nodes {
				switch member.Kind {
				case ast.KindClassStaticBlockDeclaration:
					staticMayMutateClass = true
					if b.inlineStatic {
						// Static blocks cannot target outer loops or switches.
						savedJumps := b.jumps
						b.jumps = nil
						b.statement(member.AsClassStaticBlockDeclaration().Body)
						b.jumps = savedJumps
					} else {
						b.statement(member.AsClassStaticBlockDeclaration().Body)
					}
					if hasDecorators && b.branches == nil {
						b.recordThrow()
					}
				case ast.KindPropertyDeclaration:
					if ast.HasStaticModifier(member) {
						init := member.Initializer()
						beforeThrows := b.throwPoints
						b.expr(init)
						if init != nil && b.throwPoints != beforeThrows {
							staticMayMutateClass = true
						}
						// `DefineField` (`CreateDataPropertyOrThrow`) can throw
						// if a static block, decorator, or prior initializer froze,
						// sealed, or locked a property on the class constructor.
						if staticMayMutateClass && b.branches == nil {
							b.recordThrow()
						}
					}
				}
			}
			b.inDerivedCtor = savedInDerivedCtor
		}
	}
	if hasDecorators && b.branches == nil {
		// Class decorators and Stage 3 decorator initializers can run and throw
		// after static class initializers complete.
		b.recordThrow()
	}
}

// memberHeader evaluates the parts of a class or object member that belong to
// the enclosing code path: its decorators, its computed key, and its type
// annotation. A member with a body of its own — a method, accessor, or
// property initializer — forms its own code path, so its parameters and
// return type are walked there instead; an index signature has no body, so
// its parameter and return types are walked here.
func (b *Builder[E]) memberHeader(node *ast.Node) bool {
	hasDecorators := b.decorators(node)
	if ast.IsFunctionLikeDeclaration(node) {
		for _, parameter := range node.Parameters() {
			if b.decorators(parameter) {
				hasDecorators = true
			}
		}
	}
	name := node.Name()
	if name != nil && name.Kind == ast.KindComputedPropertyName {
		keyExpr := name.AsComputedPropertyName().Expression
		b.expr(keyExpr)
		safeKey := b.lastSafePrimitive
		if b.branches != nil {
			b.possibleExpressionThrow(name)
		} else {
			if !safeKey {
				if b.safeRead != nil {
					b.firstThrowableFork()
				}
				b.emitCatchThrow()
			} else if ast.HasStaticModifier(node) && staticKeyCanBePrototype(keyExpr) {
				// Static computed key evaluating to `"prototype"` throws TypeError.
				b.recordThrow()
			}
		}
	}
	switch node.Kind {
	case ast.KindPropertyDeclaration:
		b.visitType(node.AsPropertyDeclaration().Type)
	case ast.KindIndexSignature:
		for _, parameter := range node.Parameters() {
			b.visitType(parameter.Type())
		}
		b.visitType(node.Type())
	}
	return hasDecorators
}

func staticKeyCanBePrototype(expr *ast.Node) bool {
	for expr != nil {
		switch expr.Kind {
		case ast.KindParenthesizedExpression:
			expr = expr.AsParenthesizedExpression().Expression
		case ast.KindAsExpression:
			expr = expr.AsAsExpression().Expression
		case ast.KindSatisfiesExpression:
			expr = expr.AsSatisfiesExpression().Expression
		case ast.KindTypeAssertionExpression:
			expr = expr.AsTypeAssertion().Expression
		case ast.KindNonNullExpression:
			expr = expr.AsNonNullExpression().Expression
		case ast.KindStringLiteral:
			return expr.AsStringLiteral().Text == "prototype"
		case ast.KindNoSubstitutionTemplateLiteral:
			return expr.AsNoSubstitutionTemplateLiteral().Text == "prototype"
		case ast.KindNumericLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
			return false
		default:
			return true
		}
	}
	return false
}

func (b *Builder[E]) decorators(node *ast.Node) bool {
	decorators := node.Decorators()
	for _, decorator := range decorators {
		b.expr(decorator.AsDecorator().Expression)
		if b.branches == nil {
			// Applying a decorator invokes it even when the expression itself
			// is a safe identifier read (for example `@decorate class C {}`).
			if b.safeRead != nil {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
		}
	}
	return len(decorators) > 0
}

func isNullExtendsClause(heritage *ast.HeritageClause) bool {
	if heritage == nil || heritage.Types == nil || len(heritage.Types.Nodes) != 1 {
		return false
	}
	expr := ast.SkipParentheses(heritage.Types.Nodes[0].Expression())
	return expr != nil && expr.Kind == ast.KindNullKeyword
}
