// Package strict_boolean_expressions ports typescript-eslint's
// `@typescript-eslint/strict-boolean-expressions` rule to rslint.
//
// The rule restricts what values may appear in a boolean position (test
// expressions, `!` arguments, `&&` / `||` operands, truthiness-asserted call
// arguments, and the return value of array predicate callbacks). The set of
// "variant" types accumulated from a value's union constituents is matched
// against the user's `allow*` options to decide whether to report and which
// `messageId` / suggestion fixes to emit.
package strict_boolean_expressions

import (
	_ "embed"
	"fmt"
	"regexp"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed strict_boolean_expressions.schema.json
var schemaJSON []byte

type resolvedOptions struct {
	allowAny                                               bool
	allowNullableBoolean                                   bool
	allowNullableEnum                                      bool
	allowNullableNumber                                    bool
	allowNullableObject                                    bool
	allowNullableString                                    bool
	allowNumber                                            bool
	allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing bool
	allowString                                            bool
}

var defaultResolvedOptions = resolvedOptions{
	allowString:         true,
	allowNumber:         true,
	allowNullableObject: true,
}

func resolveOptions(ctx rule.RuleContext, options []any) resolvedOptions {
	if len(options) == 0 {
		return defaultResolvedOptions
	}
	return rule.CachedByOptions(ctx, options, func() resolvedOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) resolvedOptions {
	// Defaults match upstream:
	//   allowString=true, allowNumber=true, allowNullableObject=true,
	//   all other booleans default to false.
	opts := defaultResolvedOptions

	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)

	if value, ok := optsMap["allowAny"].(bool); ok {
		opts.allowAny = value
	}
	if value, ok := optsMap["allowNullableBoolean"].(bool); ok {
		opts.allowNullableBoolean = value
	}
	if value, ok := optsMap["allowNullableEnum"].(bool); ok {
		opts.allowNullableEnum = value
	}
	if value, ok := optsMap["allowNullableNumber"].(bool); ok {
		opts.allowNullableNumber = value
	}
	if value, ok := optsMap["allowNullableObject"].(bool); ok {
		opts.allowNullableObject = value
	}
	if value, ok := optsMap["allowNullableString"].(bool); ok {
		opts.allowNullableString = value
	}
	if value, ok := optsMap["allowNumber"].(bool); ok {
		opts.allowNumber = value
	}
	if value, ok := optsMap["allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing"].(bool); ok {
		opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing = value
	}
	if value, ok := optsMap["allowString"].(bool); ok {
		opts.allowString = value
	}
	return opts
}

// variantSet is a compact bitmask of the "variant" categories collected from a
// type's union constituents, matching upstream's `VariantType` set without
// heap-allocating maps or slices per condition.
type variantSet uint16

const (
	vtAny variantSet = 1 << iota
	vtBoolean
	vtEnum
	vtNever
	vtNullish
	vtNumber
	vtObject
	vtString
	vtTruthyBoolean
	vtTruthyNumber
	vtTruthyString
)

// ----- Messages ---------------------------------------------------------

func msgConditionErrorAny(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorAny",
		Description: fmt.Sprintf("Unexpected any value in %s. An explicit comparison or type conversion is required.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullableBoolean(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullableBoolean",
		Description: fmt.Sprintf("Unexpected nullable boolean value in %s. Please handle the nullish case explicitly.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullableEnum(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullableEnum",
		Description: fmt.Sprintf("Unexpected nullable enum value in %s. Please handle the nullish/zero/NaN cases explicitly.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullableNumber(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullableNumber",
		Description: fmt.Sprintf("Unexpected nullable number value in %s. Please handle the nullish/zero/NaN cases explicitly.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullableObject(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullableObject",
		Description: fmt.Sprintf("Unexpected nullable object value in %s. An explicit null check is required.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullableString(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullableString",
		Description: fmt.Sprintf("Unexpected nullable string value in %s. Please handle the nullish/empty cases explicitly.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorNullish() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNullish",
		Description: "Unexpected nullish value in conditional. The condition is always false.",
	}
}
func msgConditionErrorNumber(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorNumber",
		Description: fmt.Sprintf("Unexpected number value in %s. An explicit zero/NaN check is required.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorObject(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorObject",
		Description: fmt.Sprintf("Unexpected object value in %s. The condition is always true.", context),
		Data:        map[string]string{"context": context},
	}
}
func msgConditionErrorOther() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorOther",
		Description: "Unexpected value in conditional. A boolean expression is required.",
	}
}
func msgConditionErrorString(context string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionErrorString",
		Description: fmt.Sprintf("Unexpected string value in %s. An explicit empty string check is required.", context),
		Data:        map[string]string{"context": context},
	}
}

func msgNoStrictNullCheck() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noStrictNullCheck",
		Description: "This rule requires the `strictNullChecks` compiler option to be turned on to function correctly.",
	}
}

func msgPredicateCannotBeAsync() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "predicateCannotBeAsync",
		Description: "Predicate function should not be 'async'; expected a boolean return type.",
	}
}

func msgExplicitBooleanReturnType() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "explicitBooleanReturnType",
		Description: "Add an explicit `boolean` return type annotation.",
	}
}

