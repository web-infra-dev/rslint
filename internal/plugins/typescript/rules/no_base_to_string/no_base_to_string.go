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
	ctx                rule.RuleContext
	prog               *program.Program
	opts               NoBaseToStringOptions
	safePrimitiveFlags checker.TypeFlags
}

type safePrimitiveFlagsCacheKey struct{}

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

const nonStringPrimitiveFlags = checker.TypeFlagsNumber |
	checker.TypeFlagsNumberLiteral |
	checker.TypeFlagsBooleanLike |
	checker.TypeFlagsBigIntLike |
	checker.TypeFlagsESSymbolLike |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsNonPrimitive

const (
	stringCheckTrue      = -1
	stringCheckFalsePerm = -2
	stringCheckVisiting  = -3
	// >= 0: tentatively false at epoch `val` (valid while `val == s.epoch`)
)

type stringCheckState struct {
	entries      map[*checker.Type]int
	cycleTargets map[*checker.Type]struct{}
	epoch        int
}

func hasPotentialStringSymbolName(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	name := sym.Name()
	return name == "string" || mayHaveIndirectDisplayName(name)
}

func hasPotentialStringAliasName(t *checker.Type) bool {
	alias := checker.Type_alias(t)
	return alias != nil && hasPotentialStringSymbolName(alias.Symbol())
}

func hasPotentialStringEnumSymbol(t *checker.Type) bool {
	sym := checker.Type_symbol(t)
	if sym == nil {
		return false
	}
	return hasPotentialStringSymbolName(sym) || hasPotentialStringSymbolName(sym.Parent())
}

func isStringTypeName(tc *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsStringLike != 0 {
		return true
	}
	if flags&nonStringPrimitiveFlags != 0 && flags&checker.TypeFlagsEnumLike == 0 {
		return false
	}
	if flags&checker.TypeFlagsObject != 0 {
		if hasPotentialStringAliasName(t) || hasPotentialStringSymbolName(checker.Type_symbol(t)) {
			return tc.TypeToString(t) == "string"
		}
		return false
	}
	if flags&(checker.TypeFlagsTypeParameter|checker.TypeFlagsUnion|checker.TypeFlagsIntersection) == 0 {
		if flags&checker.TypeFlagsEnumLike != 0 {
			return (hasPotentialStringAliasName(t) || hasPotentialStringEnumSymbol(t)) && tc.TypeToString(t) == "string"
		}
		return tc.TypeToString(t) == "string"
	}
	var state stringCheckState
	res, _ := isStringTypeNameRec(tc, t, nil, &state)
	return res
}

