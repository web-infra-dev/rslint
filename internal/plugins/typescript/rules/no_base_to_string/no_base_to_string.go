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
	CheckUnknown bool
	Ignored      ignoredTypeMatcher
}

type ignoredTypeMatcher struct {
	allNames        []string
	simpleNames     map[string]struct{}
	hasComplexNames bool
}

var (
	defaultIgnoredTypeNames = []string{"Error", "RegExp", "URL", "URLSearchParams"}
	defaultIgnoredMatcher   = newIgnoredTypeMatcher(defaultIgnoredTypeNames)
)

// mayHaveIndirectDisplayName reports whether an internal or default-export
// symbol name can format as a distinct identifier via TypeToString (e.g.,
// `export default class Custom` has symbol name "default" and
// `const Custom = class {}` has symbol name "\xFEclass"). Structural anonymous
// object/type/JSX literals always format as `{ ... }` and stay on the fast path.
func mayHaveIndirectDisplayName(name string) bool {
	if name == ast.InternalSymbolNameDefault {
		return true
	}
	if len(name) == 0 || name[0] != ast.InternalSymbolNamePrefix[0] {
		return false
	}
	return name != ast.InternalSymbolNameType &&
		name != ast.InternalSymbolNameObject &&
		name != ast.InternalSymbolNameJSXAttributes
}

func isSimpleIgnoredTypeName(name string) bool {
	if len(name) == 0 {
		return false
	}
	for i := range len(name) {
		ch := name[i]
		isIdentStart := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch == '$'
		isDigit := ch >= '0' && ch <= '9'
		if i == 0 {
			if !isIdentStart {
				return false
			}
		} else if !isIdentStart && !isDigit {
			return false
		}
	}
	switch name {
	case "any", "bigint", "boolean", "false", "never", "null", "number", "object", "string", "symbol", "true", "undefined", "unknown", "void":
		return false
	}
	return true
}

func newIgnoredTypeMatcher(names []string) ignoredTypeMatcher {
	if len(names) == 0 {
		return ignoredTypeMatcher{}
	}
	matcher := ignoredTypeMatcher{allNames: names}
	for _, name := range names {
		if !isSimpleIgnoredTypeName(name) {
			matcher.hasComplexNames = true
			return matcher
		}
	}
	matcher.simpleNames = make(map[string]struct{}, len(names))
	for _, name := range names {
		matcher.simpleNames[name] = struct{}{}
	}
	return matcher
}

func (m *ignoredTypeMatcher) matchesName(name string) bool {
	if m.simpleNames != nil {
		_, ok := m.simpleNames[name]
		return ok
	}
	return slices.Contains(m.allNames, name)
}

func (m *ignoredTypeMatcher) matchesEnumParent(t *checker.Type) bool {
	if sym := checker.Type_symbol(t); sym != nil {
		if parent := sym.Parent(); parent != nil {
			name := parent.Name()
			if _, ok := m.simpleNames[name]; ok || mayHaveIndirectDisplayName(name) {
				return true
			}
		}
	}
	return false
}

func (m *ignoredTypeMatcher) matchesSimpleCandidateSymbol(candidate *checker.Type) bool {
	flags := checker.Type_flags(candidate)
	if flags&checker.TypeFlagsSubstitution != 0 {
		return true
	}
	if flags&checker.TypeFlagsEnumLike != 0 && m.matchesEnumParent(candidate) {
		return true
	}
	if flags&checker.TypeFlagsUnion != 0 {
		if checker.Type_objectFlags(candidate)&checker.ObjectFlagsContainsIntersections != 0 {
			return true
		}
		if parts := candidate.AsUnionType().Types(); len(parts) > 0 &&
			checker.Type_flags(parts[0])&checker.TypeFlagsEnumLike != 0 &&
			m.matchesEnumParent(parts[0]) {
			return true
		}
	}
	if alias := checker.Type_alias(candidate); alias != nil {
		if sym := alias.Symbol(); sym != nil {
			name := sym.Name()
			if _, ok := m.simpleNames[name]; ok || mayHaveIndirectDisplayName(name) {
				return true
			}
		}
	}
	if sym := checker.Type_symbol(candidate); sym != nil {
		name := sym.Name()
		if _, ok := m.simpleNames[name]; ok || mayHaveIndirectDisplayName(name) {
			return true
		}
	}
	return false
}

var defaultNoBaseToStringOptions = NoBaseToStringOptions{
	Ignored: defaultIgnoredMatcher,
}

