package prefer_spread

import (
	"math"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

type receiverArrayState uint8

const (
	arrayStateUnknown receiverArrayState = iota
	arrayStateArray
	arrayStateNotArray
)

const maxArrayLength = (1 << 32) - 1

var numberTypeOptions = unicornutil.TypeClassifierOptions{
	IsTargetType: func(t *checker.Type) bool {
		return utils.IsTypeFlagSet(t, checker.TypeFlagsNumberLike)
	},
	IsTargetTypeAnnotation: func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if n.Kind == ast.KindNumberKeyword {
			return true
		}
		return n.Kind == ast.KindLiteralType && n.AsLiteralTypeNode().Literal.Kind == ast.KindNumericLiteral
	},
}

func hasTypeInfo(ctx rule.RuleContext) bool {
	return ctx.TypeChecker != nil && !ast.IsSourceFileJS(ctx.SourceFile)
}

func unwrapChainAndTS(node *ast.Node) *ast.Node {
	return unicornutil.UnwrapIteratorExpression(node)
}

func isKnownNonArrayTypeName(name string) bool {
	switch name {
	case "ApolloLink", "Buffer", "ArrayBuffer", "SharedArrayBuffer":
		return true
	default:
		return unicornutil.IsTypedArrayName(name)
	}
}

func isTypedArrayOrBufferConstructorName(name string) bool {
	return name == "ArrayBuffer" || name == "SharedArrayBuffer" || unicornutil.IsTypedArrayName(name)
}

func isNonIterableConstructorName(name string) bool {
	return name == "ArrayBuffer" || name == "SharedArrayBuffer" || name == "DataView"
}

func isNonArrayFactoryName(name string) bool {
	switch name {
	case "String", "Number", "Boolean", "BigInt", "RegExp":
		return true
	}
	return false
}

func isGlobalObjectName(name string) bool {
	switch name {
	case "globalThis", "window", "self", "global":
		return true
	}
	return false
}

func isGlobalIdentifierNamed(ctx rule.RuleContext, node *ast.Node, name string) bool {
	node = utils.ESTreeRuntimeExpression(node)
	return node != nil && ast.IsIdentifier(node) && node.Text() == name && unicornutil.IsGlobalReference(ctx, node)
}

func isGlobalMemberNamed(ctx rule.RuleContext, node *ast.Node, objectName, propertyName string) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		pa := node.AsPropertyAccessExpression()
		return isGlobalIdentifierNamed(ctx, pa.Expression, objectName) &&
			pa.Name() != nil && ast.IsIdentifier(pa.Name()) && pa.Name().Text() == propertyName
	case ast.KindElementAccessExpression:
		ea := node.AsElementAccessExpression()
		if !isGlobalIdentifierNamed(ctx, ea.Expression, objectName) {
			return false
		}
		val, ok := rulectx.For(ctx).EvalValueIfNoSideEffects(ea.ArgumentExpression)
		str, isStr := val.(string)
		return ok && isStr && str == propertyName
	default:
		return false
	}
}

func isGlobalArrayReference(ctx rule.RuleContext, node *ast.Node) bool {
	return isGlobalIdentifierNamed(ctx, node, "Array") ||
		isGlobalMemberNamed(ctx, node, "global", "Array") ||
		isGlobalMemberNamed(ctx, node, "globalThis", "Array")
}

func isArrayConstructorCall(ctx rule.RuleContext, node *ast.Node) bool {
	node = unwrapChainAndTS(node)
	if node == nil {
		return false
	}
	if ast.IsCallExpression(node) || ast.IsNewExpression(node) {
		return isGlobalArrayReference(ctx, node.Expression())
	}
	return false
}

func isArrayConstructorWithOneArgument(ctx rule.RuleContext, node *ast.Node) bool {
	node = unwrapChainAndTS(node)
	if node == nil {
		return false
	}
	if (ast.IsCallExpression(node) || ast.IsNewExpression(node)) &&
		len(node.Arguments()) == 1 &&
		isGlobalArrayReference(ctx, node.Expression()) {
		return true
	}
	return false
}

func isTypedArrayConstruction(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsCallExpression(node) && !ast.IsOptionalChainRoot(node) {
		callee := utils.ESTreeCallCallee(node.Expression())
		if callee != nil && ast.IsPropertyAccessExpression(callee) && !ast.IsOptionalChainRoot(callee) {
			pa := callee.AsPropertyAccessExpression()
			obj := utils.ESTreeRuntimeExpression(pa.Expression)
			prop := pa.Name()
			if obj != nil && ast.IsIdentifier(obj) && isTypedArrayOrBufferConstructorName(obj.Text()) &&
				prop != nil && ast.IsIdentifier(prop) && (prop.Text() == "from" || prop.Text() == "of") {
				return true
			}
		}
		return false
	}
	if ast.IsNewExpression(node) {
		callee := utils.ESTreeRuntimeExpression(node.Expression())
		return callee != nil && ast.IsIdentifier(callee) && isTypedArrayOrBufferConstructorName(callee.Text())
	}
	return false
}

