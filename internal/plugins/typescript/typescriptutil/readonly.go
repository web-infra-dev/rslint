package typescriptutil

import (
	"math"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// ReadonlynessOptions mirrors the options shared by typescript-eslint rules
// that ask whether a TypeScript type is deeply readonly.
type ReadonlynessOptions struct {
	Allow                  []utils.TypeOrValueSpecifier
	TreatMethodsAsReadonly bool
}

type readonlyness uint8

const (
	readonlynessUnknown readonlyness = iota
	readonlynessMutable
	readonlynessReadonly
)

const compoundReadonlyTypeFlags = checker.TypeFlagsUnion |
	checker.TypeFlagsIntersection |
	checker.TypeFlagsConditional |
	checker.TypeFlagsObject

// IsTypeReadonly reports whether t is deeply readonly using the same rules as
// @typescript-eslint/type-utils' isTypeReadonly helper.
func IsTypeReadonly(
	typeChecker *checker.Checker,
	t *checker.Type,
	options ReadonlynessOptions,
	sourceProgram *program.Program,
) bool {
	if t == nil {
		return false
	}
	if checker.Type_flags(t)&compoundReadonlyTypeFlags == 0 {
		return true
	}
	return newTypeReadonlyChecker(typeChecker, options, sourceProgram).check(t) == readonlynessReadonly
}

// IsPropertyReadonlyInType reports whether the named property is readonly in t.
func IsPropertyReadonlyInType(typeChecker *checker.Checker, t *checker.Type, name string) bool {
	return isPropertyReadonly(typeChecker, t, name)
}

type typeReadonlyChecker struct {
	typeChecker   *checker.Checker
	options       ReadonlynessOptions
	sourceProgram *program.Program
	memo          map[*checker.Type]readonlyness
	seenDepth     map[*checker.Type]int
	sccStack      []*checker.Type
	nextDepth     int
}

func newTypeReadonlyChecker(
	typeChecker *checker.Checker,
	options ReadonlynessOptions,
	sourceProgram *program.Program,
) *typeReadonlyChecker {
	return &typeReadonlyChecker{
		typeChecker:   typeChecker,
		options:       options,
		sourceProgram: sourceProgram,
		memo:          make(map[*checker.Type]readonlyness),
		seenDepth:     make(map[*checker.Type]int),
	}
}

func (r *typeReadonlyChecker) check(t *checker.Type) readonlyness {
	result, _ := r.visit(t)
	if len(r.sccStack) > 0 {
		clear(r.seenDepth)
		clear(r.sccStack)
		r.sccStack = r.sccStack[:0]
	}
	return result
}

func (r *typeReadonlyChecker) visitChild(child *checker.Type) (readonlyness, int) {
	if child == nil {
		return readonlynessMutable, math.MaxInt
	}
	if checker.Type_flags(child)&compoundReadonlyTypeFlags == 0 {
		return readonlynessReadonly, math.MaxInt
	}
	if cached, ok := r.memo[child]; ok {
		return cached, math.MaxInt
	}
	if targetDepth, ok := r.seenDepth[child]; ok {
		return readonlynessReadonly, targetDepth
	}
	return r.visit(child)
}

func (r *typeReadonlyChecker) visit(t *checker.Type) (readonlyness, int) {
	if t == nil {
		return readonlynessMutable, math.MaxInt
	}
	if checker.Type_flags(t)&compoundReadonlyTypeFlags == 0 {
		return readonlynessReadonly, math.MaxInt
	}
	if cached, ok := r.memo[t]; ok {
		return cached, math.MaxInt
	}
	if targetDepth, ok := r.seenDepth[t]; ok {
		return readonlynessReadonly, targetDepth
	}

	r.nextDepth++
	myDepth := r.nextDepth
	r.seenDepth[t] = myDepth
	stackPos := len(r.sccStack)
	r.sccStack = append(r.sccStack, t)

	result, minAssumedDepth := r.compute(t)
	if result == readonlynessMutable {
		for i := len(r.sccStack) - 1; i >= stackPos; i-- {
			delete(r.seenDepth, r.sccStack[i])
			r.sccStack[i] = nil
		}
		r.sccStack = r.sccStack[:stackPos]
		r.memo[t] = readonlynessMutable
		return readonlynessMutable, math.MaxInt
	}

	if minAssumedDepth >= myDepth {
		for i := len(r.sccStack) - 1; i >= stackPos; i-- {
			member := r.sccStack[i]
			delete(r.seenDepth, member)
			r.sccStack[i] = nil
			r.memo[member] = result
		}
		r.sccStack = r.sccStack[:stackPos]
		return result, math.MaxInt
	}

	return result, minAssumedDepth
}

func (r *typeReadonlyChecker) compute(t *checker.Type) (readonlyness, int) {
	// Upstream checks alias names before provenance-aware specifier matching.
	// This preserves aliases around unions, which otherwise lose their identity
	// while their constituents are inspected.
	if len(r.options.Allow) > 0 {
		if alias := checker.Type_alias(t); alias != nil && alias.Symbol() != nil {
			aliasName := alias.Symbol().Name()
			for _, specifier := range r.options.Allow {
				if utils.Some(specifier.Name, func(name string) bool { return name == aliasName }) {
					return readonlynessReadonly, math.MaxInt
				}
			}
		}
		if utils.TypeMatchesSomeSpecifier(t, r.options.Allow, nil, r.sourceProgram) {
			return readonlynessReadonly, math.MaxInt
		}
	}

	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		minAssumedDepth := math.MaxInt
		for _, part := range t.Types() {
			childResult, childMinDepth := r.visitChild(part)
			if childResult != readonlynessReadonly {
				return readonlynessMutable, math.MaxInt
			}
			if childMinDepth < minAssumedDepth {
				minAssumedDepth = childMinDepth
			}
		}
		return readonlynessReadonly, minAssumedDepth
	}

	if flags&checker.TypeFlagsIntersection != 0 {
		parts := t.Types()
		containsArrayOrTuple := utils.Some(parts, func(part *checker.Type) bool {
			return r.typeChecker.IsArrayType(part) || checker.IsTupleType(part)
		})
		if containsArrayOrTuple {
			minAssumedDepth := math.MaxInt
			for _, part := range parts {
				childResult, childMinDepth := r.visitChild(part)
				if childResult != readonlynessReadonly {
					return readonlynessMutable, math.MaxInt
				}
				if childMinDepth < minAssumedDepth {
					minAssumedDepth = childMinDepth
				}
			}
			return readonlynessReadonly, minAssumedDepth
		}
		if result, minAssumedDepth := r.isReadonlyObject(t); result != readonlynessUnknown {
			return result, minAssumedDepth
		}
	}

	if flags&checker.TypeFlagsConditional != 0 {
		conditional := t.AsConditionalType()
		root := checker.ConditionalType_root(conditional)
		node := checker.ConditionalRoot_node(root)
		minAssumedDepth := math.MaxInt
		trueResult, trueMinDepth := r.visitChild(r.typeChecker.GetTypeFromTypeNode(node.TrueType))
		if trueResult != readonlynessReadonly {
			return readonlynessMutable, math.MaxInt
		}
		if trueMinDepth < minAssumedDepth {
			minAssumedDepth = trueMinDepth
		}
		falseResult, falseMinDepth := r.visitChild(r.typeChecker.GetTypeFromTypeNode(node.FalseType))
		if falseResult != readonlynessReadonly {
			return readonlynessMutable, math.MaxInt
		}
		if falseMinDepth < minAssumedDepth {
			minAssumedDepth = falseMinDepth
		}
		return readonlynessReadonly, minAssumedDepth
	}

	if flags&checker.TypeFlagsObject == 0 {
		return readonlynessReadonly, math.MaxInt
	}

	if len(r.typeChecker.GetSignaturesOfType(t, checker.SignatureKindCall)) > 0 &&
		len(r.typeChecker.GetPropertiesOfType(t)) == 0 {
		return readonlynessReadonly, math.MaxInt
	}

	if result, minAssumedDepth := r.isReadonlyArrayOrTuple(t); result != readonlynessUnknown {
		return result, minAssumedDepth
	}
	return r.isReadonlyObject(t)
}

