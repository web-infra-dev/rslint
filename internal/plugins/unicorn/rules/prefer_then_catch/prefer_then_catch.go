// Package prefer_then_catch ports eslint-plugin-unicorn's
// `prefer-then-catch` rule.
//
// It flags `.then(onFulfilled, onRejected)` calls where the rejection handler
// can be moved into a chained `.catch(...)`, and offers a suggestion that
// rewrites the call accordingly.
package prefer_then_catch

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

const (
	messageID           = "prefer-then-catch"
	suggestionMessageID = "prefer-then-catch/suggestion"
)

var (
	twoArgs         = 2
	thenCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "then",
		ArgumentsLength:     &twoArgs,
		RejectSpreadElement: true,
	}
	message = rule.RuleMessage{
		Id:          messageID,
		Description: "Prefer `.then(…).catch(…)` over passing a rejection handler to `.then()`.",
	}
	suggestionMessage = rule.RuleMessage{
		Id:          suggestionMessageID,
		Description: "Move the rejection handler to `.catch()`.",
	}
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v74.0.0/rules/prefer-then-catch.js
var PreferThenCatchRule = rule.Rule{
	Name:   "unicorn/prefer-then-catch",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "then") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, thenCallOptions)
				if !ok {
					return
				}

				args := node.Arguments()
				if len(args) != 2 {
					return
				}
				fulfillmentHandler := args[0]
				rejectionHandler := args[1]
				if isNullish(fulfillmentHandler, ruleCtx) || isNullish(rejectionHandler, ruleCtx) {
					return
				}

				if !canThenResultCatch(call, node, ruleCtx) {
					return
				}

				ruleCtx.ReportNodeWithDeferredSuggestions(
					call.Property,
					message,
					func() []rule.RuleSuggestion {
						return buildSuggestion(ruleCtx, node, rejectionHandler)
					},
				)
			},
		}
	},
}

// isNullish mirrors upstream's isNullish: `null`, `void <expr>`, or the
// identifier `undefined` when it resolves to the global. Parentheses and
// TypeScript assertion wrappers are transparent.
func isNullish(node *ast.Node, ctx rule.RuleContext) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindNullKeyword:
		return true
	case ast.KindVoidExpression:
		return true
	case ast.KindIdentifier:
		if node.AsIdentifier().Text != "undefined" {
			return false
		}
		return isGlobalUndefined(ctx, node)
	}
	return false
}

// isGlobalUndefined reports whether the identifier resolves to the global
// `undefined`, matching upstream's `isGlobalIdentifier` check.
func isGlobalUndefined(ctx rule.RuleContext, node *ast.Node) bool {
	return unicornutil.IsGlobalReference(ctx, node)
}

// canThenResultCatch mirrors upstream's canThenResultCatch. Without a
// type-aware program the rule reports by default; with a type checker it only
// reports when the receiver's `.catch` is callable.
func canThenResultCatch(call unicornutil.DotMethodCall, node *ast.Node, ctx rule.RuleContext) (result bool) {
	if ctx.TypeChecker == nil {
		return true
	}

	defer func() {
		// TypeScript can throw while resolving incomplete projects; mirror
		// upstream's try/catch by reporting on failure.
		if recover() != nil {
			result = true
		}
	}()

	tc := ctx.TypeChecker
	receiverType := tc.GetNonNullableType(tc.GetTypeAtLocation(call.Object))
	if utils.IsTypeAnyType(receiverType) || utils.IsTypeUnknownType(receiverType) {
		return true
	}
	if !isNativePromiseType(ctx, receiverType) {
		return false
	}

	resultType := tc.GetTypeAtLocation(node)
	return hasCallableCatch(resultType, tc, node)
}

// isNativePromiseType mirrors upstream's isNativePromiseType: it accepts only
// a type whose direct symbol is the default-library Promise. In particular,
// this deliberately does not follow base types, intersection constituents, or
// type-parameter constraints.
func isNativePromiseType(ctx rule.RuleContext, t *checker.Type) bool {
	symbol := checker.Type_symbol(t)
	return symbol != nil && symbol.Name() == "Promise" && typeutil.IsSymbolFromDefaultLibrary(program.FromContext(&ctx), symbol)
}

