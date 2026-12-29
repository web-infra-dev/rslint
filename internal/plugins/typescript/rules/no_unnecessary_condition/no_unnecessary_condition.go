package no_unnecessary_condition

import (
	_ "embed"
	"fmt"
	"math"
	"strconv"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_unnecessary_condition.schema.json
var schemaJSON []byte

// Only null and undefined are always nullish. Void is intentionally excluded:
// it participates in possibly-nullish checks, but TypeScript permits functions
// returning other values to satisfy a void return type.
const alwaysNullishFlag = checker.TypeFlagsUndefined | checker.TypeFlagsNull

// Upstream treats void as possibly nullish because a void-returning expression
// can evaluate to undefined at runtime.
const possiblyNullishFlag = alwaysNullishFlag | checker.TypeFlagsVoid

// isNullishType checks if a type is strictly null or undefined.
func isNullishType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, alwaysNullishFlag)
}

// isAlwaysNullish checks if ALL union constituents are null or undefined.
func isAlwaysNullish(t *checker.Type) bool {
	return utils.Every(utils.UnionTypeParts(t), func(part *checker.Type) bool {
		return isNullishType(part)
	})
}

// isPossiblyNullish checks if any union constituent is null, undefined, or void.
func isPossiblyNullish(t *checker.Type) bool {
	return utils.IsTypeFlagSetWithUnion(t, possiblyNullishFlag)
}

// Sentinel types for distinguishing null and undefined in comparisons.
type jsNullType struct{}
type jsUndefinedType struct{}

var jsNull = jsNullType{}
var jsUndefined = jsUndefinedType{}

type staticValue struct {
	value interface{}
	ok    bool
}

func toStaticValue(t *checker.Type) staticValue {
	if utils.IsTrueLiteralType(t) {
		return staticValue{value: true, ok: true}
	}
	if utils.IsFalseLiteralType(t) {
		return staticValue{value: false, ok: true}
	}
	flags := checker.Type_flags(t)
	if flags == checker.TypeFlagsUndefined {
		return staticValue{value: jsUndefined, ok: true}
	}
	if flags == checker.TypeFlagsNull {
		return staticValue{value: jsNull, ok: true}
	}
	if t.IsStringLiteral() || t.IsNumberLiteral() || t.IsBigIntLiteral() {
		return staticValue{value: t.AsLiteralType().Value(), ok: true}
	}
	return staticValue{ok: false}
}

func boolOperatorText(kind ast.Kind) (string, bool) {
	switch kind {
	case ast.KindLessThanToken,
		ast.KindGreaterThanToken,
		ast.KindLessThanEqualsToken,
		ast.KindGreaterThanEqualsToken,
		ast.KindEqualsEqualsToken,
		ast.KindEqualsEqualsEqualsToken,
		ast.KindExclamationEqualsToken,
		ast.KindExclamationEqualsEqualsToken:
		return scanner.TokenToString(kind), true
	default:
		return "", false
	}
}

// booleanComparison mimics JavaScript comparison semantics for literal types.
func booleanComparison(left interface{}, operator string, right interface{}) bool {
	switch operator {
	case "===":
		return strictEqual(left, right)
	case "!==":
		return !strictEqual(left, right)
	case "==":
		return looseEqual(left, right)
	case "!=":
		return !looseEqual(left, right)
	case "<", "<=", ">", ">=":
		cmp, ok := relationalCompare(left, right)
		if !ok {
			return false
		}
		switch operator {
		case "<":
			return cmp < 0
		case "<=":
			return cmp <= 0
		case ">":
			return cmp > 0
		case ">=":
			return cmp >= 0
		}
	}
	return false
}

func isJSNullish(v interface{}) bool {
	_, isNull := v.(jsNullType)
	_, isUndef := v.(jsUndefinedType)
	return isNull || isUndef
}

// valueString returns a canonical string for comparing literal values.
// Uses fmt.Stringer for named types (Number, PseudoBigInt).
func valueString(v interface{}) string {
	if s, ok := v.(fmt.Stringer); ok {
		return s.String()
	}
	return fmt.Sprintf("%v", v)
}

func strictEqual(a, b interface{}) bool {
	// null === null, undefined === undefined, but null !== undefined
	_, aNull := a.(jsNullType)
	_, bNull := b.(jsNullType)
	_, aUndef := a.(jsUndefinedType)
	_, bUndef := b.(jsUndefinedType)
	if aNull && bNull {
		return true
	}
	if aUndef && bUndef {
		return true
	}
	if aNull || bNull || aUndef || bUndef {
		return false
	}
	// JS strict equality requires same type — different Go types means different JS types
	if fmt.Sprintf("%T", a) != fmt.Sprintf("%T", b) {
		return false
	}
	return valueString(a) == valueString(b)
}

func looseEqual(a, b interface{}) bool {
	// null == undefined is true in JS
	if isJSNullish(a) && isJSNullish(b) {
		return true
	}
	// null/undefined != anything else
	if isJSNullish(a) || isJSNullish(b) {
		return false
	}
	return valueString(a) == valueString(b)
}

// relationalCompare compares two literal values for <, <=, >, >=.
// JS uses numeric comparison for numbers/bigints/booleans, and
// lexicographic comparison when both operands are strings.
func relationalCompare(a, b interface{}) (int, bool) {
	// String vs string: lexicographic comparison
	sa, aStr := a.(string)
	sb, bStr := b.(string)
	if aStr && bStr {
		if sa < sb {
			return -1, true
		}
		if sa > sb {
			return 1, true
		}
		return 0, true
	}

	na, aOK := toNumber(a)
	nb, bOK := toNumber(b)
	if !aOK || !bOK || math.IsNaN(na) || math.IsNaN(nb) {
		return 0, false
	}
	if na < nb {
		return -1, true
	}
	if na > nb {
		return 1, true
	}
	return 0, true
}

