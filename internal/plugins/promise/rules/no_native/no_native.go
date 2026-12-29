package no_native

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

var NoNativeRule = rule.Rule{
	Name:   "promise/no-native",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHavePromise(ctx) {
			return nil
		}
		// Upstream accepts any authored definition in the global scope, even
		// one in a different TypeScript namespace. Module and CommonJS wrapper
		// bindings instead have to resolve the individual reference.
		if !ctx.Refs.HasNonGlobalProgramScope() && ctx.Refs.IsNameDefinedInFileWithMeaning(
			ctx.SourceFile.AsNode(), "Promise", scope.ReferenceDual.DeclarationMeaning()) {
			return nil
		}

		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				if node.Text() != "Promise" || !scope.IsReferenceIdentifierInFile(ruleCtx.SourceFile, node) {
					return
				}
				meaning := scope.ESLintReferenceSpace(node).DeclarationMeaning()
				if ruleCtx.Refs.ResolveInFileWithMeaning(node, meaning) != nil {
					return
				}
				// Configured globals, inline globals and TypeScript's libraries
				// do not supply the file-local definition required by this rule.
				// Identifiers already have their exact token end. Reuse tsgo's
				// trivia handling without allocating a scanner per diagnostic.
				start := scanner.GetTokenPosOfNode(node, ruleCtx.SourceFile, false)
				ruleCtx.ReportRange(node.Loc.WithPos(start), rule.RuleMessage{
					Id:          "name",
					Description: `"Promise" is not defined.`,
				})
			},
		}
	},
}
