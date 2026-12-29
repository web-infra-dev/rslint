package inspector

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

// BuildShallowSignatureInfo builds minimal SignatureInfo for nested signatures
func (b *Builder) BuildShallowSignatureInfo(sig *checker.Signature) *SignatureInfo {
	if sig == nil {
		return nil
	}

	// Get flags
	flags := sig.Flags()

	info := &SignatureInfo{
		Flags:     uint32(flags),
		FlagNames: GetSignatureFlagNames(flags),
	}

	// Calculate min argument count
	params := checker.Signature_parameters(sig)
	minArgCount := 0
	for i, param := range params {
		isRest := flags&checker.SignatureFlagsHasRestParameter != 0 && i == len(params)-1
		isOptional := param.Flags()&ast.SymbolFlagsOptional != 0
		if !isRest && !isOptional {
			minArgCount++
		}
	}
	info.MinArgumentCount = minArgCount

	// Get position from declaration for on-demand fetch
	if decl := checker.Signature_declaration(sig); decl != nil {
		if name := decl.Name(); name != nil {
			info.Pos = b.GetTokenPos(name.AsNode())
		} else {
			info.Pos = b.GetTokenPos(decl)
		}
		// Check if declaration is from external file
		declFile := ast.GetSourceFileOfNode(decl)
		if declFile != nil && declFile != b.sourceFile {
			info.FileName = declFile.FileName().AsString()
		}
	}

	return info
}

func countDirectSignatureTypeVisits(typeParams []*checker.Type, returnType *checker.Type, pred *checker.TypePredicate, state *inspectState, childDepth int) int {
	if childDepth <= 0 {
		return 0
	}
	count := 0
	for _, tp := range typeParams {
		if state.canVisitType(tp, childDepth) {
			count++
		}
	}
	if state.canVisitType(returnType, childDepth) {
		count++
	}
	if pred != nil && state.canVisitType(pred.Type(), childDepth) {
		count++
	}
	return count
}

func (b *Builder) signatureDirectTypeVisitCount(sig *checker.Signature, state *inspectState, sigDepth int) int {
	if sig == nil || sigDepth <= 1 {
		return 0
	}
	if _, seen := state.signatures[sig]; seen {
		return 0
	}
	return countDirectSignatureTypeVisits(
		sig.TypeParameters(),
		b.checker.GetReturnTypeOfSignature(sig),
		b.checker.GetTypePredicateOfSignature(sig),
		state,
		sigDepth-1,
	)
}

// BuildSignatureInfo builds SignatureInfo from a Signature
func (b *Builder) BuildSignatureInfo(sig *checker.Signature) *SignatureInfo {
	return b.buildSignatureInfo(sig, &inspectState{}, maxInspectDepth)
}

func (b *Builder) buildSignatureInfo(sig *checker.Signature, state *inspectState, depth int) *SignatureInfo {
	if sig == nil {
		return nil
	}
	if depth <= 0 {
		return b.BuildShallowSignatureInfo(sig)
	}
	if _, seen := state.signatures[sig]; seen {
		return b.BuildShallowSignatureInfo(sig)
	}
	if state.signatures == nil {
		state.signatures = make(map[*checker.Signature]struct{})
	}
	state.signatures[sig] = struct{}{}
	defer delete(state.signatures, sig)

	// Get flags
	flags := sig.Flags()

	// Get parameters
	params := checker.Signature_parameters(sig)

	// Calculate minimum argument count from parameters
	// Count required parameters (non-optional, non-rest)
	minArgCount := 0
	for i, param := range params {
		isRest := flags&checker.SignatureFlagsHasRestParameter != 0 && i == len(params)-1
		isOptional := param.Flags()&ast.SymbolFlagsOptional != 0
		if !isRest && !isOptional {
			minArgCount++
		}
	}

	info := &SignatureInfo{
		Flags:            uint32(flags),
		FlagNames:        GetSignatureFlagNames(flags),
		MinArgumentCount: minArgCount,
	}

	// Position for on-demand fetch
	if decl := checker.Signature_declaration(sig); decl != nil {
		if name := decl.Name(); name != nil {
			info.Pos = b.GetTokenPos(name.AsNode())
		} else {
			info.Pos = b.GetTokenPos(decl)
		}
		// Check if declaration is from external file
		declFile := ast.GetSourceFileOfNode(decl)
		if declFile != nil && declFile != b.sourceFile {
			info.FileName = declFile.FileName().AsString()
		}
	}

	childDepth := depth - 1

	// Parameters as symbols (full for detailed info)
	if len(params) > 0 {
		info.Parameters = make([]*SymbolInfo, 0, len(params))
		for _, param := range params {
			info.Parameters = append(info.Parameters, b.buildSymbolInfo(param, state, childDepth))
		}
	}

	// This parameter as symbol (full for detailed info)
	if thisSym := sig.ThisParameter(); thisSym != nil {
		info.ThisParameter = b.buildSymbolInfo(thisSym, state, childDepth)
	}

	typeParams := sig.TypeParameters()
	returnType := b.checker.GetReturnTypeOfSignature(sig)
	pred := b.checker.GetTypePredicateOfSignature(sig)

	directCount := countDirectSignatureTypeVisits(typeParams, returnType, pred, state, childDepth)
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

	// Type parameters as full types
	if len(typeParams) > 0 {
		info.TypeParameters = make([]*TypeInfo, 0, len(typeParams))
		for _, tp := range typeParams {
			info.TypeParameters = append(info.TypeParameters, buildChild(tp))
		}
	}

	// Return type (full type info)
	if returnType != nil {
		info.ReturnType = buildChild(returnType)
	}

	// Type predicate (with full type)
	if pred != nil {
		info.TypePredicate = b.buildTypePredicateInfo(pred, buildChild)
	}

	// Declaration (shallow node info for lazy loading)
	if decl := checker.Signature_declaration(sig); decl != nil {
		info.Declaration = b.BuildShallowNodeInfo(decl)
	}

	return info
}

// buildTypePredicateInfo builds TypePredicateInfo with full type info
func (b *Builder) buildTypePredicateInfo(pred *checker.TypePredicate, buildChild func(*checker.Type) *TypeInfo) *TypePredicateInfo {
	if pred == nil {
		return nil
	}

	// Get kind and convert to string with checker. prefix
	kind := pred.Kind()
	var kindName string
	switch kind {
	case checker.TypePredicateKindThis:
		kindName = "checker.TypePredicateKindThis"
	case checker.TypePredicateKindIdentifier:
		kindName = "checker.TypePredicateKindIdentifier"
	case checker.TypePredicateKindAssertsThis:
		kindName = "checker.TypePredicateKindAssertsThis"
	case checker.TypePredicateKindAssertsIdentifier:
		kindName = "checker.TypePredicateKindAssertsIdentifier"
	default:
		kindName = "Unknown"
	}

	info := &TypePredicateInfo{
		Kind:           int(kind),
		KindName:       kindName,
		ParameterName:  pred.ParameterName(),
		ParameterIndex: int(pred.ParameterIndex()),
	}

	// Predicate type (full)
	if t := pred.Type(); t != nil {
		info.Type = buildChild(t)
	}

	return info
}
