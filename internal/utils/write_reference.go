package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// IsWriteReference checks if a node is a write reference (assignment target).
// This covers direct assignments, compound assignments, increment/decrement,
// destructuring patterns, and type assertion wrappers.
func IsWriteReference(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}

	parent := node.Parent

	switch parent.Kind {
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}

		switch binary.OperatorToken.Kind {
		case ast.KindEqualsToken,
			ast.KindPlusEqualsToken,
			ast.KindMinusEqualsToken,
			ast.KindAsteriskAsteriskEqualsToken,
			ast.KindAsteriskEqualsToken,
			ast.KindSlashEqualsToken,
			ast.KindPercentEqualsToken,
			ast.KindLessThanLessThanEqualsToken,
			ast.KindGreaterThanGreaterThanEqualsToken,
			ast.KindGreaterThanGreaterThanGreaterThanEqualsToken,
			ast.KindAmpersandEqualsToken,
			ast.KindBarEqualsToken,
			ast.KindCaretEqualsToken,
			ast.KindBarBarEqualsToken,
			ast.KindAmpersandAmpersandEqualsToken,
			ast.KindQuestionQuestionEqualsToken:
			return binary.Left == node
		}

	case ast.KindPostfixUnaryExpression:
		postfix := parent.AsPostfixUnaryExpression()
		if postfix == nil {
			return false
		}
		switch postfix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return postfix.Operand == node
		}

	case ast.KindPrefixUnaryExpression:
		prefix := parent.AsPrefixUnaryExpression()
		if prefix == nil {
			return false
		}
		switch prefix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return prefix.Operand == node
		}

	case ast.KindObjectBindingPattern:
		return IsBindingPatternInAssignment(parent)

	case ast.KindArrayBindingPattern:
		return IsBindingPatternInAssignment(parent)

	case ast.KindBindingElement:
		return IsWriteReference(parent)

	case ast.KindShorthandPropertyAssignment:
		shorthand := parent.AsShorthandPropertyAssignment()
		if shorthand != nil && shorthand.Name() == node {
			return IsInDestructuringAssignment(parent)
		}

	case ast.KindPropertyAssignment:
		propAssignment := parent.AsPropertyAssignment()
		if propAssignment != nil && propAssignment.Initializer == node {
			return IsInDestructuringAssignment(parent)
		}

	case ast.KindArrayLiteralExpression:
		return IsInDestructuringAssignment(parent)

	case ast.KindObjectLiteralExpression:
		return IsInDestructuringAssignment(parent)

	case ast.KindSpreadElement:
		// ...x in array destructuring assignment context
		return IsWriteReference(parent)

	case ast.KindSpreadAssignment:
		// ...x in object destructuring assignment context
		return IsInDestructuringAssignment(parent)

	case ast.KindForInStatement, ast.KindForOfStatement:
		// for (x in obj) / for (x of arr) — x is a write target
		stmt := parent.AsForInOrOfStatement()
		if stmt != nil {
			return stmt.Initializer == node
		}

	case ast.KindParenthesizedExpression:
		return IsWriteReference(parent)

	case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
		return IsWriteReference(parent)

	case ast.KindNonNullExpression:
		return IsWriteReference(parent)
	}

	return false
}

