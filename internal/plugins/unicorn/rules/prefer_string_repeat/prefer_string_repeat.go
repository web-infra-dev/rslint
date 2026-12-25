// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_string_repeat

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed prefer_string_repeat.schema.json
var schemaJSON []byte

var PreferStringRepeatRule = rule.Rule{
	Name:   "unicorn/prefer-string-repeat",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		minimum := 3
		if len(options) > 0 {
			config, _ := options[0].(map[string]any)
			if n, ok := utils.CoerceIntegral(config["minimumRepetitions"]); ok && n >= 2 {
				minimum = n
			}
		}
		review := needsTypeReview(ctx)
		check := func(node *ast.Node) {
			value := node.Text()
			if len(value) < minimum {
				return
			}
			ch, _ := utf8.DecodeRuneInString(value)
			if !ecmascript.IsWhiteSpaceOrLineTerminator(ch) {
				return
			}
			count := 0
			for _, r := range value {
				if r != ch {
					return
				}
				count++
			}
			if count < minimum || inLiteralContext(node) {
				return
			}
			parent := utils.ESTreeParent(node)
			if (ast.IsTaggedTemplateExpression(parent) && parent.AsTaggedTemplateExpression().Template == node) ||
				unicornutil.RequiresStringLiteral(node, parent) || unicornutil.IsInlineSnapshot(node, parent) {
				return
			}

			message := rule.RuleMessage{Id: "prefer-string-repeat", Description: "Use `String#repeat()` for repeated whitespace."}
			edits := func() []rule.RuleFix {
				replacement := fmt.Sprintf("'%s'.repeat(%d)", escapeWhitespace(ch), count)
				if unicornutil.IsInUnparenthesizedConstructorCallee(node) {
					replacement = "(" + replacement + ")"
				}
				return append(unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, node), rule.RuleFixReplace(ctx.SourceFile, node, replacement))
			}
			if review {
				ctx.ReportNodeWithDeferredSuggestions(node, message, func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{{Message: rule.RuleMessage{Id: "replace", Description: "Replace the literal with `String#repeat()`."}, FixesArr: edits()}}
				})
			} else {
				ctx.ReportNodeWithDeferredFixes(node, message, edits)
			}
		}
		return rule.RuleListeners{ast.KindStringLiteral: check, ast.KindNoSubstitutionTemplateLiteral: check}
	},
}

func escapeWhitespace(ch rune) string {
	switch ch {
	case ' ':
		return " "
	case '\t':
		return `\t`
	case '\n':
		return `\n`
	case '\r':
		return `\r`
	case '\f':
		return `\f`
	default:
		return fmt.Sprintf(`\u{%X}`, ch)
	}
}

// Const assertions and satisfies can constrain literals nested in arrays and
// objects. A call or object spread interrupts that contextual typing.
func inLiteralContext(node *ast.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		switch parent.Kind {
		case ast.KindSatisfiesExpression:
			return true
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if ast.IsConstTypeReference(ast.SkipTypeParentheses(parent.Type())) {
				return true
			}
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
			ast.KindPropertyAssignment, ast.KindComputedPropertyName, ast.KindSpreadElement:
		default:
			return false
		}
	}
	return false
}

var checkDirective = regexp.MustCompile(`(?i)^@ts-check\b`)
var typeTag = regexp.MustCompile(`@(?:param|arg|argument|type|returns?|template|this|overload|satisfies|constructor|class|implements|extends|augments)\b`)

func needsTypeReview(ctx rule.RuleContext) bool {
	if !ast.IsSourceFileJS(ctx.SourceFile) {
		return true
	}
	if opts := program.FromContext(&ctx).Options(); opts != nil && opts.CheckJs == core.TSTrue {
		return true
	}
	for _, comment := range ctx.Comments.All() {
		value := ecmascript.StringTrim(utils.CommentValue(ctx.SourceFile.Text(), comment))
		directive := value
		if strings.HasPrefix(value, "*") || strings.HasPrefix(value, "/") {
			directive = ecmascript.StringTrim(value[1:])
		}
		if checkDirective.MatchString(directive) || (comment.Kind == ast.KindMultiLineCommentTrivia && strings.HasPrefix(value, "*") && typeTag.MatchString(value)) {
			return true
		}
	}
	return false
}