func getOptions(ctx rule.RuleContext, options []any) NoBaseToStringOptions {
	if len(options) == 0 {
		return defaultNoBaseToStringOptions
	}
	return rule.CachedByOptions(ctx, options, func() NoBaseToStringOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) NoBaseToStringOptions {
	opts := NoBaseToStringOptions{
		Ignored: defaultIgnoredMatcher,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if v, ok := optsMap["checkUnknown"].(bool); ok {
		opts.CheckUnknown = v
	}
	if raw, ok := optsMap["ignoredTypeNames"].([]any); ok {
		opts.Ignored = newIgnoredTypeMatcher(utils.ToStringSlice(raw))
	}
	return opts
}

type baseToStringChecker struct {
	ctx                  rule.RuleContext
	prog                 *program.Program
	opts                 NoBaseToStringOptions
	checkerCache         *rule.CheckerCache
	safePrimitiveFlags   checker.TypeFlags
	objectCertaintyCache map[*checker.Type]usefulness
}

type safePrimitiveFlagsCacheKey struct{}
type safePrimitiveFlagsCheckerKey struct{}

// alwaysSafePrimitiveToStringFlags are types that always return usefulnessAlways
// regardless of lib declarations: BooleanLike is explicitly exempted upstream,
// and Undefined/Void/Null/Never/Any have no Object.prototype fallback.
// StringLike and NumberLike are added per Program only when the Program's String
// / Number interfaces define their own coercion method (preserving exact
// behavior under `noLib: true` and custom lib files). Unknown, NonPrimitive
// (`object`), BigIntLike, and ESSymbolLike are always excluded.
const alwaysSafePrimitiveToStringFlags = checker.TypeFlagsBooleanLike |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny

func resolveSafePrimitiveFlags(prog *program.Program, tc *checker.Checker) checker.TypeFlags {
	if tc == nil {
		return alwaysSafePrimitiveToStringFlags
	}
	return program.Cached(prog, safePrimitiveFlagsCacheKey{}, func() checker.TypeFlags {
		flags := alwaysSafePrimitiveToStringFlags
		if hasOwnToStringOrPrimitiveMethod(prog, tc, tc.GetStringType()) {
			flags |= checker.TypeFlagsStringLike
		}
		if hasOwnToStringOrPrimitiveMethod(prog, tc, tc.GetNumberType()) {
			flags |= checker.TypeFlagsNumberLike
		}
		return flags
	})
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
		// Under `noLib: true` or a custom `interface Array<T> {}` lacking a
		// numeric index signature, TypeScript returns nil here. Degrade safely
		// instead of panicking.
		return usefulnessAlways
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
	if utils.IsTypeFlagSet(t, c.safePrimitiveFlags) {
		return usefulnessAlways
	}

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
	if len(c.opts.Ignored.allNames) == 0 {
		return false
	}
	if hasGenericIgnoredTypeName(t, &c.opts.Ignored) {
		return true
	}
	if !c.opts.Ignored.hasComplexNames {
		return typescriptutil.MatchesTypeOrBaseType(c.ctx.TypeChecker, t, func(candidate *checker.Type) bool {
			if !c.opts.Ignored.matchesSimpleCandidateSymbol(candidate) {
				return false
			}
			return c.opts.Ignored.matchesName(utils.GetTypeName(c.ctx.TypeChecker, candidate))
		})
	}
	return typescriptutil.MatchesTypeOrBaseType(c.ctx.TypeChecker, t, func(candidate *checker.Type) bool {
		return slices.Contains(c.opts.Ignored.allNames, utils.GetTypeName(c.ctx.TypeChecker, candidate))
	})
}

func hasGenericIgnoredTypeName(t *checker.Type, ignored *ignoredTypeMatcher) bool {
	var symbol *ast.Symbol
	if alias := checker.Type_alias(t); alias != nil {
		symbol = alias.Symbol()
	}
	if symbol == nil {
		symbol = checker.Type_symbol(t)
	}
	if symbol == nil || len(symbol.Declarations()) == 0 || !ignored.matchesName(symbol.Name()) {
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

func hasOwnToStringOrPrimitiveMethod(prog *program.Program, tc *checker.Checker, t *checker.Type) bool {
	// Check known coercion methods first so common safe types (primitives,
	// functions, classes with custom toString/toLocaleString/valueOf) skip
	// enumerating all properties on the type.
	foundFallbackOnObject := false
	for _, propName := range [...]string{"toLocaleString", "toString", "valueOf"} {
		candidate := checker.Checker_getPropertyOfType(tc, t, propName)
		if candidate == nil || len(candidate.Declarations()) == 0 {
			continue
		}
		for _, decl := range candidate.Declarations() {
			if !isObjectInterfaceMember(decl) {
				return true
			}
		}
		foundFallbackOnObject = true
	}

	if foundFallbackOnObject {
		// An explicit [Symbol.toPrimitive] declaration is always user-defined.
		for _, prop := range checker.Checker_getPropertiesOfType(tc, t) {
			if isSymbolToPrimitiveMethod(prog, tc, prop.ValueDeclaration()) {
				return true
			}
		}
		return false
	}

	return true
}

func (c *baseToStringChecker) collectObjectToStringCertainty(t *checker.Type) usefulness {
	if c.checkerCache != nil {
		flags := c.checkerCache.TypeFlags(t)
		var hasOwn bool
		if flags&rule.TypeFlagHasOwnToStringKnown != 0 {
			hasOwn = flags&rule.TypeFlagHasOwnToStringValue != 0
		} else {
			hasOwn = hasOwnToStringOrPrimitiveMethod(c.prog, c.ctx.TypeChecker, t)
			val := rule.TypeFlagHasOwnToStringKnown
			if hasOwn {
				val |= rule.TypeFlagHasOwnToStringValue
			}
			c.checkerCache.SetTypeFlags(t, rule.TypeFlagHasOwnToStringKnown|rule.TypeFlagHasOwnToStringValue, val)
		}
		if !hasOwn {
			return usefulnessNever
		}
		if c.opts.CheckUnknown && utils.IsTypeUnknownType(t) {
			return usefulnessSometimes
		}
		return usefulnessAlways
	}
	if c.objectCertaintyCache != nil {
		if cached, ok := c.objectCertaintyCache[t]; ok {
			return cached
		}
	}
	var res usefulness
	if !hasOwnToStringOrPrimitiveMethod(c.prog, c.ctx.TypeChecker, t) {
		res = usefulnessNever
	} else if c.opts.CheckUnknown && utils.IsTypeUnknownType(t) {
		res = usefulnessSometimes
	} else {
		res = usefulnessAlways
	}
	if c.objectCertaintyCache == nil {
		c.objectCertaintyCache = make(map[*checker.Type]usefulness, 8)
	}
	c.objectCertaintyCache[t] = res
	return res
}

func isObjectInterfaceMember(decl *ast.Node) bool {
	return decl != nil &&
		decl.Parent != nil &&
		ast.IsInterfaceDeclaration(decl.Parent) &&
		decl.Parent.AsInterfaceDeclaration().Name().Text() == "Object"
}

func isSymbolToPrimitiveMethod(prog *program.Program, tc *checker.Checker, node *ast.Node) bool {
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
	return prog != nil && typeutil.IsSymbolFromDefaultLibrary(prog, tc.GetSymbolAtLocation(propAccess.Expression))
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
	return typeutil.IsBuiltinSymbolLike(c.prog, c.ctx.TypeChecker, tt, "String", "StringConstructor")
}

var NoBaseToStringRule = rule.CreateRule(rule.Rule{
	Name:             "no-base-to-string",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		prog := program.FromContext(&ctx)
		safePrimitiveFlags := rule.CachedByChecker(ctx, safePrimitiveFlagsCheckerKey{}, func() checker.TypeFlags {
			return resolveSafePrimitiveFlags(prog, ctx.TypeChecker)
		})
		c := &baseToStringChecker{
			ctx:                ctx,
			prog:               prog,
			opts:               getOptions(ctx, options),
			checkerCache:       ctx.CheckerCache(),
			safePrimitiveFlags: safePrimitiveFlags,
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				expr := node.AsBinaryExpression()
				if expr.OperatorToken.Kind != ast.KindPlusToken && expr.OperatorToken.Kind != ast.KindPlusEqualsToken {
					return
				}
				rightIsKnownString := false
				rightIsStringLit := false
				if node.Flags&ast.NodeFlagsInWithStatement == 0 && !ast.IsInJSFile(node) {
					left := ast.SkipParentheses(expr.Left)
					right := ast.SkipParentheses(expr.Right)
					leftIsLit := utils.IsESTreeLiteralKind(left.Kind)
					rightIsLit := utils.IsESTreeLiteralKind(right.Kind)
					// A non-string literal can never make `+` string concatenation
					// on its own, and checkExpression ignores ESTree literals anyway.
					if (leftIsLit && left.Kind != ast.KindStringLiteral) ||
						(rightIsLit && right.Kind != ast.KindStringLiteral) ||
						(leftIsLit && rightIsLit) {
						return
					}
					if left.Kind == ast.KindStringLiteral ||
						left.Kind == ast.KindNoSubstitutionTemplateLiteral ||
						left.Kind == ast.KindTemplateExpression {
						c.checkExpression(expr.Right, nil)
						return
					}
					rightIsStringLit = right.Kind == ast.KindStringLiteral
					rightIsKnownString = rightIsStringLit ||
						right.Kind == ast.KindNoSubstitutionTemplateLiteral ||
						right.Kind == ast.KindTemplateExpression
				}
				leftType := ctx.TypeChecker.GetTypeAtLocation(expr.Left)
				if utils.IsStringTypeName(ctx.TypeChecker, leftType) {
					if rightIsStringLit || (rightIsKnownString && c.safePrimitiveFlags&checker.TypeFlagsStringLike != 0) {
						return
					}
					c.checkExpression(expr.Right, nil)
				} else if expr.Left.Kind != ast.KindPrivateIdentifier {
					if rightIsKnownString {
						c.checkExpression(expr.Left, leftType)
						return
					}
					rightType := ctx.TypeChecker.GetTypeAtLocation(expr.Right)
					if utils.IsStringTypeName(ctx.TypeChecker, rightType) {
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