func isNonIterableConstruction(node *ast.Node) bool {
	if node == nil || !ast.IsNewExpression(node) {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(node.Expression())
	return callee != nil && ast.IsIdentifier(callee) && isNonIterableConstructorName(callee.Text())
}

// getConstVariableInitializer resolves a single level of a plain unshadowed
// local `const` binding initializer, mirroring Unicorn's getConstVariableInitializer.
func getConstVariableInitializer(ctx rule.RuleContext, node *ast.Node) *ast.Node {
	if node == nil || !ast.IsIdentifier(node) || ctx.Refs == nil {
		return nil
	}
	sym := ctx.Refs.ResolveInFile(node)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil
	}
	decl := sym.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration {
		return nil
	}
	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Name() == nil || !ast.IsIdentifier(vd.Name()) || vd.Initializer == nil {
		return nil
	}
	if utils.GetVarDeclListKind(decl.Parent) != "const" {
		return nil
	}
	return vd.Initializer
}

func shouldSkipArrayFromSource(ctx rule.RuleContext, node *ast.Node) bool {
	expr := unwrapChainAndTS(node)
	source := expr
	if init := getConstVariableInitializer(ctx, expr); init != nil {
		source = unwrapChainAndTS(init)
	}
	if source == nil {
		return false
	}
	if source.Kind == ast.KindObjectLiteralExpression ||
		(utils.IsESTreeLiteralKind(source.Kind) && source.Kind != ast.KindStringLiteral) ||
		isNonIterableConstruction(source) {
		return true
	}
	return isNonIterableArrayLike(ctx, node)
}

func isNonIterableArrayLike(ctx rule.RuleContext, node *ast.Node) bool {
	if hasTypeInfo(ctx) {
		t := ctx.TypeChecker.GetTypeAtLocation(node)
		if t != nil {
			return typeHasNonIterableArrayLikeMember(ctx.TypeChecker, t, nil)
		}
	}

	if ast.IsSourceFileJS(ctx.SourceFile) {
		return false
	}

	var typeNode *ast.Node
	if assertion := firstTypeScriptTypeAssertion(node); assertion != nil {
		typeNode = assertion.Type()
	} else if expr := unwrapChainAndTS(node); expr != nil && ast.IsIdentifier(expr) && ctx.Refs != nil {
		if sym := ctx.Refs.ResolveInFile(expr); sym != nil {
			for _, decl := range sym.Declarations() {
				if decl != nil && (decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindParameter) {
					if ann := utils.ESTreeType(decl); ann != nil {
						typeNode = ann
						break
					}
				}
			}
		}
	}
	return typeAnnotationHasArrayLike(typeNode)
}

func typeHasNonIterableArrayLikeMember(chk *checker.Checker, t *checker.Type, visiting map[*checker.Type]bool) bool {
	if t == nil {
		return false
	}
	if utils.IsUnionType(t) {
		for _, part := range utils.UnionTypeParts(t) {
			if typeHasNonIterableArrayLikeMember(chk, part, visiting) {
				return true
			}
		}
		return false
	}
	if utils.IsTypeParameter(t) {
		constraint := checker.Checker_getBaseConstraintOfType(chk, t)
		if constraint == nil || constraint == t {
			return false
		}
		if visiting == nil {
			visiting = map[*checker.Type]bool{}
		}
		if visiting[t] {
			return false
		}
		visiting[t] = true
		defer delete(visiting, t)
		return typeHasNonIterableArrayLikeMember(chk, constraint, visiting)
	}
	if checker.Checker_getIndexTypeOfType(chk, t, checker.Checker_numberType(chk)) == nil ||
		checker.Checker_getPropertyOfType(chk, t, "length") == nil {
		return false
	}
	iterProp := utils.GetWellKnownSymbolPropertyOfType(t, "iterator", chk)
	if iterProp == nil || iterProp.Flags()&ast.SymbolFlagsOptional != 0 {
		return true
	}
	propType := checker.Checker_getTypeOfSymbol(chk, iterProp)
	return propType == nil || len(utils.GetCallSignatures(chk, propType)) == 0
}

