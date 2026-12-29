package no_mocks_import

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

const mocksDirName = "__mocks__"

func sourceMayContainMocksImport(sourceFile *ast.SourceFile) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDocDiagnostics()) != 0 {
		return true
	}
	text := sourceFile.Text()
	// `__mocks__` appears inside string-literal paths (possibly preceded by an
	// escaped path separator such as `\x2f` or `\u002f`), not as a JS identifier.
	return strings.Contains(text, mocksDirName) || strings.IndexByte(text, '\\') >= 0
}

// NewRule creates a no-mocks-import rule for a test framework.
func NewRule(name string, mockFunction string) rule.Rule {
	return rule.Rule{
		Name:   name,
		Schema: rule.EmptyArraySchema,
		Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
			if !sourceMayContainMocksImport(ctx.SourceFile) {
				return nil
			}
			ruleCtx := ctx
			return rule.RuleListeners{
				ast.KindImportDeclaration: func(node *ast.Node) {
					specifier, ok := testFramework.ImportDeclarationModuleSpecifier(node.AsImportDeclaration())
					if !ok {
						return
					}
					if isMocksImportPath(specifier) {
						ruleCtx.ReportNode(node, buildNoManualImportErrorMessage(mockFunction))
					}
				},
				ast.KindCallExpression: func(node *ast.Node) {
					callExpr := node.AsCallExpression().Expression
					if callExpr.Kind != ast.KindIdentifier {
						return
					}

					callee := callExpr.AsIdentifier()
					if callee == nil || callee.Text != "require" {
						return
					}

					arguments := node.Arguments()
					if len(arguments) == 0 {
						return
					}

					firstArg := arguments[0]
					if firstArg != nil && isStringNode(firstArg) && isMocksImportPath(firstArg.Text()) {
						ruleCtx.ReportNode(firstArg, buildNoManualImportErrorMessage(mockFunction))
					}
				},
			}
		},
	}
}

func buildNoManualImportErrorMessage(mockFunction string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noManualImport",
		Description: fmt.Sprintf("Mocks should not be manually imported from a %s directory. Instead use `%s` and import from the original module path", mocksDirName, mockFunction),
	}
}

func isMocksImportPath(path string) bool {
	return slices.Contains(strings.Split(path, "/"), mocksDirName)
}

func isStringNode(node *ast.Node) bool {
	return node.Kind == ast.KindStringLiteral ||
		node.Kind == ast.KindNoSubstitutionTemplateLiteral
}
