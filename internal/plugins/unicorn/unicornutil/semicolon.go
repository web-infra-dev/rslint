package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// NeedsSemicolonBefore delegates to [utils.NeedsSemicolonBefore].
func NeedsSemicolonBefore(
	sourceFile *ast.SourceFile,
	node *ast.Node,
	replacement string,
) bool {
	return utils.NeedsSemicolonBefore(sourceFile, node, replacement)
}

// NeedsSemicolonAfterReplacement delegates to [utils.NeedsSemicolonAfterReplacement].
func NeedsSemicolonAfterReplacement(sourceFile *ast.SourceFile, node *ast.Node) bool {
	return utils.NeedsSemicolonAfterReplacement(sourceFile, node)
}

// NeedsSemicolonAfter delegates to [utils.NeedsSemicolonAfter].
func NeedsSemicolonAfter(sourceFile *ast.SourceFile, previous utils.SourceToken, following string, sameLine bool) bool {
	return utils.NeedsSemicolonAfter(sourceFile, previous, following, sameLine)
}