// Suggestion-fix message builders.
func sugCastBoolean() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCastBoolean", Description: "Explicitly convert value to a boolean (`Boolean(value)`)"}
}
func sugCompareArrayLengthNonzero() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareArrayLengthNonzero", Description: "Change condition to check array's length (`value.length > 0`)"}
}
func sugCompareArrayLengthZero() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareArrayLengthZero", Description: "Change condition to check array's length (`value.length === 0`)"}
}
func sugCompareEmptyString() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareEmptyString", Description: "Change condition to check for empty string (`value !== \"\"`)"}
}
func sugCompareFalse() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareFalse", Description: "Change condition to check if false (`value === false`)"}
}
func sugCompareNaN() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareNaN", Description: "Change condition to check for NaN (`!Number.isNaN(value)`)"}
}
func sugCompareNullish() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareNullish", Description: "Change condition to check for null/undefined (`value != null`)"}
}
func sugCompareStringLength() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareStringLength", Description: "Change condition to check string's length (`value.length !== 0`)"}
}
func sugCompareTrue() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareTrue", Description: "Change condition to check if true (`value === true`)"}
}
func sugCompareZero() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixCompareZero", Description: "Change condition to check for 0 (`value !== 0`)"}
}
func sugDefaultEmptyString() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixDefaultEmptyString", Description: "Explicitly treat nullish value the same as an empty string (`value ?? \"\")`"}
}
func sugDefaultFalse() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixDefaultFalse", Description: "Explicitly treat nullish value the same as false (`value ?? false`)"}
}
func sugDefaultZero() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditionFixDefaultZero", Description: "Explicitly treat nullish value the same as 0 (`value ?? 0`)"}
}

// ----- Rule definition ---------------------------------------------------

var StrictBooleanExpressionsRule = rule.CreateRule(rule.Rule{
	Name:             "strict-boolean-expressions",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		tc := ctx.TypeChecker
		sf := ctx.SourceFile

		// strictNullChecks gate. Matches upstream: when strictNullChecks is
		// off and the user has not opted in via the long-named "I know what
		// I am doing" flag, the rule reports a single noStrictNullCheck
		// diagnostic anchored at the start of the file and still walks the
		// rest of the file.
		compilerOptions := program.FromContext(&ctx).Options()
		isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.StrictNullChecks,
		)
		if !isStrictNullChecks && !opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing {
			ctx.ReportRange(core.NewTextRange(0, 0), msgNoStrictNullCheck())
		}

		// traversed dedupes logical (`&&`/`||`) expressions so the
		// BinaryExpression listener doesn't re-traverse chains already walked
		// top-down from an enclosing condition, negation, or assertion.
		// Non-logical nodes are only ever reached through their single
		// enclosing listener and do not need map tracking.
		var traversed map[*ast.Node]struct{}

		var traverseNode func(node *ast.Node, isCondition bool)
		var traverseLogical func(node *ast.Node, isCondition bool)
		var checkNode func(node *ast.Node)

		traverseLogical = func(node *ast.Node, isCondition bool) {
			bin := node.AsBinaryExpression()
			if bin == nil {
				return
			}
			// Left operand is always a condition.
			traverseNode(bin.Left, true)
			// Right operand is a condition only when the logical expression
			// itself sits in a condition; otherwise it is used for its side
			// effects and may legally be any value.
			traverseNode(bin.Right, isCondition)
		}

		traverseNode = func(node *ast.Node, isCondition bool) {
			if node == nil {
				return
			}

			// tsgo models parens as explicit ParenthesizedExpression nodes
			// that ESTree drops at parse time. Unwrap here so downstream code
			// — listener dispatch AND text-based suggestion fixes — observes
			// the same shape upstream sees.
			inner := ast.SkipParentheses(node)

			if ast.IsBinaryExpression(inner) {
				op := inner.AsBinaryExpression().OperatorToken.Kind
				if op == ast.KindAmpersandAmpersandToken || op == ast.KindBarBarToken {
					if _, seen := traversed[inner]; seen {
						return
					}
					if traversed == nil {
						traversed = make(map[*ast.Node]struct{}, 8)
					}
					traversed[inner] = struct{}{}
					traverseLogical(inner, isCondition)
					return
				}
			}

			if !isCondition {
				return
			}
			checkNode(inner)
		}

		checkNode = func(node *ast.Node) {
			// Pure primitive boolean expressions always evaluate to `boolean`,
			// `true`, `false`, or `never` in TypeScript and are unconditionally
			// accepted under every option combination.
			if isAlwaysPrimitiveBoolean(node) {
				return
			}
			nodeType := utils.GetConstrainedTypeAtLocation(tc, node)
			parts := utils.UnionTypeParts(nodeType)
			variants := inspectVariantTypes(parts)
			reportID := determineReportType(variants, opts)
			if reportID == "" {
				return
			}
			reportConditional(ctx, sf, tc, node, reportID, opts)
		}

		traverseTest := func(test *ast.Node) {
			if test == nil {
				return
			}
			traverseNode(test, true)
		}

		return rule.RuleListeners{
			ast.KindIfStatement: func(node *ast.Node) {
				traverseTest(node.AsIfStatement().Expression)
			},
			ast.KindWhileStatement: func(node *ast.Node) {
				traverseTest(node.AsWhileStatement().Expression)
			},
			ast.KindDoStatement: func(node *ast.Node) {
				traverseTest(node.AsDoStatement().Expression)
			},
			ast.KindForStatement: func(node *ast.Node) {
				traverseTest(node.AsForStatement().Condition)
			},
			ast.KindConditionalExpression: func(node *ast.Node) {
				traverseTest(node.AsConditionalExpression().Condition)
			},
			ast.KindPrefixUnaryExpression: func(node *ast.Node) {
				u := node.AsPrefixUnaryExpression()
				if u == nil || u.Operator != ast.KindExclamationToken {
					return
				}
				traverseNode(u.Operand, true)
			},
			ast.KindBinaryExpression: func(node *ast.Node) {
				bin := node.AsBinaryExpression()
				op := bin.OperatorToken.Kind
				if op != ast.KindAmpersandAmpersandToken && op != ast.KindBarBarToken {
					return
				}
				// Top-level entry into the logical chain: by default the
				// expression is NOT a condition itself. Inner LogicalExpression
				// listeners will be deduped by traversed map.
				if _, seen := traversed[node]; seen {
					return
				}
				if traversed == nil {
					traversed = make(map[*ast.Node]struct{}, 8)
				}
				traversed[node] = struct{}{}
				traverseLogical(node, false)
			},
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				if callExpr == nil || callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) == 0 {
					return
				}
				// (1) truthiness assertion: traverse the asserted argument
				// as if it were a condition.
				if assertedArg := typescriptutil.FindTruthinessAssertedArgument(tc, callExpr); assertedArg != nil {
					traverseNode(assertedArg, true)
				}
				// (2) array predicate: inspect the predicate function's return
				// type against the same VariantType matrix.
				if typescriptutil.IsArrayMethodCallWithPredicate(ctx, callExpr) {
					checkArrayMethodPredicate(ctx, sf, tc, callExpr.Arguments.Nodes[0], opts)
				}
			},
		}
	},
})

