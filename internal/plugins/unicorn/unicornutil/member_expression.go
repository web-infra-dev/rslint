package unicornutil

import (
	"regexp"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

var decimalIntegerPattern = regexp.MustCompile(`^(?:0|0[0-7]*[89][0-9]*|[1-9](?:_?[0-9])*)$`)

func symbolHasGetter(symbol *ast.Symbol) bool {
	if symbol == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration.Kind == ast.KindGetAccessor ||
			ast.HasSyntacticModifier(declaration, ast.ModifierFlagsAccessor) {
			return true
		}
	}
	return false
}

// TypePropertyKeyHasGetter reports whether reading keyExpr on objType resolves
// to a getter or TypeScript auto-accessor, supporting literal, constant,
// union-key, and unique-symbol property keys.
func TypePropertyKeyHasGetter(
	chk *checker.Checker,
	evaluator *staticeval.StaticStringEvaluator,
	objType *checker.Type,
	keyExpr *ast.Node,
) bool {
	if chk == nil || objType == nil || keyExpr == nil {
		return false
	}
	nonNullable := chk.GetNonNullableType(objType)
	if nonNullable == nil {
		return false
	}
	if keyType := chk.GetTypeAtLocation(keyExpr); keyType != nil {
		const propertyNameKeyFlags = checker.TypeFlagsStringLiteral | checker.TypeFlagsNumberLiteral | checker.TypeFlagsUniqueESSymbol
		for _, part := range utils.UnionTypeParts(keyType) {
			if part != nil && part.Flags()&propertyNameKeyFlags != 0 {
				if symbolHasGetter(chk.GetPropertyOfType(nonNullable, checker.GetPropertyNameFromType(part))) {
					return true
				}
			}
		}
	}
	if evaluator != nil {
		if name, ok := evaluator.EvalToString(keyExpr); ok {
			return symbolHasGetter(chk.GetPropertyOfType(nonNullable, name))
		}
	}
	return false
}

// AccessHasGetter reports whether a property read resolves to a getter or
// TypeScript auto-accessor.
func AccessHasGetter(chk *checker.Checker, node *ast.Node) bool {
	if chk == nil || node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		return symbolHasGetter(chk.GetSymbolAtLocation(node.Name()))
	case ast.KindElementAccessExpression:
		arg := node.AsElementAccessExpression().ArgumentExpression
		if objType := chk.GetTypeAtLocation(node.Expression()); objType != nil {
			if name, ok := utils.AccessExpressionStaticName(node); ok {
				if symbolHasGetter(chk.GetPropertyOfType(chk.GetNonNullableType(objType), name)) {
					return true
				}
			}
			if TypePropertyKeyHasGetter(chk, nil, objType, arg) {
				return true
			}
		}
		return symbolHasGetter(chk.GetSymbolAtLocation(arg))
	default:
		return false
	}
}

// ObjectLiteralPropertyHasGetter reports whether reading key on an inline or
// locally const-bound object literal invokes a getter, walking properties in
// reverse order so later definitions shadow earlier ones per JS semantics.
func ObjectLiteralPropertyHasGetter(evaluator *staticeval.StaticStringEvaluator, expr *ast.Node, key string) bool {
	if expr == nil {
		return false
	}
	object := utils.SkipAssertionsAndParens(expr)
	if evaluator != nil {
		var visited map[*ast.Node]bool
		for steps := 0; steps < 16 && object != nil && ast.IsIdentifier(object); steps++ {
			init, ok := evaluator.ResolveIdentifierInitializer(object)
			if !ok || init == nil {
				break
			}
			if visited == nil {
				visited = make(map[*ast.Node]bool, 4)
			}
			if visited[init] {
				break
			}
			visited[init] = true
			object = utils.SkipAssertionsAndParens(init)
		}
	}
	if object == nil || !ast.IsObjectLiteralExpression(object) {
		return false
	}
	props := object.Properties()
	for i := len(props) - 1; i >= 0; i-- {
		prop := props[i]
		if prop == nil {
			continue
		}
		switch prop.Kind {
		case ast.KindGetAccessor:
			if objectPropertyNameMatches(evaluator, prop.Name(), key) {
				return true
			}
		case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment, ast.KindMethodDeclaration:
			if objectPropertyNameMatches(evaluator, prop.Name(), key) {
				return false
			}
		}
	}
	return false
}

