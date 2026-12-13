package typescriptutil

import (
	"math"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

// ReadonlynessOptions mirrors the options shared by typescript-eslint rules
// that ask whether a TypeScript type is deeply readonly.
type ReadonlynessOptions struct {
	Allow                  []typeutil.TypeOrValueSpecifier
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

type readonlyMemoEntry struct {
	typ    *checker.Type
	result readonlyness
}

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
	flags := checker.Type_flags(t)
	if flags&compoundReadonlyTypeFlags == 0 {
		return true
	}
	if len(options.Allow) > 0 && isAllowedReadonlyType(t, options.Allow, sourceProgram) {
		return true
	}

	if flags&checker.TypeFlagsUnion != 0 {
		allNonCompound := true
		for _, part := range t.Types() {
			if part == nil {
				return false
			}
			if part != t && checker.Type_flags(part)&compoundReadonlyTypeFlags != 0 {
				allNonCompound = false
				break
			}
		}
		if allNonCompound {
			return true
		}
	} else if flags&(checker.TypeFlagsIntersection|checker.TypeFlagsConditional) == 0 {
		if len(typeChecker.GetSignaturesOfType(t, checker.SignatureKindCall)) > 0 &&
			len(typeChecker.GetPropertiesOfType(t)) == 0 {
			return true
		}
		if typeChecker.IsArrayType(t) {
			if symbol := checker.Type_symbol(t); symbol != nil && symbol.Name() == "Array" {
				return false
			}
			allNonCompound := true
			for _, arg := range typeChecker.GetTypeArguments(t) {
				if arg == nil {
					return false
				}
				if arg != t && checker.Type_flags(arg)&compoundReadonlyTypeFlags != 0 {
					allNonCompound = false
					break
				}
			}
			if allNonCompound {
				return true
			}
		} else if checker.IsTupleType(t) {
			if !t.TargetTupleType().IsReadonly() {
				return false
			}
			allNonCompound := true
			for _, arg := range typeChecker.GetTypeArguments(t) {
				if arg == nil {
					return false
				}
				if arg != t && checker.Type_flags(arg)&compoundReadonlyTypeFlags != 0 {
					allNonCompound = false
					break
				}
			}
			if allNonCompound {
				return true
			}
		} else {
			return isRootObjectReadonly(typeChecker, t, options, sourceProgram)
		}
	}

	c := typeReadonlyChecker{
		typeChecker:   typeChecker,
		options:       options,
		sourceProgram: sourceProgram,
		skipRootAllow: len(options.Allow) > 0,
	}
	return c.check(t) == readonlynessReadonly
}

func isAllowedReadonlyType(
	t *checker.Type,
	allow []typeutil.TypeOrValueSpecifier,
	sourceProgram *program.Program,
) bool {
	// Upstream checks alias names before provenance-aware specifier matching.
	// This preserves aliases around unions, which otherwise lose their identity
	// while their constituents are inspected.
	if alias := checker.Type_alias(t); alias != nil && alias.Symbol() != nil {
		aliasName := alias.Symbol().Name()
		for _, specifier := range allow {
			for _, name := range specifier.Name {
				if name == aliasName {
					return true
				}
			}
		}
	}
	return typeutil.TypeMatchesSomeSpecifier(t, allow, nil, sourceProgram)
}

func isRootObjectReadonly(
	typeChecker *checker.Checker,
	t *checker.Type,
	options ReadonlynessOptions,
	sourceProgram *program.Program,
) bool {
	properties := typeChecker.GetPropertiesOfType(t)
	directSymbolSafe, ok := checkObjectPropertyModifiers(typeChecker, t, properties, options.TreatMethodsAsReadonly)
	if !ok {
		return false
	}

	for i, property := range properties {
		propertyType, skip := objectPropertyValueType(typeChecker, t, property, directSymbolSafe)
		if skip {
			continue
		}
		if propertyType == nil {
			return false
		}
		if propertyType == t || checker.Type_flags(propertyType)&compoundReadonlyTypeFlags == 0 {
			continue
		}
		c := typeReadonlyChecker{
			typeChecker:   typeChecker,
			options:       options,
			sourceProgram: sourceProgram,
			skipRootAllow: len(options.Allow) > 0,
		}
		c.pushActive(t)
		result, _ := c.checkObjectValuesFrom(t, properties, directSymbolSafe, i, propertyType)
		return result == readonlynessReadonly
	}

	indexInfos := typeChecker.GetIndexInfosOfType(t)
	for i, indexInfo := range indexInfos {
		keyFlags := checker.Type_flags(indexInfo.KeyType())
		if keyFlags&(checker.TypeFlagsString|checker.TypeFlagsNumber) == 0 {
			continue
		}
		if !indexInfo.IsReadonly() {
			return false
		}
		indexType := indexInfo.ValueType()
		if indexType == t {
			continue
		}
		if indexType == nil {
			return false
		}
		if checker.Type_flags(indexType)&compoundReadonlyTypeFlags == 0 {
			continue
		}
		c := typeReadonlyChecker{
			typeChecker:   typeChecker,
			options:       options,
			sourceProgram: sourceProgram,
			skipRootAllow: len(options.Allow) > 0,
		}
		c.pushActive(t)
		result, _ := c.checkIndexInfosFrom(t, indexInfos, i, math.MaxInt)
		return result == readonlynessReadonly
	}

	return true
}

// IsPropertyReadonlyInType reports whether the named property is readonly in t.
func IsPropertyReadonlyInType(typeChecker *checker.Checker, t *checker.Type, name string) bool {
	return isPropertyReadonly(typeChecker, t, name)
}

type typeReadonlyChecker struct {
	typeChecker   *checker.Checker
	options       ReadonlynessOptions
	sourceProgram *program.Program
	persistMemo   bool
	skipRootAllow bool
	stackLen      int
	inlineStack   [16]*checker.Type
	spillStack    []*checker.Type
	seenDepth     map[*checker.Type]int
	inlineMemoLen int
	inlineMemo    [8]readonlyMemoEntry
	memo          map[*checker.Type]readonlyness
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
		persistMemo:   true,
	}
}