// isAlwaysPrimitiveBoolean reports whether node syntactically evaluates to a
// non-nullable primitive boolean (or `never` for `!never`) in TypeScript.
// Callers still visit operands of `!` via the PrefixUnaryExpression listener.
// Expressions inside `with` statements are excluded because TypeScript's
// checker returns `errorType` (treated as `any`) for them.
func isAlwaysPrimitiveBoolean(node *ast.Node) bool {
	if node == nil || node.Flags&ast.NodeFlagsInWithStatement != 0 {
		return false
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		return node.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken
	case ast.KindBinaryExpression:
		switch node.AsBinaryExpression().OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return true
		}
	}
	return false
}

// ----- Variant inspection -----------------------------------------------

const nonObjectVariantFlags = checker.TypeFlagsNull |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoidLike |
	checker.TypeFlagsBooleanLike |
	checker.TypeFlagsStringLike |
	checker.TypeFlagsNumberLike |
	checker.TypeFlagsBigIntLike |
	checker.TypeFlagsTypeParameter |
	checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsNever

// inspectVariantTypes partitions the union constituents of a type into the
// VariantType bitmask determineReportType cares about in a single allocation-
// free pass. Mirrors upstream's `inspectVariantTypes`.
func inspectVariantTypes(types []*checker.Type) variantSet {
	var out variantSet
	var (
		boolCount          int
		firstBool          *checker.Type
		hasString          bool
		hasNonTruthyString bool
		hasNumber          bool
		hasNonTruthyNumber bool
		hasObjectCandidate bool
		hasBrandedBoolean  bool
	)

	for _, t := range types {
		flags := checker.Type_flags(t)

		if flags&(checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsVoidLike) != 0 {
			out |= vtNullish
		}

		if flags&checker.TypeFlagsBooleanLike != 0 {
			if boolCount == 0 {
				firstBool = t
			}
			boolCount++
		}

		if flags&checker.TypeFlagsStringLike != 0 {
			hasString = true
			if !hasNonTruthyString {
				if flags&checker.TypeFlagsStringLiteral == 0 {
					hasNonTruthyString = true
				} else if s, ok := t.AsLiteralType().Value().(string); !ok || s == "" {
					hasNonTruthyString = true
				}
			}
		}

		if flags&(checker.TypeFlagsNumberLike|checker.TypeFlagsBigIntLike) != 0 {
			hasNumber = true
			if !hasNonTruthyNumber {
				if flags&checker.TypeFlagsNumberLiteral == 0 || utils.IsNumberLiteralZeroOrNaN(t.AsLiteralType().Value()) {
					hasNonTruthyNumber = true
				}
			}
		}

		if flags&checker.TypeFlagsEnumLike != 0 {
			out |= vtEnum
		}

		if flags&nonObjectVariantFlags == 0 {
			hasObjectCandidate = true
		}
		if !hasBrandedBoolean && flags&checker.TypeFlagsIntersection != 0 && isBrandedBoolean(t) {
			hasBrandedBoolean = true
		}

		if flags&(checker.TypeFlagsTypeParameter|checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
			out |= vtAny
		}

		if flags&checker.TypeFlagsNever != 0 {
			out |= vtNever
		}
	}

	// "boolean" decomposes into `true | false` in tsgo's union constituents
	// (same as ts-api-utils `unionConstituents`). One literal → narrow it;
	// two literals → original was the full `boolean` type.
	if boolCount == 1 {
		if utils.IsTrueLiteralType(firstBool) {
			out |= vtTruthyBoolean
		} else {
			out |= vtBoolean
		}
	} else if boolCount >= 2 {
		out |= vtBoolean
	}

	if hasString {
		if !hasNonTruthyString {
			out |= vtTruthyString
		} else {
			out |= vtString
		}
	}

	if hasNumber {
		if !hasNonTruthyNumber {
			out |= vtTruthyNumber
		} else {
			out |= vtNumber
		}
	}

	// "object" bucket: anything that is none of the primitive/nullish/never/
	// type-parameter/any/unknown buckets. A branded boolean (e.g.
	// `boolean & { __brand: 'X' }`) is conventionally treated as `boolean`,
	// not `object`.
	if hasObjectCandidate {
		if hasBrandedBoolean {
			out |= vtBoolean
		} else {
			out |= vtObject
		}
	}

	return out
}