// ForEachDirectWriteTarget invokes visit for every identifier inside target
// that is directly written by an enclosing write-introducing AST node
// (assignment BinaryExpression, ++/-- PrefixUnaryExpression or
// PostfixUnaryExpression, or non-declaration ForInStatement/ForOfStatement),
// matching IsWriteReference.
//
// Pass allowDestructuring=true for plain `=` assignments and non-declaration
// for-in/for-of initializers, and false for compound assignments and ++/--
// updates. Nested assignment expressions (such as destructuring defaults
// `[a = 1] = arr`) are left to their own KindBinaryExpression callback so each
// written identifier is visited once.
func ForEachDirectWriteTarget(target *ast.Node, allowDestructuring bool, visit func(*ast.Node)) {
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		visit(target)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return
	case ast.KindParenthesizedExpression:
		if paren := target.AsParenthesizedExpression(); paren != nil {
			ForEachDirectWriteTarget(paren.Expression, allowDestructuring, visit)
		}
	case ast.KindAsExpression, ast.KindSatisfiesExpression:
		// JSDoc type/satisfies casts remain transparent for destructuring
		// containers; authored TypeScript assertions only unwrap simple
		// targets, matching IsWriteReference / IsInDestructuringAssignment.
		ForEachDirectWriteTarget(target.Expression(), allowDestructuring && IsJSDocTypeCastWrapper(target), visit)
	case ast.KindTypeAssertionExpression, ast.KindNonNullExpression:
		ForEachDirectWriteTarget(target.Expression(), false, visit)
	case ast.KindArrayLiteralExpression:
		if !allowDestructuring {
			return
		}
		arr := target.AsArrayLiteralExpression()
		if arr == nil || arr.Elements == nil {
			return
		}
		for _, elem := range arr.Elements.Nodes {
			ForEachDirectWriteTarget(elem, true, visit)
		}
	case ast.KindObjectLiteralExpression:
		if !allowDestructuring {
			return
		}
		obj := target.AsObjectLiteralExpression()
		if obj == nil || obj.Properties == nil {
			return
		}
		for _, prop := range obj.Properties.Nodes {
			ForEachDirectWriteTarget(prop, true, visit)
		}
	case ast.KindShorthandPropertyAssignment:
		if !allowDestructuring {
			return
		}
		if shorthand := target.AsShorthandPropertyAssignment(); shorthand != nil {
			if name := shorthand.Name(); name != nil && name.Kind == ast.KindIdentifier {
				visit(name)
			}
		}
	case ast.KindPropertyAssignment:
		if !allowDestructuring {
			return
		}
		if prop := target.AsPropertyAssignment(); prop != nil {
			ForEachDirectWriteTarget(prop.Initializer, true, visit)
		}
	case ast.KindSpreadElement, ast.KindSpreadAssignment:
		if !allowDestructuring {
			return
		}
		ForEachDirectWriteTarget(target.Expression(), true, visit)
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		if !allowDestructuring || !IsBindingPatternInAssignment(target) {
			return
		}
		bp := target.AsBindingPattern()
		if bp == nil || bp.Elements == nil {
			return
		}
		for _, elem := range bp.Elements.Nodes {
			if elem.Kind == ast.KindBindingElement {
				if be := elem.AsBindingElement(); be != nil {
					ForEachDirectWriteTarget(be.Name(), false, visit)
				}
			}
		}
	case ast.KindBinaryExpression:
		// Nested assignment expressions receive their own KindBinaryExpression
		// callback during AST traversal.
		return
	}
}

// AddDirectWriteTargetListeners registers listeners for the five AST node
// kinds that can introduce a direct identifier write target
// (BinaryExpression, PrefixUnaryExpression, PostfixUnaryExpression,
// ForInStatement, and ForOfStatement).
//
// For each written identifier, onTarget is called with (ident, isBareTarget):
//   - isBareTarget is true when ident sits directly in the write slot (e.g.
//     `x = 1`, `x++`, `for (x of xs)`), optionally wrapped in parentheses and at
//     most one non-null assertion (`(x) = 1`, `x! = 1`, `(x!) = 1`) — none of
//     which contain sibling runtime expressions or stacked type wrappers.
//   - isBareTarget is false when ident is reached through
//     ForEachDirectWriteTarget (destructuring patterns, type assertions, or
//     stacked non-null assertions), where callers that require source-ordered
//     diagnostics or stacked-wrapper checks may defer or inspect wrappers.
func AddDirectWriteTargetListeners(listeners rule.RuleListeners, onTarget func(node *ast.Node, isBareTarget bool)) {
	visitWrapped := func(node *ast.Node) {
		onTarget(node, false)
	}
	visitTarget := func(target *ast.Node, allowDestructuring bool) {
		if target == nil {
			return
		}
		cur := target
		sawNonNull := false
		for cur != nil {
			switch cur.Kind {
			case ast.KindParenthesizedExpression:
				cur = cur.AsParenthesizedExpression().Expression
			case ast.KindNonNullExpression:
				if sawNonNull {
					cur = nil
					break
				}
				sawNonNull = true
				cur = cur.Expression()
			default:
				goto unwrapped
			}
		}
	unwrapped:
		if cur != nil && cur.Kind == ast.KindIdentifier {
			onTarget(cur, true)
			return
		}
		if target.Kind == ast.KindPropertyAccessExpression || target.Kind == ast.KindElementAccessExpression {
			return
		}
		ForEachDirectWriteTarget(target, allowDestructuring, visitWrapped)
	}
	visitForInOf := func(node *ast.Node) {
		stmt := node.AsForInOrOfStatement()
		if stmt == nil || stmt.Initializer == nil || stmt.Initializer.Kind == ast.KindVariableDeclarationList {
			return
		}
		visitTarget(stmt.Initializer, true)
	}

	listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
		binary := node.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return
		}
		op := binary.OperatorToken.Kind
		if !ast.IsAssignmentOperator(op) {
			return
		}
		visitTarget(binary.Left, op == ast.KindEqualsToken)
	}
	listeners[ast.KindPrefixUnaryExpression] = func(node *ast.Node) {
		prefix := node.AsPrefixUnaryExpression()
		if prefix == nil || (prefix.Operator != ast.KindPlusPlusToken && prefix.Operator != ast.KindMinusMinusToken) {
			return
		}
		visitTarget(prefix.Operand, false)
	}
	listeners[ast.KindPostfixUnaryExpression] = func(node *ast.Node) {
		postfix := node.AsPostfixUnaryExpression()
		if postfix == nil || (postfix.Operator != ast.KindPlusPlusToken && postfix.Operator != ast.KindMinusMinusToken) {
			return
		}
		visitTarget(postfix.Operand, false)
	}
	listeners[ast.KindForInStatement] = visitForInOf
	listeners[ast.KindForOfStatement] = visitForInOf
}