func (r *typeReadonlyChecker) pushActive(t *checker.Type) (int, int) {
	stackPos := r.stackLen
	myDepth := stackPos + 1
	if r.spillStack != nil {
		r.spillStack = append(r.spillStack, t)
		r.seenDepth[t] = myDepth
		r.stackLen = myDepth
		return stackPos, myDepth
	}
	if stackPos < len(r.inlineStack) {
		r.inlineStack[stackPos] = t
		r.stackLen = myDepth
		return stackPos, myDepth
	}
	r.spillStack = make([]*checker.Type, len(r.inlineStack)+1, 64)
	copy(r.spillStack, r.inlineStack[:])
	r.spillStack[len(r.inlineStack)] = t
	r.seenDepth = make(map[*checker.Type]int, 64)
	for i, active := range r.inlineStack {
		r.seenDepth[active] = i + 1
	}
	r.seenDepth[t] = myDepth
	r.stackLen = myDepth
	return stackPos, myDepth
}

func (r *typeReadonlyChecker) lookupActiveDepth(t *checker.Type) (int, bool) {
	if r.seenDepth != nil {
		depth, ok := r.seenDepth[t]
		return depth, ok
	}
	for i := range r.stackLen {
		if r.inlineStack[i] == t {
			return i + 1, true
		}
	}
	return 0, false
}

func (r *typeReadonlyChecker) popActiveFrom(stackPos int) {
	if r.spillStack != nil {
		for i := r.stackLen - 1; i >= stackPos; i-- {
			delete(r.seenDepth, r.spillStack[i])
			r.spillStack[i] = nil
		}
		r.spillStack = r.spillStack[:stackPos]
	} else {
		for i := stackPos; i < r.stackLen; i++ {
			r.inlineStack[i] = nil
		}
	}
	r.stackLen = stackPos
}

func (r *typeReadonlyChecker) lookupMemo(t *checker.Type) (readonlyness, bool) {
	if r.memo != nil {
		res, ok := r.memo[t]
		return res, ok
	}
	for i := range r.inlineMemoLen {
		if r.inlineMemo[i].typ == t {
			return r.inlineMemo[i].result, true
		}
	}
	return readonlynessUnknown, false
}

