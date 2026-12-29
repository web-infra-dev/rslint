package prefer_number_properties

import (
	_ "embed"
	"fmt"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed prefer_number_properties.schema.json
var schemaJSON []byte

const (
	messageIDError      = "error"
	messageIDSuggestion = "suggestion"
)

type preferNumberPropertiesOptions struct {
	checkInfinity bool
	checkNaN      bool
}

type globalReference struct {
	node        *ast.Node
	name        string
	description string
	property    string
}

var (
	trackedNamesBase        = []string{"parseInt", "parseFloat", "isNaN", "isFinite"}
	trackedNamesNaN         = []string{"parseInt", "parseFloat", "isNaN", "isFinite", "NaN"}
	trackedNamesInfinity    = []string{"parseInt", "parseFloat", "isNaN", "isFinite", "Infinity"}
	trackedNamesNaNInfinity = []string{"parseInt", "parseFloat", "isNaN", "isFinite", "NaN", "Infinity"}
	globalObjectNames       = []string{"globalThis", "window", "self", "global"}
)

func trackedNamesForOptions(opts preferNumberPropertiesOptions) []string {
	switch {
	case opts.checkNaN && opts.checkInfinity:
		return trackedNamesNaNInfinity
	case opts.checkNaN:
		return trackedNamesNaN
	case opts.checkInfinity:
		return trackedNamesInfinity
	default:
		return trackedNamesBase
	}
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v64.0.0/docs/rules/prefer-number-properties.md
var PreferNumberPropertiesRule = rule.Rule{
	Name:   "unicorn/prefer-number-properties",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, trackedNamesForOptions(opts)...) {
			return nil
		}
		ruleCtx := ctx

		report := func(ref globalReference) {
			if isLeftHandSide(ref.node) {
				return
			}

			textRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, ref.node)
			msg := buildErrorMessage(ref.property, ref.description)
			if isSafeGlobalProperty(ref.name) {
				ruleCtx.ReportRangeWithDeferredFixes(textRange, msg, func() []rule.RuleFix {
					return buildFixes(ruleCtx.SourceFile, ref, textRange)
				})
				return
			}

			ruleCtx.ReportRangeWithDeferredSuggestions(textRange, msg, func() []rule.RuleSuggestion {
				return []rule.RuleSuggestion{{
					Message:  buildSuggestionMessage(ref.property, ref.description),
					FixesArr: buildFixes(ruleCtx.SourceFile, ref, textRange),
				}}
			})
		}

		listeners := rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				name := node.AsIdentifier().Text
				if !isTrackedGlobalName(name) || !enabled(name, opts) ||
					!ruleCtx.Globals.Access(name).IsDeclared() ||
					utils.IsNonReferenceIdentifier(node) || isShadowed(&ruleCtx, node, name) {
					return
				}
				report(referenceFromNode(node, name))
			},
		}
		if utils.SourceFileMayHaveMatchingIdentifier(ruleCtx.SourceFile, globalObjectNames, func(name string) bool {
			return ruleCtx.Globals.Access(name).IsDeclared()
		}) {
			checkMember := func(node *ast.Node) {
				if ref, ok := globalMemberReference(&ruleCtx, node, opts); ok {
					report(ref)
				}
			}
			listeners[ast.KindPropertyAccessExpression] = checkMember
			listeners[ast.KindElementAccessExpression] = checkMember
			listeners[ast.KindQualifiedName] = checkMember
		}
		return listeners
	},
}

var defaultOptions = preferNumberPropertiesOptions{
	checkInfinity: false,
	checkNaN:      true,
}

func resolveOptions(ctx rule.RuleContext, options []any) preferNumberPropertiesOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() preferNumberPropertiesOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) preferNumberPropertiesOptions {
	opts := defaultOptions
	if len(options) == 0 {
		return opts
	}
	optionsMap, _ := options[0].(map[string]any)
	if value, ok := optionsMap["checkInfinity"].(bool); ok {
		opts.checkInfinity = value
	}
	if value, ok := optionsMap["checkNaN"].(bool); ok {
		opts.checkNaN = value
	}
	return opts
}

func enabled(name string, opts preferNumberPropertiesOptions) bool {
	if name == "Infinity" && !opts.checkInfinity {
		return false
	}
	if name == "NaN" && !opts.checkNaN {
		return false
	}
	return true
}

func isTrackedGlobalName(name string) bool {
	switch name {
	case "parseInt", "parseFloat", "NaN", "Infinity", "isNaN", "isFinite":
		return true
	default:
		return false
	}
}

func isSafeGlobalProperty(name string) bool {
	switch name {
	case "parseInt", "parseFloat", "NaN", "Infinity":
		return true
	default:
		return false
	}
}

func isGlobalObjectName(name string) bool {
	switch name {
	case "globalThis", "global", "window", "self":
		return true
	default:
		return false
	}
}

func isShadowed(ctx *rule.RuleContext, node *ast.Node, name string) bool {
	if ctx.Refs != nil {
		if symbol := ctx.Refs.Resolve(node); symbol != nil {
			return utils.IsValueSymbolDeclaredInFile(symbol, ctx.SourceFile)
		}
	}
	return utils.IsShadowed(node, name)
}

