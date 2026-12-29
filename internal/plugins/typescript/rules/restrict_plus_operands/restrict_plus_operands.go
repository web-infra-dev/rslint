package restrict_plus_operands

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed restrict_plus_operands.schema.json
var schemaJSON []byte

func buildBigintAndNumberMessage(left, right string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "bigintAndNumber",
		Description: "Numeric '+' operations must either be both bigints or both numbers. Got `" + left + "` + `" + right + "`.",
	}
}
func buildInvalidMessage(stringLike, t string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "invalid",
		Description: "Invalid operand for a '+' operation. Operands must each be a number or " + stringLike + ". Got `" + t + "`.",
	}
}
func buildMismatchedMessage(stringLike, left, right string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "mismatched",
		Description: "Operands of '+' operations must be a number or " + stringLike + ". Got `" + left + "` + `" + right + "`.",
	}
}

type RestrictPlusOperandsOptions struct {
	AllowAny                bool
	AllowBoolean            bool
	AllowNullish            bool
	AllowNumberAndString    bool
	AllowRegExp             bool
	SkipCompoundAssignments bool
}

func isDeeplyObjectType(t *checker.Type) bool {
	if utils.IsIntersectionType(t) {
		return utils.Every(t.Types(), utils.IsObjectType)
	}
	return utils.IsObjectType(t)
}

func invalidObjectOperandType(
	typeChecker *checker.Checker,
	part *checker.Type,
	otherType *checker.Type,
	allowAny bool,
	allowRegExp bool,
) (string, bool) {
	isAny := utils.IsTypeAnyType(part)
	isTypeParameter := utils.IsTypeParameter(part)
	deeplyObject := isDeeplyObjectType(part)
	if !isTypeParameter && !deeplyObject && (allowAny || !isAny) {
		return "", false
	}

	typeName := utils.GetTypeName(typeChecker, part)
	renderedType := typeName
	if isTypeParameter {
		renderedType = typeChecker.TypeToString(part)
	}
	if typeName == "RegExp" {
		if allowRegExp && !utils.IsTypeFlagSet(otherType, checker.TypeFlagsNumberLike) {
			return "", false
		}
		return renderedType, true
	}
	if (!allowAny && isAny) || deeplyObject {
		return renderedType, true
	}
	return "", false
}

func parseOptions(options []any) RestrictPlusOperandsOptions {
	opts := RestrictPlusOperandsOptions{
		AllowAny:             true,
		AllowBoolean:         true,
		AllowNullish:         true,
		AllowNumberAndString: true,
		AllowRegExp:          true,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowAny"].(bool); ok {
		opts.AllowAny = value
	}
	if value, ok := optsMap["allowBoolean"].(bool); ok {
		opts.AllowBoolean = value
	}
	if value, ok := optsMap["allowNullish"].(bool); ok {
		opts.AllowNullish = value
	}
	if value, ok := optsMap["allowNumberAndString"].(bool); ok {
		opts.AllowNumberAndString = value
	}
	if value, ok := optsMap["allowRegExp"].(bool); ok {
		opts.AllowRegExp = value
	}
	if value, ok := optsMap["skipCompoundAssignments"].(bool); ok {
		opts.SkipCompoundAssignments = value
	}
	return opts
}

type compiledOptions struct {
	opts         RestrictPlusOperandsOptions
	invalidFlags checker.TypeFlags
	stringLike   string
}

var defaultCompiledOptions = compiledOptions{
	opts: RestrictPlusOperandsOptions{
		AllowAny:             true,
		AllowBoolean:         true,
		AllowNullish:         true,
		AllowNumberAndString: true,
		AllowRegExp:          true,
	},
	invalidFlags: checker.TypeFlagsESSymbolLike |
		checker.TypeFlagsNever |
		checker.TypeFlagsUnknown,
	stringLike: "string, allowing a string + any of: `any`, `boolean`, `null`, `RegExp`, `undefined`",
}

func getCompiledOptions(ctx rule.RuleContext, options []any) compiledOptions {
	if len(options) == 0 {
		return defaultCompiledOptions
	}
	return rule.CachedByOptions(ctx, options, func() compiledOptions {
		opts := parseOptions(options)
		invalidFlags := checker.TypeFlagsESSymbolLike |
			checker.TypeFlagsNever |
			checker.TypeFlagsUnknown
		if !opts.AllowAny {
			invalidFlags |= checker.TypeFlagsAny
		}
		if !opts.AllowBoolean {
			invalidFlags |= checker.TypeFlagsBooleanLike
		}
		if !opts.AllowNullish {
			invalidFlags |= checker.TypeFlagsNullable
		}
		return compiledOptions{
			opts:         opts,
			invalidFlags: invalidFlags,
			stringLike:   formatStringLike(opts),
		}
	})
}

func formatStringLike(opts RestrictPlusOperandsOptions) string {
	var stringLikes [5]string
	stringLikeCount := 0
	if opts.AllowAny {
		stringLikes[stringLikeCount] = "`any`"
		stringLikeCount++
	}
	if opts.AllowBoolean {
		stringLikes[stringLikeCount] = "`boolean`"
		stringLikeCount++
	}
	if opts.AllowNullish {
		stringLikes[stringLikeCount] = "`null`"
		stringLikeCount++
	}
	if opts.AllowRegExp {
		stringLikes[stringLikeCount] = "`RegExp`"
		stringLikeCount++
	}
	if opts.AllowNullish {
		stringLikes[stringLikeCount] = "`undefined`"
		stringLikeCount++
	}
	switch stringLikeCount {
	case 0:
		return "string"
	case 1:
		return "string, allowing a string + " + stringLikes[0]
	default:
		return "string, allowing a string + any of: " + strings.Join(stringLikes[:stringLikeCount], ", ")
	}
}

