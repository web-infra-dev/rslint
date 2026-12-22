package typeservice

import (
	"errors"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
)

// publicSymbolFlagsMask strips tsgo-internal SymbolFlags bits (>= 1<<28:
// ConstEnumOnlyModule, ReplaceableByMethod, GlobalLookup) that do not exist
// in TypeScript 6's public SymbolFlags enum.
const publicSymbolFlagsMask = ast.SymbolFlags((1 << 28) - 1)

// publicSymbolFormatFlagsMask strips @internal SymbolFormatFlags bits
// (WriteComputedProps, DoNotIncludeSymbolChain) whose cross-file printer
// invariants are not guaranteed for arbitrary client enclosing nodes.
const publicSymbolFormatFlagsMask = checker.SymbolFormatFlagsWriteTypeParametersOrArguments |
	checker.SymbolFormatFlagsUseOnlyExternalAliasing |
	checker.SymbolFormatFlagsAllowAnyNodeKind |
	checker.SymbolFormatFlagsUseAliasDefinedOutsideCurrentScope

// isTypeReferenceWithTarget reports whether t satisfies tsgo's
// Checker.GetTypeArguments precondition. In tsgo, InterfaceType embeds
// TypeReference with a nil target on non-generic interfaces, so checking
// ObjectFlagsReference alone is insufficient.
func isTypeReferenceWithTarget(t *checker.Type) bool {
	return t != nil &&
		t.Flags()&checker.TypeFlagsObject != 0 &&
		t.ObjectFlags()&checker.ObjectFlagsReference != 0 &&
		t.AsTypeReference() != nil &&
		t.Target() != nil
}

// baseTypesTarget allows tuple targets (including tuple-flagged TypeReferences
// such as an empty tuple literal `[]`, unwrapped to their TupleType target)
// and unwraps non-tuple TypeReferences to verify that the target is a class or
// interface type before calling Checker.GetBaseTypes.
func baseTypesTarget(t *checker.Type) (*checker.Type, bool) {
	if t == nil || t.Flags()&checker.TypeFlagsObject == 0 {
		return nil, false
	}
	if t.ObjectFlags()&checker.ObjectFlagsTuple != 0 {
		if t.AsInterfaceType() == nil && t.AsTypeReference() != nil {
			t = t.Target()
		}
		return t, t != nil && t.ObjectFlags()&checker.ObjectFlagsTuple != 0 && t.AsInterfaceType() != nil
	}
	if t.ObjectFlags()&checker.ObjectFlagsReference != 0 {
		t = t.Target()
		if t == nil || t.Flags()&checker.TypeFlagsObject == 0 {
			return nil, false
		}
	}
	if t.ObjectFlags()&checker.ObjectFlagsTuple != 0 ||
		t.ObjectFlags()&checker.ObjectFlagsClassOrInterface == 0 ||
		t.AsInterfaceType() == nil {
		return nil, false
	}
	sym := t.Symbol()
	if sym == nil || sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) == 0 {
		return nil, false
	}
	return t, true
}

func isMappedObjectType(t *checker.Type) bool {
	return t != nil &&
		t.Flags()&checker.TypeFlagsObject != 0 &&
		t.ObjectFlags()&checker.ObjectFlagsMapped != 0 &&
		t.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsTuple|checker.ObjectFlagsReference) == 0
}

func hasAliasDeclaration(sym *ast.Symbol) bool {
	return sym != nil &&
		sym.Flags()&ast.SymbolFlagsAlias != 0 &&
		slices.ContainsFunc(sym.Declarations(), ast.IsAliasSymbolDeclaration)
}

func canResolveAlias(c *checker.Checker, sym *ast.Symbol) bool {
	return sym != nil &&
		sym.Flags()&ast.SymbolFlagsAlias != 0 &&
		(checker.Checker_hasAliasTarget(c, sym) || slices.ContainsFunc(sym.Declarations(), ast.IsAliasSymbolDeclaration))
}

