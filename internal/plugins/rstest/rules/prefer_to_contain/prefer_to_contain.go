package prefer_to_contain

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_to_contain"
)

func isUnshadowedRuntimeGlobal(ctx rule.RuleContext, node *ast.Node, name string) bool {
	if node == nil || node.Kind != ast.KindIdentifier || node.AsIdentifier().Text != name ||
		!ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	if ctx.Refs != nil {
		return ctx.Refs.ResolveInFileWithMeaning(node, ast.SymbolFlagsValue|ast.SymbolFlagsAlias) == nil &&
			!ctx.Refs.HasImplicitWrapperBinding(name)
	}
	return !utils.IsShadowed(node, name)
}

func isExplicitNaN(ctx rule.RuleContext, node *ast.Node) bool {
	node = testFramework.FollowTypeAssertionChain(node)
	if node == nil {
		return false
	}
	if node.Kind == ast.KindIdentifier {
		return isUnshadowedRuntimeGlobal(ctx, node, "NaN")
	}
	if name, ok := utils.AccessExpressionStaticName(node); !ok || name != "NaN" {
		return false
	}
	receiver := testFramework.FollowTypeAssertionChain(utils.AccessExpressionObject(node))
	if receiver == nil || receiver.Kind != ast.KindIdentifier {
		if name, ok := utils.AccessExpressionStaticName(receiver); !ok || name != "Number" {
			return false
		}
		receiver = testFramework.FollowTypeAssertionChain(utils.AccessExpressionObject(receiver))
		return isUnshadowedRuntimeGlobal(ctx, receiver, "globalThis")
	}
	name := receiver.AsIdentifier().Text
	return (name == "Number" || name == "globalThis") &&
		isUnshadowedRuntimeGlobal(ctx, receiver, name)
}

func shouldIgnoreRegexpItem(receiver, item *ast.Node) bool {
	receiver = testFramework.FollowTypeAssertionChain(receiver)
	item = testFramework.FollowTypeAssertionChain(item)
	if receiver == nil || item == nil || item.Kind != ast.KindRegularExpressionLiteral {
		return false
	}
	// A RegExp is a valid array item, but String.prototype.includes throws for
	// one while Rstest's matcher delegates to Chai's string indexOf path. In a
	// source-only rule an arbitrary receiver cannot be proven non-string, so
	// only the syntactically certain array case is safe to recommend and fix.
	return receiver.Kind != ast.KindArrayLiteralExpression
}

func isSafeToMove(node *ast.Node) bool {
	node = testFramework.FollowTypeAssertionChain(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindThisKeyword, ast.KindSuperKeyword,
		ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		return unary != nil && unary.Operator == ast.KindExclamationToken &&
			isSafeToMove(unary.Operand)
	case ast.KindArrayLiteralExpression:
		array := node.AsArrayLiteralExpression()
		if array == nil {
			return false
		}
		for _, element := range array.Elements.Nodes {
			if element.Kind == ast.KindSpreadElement || !isSafeToMove(element) {
				return false
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		object := node.AsObjectLiteralExpression()
		if object == nil {
			return false
		}
		for _, property := range object.Properties.Nodes {
			switch property.Kind {
			case ast.KindPropertyAssignment:
				assignment := property.AsPropertyAssignment()
				if assignment == nil || !isSafePropertyName(assignment.Name()) || !isSafeToMove(assignment.Initializer) {
					return false
				}
			case ast.KindShorthandPropertyAssignment:
				shorthand := property.AsShorthandPropertyAssignment()
				if shorthand == nil || shorthand.ObjectAssignmentInitializer != nil || !isSafeToMove(shorthand.Name()) {
					return false
				}
			default:
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isSafePropertyName(node *ast.Node) bool {
	return node != nil && node.Kind != ast.KindComputedPropertyName
}

func hasContainmentChangingChaiFlag(parsed *rstestUtils.ParsedRstestExpectCall) bool {
	for _, entry := range parsed.MemberEntries {
		if entry.Node == parsed.MatcherEntry.Node {
			return false
		}
		if entry.Name == "deep" {
			return true
		}
	}
	return false
}

func endsAtOnlyMatcher(parsed *rstestUtils.ParsedRstestExpectCall) bool {
	return len(parsed.Matchers) == 1 &&
		len(parsed.MemberEntries) > 0 &&
		parsed.MemberEntries[len(parsed.MemberEntries)-1].Node == parsed.MatcherEntry.Node
}

var PreferToContainRule = shared.NewRule(shared.Config{
	Name:   "rstest/prefer-to-contain",
	MayRun: rstestUtils.MayContainRstestExpect,
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{Parse: func(node *ast.Node) *shared.ExpectCall {
			parsed := analysis.ParseExpectCall(node)
			if parsed == nil ||
				parsed.Reason != rstestUtils.RstestExpectParseReasonNone ||
				parsed.Head == nil ||
				(parsed.Entry != rstestUtils.RstestExpectEntryCall && parsed.Entry != rstestUtils.RstestExpectEntrySoft) ||
				parsed.MatcherEntry == nil ||
				!endsAtOnlyMatcher(parsed) ||
				parsed.Matchers[0].Kind != rstestUtils.RstestExpectMatcherCall ||
				testFramework.IsComputedIdentifierAccessor(parsed.MatcherEntry.Node) ||
				hasContainmentChangingChaiFlag(parsed) {
				return nil
			}

			for _, modifier := range parsed.Modifiers {
				if modifier == "resolves" || modifier == "rejects" {
					return nil
				}
			}

			matcherCall := testFramework.InvokedAccessorCall(parsed.MatcherEntry)
			if matcherCall == nil {
				return nil
			}
			return &shared.ExpectCall{
				HeadCall: parsed.Head, MatcherCall: matcherCall, MatcherEntry: *parsed.MatcherEntry,
				Matcher: parsed.Matcher, Modifiers: parsed.ModifierEntries,
			}
		}}
	},
	IgnoreMatch: func(ctx rule.RuleContext, matched shared.Match) bool {
		// Array.prototype.includes uses SameValueZero, while Rstest's current
		// Vitest matcher layer delegates array containment to indexOf. Rewriting
		// an explicit NaN would therefore reverse a passing assertion.
		return isExplicitNaN(ctx, matched.Item) || shouldIgnoreRegexpItem(matched.Receiver, matched.Item)
	},
	BuildFixes: func(ctx rule.RuleContext, matched shared.Match) []rule.RuleFix {
		if !isSafeToMove(matched.Item) {
			return nil
		}
		fixes := shared.BuildFixes(ctx, matched)
		if len(fixes) == 0 {
			return nil
		}
		for _, call := range []*ast.Node{matched.Expect.HeadCall, matched.Expect.MatcherCall} {
			if typeArguments, ok := testFramework.CallTypeArgumentListRange(ctx.SourceFile, call); ok {
				if utils.HasCommentInSpan(ctx.Comments.All(), typeArguments.Pos(), typeArguments.End()) {
					return nil
				}
				fixes = append(fixes, rule.RuleFixRemoveRange(typeArguments))
			}
		}
		return fixes
	},
})