// toNumber converts a literal type value to float64 for relational comparison.
// tsgo stores number literals as Number (a named float64 type) and bigint
// literals as PseudoBigInt — both implement fmt.Stringer.
func toNumber(v interface{}) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case bool:
		if val {
			return 1, true
		}
		return 0, true
	case string:
		// Strings can't be numerically compared — use stringCompare instead
		return 0, false
	default:
		// Handle Number and PseudoBigInt via fmt.Stringer
		if s, ok := v.(fmt.Stringer); ok {
			str := s.String()
			f, err := strconv.ParseFloat(str, 64)
			if err != nil {
				return 0, false
			}
			return f, true
		}
		return 0, false
	}
}

type allowConstantLoopConditionsOption string

const (
	loopConditionNever              allowConstantLoopConditionsOption = "never"
	loopConditionAlways             allowConstantLoopConditionsOption = "always"
	loopConditionOnlyAllowedLiteral allowConstantLoopConditionsOption = "only-allowed-literals"
)

func normalizeAllowConstantLoopConditions(v interface{}) allowConstantLoopConditionsOption {
	switch val := v.(type) {
	case bool:
		if val {
			return loopConditionAlways
		}
		return loopConditionNever
	case string:
		switch val {
		case "always":
			return loopConditionAlways
		case "only-allowed-literals":
			return loopConditionOnlyAllowedLiteral
		default:
			return loopConditionNever
		}
	default:
		return loopConditionNever
	}
}

type ruleOptions struct {
	allowConstantLoopConditions                            allowConstantLoopConditionsOption
	allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing bool
	checkTypePredicates                                    bool
}

var defaultRuleOptions = ruleOptions{
	allowConstantLoopConditions: loopConditionNever,
}

func resolveOptions(ctx rule.RuleContext, options []any) ruleOptions {
	if len(options) == 0 {
		return defaultRuleOptions
	}
	return rule.CachedByOptions(ctx, options, func() ruleOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{
		allowConstantLoopConditions: loopConditionNever,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	if v, ok := optsMap["allowConstantLoopConditions"]; ok {
		opts.allowConstantLoopConditions = normalizeAllowConstantLoopConditions(v)
	}
	if v, ok := optsMap["allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing"].(bool); ok {
		opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing = v
	}
	if v, ok := optsMap["checkTypePredicates"].(bool); ok {
		opts.checkTypePredicates = v
	}
	return opts
}

// Messages
func buildAlwaysTruthyMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "alwaysTruthy", Description: "Unnecessary conditional, value is always truthy."}
}
func buildAlwaysFalsyMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "alwaysFalsy", Description: "Unnecessary conditional, value is always falsy."}
}
func buildAlwaysTruthyFuncMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "alwaysTruthyFunc", Description: "This callback should return a conditional, but return is always truthy."}
}
func buildAlwaysFalsyFuncMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "alwaysFalsyFunc", Description: "This callback should return a conditional, but return is always falsy."}
}
func buildNeverMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "never", Description: "Unnecessary conditional, value is `never`."}
}
func buildNeverNullishMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "neverNullish", Description: "Unnecessary conditional, expected left-hand side of `??` operator to be possibly null or undefined."}
}
func buildAlwaysNullishMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "alwaysNullish", Description: "Unnecessary conditional, left-hand side of `??` operator is always `null` or `undefined`."}
}
func buildNeverOptionalChainMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "neverOptionalChain", Description: "Unnecessary optional chain on a non-nullish value."}
}
func buildSuggestRemoveOptionalChainMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "suggestRemoveOptionalChain", Description: "Remove unnecessary optional chain"}
}
func buildNoStrictNullCheckMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "noStrictNullCheck", Description: "This rule requires the `strictNullChecks` compiler option to be turned on to function correctly."}
}
func buildComparisonBetweenLiteralTypesMessage(left, operator, right, trueOrFalse string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "comparisonBetweenLiteralTypes",
		Description: fmt.Sprintf("Unnecessary conditional, comparison is always %s, since `%s %s %s` is %s.", trueOrFalse, left, operator, right, trueOrFalse),
	}
}
func buildNoOverlapBooleanExpressionMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "noOverlapBooleanExpression", Description: "Unnecessary conditional, the types have no overlap."}
}
func buildTypeGuardAlreadyIsTypeMessage(typeGuardOrAssertionFunction string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "typeGuardAlreadyIsType",
		Description: fmt.Sprintf("Unnecessary conditional, expression already has the type being checked by the %s.", typeGuardOrAssertionFunction),
	}
}

