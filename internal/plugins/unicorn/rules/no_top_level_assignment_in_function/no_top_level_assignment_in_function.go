// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_top_level_assignment_in_function

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

const messageID = "no-top-level-assignment-in-function"

func buildMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageID,
		Description: "Do not assign to top-level variable `" + name + "` from inside a function.",
		Data:        map[string]string{"name": name},
	}
}

// NoTopLevelAssignmentInFunctionRule disallows assigning to top-level variables
// declared in the current file from inside functions.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-top-level-assignment-in-function.md
var NoTopLevelAssignmentInFunctionRule = rule.Rule{
	Name:   "unicorn/no-top-level-assignment-in-function",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile == nil || ctx.SourceFile.Statements == nil || len(ctx.SourceFile.Statements.Nodes) == 0 {
			return nil
		}

		sf := ctx.SourceFile
		var exports ast.SymbolTable
		if ast.IsExternalModule(sf) {
			if sfSym := sf.AsNode().Symbol(); sfSym != nil {
				exports = sfSym.Exports()
			}
		}

		c := &topLevelWriteChecker{
			ctx:     ctx,
			locals:  sf.Locals,
			exports: exports,
		}

		visitEnter := func(node *ast.Node) {
			switch node.Kind {
			case ast.KindBinaryExpression:
				c.checkBinaryExpression(node)
			case ast.KindPrefixUnaryExpression:
				c.checkPrefixUnary(node)
			case ast.KindPostfixUnaryExpression:
				c.checkPostfixUnary(node)
			case ast.KindForInStatement, ast.KindForOfStatement:
				c.checkForInOrOf(node)
			}
		}
		visitExit := func(node *ast.Node) {
			if len(c.pending) > 0 {
				c.flushPendingBefore(node.End())
			}
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression:                      visitEnter,
			ast.KindPrefixUnaryExpression:                 visitEnter,
			ast.KindPostfixUnaryExpression:                visitEnter,
			ast.KindForInStatement:                        visitEnter,
			ast.KindForOfStatement:                        visitEnter,
			rule.ListenerOnExit(ast.KindBinaryExpression): visitExit,
			rule.ListenerOnExit(ast.KindForInStatement):   visitExit,
			rule.ListenerOnExit(ast.KindForOfStatement):   visitExit,
		}
	},
}

type topLevelWriteChecker struct {
	ctx              rule.RuleContext
	locals           ast.SymbolTable
	exports          ast.SymbolTable
	scopes           *scope.Manager
	hasTopLevelValue bool
	// pending holds matched direct targets of an enclosing destructuring
	// assignment or for-in/for-of target so inner expression writes (computed
	// keys, default-value assignments/RHS, member indices) are emitted in exact
	// source order before later siblings in the same pattern.
	pending []*ast.Node
}

func (c *topLevelWriteChecker) checkBinaryExpression(node *ast.Node) {
	bin := node.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil {
		return
	}
	op := bin.OperatorToken.Kind
	if op < ast.KindFirstAssignment || op > ast.KindLastAssignment {
		return
	}
	if op != ast.KindEqualsToken {
		c.checkSimpleTarget(bin.Left, node)
		return
	}

	target := unwrapAssignableTarget(bin.Left)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		if c.mayBeTopLevel(target.Text()) && isInsideFunction(node) {
			c.checkIdentifierWrite(target, false)
		}
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if (c.scopes == nil || c.hasTopLevelValue) && isInsideFunction(node) {
			c.checkDestructuringTarget(target)
		}
	}
}

func (c *topLevelWriteChecker) checkPrefixUnary(node *ast.Node) {
	prefix := node.AsPrefixUnaryExpression()
	if prefix == nil || (prefix.Operator != ast.KindPlusPlusToken && prefix.Operator != ast.KindMinusMinusToken) {
		return
	}
	c.checkSimpleTarget(prefix.Operand, node)
}

func (c *topLevelWriteChecker) checkPostfixUnary(node *ast.Node) {
	postfix := node.AsPostfixUnaryExpression()
	if postfix == nil || (postfix.Operator != ast.KindPlusPlusToken && postfix.Operator != ast.KindMinusMinusToken) {
		return
	}
	c.checkSimpleTarget(postfix.Operand, node)
}

func (c *topLevelWriteChecker) checkForInOrOf(node *ast.Node) {
	stmt := node.AsForInOrOfStatement()
	if stmt == nil || stmt.Initializer == nil || stmt.Initializer.Kind == ast.KindVariableDeclarationList {
		return
	}
	target := unwrapAssignableTarget(stmt.Initializer)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		if c.mayBeTopLevel(target.Text()) && isInsideFunction(node) {
			c.checkIdentifierWrite(target, false)
		}
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if (c.scopes == nil || c.hasTopLevelValue) && isInsideFunction(node) {
			c.checkDestructuringTarget(target)
		}
	}
}

func (c *topLevelWriteChecker) checkSimpleTarget(rawTarget, container *ast.Node) {
	target := unwrapAssignableTarget(rawTarget)
	if target != nil && target.Kind == ast.KindIdentifier &&
		c.mayBeTopLevel(target.Text()) && isInsideFunction(container) {
		c.checkIdentifierWrite(target, false)
	}
}