func (r *typeReadonlyChecker) storeMemo(t *checker.Type, res readonlyness) {
	if r.memo != nil {
		r.memo[t] = res
		return
	}
	for i := range r.inlineMemoLen {
		if r.inlineMemo[i].typ == t {
			r.inlineMemo[i].result = res
			return
		}
	}
	if r.inlineMemoLen < len(r.inlineMemo) {
		r.inlineMemo[r.inlineMemoLen] = readonlyMemoEntry{typ: t, result: res}
		r.inlineMemoLen++
		return
	}
	r.memo = make(map[*checker.Type]readonlyness, 32)
	for _, entry := range r.inlineMemo {
		r.memo[entry.typ] = entry.result
	}
	r.memo[t] = res
}

func (r *typeReadonlyChecker) check(t *checker.Type) readonlyness {
	result, _ := r.visit(t)
	if r.persistMemo && r.stackLen > 0 {
		r.popActiveFrom(0)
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
	if cached, ok := r.lookupMemo(child); ok {
		return cached, math.MaxInt
	}
	if targetDepth, ok := r.lookupActiveDepth(child); ok {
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
	if cached, ok := r.lookupMemo(t); ok {
		return cached, math.MaxInt
	}
	if targetDepth, ok := r.lookupActiveDepth(t); ok {
		return readonlynessReadonly, targetDepth
	}

	stackPos, myDepth := r.pushActive(t)

	result, minAssumedDepth := r.compute(t)
	if result == readonlynessMutable {
		if stackPos == 0 && !r.persistMemo {
			return readonlynessMutable, math.MaxInt
		}
		r.popActiveFrom(stackPos)
		r.storeMemo(t, readonlynessMutable)
		return readonlynessMutable, math.MaxInt
	}

	if minAssumedDepth >= myDepth {
		if stackPos == 0 && !r.persistMemo {
			return result, math.MaxInt
		}
		if r.spillStack != nil {
			for i := r.stackLen - 1; i >= stackPos; i-- {
				member := r.spillStack[i]
				delete(r.seenDepth, member)
				r.spillStack[i] = nil
				r.storeMemo(member, result)
			}
			r.spillStack = r.spillStack[:stackPos]
		} else {
			for i := r.stackLen - 1; i >= stackPos; i-- {
				member := r.inlineStack[i]
				r.inlineStack[i] = nil
				r.storeMemo(member, result)
			}
		}
		r.stackLen = stackPos
		return result, math.MaxInt
	}

	return result, minAssumedDepth
}

func (r *typeReadonlyChecker) compute(t *checker.Type) (readonlyness, int) {
	if len(r.options.Allow) > 0 && (!r.skipRootAllow || r.stackLen > 1) && isAllowedReadonlyType(t, r.options.Allow, r.sourceProgram) {
		return readonlynessReadonly, math.MaxInt
	}

	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		minAssumedDepth := math.MaxInt
		for _, part := range t.Types() {
			if part == t {
				continue
			}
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
		containsArrayOrTuple := false
		for _, part := range parts {
			if r.typeChecker.IsArrayType(part) || checker.IsTupleType(part) {
				containsArrayOrTuple = true
				break
			}
		}
		if containsArrayOrTuple {
			minAssumedDepth := math.MaxInt
			for _, part := range parts {
				if part == t {
					continue
				}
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

func (r *typeReadonlyChecker) checkTypeArguments(t *checker.Type) (readonlyness, int) {
	minAssumedDepth := math.MaxInt
	for _, argument := range r.typeChecker.GetTypeArguments(t) {
		if argument == t {
			continue
		}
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

func (r *typeReadonlyChecker) isReadonlyArrayOrTuple(t *checker.Type) (readonlyness, int) {
	if r.typeChecker.IsArrayType(t) {
		if symbol := checker.Type_symbol(t); symbol != nil && symbol.Name() == "Array" {
			return readonlynessMutable, math.MaxInt
		}
		return r.checkTypeArguments(t)
	}
	if checker.IsTupleType(t) {
		if !t.TargetTupleType().IsReadonly() {
			return readonlynessMutable, math.MaxInt
		}
		return r.checkTypeArguments(t)
	}
	return readonlynessUnknown, math.MaxInt
}

func checkObjectPropertyModifiers(
	typeChecker *checker.Checker,
	t *checker.Type,
	properties []*ast.Symbol,
	treatMethodsAsReadonly bool,
) (directSymbolSafe bool, allReadonly bool) {
	tSymbol := checker.Type_symbol(t)
	directSymbolSafe = checker.Type_flags(t)&checker.TypeFlagsObject != 0 &&
		(tSymbol == nil || tSymbol.Flags()&ast.SymbolFlagsValueModule == 0)

	var (
		mappedChecked  bool
		mappedOverride bool
		mappedDecided  bool
	)
	for _, property := range properties {
		if treatMethodsAsReadonly && isMethodProperty(property) {
			continue
		}
		if isPrivateProperty(property) {
			continue
		}
		if directSymbolSafe {
			if !mappedChecked {
				mappedOverride, mappedDecided = mappedTypeReadonlyOverride(typeChecker, t)
				mappedChecked = true
			}
			var propReadonly bool
			if mappedDecided {
				propReadonly = mappedOverride
			} else {
				propReadonly = isPropertySymbolReadonly(typeChecker, property)
			}
			if !propReadonly {
				return directSymbolSafe, false
			}
		} else if !isPropertyReadonly(typeChecker, t, property.Name()) {
			return directSymbolSafe, false
		}
	}
	return directSymbolSafe, true
}

func objectPropertyValueType(
	typeChecker *checker.Checker,
	t *checker.Type,
	property *ast.Symbol,
	directSymbolSafe bool,
) (*checker.Type, bool) {
	if isPrivateProperty(property) {
		return nil, true
	}
	// Upstream's computed-symbol lookup reads the property's declared type,
	// which is `any` for these escaped property symbols. tsgo's equivalent API
	// exposes the authored value type instead, so omit the deep value walk while
	// retaining the readonly-property check above.
	if strings.HasPrefix(property.Name(), ast.InternalSymbolNamePrefix+"@") {
		return nil, true
	}
	if directSymbolSafe {
		return typeChecker.GetTypeOfSymbol(property), false
	}
	return typeChecker.GetTypeOfPropertyOfType(t, property.Name()), false
}

func (r *typeReadonlyChecker) isReadonlyObject(t *checker.Type) (readonlyness, int) {
	properties := r.typeChecker.GetPropertiesOfType(t)
	directSymbolSafe, ok := checkObjectPropertyModifiers(r.typeChecker, t, properties, r.options.TreatMethodsAsReadonly)
	if !ok {
		return readonlynessMutable, math.MaxInt
	}
	return r.checkObjectValuesFrom(t, properties, directSymbolSafe, 0, nil)
}

func (r *typeReadonlyChecker) checkObjectValuesFrom(
	t *checker.Type,
	properties []*ast.Symbol,
	directSymbolSafe bool,
	startIdx int,
	firstPropType *checker.Type,
) (readonlyness, int) {
	minAssumedDepth := math.MaxInt
	for i := startIdx; i < len(properties); i++ {
		var propertyType *checker.Type
		if i == startIdx && firstPropType != nil {
			propertyType = firstPropType
		} else {
			var skip bool
			propertyType, skip = objectPropertyValueType(r.typeChecker, t, properties[i], directSymbolSafe)
			if skip {
				continue
			}
			if propertyType == nil {
				return readonlynessMutable, math.MaxInt
			}
		}
		if propertyType == t {
			continue
		}
		childResult, childMinDepth := r.visitChild(propertyType)
		if childResult == readonlynessMutable {
			return readonlynessMutable, math.MaxInt
		}
		if childMinDepth < minAssumedDepth {
			minAssumedDepth = childMinDepth
		}
	}
	return r.checkIndexInfosFrom(t, r.typeChecker.GetIndexInfosOfType(t), 0, minAssumedDepth)
}

func (r *typeReadonlyChecker) checkIndexInfosFrom(
	t *checker.Type,
	indexInfos []*checker.IndexInfo,
	startIdx int,
	minAssumedDepth int,
) (readonlyness, int) {
	for i := startIdx; i < len(indexInfos); i++ {
		indexInfo := indexInfos[i]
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