func firstTypeScriptTypeAssertion(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.Expression()
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if utils.IsJSDocTypeCastWrapper(node) {
				node = node.Expression()
				continue
			}
			return node
		case ast.KindSatisfiesExpression, ast.KindNonNullExpression, ast.KindExpressionWithTypeArguments:
			node = node.Expression()
		default:
			return nil
		}
	}
	return nil
}

func typeAnnotationHasArrayLike(typeNode *ast.Node) bool {
	if typeNode == nil {
		return false
	}
	typeNode = ast.SkipTypeParentheses(typeNode)
	if typeNode.Kind == ast.KindUnionType {
		for _, part := range typeNode.AsUnionTypeNode().Types.Nodes {
			if typeAnnotationHasArrayLike(part) {
				return true
			}
		}
		return false
	}
	if typeNode.Kind != ast.KindTypeReference {
		return false
	}
	typeName := typeNode.AsTypeReferenceNode().TypeName
	return typeName != nil && ast.IsIdentifier(typeName) && typeName.Text() == "ArrayLike"
}

func isArrayRange(ctx rule.RuleContext, node *ast.Node) bool {
	expr := unwrapChainAndTS(node)
	zero := 0
	keysCall, ok := unicornutil.MatchDotMethodCall(expr, unicornutil.DotMethodCallOptions{
		Method:          "keys",
		ArgumentsLength: &zero,
	})
	if !ok {
		return false
	}
	receiver := unwrapChainAndTS(keysCall.Object)
	if receiver == nil || (!ast.IsCallExpression(receiver) && !ast.IsNewExpression(receiver)) {
		return false
	}
	if ast.IsCallExpression(receiver) && ast.IsOptionalChainRoot(receiver) {
		return false
	}
	args := receiver.Arguments()
	if len(args) != 1 || args[0].Kind == ast.KindSpreadElement {
		return false
	}
	if !isGlobalIdentifierNamed(ctx, receiver.Expression(), "Array") {
		return false
	}
	return !hasInvalidStaticArrayLength(ctx, args[0])
}

func hasInvalidStaticArrayLength(ctx rule.RuleContext, lengthNode *ast.Node) bool {
	eval := rulectx.For(ctx)
	if val, ok := eval.EvalValueIfNoSideEffects(lengthNode); ok {
		num, isNum := staticeval.StaticNumberValue(val)
		return !isNum || math.IsNaN(num) || math.IsInf(num, 0) || math.Trunc(num) != num || num < 0 || num > maxArrayLength
	}
	return isKnownNonNumber(ctx, lengthNode) || eval.HasPotentiallyMutableMemberAccess(lengthNode)
}

func isKnownNonNumber(ctx rule.RuleContext, node *ast.Node) bool {
	if hasTypeInfo(ctx) {
		t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node)
		if class := unicornutil.ClassifyType(ctx, t, numberTypeOptions); class != unicornutil.TypeUnknown {
			return class == unicornutil.TypeNonTarget
		}
	}
	if !ast.IsSourceFileJS(ctx.SourceFile) {
		if ann := firstDirectTypeAnnotation(ctx, node); ann != nil {
			if class := unicornutil.ClassifyTypeAnnotation(ctx, ann, numberTypeOptions); class != unicornutil.TypeUnknown {
				return class == unicornutil.TypeNonTarget
			}
		}
	}
	unwrapped := unwrapChainAndTS(node)
	if unwrapped == nil {
		return false
	}
	switch unwrapped.Kind {
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
		ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindClassExpression,
		ast.KindTemplateExpression, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindStringLiteral, ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindNewExpression:
		return true
	}
	return false
}

func firstDirectTypeAnnotation(ctx rule.RuleContext, node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
			if utils.IsJSDocTypeCastWrapper(node) {
				node = node.Expression()
				continue
			}
			return node.Type()
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindExpressionWithTypeArguments:
			node = node.Expression()
		default:
			goto done
		}
	}
done:
	if node != nil && ast.IsIdentifier(node) && ctx.Refs != nil {
		if sym := ctx.Refs.ResolveInFile(node); sym != nil {
			for _, decl := range sym.Declarations() {
				if decl != nil && (decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindParameter) {
					if ann := utils.ESTreeType(decl); ann != nil {
						return ann
					}
				}
			}
		}
	}
	return nil
}

