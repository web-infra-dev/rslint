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

	case ast.KindIdentifier:
		b.read(node)
		if isThrowableIdentifier(node) &&
			(b.safeIdentifier == nil || len(b.tryStack) != 0 && !b.safeIdentifier(node, false)) {
			b.firstThrowableFork()
		}

	case ast.KindParenthesizedExpression:
		b.expr(node.AsParenthesizedExpression().Expression)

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
		} else if b.safeIdentifier != nil && !safeOperand {
			b.firstThrowableFork()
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
		for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
			b.expr(span.AsTemplateSpan().Expression)
			allSafe = allSafe && b.lastSafePrimitive
		}
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if b.safeIdentifier != nil && !allSafe {
			b.firstThrowableFork()
		}
		b.lastSafePrimitive = true

	case ast.KindComputedPropertyName:
		b.expr(node.AsComputedPropertyName().Expression)
		safeKey := b.lastSafePrimitive
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if b.safeIdentifier != nil && !safeKey {
			b.firstThrowableFork()
		}
		b.lastSafePrimitive = false

	case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement, ast.KindJsxOpeningFragment:
		// A JSX expression invokes its implicit factory function (which can
		// throw on lookup or call). BranchAnalysis callers model JSX
		// exceptions separately so terminal attributes like `process.exit()`
		// stop execution before the factory call.
		if b.branches == nil {
			b.firstThrowableFork()
		}
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
		b.lastSafePrimitive = false

	default:
		if b.branches != nil && ast.IsTypeNode(node) && ast.IsPartOfTypeNode(node) {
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
		if b.branches != nil || b.safeIdentifier != nil {
			switch node.Kind {
			case ast.KindAwaitExpression, ast.KindSpreadElement, ast.KindSpreadAssignment,
				ast.KindDeleteExpression:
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
			if b.branches != nil || b.safeIdentifier != nil {
				b.firstThrowableFork()
			}
			b.patternBind(binary.Left)
			b.lastSafePrimitive = false
			return
		}
		b.plainTargetReads(binary.Left)
		b.expr(binary.Right)
		b.patternWrites(binary.Left)
		b.lastSafePrimitive = false

	case ast.IsAssignmentOperator(operator):
		// Compound assignment reads the target before writing it.
		b.patternReads(binary.Left)
		b.expr(binary.Right)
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
			} else if b.safeIdentifier != nil && !safe {
				b.firstThrowableFork()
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
	if b.branches != nil {
		b.firstThrowableFork()
	}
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

	b.firstThrowableFork()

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
		b.expr(typeArg)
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
		b.expr(param.Constraint)
		b.expr(param.DefaultType)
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
	b.decorators(node)
	b.typeParameters(node)
	if class.HeritageClauses != nil {
		for _, clause := range class.HeritageClauses.Nodes {
			heritage := clause.AsHeritageClause()
			if heritage == nil || heritage.Types == nil {
				continue
			}
			for _, typeNode := range heritage.Types.Nodes {
				b.expr(typeNode)
			}
			if heritage.Token == ast.KindExtendsKeyword &&
				(b.branches != nil || (b.safeIdentifier != nil && !isNullExtendsClause(heritage))) {
				b.firstThrowableFork()
			}
		}
	}
	if class.Members != nil {
		for _, member := range class.Members.Nodes {
			b.memberHeader(member)
		}
		if b.branches != nil || b.inlineStatic {
			// All computed names are evaluated before any static initializer.
			for _, member := range class.Members.Nodes {
				switch member.Kind {
				case ast.KindClassStaticBlockDeclaration:
					if b.inlineStatic {
						// Static blocks cannot target outer loops or switches.
						savedJumps := b.jumps
						b.jumps = nil
						b.statement(member.AsClassStaticBlockDeclaration().Body)
						b.jumps = savedJumps
					} else {
						b.statement(member.AsClassStaticBlockDeclaration().Body)
					}
				case ast.KindPropertyDeclaration:
					if ast.HasStaticModifier(member) {
						b.expr(member.Initializer())
					}
				}
			}
		}
	}
}

// memberHeader evaluates the parts of a class or object member that belong to
// the enclosing code path: its decorators, its computed key, and its type
// annotation. A member with a body of its own — a method, accessor, or
// property initializer — forms its own code path, so its parameters and
// return type are walked there instead; an index signature has no body, so
// its parameter and return types are walked here.
func (b *Builder[E]) memberHeader(node *ast.Node) {
	b.decorators(node)
	if ast.IsFunctionLikeDeclaration(node) {
		for _, parameter := range node.Parameters() {
			b.decorators(parameter)
		}
	}
	name := node.Name()
	if name != nil && name.Kind == ast.KindComputedPropertyName {
		b.expr(name.AsComputedPropertyName().Expression)
		safeKey := b.lastSafePrimitive
		if b.branches != nil {
			b.possibleExpressionThrow(name)
		} else if b.safeIdentifier != nil && !safeKey {
			b.firstThrowableFork()
		}
	}
	switch node.Kind {
	case ast.KindPropertyDeclaration:
		b.expr(node.AsPropertyDeclaration().Type)
	case ast.KindIndexSignature:
		for _, parameter := range node.Parameters() {
			b.expr(parameter.Type())
		}
		b.expr(node.Type())
	}
}

func (b *Builder[E]) decorators(node *ast.Node) {
	for _, decorator := range node.Decorators() {
		b.expr(decorator.AsDecorator().Expression)
		if b.safeIdentifier != nil && b.branches == nil {
			// Applying a decorator invokes it even when the expression itself
			// is a safe identifier read (for example `@decorate class C {}`).
			b.firstThrowableFork()
		}
	}
}

func isNullExtendsClause(heritage *ast.HeritageClause) bool {
	if heritage == nil || heritage.Types == nil || len(heritage.Types.Nodes) != 1 {
		return false
	}
	expr := ast.SkipParentheses(heritage.Types.Nodes[0].Expression())
	return expr != nil && expr.Kind == ast.KindNullKeyword
}
