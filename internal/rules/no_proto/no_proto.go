package no_proto

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// https://eslint.org/docs/latest/rules/no-proto
var NoProtoRule = rule.Rule{
	Name:   "no-proto",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "__proto__") {
			return nil
		}
		ruleCtx := ctx
		msg := rule.RuleMessage{
			Id:          "unexpectedProto",
			Description: "The '__proto__' property is deprecated.",
		}

		return rule.RuleListeners{
			ast.KindQualifiedName: func(node *ast.Node) {
				qn := node.AsQualifiedName()
				if qn != nil && qn.Right != nil && utils.IsHeritageQualifiedName(node) && qn.Right.Text() == "__proto__" {
					ruleCtx.ReportNode(node, msg)
				}
			},
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				propAccess := node.AsPropertyAccessExpression()
				if propAccess == nil {
					return
				}
				if name := propAccess.Name(); name != nil && name.Text() == "__proto__" {
					ruleCtx.ReportNode(node, msg)
				}
			},
			ast.KindElementAccessExpression: func(node *ast.Node) {
				elemAccess := node.AsElementAccessExpression()
				if elemAccess != nil && utils.GetStaticStringValue(elemAccess.ArgumentExpression) == "__proto__" {
					ruleCtx.ReportNode(node, msg)
				}
			},
		}
	},
}
