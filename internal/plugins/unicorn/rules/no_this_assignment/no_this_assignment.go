package no_this_assignment

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const messageID = "no-this-assignment"

func assignmentMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageID,
		Description: fmt.Sprintf("Do not assign `this` to `%s`.", name),
		Data:        map[string]string{"name": name},
	}
}

// NoThisAssignmentRule disallows assigning this directly to an identifier.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v73.0.0/rules/no-this-assignment.js
var NoThisAssignmentRule = rule.Rule{
	Name:   "unicorn/no-this-assignment",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "this") {
			return nil
		}
		ruleCtx := ctx
		checkAssignment := func(reportNode, variableNode *ast.Node) {
			if variableNode == nil {
				return
			}
			variableNode = ast.SkipParentheses(variableNode)
			if variableNode.Kind != ast.KindIdentifier {
				return
			}

			ruleCtx.ReportNode(reportNode, assignmentMessage(variableNode.AsIdentifier().Text))
		}

		return rule.RuleListeners{
			ast.KindThisKeyword: func(node *ast.Node) {
				parent := node.Parent
				for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
					parent = parent.Parent
				}
				if parent == nil {
					return
				}

				switch parent.Kind {
				case ast.KindVariableDeclaration:
					declaration := parent.AsVariableDeclaration()
					if declaration.Initializer != nil && ast.SkipParentheses(declaration.Initializer) == node {
						checkAssignment(parent, declaration.Name())
					}
				case ast.KindBinaryExpression:
					binary := parent.AsBinaryExpression()
					if binary.OperatorToken == nil || !ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
						return
					}
					if utils.IsDefaultValueInDestructuringAssignment(parent) {
						return
					}
					if binary.Right != nil && ast.SkipParentheses(binary.Right) == node {
						checkAssignment(parent, binary.Left)
					}
				}
			},
		}
	},
}