func (s *ruleState) getReceiverArrayState(node *ast.Node) receiverArrayState {
	ctx := s.ctx
	runtimeNode := utils.ESTreeRuntimeExpression(node)
	if runtimeNode == nil {
		return arrayStateUnknown
	}
	// `super` cannot be used as a spread operand, even when its type is an array.
	if runtimeNode.Kind == ast.KindSuperKeyword {
		return arrayStateNotArray
	}

	if hasTypeInfo(ctx) {
		if t := ctx.TypeChecker.GetTypeAtLocation(node); t != nil {
			if state := getTypeArrayState(ctx, t, nil); state != arrayStateUnknown {
				return state
			}
		}
	}

	if !ast.IsSourceFileJS(ctx.SourceFile) {
		if state := getReceiverAnnotationArrayState(ctx, node); state != arrayStateUnknown {
			return state
		}
	}

	return s.getSyntacticReceiverArrayState(unwrapChainAndTS(node))
}

func getTypeArrayState(ctx rule.RuleContext, t *checker.Type, visiting map[*checker.Type]bool) receiverArrayState {
	if t == nil || utils.IsTypeAnyType(t) || utils.IsTypeUnknownType(t) || utils.IsIntrinsicErrorType(t) {
		return arrayStateUnknown
	}
	if utils.IsUnionType(t) {
		allArray := true
		anyArray := false
		for _, part := range utils.UnionTypeParts(t) {
			state := getTypeArrayState(ctx, part, visiting)
			if state == arrayStateUnknown {
				return arrayStateUnknown
			}
			if state == arrayStateArray {
				anyArray = true
			} else {
				allArray = false
			}
		}
		if allArray {
			return arrayStateArray
		}
		if anyArray {
			return arrayStateUnknown
		}
		return arrayStateNotArray
	}
	// Checked before the base constraint so an unconstrained type parameter
	// inside `T & { ... }` does not look like a non-array.
	if utils.IsIntersectionType(t) {
		anyUnknown := false
		for _, part := range utils.IntersectionTypeParts(t) {
			state := getTypeArrayState(ctx, part, visiting)
			if state == arrayStateArray {
				return arrayStateArray
			}
			if state == arrayStateUnknown {
				anyUnknown = true
			}
		}
		if anyUnknown {
			return arrayStateUnknown
		}
		return arrayStateNotArray
	}

	chk := ctx.TypeChecker
	if constraint := checker.Checker_getBaseConstraintOfType(chk, t); constraint != nil && constraint != t {
		if visiting == nil {
			visiting = map[*checker.Type]bool{}
		}
		if !visiting[t] {
			visiting[t] = true
			defer delete(visiting, t)
			return getTypeArrayState(ctx, constraint, visiting)
		}
	}

	if utils.IsTypeParameter(t) {
		return arrayStateUnknown
	}
	if checker.Checker_isArrayOrTupleType(chk, t) {
		return arrayStateArray
	}

	sym := typeSymbol(t)
	if sym != nil && (sym.Name() == "Array" || sym.Name() == "ReadonlyArray") &&
		typeutil.IsSymbolFromDefaultLibrary(lintprogram.FromContext(&ctx), sym) {
		return arrayStateArray
	}
	return arrayStateNotArray
}

func typeSymbol(t *checker.Type) *ast.Symbol {
	if sym := checker.Type_symbol(t); sym != nil {
		return sym
	}
	if alias := checker.Type_alias(t); alias != nil {
		return alias.Symbol()
	}
	return nil
}

func getReceiverAnnotationArrayState(ctx rule.RuleContext, node *ast.Node) receiverArrayState {
	for node != nil {
		switch node.Kind {
		case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
			if !utils.IsJSDocTypeCastWrapper(node) {
				if state := getTypeAnnotationArrayState(ctx, node.Type(), nil); state != arrayStateUnknown {
					return state
				}
			}
			node = node.Expression()
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindExpressionWithTypeArguments:
			node = node.Expression()
		default:
			goto done
		}
	}
done:
	if node == nil || !ast.IsIdentifier(node) || ctx.Refs == nil {
		return arrayStateUnknown
	}
	sym := ctx.Refs.ResolveInFile(node)
	if sym == nil {
		return arrayStateUnknown
	}
	for _, decl := range sym.Declarations() {
		if decl == nil || (decl.Kind != ast.KindVariableDeclaration && decl.Kind != ast.KindParameter) {
			continue
		}
		if state := getTypeAnnotationArrayState(ctx, utils.ESTreeType(decl), nil); state != arrayStateUnknown {
			return state
		}
	}
	return arrayStateUnknown
}