// hasCallableCatch mirrors upstream's hasCallableCatch. A union type is only
// considered catch-able when every constituent has a callable `catch`.
func hasCallableCatch(t *checker.Type, tc *checker.Checker, location *ast.Node) bool {
	if utils.IsUnionType(t) {
		for _, part := range t.Types() {
			if !hasCallableCatch(part, tc, location) {
				return false
			}
		}
		return true
	}

	catchMethod := checker.Checker_getPropertyOfType(tc, t, "catch")
	if catchMethod == nil {
		return false
	}
	catchType := tc.GetTypeOfSymbolAtLocation(catchMethod, location)
	return len(utils.GetCallSignatures(tc, catchType)) > 0
}

// isRejectionHandlerSafeToMove reports whether the rejection handler can be
// pulled out of `.then(...)` and re-attached as `.catch(...)`. Only identifiers
// and function-like nodes are safe; any call expression (which may have side
// effects) is rejected.
func isRejectionHandlerSafeToMove(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	return ast.IsIdentifier(node) || ast.IsFunctionLike(node)
}

// argumentRemovalRange returns the half-open source range to remove when
// dropping the rejection-handler argument. Mirrors upstream's
// getArgumentRemovalRange + getRejectionHandlerRemovalRange: the range starts
// at the comma BEFORE the rejection handler and ends just after the trailing
// comma (or just after the handler if no trailing comma).
func argumentRemovalRange(sourceFile *ast.SourceFile, callExpression *ast.Node, handlerRange core.TextRange) (core.TextRange, bool) {
	prevToken, ok := utils.PreviousTokenBefore(sourceFile, callExpression, handlerRange.Pos())
	if !ok || prevToken.Kind != ast.KindCommaToken {
		return core.TextRange{}, false
	}

	end := handlerRange.End()
	if nextToken, ok := utils.TokenAtOrAfter(sourceFile, handlerRange.End()); ok && nextToken.Kind == ast.KindCommaToken {
		end = nextToken.End
	}

	return core.NewTextRange(prevToken.Start, end), true
}

// buildSuggestion constructs the `.then(...).catch(...)` rewrite, or returns
// nil when the rejection handler cannot safely be moved (side effects, a
// comment in the discarded separator/trivia, or a comment between it and the
// closing paren). Comments within the handler move with its source text.
func buildSuggestion(ctx rule.RuleContext, callExpression *ast.Node, rejectionHandler *ast.Node) []rule.RuleSuggestion {
	if !isRejectionHandlerSafeToMove(rejectionHandler) {
		return nil
	}

	sourceFile := ctx.SourceFile
	handlerRange := utils.TrimNodeTextRange(sourceFile, rejectionHandler)
	removalRange, ok := argumentRemovalRange(sourceFile, callExpression, handlerRange)
	if !ok {
		return nil
	}

	argsCloseParen := callExpression.End() - 1
	if argsCloseParen < 0 || sourceFile.Text()[argsCloseParen] != ')' {
		argsCloseParen = callExpression.End()
	}

	comments := ctx.Comments.All()
	// The removal range also covers the handler, whose source is inserted into
	// `.catch(...)`. Only comments in the separator before it or trailing
	// between the handler and the closing paren would be discarded.
	if utils.HasCommentInSpan(comments, removalRange.Pos(), handlerRange.Pos()) {
		return nil
	}
	if utils.HasCommentInSpan(comments, handlerRange.End(), argsCloseParen) {
		return nil
	}

	rejectionHandlerText := sourceFile.Text()[handlerRange.Pos():handlerRange.End()]
	insertRange := core.NewTextRange(callExpression.End(), callExpression.End())

	return []rule.RuleSuggestion{{
		Message: suggestionMessage,
		FixesArr: []rule.RuleFix{
			rule.RuleFixRemoveRange(removalRange),
			rule.RuleFixReplaceRange(insertRange, ".catch("+rejectionHandlerText+")"),
		},
	}}
}
