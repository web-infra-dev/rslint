package no_unsafe_enum_comparison

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildMismatchedCaseMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "mismatchedCase",
		Description: "The case statement does not have a shared enum type with the switch predicate.",
	}
}
func buildMismatchedConditionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "mismatchedCondition",
		Description: "The two values in this comparison do not have a shared enum type.",
	}
}

/**
 * @returns What type a type's enum value is (number or string), if either.
 */
func getEnumValueType(t *checker.Type) checker.TypeFlags {
	if utils.IsTypeFlagSet(t, checker.TypeFlagsEnumLike) {
		if utils.IsTypeFlagSet(t, checker.TypeFlagsNumberLiteral) {
			return checker.TypeFlagsNumber
		}
		return checker.TypeFlagsString
	}
	return checker.TypeFlagsNone
}

/**
 * @returns Whether the right type is an unsafe comparison against any left type.
 */
func typeViolates(leftTypeParts []*checker.Type, rightType *checker.Type) bool {
	hasNumberEnum, hasStringEnum := false, false
	for _, typePart := range leftTypeParts {
		switch getEnumValueType(typePart) {
		case checker.TypeFlagsNumber:
			hasNumberEnum = true
		case checker.TypeFlagsString:
			hasStringEnum = true
		}
	}

	return (hasNumberEnum && isTypeLike(rightType, checker.TypeFlagsNumberLike)) ||
		(hasStringEnum && isTypeLike(rightType, checker.TypeFlagsStringLike))
}

func isTypeLike(t *checker.Type, flags checker.TypeFlags) bool {
	for _, unionPart := range utils.UnionTypeParts(t) {
		matches := false
		for _, intersectionPart := range utils.IntersectionTypeParts(unionPart) {
			if utils.IsTypeFlagSet(intersectionPart, flags) {
				matches = true
				break
			}
		}
		if !matches {
			return false
		}
	}
	return true
}

func hasEnumLiteral(t *checker.Type) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		for _, subType := range t.AsUnionType().Types() {
			if checker.Type_flags(subType)&checker.TypeFlagsEnumLiteral != 0 {
				return true
			}
		}
		return false
	}
	return flags&checker.TypeFlagsEnumLiteral != 0
}

// isGuaranteedNonEnumExpression reports whether node is an unparenthesized
// expression whose TypeScript type can never contain an enum literal.
// Callers must NOT unwrap parentheses beforehand: JS JSDoc casts like
// `/** @type {E} */ (0)` wrap their operand in a ParenthesizedExpression.
func isGuaranteedNonEnumExpression(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindBigIntLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindArrayLiteralExpression,
		ast.KindObjectLiteralExpression,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindClassExpression,
		ast.KindTypeOfExpression,
		ast.KindVoidExpression,
		ast.KindDeleteExpression:
		return true
	}
	return false
}

type cachedSwitchDiscriminant struct {
	t       *checker.Type
	hasEnum bool
}

var NoUnsafeEnumComparisonRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-enum-comparison",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var switchDiscriminants map[*ast.Node]cachedSwitchDiscriminant

		isMismatchedComparison := func(
			leftType *checker.Type,
			leftHasEnum bool,
			rightType *checker.Type,
			rightHasEnum bool,
		) bool {
			// Allow comparisons that don't have anything to do with enums:
			//
			// ```ts
			// 1 === 2;
			// ```
			if !leftHasEnum && !rightHasEnum {
				return false
			}

			// Allow comparisons that share an enum type:
			//
			// ```ts
			// Fruit.Apple === Fruit.Banana;
			// ```
			if leftHasEnum && rightHasEnum {
				leftEnumTypes := utils.GetEnumTypes(ctx.TypeChecker, leftType)
				rightEnumTypes := utils.GetEnumTypes(ctx.TypeChecker, rightType)
				if len(rightEnumTypes) <= 4 {
					for _, leftEnumType := range leftEnumTypes {
						if slices.Contains(rightEnumTypes, leftEnumType) {
							return false
						}
					}
				} else {
					rightEnumSet := utils.NewSetFromItems(rightEnumTypes...)
					for _, leftEnumType := range leftEnumTypes {
						if rightEnumSet.Has(leftEnumType) {
							return false
						}
					}
				}
			}

			// We need to split the type into the union type parts in order to find
			// valid enum comparisons like:
			//
			// ```ts
			// declare const something: Fruit | Vegetable;
			// something === Fruit.Apple;
			// ```
			leftTypeParts := utils.UnionTypeParts(leftType)
			rightTypeParts := utils.UnionTypeParts(rightType)

			// If a type exists in both sides, we consider this comparison safe:
			//
			// ```ts
			// declare const fruit: Fruit.Apple | 0;
			// fruit === 0;
			// ```
			for _, leftTypePart := range leftTypeParts {
				if slices.Contains(rightTypeParts, leftTypePart) {
					return false
				}
			}

			l := typeViolates(leftTypeParts, rightType)

			return (l || typeViolates(rightTypeParts, leftType))
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				expr := node.AsBinaryExpression()
				opKind := expr.OperatorToken.Kind
				if opKind != ast.KindLessThanToken && opKind != ast.KindLessThanEqualsToken && opKind != ast.KindGreaterThanToken && opKind != ast.KindGreaterThanEqualsToken && opKind != ast.KindEqualsEqualsToken && opKind != ast.KindEqualsEqualsEqualsToken && opKind != ast.KindExclamationEqualsToken && opKind != ast.KindExclamationEqualsEqualsToken {
					return
				}

				leftNonEnum := isGuaranteedNonEnumExpression(expr.Left)
				rightNonEnum := isGuaranteedNonEnumExpression(expr.Right)
				if leftNonEnum && rightNonEnum {
					return
				}

				var leftType, rightType *checker.Type
				var leftHasEnum, rightHasEnum bool
				if leftNonEnum {
					rightType = ctx.TypeChecker.GetTypeAtLocation(expr.Right)
					rightHasEnum = hasEnumLiteral(rightType)
					if !rightHasEnum {
						return
					}
					leftType = ctx.TypeChecker.GetTypeAtLocation(expr.Left)
				} else if rightNonEnum {
					leftType = ctx.TypeChecker.GetTypeAtLocation(expr.Left)
					leftHasEnum = hasEnumLiteral(leftType)
					if !leftHasEnum {
						return
					}
					rightType = ctx.TypeChecker.GetTypeAtLocation(expr.Right)
				} else {
					leftType = ctx.TypeChecker.GetTypeAtLocation(expr.Left)
					rightType = ctx.TypeChecker.GetTypeAtLocation(expr.Right)
					leftHasEnum = hasEnumLiteral(leftType)
					rightHasEnum = hasEnumLiteral(rightType)
				}

				if isMismatchedComparison(leftType, leftHasEnum, rightType, rightHasEnum) {
					// Even apparently direct enum member reads can observe mutation,
					// initialization order, or import elision at runtime.
					ctx.ReportNode(node, buildMismatchedConditionMessage())
				}
			},

			ast.KindCaseClause: func(node *ast.Node) {
				caseBlock := node.Parent
				discriminant, ok := switchDiscriminants[caseBlock]
				if !ok {
					leftType := ctx.TypeChecker.GetTypeAtLocation(caseBlock.Parent.Expression())
					discriminant = cachedSwitchDiscriminant{
						t:       leftType,
						hasEnum: hasEnumLiteral(leftType),
					}
					if switchDiscriminants == nil {
						switchDiscriminants = make(map[*ast.Node]cachedSwitchDiscriminant)
					}
					switchDiscriminants[caseBlock] = discriminant
				}

				caseExpr := node.Expression()
				if !discriminant.hasEnum && isGuaranteedNonEnumExpression(caseExpr) {
					return
				}

				rightType := ctx.TypeChecker.GetTypeAtLocation(caseExpr)
				if isMismatchedComparison(discriminant.t, discriminant.hasEnum, rightType, hasEnumLiteral(rightType)) {
					ctx.ReportNode(node, buildMismatchedCaseMessage())
				}
			},
		}
	},
})
