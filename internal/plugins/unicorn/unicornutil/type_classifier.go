package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// TypeClass describes whether an expression is the target type. Unknown stays
// distinct from NonTarget because a receiver may still have the target type.
type TypeClass uint8

const (
	TypeUnknown TypeClass = iota
	TypeTarget
	TypeNonTarget
	// TypeNullish is retained when AllowNullishInMixedUnion ignores nullish
	// branches of a mixed union.
	TypeNullish
	// Internal states used when walking authored annotations or logical operands.
	typeFalsy
	typeAny
	typeCyclic
)

func combineTypeClassUnion(classes []TypeClass) TypeClass {
	if len(classes) == 0 {
		return TypeNonTarget
	}
	allTarget := true
	allNonTarget := true
	for _, class := range classes {
		allTarget = allTarget && class == TypeTarget
		allNonTarget = allNonTarget && class == TypeNonTarget
	}
	if allTarget {
		return TypeTarget
	}
	if allNonTarget {
		return TypeNonTarget
	}
	return TypeUnknown
}

// TypeClassifierOptions configures the shared recursive portion of Unicorn's
// createTypeCheckers helper. Syntactic target/non-target recognition remains
// with each rule because those shapes are domain-specific.
type TypeClassifierOptions struct {
	TargetTypeNames              *utils.Set[string]
	NonTargetTypeNames           *utils.Set[string]
	IsTargetType                 func(*checker.Type) bool
	IsTargetTypeAnnotation       func(*ast.Node) bool
	HeritageSymbolFlags          ast.SymbolFlags
	NonTargetSymbolLessTypeFlags checker.TypeFlags
	AllowNullishInMixedUnion     bool
	allowFalsyInMixedUnion       bool
	TreatMixedUnionAsTarget      bool
	TreatMixedUnionAsNonTarget   bool
	PreferKnownAnnotationNames   bool
	// ClassifyTypeImport recognizes named imports and members of namespace or default imports in annotations.
	ClassifyTypeImport func(moduleName, exportName string) TypeClass
}

// ClassifyType mirrors eslint-plugin-unicorn's getTypeScriptType plus the
// normalizeType step used by createTypeCheckers.
func ClassifyType(ctx rule.RuleContext, t *checker.Type, options TypeClassifierOptions) TypeClass {
	return classifyType(ctx, t, options, nil)
}

func classifyType(ctx rule.RuleContext, t *checker.Type, options TypeClassifierOptions, visited map[*checker.Type]struct{}) TypeClass {
	if t == nil {
		return TypeUnknown
	}
	if visited != nil {
		if _, seen := visited[t]; seen {
			return TypeUnknown
		}
	}
	if utils.IsTypeAnyType(t) || utils.IsTypeUnknownType(t) || utils.IsIntrinsicErrorType(t) {
		return TypeUnknown
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
		if options.AllowNullishInMixedUnion {
			return TypeNullish
		}
		return TypeNonTarget
	}
	if options.allowFalsyInMixedUnion && isAlwaysFalsyCheckerType(t) {
		return typeFalsy
	}

	if utils.IsTypeParameter(t) {
		constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, t)
		if constraint == nil || constraint == t {
			return TypeUnknown
		}
		if visited == nil {
			visited = make(map[*checker.Type]struct{}, 4)
		}
		visited[t] = struct{}{}
		defer delete(visited, t)
		return classifyType(ctx, constraint, options, visited)
	}

	if utils.IsUnionType(t) {
		return classifyUnion(ctx, utils.UnionTypeParts(t), options, visited)
	}
	if utils.IsIntersectionType(t) {
		return classifyIntersection(ctx, utils.IntersectionTypeParts(t), options, visited)
	}

	if options.IsTargetType != nil && options.IsTargetType(t) {
		return TypeTarget
	}

	constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, t)
	if constraint != nil && constraint != t {
		if visited == nil {
			visited = make(map[*checker.Type]struct{}, 4)
		}
		visited[t] = struct{}{}
		defer delete(visited, t)
		return classifyType(ctx, constraint, options, visited)
	}

	name, ok := TypeSymbolName(t)
	if !ok {
		if utils.IsTypeFlagSet(t, checker.TypeFlagsPrimitive|checker.TypeFlagsIntrinsic) {
			return TypeNonTarget
		}
		// A symbol-less type that isn't primitive is one the classifier cannot
		// name, such as a tuple. Unicorn leaves those unknown, which suits a
		// rule that reports on its target type; a rule that reports on
		// everything but its target type needs them decided, and opts in here.
		if options.NonTargetSymbolLessTypeFlags != 0 &&
			utils.IsTypeFlagSet(t, options.NonTargetSymbolLessTypeFlags) {
			return TypeNonTarget
		}
		return TypeUnknown
	}
	if options.TargetTypeNames != nil && options.TargetTypeNames.Has(name) {
		return TypeTarget
	}
	if options.HeritageSymbolFlags != 0 &&
		classifyHeritage(ctx, t, options, visited) == TypeTarget {
		return TypeTarget
	}
	if options.NonTargetTypeNames != nil && options.NonTargetTypeNames.Has(name) {
		return TypeNonTarget
	}
	return TypeNonTarget
}

