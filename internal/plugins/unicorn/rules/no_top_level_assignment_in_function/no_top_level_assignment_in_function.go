// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_top_level_assignment_in_function

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	messageID = "no-top-level-assignment-in-function"

	// Only value-space declarations and aliases (imports) can be referenced by
	// a runtime assignment. Type-only declarations such as interfaces, type
	// aliases, and non-instantiated namespaces are excluded.
	valueAndAliasMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsAlias

	// In external modules, tsgo stores exported value bindings (including named
	// `export default` functions and classes) in SourceFile.Locals with
	// SymbolFlagsExportValue pointing to their ExportSymbol.
	topLevelLocalMeaning = valueAndAliasMeaning | ast.SymbolFlagsExportValue
)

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
		if ctx.SourceFile == nil || ctx.Refs == nil {
			return nil
		}
		if ctx.SourceFile.Statements == nil || len(ctx.SourceFile.Statements.Nodes) == 0 {
			return nil
		}

		sf := ctx.SourceFile
		sfNode := sf.AsNode()
		locals := sf.Locals

		// Every exported top-level value declaration (including named default
		// exports) has a SymbolFlagsExportValue entry in sf.Locals. The only
		// top-level value/alias binding stored exclusively in sfSym.Exports()
		// is `export import x = ...`.
		var exports ast.SymbolTable
		if ast.IsExternalModule(sf) {
			if sfSym := sfNode.Symbol(); sfSym != nil {
				for _, stmt := range sf.Statements.Nodes {
					if stmt != nil && stmt.Kind == ast.KindImportEqualsDeclaration &&
						ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
						exports = sfSym.Exports()
						break
					}
				}
			}
		}

		// Skip files with no top-level value or import declarations (e.g.
		// type-only modules, barrel re-exports, or declaration-less scripts).
		if exports == nil && !hasAnyTopLevelLocal(locals) {
			return nil
		}

		c := &topLevelWriteChecker{
			ctx:     ctx,
			sfNode:  sfNode,
			locals:  locals,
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
	ctx     rule.RuleContext
	sfNode  *ast.Node
	locals  ast.SymbolTable
	exports ast.SymbolTable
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
		if cand := c.candidateSymbol(target.Text()); cand != nil && isInsideFunction(node) {
			c.checkIdentifierWrite(target, cand, false)
		}
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if isInsideFunction(node) {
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
		if cand := c.candidateSymbol(target.Text()); cand != nil && isInsideFunction(node) {
			c.checkIdentifierWrite(target, cand, false)
		}
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
		if isInsideFunction(node) {
			c.checkDestructuringTarget(target)
		}
	}
}

