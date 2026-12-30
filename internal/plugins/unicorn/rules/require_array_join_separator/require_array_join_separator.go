package require_array_join_separator

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const messageID = "require-array-join-separator"

var missingSeparatorMessage = rule.RuleMessage{
	Id:          messageID,
	Description: "Missing the separator argument.",
}

func directCallParenthesesRange(sourceFile *ast.SourceFile, node *ast.Node) (core.TextRange, core.TextRange, bool) {
	call := node.AsCallExpression()
	if call == nil || call.Expression == nil {
		return core.TextRange{}, core.TextRange{}, false
	}

	scanStart := call.Expression.End()
	if call.TypeArguments != nil && len(call.TypeArguments.Nodes) > 0 {
		scanStart = call.TypeArguments.End()
	}

	s := scanner.GetScannerForSourceFile(sourceFile, scanStart)
	for s.Token() != ast.KindOpenParenToken && s.TokenStart() < node.End() {
		s.Scan()
	}
	if s.Token() != ast.KindOpenParenToken {
		return core.TextRange{}, core.TextRange{}, false
	}
	opening := s.TokenRange()
	s.Scan()
	if s.Token() != ast.KindCloseParenToken || s.TokenEnd() != node.End() {
		return core.TextRange{}, core.TextRange{}, false
	}

	return opening, s.TokenRange(), true
}

func prototypeCallSuffix(sourceFile *ast.SourceFile, node *ast.Node, argument *ast.Node) (core.TextRange, int, ast.Kind, bool) {
	if argument == nil {
		return core.TextRange{}, 0, ast.KindUnknown, false
	}

	// Start after the argument so regex literals and nested calls inside it are
	// never re-scanned as ordinary tokens. Only trivia, an optional trailing
	// comma, and the call's closing parenthesis can occur in this suffix.
	s := scanner.GetScannerForSourceFile(sourceFile, argument.End())
	penultimateEnd := argument.End()
	penultimateKind := ast.KindUnknown
	if s.Token() == ast.KindCommaToken {
		penultimateEnd = s.TokenEnd()
		penultimateKind = ast.KindCommaToken
		s.Scan()
	}
	if s.Token() != ast.KindCloseParenToken || s.TokenEnd() != node.End() {
		return core.TextRange{}, 0, ast.KindUnknown, false
	}

	return s.TokenRange(), penultimateEnd, penultimateKind, true
}

func appendSeparatorFix(closing core.TextRange, penultimateKind ast.Kind, isPrototypeMethod bool) rule.RuleFix {
	separator := "','"
	if isPrototypeMethod {
		if penultimateKind == ast.KindCommaToken {
			// A trailing comma is already present; retain it and add the new
			// argument using the same spacing as unicorn's appendArgument.
			return rule.RuleFixReplaceRange(core.NewTextRange(closing.Pos(), closing.Pos()), " "+separator+",")
		}
		return rule.RuleFixReplaceRange(core.NewTextRange(closing.Pos(), closing.Pos()), ", "+separator)
	}

	return rule.RuleFixReplaceRange(core.NewTextRange(closing.Pos(), closing.Pos()), separator)
}

var (
	zeroArguments   = 0
	oneArgument     = 1
	joinCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "join",
		ArgumentsLength:     &zeroArguments,
		AllowOptionalMember: true,
	}
	prototypeCallOptions = unicornutil.DotMethodCallOptions{
		Method:          "call",
		ArgumentsLength: &oneArgument,
	}
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v64.0.0/docs/rules/require-array-join-separator.md
var RequireArrayJoinSeparatorRule = rule.Rule{
	Name:   "unicorn/require-array-join-separator",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "join") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				var prototypeArgument *ast.Node
				call, directMethod := unicornutil.MatchDotMethodCall(node, joinCallOptions)
				if !directMethod {
					call, directMethod = unicornutil.MatchDotMethodCall(node, prototypeCallOptions)
					arguments := node.Arguments()
					if !directMethod || ast.IsSpreadElement(arguments[0]) ||
						!unicornutil.IsArrayPrototypeProperty(call.Object, "join") {
						return
					}
					prototypeArgument = arguments[0]
				}

				isPrototypeMethod := prototypeArgument != nil
				var closing core.TextRange
				var start int
				penultimateKind := ast.KindUnknown
				if isPrototypeMethod {
					var ok bool
					closing, start, penultimateKind, ok = prototypeCallSuffix(ruleCtx.SourceFile, node, prototypeArgument)
					if !ok {
						return
					}
				} else {
					opening, directClosing, ok := directCallParenthesesRange(ruleCtx.SourceFile, node)
					if !ok {
						return
					}
					closing = directClosing
					start = opening.Pos()
				}
				reportRange := core.NewTextRange(start, closing.End())
				ruleCtx.ReportRangeWithDeferredFixes(
					reportRange,
					missingSeparatorMessage,
					func() []rule.RuleFix {
						return []rule.RuleFix{appendSeparatorFix(closing, penultimateKind, isPrototypeMethod)}
					},
				)
			},
		}
	},
}