func canResolveImmediateAlias(c *checker.Checker, sym *ast.Symbol) bool {
	return sym != nil &&
		sym.Flags()&ast.SymbolFlagsAlias != 0 &&
		(checker.Checker_hasImmediateAliasTarget(c, sym) || slices.ContainsFunc(sym.Declarations(), ast.IsAliasSymbolDeclaration))
}

// hasParameterPropertySymbols checks tsgo's precondition for
// Checker.GetSymbolsOfParameterPropertyDeclaration, which panics unless both
// the constructor local symbol and class member symbol exist for name.
func hasParameterPropertySymbols(native *ast.Node, name string) bool {
	if native == nil || native.Parent == nil || native.Parent.Parent == nil ||
		!ast.IsParameterPropertyDeclaration(native, native.Parent) {
		return false
	}
	locals := native.Parent.Locals()
	classSym := native.Parent.Parent.Symbol()
	if locals == nil || classSym == nil {
		return false
	}
	members := classSym.Members()
	if members == nil {
		return false
	}
	paramSym := locals.Get(name)
	propSym := members.Get(name)
	return paramSym != nil && paramSym.Flags()&ast.SymbolFlagsValue != 0 &&
		propSym != nil && propSym.Flags()&ast.SymbolFlagsValue != 0
}

// remapBoundNode resolves an authored JSDoc node to its bound reparsed
// declaration when one exists.
func remapBoundNode(native *ast.Node) *ast.Node {
	if native == nil {
		return nil
	}
	if reparsed := ast.GetReparsedNodeForNode(native); reparsed != nil {
		native = reparsed
	}
	switch native.Kind {
	case ast.KindJSDocPropertyTag, ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag, ast.KindJSDocSignature:
		if bound := boundJSDocDeclaration(native); bound != nil {
			native = bound
		}
	}
	return native
}

// isFunctionLikeOrJSDocSignature matches function-like declarations as well as
// KindJSDocSignature (which tsgo v7.1+ excluded from ast.IsFunctionLikeKind
// while TypeScript 6 still treats it as a signature declaration).
func isFunctionLikeOrJSDocSignature(node *ast.Node) bool {
	return node != nil && (ast.IsFunctionLike(node) || node.Kind == ast.KindJSDocSignature)
}

// canGetSignatureFromDeclaration checks tsgo's invariants for
// Checker.GetSignatureFromDeclaration so unbound JSDoc function-like nodes or
// malformed constructors/accessors cannot nil-deref or pollute declaredTypeLinks[nil].
func canGetSignatureFromDeclaration(decl *ast.Node) bool {
	if !isFunctionLikeOrJSDocSignature(decl) {
		return false
	}
	if decl.Flags&ast.NodeFlagsJSDoc != 0 && decl.Symbol() == nil {
		return false
	}
	for _, param := range decl.Parameters() {
		paramSym := param.Symbol()
		if paramSym == nil {
			return false
		}
		if paramSym.Flags()&ast.SymbolFlagsProperty != 0 && !ast.IsBindingPattern(param.Name()) {
			locals := decl.Locals()
			if locals == nil || locals.Get(paramSym.Name()) == nil {
				return false
			}
		}
	}
	if ast.IsGetAccessorDeclaration(decl) || ast.IsSetAccessorDeclaration(decl) {
		if decl.Symbol() == nil {
			return false
		}
	}
	if ast.IsConstructorDeclaration(decl) {
		if decl.Parent == nil || decl.Parent.Symbol() == nil {
			return false
		}
	} else {
		for _, tp := range decl.TypeParameters() {
			if tp.Symbol() == nil {
				return false
			}
		}
	}
	return true
}

func isUnboundScopeContainer(node *ast.Node) bool {
	if node == nil || node.Symbol() != nil {
		return false
	}
	switch node.Kind {
	case ast.KindModuleDeclaration, ast.KindEnumDeclaration, ast.KindClassDeclaration,
		ast.KindClassExpression, ast.KindInterfaceDeclaration, ast.KindFunctionExpression:
		return true
	}
	return false
}

