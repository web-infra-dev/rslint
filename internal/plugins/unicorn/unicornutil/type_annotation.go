package unicornutil

import (
	"maps"
	"math"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// ClassifyTypeAnnotation classifies authored type syntax without requiring a
// TypeChecker. It resolves local aliases and constraints through the binder.
func ClassifyTypeAnnotation(ctx rule.RuleContext, node *ast.Node, options TypeClassifierOptions) TypeClass {
	var walk typeAnnotationWalk
	class := classifyTypeAnnotation(ctx, node, &walk, options)
	if class == typeAny || class == typeCyclic {
		return TypeUnknown
	}
	return class
}

type typeAnnotationWalk struct {
	visitingBuf      [4]annotationReference
	visitingLen      int
	visitingOverflow []annotationReference
	completedBuf     [4]completedAnnotationRef
	completedLen     int
	completedMap     map[annotationReference]TypeClass
	bindings         map[*ast.Symbol]TypeClass
	instantiation    string
}

type completedAnnotationRef struct {
	ref   annotationReference
	class TypeClass
}

// Type aliases and typeof queries can resolve to the same merged symbol.
type annotationReference struct {
	symbol    *ast.Symbol
	value     bool
	arguments string
}

func (walk *typeAnnotationWalk) isVisiting(active annotationReference) bool {
	for i := range walk.visitingLen {
		if walk.visitingBuf[i] == active {
			return true
		}
	}
	return slices.Contains(walk.visitingOverflow, active)
}

func (walk *typeAnnotationWalk) lookupCompleted(ref annotationReference) (TypeClass, bool) {
	if walk.completedMap != nil {
		class, ok := walk.completedMap[ref]
		return class, ok
	}
	for i := range walk.completedLen {
		if walk.completedBuf[i].ref == ref {
			return walk.completedBuf[i].class, true
		}
	}
	return 0, false
}

func (walk *typeAnnotationWalk) recordCompleted(ref annotationReference, class TypeClass) {
	if walk.completedMap != nil {
		walk.completedMap[ref] = class
		return
	}
	if walk.completedLen < len(walk.completedBuf) {
		walk.completedBuf[walk.completedLen] = completedAnnotationRef{ref: ref, class: class}
		walk.completedLen++
		return
	}
	walk.completedMap = make(map[annotationReference]TypeClass, walk.completedLen+4)
	for i := range walk.completedLen {
		entry := walk.completedBuf[i]
		walk.completedMap[entry.ref] = entry.class
	}
	walk.completedLen = 0
	walk.completedMap[ref] = class
}

func (walk *typeAnnotationWalk) enterReference(ref annotationReference) (TypeClass, bool) {
	// Recursive aliases remain cyclic when their arguments change.
	active := ref
	active.arguments = ""
	if walk.isVisiting(active) {
		// Propagate cycles so an enclosing intersection cannot cache a
		// classification based only on its non-cyclic members.
		return typeCyclic, true
	}
	if completed, ok := walk.lookupCompleted(ref); ok {
		return completed, true
	}
	if walk.visitingLen < len(walk.visitingBuf) {
		walk.visitingBuf[walk.visitingLen] = active
		walk.visitingLen++
	} else {
		walk.visitingOverflow = append(walk.visitingOverflow, active)
	}
	return 0, false
}

func (walk *typeAnnotationWalk) exitReference(ref annotationReference, class TypeClass) TypeClass {
	if len(walk.visitingOverflow) > 0 {
		walk.visitingOverflow = walk.visitingOverflow[:len(walk.visitingOverflow)-1]
	} else {
		walk.visitingLen--
	}
	walk.recordCompleted(ref, class)
	return class
}

func classifyTypeAnnotation(
	ctx rule.RuleContext,
	node *ast.Node,
	walk *typeAnnotationWalk,
	options TypeClassifierOptions,
) TypeClass {
	if node == nil {
		return TypeUnknown
	}
	node = ast.SkipTypeParentheses(node)
	if node.Kind == ast.KindTypeOperator {
		typeOperator := node.AsTypeOperatorNode()
		if typeOperator.Operator != ast.KindReadonlyKeyword {
			return TypeUnknown
		}
		if utils.IsJSDocSyntaxNode(node) && !isJSDocReadonlyArrayTarget(typeOperator.Type) {
			return TypeUnknown
		}
		return classifyTypeAnnotation(ctx, typeOperator.Type, walk, options)
	}

	switch node.Kind {
	case ast.KindAnyKeyword, ast.KindJSDocAllType:
		return typeAny
	case ast.KindArrayType, ast.KindTupleType:
		if classifyKnownTypeName("Array", options) == TypeTarget {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindJSDocNonNullableType:
		return classifyTypeAnnotation(ctx, node.Type(), walk, options)
	case ast.KindJSDocNullableType:
		if inner := node.Type(); inner == nil || ast.NodeIsMissing(inner) {
			return TypeUnknown
		}
		return includeNullishSourceType(classifyTypeAnnotation(ctx, node.Type(), walk, options), options)
	case ast.KindJSDocOptionalType:
		return includeNullishSourceType(classifyTypeAnnotation(ctx, node.Type(), walk, options), options)
	case ast.KindJSDocVariadicType:
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindNullKeyword, ast.KindUndefinedKeyword:
		if options.AllowNullishInMixedUnion {
			return TypeNullish
		}
		return TypeNonTarget
	case ast.KindLiteralType:
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		literal := node.AsLiteralTypeNode().Literal
		if literal.Kind == ast.KindNullKeyword {
			return classifyTypeAnnotation(ctx, literal, walk, options)
		}
		if options.allowFalsyInMixedUnion && isFalsyLiteralNode(literal) {
			return typeFalsy
		}
		return TypeNonTarget
	case ast.KindUnionType:
		types := node.AsUnionTypeNode().Types.Nodes
		var classesBuf [8]TypeClass
		classes := classesBuf[:0]
		for _, part := range types {
			classes = append(classes, classifyTypeAnnotation(ctx, part, walk, options))
		}
		return combineSourceTypeUnion(classes, options)
	case ast.KindIntersectionType:
		types := node.AsIntersectionTypeNode().Types.Nodes
		var classesBuf [8]TypeClass
		classes := classesBuf[:0]
		for _, part := range types {
			classes = append(classes, classifyTypeAnnotation(ctx, part, walk, options))
		}
		return combineSourceTypeIntersection(classes)
	case ast.KindTypeReference:
		typeName := node.AsTypeReferenceNode().TypeName
		if utils.IsJSDocSyntaxNode(node) && ast.IsIdentifier(typeName) {
			if len(node.TypeArguments()) == 0 {
				switch typeName.Text() {
				case "Null", "Undefined":
					if options.AllowNullishInMixedUnion {
						return TypeNullish
					}
					return TypeNonTarget
				}
				if primitive, ok := jsdocPrimitiveKeywords[typeName.Text()]; ok {
					if options.TargetTypeNames != nil && (options.TargetTypeNames.Has(typeName.Text()) || options.TargetTypeNames.Has(primitive.lower)) {
						return TypeTarget
					}
					if options.IsTargetTypeAnnotation != nil && (options.IsTargetTypeAnnotation(node) || options.IsTargetTypeAnnotation(primitive.node)) {
						return TypeTarget
					}
					return TypeNonTarget
				}
			} else if typeName.Text() == "Object" {
				// Generic JSDoc `Object<K, V>` / `Object.<K, V>` denotes a dictionary
				// object rather than a possible array; plain `Object` stays unknown.
				if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
					return TypeTarget
				}
				if options.TargetTypeNames == nil || !options.TargetTypeNames.Has("Object") {
					return TypeNonTarget
				}
			}
		}
		return classifyTypeReference(ctx, typeName, node.TypeArguments(), walk, options)
	case ast.KindTypeQuery:
		return classifyTypeQuery(ctx, node, walk, options)
	case ast.KindNeverKeyword:
		if utils.IsJSDocSyntaxNode(node) {
			return TypeUnknown
		}
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindTypeLiteral:
		if utils.IsJSDocSyntaxNode(node) && len(node.AsTypeLiteralNode().Members.Nodes) == 0 {
			return TypeUnknown
		}
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindJSDocTypeLiteral:
		lit := node.AsJSDocTypeLiteral()
		if lit.IsArrayType {
			if classifyKnownTypeName("Array", options) == TypeTarget {
				return TypeTarget
			}
			return TypeNonTarget
		}
		if len(lit.JSDocPropertyTags) == 0 {
			return TypeUnknown
		}
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindBigIntKeyword, ast.KindBooleanKeyword,
		ast.KindNumberKeyword, ast.KindStringKeyword, ast.KindSymbolKeyword,
		ast.KindVoidKeyword,
		ast.KindFunctionType, ast.KindConstructorType:
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeNonTarget
	default:
		if options.IsTargetTypeAnnotation != nil && options.IsTargetTypeAnnotation(node) {
			return TypeTarget
		}
		return TypeUnknown
	}
}

var jsdocPrimitiveKeywords = func() map[string]struct {
	lower string
	node  *ast.Node
} {
	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	return map[string]struct {
		lower string
		node  *ast.Node
	}{
		"Boolean": {lower: "boolean", node: factory.NewKeywordTypeNode(ast.KindBooleanKeyword)},
		"String":  {lower: "string", node: factory.NewKeywordTypeNode(ast.KindStringKeyword)},
		"Number":  {lower: "number", node: factory.NewKeywordTypeNode(ast.KindNumberKeyword)},
		"Void":    {lower: "void", node: factory.NewKeywordTypeNode(ast.KindVoidKeyword)},
	}
}()

func isJSDocReadonlyArrayTarget(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipTypeParentheses(node)
	switch node.Kind {
	case ast.KindArrayType, ast.KindTupleType:
		return true
	case ast.KindTypeReference:
		name := node.AsTypeReferenceNode().TypeName
		return ast.IsIdentifier(name) && (name.Text() == "Array" || name.Text() == "ReadonlyArray")
	default:
		return false
	}
}

func classifyTypeReference(
	ctx rule.RuleContext,
	typeName *ast.Node,
	typeArguments []*ast.Node,
	walk *typeAnnotationWalk,
	options TypeClassifierOptions,
) TypeClass {
	if typeName == nil {
		return TypeUnknown
	}
	if !ast.IsIdentifier(typeName) {
		if options.ClassifyTypeImport != nil && ast.IsQualifiedName(typeName) {
			return classifyQualifiedTypeImport(ctx, typeName.AsQualifiedName(), options.ClassifyTypeImport)
		}
		return TypeUnknown
	}
	name := typeName.AsIdentifier().Text
	known := classifyKnownTypeName(name, options)
	if options.PreferKnownAnnotationNames && known != TypeUnknown {
		return known
	}
	var symbol *ast.Symbol
	if ctx.Refs != nil {
		symbol = ctx.Refs.ResolveInFileWithMeaning(
			typeName, ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias,
		)
	}
	if symbol == nil {
		if name == "ReturnType" && len(typeArguments) == 1 {
			if function := ast.SkipTypeParentheses(typeArguments[0]); ast.IsFunctionTypeNode(function) {
				return classifyTypeAnnotation(ctx, function.Type(), walk, options)
			}
		}
		return known
	}
	if bound, ok := walk.bindings[symbol]; ok {
		return bound
	}
	for _, declaration := range symbol.Declarations() {
		if declaration != nil && declaration.Kind == ast.KindTypeAliasDeclaration && len(declaration.TypeParameters()) != 0 {
			return classifyGenericTypeAlias(ctx, declaration, typeArguments, walk, options)
		}
	}
	ref := annotationReference{symbol: symbol}
	if symbol.Flags()&ast.SymbolFlagsTypeParameter != 0 {
		// A nested function type's constraint can depend on alias arguments.
		ref.arguments = walk.instantiation
	}
	if class, done := walk.enterReference(ref); done {
		return class
	}
	return walk.exitReference(ref, classifyTypeDeclaration(ctx, symbol, name, walk, options))
}

func classifyGenericTypeAlias(ctx rule.RuleContext, declaration *ast.Node, typeArguments []*ast.Node, walk *typeAnnotationWalk, options TypeClassifierOptions) TypeClass {
	symbol := declaration.Symbol()
	if walk.isVisiting(annotationReference{symbol: symbol}) {
		return typeCyclic
	}
	// Evaluate supplied arguments in the caller's bindings. The classification
	// of each argument identifies this instantiation in the completed cache.
	arguments := make([]byte, len(typeArguments))
	for i, argument := range typeArguments {
		arguments[i] = byte(classifyTypeAnnotation(ctx, argument, walk, options))
	}
	ref := annotationReference{symbol: symbol, arguments: string(arguments)}
	if class, done := walk.enterReference(ref); done {
		return class
	}
	previous, previousInstantiation := walk.bindings, walk.instantiation
	walk.bindings = maps.Clone(previous)
	walk.instantiation = ref.arguments
	if walk.bindings == nil {
		walk.bindings = make(map[*ast.Symbol]TypeClass)
	}
	for i, parameter := range declaration.TypeParameters() {
		class := TypeUnknown
		if i < len(arguments) {
			class = TypeClass(arguments[i])
		} else if fallback := parameter.AsTypeParameterDeclaration().DefaultType; fallback != nil {
			class = classifyTypeAnnotation(ctx, fallback, walk, options)
		}
		walk.bindings[parameter.Symbol()] = class
	}
	class := classifyTypeAnnotation(ctx, declaration.AsTypeAliasDeclaration().Type, walk, options)
	walk.bindings = previous
	walk.instantiation = previousInstantiation
	return walk.exitReference(ref, class)
}

func classifyTypeDeclaration(ctx rule.RuleContext, symbol *ast.Symbol, name string, walk *typeAnnotationWalk, options TypeClassifierOptions) TypeClass {
	// When class heritage is disabled, a symbol merged between a class and an
	// interface still represents a class instance and must not widen via base types.
	if options.HeritageSymbolFlags&ast.SymbolFlagsClass == 0 && symbol.Flags()&ast.SymbolFlagsClass != 0 {
		return TypeNonTarget
	}
	var classesBuf [4]TypeClass
	classes := classesBuf[:0]
	for _, declaration := range symbol.Declarations() {
		if declaration == nil {
			continue
		}
		switch declaration.Kind {
		case ast.KindTypeAliasDeclaration:
			return classifyTypeAnnotation(
				ctx, declaration.AsTypeAliasDeclaration().Type, walk, options,
			)
		case ast.KindTypeParameter:
			constraint := classifyTypeAnnotation(ctx, declaration.AsTypeParameterDeclaration().Constraint, walk, options)
			if constraint == typeAny {
				return TypeUnknown
			}
			return constraint
		case ast.KindInterfaceDeclaration:
			classes = append(classes, classifyInterfaceAnnotation(
				ctx, declaration, walk, options,
			))
		case ast.KindClassDeclaration, ast.KindClassExpression:
			classes = append(classes, classifyClassReferenceRoot(ctx, declaration, false, options))
		case ast.KindImportClause, ast.KindImportSpecifier, ast.KindNamespaceImport:
			importedName := name
			if declaration.Kind == ast.KindImportSpecifier {
				if propertyName := declaration.PropertyName(); propertyName != nil && (ast.IsIdentifier(propertyName) || options.ClassifyTypeImport != nil) {
					importedName = propertyName.Text()
				}
				if options.ClassifyTypeImport != nil {
					if class := classifyTypeImport(declaration, importedName, options.ClassifyTypeImport); class != TypeUnknown {
						return class
					}
				}
			}
			if classifyKnownTypeName(name, options) != TypeUnknown ||
				classifyKnownTypeName(importedName, options) != TypeUnknown {
				return TypeNonTarget
			}
			return TypeUnknown
		}
	}
	if len(classes) > 0 {
		return combineSourceTypeIntersection(classes)
	}
	return TypeUnknown
}

func classifyQualifiedTypeImport(ctx rule.RuleContext, name *ast.QualifiedName, classify func(string, string) TypeClass) TypeClass {
	if !ast.IsIdentifier(name.Left) {
		return TypeUnknown
	}
	symbol := ctx.Refs.ResolveInFileWithMeaning(name.Left, ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias)
	if symbol != nil {
		for _, declaration := range symbol.Declarations() {
			if declaration.Kind == ast.KindNamespaceImport || declaration.Kind == ast.KindImportClause {
				return classifyTypeImport(declaration, name.Right.Text(), classify)
			}
		}
	}
	return TypeUnknown
}

func classifyTypeImport(declaration *ast.Node, exportName string, classify func(string, string) TypeClass) TypeClass {
	if importNode := ast.FindAncestorKind(declaration, ast.KindImportDeclaration); importNode != nil {
		if module := importNode.AsImportDeclaration().ModuleSpecifier; module != nil && ast.IsStringLiteral(module) {
			return classify(module.Text(), exportName)
		}
	}
	return TypeUnknown
}

func classifyTypeQuery(ctx rule.RuleContext, node *ast.Node, walk *typeAnnotationWalk, options TypeClassifierOptions) TypeClass {
	name := node.AsTypeQueryNode().ExprName
	if name == nil || !ast.IsIdentifier(name) || len(node.TypeArguments()) != 0 {
		return TypeUnknown
	}
	symbol := ctx.Refs.ResolveInFileWithMeaning(name, ast.SymbolFlagsValue|ast.SymbolFlagsAlias)
	if symbol == nil || symbol.ValueDeclaration() == nil {
		return TypeUnknown
	}
	declaration := symbol.ValueDeclaration()
	if declaration.Kind != ast.KindVariableDeclaration && declaration.Kind != ast.KindParameter {
		return TypeUnknown
	}
	ref := annotationReference{symbol: symbol, value: true, arguments: walk.instantiation}
	if class, done := walk.enterReference(ref); done {
		return class
	}
	annotation, _ := ValueTypeAnnotation(ctx, declaration)
	return walk.exitReference(ref, classifyTypeAnnotation(ctx, annotation, walk, options))
}

func classifyInterfaceAnnotation(
	ctx rule.RuleContext,
	node *ast.Node,
	walk *typeAnnotationWalk,
	options TypeClassifierOptions,
) TypeClass {
	declaration := node.AsInterfaceDeclaration()
	if declaration.HeritageClauses == nil || len(declaration.HeritageClauses.Nodes) == 0 {
		return TypeNonTarget
	}
	classes := make([]TypeClass, 0, len(declaration.HeritageClauses.Nodes))
	for _, clauseNode := range declaration.HeritageClauses.Nodes {
		clause := clauseNode.AsHeritageClause()
		if clause == nil || clause.Token != ast.KindExtendsKeyword || clause.Types == nil {
			continue
		}
		for _, heritageNode := range clause.Types.Nodes {
			if heritageNode == nil || heritageNode.Kind != ast.KindTypeReference {
				classes = append(classes, TypeUnknown)
				continue
			}
			heritage := heritageNode.AsTypeReferenceNode()
			classes = append(classes, classifyTypeReference(
				ctx, heritage.TypeName, nil, walk, options,
			))
		}
	}
	if len(classes) == 0 {
		return TypeNonTarget
	}
	return combineSourceTypeIntersection(classes)
}

func classifyKnownTypeName(name string, options TypeClassifierOptions) TypeClass {
	if options.TargetTypeNames != nil && options.TargetTypeNames.Has(name) {
		return TypeTarget
	}
	if options.NonTargetTypeNames != nil && options.NonTargetTypeNames.Has(name) {
		return TypeNonTarget
	}
	return TypeUnknown
}

// classifyClassExpression classifies a class reference or class expression for
// value-side callers, normalizing internal walk sentinels to TypeUnknown.
func classifyClassExpression(ctx rule.RuleContext, node *ast.Node, options TypeClassifierOptions) TypeClass {
	class := classifyClassReferenceRoot(ctx, node, true, options)
	if class == typeAny || class == typeCyclic {
		return TypeUnknown
	}
	return class
}

func classifyClassReferenceRoot(ctx rule.RuleContext, node *ast.Node, includeMergedInterfaces bool, options TypeClassifierOptions) TypeClass {
	var visitedBuf [4]*ast.Symbol
	return classifyClassReference(ctx, node, visitedBuf[:0], includeMergedInterfaces, options)
}

func classifyClassReference(ctx rule.RuleContext, node *ast.Node, visited []*ast.Symbol, includeMergedInterfaces bool, options TypeClassifierOptions) TypeClass {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return TypeUnknown
	}
	if ast.IsIdentifier(node) {
		if ctx.Refs == nil {
			return classifyKnownTypeName(node.Text(), options)
		}
		symbol := ctx.Refs.ResolveInFile(node)
		if symbol == nil {
			return classifyKnownTypeName(node.Text(), options)
		}
		if slices.Contains(visited, symbol) {
			return typeCyclic
		}
		declaration := symbol.ValueDeclaration()
		if declaration == nil {
			if len(symbol.Declarations()) == 0 {
				return TypeUnknown
			}
			declaration = symbol.Declarations()[0]
		}
		if ast.IsVariableDeclaration(declaration) && ast.IsIdentifier(declaration.Name()) && ast.IsVarConst(declaration) {
			return classifyClassReference(ctx, declaration.AsVariableDeclaration().Initializer, append(visited, symbol), includeMergedInterfaces, options)
		}
		if ast.IsClassLike(declaration) {
			return classifyClassReference(ctx, declaration, append(visited, symbol), includeMergedInterfaces, options)
		}
		return TypeUnknown
	}
	if !ast.IsClassLike(node) {
		return TypeUnknown
	}
	if options.HeritageSymbolFlags&ast.SymbolFlagsClass == 0 {
		return TypeNonTarget
	}
	if base := ast.GetClassExtendsHeritageElement(node); base != nil {
		class := classifyClassReference(ctx, base.AsExpressionWithTypeArguments().Expression, visited, includeMergedInterfaces, options)
		if class != TypeNonTarget {
			return class
		}
	}
	if includeMergedInterfaces {
		if sym := node.Symbol(); sym != nil && sym.Flags()&ast.SymbolFlagsInterface != 0 {
			return classifyMergedClassInterfaces(ctx, sym, options)
		}
	}
	return TypeNonTarget
}

