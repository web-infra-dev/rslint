package inspector

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

// isLeafType reports whether t is a primitive/intrinsic or non-enum literal
// type with no recursive TypeInfo children (no symbol, alias, object members,
// union/intersection members, type-parameter constraint, signatures, or target).
func isLeafType(t *checker.Type) bool {
	flags := t.Flags()
	if flags&(checker.TypeFlagsIntrinsic|checker.TypeFlagsLiteral) == 0 {
		return false
	}
	if flags&(checker.TypeFlagsEnumLiteral|
		checker.TypeFlagsObject|
		checker.TypeFlagsUnion|
		checker.TypeFlagsIntersection|
		checker.TypeFlagsTypeParameter) != 0 {
		return false
	}
	if symbol := t.Symbol(); symbol != nil && !IsInternalSymbol(symbol) {
		return false
	}
	if alias := checker.Type_alias(t); alias != nil {
		if aliasSymbol := alias.Symbol(); aliasSymbol != nil && !IsInternalSymbol(aliasSymbol) {
			return false
		}
	}
	return true
}

// populateNonRecursiveTypeInfo fills scalar TypeInfo metadata (object flags,
// intrinsic name, literal value and shallow fresh/regular twins) that requires
// no recursive traversal.
func (b *Builder) populateNonRecursiveTypeInfo(info *TypeInfo, t *checker.Type) {
	// Object flags
	if t.Flags()&checker.TypeFlagsObject != 0 {
		info.ObjectFlags = uint32(t.ObjectFlags())
		info.ObjectFlagNames = GetObjectFlagNames(t.ObjectFlags())
	}

	// Intrinsic name for primitive types
	if t.Flags()&checker.TypeFlagsIntrinsic != 0 {
		if intrinsic := t.AsIntrinsicType(); intrinsic != nil {
			info.IntrinsicName = intrinsic.IntrinsicName()
		}
	}

	// Literal type properties (value, freshType, regularType)
	// Note: freshType and regularType are literal types without symbols, so they can't be lazy loaded
	// We use buildLiteralTypeShallow to get info with id but without recursion
	if t.Flags()&checker.TypeFlagsLiteral != 0 {
		if literal := t.AsLiteralType(); literal != nil {
			info.Value = literal.Value()
			// Build shallow info for freshType/regularType to avoid infinite recursion
			// but include id to indicate it's complete data
			if freshType := checker.LiteralType_freshType(literal); freshType != nil {
				info.FreshType = b.buildLiteralTypeShallow(freshType)
			}
			if regularType := checker.LiteralType_regularType(literal); regularType != nil {
				info.RegularType = b.buildLiteralTypeShallow(regularType)
			}
		}
	}
}

// resolveResolvableTypePos returns a declaration position (and external file
// name, if any) only when looking up that position via HandleGetAstInfo's
// FindNodeAtPosition + GetTypeAtNode resolves back to the exact same type t.
// Instantiated generics (e.g. Box<string> whose symbol declares Box<T>), class
// instance types (whose declaration identifier resolves to typeof C), and
// declaration-merged symbols return (0, "") so LazyTypeView will not replace
// the inspected type with a different type on expand.
func (b *Builder) resolveResolvableTypePos(t *checker.Type) (int, string) {
	if t == nil || b.checker == nil {
		return 0, ""
	}
	symbol := t.Symbol()
	if symbol == nil || IsInternalSymbol(symbol) {
		return 0, ""
	}
	var decl *ast.Node
	if symbol.ValueDeclaration() != nil {
		decl = symbol.ValueDeclaration()
	} else if len(symbol.Declarations()) > 0 {
		decl = symbol.Declarations()[0]
	}
	if decl == nil {
		return 0, ""
	}
	declFile := ast.GetSourceFileOfNode(decl)
	if declFile == nil {
		return 0, ""
	}
	targetNode := decl
	if name := decl.Name(); name != nil {
		targetNode = name.AsNode()
	}
	if targetNode.Flags&ast.NodeFlagsJSDoc != 0 {
		return 0, ""
	}
	pos := b.GetTokenPos(targetNode)
	if pos <= 0 {
		return 0, ""
	}
	if ast.IsIdentifier(targetNode) {
		if pos >= targetNode.End() || GetTypeAtNode(b.checker, targetNode) != t {
			return 0, ""
		}
	} else {
		resolved := FindNodeAtPosition(declFile, pos, 0, 0)
		if resolved == nil || GetTypeAtNode(b.checker, resolved) != t {
			return 0, ""
		}
	}
	var fileName string
	if declFile != b.sourceFile {
		fileName = declFile.FileName().AsString()
	}
	return pos, fileName
}