func objectPropertyNameMatches(evaluator *staticeval.StaticStringEvaluator, nameNode *ast.Node, key string) bool {
	if nameNode == nil {
		return false
	}
	if evaluator != nil {
		name, ok := evaluator.EvalPropertyName(nameNode)
		return ok && name == key
	}
	name, ok := utils.GetStaticPropertyName(nameNode)
	return ok && name == key
}

// ObjectLiteralAccessHasGetter reports whether a property or element read
// targets a getter defined on an inline or locally initialized object literal,
// without requiring a TypeChecker.
func ObjectLiteralAccessHasGetter(evaluator *staticeval.StaticStringEvaluator, access *ast.Node) bool {
	if access == nil || !ast.IsAccessExpression(access) {
		return false
	}
	var key string
	var ok bool
	if evaluator != nil {
		key, ok = evaluator.EvalAccessExpressionName(access)
	} else {
		key, ok = utils.AccessExpressionStaticName(access)
	}
	if !ok {
		return false
	}
	return ObjectLiteralPropertyHasGetter(evaluator, access.Expression(), key)
}

// IsReferenceTarget reports whether an expression is written, updated, or
// deleted through any enclosing parentheses and TypeScript assertions.
func IsReferenceTarget(node *ast.Node) bool {
	for parent := node.Parent; parent != nil &&
		ast.IsOuterExpression(parent, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments); parent = node.Parent {
		node = parent
	}
	return node.Parent != nil && (ast.IsAssignmentTarget(node) || node.Parent.Kind == ast.KindDeleteExpression)
}

// IsInUnparenthesizedConstructorCallee reports whether introducing a call at
// node would turn its argument list into the arguments to an enclosing new.
func IsInUnparenthesizedConstructorCallee(node *ast.Node) bool {
	for node.Parent != nil {
		parent := node.Parent
		switch {
		case ast.IsNewExpression(parent):
			return ast.IsNewExpressionTarget(node, false, false)
		case ast.IsTaggedTemplateExpression(parent):
			if !ast.IsTaggedTemplateTag(node, false, false) {
				return false
			}
		case ast.IsAccessExpression(parent), ast.IsOuterExpression(parent, ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments):
			if parent.Expression() != node {
				return false
			}
		default:
			return false
		}
		node = parent
	}
	return false
}

// IsReferenceContext reports whether replacing a value with a member access
// could change its call receiver or expose a reference to an enclosing operator.
func IsReferenceContext(node *ast.Node) bool {
	const wrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments
	for node.Parent != nil && ast.IsOuterExpression(node.Parent, wrappers) && node.Parent.Expression() == node {
		node = node.Parent
	}
	if utils.IsWriteReference(node) {
		return true
	}
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindCallExpression:
		return ast.IsCallExpressionTarget(node, false, false)
	case ast.KindDeleteExpression:
		return parent.Expression() == node
	case ast.KindTaggedTemplateExpression:
		return ast.IsTaggedTemplateTag(node, false, false)
	}
	return false
}

