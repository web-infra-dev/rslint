package no_export

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
)

func buildUnexpectedExportMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedExport",
		Description: "Do not export from a test file",
	}
}

func hasSameFileRuntimeValueDecl(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if isSameFileRuntimeValueDecl(decl, sf) {
			return true
		}
	}
	return false
}

func isSameFileRuntimeValueDecl(decl *ast.Node, sf *ast.SourceFile) bool {
	if decl == nil || decl.Kind == ast.KindSourceFile {
		return false
	}
	if sf != nil && ast.GetSourceFileOfNode(decl) != sf {
		return false
	}
	if decl.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(decl, ast.ModifierFlagsAmbient) {
		return false
	}
	switch decl.Kind {
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindTypeParameter,
		ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag:
		return false
	case ast.KindImportSpecifier, ast.KindNamespaceImport, ast.KindImportClause, ast.KindImportDeclaration:
		return !ast.IsTypeOnlyImportDeclaration(decl)
	case ast.KindImportEqualsDeclaration:
		return !decl.AsImportEqualsDeclaration().IsTypeOnly
	case ast.KindModuleDeclaration:
		return ast.GetModuleInstanceState(decl) == ast.ModuleInstanceStateInstantiated
	case ast.KindVariableDeclaration:
		if decl.Parent != nil && decl.Parent.Parent != nil &&
			ast.HasSyntacticModifier(decl.Parent.Parent, ast.ModifierFlagsAmbient) {
			return false
		}
	case ast.KindBindingElement:
		if varDecl := rslintUtils.EnclosingVariableDeclarationOfBindingElement(decl); varDecl != nil &&
			varDecl.Parent != nil && varDecl.Parent.Parent != nil &&
			ast.HasSyntacticModifier(varDecl.Parent.Parent, ast.ModifierFlagsAmbient) {
			return false
		}
	}
	return true
}

func isLocallyDeclaredIdentifier(node *ast.Node, ctx rule.RuleContext) bool {
	if ctx.Refs != nil {
		return hasSameFileRuntimeValueDecl(ctx.Refs.ResolveInFile(node), ctx.SourceFile)
	}
	if ctx.TypeChecker != nil {
		return hasSameFileRuntimeValueDecl(ctx.TypeChecker.GetSymbolAtLocation(node), ctx.SourceFile)
	}
	return rslintUtils.IsShadowed(node, node.AsIdentifier().Text)
}

func isCommonJSExportsMemberExpression(node *ast.Node, ctx rule.RuleContext) bool {
	if node == nil || !utils.IsMemberAccessNode(node) {
		return false
	}

	current := node
	innermostProperty := ""
	innermostPropertyKnown := false
	for utils.IsMemberAccessNode(current) {
		innermostProperty, innermostPropertyKnown = rslintUtils.AccessExpressionStaticName(current)
		current = ast.SkipParentheses(rslintUtils.AccessExpressionObject(current))
	}

	if current == nil || current.Kind != ast.KindIdentifier {
		return false
	}

	switch current.AsIdentifier().Text {
	case "exports":
		return !isLocallyDeclaredIdentifier(current, ctx)
	case "module":
		return innermostPropertyKnown && innermostProperty == "exports" &&
			!isLocallyDeclaredIdentifier(current, ctx)
	default:
		return false
	}
}

func hasExportModifier(node *ast.Node) bool {
	return ast.HasSyntacticModifier(node, ast.ModifierFlagsExport)
}

var NoExportRule = rule.Rule{
	Name:   "jest/no-export",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.MayContainJestBlock(ctx) ||
			!rslintUtils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "export", "exports", "module") {
			return nil
		}
		return runNoExport(ctx)
	},
}

func runNoExport(ctx rule.RuleContext) rule.RuleListeners {
	analysis := utils.GetJestCallAnalysis(ctx)
	var exportNodes []*ast.Node
	hasJestBlock := false

	collectExport := func(node *ast.Node) {
		exportNodes = append(exportNodes, node)
	}

	collectExportStatement := func(node *ast.Node) {
		if hasExportModifier(node) {
			collectExport(node)
		}
	}

	return rule.RuleListeners{
		ast.KindCallExpression: func(node *ast.Node) {
			parsed := analysis.ParseFnCall(node)
			if parsed != nil && (parsed.Kind == utils.JestFnTypeDescribe || parsed.Kind == utils.JestFnTypeTest) {
				hasJestBlock = true
			}
		},
		ast.KindVariableStatement:       collectExportStatement,
		ast.KindFunctionDeclaration:     collectExportStatement,
		ast.KindClassDeclaration:        collectExportStatement,
		ast.KindInterfaceDeclaration:    collectExportStatement,
		ast.KindTypeAliasDeclaration:    collectExportStatement,
		ast.KindEnumDeclaration:         collectExportStatement,
		ast.KindModuleDeclaration:       collectExportStatement,
		ast.KindImportEqualsDeclaration: collectExportStatement,
		ast.KindExportDeclaration:       collectExport,
		ast.KindExportAssignment:        collectExport,
		ast.KindBinaryExpression: func(node *ast.Node) {
			bin := node.AsBinaryExpression()
			if bin == nil || bin.OperatorToken == nil || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
				return
			}

			for _, operand := range []*ast.Node{bin.Left, bin.Right} {
				operand = ast.SkipParentheses(operand)
				if operand != nil && isCommonJSExportsMemberExpression(operand, ctx) {
					collectExport(operand)
				}
			}
		},
		rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
			_ = node
			if !hasJestBlock || len(exportNodes) == 0 {
				return
			}
			for _, exportNode := range exportNodes {
				ctx.ReportNode(exportNode, buildUnexpectedExportMessage())
			}
		},
	}
}