func getTypeAnnotationArrayState(ctx rule.RuleContext, node *ast.Node, visiting map[*ast.Symbol]bool) receiverArrayState {
	if node == nil {
		return arrayStateUnknown
	}
	node = ast.SkipTypeParentheses(node)
	if node == nil {
		return arrayStateUnknown
	}

	switch node.Kind {
	case ast.KindAnyKeyword, ast.KindUnknownKeyword:
		return arrayStateUnknown
	case ast.KindArrayType, ast.KindTupleType:
		return arrayStateArray
	case ast.KindTypeOperator:
		op := node.AsTypeOperatorNode()
		if op.Operator == ast.KindReadonlyKeyword {
			return getTypeAnnotationArrayState(ctx, op.Type, visiting)
		}
		return arrayStateNotArray
	case ast.KindTypeReference:
		return getTypeReferenceArrayState(ctx, node.AsTypeReferenceNode(), visiting)
	case ast.KindImportType:
		qualifier := node.AsImportTypeNode().Qualifier
		if qualifier != nil && isKnownNonArrayTypeName(rightmostEntityName(qualifier)) {
			return arrayStateNotArray
		}
		return arrayStateUnknown
	case ast.KindUnionType:
		allArray := true
		anyArray := false
		for _, part := range node.AsUnionTypeNode().Types.Nodes {
			state := getTypeAnnotationArrayState(ctx, part, visiting)
			if state == arrayStateUnknown {
				return arrayStateUnknown
			}
			if state == arrayStateArray {
				anyArray = true
			} else {
				allArray = false
			}
		}
		if allArray {
			return arrayStateArray
		}
		if anyArray {
			return arrayStateUnknown
		}
		return arrayStateNotArray
	case ast.KindIntersectionType:
		anyUnknown := false
		for _, part := range node.AsIntersectionTypeNode().Types.Nodes {
			state := getTypeAnnotationArrayState(ctx, part, visiting)
			if state == arrayStateArray {
				return arrayStateArray
			}
			if state == arrayStateUnknown {
				anyUnknown = true
			}
		}
		if anyUnknown {
			return arrayStateUnknown
		}
		return arrayStateNotArray
	case ast.KindNeverKeyword, ast.KindVoidKeyword, ast.KindNullKeyword, ast.KindUndefinedKeyword,
		ast.KindStringKeyword, ast.KindNumberKeyword, ast.KindBooleanKeyword, ast.KindBigIntKeyword,
		ast.KindSymbolKeyword, ast.KindObjectKeyword, ast.KindTypeLiteral,
		ast.KindFunctionType, ast.KindConstructorType, ast.KindLiteralType:
		return arrayStateNotArray
	default:
		return arrayStateUnknown
	}
}

func rightmostEntityName(node *ast.Node) string {
	for node != nil && node.Kind == ast.KindQualifiedName {
		node = node.AsQualifiedName().Right
	}
	if node != nil && ast.IsIdentifier(node) {
		return node.Text()
	}
	return ""
}

func leftmostEntityNode(node *ast.Node) *ast.Node {
	for node != nil && node.Kind == ast.KindQualifiedName {
		node = node.AsQualifiedName().Left
	}
	return node
}

func getTypeReferenceArrayState(ctx rule.RuleContext, ref *ast.TypeReferenceNode, visiting map[*ast.Symbol]bool) receiverArrayState {
	typeName := ref.TypeName
	if typeName == nil {
		return arrayStateUnknown
	}
	if typeName.Kind == ast.KindQualifiedName {
		if !isKnownNonArrayTypeName(rightmostEntityName(typeName)) || ctx.Refs == nil {
			return arrayStateUnknown
		}
		root := leftmostEntityNode(typeName)
		if root == nil || !ast.IsIdentifier(root) {
			return arrayStateUnknown
		}
		sym := ctx.Refs.ResolveInFileWithMeaning(root, ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias)
		if sym == nil {
			return arrayStateUnknown
		}
		for _, decl := range sym.Declarations() {
			if decl != nil && decl.Kind == ast.KindNamespaceImport {
				return arrayStateNotArray
			}
		}
		return arrayStateUnknown
	}

	if !ast.IsIdentifier(typeName) {
		return arrayStateUnknown
	}
	name := typeName.Text()
	if name == "Array" || name == "ReadonlyArray" {
		return arrayStateArray
	}

	var sym *ast.Symbol
	if ctx.Refs != nil {
		sym = ctx.Refs.ResolveInFileWithMeaning(typeName, ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias)
	}
	if sym == nil {
		if isKnownNonArrayTypeName(name) {
			return arrayStateNotArray
		}
		return arrayStateUnknown
	}
	if visiting[sym] {
		return arrayStateUnknown
	}
	if visiting == nil {
		visiting = map[*ast.Symbol]bool{}
	}
	visiting[sym] = true
	defer delete(visiting, sym)

	for _, decl := range sym.Declarations() {
		if decl == nil || utils.IsJSDocSyntaxNode(decl) {
			continue
		}
		switch decl.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindInterfaceDeclaration:
			return arrayStateNotArray
		case ast.KindTypeAliasDeclaration:
			return getTypeAnnotationArrayState(ctx, decl.AsTypeAliasDeclaration().Type, visiting)
		case ast.KindTypeParameter:
			if constraint := decl.AsTypeParameterDeclaration().Constraint; constraint != nil {
				return getTypeAnnotationArrayState(ctx, constraint, visiting)
			}
			return arrayStateUnknown
		case ast.KindImportSpecifier:
			importedName := name
			if propName := decl.PropertyName(); propName != nil && ast.IsIdentifier(propName) {
				importedName = propName.Text()
			}
			if isKnownNonArrayTypeName(importedName) {
				return arrayStateNotArray
			}
			return arrayStateUnknown
		case ast.KindImportClause, ast.KindNamespaceImport:
			if isKnownNonArrayTypeName(name) {
				return arrayStateNotArray
			}
			return arrayStateUnknown
		default:
			return arrayStateUnknown
		}
	}
	if isKnownNonArrayTypeName(name) {
		return arrayStateNotArray
	}
	return arrayStateUnknown
}

