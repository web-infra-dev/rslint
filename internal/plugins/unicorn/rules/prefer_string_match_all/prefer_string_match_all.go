package prefer_string_match_all

import (
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

var preferStringMatchAllMessage = rule.RuleMessage{
	Id:          "prefer-string-match-all",
	Description: "Prefer `String#matchAll()` over a `RegExp#exec()` loop.",
}

// PreferStringMatchAllRule follows eslint-plugin-unicorn v81.0.2.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-string-match-all.js
var PreferStringMatchAllRule = rule.Rule{
	Name:   "unicorn/prefer-string-match-all",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return rule.RuleListeners{
			ast.KindWhileStatement: func(node *ast.Node) {
				if ctx.Refs == nil || node.Flags&ast.NodeFlagsAmbient != 0 {
					return
				}

				whileStmt := node.AsWhileStatement()
				if whileStmt == nil || whileStmt.Expression == nil || whileStmt.Statement == nil {
					return
				}

				matchIdentifier, regexpNode, stringNode, ok := extractLoopData(whileStmt.Expression)
				if !ok {
					return
				}

				previousLetStmt, matchDecl := findPreviousLetDeclaration(node, matchIdentifier.Text())
				if previousLetStmt == nil {
					return
				}

				// Perform cheap local binder checks before static evaluation,
				// regex analysis, or file-wide reference collection.
				if !isSingleConstVariable(ctx, stringNode) {
					return
				}

				regexpSym, regexpInit := resolveLocalRegExpDeclaration(ctx, regexpNode, node.Parent, previousLetStmt.Pos())
				if regexpSym == nil {
					return
				}

				matchSym := ctx.Refs.ResolveInFile(matchIdentifier)
				if !isSingleValueDeclaration(matchSym, matchDecl) {
					return
				}

				if hasDirectEvalInScope(ctx, node.Parent) {
					return
				}

				if !isGlobalNonEmptyRegExp(ctx, regexpInit) {
					return
				}

				if !isStaticStringValue(ctx, stringNode) {
					return
				}

				if !isRegExpOnlyUsedInCondition(ctx, regexpSym, whileStmt.Expression) {
					return
				}

				if !isMatchVariableSafe(ctx, matchSym, node, whileStmt.Statement) {
					return
				}

				ctx.ReportNodeWithDeferredFixes(node, preferStringMatchAllMessage, func() []rule.RuleFix {
					return buildFix(ctx, previousLetStmt, whileStmt, matchIdentifier, regexpNode, stringNode)
				})
			},
		}
	},
}

func extractLoopData(test *ast.Node) (matchIdentifier, regexpNode, stringNode *ast.Node, ok bool) {
	assignment := extractAssignmentExpression(test)
	if assignment == nil || assignment.Kind != ast.KindBinaryExpression {
		return nil, nil, nil, false
	}

	bin := assignment.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken {
		return nil, nil, nil, false
	}

	left := utils.ESTreeRuntimeExpression(bin.Left)
	if left == nil || !ast.IsIdentifier(left) {
		return nil, nil, nil, false
	}

	one := 1
	right := utils.ESTreeRuntimeExpression(bin.Right)
	call, matched := unicornutil.MatchDotMethodCall(right, unicornutil.DotMethodCallOptions{
		Method:              "exec",
		ArgumentsLength:     &one,
		RejectSpreadElement: true,
	})
	if !matched {
		return nil, nil, nil, false
	}

	regexpNode = utils.ESTreeRuntimeExpression(call.Object)
	stringNode = utils.ESTreeRuntimeExpression(right.Arguments()[0])
	if regexpNode == nil || !ast.IsIdentifier(regexpNode) || stringNode == nil || !ast.IsIdentifier(stringNode) {
		return nil, nil, nil, false
	}

	return left, regexpNode, stringNode, true
}

