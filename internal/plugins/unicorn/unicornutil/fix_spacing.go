package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// SpaceAroundKeywordFixes delegates to [utils.SpaceAroundKeywordFixes].
func SpaceAroundKeywordFixes(sourceFile *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	return utils.SpaceAroundKeywordFixes(sourceFile, node)
}

// ReturnOrThrowParenthesesFixes delegates to [utils.ReturnOrThrowParenthesesFixes].
func ReturnOrThrowParenthesesFixes(sourceFile *ast.SourceFile, node *ast.Node, operandStart int) []rule.RuleFix {
	return utils.ReturnOrThrowParenthesesFixes(sourceFile, node, operandStart)
}