func (s *ruleState) getSyntacticReceiverArrayState(node *ast.Node) receiverArrayState {
	ctx := s.ctx
	if node == nil {
		return arrayStateUnknown
	}
	if node.Kind == ast.KindArrayLiteralExpression || isArrayConstructorCall(ctx, node) {
		return arrayStateArray
	}

	// Fast path for identifier receivers: resolve the local symbol at most once
	// instead of repeatedly invoking RefStore + staticeval on parameters or
	// globals that can never fold to a static value.
	if node.Kind == ast.KindIdentifier {
		if isClassName(node) {
			return arrayStateNotArray
		}
		var sym *ast.Symbol
		if ctx.Refs != nil {
			sym = ctx.Refs.ResolveInFile(node)
		}
		if sym == nil {
			switch node.Text() {
			case "undefined", "Infinity", "NaN":
				if isArray, known := rulectx.For(ctx).EvalArrayValueIfNoSideEffects(node); known && !isArray {
					return arrayStateNotArray
				}
			}
		} else if len(sym.Declarations()) == 1 {
			decl := sym.Declarations()[0]
			if decl != nil && decl.Kind == ast.KindVariableDeclaration {
				vd := decl.AsVariableDeclaration()
				if vd != nil && vd.Name() != nil && ast.IsIdentifier(vd.Name()) && vd.Initializer != nil {
					if utils.GetVarDeclListKind(decl.Parent) == "const" {
						value := unwrapChainAndTS(vd.Initializer)
						if isKnownNonArrayCall(ctx, value) ||
							isKnownNonArrayConstruction(ctx, value) ||
							isTypedArrayConstruction(value) {
							return arrayStateNotArray
						}
					}
					if isArray, known := rulectx.For(ctx).EvalArrayValueIfNoSideEffects(node); known && !isArray {
						return arrayStateNotArray
					}
				}
			}
		}
		if s.fileMayHaveIsArray() && isNotArrayByArrayIsArrayTest(ctx, node) {
			return arrayStateNotArray
		}
		return arrayStateUnknown
	}

	if isSyntacticallyNotArray(ctx, node) ||
		node.Kind == ast.KindObjectLiteralExpression ||
		node.Kind == ast.KindFunctionExpression ||
		node.Kind == ast.KindArrowFunction ||
		node.Kind == ast.KindClassExpression ||
		isKnownNonArrayCall(ctx, node) ||
		isKnownNonArrayConstruction(ctx, node) ||
		isTypedArrayConstruction(node) ||
		(s.fileMayHaveIsArray() && isNotArrayByArrayIsArrayTest(ctx, node)) {
		return arrayStateNotArray
	}
	return arrayStateUnknown
}

func isSyntacticallyNotArray(ctx rule.RuleContext, node *ast.Node) bool {
	if node.Kind == ast.KindTemplateExpression ||
		node.Kind == ast.KindNoSubstitutionTemplateLiteral ||
		utils.IsESTreeLiteralKind(node.Kind) ||
		isESTreeBinaryExpression(node) ||
		isClassName(node) ||
		isMethodNamed(node, "join") {
		return true
	}
	isArray, known := rulectx.For(ctx).EvalArrayValueIfNoSideEffects(node)
	return known && !isArray
}