func extractAssignmentExpression(expr *ast.Node) *ast.Node {
	expr = utils.ESTreeRuntimeExpression(expr)
	if expr == nil || expr.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := expr.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil {
		return nil
	}
	switch bin.OperatorToken.Kind {
	case ast.KindEqualsToken:
		return expr
	case ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken:
		left := utils.ESTreeRuntimeExpression(bin.Left)
		right := utils.ESTreeRuntimeExpression(bin.Right)
		if right != nil && right.Kind == ast.KindNullKeyword {
			return left
		}
		if left != nil && left.Kind == ast.KindNullKeyword {
			return right
		}
	}
	return nil
}

func statementListOfParent(parent *ast.Node) []*ast.Node {
	if parent == nil {
		return nil
	}
	switch parent.Kind {
	case ast.KindSourceFile, ast.KindBlock, ast.KindModuleBlock:
		return parent.Statements()
	default:
		return nil
	}
}

func findPreviousLetDeclaration(whileNode *ast.Node, matchName string) (stmt *ast.Node, decl *ast.Node) {
	statements := statementListOfParent(whileNode.Parent)
	if len(statements) < 2 {
		return nil, nil
	}

	whilePos := whileNode.Pos()
	idx := sort.Search(len(statements), func(i int) bool {
		return statements[i].Pos() >= whilePos
	})
	var prev *ast.Node
	for i := idx; i < len(statements) && statements[i].Pos() == whilePos; i++ {
		if statements[i] == whileNode {
			if i == 0 {
				return nil, nil
			}
			prev = statements[i-1]
			break
		}
	}
	if prev == nil || prev.Kind != ast.KindVariableStatement || prev.ModifierFlags() != ast.ModifierFlagsNone {
		return nil, nil
	}

	varStmt := prev.AsVariableStatement()
	if varStmt == nil || varStmt.DeclarationList == nil {
		return nil, nil
	}
	if utils.GetVarDeclListKind(varStmt.DeclarationList) != "let" {
		return nil, nil
	}

	decls := varStmt.DeclarationList.AsVariableDeclarationList().Declarations.Nodes
	if len(decls) != 1 {
		return nil, nil
	}
	vd := decls[0].AsVariableDeclaration()
	if vd == nil || vd.Initializer != nil || vd.Name() == nil || !ast.IsIdentifier(vd.Name()) || vd.Name().Text() != matchName {
		return nil, nil
	}
	return prev, decls[0]
}

func isSingleConstVariable(ctx rule.RuleContext, id *ast.Node) bool {
	sym := ctx.Refs.ResolveInFile(id)
	if sym == nil || len(sym.Declarations()) != 1 {
		return false
	}
	decl := sym.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Parent == nil {
		return false
	}
	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Initializer == nil || vd.Name() == nil || !ast.IsIdentifier(vd.Name()) {
		return false
	}
	if utils.GetVarDeclListKind(decl.Parent) != "const" {
		return false
	}
	if decl.Flags&ast.NodeFlagsAmbient != 0 {
		return false
	}
	return true
}

func resolveLocalRegExpDeclaration(ctx rule.RuleContext, regexpNode, loopParent *ast.Node, beforePos int) (sym *ast.Symbol, init *ast.Node) {
	sym = ctx.Refs.ResolveInFile(regexpNode)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil, nil
	}
	decl := sym.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Parent == nil || decl.Parent.Parent == nil {
		return nil, nil
	}
	declKind := utils.GetVarDeclListKind(decl.Parent)
	if declKind != "const" && declKind != "let" {
		return nil, nil
	}
	varStmt := decl.Parent.Parent
	if varStmt.Kind != ast.KindVariableStatement || varStmt.Parent != loopParent ||
		varStmt.ModifierFlags() != ast.ModifierFlagsNone || varStmt.End() > beforePos {
		return nil, nil
	}

	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Initializer == nil || vd.Name() == nil || !ast.IsIdentifier(vd.Name()) {
		return nil, nil
	}

	init = utils.ESTreeRuntimeExpression(vd.Initializer)
	if init == nil {
		return nil, nil
	}
	if init.Kind != ast.KindRegularExpressionLiteral && !isNewRegExpExpression(init) {
		return nil, nil
	}
	return sym, init
}

