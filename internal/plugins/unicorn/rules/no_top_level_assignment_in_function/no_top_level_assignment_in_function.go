// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_top_level_assignment_in_function

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	messageID = "no-top-level-assignment-in-function"

	// TypeScript allows parenthesized expressions, type assertions (`as` / `<T>`),
	// and non-null assertions (`!`) as assignment targets, whereas `satisfies`
	// is only unwrapped when it comes from a JavaScript JSDoc cast wrapper.
	assignableTargetWrappers = ast.OEKParentheses | ast.OEKTypeAssertions | ast.OEKNonNullAssertions

	// Only value-space declarations and aliases (imports) can be referenced by
	// a runtime assignment. Type-only declarations such as interfaces, type
	// aliases, and non-instantiated namespaces are excluded.
	topLevelValueMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsAlias
)

func buildMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageID,
		Description: "Do not assign to top-level variable `" + name + "` from inside a function.",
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
		if ctx.SourceFile == nil || ctx.Refs == nil {
			return nil
		}
		if ctx.SourceFile.Statements == nil || len(ctx.SourceFile.Statements.Nodes) == 0 {
			return nil
		}

		sf := ctx.SourceFile
		sfNode := sf.AsNode()
		locals := sf.Locals

		var exports ast.SymbolTable
		var defaultExportName string
		if ast.IsExternalModule(sf) {
			if sfSym := sfNode.Symbol(); sfSym != nil {
				exports = sfSym.Exports()
				if defSym := exports.Get(ast.InternalSymbolNameDefault); defSym != nil && defSym.Flags()&topLevelValueMeaning != 0 {
					if localSym := binder.GetLocalSymbolForExportDefault(defSym); localSym != nil {
						defaultExportName = localSym.Name()
					}
				}
			}
		}

		// Skip files with no top-level value or import declarations (e.g. type-only
		// modules, barrel re-exports, or declaration-less scripts).
		if defaultExportName == "" && !hasAnyValueOrAliasSymbol(locals) && !hasAnyValueOrAliasSymbol(exports) {
			return nil
		}

		c := &topLevelWriteChecker{
			ctx:               ctx,
			sfNode:            sfNode,
			locals:            locals,
			exports:           exports,
			defaultExportName: defaultExportName,
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression:       c.checkBinaryExpression,
			ast.KindPrefixUnaryExpression:  c.checkPrefixUnary,
			ast.KindPostfixUnaryExpression: c.checkPostfixUnary,
			ast.KindForInStatement:         c.checkForInOrOf,
			ast.KindForOfStatement:         c.checkForInOrOf,
		}
	},
}

type topLevelWriteChecker struct {
	ctx               rule.RuleContext
	sfNode            *ast.Node
	locals            ast.SymbolTable
	exports           ast.SymbolTable
	defaultExportName string
}

func (c *topLevelWriteChecker) checkBinaryExpression(node *ast.Node) {
	bin := node.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil {
		return
	}
	op := bin.OperatorToken.Kind
	if !ast.IsAssignmentOperator(op) {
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
		if !c.hasCandidate(target.Text()) || !isInsideFunction(node) {
			return
		}
		if node.Parent != nil && node.Parent.Kind != ast.KindExpressionStatement &&
			utils.IsDefaultValueInDestructuringAssignment(node) {
			return
		}
		c.checkIdentifierWrite(target)
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if !isInsideFunction(node) {
			return
		}
		// Default-value assignments inside destructuring (`[a = 1] = x`,
		// `({ p: a = 1 } = x)`) are checked in source order by the
		// enclosing destructuring assignment or for-in/for-of listener.
		if node.Parent != nil && node.Parent.Kind != ast.KindExpressionStatement &&
			utils.IsDefaultValueInDestructuringAssignment(node) {
			return
		}
		c.checkWriteTarget(target)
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
		if c.hasCandidate(target.Text()) && isInsideFunction(node) {
			c.checkIdentifierWrite(target)
		}
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if isInsideFunction(node) {
			c.checkWriteTarget(target)
		}
	}
}

func (c *topLevelWriteChecker) checkSimpleTarget(rawTarget, container *ast.Node) {
	target := unwrapAssignableTarget(rawTarget)
	if target != nil && target.Kind == ast.KindIdentifier &&
		c.hasCandidate(target.Text()) && isInsideFunction(container) {
		c.checkIdentifierWrite(target)
	}
}

// checkWriteTarget walks assignment targets (simple identifiers, nested
// array/object destructuring patterns, and default-value assignments inside
// destructuring) in source order and checks each written identifier.
func (c *topLevelWriteChecker) checkWriteTarget(target *ast.Node) {
	target = unwrapAssignableTarget(target)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		if c.hasCandidate(target.Text()) {
			c.checkIdentifierWrite(target)
		}
	case ast.KindBinaryExpression:
		bin := target.AsBinaryExpression()
		if bin != nil && bin.OperatorToken != nil && bin.OperatorToken.Kind == ast.KindEqualsToken {
			c.checkWriteTarget(bin.Left)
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
				c.checkWriteTarget(elem.AsSpreadElement().Expression)
			} else {
				c.checkWriteTarget(elem)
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
				if name := prop.Name(); name != nil && name.Kind == ast.KindIdentifier && c.hasCandidate(name.Text()) {
					c.checkIdentifierWrite(name)
				}
			case ast.KindPropertyAssignment:
				// `({ key: cache } = obj)`
				c.checkWriteTarget(prop.AsPropertyAssignment().Initializer)
			case ast.KindSpreadAssignment:
				// `({ ...cache } = obj)`
				c.checkWriteTarget(prop.AsSpreadAssignment().Expression)
			}
		}
	}
}