// determineReportType maps a VariantType bitmask to the messageId we should
// report, honoring the user's `allow*` options. Returns "" when acceptable.
func determineReportType(types variantSet, opts resolvedOptions) string {
	switch types {
	case vtBoolean, vtTruthyBoolean, vtNever, vtNullish | vtTruthyBoolean:
		return ""
	case vtNullish:
		return "conditionErrorNullish"
	case vtNullish | vtBoolean:
		if !opts.allowNullableBoolean {
			return "conditionErrorNullableBoolean"
		}
		return ""
	case vtNullish | vtTruthyNumber:
		// Truthy-primitive + nullish: only valid when the corresponding `allow*`
		// option is on (the nullish branch is always false, so the expression
		// reduces to a truthy value).
		if opts.allowNumber {
			return ""
		}
		return "conditionErrorOther"
	case vtNullish | vtTruthyString:
		if opts.allowString {
			return ""
		}
		return "conditionErrorOther"
	case vtString, vtTruthyString:
		if !opts.allowString {
			return "conditionErrorString"
		}
		return ""
	case vtNullish | vtString:
		if !opts.allowNullableString {
			return "conditionErrorNullableString"
		}
		return ""
	case vtNumber, vtTruthyNumber:
		if !opts.allowNumber {
			return "conditionErrorNumber"
		}
		return ""
	case vtNullish | vtNumber:
		if !opts.allowNullableNumber {
			return "conditionErrorNullableNumber"
		}
		return ""
	case vtObject:
		return "conditionErrorObject"
	case vtNullish | vtObject:
		if !opts.allowNullableObject {
			return "conditionErrorNullableObject"
		}
		return ""
	// Nullable enum variants — including the mixed-enum shapes where the enum
	// members straddle string/number literal types.
	case vtNullish | vtNumber | vtEnum,
		vtNullish | vtString | vtEnum,
		vtNullish | vtTruthyNumber | vtEnum,
		vtNullish | vtTruthyString | vtEnum,
		vtNullish | vtTruthyNumber | vtTruthyString | vtEnum,
		vtNullish | vtTruthyNumber | vtString | vtEnum,
		vtNullish | vtTruthyString | vtNumber | vtEnum,
		vtNullish | vtNumber | vtString | vtEnum:
		if !opts.allowNullableEnum {
			return "conditionErrorNullableEnum"
		}
		return ""
	case vtAny:
		if !opts.allowAny {
			return "conditionErrorAny"
		}
		return ""
	default:
		return "conditionErrorOther"
	}
}

// ----- Reporting --------------------------------------------------------

// reportConditional reports a `messageId` against `node` together with the
// appropriate suggestion fixes. `node` is the inner (paren-stripped) operand,
// not the surrounding `!` or test context.
func reportConditional(
	ctx rule.RuleContext,
	sf *ast.SourceFile,
	tc *checker.Checker,
	node *ast.Node,
	messageID string,
	opts resolvedOptions,
) {
	context := "conditional"
	var msg rule.RuleMessage
	switch messageID {
	case "conditionErrorAny":
		msg = msgConditionErrorAny(context)
	case "conditionErrorNullableBoolean":
		msg = msgConditionErrorNullableBoolean(context)
	case "conditionErrorNullableEnum":
		msg = msgConditionErrorNullableEnum(context)
	case "conditionErrorNullableNumber":
		msg = msgConditionErrorNullableNumber(context)
	case "conditionErrorNullableObject":
		msg = msgConditionErrorNullableObject(context)
	case "conditionErrorNullableString":
		msg = msgConditionErrorNullableString(context)
	case "conditionErrorNullish":
		msg = msgConditionErrorNullish()
	case "conditionErrorNumber":
		msg = msgConditionErrorNumber(context)
	case "conditionErrorObject":
		msg = msgConditionErrorObject(context)
	case "conditionErrorOther":
		msg = msgConditionErrorOther()
	case "conditionErrorString":
		msg = msgConditionErrorString(context)
	default:
		return
	}

	switch messageID {
	case "conditionErrorObject", "conditionErrorNullish", "conditionErrorOther":
		ctx.ReportNode(node, msg)
		return
	}
	ctx.ReportNodeWithDeferredSuggestions(node, msg, func() []rule.RuleSuggestion {
		return getSuggestionsForConditionError(sf, tc, node, messageID, opts)
	})
}

// enclosingNegation returns the outermost `!` UnaryExpression that wraps
// `node`, transparently walking past any ParenthesizedExpression layers.
// Returns nil when `node` is not the operand of a logical negation.
//
// tsgo preserves ParenthesizedExpression as an explicit AST node whereas
// ESTree drops it at parse time. Upstream's `isLogicalNegationExpression`
// runs on ESTree, where `!(x)` has `x.parent === UnaryExpression` directly.
// To match that semantics we walk through paren wrappers before deciding.
//
// This also returns the actual `!` node that the wrapping fixer should
// target for replacement — for `!(x)` the negation fix should replace
// the whole `!(x)`, not just the inner `(x)`.
func enclosingNegation(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	parent := node.Parent
	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}
	if parent == nil {
		return nil
	}
	if !ast.IsPrefixUnaryExpression(parent) {
		return nil
	}
	if parent.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken {
		return nil
	}
	return parent
}