// IsReadReference reports whether a reference-position identifier represents
// a genuine runtime read of the value it resolves to. It excludes:
//   - non-reference positions (property keys, declaration names, labels,
//     etc. — see IsNonReferenceIdentifier);
//   - type-only positions (`typeof x` in a type query, or any other spot
//     inside a type node), which never touch the value at runtime even
//     though a symbol-based reference index (e.g. ctx.Refs) still resolves
//     them to the same value symbol.
func IsReadReference(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsPartOfTypeNode(node) || ast.IsPartOfTypeQuery(node) {
		return false
	}
	return !IsNonReferenceIdentifier(node)
}

// IsBindingPatternInAssignment checks if a binding pattern is the left side of an assignment.
func IsBindingPatternInAssignment(node *ast.Node) bool {
	if node == nil {
		return false
	}

	parent := node.Parent

	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}

	if parent != nil && parent.Kind == ast.KindBinaryExpression {
		binary := parent.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			leftNode := binary.Left
			for leftNode != nil && leftNode.Kind == ast.KindParenthesizedExpression {
				parenExpr := leftNode.AsParenthesizedExpression()
				if parenExpr != nil {
					leftNode = parenExpr.Expression
				} else {
					break
				}
			}
			return leftNode == node
		}
	}

	return false
}

// isAssignmentPatternBinary reports whether expr is a plain `=` assignment
// whose left operand (unwrapping parentheses and TS assertion/non-null
// wrappers) is a left-hand-side expression, matching internal/linter's
// allowPattern transition.
func isAssignmentPatternBinary(expr *ast.BinaryExpression) bool {
	if expr == nil || expr.OperatorToken == nil || expr.OperatorToken.Kind != ast.KindEqualsToken {
		return false
	}
	left := expr.Left
	for left != nil {
		switch left.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
			left = left.Expression()
		default:
			return ast.IsLeftHandSideExpression(left)
		}
	}
	return false
}

// IsInAssignmentPattern reports whether node sits in an assignment-pattern
// context, matching internal/linter's patternVisitor / allowPattern semantics
// across destructuring targets, default-value assignments, non-declaration
// for-in/for-of initializers, and parenthesized or TypeScript assertion /
// non-null wrappers.
func IsInAssignmentPattern(node *ast.Node) bool {
	for cur := node; cur != nil; {
		parent := cur.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
			cur = parent
		case ast.KindSpreadElement, ast.KindSpreadAssignment,
			ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
			if parent.Expression() != cur {
				return false
			}
			cur = parent
		case ast.KindPropertyAssignment:
			pa := parent.AsPropertyAssignment()
			if pa == nil || pa.Initializer != cur {
				return false
			}
			cur = parent
		case ast.KindShorthandPropertyAssignment:
			spa := parent.AsShorthandPropertyAssignment()
			if spa == nil || spa.Name() != cur {
				return false
			}
			cur = parent
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			return bin != nil && bin.Left == cur && isAssignmentPatternBinary(bin)
		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := parent.AsForInOrOfStatement()
			return stmt != nil && stmt.Initializer == cur && cur.Kind != ast.KindVariableDeclarationList
		default:
			return false
		}
	}
	return false
}

// AssignmentPatternCache memoizes IsInAssignmentPattern queries across a file
// so deeply nested object/array literals and destructuring targets resolve in
// O(N) total time while performing zero allocations on shallow expressions.
type AssignmentPatternCache struct {
	memo map[*ast.Node]bool
}

