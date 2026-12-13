package no_base_to_string

import (
	_ "embed"
	"fmt"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_base_to_string.schema.json
var schemaJSON []byte

type usefulness uint32

const (
	usefulnessAlways usefulness = iota
	usefulnessNever
	usefulnessSometimes
)

func certaintyToString(certainty usefulness) string {
	switch certainty {
	case usefulnessAlways:
		return "always"
	case usefulnessNever:
		return "will"
	case usefulnessSometimes:
		return "may"
	default:
		panic("unknown certainty")
	}
}

func buildBaseArrayJoinMessage(name string, certainty usefulness) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "baseArrayJoin",
		Description: fmt.Sprintf("Using `join()` for %v %v use Object's default stringification format ('[object Object]') when stringified.", name, certaintyToString(certainty)),
	}
}

func buildBaseToStringMessage(name string, certainty usefulness) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "baseToString",
		Description: fmt.Sprintf("'%v' %v use Object's default stringification format ('[object Object]') when stringified.", name, certaintyToString(certainty)),
	}
}

type NoBaseToStringOptions struct {
	CheckUnknown     bool
	IgnoredTypeNames []string
}

func parseOptions(options []any) NoBaseToStringOptions {
	opts := NoBaseToStringOptions{
		IgnoredTypeNames: []string{"Error", "RegExp", "URL", "URLSearchParams"},
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if v, ok := optsMap["checkUnknown"].(bool); ok {
		opts.CheckUnknown = v
	}
	if raw, ok := optsMap["ignoredTypeNames"].([]any); ok {
		opts.IgnoredTypeNames = utils.ToStringSlice(raw)
	}
	return opts
}

type baseToStringChecker struct {
	ctx  rule.RuleContext
	opts NoBaseToStringOptions
}

func (c *baseToStringChecker) checkExpression(node *ast.Expression, t *checker.Type) {
	// ESTree omits ParenthesizedExpression nodes and leading trivia.
	node = ast.SkipParentheses(node)
	if utils.IsESTreeLiteralKind(node.Kind) {
		return
	}

	if t == nil {
		t = c.ctx.TypeChecker.GetTypeAtLocation(node)
	}

	certainty := c.collectToStringCertainty(t, nil)
	if certainty == usefulnessAlways {
		return
	}

	c.ctx.ReportNode(node, buildBaseToStringMessage(utils.TrimmedNodeText(c.ctx.SourceFile, node), certainty))
}

func (c *baseToStringChecker) checkExpressionForArrayJoin(node *ast.Node, t *checker.Type) {
	node = ast.SkipParentheses(node)
	certainty := c.collectJoinCertainty(t, nil)
	if certainty == usefulnessAlways {
		return
	}

	c.ctx.ReportNode(node, buildBaseArrayJoinMessage(utils.TrimmedNodeText(c.ctx.SourceFile, node), certainty))
}

func collectUnionCertainty(t *checker.Type, collectSubType func(*checker.Type) usefulness) usefulness {
	allNever := true
	allAlways := true
	for _, part := range utils.UnionTypeParts(t) {
		switch collectSubType(part) {
		case usefulnessAlways:
			allNever = false
		case usefulnessNever:
			allAlways = false
		default:
			return usefulnessSometimes
		}
		if !allNever && !allAlways {
			return usefulnessSometimes
		}
	}
	if allNever {
		return usefulnessNever
	}
	return usefulnessAlways
}

func collectIntersectionCertainty(t *checker.Type, collectSubType func(*checker.Type) usefulness) usefulness {
	for _, part := range utils.IntersectionTypeParts(t) {
		if collectSubType(part) == usefulnessAlways {
			return usefulnessAlways
		}
	}
	return usefulnessNever
}

func (c *baseToStringChecker) collectTupleCertainty(t *checker.Type, visited []*checker.Type) usefulness {
	result := usefulnessAlways
	for _, arg := range checker.Checker_getTypeArguments(c.ctx.TypeChecker, t) {
		switch c.collectToStringCertainty(arg, visited) {
		case usefulnessNever:
			return usefulnessNever
		case usefulnessSometimes:
			result = usefulnessSometimes
		}
	}
	return result
}

func (c *baseToStringChecker) collectArrayCertainty(t *checker.Type, visited []*checker.Type) usefulness {
	elemType := utils.GetNumberIndexType(c.ctx.TypeChecker, t)
	if elemType == nil {
		panic("array should have number index type")
	}
	return c.collectToStringCertainty(elemType, visited)
}

func (c *baseToStringChecker) collectJoinCertainty(t *checker.Type, visited []*checker.Type) usefulness {
	if utils.IsUnionType(t) {
		return collectUnionCertainty(t, func(part *checker.Type) usefulness {
			return c.collectJoinCertainty(part, visited)
		})
	}
	if utils.IsIntersectionType(t) {
		return collectIntersectionCertainty(t, func(part *checker.Type) usefulness {
			return c.collectJoinCertainty(part, visited)
		})
	}
	if checker.IsTupleType(t) {
		return c.collectTupleCertainty(t, visited)
	}
	if checker.Checker_isArrayType(c.ctx.TypeChecker, t) {
		return c.collectArrayCertainty(t, visited)
	}
	return usefulnessAlways
}

func (c *baseToStringChecker) collectToStringCertainty(t *checker.Type, visited []*checker.Type) usefulness {
	if slices.Contains(visited, t) {
		// Don't report if this is a self-referencing array or tuple type.
		return usefulnessAlways
	}

	if utils.IsTypeParameter(t) {
		if constraint := checker.Checker_getBaseConstraintOfType(c.ctx.TypeChecker, t); constraint != nil {
			return c.collectToStringCertainty(constraint, visited)
		}
		// Unconstrained generic means `unknown`.
		if c.opts.CheckUnknown {
			return usefulnessSometimes
		}
		return usefulnessAlways
	}

	// The Boolean type definition is missing toString().
	if utils.IsTypeFlagSet(t, checker.TypeFlagsBooleanLike) {
		return usefulnessAlways
	}

	if c.isIgnoredType(t) {
		return usefulnessAlways
	}

	if utils.IsIntersectionType(t) {
		return collectIntersectionCertainty(t, func(part *checker.Type) usefulness {
			return c.collectToStringCertainty(part, visited)
		})
	}
	if utils.IsUnionType(t) {
		return collectUnionCertainty(t, func(part *checker.Type) usefulness {
			return c.collectToStringCertainty(part, visited)
		})
	}
	if checker.IsTupleType(t) {
		return c.collectTupleCertainty(t, append(visited, t))
	}
	if checker.Checker_isArrayType(c.ctx.TypeChecker, t) {
		return c.collectArrayCertainty(t, append(visited, t))
	}

	return c.collectObjectToStringCertainty(t)
}

func (c *baseToStringChecker) isIgnoredType(t *checker.Type) bool {
	if len(c.opts.IgnoredTypeNames) == 0 {
		return false
	}
	if hasGenericIgnoredTypeName(t, c.opts.IgnoredTypeNames) {
		return true
	}
	return typescriptutil.MatchesTypeOrBaseType(c.ctx.TypeChecker, t, func(candidate *checker.Type) bool {
		return slices.Contains(c.opts.IgnoredTypeNames, utils.GetTypeName(c.ctx.TypeChecker, candidate))
	})
}

func hasGenericIgnoredTypeName(t *checker.Type, ignoredTypeNames []string) bool {
	var symbol *ast.Symbol
	if alias := checker.Type_alias(t); alias != nil {
		symbol = alias.Symbol()
	}
	if symbol == nil {
		symbol = checker.Type_symbol(t)
	}
	if symbol == nil || len(symbol.Declarations()) == 0 || !slices.Contains(ignoredTypeNames, symbol.Name()) {
		return false
	}
	decl := symbol.Declarations()[0]
	return decl != nil && canHaveTypeParameters(decl) && len(decl.TypeParameters()) > 0
}

func canHaveTypeParameters(decl *ast.Node) bool {
	return ast.IsTypeAliasDeclaration(decl) ||
		ast.IsInterfaceDeclaration(decl) ||
		ast.IsClassDeclaration(decl)
}

func (c *baseToStringChecker) collectObjectToStringCertainty(t *checker.Type) usefulness {
	// Check known coercion methods first so common safe types (primitives,
	// functions, classes with custom toString/toLocaleString/valueOf) skip
	// enumerating all properties on the type.
	foundFallbackOnObject := false
	for _, propName := range [...]string{"toLocaleString", "toString", "valueOf"} {
		candidate := checker.Checker_getPropertyOfType(c.ctx.TypeChecker, t, propName)
		if candidate == nil || len(candidate.Declarations()) == 0 {
			continue
		}
		for _, decl := range candidate.Declarations() {
			if !isObjectInterfaceMember(decl) {
				return usefulnessAlways
			}
		}
		foundFallbackOnObject = true
	}

	if foundFallbackOnObject {
		// An explicit [Symbol.toPrimitive] declaration is always user-defined.
		for _, prop := range checker.Checker_getPropertiesOfType(c.ctx.TypeChecker, t) {
			if c.isSymbolToPrimitiveMethod(prop.ValueDeclaration()) {
				return usefulnessAlways
			}
		}
		return usefulnessNever
	}

	if c.opts.CheckUnknown && utils.IsTypeUnknownType(t) {
		return usefulnessSometimes
	}
	return usefulnessAlways
}

func isObjectInterfaceMember(decl *ast.Node) bool {
	return decl != nil &&
		decl.Parent != nil &&
		ast.IsInterfaceDeclaration(decl.Parent) &&
		decl.Parent.AsInterfaceDeclaration().Name().Text() == "Object"
}

func (c *baseToStringChecker) isSymbolToPrimitiveMethod(node *ast.Node) bool {
	if node == nil || !ast.IsMethodSignatureDeclaration(node) {
		return false
	}
	name := node.Name()
	if name == nil || !ast.IsComputedPropertyName(name) {
		return false
	}
	expr := name.AsComputedPropertyName().Expression
	if expr == nil || !ast.IsPropertyAccessExpression(expr) {
		return false
	}
	propAccess := expr.AsPropertyAccessExpression()
	if !ast.IsIdentifier(propAccess.Expression) || propAccess.Expression.Text() != "Symbol" {
		return false
	}
	propName := propAccess.Name()
	if propName == nil || !ast.IsIdentifier(propName) || propName.Text() != "toPrimitive" {
		return false
	}
	return typeutil.IsSymbolFromDefaultLibrary(program.FromContext(&c.ctx), c.ctx.TypeChecker.GetSymbolAtLocation(propAccess.Expression))
}

func (c *baseToStringChecker) isBuiltInStringCall(callExpr *ast.CallExpression) bool {
	callee := ast.SkipParentheses(callExpr.Expression)
	if !ast.IsIdentifier(callee) || callee.Text() != "String" || callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) == 0 {
		return false
	}
	// A script's local String declaration can merge with the lib symbol.
	// Check the file's lexical value binding before consulting its inferred type.
	if c.ctx.Refs.ResolveInFile(callee) != nil {
		return false
	}
	tt := c.ctx.TypeChecker.GetTypeAtLocation(callee)
	return typeutil.IsBuiltinSymbolLike(program.FromContext(&c.ctx), c.ctx.TypeChecker, tt, "String", "StringConstructor")
}