func getSuggestionsForConditionError(
	sf *ast.SourceFile,
	tc *checker.Checker,
	node *ast.Node,
	messageID string,
	opts resolvedOptions,
) []rule.RuleSuggestion {
	// Resolve the enclosing `!` once, walking through paren wrappers tsgo
	// preserves but ESTree drops. `neg != nil` mirrors upstream's
	// `isLogicalNegationExpression(node.parent)`; when non-nil we target the
	// outermost `!` for replacement, not the immediate paren-wrapper.
	neg := enclosingNegation(node)

	switch messageID {
	case "conditionErrorAny":
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCastBoolean(), node, node, func(code string) string {
				return "Boolean(" + code + ")"
			}),
		}

	case "conditionErrorNullableBoolean":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugDefaultFalse(), node, node, func(code string) string {
					return code + " ?? false"
				}),
				wrappingFix(sf, sugCompareFalse(), neg, node, func(code string) string {
					return code + " === false"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugDefaultFalse(), node, node, func(code string) string {
				return code + " ?? false"
			}),
			wrappingFix(sf, sugCompareTrue(), node, node, func(code string) string {
				return code + " === true"
			}),
		}

	case "conditionErrorNullableEnum":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareNullish(), neg, node, func(code string) string {
					return code + " == null"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareNullish(), node, node, func(code string) string {
				return code + " != null"
			}),
		}

	case "conditionErrorNullableNumber":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareNullish(), neg, node, func(code string) string {
					return code + " == null"
				}),
				wrappingFix(sf, sugDefaultZero(), node, node, func(code string) string {
					return code + " ?? 0"
				}),
				wrappingFix(sf, sugCastBoolean(), neg, node, func(code string) string {
					return "!Boolean(" + code + ")"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareNullish(), node, node, func(code string) string {
				return code + " != null"
			}),
			wrappingFix(sf, sugDefaultZero(), node, node, func(code string) string {
				return code + " ?? 0"
			}),
			wrappingFix(sf, sugCastBoolean(), node, node, func(code string) string {
				return "Boolean(" + code + ")"
			}),
		}

	case "conditionErrorNullableObject":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareNullish(), neg, node, func(code string) string {
					return code + " == null"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareNullish(), node, node, func(code string) string {
				return code + " != null"
			}),
		}

	case "conditionErrorNullableString":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareNullish(), neg, node, func(code string) string {
					return code + " == null"
				}),
				wrappingFix(sf, sugDefaultEmptyString(), node, node, func(code string) string {
					return code + ` ?? ""`
				}),
				wrappingFix(sf, sugCastBoolean(), neg, node, func(code string) string {
					return "!Boolean(" + code + ")"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareNullish(), node, node, func(code string) string {
				return code + " != null"
			}),
			wrappingFix(sf, sugDefaultEmptyString(), node, node, func(code string) string {
				return code + ` ?? ""`
			}),
			wrappingFix(sf, sugCastBoolean(), node, node, func(code string) string {
				return "Boolean(" + code + ")"
			}),
		}

	case "conditionErrorNumber":
		if isArrayLengthExpression(tc, node) {
			if neg != nil {
				return []rule.RuleSuggestion{
					wrappingFix(sf, sugCompareArrayLengthZero(), neg, node, func(code string) string {
						return code + " === 0"
					}),
				}
			}
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareArrayLengthNonzero(), node, node, func(code string) string {
					return code + " > 0"
				}),
			}
		}
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareZero(), neg, node, func(code string) string {
					return code + " === 0"
				}),
				wrappingFix(sf, sugCompareNaN(), neg, node, func(code string) string {
					return "Number.isNaN(" + code + ")"
				}),
				wrappingFix(sf, sugCastBoolean(), neg, node, func(code string) string {
					return "!Boolean(" + code + ")"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareZero(), node, node, func(code string) string {
				return code + " !== 0"
			}),
			wrappingFix(sf, sugCompareNaN(), node, node, func(code string) string {
				return "!Number.isNaN(" + code + ")"
			}),
			wrappingFix(sf, sugCastBoolean(), node, node, func(code string) string {
				return "Boolean(" + code + ")"
			}),
		}

	case "conditionErrorString":
		if neg != nil {
			return []rule.RuleSuggestion{
				wrappingFix(sf, sugCompareStringLength(), neg, node, func(code string) string {
					return code + ".length === 0"
				}),
				wrappingFix(sf, sugCompareEmptyString(), neg, node, func(code string) string {
					return code + ` === ""`
				}),
				wrappingFix(sf, sugCastBoolean(), neg, node, func(code string) string {
					return "!Boolean(" + code + ")"
				}),
			}
		}
		return []rule.RuleSuggestion{
			wrappingFix(sf, sugCompareStringLength(), node, node, func(code string) string {
				return code + ".length > 0"
			}),
			wrappingFix(sf, sugCompareEmptyString(), node, node, func(code string) string {
				return code + ` !== ""`
			}),
			wrappingFix(sf, sugCastBoolean(), node, node, func(code string) string {
				return "Boolean(" + code + ")"
			}),
		}
	}

	// conditionErrorObject / conditionErrorNullish / conditionErrorOther are
	// reported without suggestions — upstream returns [].
	_ = opts
	return nil
}

// ----- Array predicate checking ----------------------------------------