// checkDestructuringTarget walks direct targets inside an array/object
// destructuring pattern. Nested default-value `BinaryExpression(=)` nodes
// (`[a = 1] = x`, `({ p: a = 1 } = x)`, `({ p: [a] = [] } = x)`) are left to
// the KindBinaryExpression listener, guaranteeing every written identifier is
// visited once even across parentheses, TS assertions, and JSDoc casts.
func (c *topLevelWriteChecker) checkDestructuringTarget(target *ast.Node) {
	target = unwrapAssignableTarget(target)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		if c.mayBeTopLevel(target.Text()) {
			c.checkIdentifierWrite(target, true)
		}
	case ast.KindArrayLiteralExpression:
		elements := target.AsArrayLiteralExpression().Elements
		if elements == nil {
			return
		}
		for _, elem := range elements.Nodes {
			if elem == nil || elem.Kind == ast.KindOmittedExpression {
				continue
			}
			if elem.Kind == ast.KindSpreadElement {
				c.checkDestructuringTarget(elem.AsSpreadElement().Expression)
			} else {
				c.checkDestructuringTarget(elem)
			}
		}
	case ast.KindObjectLiteralExpression:
		props := target.AsObjectLiteralExpression().Properties
		if props == nil {
			return
		}
		for _, prop := range props.Nodes {
			if prop == nil {
				continue
			}
			switch prop.Kind {
			case ast.KindShorthandPropertyAssignment:
				// `({ cache } = obj)` and `({ cache = 1 } = obj)`
				if name := prop.Name(); name != nil && name.Kind == ast.KindIdentifier && c.mayBeTopLevel(name.Text()) {
					c.checkIdentifierWrite(name, true)
				}
			case ast.KindPropertyAssignment:
				// `({ key: cache } = obj)`
				c.checkDestructuringTarget(prop.AsPropertyAssignment().Initializer)
			case ast.KindSpreadAssignment:
				// `({ ...cache } = obj)`
				c.checkDestructuringTarget(prop.AsSpreadAssignment().Expression)
			}
		}
	}
}

// mayBeTopLevel is a cheap, allocation-free name-presence filter so writes to
// purely local names do not trigger full scope-tree construction. Once the
// scope graph is loaded, it checks scopes.Global directly.
func (c *topLevelWriteChecker) mayBeTopLevel(name string) bool {
	if c.scopes != nil {
		return c.hasTopLevelValue && len(c.scopes.Global.Declarations(name)) > 0
	}
	if c.locals == nil && c.exports == nil {
		return true
	}
	return c.locals.Get(name) != nil || c.exports.Get(name) != nil
}

func (c *topLevelWriteChecker) ensureScopes() bool {
	if c.scopes == nil {
		c.scopes = scopeanalysis.Declarations(c.ctx)
		for _, v := range c.scopes.Global.Vars {
			if v.Kind.DeclaresValue() {
				c.hasTopLevelValue = true
				break
			}
		}
	}
	return c.hasTopLevelValue
}

func (c *topLevelWriteChecker) checkIdentifierWrite(id *ast.Node, deferReport bool) {
	if !c.ensureScopes() {
		return
	}
	name := id.Text()
	if len(c.scopes.Global.Declarations(name)) == 0 {
		return
	}
	decls := c.scopes.ResolveValueAt(id, name)
	if len(decls) == 0 || decls[0].Scope != c.scopes.Global {
		return
	}
	if deferReport {
		c.enqueuePending(id)
		return
	}
	if len(c.pending) > 0 {
		c.flushPendingBefore(id.Pos())
	}
	c.ctx.ReportNode(id, buildMessage(name))
}

func (c *topLevelWriteChecker) enqueuePending(id *ast.Node) {
	pos := id.Pos()
	i := len(c.pending)
	for i > 0 && c.pending[i-1].Pos() > pos {
		i--
	}
	c.pending = append(c.pending, nil)
	copy(c.pending[i+1:], c.pending[i:])
	c.pending[i] = id
}

func (c *topLevelWriteChecker) flushPendingBefore(limit int) {
	n := 0
	for n < len(c.pending) && c.pending[n].Pos() < limit {
		id := c.pending[n]
		c.ctx.ReportNode(id, buildMessage(id.Text()))
		n++
	}
	if n > 0 {
		remaining := copy(c.pending, c.pending[n:])
		clear(c.pending[remaining:])
		c.pending = c.pending[:remaining]
	}
}

// unwrapAssignableTarget strips parenthesized expressions, TypeScript type and
// non-null assertions (`as`, `<T>`, `!`), and JavaScript JSDoc `@type` /
// `@satisfies` cast wrappers. Authored TypeScript `satisfies` expressions are
// intentionally kept intact.
func unwrapAssignableTarget(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression,
			ast.KindAsExpression,
			ast.KindTypeAssertionExpression,
			ast.KindNonNullExpression:
			node = node.Expression()
		case ast.KindSatisfiesExpression:
			expr := utils.JSDocTypeCastExpression(node)
			if expr == nil {
				return node
			}
			node = expr
		default:
			return node
		}
	}
	return nil
}

// isInsideFunction reports whether node lies inside a runtime function body or
// parameter list (matching ESTree's FunctionDeclaration, FunctionExpression,
// and ArrowFunctionExpression). Computed method/accessor keys and member-level
// decorators evaluate in the enclosing class/object context rather than inside
// the method function, so climbing out of them continues upward.
func isInsideFunction(node *ast.Node) bool {
	child := node
	for current := node.Parent; current != nil && current.Kind != ast.KindSourceFile; current = current.Parent {
		switch current.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction:
			if current.Body() != nil {
				return true
			}
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			if current.Body() != nil && child != current.Name() && child.Kind != ast.KindDecorator {
				return true
			}
		}
		child = current
	}
	return false
}