// isUnboundJSDocNode reports whether a single JSDoc AST node lacks the binder
// symbols that tsgo's checker requires.
func isUnboundJSDocNode(node *ast.Node) bool {
	if node == nil || node.Flags&ast.NodeFlagsJSDoc == 0 {
		return false
	}
	if isUnboundScopeContainer(node) {
		return true
	}
	switch node.Kind {
	case ast.KindTypeParameter:
		return node.Symbol() == nil
	case ast.KindMappedType:
		tp := node.AsMappedTypeNode().TypeParameter
		return tp == nil || tp.Symbol() == nil
	case ast.KindInferType:
		tp := node.AsInferTypeNode().TypeParameter
		return tp == nil || tp.Symbol() == nil
	default:
		if isFunctionLikeOrJSDocSignature(node) && !canGetSignatureFromDeclaration(node) {
			return true
		}
	}
	return false
}

// hasUnboundJSDocContext reports whether querying a JSDoc node would reach an
// unbound JSDoc container, type parameter, signature, or `this` container in
// tsgo's checker or name resolver. For non-JSDoc nodes this returns false in
// one flag check.
func hasUnboundJSDocContext(node *ast.Node) bool {
	if node == nil || node.Flags&ast.NodeFlagsJSDoc == 0 {
		return false
	}
	// Walk up JSDoc ancestors: tsgo resolves names, outer type parameters,
	// parameter contextual types, and `this` against enclosing containers.
	inParamInitializer := false
	for cur := node; cur != nil && cur.Flags&ast.NodeFlagsJSDoc != 0; cur = cur.Parent {
		if isUnboundScopeContainer(cur) {
			return true
		}
		switch cur.Kind {
		case ast.KindTypeParameter:
			if cur.Symbol() == nil {
				return true
			}
		case ast.KindMappedType:
			if tp := cur.AsMappedTypeNode().TypeParameter; tp == nil || tp.Symbol() == nil {
				return true
			}
		case ast.KindInferType:
			if tp := cur.AsInferTypeNode().TypeParameter; tp == nil || tp.Symbol() == nil {
				return true
			}
		case ast.KindParameter:
			if cur.Initializer() != nil && cur.Initializer() == node || inParamInitializer {
				inParamInitializer = true
				if cur.Symbol() == nil {
					return true
				}
			}
			// Check whether node is inside cur.Initializer().
			if init := cur.Initializer(); init != nil && init.Pos() <= node.Pos() && node.End() <= init.End() {
				inParamInitializer = true
				if cur.Symbol() == nil {
					return true
				}
			}
		case ast.KindFunctionType, ast.KindConstructorType:
			// Checker.getThisContainer skips FunctionType/ConstructorType, so only
			// treat them as an unbound ancestor when they have unbound type
			// parameters or enclose a parameter initializer (or when cur == node).
			if cur == node && !canGetSignatureFromDeclaration(cur) {
				return true
			}
			for _, tp := range cur.TypeParameters() {
				if tp.Symbol() == nil {
					return true
				}
			}
			if inParamInitializer && !canGetSignatureFromDeclaration(cur) {
				return true
			}
		default:
			if isFunctionLikeOrJSDocSignature(cur) && !canGetSignatureFromDeclaration(cur) {
				return true
			}
		}
	}
	// Check `this` / `typeof this` against tsgo's actual getThisContainer rules.
	if node.Kind == ast.KindThisKeyword || node.Kind == ast.KindThisType ||
		node.Kind == ast.KindTypeQuery || ast.IsThisInTypeQuery(node) {
		if container := ast.GetThisContainer(node, false, false); container != nil &&
			ast.IsFunctionLike(container) && !canGetSignatureFromDeclaration(container) {
			return true
		}
	}
	return containsUnboundJSDocDescendant(node)
}