func checkArrayMethodPredicate(
	ctx rule.RuleContext,
	sf *ast.SourceFile,
	tc *checker.Checker,
	predicateNode *ast.Node,
	opts resolvedOptions,
) {
	isFunctionExpression := ast.IsArrowFunction(predicateNode) || ast.IsFunctionExpression(predicateNode)

	// Async arrow / function expression → Promise<…>, never a boolean.
	if isFunctionExpression && (ast.GetFunctionFlags(predicateNode)&ast.FunctionFlagsAsync) != 0 {
		ctx.ReportNode(predicateNode, msgPredicateCannotBeAsync())
		return
	}

	// Non-async concise arrow in TypeScript with no explicit return type
	// annotation returning a syntactic primitive boolean always infers a
	// boolean return type.
	if ast.IsArrowFunction(predicateNode) && !ast.IsInJSFile(predicateNode) {
		af := predicateNode.AsArrowFunction()
		if af.Type == nil && af.Body != nil && !ast.IsBlock(af.Body) && isAlwaysPrimitiveBoolean(af.Body) {
			return
		}
	}

	predicateType := utils.GetConstrainedTypeAtLocation(tc, predicateNode)
	sigs := utils.GetCallSignatures(tc, predicateType)
	if len(sigs) == 0 {
		return
	}

	var flat []*checker.Type
	if len(sigs) == 1 {
		rt := checker.Checker_getReturnTypeOfSignature(tc, sigs[0])
		if utils.IsTypeParameter(rt) {
			if constraint := checker.Checker_getBaseConstraintOfType(tc, rt); constraint != nil {
				rt = constraint
			}
		}
		flat = utils.UnionTypeParts(rt)
	} else {
		collected := make([]*checker.Type, 0, len(sigs))
		for _, sig := range sigs {
			rt := checker.Checker_getReturnTypeOfSignature(tc, sig)
			if utils.IsTypeParameter(rt) {
				if constraint := checker.Checker_getBaseConstraintOfType(tc, rt); constraint != nil {
					rt = constraint
				}
			}
			collected = append(collected, rt)
		}
		// Flatten through union constituents and dedupe.
		flat = dedupeTypes(flatMapTypes(collected, utils.UnionTypeParts))
	}
	variants := inspectVariantTypes(flat)
	reportID := determineReportType(variants, opts)
	if reportID == "" {
		return
	}

	contextLabel := "array predicate return type"
	var msg rule.RuleMessage
	switch reportID {
	case "conditionErrorAny":
		msg = msgConditionErrorAny(contextLabel)
	case "conditionErrorNullableBoolean":
		msg = msgConditionErrorNullableBoolean(contextLabel)
	case "conditionErrorNullableEnum":
		msg = msgConditionErrorNullableEnum(contextLabel)
	case "conditionErrorNullableNumber":
		msg = msgConditionErrorNullableNumber(contextLabel)
	case "conditionErrorNullableObject":
		msg = msgConditionErrorNullableObject(contextLabel)
	case "conditionErrorNullableString":
		msg = msgConditionErrorNullableString(contextLabel)
	case "conditionErrorNullish":
		msg = msgConditionErrorNullish()
	case "conditionErrorNumber":
		msg = msgConditionErrorNumber(contextLabel)
	case "conditionErrorObject":
		msg = msgConditionErrorObject(contextLabel)
	case "conditionErrorOther":
		msg = msgConditionErrorOther()
	case "conditionErrorString":
		msg = msgConditionErrorString(contextLabel)
	}

	if !isFunctionExpression {
		ctx.ReportNode(predicateNode, msg)
		return
	}
	body := predicateNode.Body()
	hasExprBody := body != nil && !ast.IsBlock(body)
	needsReturnType := !hasReturnTypeAnnotation(predicateNode)
	if !hasExprBody && !needsReturnType {
		ctx.ReportNode(predicateNode, msg)
		return
	}
	ctx.ReportNodeWithDeferredSuggestions(predicateNode, msg, func() []rule.RuleSuggestion {
		var suggestions []rule.RuleSuggestion
		if hasExprBody {
			// Expression-bodied function: emit the same suggestion fixes as a
			// conditional, anchored at the body expression.
			suggestions = append(suggestions, getSuggestionsForConditionError(sf, tc, body, reportID, opts)...)
		}
		if needsReturnType {
			// Add explicit boolean return-type annotation suggestion when the
			// function does not already have one.
			suggestions = append(suggestions, explicitBooleanReturnTypeSuggestion(sf, predicateNode))
		}
		return suggestions
	})
}

func hasReturnTypeAnnotation(fn *ast.Node) bool {
	switch fn.Kind {
	case ast.KindArrowFunction:
		return fn.AsArrowFunction().Type != nil
	case ast.KindFunctionExpression:
		return fn.AsFunctionExpression().Type != nil
	}
	return false
}