// ShouldAddParenthesesToMemberExpressionObject mirrors Unicorn's conservative
// helper for turning node into the object of a member expression. This is not
// a general precedence check: decimal integers need parentheses for lexical
// validity (`1.flat()`), and uncommon expression kinds default to parentheses.
func ShouldAddParenthesesToMemberExpressionObject(
	sourceFile *ast.SourceFile,
	node *ast.Node,
) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindIdentifier,
		ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindThisKeyword,
		ast.KindArrayLiteralExpression,
		ast.KindFunctionExpression,
		ast.KindStringLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		return false
	case ast.KindCallExpression:
		// ESTree represents dynamic import as ImportExpression, which falls
		// through to the conservative parenthesized form upstream. tsgo
		// represents it as a CallExpression whose callee is `import`.
		callee := ast.SkipParentheses(node.AsCallExpression().Expression)
		return callee != nil && callee.Kind == ast.KindImportKeyword
	case ast.KindNewExpression:
		return node.AsNewExpression().Arguments == nil
	case ast.KindNumericLiteral:
		return sourceFile == nil ||
			decimalIntegerPattern.MatchString(utils.TrimmedNodeText(sourceFile, node))
	default:
		return true
	}
}

// ShouldAddParenthesesToMemberExpressionObjectAt also accounts for the source
// position an expression will occupy, including statement and arrow-body starts.
func ShouldAddParenthesesToMemberExpressionObjectAt(source *ast.SourceFile, node, replacement *ast.Node) bool {
	prefix := declarationLikePrefix(source, node)
	if prefix != ast.KindUnknown {
		for current := replacement; current.Parent != nil; current = current.Parent {
			parent := current.Parent
			if ast.IsParenthesizedExpression(parent) {
				break
			}
			if parent.Kind == ast.KindExpressionStatement ||
				(parent.Kind == ast.KindArrowFunction && parent.Body() == current && prefix == ast.KindOpenBraceToken) ||
				(parent.Kind == ast.KindForStatement && parent.Initializer() == current && prefix == ast.KindLetKeyword) ||
				(parent.Kind == ast.KindExportAssignment && !parent.AsExportAssignment().IsExportEquals && parent.Expression() == current &&
					(prefix == ast.KindFunctionKeyword || prefix == ast.KindClassKeyword)) {
				return true
			}
			if utils.TrimNodeTextRange(source, parent).Pos() != utils.TrimNodeTextRange(source, current).Pos() {
				break
			}
		}
	}
	switch node.Kind {
	case ast.KindFunctionExpression, ast.KindObjectLiteralExpression:
		return true
	case ast.KindTaggedTemplateExpression, ast.KindNonNullExpression, ast.KindMetaProperty, ast.KindSuperKeyword:
		return false
	case ast.KindCallExpression:
		return false
	default:
		return ShouldAddParenthesesToMemberExpressionObject(source, node)
	}
}

// StartsWithDeclarationLikeToken reports whether the raw expression text
// needs parentheses to start a standalone expression statement.
func StartsWithDeclarationLikeToken(source *ast.SourceFile, node *ast.Node) bool {
	return declarationLikePrefix(source, node) != ast.KindUnknown
}

func declarationLikePrefix(source *ast.SourceFile, node *ast.Node) ast.Kind {
	if node == nil {
		return ast.KindUnknown
	}
	switch node.Kind {
	case ast.KindIdentifier:
		text := node.Text()
		if text != "let" && text != "async" {
			return ast.KindUnknown
		}
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindArrayLiteralExpression,
		ast.KindThisKeyword, ast.KindSuperKeyword, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindNullKeyword:
		return ast.KindUnknown
	}
	first, _ := utils.TokenAtOrAfter(source, utils.TrimNodeTextRange(source, node).Pos())
	switch first.Kind {
	case ast.KindOpenBraceToken, ast.KindClassKeyword, ast.KindFunctionKeyword:
		return first.Kind
	}
	switch first.Text {
	case "async":
		if next, _ := utils.TokenAtOrAfter(source, first.End); next.Kind == ast.KindFunctionKeyword {
			return ast.KindFunctionKeyword
		}
	case "let":
		if next, _ := utils.TokenAtOrAfter(source, first.End); next.Kind == ast.KindOpenBracketToken {
			return ast.KindLetKeyword
		}
	}
	return ast.KindUnknown
}