// Rule definition
var NoUnnecessaryConditionRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-condition",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		tc := ctx.TypeChecker

		compilerOptions := program.FromContext(&ctx).Options()
		isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.StrictNullChecks,
		)
		isNoUncheckedIndexedAccess := compilerOptions.NoUncheckedIndexedAccess.IsTrue()

		if !isStrictNullChecks && !opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing {
			ctx.ReportRange(core.NewTextRange(0, 0), buildNoStrictNullCheckMessage())
		}

		// --- Helper functions ---

		isArrayIndexExpression := func(node *ast.Node) bool {
			if !ast.IsElementAccessExpression(node) {
				return false
			}
			elem := node.AsElementAccessExpression()
			// ESTree has no parenthesized-expression node, so `tuple[(0)]` has a
			// literal property upstream; skip tsgo's parentheses to match.
			isDynamicIndex := !ast.IsLiteralExpression(ast.SkipParentheses(elem.ArgumentExpression))
			objectType := utils.GetConstrainedTypeAtLocation(tc, elem.Expression)
			for _, part := range utils.UnionTypeParts(objectType) {
				if checker.Checker_isArrayType(tc, part) || (isDynamicIndex && checker.IsTupleType(part)) {
					return true
				}
			}
			return false
		}

		// Conditional is always necessary if it involves any, unknown, a naked
		// type variable, or an unresolved conditional type such as `Awaited<T>`.
		isConditionalAlwaysNecessary := func(t *checker.Type) bool {
			return utils.Some(utils.UnionTypeParts(t), func(part *checker.Type) bool {
				return utils.IsTypeAnyType(part) ||
					utils.IsTypeUnknownType(part) ||
					utils.IsTypeFlagSet(part, checker.TypeFlagsTypeVariable|checker.TypeFlagsConditional)
			})
		}

		// accessorReadType returns the getter type of an accessor property whose
		// getter can return values its setter does not accept. TypeScript narrows
		// such a property to the assigned (setter) type after `obj.prop = value`,
		// but the next read runs the getter, which can still return any value of
		// its declared type. Optional chains are excluded so the `undefined`
		// introduced by the chain is preserved.
		var accessorReadTypeCache map[*ast.Symbol]*checker.Type
		accessorReadType := func(node *ast.Node) *checker.Type {
			node = ast.SkipParentheses(node)
			if !ast.IsAccessExpression(node) || node.Flags&ast.NodeFlagsOptionalChain != 0 {
				return nil
			}
			var symbol *ast.Symbol
			if ast.IsPropertyAccessExpression(node) {
				symbol = tc.GetSymbolAtLocation(node.Name())
			} else {
				argument := ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
				if !ast.IsStringLiteralLike(argument) && !ast.IsNumericLiteral(argument) {
					return nil
				}
				symbol = tc.GetSymbolAtLocation(argument)
			}
			if symbol == nil || symbol.Flags()&ast.SymbolFlagsGetAccessor == 0 || symbol.Flags()&ast.SymbolFlagsSetAccessor == 0 {
				return nil
			}
			if cached, ok := accessorReadTypeCache[symbol]; ok {
				return cached
			}
			var result *checker.Type
			readType := checker.Checker_getTypeOfSymbol(tc, symbol)
			writeType := checker.Checker_getWriteTypeOfSymbol(tc, symbol)
			if readType != nil && writeType != nil && !checker.Checker_isTypeAssignableTo(tc, readType, writeType) {
				result = readType
			}
			if accessorReadTypeCache == nil {
				accessorReadTypeCache = make(map[*ast.Symbol]*checker.Type, 4)
			}
			accessorReadTypeCache[symbol] = result
			return result
		}

		// getConditionType returns the constrained type used to judge a
		// condition, replacing assignment-narrowed accessor reads with the
		// getter's declared type (see accessorReadType).
		getConditionType := func(node *ast.Node) *checker.Type {
			if readType := accessorReadType(node); readType != nil {
				if constraint := checker.Checker_getBaseConstraintOfType(tc, readType); constraint != nil {
					return constraint
				}
				return readType
			}
			return utils.GetConstrainedTypeAtLocation(tc, node)
		}

		isNullableMemberExpression := func(node *ast.Node) bool {
			if !ast.IsAccessExpression(node) {
				return false
			}
			objectType := ctx.TypeChecker.GetTypeAtLocation(node.Expression())
			if ast.IsElementAccessExpression(node) {
				propertyType := ctx.TypeChecker.GetTypeAtLocation(node.AsElementAccessExpression().ArgumentExpression)
				return isNullablePropertyType(tc, objectType, propertyType)
			}
			// PropertyAccessExpression — use Checker_getAccessedPropertyName for
			// correct handling of private fields (#prop) and computed properties
			propName, ok := checker.Checker_getAccessedPropertyName(tc, node)
			if !ok {
				return false
			}
			propSymbol := checker.Checker_getPropertyOfType(tc, objectType, propName)
			if propSymbol == nil {
				// Fallback for private fields (#prop) — getPropertyOfType uses
				// the display name but private fields have internal escaped names.
				// GetSymbolAtLocation resolves private fields correctly.
				propSymbol = tc.GetSymbolAtLocation(node)
			}
			if propSymbol != nil && utils.IsSymbolFlagSet(propSymbol, ast.SymbolFlagsOptional) {
				return true
			}
			return false
		}

		// --- Core check functions ---

		var checkNode func(expression *ast.Node, isUnaryNotArgument bool, reportNode *ast.Node)
		checkNode = func(expression *ast.Node, isUnaryNotArgument bool, reportNode *ast.Node) {
			expression = ast.SkipParentheses(expression)

			if reportNode == nil {
				reportNode = expression
			}

			// Handle unary negation
			if ast.IsPrefixUnaryExpression(expression) && expression.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken {
				checkNode(expression.AsPrefixUnaryExpression().Operand, !isUnaryNotArgument, reportNode)
				return
			}

			// Skip array index expressions (unsound typing)
			if !isNoUncheckedIndexedAccess && isArrayIndexExpression(expression) {
				return
			}

			// For logical expressions (except ??), only check the right side, and
			// only when the expression is used for truthiness; otherwise the right
			// side is a possible result value rather than a condition. The left
			// side has already been checked by the logical-expression listener.
			if ast.IsBinaryExpression(expression) {
				binExpr := expression.AsBinaryExpression()
				op := binExpr.OperatorToken.Kind
				if op == ast.KindAmpersandAmpersandToken || op == ast.KindBarBarToken {
					if isOnlyUsedForTruthiness(expression) {
						checkNode(binExpr.Right, false, nil)
					}
					return
				}
			}

			// Comparisons, relational operators, `instanceof`, `in`, and `delete`
			// unconditionally evaluate to `boolean` (both truthy and falsy) in
			// TypeScript; literal comparisons are reported by KindBinaryExpression.
			if isAlwaysBooleanCondition(expression) {
				return
			}

			t := getConditionType(expression)
			if isConditionalAlwaysNecessary(t) {
				return
			}

			if utils.IsTypeFlagSetWithUnion(t, checker.TypeFlagsNever) {
				ctx.ReportNode(reportNode, buildNeverMessage())
				return
			}
			if !utils.IsPossiblyTruthy(t) {
				if !isUnaryNotArgument {
					ctx.ReportNode(reportNode, buildAlwaysFalsyMessage())
				} else {
					ctx.ReportNode(reportNode, buildAlwaysTruthyMessage())
				}
				return
			}
			if !utils.IsPossiblyFalsy(t) {
				if !isUnaryNotArgument {
					ctx.ReportNode(reportNode, buildAlwaysTruthyMessage())
				} else {
					ctx.ReportNode(reportNode, buildAlwaysFalsyMessage())
				}
				return
			}
		}

		checkNodeForNullish := func(node *ast.Node) {
			// Match upstream: the rule operates on the ESTree node, which has no
			// parenthesized-expression wrapper, so `(x) ?? y` reports on `x`.
			// tsgo's AST keeps ParenthesizedExpression nodes, so skip them to
			// align the reported range with typescript-eslint (mirrors checkNode).
			node = ast.SkipParentheses(node)
			t := getConditionType(node)

			// Conditional is always necessary if it involves any, unknown, a type
			// parameter, or an unresolved conditional type
			if utils.IsTypeFlagSetWithUnion(t, checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsTypeParameter|checker.TypeFlagsTypeVariable|checker.TypeFlagsConditional) {
				return
			}

			if utils.IsTypeFlagSetWithUnion(t, checker.TypeFlagsNever) {
				ctx.ReportNode(node, buildNeverMessage())
				return
			}

			if !isPossiblyNullish(t) {
				// Skip unsound array index expressions before nullable-member analysis;
				// the latter performs additional property and index-signature queries.
				if !isNoUncheckedIndexedAccess && isArrayIndexExpression(node) {
					return
				}
				if ast.IsAccessExpression(node) && isNullableMemberExpression(node) {
					return
				}
				if !isNoUncheckedIndexedAccess &&
					isChainExpressionWithOptionalArrayIndex(node, isArrayIndexExpression) {
					return
				}
				ctx.ReportNode(node, buildNeverNullishMessage())
				return
			}

			if isAlwaysNullish(t) && !hasPossiblyNonNullishComputedMemberProperty(tc, node) {
				ctx.ReportNode(node, buildAlwaysNullishMessage())
				return
			}
		}

		const alwaysComparableFlags = checker.TypeFlagsAny |
			checker.TypeFlagsUnknown |
			checker.TypeFlagsTypeParameter |
			checker.TypeFlagsTypeVariable |
			checker.TypeFlagsConditional

		checkBoolExpressionWithLeftType := func(node *ast.Node, leftType *checker.Type, leftStatic staticValue, right *ast.Node, operator string) {
			// When left is not a static literal/null/undefined singleton, the
			// literal-comparison branch cannot trigger and leftFlags cannot be
			// strictly Null or Undefined. The only remaining report path is the
			// strictNullChecks no-overlap check where right is strictly Null or
			// Undefined and left is not comparable to it.
			if !leftStatic.ok {
				if !isStrictNullChecks || isSyntacticallyNonNullish(right) {
					return
				}
				var leftUnionFlags checker.TypeFlags
				for _, part := range utils.UnionTypeParts(leftType) {
					leftUnionFlags |= checker.Type_flags(part)
				}
				if leftUnionFlags&alwaysComparableFlags != 0 {
					return
				}
				if (operator == "==" || operator == "!=") && leftUnionFlags&(checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsVoid) != 0 {
					return
				}
				if leftUnionFlags&checker.TypeFlagsNull != 0 && leftUnionFlags&(checker.TypeFlagsUndefined|checker.TypeFlagsVoid) != 0 {
					return
				}
			}

			rightType := getConditionType(right)
			rightStatic := toStaticValue(rightType)

			if leftStatic.ok && rightStatic.ok {
				conditionIsTrue := booleanComparison(leftStatic.value, operator, rightStatic.value)
				trueOrFalse := "false"
				if conditionIsTrue {
					trueOrFalse = "true"
				}
				ctx.ReportNode(node, buildComparisonBetweenLiteralTypesMessage(
					tc.TypeToString(leftType),
					operator,
					tc.TypeToString(rightType),
					trueOrFalse,
				))
				return
			}

			// Workaround for TypeScript issue #37160
			if isStrictNullChecks {
				isComparable := func(t *checker.Type, flag checker.TypeFlags) bool {
					flag |= alwaysComparableFlags
					if operator == "==" || operator == "!=" {
						flag |= checker.TypeFlagsNull | checker.TypeFlagsUndefined | checker.TypeFlagsVoid
					}
					return utils.IsTypeFlagSetWithUnion(t, flag)
				}

				leftFlags := checker.Type_flags(leftType)
				rightFlags := checker.Type_flags(rightType)

				if (leftFlags == checker.TypeFlagsUndefined && !isComparable(rightType, checker.TypeFlagsUndefined|checker.TypeFlagsVoid)) ||
					(rightFlags == checker.TypeFlagsUndefined && !isComparable(leftType, checker.TypeFlagsUndefined|checker.TypeFlagsVoid)) ||
					(leftFlags == checker.TypeFlagsNull && !isComparable(rightType, checker.TypeFlagsNull)) ||
					(rightFlags == checker.TypeFlagsNull && !isComparable(leftType, checker.TypeFlagsNull)) {
					ctx.ReportNode(node, buildNoOverlapBooleanExpressionMessage())
					return
				}
			}
		}

		checkIfBoolExpressionIsNecessaryConditional := func(node *ast.Node, left *ast.Node, right *ast.Node, operator string) {
			leftType := getConditionType(left)
			checkBoolExpressionWithLeftType(node, leftType, toStaticValue(leftType), right, operator)
		}

		checkLogicalExpressionForUnnecessaryConditionals := func(node *ast.Node) {
			binExpr := node.AsBinaryExpression()
			if binExpr.OperatorToken.Kind == ast.KindQuestionQuestionToken {
				checkNodeForNullish(binExpr.Left)
				return
			}
			// Only check the left side
			checkNode(binExpr.Left, false, nil)
		}

		checkIfLoopIsNecessaryConditional := func(node *ast.Node) {
			var test *ast.Node
			switch node.Kind {
			case ast.KindWhileStatement:
				test = node.AsWhileStatement().Expression
			case ast.KindDoStatement:
				test = node.AsDoStatement().Expression
			case ast.KindForStatement:
				test = node.AsForStatement().Condition
			}
			if test == nil {
				return
			}

			if opts.allowConstantLoopConditions == loopConditionOnlyAllowedLiteral {
				if test.Kind == ast.KindTrueKeyword || test.Kind == ast.KindFalseKeyword {
					return
				}
				if ast.IsNumericLiteral(test) {
					text := test.Text()
					if text == "0" || text == "1" {
						return
					}
				}
			}

			if opts.allowConstantLoopConditions == loopConditionAlways {
				testType := utils.GetConstrainedTypeAtLocation(tc, test)
				if utils.IsTrueLiteralType(testType) {
					return
				}
			}

			checkNode(test, false, nil)
		}

		// optionChainContainsOptionArrayIndex recursively walks the optional chain
		// looking for array/tuple index accesses. Array index accesses are unsound
		// without noUncheckedIndexedAccess, and unlike object index signatures,
		// they remain unsound even after function calls (the result type is still
		// from the array element type).
		var optionChainContainsOptionArrayIndex func(node *ast.Node) bool
		optionChainContainsOptionArrayIndex = func(node *ast.Node) bool {
			if ast.IsCallExpression(node) {
				callExpr := node.AsCallExpression()
				lhsNode := callExpr.Expression
				if ast.IsOptionalChain(node) && isArrayIndexExpression(lhsNode) {
					return true
				}
				if ast.IsAccessExpression(lhsNode) || ast.IsCallExpression(lhsNode) {
					return optionChainContainsOptionArrayIndex(lhsNode)
				}
			} else if ast.IsAccessExpression(node) {
				obj := node.Expression()
				if ast.IsOptionalChain(node) && isArrayIndexExpression(obj) {
					return true
				}
				if ast.IsAccessExpression(obj) || ast.IsCallExpression(obj) {
					return optionChainContainsOptionArrayIndex(obj)
				}
			}
			return false
		}

		isMemberExpressionNullableOriginFromObject := func(node *ast.Node) bool {
			isComputed := ast.IsElementAccessExpression(node)
			// Match upstream's `isIdentifier(node.property)` guard: a computed
			// access is only attributed to its object when the key is an
			// identifier (`a[k]`). For literal keys (`a[0]`, `a['x']`) the element
			// type, e.g. `T | undefined` under noUncheckedIndexedAccess, is the
			// access's own nullability and must not be blamed on the object.
			// ESTree has no parenthesized-expression node, so `a[(k)]` also has an
			// identifier key upstream.
			if isComputed && !ast.IsIdentifier(ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)) {
				return false
			}

			prevType := utils.GetConstrainedTypeAtLocation(tc, node.Expression())
			if !prevType.IsUnion() || !utils.IsNullableType(prevType) {
				return false
			}

			propName := ""
			var propertyType *checker.Type
			if isComputed {
				propertyType = utils.GetConstrainedTypeAtLocation(tc, node.AsElementAccessExpression().ArgumentExpression)
			} else {
				// Use Checker_getAccessedPropertyName for correct handling of
				// private fields (#prop) and computed properties
				var ok bool
				propName, ok = checker.Checker_getAccessedPropertyName(tc, node)
				if !ok {
					return false
				}
			}

			isOwnNullable := utils.Some(prevType.Types(), func(partType *checker.Type) bool {
				if isComputed {
					return isNullablePropertyType(tc, partType, propertyType)
				}
				propType := tc.GetTypeOfPropertyOfType(partType, propName)
				if propType != nil {
					return utils.IsNullableType(propType)
				}
				indexInfos := tc.GetIndexInfosOfType(partType)
				return utils.Some(indexInfos, func(info *checker.IndexInfo) bool {
					keyTypeName := utils.GetTypeName(tc, info.KeyType())
					isStringOrNumber := keyTypeName == "string" || keyTypeName == "number"
					return isStringOrNumber && (isNoUncheckedIndexedAccess || utils.IsNullableType(info.ValueType()))
				})
			})
			return !isOwnNullable
		}

		isCallExpressionNullableOriginFromCallee := func(node *ast.Node) bool {
			callExpr := node.AsCallExpression()
			prevType := utils.GetConstrainedTypeAtLocation(tc, callExpr.Expression)
			if !prevType.IsUnion() || !utils.IsNullableType(prevType) {
				return false
			}
			isOwnNullable := utils.Some(prevType.Types(), func(partType *checker.Type) bool {
				signatures := utils.GetCallSignatures(tc, partType)
				return utils.Some(signatures, func(sig *checker.Signature) bool {
					return utils.IsNullableType(checker.Checker_getReturnTypeOfSignature(tc, sig))
				})
			})
			return !isOwnNullable
		}

		isOptionableExpression := func(node *ast.Node) bool {
			t := getConditionType(node)
			if isConditionalAlwaysNecessary(t) {
				return true
			}
			if !utils.IsNullableType(t) {
				return false
			}
			if ast.IsAccessExpression(node) {
				return !isMemberExpressionNullableOriginFromObject(node)
			}
			if ast.IsCallExpression(node) {
				return !isCallExpressionNullableOriginFromCallee(node)
			}
			return true
		}

		checkOptionalChain := func(node *ast.Node, fix string) {
			if !ast.IsOptionalChain(node) {
				return
			}

			// Skip unsound array/tuple index expressions
			if !isNoUncheckedIndexedAccess && optionChainContainsOptionArrayIndex(node) {
				return
			}

			var nodeToCheck *ast.Node
			if ast.IsCallExpression(node) {
				nodeToCheck = node.AsCallExpression().Expression
			} else {
				nodeToCheck = node.Expression()
			}
			if isOptionableExpression(nodeToCheck) {
				return
			}

			// Get the ?. token range directly from the AST node
			questionDotToken := node.QuestionDotToken()
			if questionDotToken == nil {
				return
			}
			questionDotRange := utils.TrimNodeTextRange(ctx.SourceFile, questionDotToken)

			ctx.ReportRangeWithSuggestions(
				questionDotRange,
				buildNeverOptionalChainMessage(),
				rule.RuleSuggestion{
					Message: buildSuggestRemoveOptionalChainMessage(),
					FixesArr: []rule.RuleFix{
						rule.RuleFixReplaceRange(questionDotRange, fix),
					},
				},
			)
		}

		checkCallExpression := func(node *ast.Node) {
			callExpr := node.AsCallExpression()
			if callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) == 0 {
				return
			}

			if opts.checkTypePredicates {
				arg, predicate := typescriptutil.CallPredicateArgument(tc, callExpr)
				if predicate != nil && predicate.Type() == nil && predicate.Kind() == checker.TypePredicateKindAssertsIdentifier {
					checkNode(arg, false, nil)
				} else if predicate != nil && predicate.Type() != nil {
					typeOfArgument := utils.GetConstrainedTypeAtLocation(tc, arg)
					predType := predicate.Type()
					// Match original: skip any/unknown, check mutual assignability or union predicate
					if !utils.IsTypeAnyType(typeOfArgument) && !utils.IsTypeUnknownType(typeOfArgument) &&
						checker.Checker_isTypeAssignableTo(tc, typeOfArgument, predType) &&
						(checker.Checker_isTypeAssignableTo(tc, predType, typeOfArgument) || predType.IsUnion()) {
						label := "type guard"
						if predicate.Kind() == checker.TypePredicateKindAssertsIdentifier {
							label = "assertion function"
						}
						ctx.ReportNode(arg, buildTypeGuardAlreadyIsTypeMessage(label))
					}
				}
			}

			// Check array method calls with predicates
			if typescriptutil.IsArrayMethodCallWithPredicate(ctx, callExpr) {
				callback := callExpr.Arguments.Nodes[0]

				// An async or generator callback returns a Promise or generator
				// object, which is what the array method consumes. Its returned
				// expression is not the predicate result, so judge such callbacks
				// by their signature return types below instead.
				isInlineSyncCallback := (ast.IsArrowFunction(callback) || ast.IsFunctionExpression(callback)) &&
					ast.GetFunctionFlags(callback)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) == 0
				if isInlineSyncCallback {
					body := callback.Body()
					if body != nil && !ast.IsBlock(body) {
						// Arrow function with expression body: () => something
						checkNode(body, false, nil)
						return
					}
					if body != nil && ast.IsBlock(body) {
						statements := body.AsBlock().Statements.Nodes
						if len(statements) == 1 && ast.IsReturnStatement(statements[0]) {
							returnStmt := statements[0].AsReturnStatement()
							if returnStmt.Expression != nil {
								checkNode(returnStmt.Expression, false, nil)
								return
							}
						}
					}
				}

				// Check callback return types
				callbackType := utils.GetConstrainedTypeAtLocation(tc, callback)
				returnTypes := collectReturnTypes(tc, callbackType)
				if len(returnTypes) == 0 {
					return
				}

				hasFalsyReturnTypes := false
				hasTruthyReturnTypes := false
				for _, rt := range returnTypes {
					constraintType, _ := utils.GetConstraintInfo(tc, rt)
					if constraintType == nil || utils.IsTypeAnyType(constraintType) || utils.IsTypeUnknownType(constraintType) {
						return
					}
					if utils.IsPossiblyFalsy(constraintType) {
						hasFalsyReturnTypes = true
					}
					if utils.IsPossiblyTruthy(constraintType) {
						hasTruthyReturnTypes = true
					}
					if hasFalsyReturnTypes && hasTruthyReturnTypes {
						return
					}
				}

				if !hasFalsyReturnTypes {
					ctx.ReportNode(callback, buildAlwaysTruthyFuncMessage())
					return
				}
				if !hasTruthyReturnTypes {
					ctx.ReportNode(callback, buildAlwaysFalsyFuncMessage())
					return
				}
			}
		}

		checkAssignmentExpression := func(node *ast.Node) {
			assignExpr := node.AsBinaryExpression()
			switch assignExpr.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandEqualsToken, ast.KindBarBarEqualsToken:
				checkNode(assignExpr.Left, false, nil)
			case ast.KindQuestionQuestionEqualsToken:
				checkNodeForNullish(assignExpr.Left)
			}
		}

		// A case block owns one discriminant. Cache it per active case block on
		// enter of CaseClause without a CaseBlock exit listener, popping finished
		// sibling or nested switches by source span to preserve native order.
		type switchOperand struct {
			caseBlock *ast.Node
			condType  *checker.Type
			static    staticValue
		}
		var switches []switchOperand

		return rule.RuleListeners{
			ast.KindIfStatement: func(node *ast.Node) {
				checkNode(node.AsIfStatement().Expression, false, nil)
			},
			ast.KindConditionalExpression: func(node *ast.Node) {
				checkNode(node.AsConditionalExpression().Condition, false, nil)
			},
			ast.KindWhileStatement: func(node *ast.Node) {
				checkIfLoopIsNecessaryConditional(node)
			},
			ast.KindDoStatement: func(node *ast.Node) {
				checkIfLoopIsNecessaryConditional(node)
			},
			ast.KindForStatement: func(node *ast.Node) {
				checkIfLoopIsNecessaryConditional(node)
			},
			ast.KindBinaryExpression: func(node *ast.Node) {
				binExpr := node.AsBinaryExpression()
				op := binExpr.OperatorToken.Kind

				// Logical expressions: &&, ||, ??
				if op == ast.KindAmpersandAmpersandToken || op == ast.KindBarBarToken || op == ast.KindQuestionQuestionToken {
					checkLogicalExpressionForUnnecessaryConditionals(node)
					return
				}

				// Assignment expressions: &&=, ||=, ??=
				if op == ast.KindAmpersandAmpersandEqualsToken || op == ast.KindBarBarEqualsToken || op == ast.KindQuestionQuestionEqualsToken {
					checkAssignmentExpression(node)
					return
				}

				// Boolean comparison operators
				if opStr, ok := boolOperatorText(op); ok {
					checkIfBoolExpressionIsNecessaryConditional(node, binExpr.Left, binExpr.Right, opStr)
					return
				}
			},
			ast.KindCallExpression: func(node *ast.Node) {
				checkCallExpression(node)

				// Check optional call chain
				callExpr := node.AsCallExpression()
				if callExpr.QuestionDotToken != nil {
					checkOptionalChain(node, "")
				}
			},
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				propAccess := node.AsPropertyAccessExpression()
				if propAccess.QuestionDotToken != nil {
					checkOptionalChain(node, ".")
				}
			},
			ast.KindElementAccessExpression: func(node *ast.Node) {
				elemAccess := node.AsElementAccessExpression()
				if elemAccess.QuestionDotToken != nil {
					checkOptionalChain(node, "")
				}
			},
			ast.KindCaseClause: func(node *ast.Node) {
				caseBlock := node.Parent
				for len(switches) > 0 && switches[len(switches)-1].caseBlock != caseBlock {
					if switches[len(switches)-1].caseBlock.End() <= node.Pos() {
						switches = switches[:len(switches)-1]
					} else {
						break
					}
				}
				if len(switches) == 0 || switches[len(switches)-1].caseBlock != caseBlock {
					expression := caseBlock.Parent.AsSwitchStatement().Expression
					condType := getConditionType(expression)
					switches = append(switches, switchOperand{
						caseBlock: caseBlock,
						condType:  condType,
						static:    toStaticValue(condType),
					})
				}
				operand := &switches[len(switches)-1]
				expr := node.AsCaseClause().Expression
				checkBoolExpressionWithLeftType(expr, operand.condType, operand.static, expr, "===")
			},
		}
	},
})