func (r *typeReadonlyChecker) isReadonlyArrayOrTuple(t *checker.Type) (readonlyness, int) {
	checkTypeArguments := func() (readonlyness, int) {
		minAssumedDepth := math.MaxInt
		for _, argument := range r.typeChecker.GetTypeArguments(t) {
			childResult, childMinDepth := r.visitChild(argument)
			if childResult == readonlynessMutable {
				return readonlynessMutable, math.MaxInt
			}
			if childMinDepth < minAssumedDepth {
				minAssumedDepth = childMinDepth
			}
		}
		return readonlynessReadonly, minAssumedDepth
	}

	if r.typeChecker.IsArrayType(t) {
		if symbol := checker.Type_symbol(t); symbol != nil && symbol.Name() == "Array" {
			return readonlynessMutable, math.MaxInt
		}
		return checkTypeArguments()
	}
	if checker.IsTupleType(t) {
		if !t.TargetTupleType().IsReadonly() {
			return readonlynessMutable, math.MaxInt
		}
		return checkTypeArguments()
	}
	return readonlynessUnknown, math.MaxInt
}

func (r *typeReadonlyChecker) isReadonlyObject(t *checker.Type) (readonlyness, int) {
	properties := r.typeChecker.GetPropertiesOfType(t)
	tSymbol := checker.Type_symbol(t)
	directSymbolSafe := checker.Type_flags(t)&checker.TypeFlagsObject != 0 &&
		(tSymbol == nil || tSymbol.Flags()&ast.SymbolFlagsValueModule == 0)

	var (
		mappedChecked  bool
		mappedOverride bool
		mappedDecided  bool
	)
	for _, property := range properties {
		if r.options.TreatMethodsAsReadonly && isMethodProperty(property) {
			continue
		}
		if isPrivateProperty(property) {
			continue
		}
		if directSymbolSafe {
			if !mappedChecked {
				mappedOverride, mappedDecided = mappedTypeReadonlyOverride(r.typeChecker, t)
				mappedChecked = true
			}
			var propReadonly bool
			if mappedDecided {
				propReadonly = mappedOverride
			} else {
				propReadonly = isPropertySymbolReadonly(r.typeChecker, property)
			}
			if !propReadonly {
				return readonlynessMutable, math.MaxInt
			}
		} else if !isPropertyReadonly(r.typeChecker, t, property.Name()) {
			return readonlynessMutable, math.MaxInt
		}
	}

	minAssumedDepth := math.MaxInt
	for _, property := range properties {
		if isPrivateProperty(property) {
			continue
		}
		// Upstream's computed-symbol lookup reads the property's declared type,
		// which is `any` for these escaped property symbols. tsgo's equivalent API
		// exposes the authored value type instead, so omit the deep value walk while
		// retaining the readonly-property check above.
		if strings.HasPrefix(property.Name(), ast.InternalSymbolNamePrefix+"@") {
			continue
		}
		var propertyType *checker.Type
		if directSymbolSafe {
			propertyType = r.typeChecker.GetTypeOfSymbol(property)
		} else {
			propertyType = r.typeChecker.GetTypeOfPropertyOfType(t, property.Name())
		}
		if propertyType == nil {
			return readonlynessMutable, math.MaxInt
		}
		childResult, childMinDepth := r.visitChild(propertyType)
		if childResult == readonlynessMutable {
			return readonlynessMutable, math.MaxInt
		}
		if childMinDepth < minAssumedDepth {
			minAssumedDepth = childMinDepth
		}
	}

	for _, indexInfo := range r.typeChecker.GetIndexInfosOfType(t) {
		keyFlags := checker.Type_flags(indexInfo.KeyType())
		if keyFlags&(checker.TypeFlagsString|checker.TypeFlagsNumber) == 0 {
			continue
		}
		if !indexInfo.IsReadonly() {
			return readonlynessMutable, math.MaxInt
		}
		indexType := indexInfo.ValueType()
		if indexType == t {
			continue
		}
		childResult, childMinDepth := r.visitChild(indexType)
		if childResult == readonlynessMutable {
			return readonlynessMutable, math.MaxInt
		}
		if childMinDepth < minAssumedDepth {
			minAssumedDepth = childMinDepth
		}
	}

	return readonlynessReadonly, minAssumedDepth
}

