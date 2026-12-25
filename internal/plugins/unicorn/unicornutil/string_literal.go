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

// IsInlineSnapshot identifies literals rewritten in place by snapshot updaters.
func IsInlineSnapshot(node, parent *ast.Node) bool {
	one, three := 1, 3
	match, ok := MatchDotMethodCall(parent, DotMethodCallOptions{
		Methods:          []string{"toMatchInlineSnapshot", "toThrowErrorMatchingInlineSnapshot"},
		MinimumArguments: &one, MaximumArguments: &three, RejectSpreadElement: true,
	})
	if !ok {
		return false
	}
	// Only toMatchInlineSnapshot accepts property matchers before the snapshot.
	// A trailing message is an ordinary string.
	args := parent.Arguments()
	snapshot := utils.SkipAssertionsAndParens(args[0])
	if match.Property.Text() == "toMatchInlineSnapshot" && len(args) > 1 &&
		!ast.IsStringLiteralLike(snapshot) && !ast.IsTemplateExpression(snapshot) {
		snapshot = utils.SkipAssertionsAndParens(args[1])
	}
	if snapshot != node {
		return false
	}
	expectCall := utils.ESTreeRuntimeExpression(match.Object)
	if ast.IsPropertyAccessExpression(expectCall) && !ast.IsOptionalChain(expectCall) {
		switch expectCall.Name().Text() {
		case "resolves", "rejects":
			expectCall = utils.ESTreeRuntimeExpression(expectCall.Expression())
		}
	}
	if !ast.IsCallExpression(expectCall) || ast.IsOptionalChain(expectCall) {
		return false
	}
	callee := utils.ESTreeCallCallee(expectCall.Expression())
	expectArgs := expectCall.Arguments()
	return ast.IsIdentifier(callee) && callee.Text() == "expect" &&
		len(expectArgs) >= 1 && len(expectArgs) <= 2 && expectArgs[0].Kind != ast.KindSpreadElement
}