func isSingleValueDeclaration(sym *ast.Symbol, target *ast.Node) bool {
	if sym == nil || sym != target.Symbol() {
		return false
	}
	for _, decl := range sym.Declarations() {
		if decl == target {
			continue
		}
		if decl.Kind != ast.KindTypeAliasDeclaration && decl.Kind != ast.KindInterfaceDeclaration {
			return false
		}
	}
	return true
}

func isNewRegExpExpression(node *ast.Node) bool {
	if node.Kind != ast.KindNewExpression {
		return false
	}
	callee := utils.ESTreeCallCallee(node.Expression())
	return callee != nil && ast.IsIdentifier(callee) && callee.Text() == "RegExp"
}

func isGlobalNonEmptyRegExp(ctx rule.RuleContext, init *ast.Node) bool {
	var pattern, flags string
	if init.Kind == ast.KindRegularExpressionLiteral {
		pattern, flags = utils.ExtractRegexPatternAndFlags(init.Text())
		if !strings.ContainsRune(flags, 'g') || !regexputil.IsValidRegexFlags(flags) {
			return false
		}
	} else {
		args := init.Arguments()
		if len(args) == 0 {
			return false
		}
		if len(args) == 1 {
			if first := utils.ESTreeRuntimeExpression(args[0]); first != nil && ast.IsStringLiteralLike(first) {
				return false
			}
		} else if second := utils.ESTreeRuntimeExpression(args[1]); second != nil && ast.IsStringLiteralLike(second) {
			if !strings.ContainsRune(second.Text(), 'g') {
				return false
			}
		}
		var known bool
		pattern, flags, known = rulectx.ForWithCallEscapes(ctx).EvalControlFlowRegExp(init)
		if !known || !strings.ContainsRune(flags, 'g') {
			return false
		}
	}

	return !regexputil.CanMatchEmpty(pattern, regexputil.ParseRegexFlags(flags))
}

func isStaticStringValue(ctx rule.RuleContext, stringNode *ast.Node) bool {
	value, ok := rulectx.ForWithCallEscapes(ctx).EvalControlFlowValue(stringNode)
	if !ok {
		return false
	}
	_, isString := value.(string)
	return isString
}

func isRegExpOnlyUsedInCondition(ctx rule.RuleContext, regexpSym *ast.Symbol, condition *ast.Node) bool {
	for _, ref := range ctx.Refs.References(regexpSym) {
		if !ast.IsNodeDescendantOf(ref, condition) {
			return false
		}
	}
	return true
}

type directEvalScopeKey struct {
	block               *ast.Node
	includeNestedScopes bool
}

func hasDirectEvalInScope(ctx rule.RuleContext, loopParent *ast.Node) bool {
	if loopParent == nil || !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "eval") {
		return false
	}
	// Any direct eval inside the loop's own block (including nested closures)
	// can read or mutate `match` or `regexp`.
	if rule.CachedByFile(ctx, directEvalScopeKey{block: loopParent, includeNestedScopes: true}, func() bool {
		return hasDirectEvalInSubtree(loopParent, true)
	}) {
		return true
	}
	// Direct eval in an enclosing variable-environment scope (including sibling
	// blocks within that scope) can inject a `var` binding shadowing outer
	// constants or globals in sloppy mode.
	for current := loopParent.Parent; current != nil; current = current.Parent {
		if !isVariableScopeContainer(current) {
			continue
		}
		if rule.CachedByFile(ctx, directEvalScopeKey{block: current, includeNestedScopes: false}, func() bool {
			return hasDirectEvalInSubtree(current, false)
		}) {
			return true
		}
	}
	return false
}