// explicitBooleanReturnTypeSuggestion produces a textual fix that inserts a
// `: boolean` return-type annotation on the predicate function. The exact
// insertion point depends on whether the predicate is a parenless arrow, a
// no-arg arrow / function expression, or a normal parameter-listed function.
func explicitBooleanReturnTypeSuggestion(sf *ast.SourceFile, fn *ast.Node) rule.RuleSuggestion {
	src := sf.Text()
	var fixes []rule.RuleFix

	if ast.IsArrowFunction(fn) && utils.IsParenlessArrowFunction(fn) {
		af := fn.AsArrowFunction()
		params := af.Parameters
		if params != nil && len(params.Nodes) > 0 {
			p := params.Nodes[0]
			fixes = append(fixes,
				rule.RuleFixInsertBefore(sf, p, "("),
				rule.RuleFixInsertAfter(p, "): boolean"),
			)
			return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType(), FixesArr: fixes}
		}
	}

	params := getFunctionParameters(fn)
	if params == nil {
		return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType()}
	}

	if len(params.Nodes) == 0 {
		// `() => …` / `function () {}` — scan from the function start for the
		// first `)` and insert `: boolean` after it.
		closeParen := findFirstCharAt(src, fn.Pos(), ')')
		if closeParen < 0 {
			return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType()}
		}
		fixes = append(fixes, rule.RuleFix{
			Text:  ": boolean",
			Range: core.NewTextRange(closeParen+1, closeParen+1),
		})
		return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType(), FixesArr: fixes}
	}

	lastParam := params.Nodes[len(params.Nodes)-1]
	closeParen := findFirstCharAt(src, lastParam.End(), ')')
	if closeParen < 0 {
		return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType()}
	}
	fixes = append(fixes, rule.RuleFix{
		Text:  ": boolean",
		Range: core.NewTextRange(closeParen+1, closeParen+1),
	})
	return rule.RuleSuggestion{Message: msgExplicitBooleanReturnType(), FixesArr: fixes}
}

func getFunctionParameters(fn *ast.Node) *ast.NodeList {
	switch fn.Kind {
	case ast.KindArrowFunction:
		return fn.AsArrowFunction().Parameters
	case ast.KindFunctionExpression:
		return fn.AsFunctionExpression().Parameters
	}
	return nil
}

// findFirstCharAt scans `src` forward from `from`, returning the index of the
// first occurrence of `ch`. Returns -1 when not found. Sufficient for the
// narrow `(`/`)` scans the predicate-return-type fixer performs because
// neither character can appear inside a parameter name or default value
// without an enclosing paren the AST already tracks.
func findFirstCharAt(src string, from int, ch byte) int {
	for i := from; i < len(src); i++ {
		if src[i] == ch {
			return i
		}
	}
	return -1
}

// ----- Wrapping fixer ---------------------------------------------------

// wrappingFix is a port of upstream's `getWrappingFixer`. It replaces `node`
// with `wrap(text-of-innerNode)`, adding parens around the inner code when the
// inner node is not strong-precedence, and around the outer result when the
// surrounding parent is weak-precedence.
//
// The semicolon-prefix hazard (`;(expr)` to keep ASI honest when the previous
// line had no trailing `;`) is replicated for the cases where the resulting
// code starts with `(`, `[`, or a backtick.
func wrappingFix(
	sf *ast.SourceFile,
	msg rule.RuleMessage,
	node *ast.Node,
	innerNode *ast.Node,
	wrap func(code string) string,
) rule.RuleSuggestion {
	innerText := utils.TrimmedNodeText(sf, innerNode)
	if !isStrongInnerNode(innerNode) || isObjectExpressionInOneLineReturn(node, innerNode) {
		innerText = "(" + innerText + ")"
	}

	code := wrap(innerText)

	if typescriptutil.IsWeakPrecedenceParent(node) && !isAlreadyParenthesized(node) {
		code = "(" + code + ")"
	}

	if needsLeadingSemicolon(sf, node, code) {
		code = ";" + code
	}

	return rule.RuleSuggestion{
		Message:  msg,
		FixesArr: []rule.RuleFix{rule.RuleFixReplace(sf, node, code)},
	}
}

// isStrongInnerNode extends utils.IsStrongPrecedenceNode with kinds the
// shared helper does not cover but matter for this rule's wrapping fixer.
//
// Intentional divergence from upstream's `isStrongPrecedenceNode`
// (Phase 1 Step 6.A): upstream's list omits these because ESTree doesn't
// distinguish them or they don't apply to ESTree. tsgo has them as first-class
// AST kinds and they ARE strong-precedence in JS grammar, so wrapping them in
// extra parens would produce noisier (less idiomatic) fix output without
// changing semantics:
//   - `this` / `super` — bind exactly as tightly as Identifier; ESTree models
//     them as `ThisExpression` / `Super` and upstream just doesn't enumerate
//     them, but the rule wouldn't actually hit them through a fix path on
//     ESTree either.
//   - `x!` non-null assertion (TSNonNullExpression) — single-token postfix
//     that binds tighter than any binary operator, so the outer wrap-or-not
//     decision is identical to `x` alone. Locked in by the Dimension-4
//     extras test for `x!` operand of `!` and `if (x!)` outputs.
func isStrongInnerNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if utils.IsStrongPrecedenceNode(node) {
		return true
	}
	switch node.Kind {
	case ast.KindThisKeyword, ast.KindSuperKeyword, ast.KindNonNullExpression:
		return true
	}
	return false
}

func isAlreadyParenthesized(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	return parent.Kind == ast.KindParenthesizedExpression
}

// isObjectExpressionInOneLineReturn matches upstream's same-named helper: an
// arrow function whose body IS the candidate inner node, where the inner node
// is an object literal — needed to avoid `() => { … }` being mistaken for a
// block when emitting `() => ({ … })` style replacements.
func isObjectExpressionInOneLineReturn(node, innerNode *ast.Node) bool {
	if node == nil || innerNode == nil {
		return false
	}
	parent := node.Parent
	if parent == nil || !ast.IsArrowFunction(parent) {
		return false
	}
	if parent.AsArrowFunction().Body != node {
		return false
	}
	return ast.IsObjectLiteralExpression(innerNode)
}

