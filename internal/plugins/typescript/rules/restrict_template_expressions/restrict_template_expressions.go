package restrict_template_expressions

import (
	_ "embed"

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

type cachedOptions RestrictTemplateExpressionsOptions

var defaultRestrictTemplateExpressionsOptions = RestrictTemplateExpressionsOptions{
	Allow:        defaultAllowedTypes,
	AllowAny:     true,
	AllowBoolean: true,
	AllowNullish: true,
	AllowNumber:  true,
	AllowRegExp:  true,
}

func parseOptions(options []any) RestrictTemplateExpressionsOptions {
	opts := defaultRestrictTemplateExpressionsOptions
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

const (
	allowMemoAllowed        = -1
	allowMemoDisallowedPerm = -2
	allowMemoVisiting       = -3
)

// allowMemo tracks cycle detection and per-query memoization for recursive
// composite types (unions, intersections, and arrays/tuples under allowArray).
// entries maps each visited composite type to:
//   - allowMemoAllowed (-1): permanently allowed
//   - allowMemoDisallowedPerm (-2): permanently disallowed (no active cycle dependency)
//   - allowMemoVisiting (-3): active on the current recursion stack
//   - >= 0: tentatively disallowed at that epoch; valid while equal to epoch,
//     and invalidated in O(1) whenever a cycle target resolves to allowed.
type allowMemo struct {
	entries      map[*checker.Type]int
	cycleTargets map[*checker.Type]struct{}
	epoch        int
}

func (m *allowMemo) lookup(t *checker.Type) (allowed bool, hitCycle bool, ok bool) {
	state, exists := m.entries[t]
	if !exists {
		return false, false, false
	}
	switch state {
	case allowMemoAllowed:
		return true, false, true
	case allowMemoDisallowedPerm:
		return false, false, true
	case allowMemoVisiting:
		if m.cycleTargets == nil {
			m.cycleTargets = make(map[*checker.Type]struct{})
		}
		m.cycleTargets[t] = struct{}{}
		return false, true, true
	case m.epoch:
		return false, true, true
	default:
		return false, false, false
	}
}

func (m *allowMemo) begin(t *checker.Type) {
	m.entries[t] = allowMemoVisiting
}

func (m *allowMemo) finishAllowed(t *checker.Type) {
	m.entries[t] = allowMemoAllowed
	if m.cycleTargets != nil {
		if _, wasTarget := m.cycleTargets[t]; wasTarget {
			delete(m.cycleTargets, t)
			m.epoch++
		}
	}
}

func (m *allowMemo) finishDisallowed(t *checker.Type, hitCycle bool) {
	if hitCycle {
		m.entries[t] = m.epoch
		return
	}
	m.entries[t] = allowMemoDisallowedPerm
}

// mayHaveIndirectDisplayName reports whether an internal or default-export
// symbol name can format as a distinct identifier via TypeToString (e.g.,
// `export default class RegExp` or `const RegExp = class {}`). Structural
// anonymous object/type/JSX/function literals never format as `"RegExp"`.
func mayHaveIndirectDisplayName(name string) bool {
	if name == ast.InternalSymbolNameDefault {
		return true
	}
	if len(name) == 0 || name[0] != ast.InternalSymbolNamePrefix[0] {
		return false
	}
	return name != ast.InternalSymbolNameType &&
		name != ast.InternalSymbolNameObject &&
		name != ast.InternalSymbolNameJSXAttributes &&
		name != ast.InternalSymbolNameFunction
}

// mayHaveRegExpTypeName reports whether utils.GetTypeName(tc, t) can possibly
// equal "RegExp", avoiding TypeToString formatting on unrelated types.
func mayHaveRegExpTypeName(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsInstantiable|checker.TypeFlagsUnionOrIntersection|checker.TypeFlagsEnumLike) != 0 {
		return true
	}
	if alias := checker.Type_alias(t); alias != nil {
		if sym := alias.Symbol(); sym != nil {
			name := sym.Name()
			if name == "RegExp" || mayHaveIndirectDisplayName(name) {
				return true
			}
		}
	}
	if sym := checker.Type_symbol(t); sym != nil {
		name := sym.Name()
		if name == "RegExp" || mayHaveIndirectDisplayName(name) {
			return true
		}
	}
	return false
}

func (c *templateExpressionTypeChecker) isAllowedByTail(innerType *checker.Type) bool {
	if len(c.options.Allow) > 0 && typescriptutil.MatchesTypeOrBaseType(
		c.typeChecker,
		innerType,
		func(candidate *checker.Type) bool {
			return typeutil.TypeMatchesSomeSpecifier(candidate, c.options.Allow, nil, c.program)
		},
	) {
		return true
	}
	return c.options.AllowRegExp && mayHaveRegExpTypeName(innerType) && utils.GetTypeName(c.typeChecker, innerType) == "RegExp"
}

func (c *templateExpressionTypeChecker) isAllowedLeaf(innerType *checker.Type) (allowed bool, composite bool) {
	if innerType == nil {
		return false, false
	}
	if utils.IsUnionType(innerType) || utils.IsIntersectionType(innerType) {
		return false, true
	}
	if utils.IsTypeFlagSet(innerType, checker.TypeFlagsStringLike) {
		return true, false
	}

	// These checks are pure alternatives to the allow list. Checking them first
	// avoids symbol and declaration work for the common primitive paths.
	if c.options.AllowAny && utils.IsTypeAnyType(innerType) {
		return true, false
	}
	if c.options.AllowArray &&
		(checker.Checker_isArrayType(c.typeChecker, innerType) || checker.IsTupleType(innerType)) {
		return false, true
	}
	if c.options.AllowBoolean && utils.IsTypeFlagSet(innerType, checker.TypeFlagsBooleanLike) {
		return true, false
	}
	if c.options.AllowNullish && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
		return true, false
	}
	if c.options.AllowNumber && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNumberLike|checker.TypeFlagsBigIntLike) {
		return true, false
	}
	if c.options.AllowNever && utils.IsTypeFlagSet(innerType, checker.TypeFlagsNever) {
		return true, false
	}

	return c.isAllowedByTail(innerType), false
}

