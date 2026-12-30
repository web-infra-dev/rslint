package no_wrapper_object_types

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// classNames mirrors the upstream `classNames` Set verbatim. Order is
// alphabetical so a `grep` of "Object" or "Symbol" lands on the canonical
// entry rather than a comment.
var classNames = map[string]struct{}{
	"BigInt":  {},
	"Boolean": {},
	"Number":  {},
	"Object":  {},
	"String":  {},
	"Symbol":  {},
}

func buildBannedClassTypeMessage(typeName, preferred string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "bannedClassType",
		Description: "Prefer using the primitive `" + preferred + "` as a type name, rather than the upper-cased `" + typeName + "`.",
		Data: map[string]string{
			"preferred": preferred,
			"typeName":  typeName,
		},
	}
}

var wrapperObjectTypeNames = []string{
	"BigInt",
	"Boolean",
	"Number",
	"Object",
	"String",
	"Symbol",
}

var NoWrapperObjectTypesRule = rule.CreateRule(rule.Rule{
	Name:             "no-wrapper-object-types",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, wrapperObjectTypeNames...) {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		// checkBannedTypes mirrors upstream's local `checkBannedTypes` —
		// `node` is the inner TypeName identifier. The compiler also uses
		// TypeReference for heritage entries, which must not receive the fix.
		checkBannedTypes := func(node *ast.Node, includeFix bool) {
			if node == nil || node.Kind != ast.KindIdentifier {
				return
			}
			typeName := node.AsIdentifier().Text
			if _, banned := classNames[typeName]; !banned {
				return
			}
			if !typescriptutil.IsReferenceToGlobalIdentifier(ruleCtx, node) {
				return
			}
			preferred := ecmascript.StringToLowerCase(typeName)
			msg := buildBannedClassTypeMessage(typeName, preferred)
			if includeFix {
				ruleCtx.ReportNodeWithDeferredFixes(node, msg, func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixReplace(ruleCtx.SourceFile, node, preferred)}
				})
				return
			}
			ruleCtx.ReportNode(node, msg)
		}

		return rule.RuleListeners{
			ast.KindTypeReference: func(node *ast.Node) {
				ref := node.AsTypeReferenceNode()
				if ref == nil {
					return
				}
				checkBannedTypes(ref.TypeName, !typescriptutil.IsClassImplementsOrInterfaceExtends(node))
			},
		}
	},
})