func classifyMergedClassInterfaces(ctx rule.RuleContext, symbol *ast.Symbol, options TypeClassifierOptions) TypeClass {
	var walk typeAnnotationWalk
	// Seed symbol as active so cyclic merged interfaces (`interface M extends M {} class M {}`)
	// cannot re-enter classifyMergedClassInterfaces.
	walk.visitingBuf[0] = annotationReference{symbol: symbol}
	walk.visitingLen = 1
	var classesBuf [4]TypeClass
	classes := classesBuf[:0]
	for _, decl := range symbol.Declarations() {
		if decl != nil && decl.Kind == ast.KindInterfaceDeclaration {
			classes = append(classes, classifyInterfaceAnnotation(ctx, decl, &walk, options))
		}
	}
	if len(classes) == 0 {
		return TypeNonTarget
	}
	return combineSourceTypeIntersection(classes)
}

func includeNullishSourceType(class TypeClass, options TypeClassifierOptions) TypeClass {
	if options.AllowNullishInMixedUnion {
		return class
	}
	return combineSourceTypeUnion([]TypeClass{class, TypeNonTarget}, options)
}

func combineSourceTypeUnion(classes []TypeClass, options TypeClassifierOptions) TypeClass {
	if options.TreatMixedUnionAsTarget && slices.Contains(classes, TypeTarget) {
		return TypeTarget
	}
	if options.AllowNullishInMixedUnion || options.allowFalsyInMixedUnion {
		hadNullish := false
		hadFalsy := false
		filtered := classes[:0]
		for _, class := range classes {
			if options.AllowNullishInMixedUnion && class == TypeNullish {
				hadNullish = true
				continue
			}
			if options.allowFalsyInMixedUnion && class == typeFalsy {
				hadFalsy = true
				continue
			}
			filtered = append(filtered, class)
		}
		classes = filtered
		if len(classes) == 0 {
			if hadFalsy {
				return typeFalsy
			}
			if hadNullish {
				return TypeNullish
			}
			return TypeNonTarget
		}
	}
	if options.TreatMixedUnionAsNonTarget && slices.Contains(classes, TypeNonTarget) {
		return TypeNonTarget
	}
	if slices.Contains(classes, typeAny) {
		return typeAny
	}
	if slices.Contains(classes, typeCyclic) {
		return typeCyclic
	}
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

func combineSourceTypeIntersection(classes []TypeClass) TypeClass {
	// An explicit any absorbs the intersection, even if another member is a
	// known target. A cyclic reference has no usable type for this analysis.
	if slices.Contains(classes, typeAny) {
		return typeAny
	}
	if slices.Contains(classes, typeCyclic) {
		return typeCyclic
	}
	allNonTarget := true
	for _, class := range classes {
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

func isFalsyLiteralNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindPrefixUnaryExpression {
		prefix := node.AsPrefixUnaryExpression()
		if prefix.Operator != ast.KindMinusToken && prefix.Operator != ast.KindPlusToken {
			return false
		}
		operand := ast.SkipParentheses(prefix.Operand)
		if operand == nil {
			return false
		}
		switch operand.Kind {
		case ast.KindNumericLiteral:
			value, ok := ecmascript.StringToNumber(utils.NormalizeNumericLiteral(operand.Text()))
			return ok && (value == 0 || math.IsNaN(value))
		case ast.KindBigIntLiteral:
			return prefix.Operator == ast.KindMinusToken && utils.NormalizeBigIntLiteral(operand.Text()) == "0"
		default:
			return false
		}
	}
	switch node.Kind {
	case ast.KindFalseKeyword:
		return true
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return node.Text() == ""
	case ast.KindNumericLiteral:
		value, ok := ecmascript.StringToNumber(utils.NormalizeNumericLiteral(node.Text()))
		return ok && (value == 0 || math.IsNaN(value))
	case ast.KindBigIntLiteral:
		return utils.NormalizeBigIntLiteral(node.Text()) == "0"
	}
	return false
}