func classifyUnion(ctx rule.RuleContext, parts []*checker.Type, options TypeClassifierOptions, visited map[*checker.Type]struct{}) TypeClass {
	classes := make([]TypeClass, 0, len(parts))
	hadNullish := false
	hadFalsy := false
	for _, part := range parts {
		if options.AllowNullishInMixedUnion &&
			utils.IsTypeFlagSet(part, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			hadNullish = true
			continue
		}
		if options.allowFalsyInMixedUnion && isAlwaysFalsyCheckerType(part) {
			hadFalsy = true
			continue
		}
		class := classifyType(ctx, part, options, visited)
		if options.AllowNullishInMixedUnion && class == TypeNullish {
			hadNullish = true
			continue
		}
		if options.allowFalsyInMixedUnion && class == typeFalsy {
			hadFalsy = true
			continue
		}
		if options.TreatMixedUnionAsTarget && class == TypeTarget {
			return TypeTarget
		}
		classes = append(classes, class)
	}
	if len(classes) == 0 {
		if hadFalsy {
			return typeFalsy
		}
		if hadNullish {
			return TypeNullish
		}
		return TypeNonTarget
	}

	allTarget := true
	allNonTarget := true
	for _, class := range classes {
		if options.TreatMixedUnionAsNonTarget && class == TypeNonTarget {
			return TypeNonTarget
		}
		allTarget = allTarget && class == TypeTarget
		allNonTarget = allNonTarget && class == TypeNonTarget
	}

	if allTarget {
		return TypeTarget
	}
	if allNonTarget {
		return TypeNonTarget
	}
	return TypeUnknown
}

func classifyIntersection(ctx rule.RuleContext, parts []*checker.Type, options TypeClassifierOptions, visited map[*checker.Type]struct{}) TypeClass {
	allNonTarget := true
	for _, part := range parts {
		class := classifyType(ctx, part, options, visited)
		if class == TypeTarget {
			return TypeTarget
		}
		allNonTarget = allNonTarget && (class == TypeNonTarget || class == TypeNullish || class == typeFalsy)
	}
	if allNonTarget {
		return TypeNonTarget
	}
	return TypeUnknown
}

func classifyHeritage(ctx rule.RuleContext, t *checker.Type, options TypeClassifierOptions, visited map[*checker.Type]struct{}) TypeClass {
	symbol := checker.Type_symbol(t)
	if symbol == nil || symbol.Flags()&options.HeritageSymbolFlags == 0 {
		return TypeUnknown
	}
	// When class heritage is disabled, a symbol merged between a class and an
	// interface still represents a class instance and must not widen via base types.
	if options.HeritageSymbolFlags&ast.SymbolFlagsClass == 0 && symbol.Flags()&ast.SymbolFlagsClass != 0 {
		return TypeUnknown
	}
	// Constructors have the class symbol too, but do not inherit its instance
	// methods. Only resolve declared heritage for instances and type references.
	if checker.Type_objectFlags(t)&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) == 0 {
		return TypeUnknown
	}
	declared := checker.Checker_getDeclaredTypeOfSymbol(ctx.TypeChecker, symbol)
	if declared == nil {
		return TypeUnknown
	}
	if visited != nil {
		if _, seen := visited[declared]; seen {
			return TypeUnknown
		}
	}
	bases := ctx.TypeChecker.GetBaseTypes(declared)
	if len(bases) == 0 {
		return TypeUnknown
	}
	if visited == nil {
		visited = make(map[*checker.Type]struct{}, 4)
	}
	visited[declared] = struct{}{}
	defer delete(visited, declared)
	for _, base := range bases {
		if classifyType(ctx, base, options, visited) == TypeTarget {
			return TypeTarget
		}
	}
	return TypeUnknown
}

// TypeSymbolName returns a type's direct symbol name, falling back to its
// alias symbol, just like Unicorn's getTypeSymbol helper.
func TypeSymbolName(t *checker.Type) (string, bool) {
	if sym := checker.Type_symbol(t); sym != nil && sym.Name() != "" {
		return sym.Name(), true
	}
	if alias := checker.Type_alias(t); alias != nil {
		if sym := alias.Symbol(); sym != nil && sym.Name() != "" {
			return sym.Name(), true
		}
	}
	return "", false
}

func isAlwaysFalsyCheckerType(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsBooleanLiteral != 0 {
		return utils.IsFalseLiteralType(t)
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		s, ok := t.AsLiteralType().Value().(string)
		return ok && s == ""
	}
	if flags&checker.TypeFlagsNumberLiteral != 0 {
		return utils.IsNumberLiteralZeroOrNaN(t.AsLiteralType().Value())
	}
	if flags&checker.TypeFlagsBigIntLiteral != 0 {
		return checker.ValueToString(t.AsLiteralType().Value()) == "0n"
	}
	return false
}