// isESTreeBinaryExpression matches ESTree's BinaryExpression, excluding
// AssignmentExpression, LogicalExpression, and SequenceExpression which tsgo
// also represents with KindBinaryExpression.
func isESTreeBinaryExpression(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return false
	}
	op := node.AsBinaryExpression().OperatorToken.Kind
	return op != ast.KindCommaToken &&
		!ast.IsAssignmentOperator(op) &&
		!ast.IsLogicalOrCoalescingBinaryOperator(op)
}

func isClassName(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindPropertyAccessExpression {
		node = node.AsPropertyAccessExpression().Name()
	}
	if node == nil || !ast.IsIdentifier(node) {
		return false
	}
	name := node.Text()
	return len(name) >= 2 && name[0] >= 'A' && name[0] <= 'Z' && ecmascript.StringToUpperCase(name) != name
}

func isMethodNamed(node *ast.Node, methodName string) bool {
	_, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
		Method: methodName,
	})
	return ok
}

func isKnownNonArrayCall(ctx rule.RuleContext, node *ast.Node) bool {
	if node == nil {
		return false
	}
	if concatCall, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
		Method: "concat",
	}); ok && isBufferReference(ctx, concatCall.Object) {
		return true
	}
	if !ast.IsCallExpression(node) {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(node.Expression())
	return callee != nil && ast.IsIdentifier(callee) &&
		isNonArrayFactoryName(callee.Text()) &&
		unicornutil.IsGlobalReference(ctx, callee)
}

func isKnownNonArrayConstruction(ctx rule.RuleContext, node *ast.Node) bool {
	if node == nil || !ast.IsNewExpression(node) {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(node.Expression())
	if callee == nil || !ast.IsIdentifier(callee) {
		return false
	}
	return !isGlobalIdentifierNamed(ctx, callee, "Array")
}

func isBufferReference(ctx rule.RuleContext, node *ast.Node) bool {
	ref := unwrapChainAndTS(node)
	if ref == nil {
		return false
	}
	if ast.IsPropertyAccessExpression(ref) {
		pa := ref.AsPropertyAccessExpression()
		prop := pa.Name()
		if prop == nil || !ast.IsIdentifier(prop) || prop.Text() != "Buffer" {
			return false
		}
		obj := unwrapChainAndTS(pa.Expression)
		if obj == nil || !ast.IsIdentifier(obj) {
			return false
		}
		if isGlobalObjectName(obj.Text()) && unicornutil.IsGlobalReference(ctx, obj) {
			return true
		}
		spec := getBufferImportSpecifier(ctx, obj)
		return spec != nil && (spec.Kind == ast.KindNamespaceImport || spec.Kind == ast.KindImportClause)
	}
	if !ast.IsIdentifier(ref) {
		return false
	}
	if ref.Text() == "Buffer" && unicornutil.IsGlobalReference(ctx, ref) {
		return true
	}
	spec := getBufferImportSpecifier(ctx, ref)
	if spec == nil || spec.Kind != ast.KindImportSpecifier {
		return false
	}
	imported := spec.PropertyName()
	if imported == nil {
		imported = spec.Name()
	}
	return imported != nil && ast.IsIdentifier(imported) && imported.Text() == "Buffer"
}

func getBufferImportSpecifier(ctx rule.RuleContext, ident *ast.Node) *ast.Node {
	if ident == nil || !ast.IsIdentifier(ident) || ctx.Refs == nil {
		return nil
	}
	sym := ctx.Refs.ResolveInFile(ident)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil
	}
	decl := sym.Declarations()[0]
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindImportSpecifier, ast.KindNamespaceImport, ast.KindImportClause:
	default:
		return nil
	}
	importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
	if importDecl == nil {
		return nil
	}
	mod := importDecl.AsImportDeclaration().ModuleSpecifier
	if mod == nil || !ast.IsStringLiteral(mod) {
		return nil
	}
	if text := mod.Text(); text != "buffer" && text != "node:buffer" {
		return nil
	}
	return decl
}

func isNotArrayByArrayIsArrayTest(ctx rule.RuleContext, node *ast.Node) bool {
	for ancestor := node.Parent; ancestor != nil; ancestor = ancestor.Parent {
		if unicornutil.IsRuntimeFunctionBoundary(node, ancestor) {
			break
		}
		if ancestor.Kind != ast.KindIfStatement {
			continue
		}
		ifStmt := ancestor.AsIfStatement()
		state := getArrayIsArrayTestState(ctx, ifStmt.Expression, node)
		if state == arrayStateUnknown {
			continue
		}
		var nonArrayBranch *ast.Node
		if state == arrayStateNotArray {
			nonArrayBranch = ifStmt.ThenStatement
		} else {
			nonArrayBranch = ifStmt.ElseStatement
		}
		if nonArrayBranch == nil || !isDescendantOf(node, nonArrayBranch) ||
			hasWriteBeforeNode(ctx.SourceFile, nonArrayBranch, node) {
			continue
		}
		return true
	}
	return false
}