// BuildShallowTypeInfo builds minimal TypeInfo for nested or truncated types.
// Non-recursive metadata (object flags, intrinsic name, literal value/twins)
// is preserved, and declaration Pos/FileName is only populated when refetching
// that position resolves back to the exact same type.
// Note: ID is not included in shallow info as it signals truncated data.
func (b *Builder) BuildShallowTypeInfo(t *checker.Type) *TypeInfo {
	if t == nil {
		return nil
	}
	info := &TypeInfo{
		Flags:      uint32(t.Flags()),
		FlagNames:  GetTypeFlagNames(t.Flags()),
		TypeString: b.checker.TypeToString(t),
	}
	b.populateNonRecursiveTypeInfo(info, t)
	info.Pos, info.FileName = b.resolveResolvableTypePos(t)
	return info
}

// BuildTypeInfo builds TypeInfo from a Type
func (b *Builder) BuildTypeInfo(t *checker.Type) *TypeInfo {
	return b.buildTypeInfo(t, &inspectState{}, maxInspectDepth)
}

func (b *Builder) buildTypeInfo(t *checker.Type, state *inspectState, depth int) *TypeInfo {
	if t == nil {
		return nil
	}
	if isLeafType(t) {
		info := &TypeInfo{
			Id:         uint32(t.Id()),
			Flags:      uint32(t.Flags()),
			FlagNames:  GetTypeFlagNames(t.Flags()),
			TypeString: b.checker.TypeToString(t),
		}
		b.populateNonRecursiveTypeInfo(info, t)
		return info
	}
	if depth <= 0 || state.typeVisits+state.reserved >= maxInspectTypes {
		return b.BuildShallowTypeInfo(t)
	}
	if _, seen := state.types[t]; seen {
		return b.BuildShallowTypeInfo(t)
	}
	state.typeVisits++
	if state.types == nil {
		state.types = make(map[*checker.Type]struct{})
	}
	state.types[t] = struct{}{}
	defer delete(state.types, t)

	info := &TypeInfo{
		Id:         uint32(t.Id()),
		Flags:      uint32(t.Flags()),
		FlagNames:  GetTypeFlagNames(t.Flags()),
		TypeString: b.checker.TypeToString(t),
	}
	info.Pos, info.FileName = b.resolveResolvableTypePos(t)
	b.populateNonRecursiveTypeInfo(info, t)

	// Symbol (full for detailed info)
	if symbol := t.Symbol(); symbol != nil {
		info.Symbol = b.buildSymbolInfo(symbol, state, depth-1)
	}

	// Alias symbol (full for detailed info)
	if alias := checker.Type_alias(t); alias != nil {
		if aliasSymbol := alias.Symbol(); aliasSymbol != nil {
			info.AliasSymbol = b.buildSymbolInfo(aliasSymbol, state, depth-1)
		}
	}

	childDepth := depth - 1

	var typeArgs []*checker.Type
	if t.Flags()&checker.TypeFlagsObject != 0 && t.ObjectFlags()&checker.ObjectFlagsReference != 0 {
		typeArgs = b.checker.GetTypeArguments(t)
	}

	var baseTypes []*checker.Type
	if t.Flags()&checker.TypeFlagsObject != 0 && t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
		baseTypes = b.checker.GetBaseTypes(t)
	}

	var memberTypes []*checker.Type
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		if union := t.AsUnionType(); union != nil {
			memberTypes = union.Types()
		}
	} else if t.Flags()&checker.TypeFlagsIntersection != 0 {
		if inter := t.AsIntersectionType(); inter != nil {
			memberTypes = inter.Types()
		}
	}

	callSigs := b.checker.GetSignaturesOfType(t, checker.SignatureKindCall)
	constructSigs := b.checker.GetSignaturesOfType(t, checker.SignatureKindConstruct)

	var indexInfos []*checker.IndexInfo
	if t.Flags()&checker.TypeFlagsObject != 0 {
		indexInfos = checker.Checker_getIndexInfosOfType(b.checker, t)
	}

	var constraint *checker.Type
	if t.Flags()&checker.TypeFlagsTypeParameter != 0 {
		constraint = b.checker.GetConstraintOfTypeParameter(t)
	}

	target := b.SafeGetTarget(t)
	if target == t {
		target = nil
	}

	// Reserve visits for all direct non-leaf children (including each
	// signature's eligible type parameters, return type, and predicate type)
	// before descending into any child's subtree so an earlier complex sibling
	// cannot exhaust the visit budget and starve later direct siblings.
	directCount := 0
	for _, arg := range typeArgs {
		if state.canVisitType(arg, childDepth) {
			directCount++
		}
	}
	for _, base := range baseTypes {
		if state.canVisitType(base, childDepth) {
			directCount++
		}
	}
	for _, member := range memberTypes {
		if state.canVisitType(member, childDepth) {
			directCount++
		}
	}
	var callSigCounts []int
	if len(callSigs) > 0 {
		callSigCounts = make([]int, len(callSigs))
		for i, sig := range callSigs {
			callSigCounts[i] = b.signatureDirectTypeVisitCount(sig, state, childDepth)
			directCount += callSigCounts[i]
		}
	}
	var constructSigCounts []int
	if len(constructSigs) > 0 {
		constructSigCounts = make([]int, len(constructSigs))
		for i, sig := range constructSigs {
			constructSigCounts[i] = b.signatureDirectTypeVisitCount(sig, state, childDepth)
			directCount += constructSigCounts[i]
		}
	}
	for _, ii := range indexInfos {
		if state.canVisitType(ii.KeyType(), childDepth) {
			directCount++
		}
		if state.canVisitType(ii.ValueType(), childDepth) {
			directCount++
		}
	}
	if state.canVisitType(constraint, childDepth) {
		directCount++
	}
	if state.canVisitType(target, childDepth) {
		directCount++
	}

	reserved := state.reserveTypeVisits(directCount)
	defer func() {
		state.reserved -= reserved
	}()
	buildChild := func(child *checker.Type) *TypeInfo {
		if reserved > 0 && state.canVisitType(child, childDepth) {
			reserved--
			state.reserved--
		}
		return b.buildTypeInfo(child, state, childDepth)
	}
	buildSigChild := func(sig *checker.Signature, sigVisits int) *SignatureInfo {
		if sigVisits > 0 && reserved > 0 {
			release := min(sigVisits, reserved)
			reserved -= release
			state.reserved -= release
		}
		return b.buildSignatureInfo(sig, state, childDepth)
	}

	// Type arguments (full for detailed info - these are often primitives without valid positions)
	if len(typeArgs) > 0 {
		info.TypeArguments = make([]*TypeInfo, 0, len(typeArgs))
		for _, arg := range typeArgs {
			info.TypeArguments = append(info.TypeArguments, buildChild(arg))
		}
	}

	// Base types (full for detailed info)
	if len(baseTypes) > 0 {
		info.BaseTypes = make([]*TypeInfo, 0, len(baseTypes))
		for _, base := range baseTypes {
			info.BaseTypes = append(info.BaseTypes, buildChild(base))
		}
	}

	// Union/Intersection types - use full info since members are typically leaf types
	// and intrinsic types (string, number, etc.) don't have positions to fetch from
	if len(memberTypes) > 0 {
		info.Types = make([]*TypeInfo, 0, len(memberTypes))
		for _, member := range memberTypes {
			// Use full type info to avoid fetch issues with intrinsic types
			info.Types = append(info.Types, buildChild(member))
		}
	}

	// Properties (full symbols for detailed info)
	if t.Flags()&checker.TypeFlagsObject != 0 {
		props := b.checker.GetPropertiesOfType(t)
		if len(props) > 0 {
			info.Properties = make([]*SymbolInfo, 0, len(props))
			for _, prop := range props {
				info.Properties = append(info.Properties, b.buildSymbolInfo(prop, state, childDepth))
			}
		}
	}

	// Call signatures (full info)
	if len(callSigs) > 0 {
		info.CallSignatures = make([]*SignatureInfo, 0, len(callSigs))
		for i, sig := range callSigs {
			info.CallSignatures = append(info.CallSignatures, buildSigChild(sig, callSigCounts[i]))
		}
	}

	// Construct signatures (full info)
	if len(constructSigs) > 0 {
		info.ConstructSignatures = make([]*SignatureInfo, 0, len(constructSigs))
		for i, sig := range constructSigs {
			info.ConstructSignatures = append(info.ConstructSignatures, buildSigChild(sig, constructSigCounts[i]))
		}
	}

	// Index signatures (full types for detailed info)
	if len(indexInfos) > 0 {
		info.IndexInfos = make([]*IndexInfoType, 0, len(indexInfos))
		for _, ii := range indexInfos {
			indexInfo := &IndexInfoType{
				IsReadonly: ii.IsReadonly(),
			}
			if keyType := ii.KeyType(); keyType != nil {
				indexInfo.KeyType = buildChild(keyType)
			}
			if valueType := ii.ValueType(); valueType != nil {
				indexInfo.ValueType = buildChild(valueType)
			}
			info.IndexInfos = append(info.IndexInfos, indexInfo)
		}
	}

	// Type parameter constraint (full for detailed info)
	if constraint != nil {
		info.Constraint = buildChild(constraint)
	}

	// Target type for type references, type parameters, index types, etc. (full for detailed info)
	// Target() returns the underlying type for generic references like Array<string> -> Array<T>
	if target != nil {
		info.Target = buildChild(target)
	}

	return info
}

// buildLiteralTypeShallow builds TypeInfo for literal types with id (to indicate complete data)
// but without recursing into freshType/regularType to avoid infinite loops
func (b *Builder) buildLiteralTypeShallow(t *checker.Type) *TypeInfo {
	if t == nil {
		return nil
	}
	info := &TypeInfo{
		Id:         uint32(t.Id()),
		Flags:      uint32(t.Flags()),
		FlagNames:  GetTypeFlagNames(t.Flags()),
		TypeString: b.checker.TypeToString(t),
	}

	// Include value for literal types
	if t.Flags()&checker.TypeFlagsLiteral != 0 {
		if literal := t.AsLiteralType(); literal != nil {
			info.Value = literal.Value()
		}
	}

	return info
}