// Helper functions

// isOnlyUsedForTruthiness reports whether the value of a logical expression is
// consumed only as a condition, so its right operand is a condition too. In
// `(a && 'a') || b` the left operand of `||` is also a possible result value,
// so `'a'` is not a condition there.
func isOnlyUsedForTruthiness(node *ast.Node) bool {
	child := node
	parent := node.Parent
	for parent != nil && ast.IsParenthesizedExpression(parent) {
		child = parent
		parent = parent.Parent
	}
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindConditionalExpression:
		return parent.AsConditionalExpression().Condition == child
	case ast.KindIfStatement:
		return parent.AsIfStatement().Expression == child
	case ast.KindWhileStatement:
		return parent.AsWhileStatement().Expression == child
	case ast.KindDoStatement:
		return parent.AsDoStatement().Expression == child
	case ast.KindForStatement:
		return parent.AsForStatement().Condition == child
	case ast.KindBinaryExpression:
		binExpr := parent.AsBinaryExpression()
		switch binExpr.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			return binExpr.Left == child || isOnlyUsedForTruthiness(parent)
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return isOnlyUsedForTruthiness(parent)
		}
		return false
	case ast.KindPrefixUnaryExpression:
		return parent.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken
	}
	return false
}

// hasPossiblyNonNullishComputedMemberProperty reports whether a computed
// member access whose key is a union of literals selects at least one
// property that may hold a non-nullish value, e.g. `fields[key]` where key is
// `'a' | 'b'` and `fields` is `{ a?: undefined; b?: number }`.
func hasPossiblyNonNullishComputedMemberProperty(tc *checker.Checker, node *ast.Node) bool {
	if !ast.IsElementAccessExpression(node) {
		return false
	}
	elem := node.AsElementAccessExpression()
	objectType := utils.GetConstrainedTypeAtLocation(tc, elem.Expression)
	keyType := utils.GetConstrainedTypeAtLocation(tc, elem.ArgumentExpression)
	propertyTypes := make([]*checker.Type, 0, 2)
	for _, part := range utils.UnionTypeParts(keyType) {
		if !part.IsStringLiteral() && !part.IsNumberLiteral() {
			return false
		}
		propertyType := tc.GetTypeOfPropertyOfType(objectType, valueString(part.AsLiteralType().Value()))
		if propertyType == nil {
			return false
		}
		propertyTypes = append(propertyTypes, propertyType)
	}
	return utils.Some(propertyTypes, func(t *checker.Type) bool {
		return utils.Some(utils.UnionTypeParts(t), func(part *checker.Type) bool {
			return !isNullishType(part) && !utils.IsTypeFlagSet(part, checker.TypeFlagsVoid)
		})
	})
}