func isVariableScopeContainer(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock, ast.KindClassStaticBlockDeclaration:
		return true
	default:
		return ast.IsFunctionLikeDeclaration(node)
	}
}

func hasDirectEvalInSubtree(root *ast.Node, includeNestedScopes bool) bool {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node == nil || utils.IsJSDocSyntaxNode(node) {
			return false
		}
		if node.Kind == ast.KindExpressionWithTypeArguments {
			return !ast.IsPartOfTypeNode(node) && visit(node.Expression())
		}
		if ast.IsTypeNode(node) {
			return false
		}
		if unicornutil.IsDirectEvalCall(node) {
			return true
		}
		if !includeNestedScopes && node != root {
			switch {
			case ast.IsFunctionLikeDeclaration(node):
				// Computed method/accessor names and decorators (including legacy
				// parameter decorators) evaluate synchronously in the enclosing
				// variable scope.
				if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName && visit(name) {
					return true
				}
				for _, decorator := range node.Decorators() {
					if visit(decorator) {
						return true
					}
				}
				for _, parameter := range node.Parameters() {
					for _, decorator := range parameter.Decorators() {
						if visit(decorator) {
							return true
						}
					}
				}
				return false
			case node.Kind == ast.KindPropertyDeclaration:
				// Class field initializers run in their own strict initializer
				// environment, whereas computed keys and decorators run in the
				// enclosing variable scope.
				if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName && visit(name) {
					return true
				}
				for _, decorator := range node.Decorators() {
					if visit(decorator) {
						return true
					}
				}
				return false
			case node.Kind == ast.KindClassStaticBlockDeclaration || node.Kind == ast.KindModuleBlock:
				return false
			}
		}
		return node.ForEachChild(visit)
	}
	return visit(root)
}

func isMatchVariableSafe(ctx rule.RuleContext, matchSym *ast.Symbol, whileNode, body *ast.Node) bool {
	for _, ref := range ctx.Refs.References(matchSym) {
		if !ast.IsNodeDescendantOf(ref, whileNode) {
			return false
		}
		if ast.IsNodeDescendantOf(ref, body) {
			if utils.IsWriteReference(ref) || isInsideDelayedScope(ref, body) {
				return false
			}
		}
	}
	return true
}

func isInsideDelayedScope(node, body *ast.Node) bool {
	prev := node
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if cur.Parent != nil && ast.IsClassLike(cur.Parent) && ast.IsClassElement(cur) {
			return true
		}
		if ast.IsFunctionLikeDeclaration(cur) && prev != cur.Name() {
			return true
		}
		if cur == body {
			break
		}
		prev = cur
	}
	return false
}

func buildFix(
	ctx rule.RuleContext,
	previousLetStmt *ast.Node,
	whileStmt *ast.WhileStatement,
	matchIdentifier, regexpNode, stringNode *ast.Node,
) []rule.RuleFix {
	bodyStart := utils.TrimNodeTextRange(ctx.SourceFile, whileStmt.Statement).Pos()
	closeParen, ok := utils.TokenAtOrAfter(ctx.SourceFile, whileStmt.Expression.End())
	if !ok || closeParen.Kind != ast.KindCloseParenToken || closeParen.End > bodyStart {
		return nil
	}

	replacementStart := utils.TrimNodeTextRange(ctx.SourceFile, previousLetStmt).Pos()
	replacementEnd := closeParen.End
	if utils.HasCommentInSpan(ctx.Comments.All(), replacementStart, replacementEnd) {
		return nil
	}

	matchText := utils.TrimmedNodeText(ctx.SourceFile, matchIdentifier)
	regexpText := utils.TrimmedNodeText(ctx.SourceFile, regexpNode)
	stringText := utils.TrimmedNodeText(ctx.SourceFile, stringNode)
	replacement := "for (const " + matchText + " of " + stringText + ".matchAll(" + regexpText + "))"

	return []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(replacementStart, replacementEnd), replacement),
	}
}
