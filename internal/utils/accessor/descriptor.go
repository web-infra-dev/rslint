package accessor

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// MayHavePropertyDescriptorCall reports whether sourceFile may contain a call
// to Object.defineProperty, Reflect.defineProperty, Object.defineProperties, or
// Object.create (including bracket, template, or escaped forms).
func MayHavePropertyDescriptorCall(sourceFile *ast.SourceFile) bool {
	return utils.SourceFileMayHaveAnyIdentifier(sourceFile, "defineProperty", "defineProperties", "create") &&
		utils.SourceFileMayHaveAnyIdentifier(sourceFile, "Object", "Reflect")
}

// MayHavePropertyDescriptorCallInContext is the adaptive file-cached equivalent
// of [MayHavePropertyDescriptorCall].
func MayHavePropertyDescriptorCallInContext(ctx rule.RuleContext) bool {
	return utils.SourceFileMayHaveAnyIdentifierInContext(ctx, "defineProperty", "defineProperties", "create") &&
		utils.SourceFileMayHaveAnyIdentifierInContext(ctx, "Object", "Reflect")
}

// IsPropertyDescriptor reports whether node is an ObjectLiteralExpression in a
// property descriptor position of Object.defineProperty, Reflect.defineProperty,
// Object.defineProperties, or Object.create.
//
// Parenthesized and JS JSDoc-cast-wrapped descriptors, descriptor maps,
// receivers, callees, and element keys are unwrapped transparently. When
// requireGlobal is true, the receiver (`Object` or `Reflect`) must resolve to
// an unshadowed declared global in ctx (matching ESLint's getter-return and
// no-setter-return); when false, receiver matching is syntactic only
// (preserving rslint's existing syntactic-only accessor-pairs behavior).
func IsPropertyDescriptor(ctx rule.RuleContext, node *ast.Node, requireGlobal bool) bool {
	if node == nil || node.Kind != ast.KindObjectLiteralExpression {
		return false
	}

	parent := utils.ESTreeParent(node)
	if parent == nil {
		return false
	}

	// Direct descriptor: third argument of Object.defineProperty or
	// Reflect.defineProperty.
	if parent.Kind == ast.KindCallExpression {
		args := parent.Arguments()
		if len(args) >= 3 && utils.ESTreeRuntimeExpression(args[2]) == node {
			object, methodName := descriptorCallTarget(parent)
			if methodName == "defineProperty" &&
				(object.AsIdentifier().Text == "Object" || object.AsIdentifier().Text == "Reflect") {
				return !requireGlobal || isGlobalReference(object, ctx)
			}
		}
	}

	// Nested descriptor: property value in the second argument of
	// Object.create or Object.defineProperties.
	if parent.Kind != ast.KindPropertyAssignment || utils.ESTreeRuntimeExpression(parent.Initializer()) != node {
		return false
	}
	properties := utils.ESTreeParent(parent)
	if properties == nil || properties.Kind != ast.KindObjectLiteralExpression {
		return false
	}
	call := utils.ESTreeParent(properties)
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.Arguments()
	if len(args) < 2 || utils.ESTreeRuntimeExpression(args[1]) != properties {
		return false
	}
	object, methodName := descriptorCallTarget(call)
	if (methodName == "create" || methodName == "defineProperties") &&
		object.AsIdentifier().Text == "Object" {
		return !requireGlobal || isGlobalReference(object, ctx)
	}
	return false
}

// descriptorCallTarget extracts the unwrapped identifier receiver and static
// method name of callNode, returning (nil, "") when the callee is not a simple
// identifier member access. It uses utils.ESTreeRuntimeExpression rather than
// utils.ESTreeCallCallee so parenthesized optional chains like
// `(Object?.defineProperty)(...)` still match.
func descriptorCallTarget(callNode *ast.Node) (*ast.Node, string) {
	callee := utils.ESTreeRuntimeExpression(callNode.Expression())
	if callee == nil {
		return nil, ""
	}

	var rawObject *ast.Node
	var methodName string
	switch callee.Kind {
	case ast.KindPropertyAccessExpression:
		rawObject = callee.Expression()
		if property := callee.Name(); property != nil && property.Kind == ast.KindIdentifier {
			methodName = property.AsIdentifier().Text
		}
	case ast.KindElementAccessExpression:
		rawObject = callee.Expression()
		argument := utils.ESTreeRuntimeExpression(callee.AsElementAccessExpression().ArgumentExpression)
		if value, ok := utils.GetStaticExpressionValue(argument); ok {
			methodName = value
		}
	default:
		return nil, ""
	}

	if methodName == "" {
		return nil, ""
	}
	object := utils.ESTreeRuntimeExpression(rawObject)
	if object == nil || object.Kind != ast.KindIdentifier {
		return nil, ""
	}
	return object, methodName
}

func isGlobalReference(node *ast.Node, ctx rule.RuleContext) bool {
	name := node.AsIdentifier().Text
	if !ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	if ctx.Refs != nil {
		if symbol := ctx.Refs.Resolve(node); symbol != nil {
			return !utils.IsValueSymbolDeclaredInFile(symbol, ctx.SourceFile)
		}
	}
	return !utils.IsShadowed(node, name)
}