func isMethodProperty(property *ast.Symbol) bool {
	if property.Flags()&ast.SymbolFlagsMethod != 0 {
		return true
	}
	if declaration := property.ValueDeclaration(); declaration != nil {
		if symbol := declaration.Symbol(); symbol != nil && symbol.Flags()&ast.SymbolFlagsMethod != 0 {
			return true
		}
	}
	if len(property.Declarations()) > 0 {
		if symbol := property.Declarations()[len(property.Declarations())-1].Symbol(); symbol != nil && symbol.Flags()&ast.SymbolFlagsMethod != 0 {
			return true
		}
	}
	return false
}

func isPrivateProperty(property *ast.Symbol) bool {
	declaration := property.ValueDeclaration()
	if declaration == nil {
		return false
	}
	name := ast.GetNameOfDeclaration(declaration)
	return name != nil && ast.IsPrivateIdentifier(name)
}

// mappedTypeReadonlyOverride inspects a mapped type declaration's explicit
// readonly modifier and key-remapping behavior before falling back to transient
// property symbols whose declarations point to the original (mutable) member.
// As upstream does, explicit modifiers apply to every key spelling and a source
// property's modifier is inherited only when the name type filters rather than remaps.
func mappedTypeReadonlyOverride(typeChecker *checker.Checker, t *checker.Type) (isReadonly bool, decided bool) {
	if checker.Type_objectFlags(t)&checker.ObjectFlagsMapped == 0 {
		return false, false
	}
	symbol := checker.Type_symbol(t)
	if symbol == nil || len(symbol.Declarations()) == 0 {
		return false, false
	}
	declaration := symbol.Declarations()[0]
	if declaration.Kind != ast.KindMappedType {
		return false, false
	}
	mapped := declaration.AsMappedTypeNode()
	if readonlyToken := mapped.ReadonlyToken; readonlyToken != nil {
		return readonlyToken.Kind != ast.KindMinusToken, true
	}
	nameType := checker.Checker_getNameTypeFromMappedType(typeChecker, t)
	typeParameter := checker.Checker_getTypeParameterFromMappedType(typeChecker, t)
	if nameType != nil && (typeParameter == nil ||
		!checker.Checker_isTypeAssignableTo(typeChecker, nameType, typeParameter)) {
		return false, true
	}
	return false, false
}

