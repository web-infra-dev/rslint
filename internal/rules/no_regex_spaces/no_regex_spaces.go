package no_regex_spaces

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
)

var spacesPatternRe = regexp.MustCompile(`( {2,})(?: [+*{?]|[^+*{?]|$)`)

// https://eslint.org/docs/latest/rules/no-regex-spaces
var NoRegexSpacesRule = rule.Rule{
	Name:   "no-regex-spaces",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		sf := ctx.SourceFile
		// Every reportable regex literal or RegExp("...") raw source contains at least two consecutive spaces.
		if sf != nil && !strings.Contains(sf.Text(), "  ") {
			return nil
		}
		mayCallRegExp := utils.SourceFileMayHaveIdentifierInContext(ctx, "RegExp")
		mayHaveRegexLiteral := sf == nil || strings.IndexByte(sf.Text(), '/') >= 0
		if !mayCallRegExp && !mayHaveRegexLiteral {
			return nil
		}

		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		listeners := make(rule.RuleListeners, 3)
		if mayHaveRegexLiteral {
			listeners[ast.KindRegularExpressionLiteral] = func(node *ast.Node) {
				text := node.Text()
				if !strings.Contains(text, "  ") {
					return
				}
				pattern, flagsStr := utils.ExtractRegexPatternAndFlags(text)
				if pattern == "" {
					return
				}
				nodeRange := utils.TrimNodeTextRange(sf, node)
				rawPatternStart := nodeRange.Pos() + 1
				reportAndMaybeFix(ruleCtx, node, pattern, pattern, rawPatternStart, regexputil.ParseRegexFlags(flagsStr))
			}
		}
		if mayCallRegExp {
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				call := node.AsCallExpression()
				checkRegExpConstructor(ruleCtx, call.Expression, call.Arguments, node)
			}
			listeners[ast.KindNewExpression] = func(node *ast.Node) {
				newExpr := node.AsNewExpression()
				checkRegExpConstructor(ruleCtx, newExpr.Expression, newExpr.Arguments, node)
			}
		}
		return listeners
	},
}

func reportAndMaybeFix(ctx rule.RuleContext, reportNode *ast.Node, pattern, rawPattern string, rawPatternStart int, flags regexputil.RegexFlags) {
	// Fast path: skip if raw source has no consecutive spaces. This mirrors
	// ESLint's early-out — avoids false positives like RegExp(' \ ') where
	// the parsed pattern has two adjacent spaces but the source doesn't.
	if !strings.Contains(rawPattern, "  ") {
		return
	}

	// Match ESLint's `try { regExpParser.parsePattern(...) } catch { return }`:
	// skip any pattern that fails to parse under its flags.
	if !regexputil.IsValidRegexPattern(pattern, flags) {
		return
	}

	classRanges := collectClassRanges(pattern, flags)

	matches := spacesPatternRe.FindAllStringSubmatchIndex(pattern, -1)
	for _, m := range matches {
		index := m[2]
		length := m[3] - m[2]

		if indexInAnyRange(index, classRanges) {
			continue
		}

		msg := rule.RuleMessage{
			Id:          "multipleSpaces",
			Description: fmt.Sprintf("Spaces are hard to count. Use {%d}.", length),
		}
		if pattern == rawPattern {
			ctx.ReportNodeWithDeferredFixes(reportNode, msg, func() []rule.RuleFix {
				return []rule.RuleFix{
					rule.RuleFixReplaceRange(
						core.NewTextRange(rawPatternStart+index, rawPatternStart+index+length),
						fmt.Sprintf(" {%d}", length),
					),
				}
			})
		} else {
			ctx.ReportNode(reportNode, msg)
		}
		// Report only the first occurrence of consecutive spaces.
		return
	}
}

func checkRegExpConstructor(ctx rule.RuleContext, callee *ast.Node, args *ast.NodeList, reportNode *ast.Node) {
	callee = ast.SkipParentheses(callee)
	if callee == nil || callee.Kind != ast.KindIdentifier || callee.AsIdentifier().Text != "RegExp" {
		return
	}
	if utils.IsShadowed(callee, "RegExp") {
		return
	}
	if args == nil || len(args.Nodes) == 0 {
		return
	}

	patternNode := args.Nodes[0]
	if patternNode.Kind != ast.KindStringLiteral {
		return
	}
	pattern := patternNode.AsStringLiteral().Text

	sf := ctx.SourceFile
	patternRange := utils.TrimNodeTextRange(sf, patternNode)
	rawFull := sf.Text()[patternRange.Pos():patternRange.End()]
	if len(rawFull) < 2 {
		return
	}
	rawPattern := rawFull[1 : len(rawFull)-1]
	rawPatternStart := patternRange.Pos() + 1

	flagsStr := ""
	if len(args.Nodes) >= 2 {
		flagsNode := args.Nodes[1]
		if flagsNode.Kind != ast.KindStringLiteral {
			// Flags cannot be determined — ESLint skips in this case.
			return
		}
		flagsStr = flagsNode.AsStringLiteral().Text
	}

	reportAndMaybeFix(ctx, reportNode, pattern, rawPattern, rawPatternStart, regexputil.ParseRegexFlags(flagsStr))
}

// collectClassRanges returns byte ranges [start, end) for every character class
// in the pattern (including v-flag nested classes). Ranges are sorted by start
// and may overlap (outer wraps inner).
func collectClassRanges(pattern string, flags regexputil.RegexFlags) []classRange {
	var ranges []classRange
	regexputil.IterateRegexCharacterClasses(pattern, flags, func(start, end int) {
		ranges = append(ranges, classRange{start: start, end: end})
	})
	// IterateRegexCharacterClasses under v-flag visits nested classes first,
	// so sort ascending to let binary search short-circuit.
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	return ranges
}

type classRange struct {
	start int
	end   int
}

func indexInAnyRange(idx int, ranges []classRange) bool {
	for _, cr := range ranges {
		if idx < cr.start {
			return false
		}
		if idx < cr.end {
			return true
		}
	}
	return false
}