func getArrayIsArrayTestState(ctx rule.RuleContext, test, receiver *ast.Node) receiverArrayState {
	test = utils.ESTreeRuntimeExpression(test)
	if test == nil {
		return arrayStateUnknown
	}
	if isArrayIsArrayCallWithArgument(ctx, test, receiver) {
		return arrayStateArray
	}
	if test.Kind == ast.KindPrefixUnaryExpression &&
		test.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken &&
		isArrayIsArrayCallWithArgument(ctx, test.AsPrefixUnaryExpression().Operand, receiver) {
		return arrayStateNotArray
	}
	return arrayStateUnknown
}

func isArrayIsArrayCallWithArgument(ctx rule.RuleContext, node, receiver *ast.Node) bool {
	one := 1
	call, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
		Method:              "isArray",
		ArgumentsLength:     &one,
		RejectSpreadElement: true,
	})
	if !ok || !isGlobalIdentifierNamed(ctx, call.Object, "Array") {
		return false
	}
	return isSameReceiverReference(ctx, call.Call.Arguments()[0], receiver)
}

func isSameReceiverReference(ctx rule.RuleContext, left, right *ast.Node) bool {
	left = unwrapChainAndTS(left)
	right = unwrapChainAndTS(right)
	if left == nil || right == nil || !unicornutil.IsSameReference(left, right) {
		return false
	}
	if ast.IsIdentifier(left) && ast.IsIdentifier(right) {
		return sameIdentifierBinding(ctx, left, right)
	}
	if ast.IsAccessExpression(left) && ast.IsAccessExpression(right) {
		if !isSameReceiverReference(ctx, left.Expression(), right.Expression()) {
			return false
		}
		if left.Kind == ast.KindElementAccessExpression && right.Kind == ast.KindElementAccessExpression {
			return isSameReceiverReference(ctx, left.AsElementAccessExpression().ArgumentExpression, right.AsElementAccessExpression().ArgumentExpression)
		}
		return true
	}
	return true
}

func sameIdentifierBinding(ctx rule.RuleContext, left, right *ast.Node) bool {
	if ctx.Refs == nil {
		return left.Text() == right.Text()
	}
	leftSym := ctx.Refs.ResolveInFile(left)
	rightSym := ctx.Refs.ResolveInFile(right)
	if leftSym != nil || rightSym != nil {
		return leftSym == rightSym
	}
	return left.Text() == right.Text()
}

func isDescendantOf(node, ancestor *ast.Node) bool {
	for cur := node; cur != nil; cur = cur.Parent {
		if cur == ancestor {
			return true
		}
	}
	return false
}

func isVariableDeclaratorWriteToReceiver(declNode, receiverNode *ast.Node) bool {
	decl := declNode.AsVariableDeclaration()
	if decl == nil || decl.Initializer == nil {
		return false
	}
	if decl.Name() == nil || !ast.IsIdentifier(decl.Name()) || !ast.IsIdentifier(receiverNode) {
		return true
	}
	return decl.Name().Text() == receiverNode.Text()
}

func hasWriteBeforeNode(sf *ast.SourceFile, startNode, endNode *ast.Node) bool {
	startPos := scanner.GetTokenPosOfNode(startNode, sf, false)
	endPos := scanner.GetTokenPosOfNode(endNode, sf, false)

	found := false
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found || node == nil || utils.IsJSDocSyntaxNode(node) {
			return
		}
		if node.End() <= startPos || node.Pos() >= endPos {
			return
		}
		switch node.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return
		}
		nodeStart := scanner.GetTokenPosOfNode(node, sf, false)
		nodeEnd := node.End()
		if nodeEnd <= startPos || nodeStart >= endPos {
			return
		}
		if nodeEnd <= endPos {
			switch node.Kind {
			case ast.KindBinaryExpression:
				if ast.IsAssignmentOperator(node.AsBinaryExpression().OperatorToken.Kind) {
					found = true
					return
				}
			case ast.KindPostfixUnaryExpression:
				found = true
				return
			case ast.KindPrefixUnaryExpression:
				op := node.AsPrefixUnaryExpression().Operator
				if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
					found = true
					return
				}
			case ast.KindVariableDeclaration:
				if isVariableDeclaratorWriteToReceiver(node, endNode) {
					found = true
					return
				}
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	visit(startNode)
	return found
}