func isNullablePropertyType(tc *checker.Checker, objType *checker.Type, propertyType *checker.Type) bool {
	if propertyType.IsUnion() {
		return utils.Some(propertyType.Types(), func(part *checker.Type) bool {
			return isNullablePropertyType(tc, objType, part)
		})
	}
	if propertyType.IsNumberLiteral() || propertyType.IsStringLiteral() {
		propName := valueString(propertyType.AsLiteralType().Value())
		propType := tc.GetTypeOfPropertyOfType(objType, propName)
		if propType != nil {
			return utils.IsNullableType(propType)
		}
		// tsgo's GetTypeOfPropertyOfType doesn't resolve index signatures for
		// non-array object types (e.g., { [key: number]: T }). For these types,
		// if the literal key matches an index signature, treat the property as
		// potentially missing (matching original behavior).
		// Skip arrays — they are handled by the fallthrough getTypeName comparison.
		if !checker.Checker_isArrayType(tc, objType) && !checker.IsTupleType(objType) {
			var keyType *checker.Type
			if propertyType.IsNumberLiteral() {
				keyType = tc.GetNumberType()
			} else {
				keyType = tc.GetStringType()
			}
			indexType := checker.Checker_getIndexTypeOfType(tc, objType, keyType)
			if indexType != nil {
				return true
			}
		}
	}
	indexInfos := tc.GetIndexInfosOfType(objType)
	if len(indexInfos) == 0 {
		return false
	}
	typeName := utils.GetTypeName(tc, propertyType)
	return utils.Some(indexInfos, func(info *checker.IndexInfo) bool {
		return utils.GetTypeName(tc, info.KeyType()) == typeName
	})
}