var NoBaseToStringRule = rule.CreateRule(rule.Rule{
	Name:             "no-base-to-string",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		c := &baseToStringChecker{
			ctx:  ctx,
			opts: parseOptions(options),
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				expr := node.AsBinaryExpression()
				if expr.OperatorToken.Kind != ast.KindPlusToken && expr.OperatorToken.Kind != ast.KindPlusEqualsToken {
					return
				}
				leftType := ctx.TypeChecker.GetTypeAtLocation(expr.Left)
				if utils.GetTypeName(ctx.TypeChecker, leftType) == "string" {
					c.checkExpression(expr.Right, nil)
				} else if expr.Left.Kind != ast.KindPrivateIdentifier {
					rightType := ctx.TypeChecker.GetTypeAtLocation(expr.Right)
					if utils.GetTypeName(ctx.TypeChecker, rightType) == "string" {
						c.checkExpression(expr.Left, leftType)
					}
				}
			},
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				if c.isBuiltInStringCall(callExpr) && callExpr.Arguments.Nodes[0].Kind != ast.KindSpreadElement {
					c.checkExpression(callExpr.Arguments.Nodes[0], nil)
					return
				}

				callee := ast.SkipParentheses(callExpr.Expression)
				// Parenthesizing an optional chain creates a ChainExpression boundary
				// in ESTree, so `CallExpression > MemberExpression.callee` does not
				// match `(obj?.toString)()` or `(arr?.join)()`.
				if ast.IsParenthesizedExpression(callExpr.Expression) && ast.IsOptionalChain(callee) {
					return
				}

				var object, property *ast.Node
				if ast.IsPropertyAccessExpression(callee) {
					memberExpr := callee.AsPropertyAccessExpression()
					object, property = memberExpr.Expression, memberExpr.Name()
				} else if ast.IsElementAccessExpression(callee) {
					memberExpr := callee.AsElementAccessExpression()
					object, property = memberExpr.Expression, ast.SkipParentheses(memberExpr.ArgumentExpression)
				}
				// Upstream selects Identifier properties, including computed identifiers,
				// but not string literals or private names.
				if property != nil && ast.IsIdentifier(property) {
					switch property.Text() {
					case "join":
						t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, object)
						c.checkExpressionForArrayJoin(object, t)
					case "toLocaleString", "toString":
						c.checkExpression(object, nil)
					}
				}
			},
			ast.KindTemplateExpression: func(node *ast.Node) {
				if ast.IsTaggedTemplateExpression(node.Parent) {
					return
				}
				for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
					c.checkExpression(span.Expression(), nil)
				}
			},
		}
	},
})