func isStringTypeNameRec(
	tc *checker.Checker,
	t *checker.Type,
	root *checker.Type,
	state *stringCheckState,
) (result bool, hitCycle bool) {
	if t == nil {
		return false, false
	}
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsStringLike != 0 {
		return true, false
	}
	if flags&nonStringPrimitiveFlags != 0 && flags&checker.TypeFlagsEnumLike == 0 {
		return false, false
	}
	if flags&checker.TypeFlagsObject != 0 {
		if hasPotentialStringAliasName(t) || hasPotentialStringSymbolName(checker.Type_symbol(t)) {
			return tc.TypeToString(t) == "string", false
		}
		return false, false
	}
	if flags&(checker.TypeFlagsTypeParameter|checker.TypeFlagsUnion|checker.TypeFlagsIntersection) == 0 {
		if flags&checker.TypeFlagsEnumLike != 0 {
			return (hasPotentialStringAliasName(t) || hasPotentialStringEnumSymbol(t)) && tc.TypeToString(t) == "string", false
		}
		return tc.TypeToString(t) == "string", false
	}

	nextRoot := root
	if state.entries == nil {
		if root == nil {
			nextRoot = t
		} else {
			if t == root {
				return false, true
			}
			state.entries = map[*checker.Type]int{
				root: stringCheckVisiting,
				t:    stringCheckVisiting,
			}
		}
	} else {
		if val, ok := state.entries[t]; ok {
			switch val {
			case stringCheckVisiting:
				if state.cycleTargets == nil {
					state.cycleTargets = make(map[*checker.Type]struct{})
				}
				state.cycleTargets[t] = struct{}{}
				return false, true
			case stringCheckTrue:
				return true, false
			case stringCheckFalsePerm:
				return false, false
			default:
				if val == state.epoch {
					return false, true
				}
			}
		}
		state.entries[t] = stringCheckVisiting
	}

	switch {
	case flags&checker.TypeFlagsTypeParameter != 0:
		if symbol := checker.Type_symbol(t); symbol != nil {
			decls := symbol.Declarations()
			if len(decls) > 0 && ast.IsTypeParameterDeclaration(decls[0]) {
				if constraint := decls[0].AsTypeParameterDeclaration().Constraint; constraint != nil {
					result, hitCycle = isStringTypeNameRec(tc, checker.Checker_getTypeFromTypeNode(tc, constraint), nextRoot, state)
					break
				}
			}
		}
		result = tc.TypeToString(t) == "string"

	case flags&checker.TypeFlagsUnion != 0:
		allString := true
		hasPotentialStringEnum := flags&checker.TypeFlagsEnumLike != 0 && hasPotentialStringEnumSymbol(t)
		for _, part := range t.AsUnionType().Types() {
			if allString {
				partIsString, partCycle := isStringTypeNameRec(tc, part, nextRoot, state)
				if partCycle {
					hitCycle = true
				}
				if !partIsString {
					allString = false
				}
			}
			if !hasPotentialStringEnum && checker.Type_flags(part)&checker.TypeFlagsEnumLike != 0 && hasPotentialStringEnumSymbol(part) {
				hasPotentialStringEnum = true
			}
			if !allString && hasPotentialStringEnum {
				break
			}
		}
		if allString {
			result = true
		} else if hasPotentialStringAliasName(t) || hasPotentialStringEnum || checker.Type_objectFlags(t)&checker.ObjectFlagsContainsIntersections != 0 {
			if tc.TypeToString(t) == "string" {
				result = true
				hitCycle = false
			}
		}

	case flags&checker.TypeFlagsIntersection != 0:
		for _, part := range t.Types() {
			partIsString, partCycle := isStringTypeNameRec(tc, part, nextRoot, state)
			if partIsString {
				result = true
				hitCycle = false
				break
			}
			if partCycle {
				hitCycle = true
			}
		}
		if !result && hasPotentialStringAliasName(t) && tc.TypeToString(t) == "string" {
			result = true
			hitCycle = false
		}
	}

	if state.entries != nil {
		if result {
			state.entries[t] = stringCheckTrue
			if _, wasCycleTarget := state.cycleTargets[t]; wasCycleTarget {
				delete(state.cycleTargets, t)
				state.epoch++
			}
		} else if hitCycle {
			delete(state.cycleTargets, t)
			state.entries[t] = state.epoch
		} else {
			state.entries[t] = stringCheckFalsePerm
		}
	}
	return result, hitCycle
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
	if !hasOwnToStringOrPrimitiveMethod(c.prog, c.ctx.TypeChecker, t) {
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
		c := &baseToStringChecker{
			ctx:                ctx,
			prog:               prog,
			opts:               parseOptions(options),
			safePrimitiveFlags: resolveSafePrimitiveFlags(prog, ctx.TypeChecker),
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				expr := node.AsBinaryExpression()
				if expr.OperatorToken.Kind != ast.KindPlusToken && expr.OperatorToken.Kind != ast.KindPlusEqualsToken {
					return
				}
				leftType := ctx.TypeChecker.GetTypeAtLocation(expr.Left)
				if isStringTypeName(ctx.TypeChecker, leftType) {
					c.checkExpression(expr.Right, nil)
				} else if expr.Left.Kind != ast.KindPrivateIdentifier {
					rightType := ctx.TypeChecker.GetTypeAtLocation(expr.Right)
					if isStringTypeName(ctx.TypeChecker, rightType) {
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