// isAlwaysBooleanCondition reports whether expr unconditionally evaluates to
// `boolean` (neither always truthy nor always falsy) in TypeScript's checker.
// Calls inside `with` statements and JS files (where JSDoc type assertions can
// override an expression's type) are excluded.
func isAlwaysBooleanCondition(expr *ast.Node) bool {
	if expr == nil || expr.Flags&ast.NodeFlagsInWithStatement != 0 || ast.IsInJSFile(expr) {
		return false
	}
	switch expr.Kind {
	case ast.KindDeleteExpression:
		return true
	case ast.KindBinaryExpression:
		switch expr.AsBinaryExpression().OperatorToken.Kind {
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

// isSyntacticallyNonNullish reports whether expr's TypeScript type under
// strictNullChecks can never be strictly `null` or `undefined`. JSDoc type
// casts (`/** @type {null} */ (0)`) are NOT stripped.
func isSyntacticallyNonNullish(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	if expr.Kind == ast.KindParenthesizedExpression {
		expr = ast.SkipOuterExpressions(expr, ast.OEKParentheses|ast.OEKExcludeJSDocTypeAssertion)
		if expr == nil {
			return false
		}
	}
	switch expr.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindRegularExpressionLiteral,
		ast.KindObjectLiteralExpression,
		ast.KindArrayLiteralExpression,
		ast.KindTypeOfExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		switch expr.AsPrefixUnaryExpression().Operator {
		case ast.KindMinusToken, ast.KindPlusToken, ast.KindTildeToken, ast.KindExclamationToken:
			return true
		}
	}
	return false
}

func collectReturnTypes(tc *checker.Checker, callbackType *checker.Type) []*checker.Type {
	sigs := utils.CollectAllCallSignatures(tc, callbackType)
	result := make([]*checker.Type, 0, len(sigs))
	for _, sig := range sigs {
		result = append(result, checker.Checker_getReturnTypeOfSignature(tc, sig))
	}
	return result
}

func isChainExpressionWithOptionalArrayIndex(node *ast.Node, isArrayIndexExpr func(n *ast.Node) bool) bool {
	if !ast.IsAccessExpression(node) && !ast.IsCallExpression(node) {
		return false
	}
	// Walk the chain, recursing through both access and call expressions
	current := node
	for current != nil {
		if ast.IsAccessExpression(current) {
			obj := current.Expression()
			if ast.IsOptionalChain(current) && isArrayIndexExpr(obj) {
				return true
			}
			current = obj
		} else if ast.IsCallExpression(current) {
			callExpr := current.AsCallExpression()
			if ast.IsOptionalChain(current) && isArrayIndexExpr(callExpr.Expression) {
				return true
			}
			current = callExpr.Expression
		} else {
			break
		}
	}
	return false
}