// IsInAssignmentPattern reports whether node sits in an assignment-pattern
// context, matching IsInAssignmentPattern with lazy memoization for chains
// that traverse multiple enclosing containers or wrappers.
func (c *AssignmentPatternCache) IsInAssignmentPattern(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if c == nil {
		return IsInAssignmentPattern(node)
	}
	if c.memo != nil {
		if cached, ok := c.memo[node]; ok {
			return cached
		}
	}

	var chainBuf [8]*ast.Node
	chain := chainBuf[:0]
	result := false
	cur := node
	for cur != nil {
		parent := cur.Parent
		if parent == nil {
			break
		}
		var next *ast.Node
		switch parent.Kind {
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
			next = parent
		case ast.KindSpreadElement, ast.KindSpreadAssignment,
			ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
			if parent.Expression() != cur {
				goto done
			}
			next = parent
		case ast.KindPropertyAssignment:
			pa := parent.AsPropertyAssignment()
			if pa == nil || pa.Initializer != cur {
				goto done
			}
			next = parent
		case ast.KindShorthandPropertyAssignment:
			spa := parent.AsShorthandPropertyAssignment()
			if spa == nil || spa.Name() != cur {
				goto done
			}
			next = parent
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			result = bin != nil && bin.Left == cur && isAssignmentPatternBinary(bin)
			goto done
		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := parent.AsForInOrOfStatement()
			result = stmt != nil && stmt.Initializer == cur && cur.Kind != ast.KindVariableDeclarationList
			goto done
		default:
			goto done
		}
		chain = append(chain, cur)
		if c.memo != nil {
			if cached, ok := c.memo[next]; ok {
				result = cached
				goto done
			}
		}
		cur = next
	}

done:
	if len(chain) > 1 {
		if c.memo == nil {
			c.memo = make(map[*ast.Node]bool, len(chain)+1)
		}
		for _, n := range chain {
			c.memo[n] = result
		}
		if cur != nil {
			c.memo[cur] = result
		}
	}
	return result
}

// IsInDestructuringAssignment checks if a node is part of a destructuring assignment pattern.
// Walks up from the node strictly through assignment-pattern edges (nested
// array/object literals, property/spread/default targets, parentheses, and
// JavaScript JSDoc cast wrappers) to find an enclosing destructuring assignment
// or for-in/for-of loop target (e.g. [{a}] = [...] or {x: [a]} = {...}).
func IsInDestructuringAssignment(node *ast.Node) bool {
	sawContainer := false
	for current := node; current != nil; {
		if current.Kind == ast.KindArrayLiteralExpression || current.Kind == ast.KindObjectLiteralExpression {
			sawContainer = true
		}
		parent := current.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			current = parent
		case ast.KindAsExpression, ast.KindSatisfiesExpression:
			if !IsJSDocTypeCastWrapper(parent) {
				return false
			}
			current = parent
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
			ast.KindSpreadElement, ast.KindSpreadAssignment:
			current = parent
		case ast.KindPropertyAssignment:
			pa := parent.AsPropertyAssignment()
			if pa == nil || pa.Initializer != current {
				return false
			}
			current = parent
		case ast.KindShorthandPropertyAssignment:
			spa := parent.AsShorthandPropertyAssignment()
			if spa == nil || spa.Name() != current {
				return false
			}
			current = parent
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin == nil || bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken || bin.Left != current {
				return false
			}
			if sawContainer {
				return true
			}
			current = parent
		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := parent.AsForInOrOfStatement()
			return sawContainer && stmt != nil && stmt.Initializer == current
		default:
			return false
		}
	}
	return false
}

// IsDefaultValueInDestructuringAssignment checks whether node is a
// BinaryExpression(=) used as a default value inside a destructuring assignment
// target, such as `x = 5` in `[x = 5] = values` or `y = 5` in
// `({x: y = 5} = value)`.
func IsDefaultValueInDestructuringAssignment(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := node.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil || binary.OperatorToken.Kind != ast.KindEqualsToken {
		return false
	}
	// GetAssignmentTarget follows only assignment-target edges. In particular,
	// it crosses nested array/object patterns and rest elements, but stops at a
	// computed key or at the right-hand side of another default. That is the
	// same boundary ESTree uses when deciding whether this `=` is represented
	// as an AssignmentPattern rather than an AssignmentExpression.
	if node.Parent == nil {
		return false
	}
	assignmentTargetNode := node
transparentWrappers:
	for parent := assignmentTargetNode.Parent; parent != nil; parent = assignmentTargetNode.Parent {
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			assignmentTargetNode = parent
		default:
			break transparentWrappers
		}
	}

	target := ast.GetAssignmentTarget(assignmentTargetNode)
	if target == nil {
		return false
	}
	if ast.IsDestructuringAssignment(target) {
		return true
	}
	if !ast.IsForInOrOfStatement(target) {
		return false
	}
	statement := target.AsForInOrOfStatement()
	if statement == nil || statement.Initializer == nil {
		return false
	}
	initializer := ast.SkipParentheses(statement.Initializer)
	return initializer != nil &&
		(initializer.Kind == ast.KindArrayLiteralExpression || initializer.Kind == ast.KindObjectLiteralExpression)
}
