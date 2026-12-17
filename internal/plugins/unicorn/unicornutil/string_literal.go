package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// RequiresStringLiteral checks syntax that cannot be replaced with a call.
func RequiresStringLiteral(node, parent *ast.Node) bool {
	switch parent.Kind {
	case ast.KindExpressionStatement:
		if ast.IsInJSFile(node) {
			return utils.IsDirectivePrologueStatement(parent)
		}
		return utils.IsDirectivePrologueStatementIncludingClassStaticBlocks(parent)
	case ast.KindImportDeclaration, ast.KindExportDeclaration, ast.KindImportAttribute,
		ast.KindImportSpecifier, ast.KindExportSpecifier, ast.KindNamespaceExport,
		ast.KindJsxAttribute, ast.KindEnumMember, ast.KindModuleDeclaration,
		ast.KindExternalModuleReference, ast.KindLiteralType:
		return true
	case ast.KindComputedPropertyName:
		member := parent.Parent
		return member.Kind == ast.KindPropertySignature || member.Kind == ast.KindMethodSignature || ast.HasAbstractModifier(member)
	default:
		return parent.Name() == node || parent.PropertyName() == node
	}
}

// IsInlineSnapshot matches the argument of expect(value).toMatchInlineSnapshot(...).
func IsInlineSnapshot(node, parent *ast.Node) bool {
	one := 1
	match, ok := MatchDotMethodCall(parent, DotMethodCallOptions{
		Method: "toMatchInlineSnapshot", ArgumentsLength: &one, RejectSpreadElement: true,
	})
	if !ok || utils.ESTreeRuntimeExpression(parent.Arguments()[0]) != node {
		return false
	}
	expectCall := utils.ESTreeRuntimeExpression(match.Object)
	if !ast.IsCallExpression(expectCall) || ast.IsOptionalChain(expectCall) {
		return false
	}
	callee := utils.ESTreeCallCallee(expectCall.Expression())
	args := expectCall.Arguments()
	return ast.IsIdentifier(callee) && callee.Text() == "expect" && len(args) == 1 && args[0].Kind != ast.KindSpreadElement
}