func isPropertySymbolReadonly(typeChecker *checker.Checker, property *ast.Symbol) bool {
	if property == nil {
		return false
	}
	if property.CheckFlags()&ast.CheckFlagsReadonly != 0 || property.Flags()&ast.SymbolFlagsValueModule != 0 {
		return true
	}
	if property.Flags()&ast.SymbolFlagsGetAccessor != 0 && property.Flags()&ast.SymbolFlagsSetAccessor == 0 {
		return true
	}
	if property.Flags()&ast.SymbolFlagsEnumMember != 0 {
		return true
	}
	for _, declaration := range property.Declarations() {
		if declaration.ModifierFlags()&ast.ModifierFlagsReadonly != 0 ||
			isConstVariableDeclaration(declaration) ||
			isReadonlyAssignmentDeclaration(typeChecker, declaration) {
			return true
		}
	}
	return checker.GetDeclarationModifierFlagsFromSymbol(property)&ast.ModifierFlagsReadonly != 0
}

func isPropertyReadonly(typeChecker *checker.Checker, t *checker.Type, name string) bool {
	if checker.Type_flags(t)&checker.TypeFlagsIntersection != 0 {
		for _, part := range t.Types() {
			if typeChecker.GetPropertyOfType(part, name) != nil && isPropertyReadonly(typeChecker, part, name) {
				return true
			}
		}
		return false
	}

	if override, decided := mappedTypeReadonlyOverride(typeChecker, t); decided {
		return override
	}

	return isPropertySymbolReadonly(typeChecker, typeChecker.GetPropertyOfType(t, name))
}

func isConstVariableDeclaration(declaration *ast.Node) bool {
	return declaration.Kind == ast.KindVariableDeclaration &&
		declaration.Parent != nil &&
		declaration.Parent.Flags&ast.NodeFlagsConstant != 0
}

func isReadonlyAssignmentDeclaration(typeChecker *checker.Checker, declaration *ast.Node) bool {
	if declaration.Kind != ast.KindCallExpression || !ast.IsBindableObjectDefinePropertyCall(declaration) {
		return false
	}
	arguments := declaration.Arguments()
	descriptorType := typeChecker.GetTypeAtLocation(arguments[2])
	if typeChecker.GetPropertyOfType(descriptorType, "value") != nil {
		writableProperty := typeChecker.GetPropertyOfType(descriptorType, "writable")
		if writableProperty == nil {
			return false
		}
		var writableType *checker.Type
		if valueDeclaration := writableProperty.ValueDeclaration(); valueDeclaration != nil && valueDeclaration.Kind == ast.KindPropertyAssignment {
			writableType = typeChecker.GetTypeAtLocation(valueDeclaration.Initializer())
		} else {
			writableType = checker.Checker_getTypeOfSymbol(typeChecker, writableProperty)
		}
		return utils.IsFalseLiteralType(writableType)
	}
	return typeChecker.GetPropertyOfType(descriptorType, "set") == nil
}

// IsTypeBrandedLiteralLike reports whether t is a branded primitive/literal
// intersection, or a union made entirely from such intersections.
func IsTypeBrandedLiteralLike(typeChecker *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	if checker.Type_flags(t)&checker.TypeFlagsUnion != 0 {
		return utils.Every(t.Types(), func(part *checker.Type) bool {
			return isTypeBrandedLiteral(typeChecker, part)
		})
	}
	return isTypeBrandedLiteral(typeChecker, t)
}

func isTypeBrandedLiteral(typeChecker *checker.Checker, t *checker.Type) bool {
	if checker.Type_flags(t)&checker.TypeFlagsIntersection == 0 {
		return false
	}
	hadObjectLike := false
	hadPrimitiveLike := false
	for _, part := range t.Types() {
		flags := checker.Type_flags(part)
		if flags&checker.TypeFlagsObject != 0 &&
			len(typeChecker.GetSignaturesOfType(part, checker.SignatureKindCall)) == 0 &&
			len(typeChecker.GetSignaturesOfType(part, checker.SignatureKindConstruct)) == 0 {
			hadObjectLike = true
		} else if flags&(checker.TypeFlagsLiteral|checker.TypeFlagsBigInt|checker.TypeFlagsNumber|checker.TypeFlagsString|checker.TypeFlagsTemplateLiteral) != 0 {
			hadPrimitiveLike = true
		} else {
			return false
		}
	}
	return hadObjectLike && hadPrimitiveLike
}
