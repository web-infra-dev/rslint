package no_unsafe_function_type

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildBannedFunctionTypeMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "bannedFunctionType",
		Description: "The `Function` type accepts any function-like value.\nPrefer explicitly defining any function parameters and return type.",
	}
}

var NoUnsafeFunctionTypeRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-function-type",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "Function") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		checkBannedType := func(ident *ast.Node) {
			if ident == nil || ident.Kind != ast.KindIdentifier {
				return
			}
			if ident.AsIdentifier().Text != "Function" {
				return
			}
			if !typescriptutil.IsReferenceToGlobalIdentifier(ruleCtx, ident) {
				return
			}
			ruleCtx.ReportNode(ident, buildBannedFunctionTypeMessage())
		}

		return rule.RuleListeners{
			ast.KindTypeReference: func(node *ast.Node) {
				ref := node.AsTypeReferenceNode()
				if ref == nil {
					return
				}
				checkBannedType(ref.TypeName)
			},
		}
	},
})