// isAllowed checks whether innerType is allowed in a template literal
// expression. Flat unions/intersections and non-composite arrays resolve
// without allocating a cycle-detection memo; nested or recursive composite
// types fall back to a stack-local memo map.
func (c *templateExpressionTypeChecker) isAllowed(innerType *checker.Type) bool {
	if innerType == nil {
		return false
	}
	if utils.IsUnionType(innerType) {
		for _, part := range innerType.Types() {
			allowed, composite := c.isAllowedLeaf(part)
			if composite {
				return c.isAllowedWithMemo(innerType)
			}
			if !allowed {
				return false
			}
		}
		return true
	}
	if utils.IsIntersectionType(innerType) {
		for _, part := range innerType.Types() {
			allowed, composite := c.isAllowedLeaf(part)
			if composite {
				return c.isAllowedWithMemo(innerType)
			}
			if allowed {
				return true
			}
		}
		return false
	}

	allowed, composite := c.isAllowedLeaf(innerType)
	if !composite {
		return allowed
	}
	elemType := utils.GetNumberIndexType(c.typeChecker, innerType)
	elemAllowed, elemComposite := c.isAllowedLeaf(elemType)
	if !elemComposite {
		return elemAllowed || c.isAllowedByTail(innerType)
	}
	return c.isAllowedWithMemo(innerType)
}

func (c *templateExpressionTypeChecker) isAllowedWithMemo(innerType *checker.Type) bool {
	memo := allowMemo{entries: make(map[*checker.Type]int, 8)}
	allowed, _ := c.isAllowedComposite(innerType, &memo)
	return allowed
}

func (c *templateExpressionTypeChecker) isAllowedComposite(innerType *checker.Type, memo *allowMemo) (bool, bool) {
	if innerType == nil {
		return false, false
	}
	if utils.IsUnionType(innerType) {
		if allowed, hitCycle, ok := memo.lookup(innerType); ok {
			return allowed, hitCycle
		}
		memo.begin(innerType)
		hitCycle := false
		for _, part := range innerType.Types() {
			partAllowed, partCycle := c.isAllowedComposite(part, memo)
			if partCycle {
				hitCycle = true
			}
			if !partAllowed {
				memo.finishDisallowed(innerType, hitCycle)
				return false, hitCycle
			}
		}
		memo.finishAllowed(innerType)
		return true, false
	}
	if utils.IsIntersectionType(innerType) {
		if allowed, hitCycle, ok := memo.lookup(innerType); ok {
			return allowed, hitCycle
		}
		memo.begin(innerType)
		hitCycle := false
		for _, part := range innerType.Types() {
			partAllowed, partCycle := c.isAllowedComposite(part, memo)
			if partCycle {
				hitCycle = true
			}
			if partAllowed {
				memo.finishAllowed(innerType)
				return true, false
			}
		}
		memo.finishDisallowed(innerType, hitCycle)
		return false, hitCycle
	}

	allowed, composite := c.isAllowedLeaf(innerType)
	if !composite {
		return allowed, false
	}
	if allowed, hitCycle, ok := memo.lookup(innerType); ok {
		return allowed, hitCycle
	}
	memo.begin(innerType)
	elemAllowed, elemCycle := c.isAllowedComposite(utils.GetNumberIndexType(c.typeChecker, innerType), memo)
	if elemAllowed || c.isAllowedByTail(innerType) {
		memo.finishAllowed(innerType)
		return true, false
	}
	memo.finishDisallowed(innerType, elemCycle)
	return false, elemCycle
}

var RestrictTemplateExpressionsRule = rule.CreateRule(rule.Rule{
	Name:             "restrict-template-expressions",
	RequiresTypeInfo: true,
	Schema:           rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts RestrictTemplateExpressionsOptions
		if len(options) == 0 {
			opts = defaultRestrictTemplateExpressionsOptions
		} else {
			opts = RestrictTemplateExpressionsOptions(rule.CachedByOptions(ctx, options, func() cachedOptions {
				return cachedOptions(parseOptions(options))
			}))
		}
		typeChecker := templateExpressionTypeChecker{
			typeChecker: ctx.TypeChecker,
			program:     program.FromContext(&ctx),
			options:     opts,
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
					if !typeChecker.isAllowed(expressionType) {
						ctx.ReportNode(expression, buildInvalidTypeMessage(ctx.TypeChecker.TypeToString(expressionType)))
					}
				}
			},
		}
	},
})
