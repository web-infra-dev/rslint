package no_setter_return

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/accessor"
)

func buildSetterMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "returnsValue",
		Description: "Setter cannot return a value.",
	}
}

// findEnclosingFunction walks up from a node to find the nearest enclosing
// function-like boundary.
func findEnclosingFunction(node *ast.Node) *ast.Node {
	return ast.FindAncestor(node.Parent, ast.IsFunctionLikeDeclaration)
}

// isSetterFunction checks if a function-like node is used as a setter.
func isSetterFunction(node *ast.Node, ctx rule.RuleContext, checkDescriptor bool) bool {
	if node == nil {
		return false
	}

	// Set accessor in object literal or class
	if node.Kind == ast.KindSetAccessor {
		return true
	}
	if !checkDescriptor {
		return false
	}

	parent := utils.ESTreeParent(node)
	if parent == nil {
		return false
	}

	// PropertyAssignment: { set: function(val) { ... } } or { set: (val) => ... }
	if parent.Kind == ast.KindPropertyAssignment {
		if utils.ESTreeRuntimeExpression(parent.Initializer()) == node {
			propName, ok := utils.GetStaticPropertyName(parent.Name())
			if ok && propName == "set" {
				descriptor := parent.Parent
				if descriptor != nil && descriptor.Kind == ast.KindObjectLiteralExpression {
					return accessor.IsPropertyDescriptor(ctx, descriptor, true)
				}
			}
		}
		return false
	}

	// MethodDeclaration: { set(val) { ... } } shorthand in a descriptor
	if node.Kind == ast.KindMethodDeclaration {
		propName, ok := utils.GetStaticPropertyName(node.Name())
		if ok && propName == "set" {
			if parent.Kind == ast.KindObjectLiteralExpression {
				return accessor.IsPropertyDescriptor(ctx, parent, true)
			}
		}
	}

	return false
}

func buildNoSetterReturnListeners(ctx rule.RuleContext) rule.RuleListeners {
	mayHaveDescriptor := accessor.MayHavePropertyDescriptorCall(ctx.SourceFile)
	listeners := rule.RuleListeners{
		ast.KindReturnStatement: func(node *ast.Node) {
			ret := node.AsReturnStatement()
			if ret.Expression == nil {
				return
			}
			enclosing := findEnclosingFunction(node)
			if enclosing != nil && isSetterFunction(enclosing, ctx, mayHaveDescriptor) {
				ctx.ReportNode(node, buildSetterMessage())
			}
		},
	}
	if mayHaveDescriptor {
		listeners[ast.KindArrowFunction] = func(node *ast.Node) {
			// Arrow with expression body used as setter in property descriptor:
			// e.g., { set: val => val }
			body := node.Body()
			if body == nil || body.Kind == ast.KindBlock {
				return
			}
			if isSetterFunction(node, ctx, true) {
				reportNode := utils.ESTreeRuntimeExpression(body)
				if reportNode == nil || ast.NodeIsMissing(reportNode) {
					reportNode = body
				}
				ctx.ReportNode(reportNode, buildSetterMessage())
			}
		}
	}
	return listeners
}

// NoSetterReturnRule disallows returning a value from a setter.
// Setters cannot meaningfully return values; any return value is silently ignored.
// A bare `return;` (without a value) is allowed for control flow.
var NoSetterReturnRule = rule.Rule{
	Name:   "no-setter-return",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "set") {
			return nil
		}
		return buildNoSetterReturnListeners(ctx)
	},
}