func (c *topLevelWriteChecker) checkSimpleTarget(rawTarget, container *ast.Node) {
	target := unwrapAssignableTarget(rawTarget)
	if target != nil && target.Kind == ast.KindIdentifier {
		if cand := c.candidateSymbol(target.Text()); cand != nil && isInsideFunction(container) {
			c.checkIdentifierWrite(target, cand, false)
		}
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
		if cand := c.candidateSymbol(target.Text()); cand != nil {
			c.checkIdentifierWrite(target, cand, true)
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
				if name := prop.Name(); name != nil && name.Kind == ast.KindIdentifier {
					if cand := c.candidateSymbol(name.Text()); cand != nil {
						c.checkIdentifierWrite(name, cand, true)
					}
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

func (c *topLevelWriteChecker) candidateSymbol(name string) *ast.Symbol {
	if sym := c.locals.Get(name); sym != nil && sym.Flags()&topLevelLocalMeaning != 0 {
		return sym
	}
	if c.exports != nil {
		if sym := c.exports.Get(name); sym != nil && sym.Flags()&ast.SymbolFlagsAlias != 0 &&
			ast.GetDeclarationOfKind(sym, ast.KindImportEqualsDeclaration) != nil {
			return sym
		}
	}
	return nil
}

func (c *topLevelWriteChecker) checkIdentifierWrite(id *ast.Node, cand *ast.Symbol, deferReport bool) {
	sym := c.ctx.Refs.ResolveInFileWithMeaning(id, valueAndAliasMeaning)
	if sym == nil {
		// When `export default interface I {}` merges with `export default function foo() {}`,
		// NameResolver only checks the first declaration's local name ("I") on the
		// `"default"` export symbol. When no inner binding shadowed `id`, recover
		// the default export symbol from its local ExportValue proxy.
		if cand.Flags()&ast.SymbolFlagsExportValue != 0 {
			if exp := cand.ExportSymbol(); exp != nil && exp.Name() == ast.InternalSymbolNameDefault {
				sym = exp
			}
		}
		if sym == nil {
			return
		}
	}
	if sym != cand && sym != cand.ExportSymbol() {
		return
	}
	if !isTopLevelVariableSymbol(sym, id, c.sfNode) {
		return
	}
	if deferReport {
		c.enqueuePending(id)
		return
	}
	if len(c.pending) > 0 {
		c.flushPendingBefore(id.Pos())
	}
	c.ctx.ReportNode(id, buildMessage(id.Text()))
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

func hasAnyTopLevelLocal(table ast.SymbolTable) bool {
	for i := range table.Len() {
		if sym := table.SymbolAt(i); sym != nil && sym.Flags()&topLevelLocalMeaning != 0 {
			return true
		}
	}
	return false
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

// isTopLevelVariableSymbol reports whether sym has an authored top-level value
// declaration in sfNode that id actually binds to (rather than a class
// declaration's inner binding or a block-scoped shadow that tsgo's binder
// merged into SourceFile.Locals).
func isTopLevelVariableSymbol(sym *ast.Symbol, id, sfNode *ast.Node) bool {
	if sym == nil {
		return false
	}
	isDefaultExport := sym.Name() == ast.InternalSymbolNameDefault
	hasTopLevelDecl := false
	for _, decl := range sym.Declarations() {
		if isDefaultExport && !declarationMatchesLocalName(decl, id.Text()) {
			continue
		}
		if isInnerShadowingDeclaration(decl, id, sfNode) {
			return false
		}
		if !hasTopLevelDecl && isTopLevelDeclaration(decl, sfNode) {
			hasTopLevelDecl = true
		}
	}
	return hasTopLevelDecl
}

func declarationMatchesLocalName(decl *ast.Node, name string) bool {
	if decl == nil {
		return false
	}
	declName := decl.Name()
	return declName != nil && declName.Kind == ast.KindIdentifier && declName.Text() == name
}

func isInnerShadowingDeclaration(decl, id, sfNode *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindClassDeclaration:
		// A class declaration creates a separate immutable inner binding inside
		// its own heritage clauses and body; writes there target that inner
		// binding even if the class merges with a namespace.
		return isInsideClassScope(id, decl)
	case ast.KindVariableDeclaration, ast.KindBindingElement:
		// In JS files, tsgo binds block-scoped `const/let x = require(...)`
		// into SourceFile.Locals as an alias, merging it with a top-level
		// binding of the same name.
		declList := utils.GetDeclListForSymbolDecl(decl)
		if declList == nil || utils.IsVarKeyword(declList) {
			return false
		}
		block := ast.GetEnclosingBlockScopeContainer(declList)
		return block != nil && block != sfNode && isNodeInRange(id, block) && ast.IsNodeDescendantOf(id, block)
	case ast.KindModuleDeclaration:
		// tsgo attaches block-nested namespaces to SourceFile.Locals; an
		// instantiated non-dotted one shadows a merged top-level namespace
		// inside its lexical block.
		if isJSDocReparsed(decl) || utils.IsQualifiedNamespaceSegment(decl) || !ast.IsInstantiatedModule(decl, true) {
			return false
		}
		if block := utils.LexicalBlockOfNamespace(decl); block != nil {
			return isNodeInRange(id, block) && ast.IsNodeDescendantOf(id, block)
		}
	}
	return false
}

func isTopLevelDeclaration(decl, sfNode *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindVariableDeclaration, ast.KindBindingElement:
		declList := utils.GetDeclListForSymbolDecl(decl)
		if declList == nil {
			// Parameter or catch-clause binding.
			return false
		}
		if utils.IsVarKeyword(declList) {
			// `var` hoists to the nearest function, static block, module, or source file.
			return utils.FindEnclosingScope(declList) == sfNode
		}
		return ast.GetEnclosingBlockScopeContainer(declList) == sfNode

	case ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindEnumDeclaration,
		ast.KindImportEqualsDeclaration:
		return ast.GetEnclosingBlockScopeContainer(decl) == sfNode

	case ast.KindImportClause,
		ast.KindImportSpecifier,
		ast.KindNamespaceImport:
		// RefStore only retains a JSDoc-reparsed `@import` symbol when a real
		// top-level `import` declaration for the same name collided with it on
		// SymbolFlagsAliasExcludes.
		return ast.GetEnclosingBlockScopeContainer(decl) == sfNode || isJSDocReparsed(decl)

	case ast.KindModuleDeclaration:
		if isJSDocReparsed(decl) ||
			ast.IsGlobalScopeAugmentation(decl) ||
			utils.IsQualifiedNamespaceSegment(decl) ||
			!ast.IsInstantiatedModule(decl, true) {
			return false
		}
		name := decl.Name()
		return name != nil && name.Kind == ast.KindIdentifier &&
			ast.GetEnclosingBlockScopeContainer(decl) == sfNode
	}
	return false
}

func isJSDocReparsed(node *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if current.Flags&ast.NodeFlagsReparsed != 0 {
			return true
		}
	}
	return false
}

func isNodeInRange(node, container *ast.Node) bool {
	return node.Pos() >= container.Pos() && node.End() <= container.End()
}

// isInsideClassScope reports whether node lies inside classDecl's own inner
// class scope (heritage clauses and members), excluding class-level decorators
// which evaluate in the enclosing scope.
func isInsideClassScope(node, classDecl *ast.Node) bool {
	if !isNodeInRange(node, classDecl) {
		return false
	}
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