var leadingSemiTrigger = regexp.MustCompile("^[`(\\[]")

func needsLeadingSemicolon(sf *ast.SourceFile, node *ast.Node, code string) bool {
	if !leadingSemiTrigger.MatchString(code) {
		return false
	}
	src := sf.Text()
	// Walk up: while the node is in a left-hand position relative to its
	// parent, keep going. Then check whether the previous statement (if any)
	// in the surrounding block / program terminated with `;`.
	current := node
	for {
		parent := current.Parent
		if parent == nil {
			return false
		}
		if ast.IsExpressionStatement(parent) {
			block := parent.Parent
			if block != nil && (block.Kind == ast.KindSourceFile || block.Kind == ast.KindBlock) {
				statements := getBlockStatements(block)
				idx := indexOfNode(statements, parent)
				if idx > 0 {
					prev := statements[idx-1]
					last := lastSignificantChar(src, prev.End())
					if last != ';' {
						return true
					}
				}
			}
			return false
		}
		if !isLeftHandSide(current) {
			return false
		}
		current = parent
	}
}

func getBlockStatements(block *ast.Node) []*ast.Node {
	switch block.Kind {
	case ast.KindSourceFile:
		return block.AsSourceFile().Statements.Nodes
	case ast.KindBlock:
		return block.AsBlock().Statements.Nodes
	}
	return nil
}

func indexOfNode(nodes []*ast.Node, target *ast.Node) int {
	for i, n := range nodes {
		if n == target {
			return i
		}
	}
	return -1
}

// lastSignificantChar returns the last non-whitespace character at or before
// `endExclusive`, skipping common trivia. Used by the ASI hazard check.
func lastSignificantChar(src string, endExclusive int) byte {
	for i := endExclusive - 1; i >= 0; i-- {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			continue
		}
		return ch
	}
	return 0
}

// isLeftHandSide mirrors upstream's `isLeftHandSide` (the private helper used
// by the wrapping fixer's ASI check). Upstream only treats `UpdateExpression`
// (`a++` / `++a`) as a left-hand parent on the unary side, not the broader
// `UnaryExpression` (`!a`, `~a`, `typeof a`, ...). tsgo collapses both shapes
// into PrefixUnary / PostfixUnary, so we differentiate by operator: only the
// update operators `++` and `--` should return true.
func isLeftHandSide(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	if parent.Kind == ast.KindPostfixUnaryExpression {
		// `a++` / `a--` — operand is the leftmost token. Upstream UpdateExpression.
		return true
	}
	if parent.Kind == ast.KindPrefixUnaryExpression {
		op := parent.AsPrefixUnaryExpression().Operator
		// Only `++a` / `--a` count as UpdateExpression upstream-side; `!a`,
		// `~a`, `+a`, `-a` are UnaryExpression and upstream returns false.
		return op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken
	}
	if ast.IsBinaryExpression(parent) {
		return parent.AsBinaryExpression().Left == node
	}
	if ast.IsConditionalExpression(parent) {
		return parent.AsConditionalExpression().Condition == node
	}
	if ast.IsCallExpression(parent) {
		return parent.AsCallExpression().Expression == node
	}
	if ast.IsTaggedTemplateExpression(parent) {
		return parent.AsTaggedTemplateExpression().Tag == node
	}
	return false
}

// ----- Array length detection -------------------------------------------

// isArrayLengthExpression mirrors upstream's `isArrayLengthExpression`: a
// non-computed `.length` access on a value whose constrained type is an array
// or a union of arrays.
func isArrayLengthExpression(tc *checker.Checker, node *ast.Node) bool {
	if node == nil || !ast.IsPropertyAccessExpression(node) {
		return false
	}
	access := node.AsPropertyAccessExpression()
	if access.Name() == nil || access.Name().Text() != "length" {
		return false
	}
	objType := utils.GetConstrainedTypeAtLocation(tc, access.Expression)
	return isArrayTypeOrUnionOfArrayTypes(tc, objType)
}

func isArrayTypeOrUnionOfArrayTypes(tc *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	for _, part := range utils.UnionTypeParts(t) {
		if !checker.Checker_isArrayType(tc, part) {
			return false
		}
	}
	return len(utils.UnionTypeParts(t)) > 0
}

// ----- Branded boolean detection ----------------------------------------

func isBooleanType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsBoolean|checker.TypeFlagsBooleanLiteral)
}

// isBrandedBoolean returns true for `boolean & { __brand: 'X' }` style
// intersections, which upstream classifies as "boolean" rather than "object".
func isBrandedBoolean(t *checker.Type) bool {
	if !utils.IsTypeFlagSet(t, checker.TypeFlagsIntersection) {
		return false
	}
	for _, part := range t.Types() {
		if isBooleanType(part) {
			return true
		}
	}
	return false
}

// ----- Type helpers (small slice utilities, kept local so they read on the
// page next to the variant-inspection code).

func flatMapTypes(types []*checker.Type, mapper func(*checker.Type) []*checker.Type) []*checker.Type {
	var out []*checker.Type
	for _, t := range types {
		out = append(out, mapper(t)...)
	}
	return out
}

func dedupeTypes(types []*checker.Type) []*checker.Type {
	seen := map[*checker.Type]struct{}{}
	out := types[:0:0]
	for _, t := range types {
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}
