// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package no_invalid_url_protocol_comparison

import (
	"regexp"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var scheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*:?$`)

func normalize(node *ast.Node) string {
	value := utils.GetStaticStringValue(utils.SkipAssertionsAndParens(node))
	if !scheme.MatchString(value) {
		return ""
	}
	return ecmascript.StringToLowerCase(strings.TrimSuffix(value, ":")) + ":"
}

func report(ctx rule.RuleContext, node *ast.Node, protocol string, fix bool) {
	node = utils.SkipAssertionsAndParens(node)
	if protocol == "" || protocol == node.Text() {
		return
	}
	message := rule.RuleMessage{Id: "no-invalid-url-protocol-comparison", Description: "`URL#protocol` values are lowercase and end with `:`. Compare with `" + protocol + "`."}
	if !fix {
		ctx.ReportNode(node, message)
		return
	}
	ctx.ReportNodeWithDeferredFixes(node, message, func() []rule.RuleFix {
		quote := utils.TrimmedNodeText(ctx.SourceFile, node)[:1]
		return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, quote+protocol+quote)}
	})
}

func isProtocol(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	object, property := utils.MemberExpressionParts(node)
	if object == nil || property == nil {
		return false
	}
	if ast.IsElementAccessExpression(node) {
		if utils.GetStaticStringValue(utils.SkipAssertionsAndParens(property)) != "protocol" {
			return false
		}
	} else if property.Text() != "protocol" {
		return false
	}
	return isURL(ctx, object)
}

var NoInvalidURLProtocolComparisonRule = rule.Rule{
	Name:   "unicorn/no-invalid-url-protocol-comparison",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		one, two := 1, 2
		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				b := node.AsBinaryExpression()
				if !ast.IsEqualityOperator(b.OperatorToken.Kind) {
					return
				}
				if isProtocol(ctx, b.Left) {
					report(ctx, b.Right, normalize(b.Right), true)
				} else if isProtocol(ctx, b.Right) {
					report(ctx, b.Left, normalize(b.Left), true)
				}
			},
			ast.KindSwitchStatement: func(node *ast.Node) {
				s := node.AsSwitchStatement()
				if !isProtocol(ctx, s.Expression) {
					return
				}
				// A fix must not create duplicate switch labels, even between two invalid cases.
				counts := make(map[string]int)
				clauses := s.CaseBlock.AsCaseBlock().Clauses.Nodes
				protocols := make([]string, len(clauses))
				for i, c := range clauses {
					if ast.IsCaseClause(c) {
						protocols[i] = normalize(c.AsCaseClause().Expression)
						counts[protocols[i]]++
					}
				}
				for i, p := range protocols {
					if p != "" {
						report(ctx, clauses[i].AsCaseClause().Expression, p, counts[p] == 1)
					}
				}
			},
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
					Methods:          []string{"includes", "indexOf", "lastIndexOf", "has"},
					MinimumArguments: &one, MaximumArguments: &two,
					RejectSpreadElement: true, AllowOptionalCall: true, AllowOptionalMember: true,
				})
				if !ok {
					return
				}
				array := utils.SkipAssertionsAndParens(call.Object)
				if call.Property.Text() == "has" {
					if len(node.Arguments()) != 1 || !ast.IsNewExpression(array) || len(array.Arguments()) != 1 {
						return
					}
					ctor := utils.SkipAssertionsAndParens(array.Expression())
					if !ast.IsIdentifier(ctor) || ctor.Text() != "Set" || !unicornutil.IsGlobalReference(ctx, ctor) {
						return
					}
					array = utils.SkipAssertionsAndParens(array.Arguments()[0])
				}
				if !ast.IsArrayLiteralExpression(array) || !isProtocol(ctx, node.Arguments()[0]) {
					return
				}
				for _, element := range array.AsArrayLiteralExpression().Elements.Nodes {
					report(ctx, element, normalize(element), true)
				}
			},
		}
	},
}
