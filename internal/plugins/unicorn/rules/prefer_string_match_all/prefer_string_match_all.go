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
				if ctx.Refs == nil {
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

				// Reject cheap non-const string candidates before allocating
				// static-evaluation state or scanning file-wide references.
				stringSym, stringDecl := resolveSingleConstVariable(ctx, stringNode)
				if stringDecl == nil {
					return
				}

				regexpDecl, regexpInit := resolveLocalRegExpDeclaration(ctx, regexpNode, node.Parent, previousLetStmt.Pos())
				if regexpDecl == nil {
					return
				}

				if !isGlobalNonEmptyRegExp(ctx, regexpInit) {
					return
				}

				if !isStaticStringValue(ctx, stringNode, stringSym, stringDecl) {
					return
				}

				regexpSym := regexpDecl.Symbol()
				if regexpSym == nil || !isRegExpOnlyUsedInCondition(ctx, regexpSym, whileStmt.Expression) {
					return
				}

				matchSym := ctx.Refs.ResolveInFile(matchIdentifier)
				if matchSym == nil || matchSym != matchDecl.Symbol() || len(matchSym.Declarations()) != 1 {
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
	case ast.KindSourceFile:
		return parent.AsSourceFile().Statements.Nodes
	case ast.KindBlock:
		return parent.AsBlock().Statements.Nodes
	case ast.KindModuleBlock:
		return parent.AsModuleBlock().Statements.Nodes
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

func resolveSingleConstVariable(ctx rule.RuleContext, id *ast.Node) (*ast.Symbol, *ast.Node) {
	sym := ctx.Refs.ResolveInFile(id)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil, nil
	}
	decl := sym.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Parent == nil {
		return nil, nil
	}
	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Initializer == nil || vd.Name() == nil || !ast.IsIdentifier(vd.Name()) {
		return nil, nil
	}
	if utils.GetVarDeclListKind(decl.Parent) != "const" {
		return nil, nil
	}
	return sym, decl
}

func resolveLocalRegExpDeclaration(ctx rule.RuleContext, regexpNode, loopParent *ast.Node, beforePos int) (decl *ast.Node, init *ast.Node) {
	sym := ctx.Refs.ResolveInFile(regexpNode)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil, nil
	}
	decl = sym.Declarations()[0]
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
	return decl, init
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
		if !isValidRegExpFlags(flags) {
			return false
		}
	} else {
		evaluator := rulectx.For(ctx)
		for _, arg := range init.Arguments() {
			if arg.Kind == ast.KindSpreadElement {
				return false
			}
			raw := utils.ESTreeRuntimeExpression(arg)
			if raw != nil && (ast.IsStringLiteralLike(raw) || raw.Kind == ast.KindRegularExpressionLiteral) {
				continue
			}
			if _, safe := evaluator.EvalControlFlowValue(arg); !safe {
				return false
			}
		}
		var known bool
		pattern, flags, known = evaluator.EvalRegExp(init)
		if !known {
			return false
		}
	}

	if !strings.ContainsRune(flags, 'g') {
		return false
	}
	return !regexputil.CanMatchEmpty(pattern, regexputil.ParseRegexFlags(flags))
}

func isValidRegExpFlags(flags string) bool {
	var seen uint8
	for i := range len(flags) {
		var bit uint8
		switch flags[i] {
		case 'd':
			bit = 1 << 0
		case 'g':
			bit = 1 << 1
		case 'i':
			bit = 1 << 2
		case 'm':
			bit = 1 << 3
		case 's':
			bit = 1 << 4
		case 'u':
			bit = 1 << 5
		case 'v':
			bit = 1 << 6
		case 'y':
			bit = 1 << 7
		default:
			return false
		}
		if seen&bit != 0 {
			return false
		}
		seen |= bit
	}
	const uv = (1 << 5) | (1 << 6)
	return seen&uv != uv
}

func isStaticStringValue(ctx rule.RuleContext, stringNode *ast.Node, stringSym *ast.Symbol, stringDecl *ast.Node) bool {
	// Fast path for `const s = 'literal'` avoids instantiating staticeval and
	// scanning file-wide mutations when the initializer is already a string literal.
	init := utils.ESTreeRuntimeExpression(stringDecl.AsVariableDeclaration().Initializer)
	if init != nil && ast.IsStringLiteralLike(init) &&
		stringDecl.End() <= stringNode.Pos() &&
		!utils.CrossesWithScope(stringNode, stringSym) &&
		(ctx.TypeChecker != nil || !ast.IsGlobalSourceFile(ctx.SourceFile.AsNode()) || ast.FindAncestorKind(stringNode, ast.KindModuleDeclaration) == nil) {
		return true
	}

	value, ok := rulectx.For(ctx).EvalControlFlowValue(stringNode)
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

	regexpText := utils.TrimmedNodeText(ctx.SourceFile, regexpNode)
	stringText := utils.TrimmedNodeText(ctx.SourceFile, stringNode)
	replacement := "for (const " + matchIdentifier.Text() + " of " + stringText + ".matchAll(" + regexpText + "))"

	return []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(replacementStart, replacementEnd), replacement),
	}
}
