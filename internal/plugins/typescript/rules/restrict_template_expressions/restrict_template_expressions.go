package restrict_template_expressions

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed restrict_template_expressions.schema.json
var schemaJSON []byte

type RestrictTemplateExpressionsOptions struct {
	Allow        []typeutil.TypeOrValueSpecifier
	AllowAny     bool
	AllowArray   bool
	AllowBoolean bool
	AllowNever   bool
	AllowNullish bool
	AllowNumber  bool
	AllowRegExp  bool
}

var defaultAllowedTypes = []typeutil.TypeOrValueSpecifier{{
	From: typeutil.TypeOrValueSpecifierFromLib,
	Name: typeutil.NameList{"Error", "URL", "URLSearchParams"},
}}

func parseOptions(options []any) RestrictTemplateExpressionsOptions {
	opts := RestrictTemplateExpressionsOptions{
		Allow:        defaultAllowedTypes,
		AllowAny:     true,
		AllowBoolean: true,
		AllowNullish: true,
		AllowNumber:  true,
		AllowRegExp:  true,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if raw, ok := optsMap["allow"]; ok {
		opts.Allow = typeutil.ParseTypeOrValueSpecifiers(raw)
	}
	if v, ok := optsMap["allowAny"].(bool); ok {
		opts.AllowAny = v
	}
	if v, ok := optsMap["allowArray"].(bool); ok {
		opts.AllowArray = v
	}
	if v, ok := optsMap["allowBoolean"].(bool); ok {
		opts.AllowBoolean = v
	}
	if v, ok := optsMap["allowNever"].(bool); ok {
		opts.AllowNever = v
	}
	if v, ok := optsMap["allowNullish"].(bool); ok {
		opts.AllowNullish = v
	}
	if v, ok := optsMap["allowNumber"].(bool); ok {
		opts.AllowNumber = v
	}
	if v, ok := optsMap["allowRegExp"].(bool); ok {
		opts.AllowRegExp = v
	}
	return opts
}

func buildInvalidTypeMessage(t string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "invalidType",
		Description: "Invalid type \"" + t + "\" of template literal expression.",
	}
}

type templateExpressionTypeChecker struct {
	typeChecker *checker.Checker
	program     *program.Program
	options     RestrictTemplateExpressionsOptions
}

func (c *templateExpressionTypeChecker) isAllowed(innerType *checker.Type, arrayPath []*checker.Type) bool {
	if innerType == nil {
		return false
	}
	if utils.IsUnionType(innerType) {
		for _, part := range innerType.Types() {
			if !c.isAllowed(part, arrayPath) {
				return false
			}
		}
		return true
	}
	if utils.IsIntersectionType(innerType) {
		for _, part := range innerType.Types() {
			if c.isAllowed(part, arrayPath) {
				return true
			}
		}
		return false
	}

	if utils.IsTypeFlagSet(innerType, checker.TypeFlagsStringLike) {
		return true
	}

	// These checks are pure alternatives to the allow list. Checking them first
	// avoids symbol and declaration work for the common primitive paths.
	if c.options.AllowAny && utils.IsTypeAnyType(innerType) {
		return true
	}
	if c.options.AllowArray &&
		(checker.Checker_isArrayType(c.typeChecker, innerType) || checker.IsTupleType(innerType)) {
		if !slices.Contains(arrayPath, innerType) {
			if arrayPath == nil {
				arrayPath = make([]*checker.Type, 0, 4)
			}
			if c.isAllowed(
				utils.GetNumberIndexType(c.typeChecker, innerType),
				append(arrayPath, innerType),
			) {
				return true
			}
		}
	}
	if c.options.AllowBoolean && utils.IsTypeFlagSet(innerType, checker.TypeFlagsBooleanLike) {
		return true
	}
	if c.options.AllowNullish && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
		return true
	}
	if c.options.AllowNumber && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNumberLike|checker.TypeFlagsBigIntLike) {
		return true
	}
	if c.options.AllowNever && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNever) {
		return true
	}

	if len(c.options.Allow) > 0 && typescriptutil.MatchesTypeOrBaseType(
		c.typeChecker,
		innerType,
		func(candidate *checker.Type) bool {
			return typeutil.TypeMatchesSomeSpecifier(candidate, c.options.Allow, nil, c.program)
		},
	) {
		return true
	}
	return c.options.AllowRegExp && utils.GetTypeName(c.typeChecker, innerType) == "RegExp"
}

var RestrictTemplateExpressionsRule = rule.CreateRule(rule.Rule{
	Name:             "restrict-template-expressions",
	RequiresTypeInfo: true,
	Schema:           rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		typeChecker := templateExpressionTypeChecker{
			typeChecker: ctx.TypeChecker,
			program:     program.FromContext(&ctx),
			options:     parseOptions(options),
		}

		return rule.RuleListeners{
			ast.KindTemplateExpression: func(node *ast.Node) {
				// don't check tagged template literals
				if node.Parent != nil && ast.IsTaggedTemplateExpression(node.Parent) {
					return
				}

				for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
					expression := span.AsTemplateSpan().Expression
					expressionType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, expression)
					// Keep the overwhelmingly common direct-string path out of the
					// recursive checker.
					if expressionType != nil && utils.IsTypeFlagSet(expressionType, checker.TypeFlagsStringLike) {
						continue
					}
					if !typeChecker.isAllowed(expressionType, nil) {
						ctx.ReportNode(expression, buildInvalidTypeMessage(ctx.TypeChecker.TypeToString(expressionType)))
					}
				}
			},
		}
	},
})