func containsUnboundJSDocDescendant(node *ast.Node) bool {
	if isUnboundJSDocNode(node) {
		return true
	}
	found := false
	node.ForEachChild(func(child *ast.Node) bool {
		if child.Flags&ast.NodeFlagsJSDoc != 0 && containsUnboundJSDocDescendant(child) {
			found = true
			return true
		}
		return false
	})
	return found
}

// isDefaultClauseExpressionToken reports whether native is an ephemeral token
// attached directly to a DefaultClause where ast.IsInExpressionContext would
// call DefaultClause.Expression() and panic.
func isDefaultClauseExpressionToken(native *ast.Node) bool {
	if native == nil || native.Parent == nil || native.Parent.Kind != ast.KindDefaultClause {
		return false
	}
	switch native.Kind {
	case ast.KindIdentifier, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindThisKeyword:
		return true
	}
	return false
}

// isSafeSymbolLocation guards known tsgo Checker.GetSymbolAtLocation panics on
// special/unbound AST nodes (phase-import meta-properties such as import.defer
// and import.source, unbound import/export specifier property names, `this` in
// unbound JSDoc functions, top-level ephemeral string literals, unbound
// ExportAssignment keywords, and DefaultClause tokens).
// Callers should pass an already-remapped node when available.
func isSafeSymbolLocation(target *ast.Node) bool {
	if target == nil || isDefaultClauseExpressionToken(target) || hasUnboundJSDocContext(target) {
		return false
	}
	switch target.Kind {
	case ast.KindMetaProperty:
		if target.AsMetaProperty().Name() != nil && ast.IsImportPhaseMetaProperty(target) &&
			target.Parent != nil && ast.IsCallExpression(target.Parent) &&
			target.Parent.Expression() == target {
			return false
		}
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		if target.Parent == nil || target.Parent.Parent == nil {
			return false
		}
	case ast.KindExportKeyword:
		if target.Parent != nil && ast.IsExportAssignment(target.Parent) && target.Parent.Symbol() == nil {
			return false
		}
	case ast.KindConstructorKeyword:
		if target.Parent != nil && target.Parent.Kind == ast.KindConstructor && target.Parent.Parent == nil {
			return false
		}
	}
	if target.Parent != nil && ast.IsImportOrExportSpecifier(target.Parent) && target.Parent.PropertyName() == target {
		if !hasAliasDeclaration(target.Parent.Symbol()) {
			return false
		}
	}
	if target.Kind == ast.KindThisKeyword || ast.IsThisInTypeQuery(target) {
		if container := ast.GetThisContainer(target, false, false); container != nil &&
			ast.IsFunctionLike(container) && !canGetSignatureFromDeclaration(container) {
			return false
		}
	}
	return true
}

// validateConstantValueNode enforces TypeScript's GetConstantValue contract:
// JsxOpeningElement returns a catchable error (matching TS's throw without
// poisoning), enum/property/element accesses are evaluated, and all other nodes
// return an empty constant without polluting c.typeNodeLinks.
func validateConstantValueNode(native *ast.Node) (evaluate bool, err error) {
	if native == nil {
		return false, nil
	}
	if native.Kind == ast.KindJsxOpeningElement {
		return false, errors.New("cannot get constant value of JsxOpeningElement")
	}
	switch native.Kind {
	case ast.KindEnumMember, ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if hasUnboundJSDocContext(remapBoundNode(native)) {
			return false, nil
		}
		return true, nil
	default:
		return false, nil
	}
}

// parseBigIntLiteral validates base-10 digits and normalizes into tsgo's
// canonical PseudoBigInt representation (where 0n uses Base10Value == "").
func parseBigIntLiteral(negative bool, base10 string) (jsnum.PseudoBigInt, error) {
	for i := range len(base10) {
		if base10[i] < '0' || base10[i] > '9' {
			return jsnum.PseudoBigInt{}, errors.New("invalid bigint literal value")
		}
	}
	return jsnum.NewPseudoBigInt(base10, negative), nil
}
