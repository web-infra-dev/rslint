package checker

import (
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/internal/ast"
	"github.com/microsoft/TypeScript/tsc/internal/checker"
)

// Checker_checkObjectLiteralMethodParameters runs the checker's cached
// contextual check for one method without evaluating sibling properties.
// Normally checkExpressionEx establishes the containing literal as the
// diagnostic location and resets the instantiation counter for this check.
func Checker_checkObjectLiteralMethodParameters(c *checker.Checker, method *ast.Node) {
	if c == nil || method == nil || method.Parent == nil || !ast.IsObjectLiteralMethod(method) ||
		method.Flags&ast.NodeFlagsInWithStatement != 0 {
		return
	}
	mirror := (*extra_Checker)(unsafe.Pointer(c))
	previousNode, previousCount := mirror.currentNode, mirror.instantiationCount
	mirror.currentNode, mirror.instantiationCount = method.Parent, 0
	defer func() {
		mirror.currentNode, mirror.instantiationCount = previousNode, previousCount
	}()
	Checker_contextuallyCheckFunctionExpressionOrObjectLiteralMethod(c, method, CheckModeTypeOnly)
}