func referenceFromNode(node *ast.Node, name string) globalReference {
	property := name
	description := name
	reportNode := node
	if name == "Infinity" {
		if unary := negativeUnaryParent(node); unary != nil {
			property = "NEGATIVE_INFINITY"
			description = "-Infinity"
			reportNode = unary
		} else {
			property = "POSITIVE_INFINITY"
		}
	}
	return globalReference{
		node:        reportNode,
		name:        name,
		description: description,
		property:    property,
	}
}

func globalMemberReference(ctx *rule.RuleContext, node *ast.Node, opts preferNumberPropertiesOptions) (globalReference, bool) {
	propertyName, ok := utils.AccessExpressionStaticName(node)
	object, property := utils.MemberExpressionParts(node)
	if node.Kind == ast.KindQualifiedName && property != nil {
		propertyName, ok = property.AsIdentifier().Text, true
	}
	if !ok || !isTrackedGlobalName(propertyName) || !enabled(propertyName, opts) {
		return globalReference{}, false
	}

	object = utils.SkipAssertionsAndParens(object)
	if object == nil || !ast.IsIdentifier(object) {
		return globalReference{}, false
	}
	objectName := object.AsIdentifier().Text
	if !isGlobalObjectName(objectName) || !ctx.Globals.Access(objectName).IsDeclared() ||
		isShadowed(ctx, object, objectName) {
		return globalReference{}, false
	}

	return referenceFromNode(node, propertyName), true
}

func negativeUnaryParent(node *ast.Node) *ast.Node {
	// ESTree wraps optional chains in ChainExpression, so upstream treats
	// `-globalThis?.Infinity` as replacing the positive member only.
	if ast.IsOptionalChain(node) {
		return nil
	}
	parent := utils.ESTreeParent(node)
	if parent == nil || parent.Kind != ast.KindPrefixUnaryExpression {
		return nil
	}
	prefix := parent.AsPrefixUnaryExpression()
	if prefix != nil && prefix.Operator == ast.KindMinusToken &&
		utils.ESTreeRuntimeExpression(prefix.Operand) == node {
		return parent
	}
	return nil
}

func isLeftHandSide(node *ast.Node) bool {
	if utils.IsWriteReference(node) {
		return true
	}
	parent := utils.ESTreeParent(node)
	// `delete globalThis.NaN` (and `delete (globalThis.NaN)`) is filtered as a
	// non-read, and `delete -Infinity` / `delete -(Infinity)` / `delete (-Infinity)`
	// (including through JavaScript JSDoc casts) must also be skipped because
	// replacing the negated operand with `Number.NEGATIVE_INFINITY` changes
	// `delete` from `true` to a strict-mode TypeError (or sloppy-mode `false`).
	// Optional chains are not filtered: upstream sees `delete globalThis?.NaN`
	// through ChainExpression.
	return parent != nil &&
		parent.Kind == ast.KindDeleteExpression &&
		utils.ESTreeRuntimeExpression(parent.Expression()) == node &&
		!ast.IsOptionalChain(node)
}

func buildErrorMessage(property, description string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDError,
		Description: fmt.Sprintf("Prefer `Number.%s` over `%s`.", property, description),
		Data: map[string]string{
			"property":    property,
			"description": description,
		},
	}
}

func buildSuggestionMessage(property, description string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDSuggestion,
		Description: fmt.Sprintf("Replace `%s` with `Number.%s`.", description, property),
		Data: map[string]string{
			"property":    property,
			"description": description,
		},
	}
}

func buildFixes(sf *ast.SourceFile, ref globalReference, textRange core.TextRange) []rule.RuleFix {
	replacement := "Number." + ref.property

	if ast.IsIdentifier(ref.node) {
		if shorthand := ref.node.Parent; shorthand != nil && shorthand.Kind == ast.KindShorthandPropertyAssignment {
			if shorthand.AsShorthandPropertyAssignment().Name() == ref.node {
				replacement = ref.name + ": " + replacement
			}
		}
	}

	replacement = safeNumberReplacementText(sf, textRange, replacement)
	return []rule.RuleFix{rule.RuleFixReplaceRange(textRange, replacement)}
}

// safeNumberReplacementText is the rule-specific fast path for
// utils.SafeReplacementText. Every replacement starts and ends with an
// identifier character, so only an immediately adjacent identifier character
// can merge with it. Looking at the two boundary runes avoids scanning all
// preceding tokens again for every reported reference.
func safeNumberReplacementText(sf *ast.SourceFile, textRange core.TextRange, replacement string) string {
	text := sf.Text()
	if textRange.Pos() > 0 {
		before, _ := utf8.DecodeLastRuneInString(text[:textRange.Pos()])
		if scanner.IsIdentifierPart(before) {
			replacement = " " + replacement
		}
	}
	if textRange.End() < len(text) {
		after, _ := utf8.DecodeRuneInString(text[textRange.End():])
		if scanner.IsIdentifierPart(after) {
			replacement += " "
		}
	}
	return replacement
}
