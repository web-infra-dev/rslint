package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

// IsTransformablePosition reports whether the call stands on its own as a
// statement, which is the only place the mock transform can lift it out of.
// Rstest moves the call above the module's imports, so a call whose value is
// consumed — an argument to another call, a variable initializer, an operand
// of a comma expression, an awaited expression — is either left untransformed,
// and throws, or is lifted out of an expression that no longer parses without
// it. The wrappers the transform cannot see do not change the position.
func IsTransformablePosition(node *ast.Node) bool {
	if node == nil {
		return false
	}
	// Climb past transparent wrappers so `(rs.mock('./dep'));` and
	// `((rs.mock('./dep') as any)!);` are judged by the enclosing statement.
	outermost := internalUtils.OutermostTransparentExpression(node)
	return outermost != nil &&
		outermost.Parent != nil &&
		outermost.Parent.Kind == ast.KindExpressionStatement
}