func (c *topLevelWriteChecker) hasCandidate(name string) bool {
	if sym := c.locals.Get(name); sym != nil && sym.Flags()&topLevelValueMeaning != 0 {
		return true
	}
	if sym := c.exports.Get(name); sym != nil && sym.Flags()&topLevelValueMeaning != 0 {
		return true
	}
	return c.defaultExportName != "" && name == c.defaultExportName
}

func (c *topLevelWriteChecker) checkIdentifierWrite(id *ast.Node) {
	sym := c.ctx.Refs.ResolveInFile(id)
	if !isTopLevelVariableSymbol(sym, id, c.sfNode) {
		return
	}
	c.ctx.ReportNode(id, buildMessage(id.Text()))
}

func hasAnyValueOrAliasSymbol(table ast.SymbolTable) bool {
	for i := range table.Len() {
		if sym := table.SymbolAt(i); sym != nil && sym.Flags()&topLevelValueMeaning != 0 {
			return true
		}
	}
	return false
}

func unwrapAssignableTarget(node *ast.Node) *ast.Node {
	for node != nil {
		if ast.IsOuterExpression(node, assignableTargetWrappers) {
			node = node.Expression()
			continue
		}
		if node.Kind == ast.KindSatisfiesExpression && utils.IsJSDocTypeCastWrapper(node) {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

// isTopLevelVariableSymbol reports whether sym has an authored top-level value
// declaration in sfNode that id actually binds to (rather than a class
// declaration's immutable inner class-scope binding).
func isTopLevelVariableSymbol(sym *ast.Symbol, id, sfNode *ast.Node) bool {
	if sym == nil {
		return false
	}
	hasTopLevelDecl := false
	for _, decl := range sym.Declarations() {
		if decl != nil && decl.Kind == ast.KindClassDeclaration && isInsideClassScope(id, decl) {
			// A class declaration creates a separate immutable inner binding
			// inside its own heritage clauses and body; writes there target
			// that inner binding even if the class merges with a namespace.
			return false
		}
		if !hasTopLevelDecl && isTopLevelDeclaration(decl, sfNode) {
			hasTopLevelDecl = true
		}
	}
	return hasTopLevelDecl
}

func isTopLevelDeclaration(decl, sfNode *ast.Node) bool {
	if decl == nil || decl.Kind == ast.KindSourceFile {
		return false
	}
	switch decl.Kind {
	case ast.KindVariableDeclaration, ast.KindBindingElement:
		declList := utils.GetDeclListForSymbolDecl(decl)
		if declList == nil {
			// Parameter or catch-clause binding.
			return false
		}
		if declList.Flags&ast.NodeFlagsBlockScoped == 0 {
			// `var` hoists to the nearest function, static block, module, or source file.
			return utils.FindEnclosingScope(declList) == sfNode
		}
		return ast.GetEnclosingBlockScopeContainer(declList) == sfNode

	case ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindEnumDeclaration,
		ast.KindImportClause,
		ast.KindImportSpecifier,
		ast.KindNamespaceImport,
		ast.KindImportEqualsDeclaration:
		return ast.GetEnclosingBlockScopeContainer(decl) == sfNode

	case ast.KindModuleDeclaration:
		if ast.IsGlobalScopeAugmentation(decl) {
			return false
		}
		name := decl.Name()
		return name != nil && name.Kind == ast.KindIdentifier &&
			ast.GetEnclosingBlockScopeContainer(decl) == sfNode
	}
	return false
}

// isInsideClassScope reports whether node lies inside classDecl's own inner
// class scope (heritage clauses and members), excluding class-level decorators
// which evaluate in the enclosing scope.
func isInsideClassScope(node, classDecl *ast.Node) bool {
	child := node
	for current := node.Parent; current != nil; current = current.Parent {
		if current == classDecl {
			return child.Kind != ast.KindDecorator
		}
		child = current
	}
	return false
}

// isInsideFunction reports whether node lies inside a runtime function body or
// parameter list (matching ESTree's FunctionDeclaration, FunctionExpression,
// and ArrowFunctionExpression). Computed method/accessor keys and member-level
// decorators evaluate in the enclosing class/object context rather than inside
// the method function, so climbing out of them continues upward.
func isInsideFunction(node *ast.Node) bool {
	child := node
	for current := node.Parent; current != nil && current.Kind != ast.KindSourceFile; current = current.Parent {
		if ast.IsFunctionLikeDeclaration(current) && current.Body() != nil {
			switch current.Kind {
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
				if child == current.Name() || child.Kind == ast.KindDecorator {
					child = current
					continue
				}
			}
			return true
		}
		child = current
	}
	return false
}