const (
	plusLiteralUnknown uint8 = iota
	plusLiteralNumber
	plusLiteralString
	plusLiteralBigInt
)

func literalPlusKind(node *ast.Node) uint8 {
	if node == nil {
		return plusLiteralUnknown
	}
	if node.Kind == ast.KindParenthesizedExpression {
		node = ast.SkipParentheses(node)
	}
	switch node.Kind {
	case ast.KindNumericLiteral:
		return plusLiteralNumber
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return plusLiteralString
	case ast.KindBigIntLiteral:
		return plusLiteralBigInt
	default:
		return plusLiteralUnknown
	}
}

func getTypeConstrained(typeChecker *checker.Checker, node *ast.Node) *checker.Type {
	return checker.Checker_getBaseTypeOfLiteralType(typeChecker, utils.GetConstrainedTypeAtLocation(typeChecker, node))
}

func checkInvalidPlusOperand(
	ctx rule.RuleContext,
	compiled compiledOptions,
	baseNode *ast.Node,
	baseType, otherType *checker.Type,
) (checker.TypeFlags, bool) {
	if !utils.IsUnionType(baseType) {
		flags := checker.Type_flags(baseType)
		if flags&compiled.invalidFlags != 0 {
			ctx.ReportNode(baseNode, buildInvalidMessage(compiled.stringLike, ctx.TypeChecker.TypeToString(baseType)))
			return flags, true
		}
		if typeName, invalid := invalidObjectOperandType(
			ctx.TypeChecker,
			baseType,
			otherType,
			compiled.opts.AllowAny,
			compiled.opts.AllowRegExp,
		); invalid {
			ctx.ReportNode(baseNode, buildInvalidMessage(compiled.stringLike, typeName))
			return flags, true
		}
		return flags, false
	}

	parts := baseType.Types()
	var flags checker.TypeFlags
	for _, part := range parts {
		flags |= checker.Type_flags(part)
	}
	if flags&compiled.invalidFlags != 0 {
		ctx.ReportNode(baseNode, buildInvalidMessage(compiled.stringLike, ctx.TypeChecker.TypeToString(baseType)))
		return flags, true
	}

	reported := false
	for _, part := range parts {
		if typeName, invalid := invalidObjectOperandType(
			ctx.TypeChecker,
			part,
			otherType,
			compiled.opts.AllowAny,
			compiled.opts.AllowRegExp,
		); invalid {
			ctx.ReportNode(baseNode, buildInvalidMessage(compiled.stringLike, typeName))
			reported = true
		}
	}
	return flags, reported
}

func checkPlusOperands(ctx rule.RuleContext, compiled compiledOptions, node *ast.BinaryExpression) {
	if leftLit := literalPlusKind(node.Left); leftLit != plusLiteralUnknown && leftLit == literalPlusKind(node.Right) {
		return
	}

	leftType := getTypeConstrained(ctx.TypeChecker, node.Left)
	rightType := getTypeConstrained(ctx.TypeChecker, node.Right)

	if leftType == rightType &&
		utils.IsTypeFlagSet(
			leftType,
			checker.TypeFlagsBigIntLike|
				checker.TypeFlagsNumberLike|
				checker.TypeFlagsStringLike,
		) {
		return
	}

	leftNode := node.Left
	if leftNode.Kind == ast.KindParenthesizedExpression {
		leftNode = ast.SkipParentheses(leftNode)
	}
	rightNode := node.Right
	if rightNode.Kind == ast.KindParenthesizedExpression {
		rightNode = ast.SkipParentheses(rightNode)
	}
	leftTypeFlags, leftInvalid := checkInvalidPlusOperand(ctx, compiled, leftNode, leftType, rightType)
	rightTypeFlags, rightInvalid := checkInvalidPlusOperand(ctx, compiled, rightNode, rightType, leftType)
	if leftInvalid || rightInvalid {
		return
	}

	if !compiled.opts.AllowNumberAndString &&
		(leftTypeFlags&checker.TypeFlagsStringLike != 0 &&
			rightTypeFlags&(checker.TypeFlagsNumberLike|checker.TypeFlagsBigIntLike) != 0 ||
			rightTypeFlags&checker.TypeFlagsStringLike != 0 &&
				leftTypeFlags&(checker.TypeFlagsNumberLike|checker.TypeFlagsBigIntLike) != 0) {
		ctx.ReportNode(&node.Node, buildMismatchedMessage(compiled.stringLike, ctx.TypeChecker.TypeToString(leftType), ctx.TypeChecker.TypeToString(rightType)))
		return
	}

	if leftTypeFlags&checker.TypeFlagsNumberLike != 0 && rightTypeFlags&checker.TypeFlagsBigIntLike != 0 ||
		rightTypeFlags&checker.TypeFlagsNumberLike != 0 && leftTypeFlags&checker.TypeFlagsBigIntLike != 0 {
		ctx.ReportNode(&node.Node, buildBigintAndNumberMessage(ctx.TypeChecker.TypeToString(leftType), ctx.TypeChecker.TypeToString(rightType)))
	}
}

var RestrictPlusOperandsRule = rule.CreateRule(rule.Rule{
	Name:             "restrict-plus-operands",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compiled := getCompiledOptions(ctx, options)
		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				expr := node.AsBinaryExpression()
				if expr.OperatorToken.Kind == ast.KindPlusToken || (!compiled.opts.SkipCompoundAssignments && expr.OperatorToken.Kind == ast.KindPlusEqualsToken) {
					checkPlusOperands(ctx, compiled, expr)
				}
			},
		}
	},
})
