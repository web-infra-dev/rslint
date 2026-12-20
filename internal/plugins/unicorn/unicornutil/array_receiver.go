package unicornutil

import (
	"math"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// IsKnownNonArray reports whether node is definitely not an Array or
// ReadonlyArray. Typed arrays and keyed collections are non-arrays. Unknown
// receivers return false so syntactic array rules can still report them.
func IsKnownNonArray(ctx rule.RuleContext, node *ast.Node) bool {
	if isSourceOnlyFile(ctx) {
		return classifySourceOnlyArrayReceiver(
			ctx, node, arrayTargets, knownNonArrayNames,
		) == arrayClassNonTarget
	}
	return classifyArrayReceiver(ctx, node, arrayTargets, knownNonArrayNames) == arrayClassNonTarget
}

// IsKnownNonIndexedCollection reports whether node is definitely outside the
// indexed collections. Typed arrays remain indexed-collection targets.
func IsKnownNonIndexedCollection(ctx rule.RuleContext, node *ast.Node) bool {
	return classifyArrayReceiver(ctx, node, indexedCollectionTargets, knownNonIndexedCollectionNames) == arrayClassNonTarget
}

// IsKnownBigIntTypedArray reports whether a receiver is known to have a
// BigInt typed array among its possible types.
func IsKnownBigIntTypedArray(ctx rule.RuleContext, node *ast.Node) bool {
	return classifyArrayReceiverWithOptions(ctx, node, bigIntTypedArrayTargets, nil, ArrayReceiverOptions{
		CheckArrayProducers:        true,
		CheckClassHeritage:         true,
		ReadJSDoc:                  true,
		preferKnownAnnotationNames: true,
		treatMixedUnionAsTarget:    true,
	}) == arrayClassTarget
}

// ArrayReceiverOptions controls the upstream opt-in receiver policies. The
// zero value preserves the existing class and union policies.
type ArrayReceiverOptions struct {
	AllowNullishInMixedUnion   bool
	CheckArrayProducers        bool // Rest parameters, array-producing calls, and value-preserving expressions.
	CheckClassHeritage         bool
	CheckClassSyntax           bool
	CheckInterfaceHeritage     bool
	ReadJSDoc                  bool
	TreatMixedUnionAsNonTarget bool
	preferKnownAnnotationNames bool
	treatMixedUnionAsTarget    bool
}

// IsKnownNonIndexedCollectionWithOptions applies rule-specific receiver
// policies without changing the defaults used by other array rules.
func IsKnownNonIndexedCollectionWithOptions(ctx rule.RuleContext, node *ast.Node, options ArrayReceiverOptions) bool {
	class := classifyArrayReceiverWithOptions(ctx, node, indexedCollectionTargets, knownNonIndexedCollectionNames, options)
	return class == arrayClassNonTarget || class == arrayClassNullish
}

// IsArray reports whether node is definitely an Array, ReadonlyArray, or
// tuple. Like IsKnownNonArray, JavaScript uses source-level evidence; only
// TypeScript uses the type checker as a fallback.
func IsArray(ctx rule.RuleContext, node *ast.Node) bool {
	if isSourceOnlyFile(ctx) {
		return classifySourceOnlyArrayReceiver(ctx, node, arrayTargets, knownNonArrayNames) == arrayClassTarget
	}
	return classifyArrayReceiver(ctx, node, arrayTargets, knownNonArrayNames) == arrayClassTarget
}

// IsArrayWithOptions applies the selected receiver policies to plain arrays.
func IsArrayWithOptions(ctx rule.RuleContext, node *ast.Node, options ArrayReceiverOptions) bool {
	return classifyArrayReceiverWithOptions(ctx, node, arrayTargets, knownNonArrayNames, options) == arrayClassTarget
}

// IsIndexedCollection reports a proven Array, ReadonlyArray, tuple, or typed
// array, using the same receiver classification as the negative predicate.
func IsIndexedCollection(ctx rule.RuleContext, node *ast.Node) bool {
	return IsIndexedCollectionWithOptions(ctx, node, ArrayReceiverOptions{ReadJSDoc: true})
}

// IsIndexedCollectionWithOptions applies rule-specific receiver policies to
// indexed collections (Array, ReadonlyArray, tuples, and typed arrays),
// always enabling type-checker fallback just like IsIndexedCollection.
func IsIndexedCollectionWithOptions(ctx rule.RuleContext, node *ast.Node, options ArrayReceiverOptions) bool {
	return classifyArrayReceiverInner(ctx, node, indexedCollectionTargets, knownNonIndexedCollectionNames, &arrayReceiverWalkState{
		useTypeInformation: true,
		visiting:           map[*ast.Symbol]bool{},
		options:            options,
	}) == arrayClassTarget
}

// arrayClass is the array-receiver spelling of the shared TypeClass. It is an
// alias rather than its own type so the syntactic path below and the shared
// type-checker classifier can hand values to each other directly.
type arrayClass = TypeClass

const (
	arrayClassUnknown   = TypeUnknown
	arrayClassTarget    = TypeTarget
	arrayClassNonTarget = TypeNonTarget
	arrayClassNullish   = TypeNullish
)

var arrayTargets = utils.NewSetFromItems("Array", "ReadonlyArray")
var bigIntTypedArrayTargets = utils.NewSetFromItems("BigInt64Array", "BigUint64Array")

var indexedCollectionTargets = func() *utils.Set[string] {
	s := utils.NewSetFromItems("Array", "ReadonlyArray")
	for _, name := range typedArrayNames {
		s.Add(name)
	}
	return s
}()

var knownNonIndexedCollectionNames = utils.NewSetFromItems(
	"Map", "ReadonlyMap", "WeakMap", "Set", "ReadonlySet", "WeakSet",
	"URLSearchParams", "Headers", "FormData", "CanvasRenderingContext2D", "OffscreenCanvasRenderingContext2D",
)

var knownNonArrayNames = func() *utils.Set[string] {
	s := utils.NewSetFromItems(typedArrayNames...)
	for name := range knownNonIndexedCollectionNames.Keys() {
		s.Add(name)
	}
	return s
}()

var typedArrayNames = []string{
	"Int8Array", "Uint8Array", "Uint8ClampedArray", "Int16Array", "Uint16Array",
	"Int32Array", "Uint32Array", "Float16Array", "Float32Array", "Float64Array",
	"BigInt64Array", "BigUint64Array",
}

// IsTypedArrayName reports whether name is a built-in typed array name.
func IsTypedArrayName(name string) bool {
	return slices.Contains(typedArrayNames, name)
}

type arrayReceiverStaticEvaluatorFileCacheKey struct{}
type sourceOnlyArrayReceiverCacheKey struct {
	targetNames, nonTargetNames *utils.Set[string]
	options                     ArrayReceiverOptions
}

type arrayReceiverWalkState struct {
	options            ArrayReceiverOptions
	useTypeInformation bool
	visiting           map[*ast.Symbol]bool
	memo               map[*ast.Symbol]arrayClass
	hitCycle           bool
	depth              int
	steps              int
}

const (
	maxSourceOnlyArrayReceiverDepth = 1024
	maxSourceOnlyArrayReceiverSteps = 4096
)

// classifyArrayReceiver mirrors the syntactic short-circuits of unicorn's
// getType (array literals, Array()/new Array()/Array.from/Array.of), then falls
// back to a type-checker classification analogous to getTypeScriptType.
func classifyArrayReceiver(ctx rule.RuleContext, node *ast.Node, targetNames, nonTargetNames *utils.Set[string]) arrayClass {
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{
		useTypeInformation: true,
		visiting:           map[*ast.Symbol]bool{},
	})
}

func classifyArrayReceiverWithOptions(ctx rule.RuleContext, node *ast.Node, targetNames, nonTargetNames *utils.Set[string], options ArrayReceiverOptions) arrayClass {
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{
		useTypeInformation: !isSourceOnlyFile(ctx),
		visiting:           map[*ast.Symbol]bool{},
		options:            options,
	})
}

// classifySourceOnlyArrayReceiver follows Unicorn's syntax and static-value
// paths without letting tsgo's ambient JavaScript types turn an otherwise
// unknown expression into a known non-array.
func classifySourceOnlyArrayReceiver(
	ctx rule.RuleContext,
	node *ast.Node,
	targetNames, nonTargetNames *utils.Set[string],
) arrayClass {
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{
		visiting: map[*ast.Symbol]bool{},
	})
}

func classifyArrayReceiverInner(
	ctx rule.RuleContext,
	node *ast.Node,
	targetNames, nonTargetNames *utils.Set[string],
	state *arrayReceiverWalkState,
) arrayClass {
	if node == nil {
		return arrayClassUnknown
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return arrayClassUnknown
	}
	if !state.useTypeInformation {
		if state.depth >= maxSourceOnlyArrayReceiverDepth ||
			state.steps >= maxSourceOnlyArrayReceiverSteps {
			return arrayClassUnknown
		}
		state.depth++
		state.steps++
		defer func() { state.depth-- }()
	}

	// Unicorn deliberately ignores a satisfies annotation and classifies the
	// expression itself. Assertions are different: an informative annotation
	// wins, while any / unknown falls through to the wrapped expression.
	if node.Kind == ast.KindSatisfiesExpression {
		return classifyArrayReceiverInner(
			ctx, node.AsSatisfiesExpression().Expression, targetNames, nonTargetNames, state,
		)
	}
	if node.Kind == ast.KindAsExpression || node.Kind == ast.KindTypeAssertionExpression {
		if state.useTypeInformation || state.options.ReadJSDoc && utils.IsJSDocTypeCastWrapper(node) {
			typeNode := node.Type()
			if class := ClassifyTypeAnnotation(ctx, typeNode, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
				return class
			}
			if isAnyOrUnknownTypeAnnotation(typeNode) {
				return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
			}
		} else {
			return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
		}
	}
	if node.Kind == ast.KindNonNullExpression {
		return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
	}

	if ast.IsIdentifier(node) {
		if class := classifyArrayIdentifier(ctx, node, targetNames, nonTargetNames, state); class != arrayClassUnknown {
			return class
		}
	}
	if ast.IsCallExpression(node) && (state.options.ReadJSDoc || (state.useTypeInformation && ctx.TypeChecker == nil)) {
		if class := classifyArrayFactoryReturn(ctx, node.Expression(), targetNames, nonTargetNames, state); class != arrayClassUnknown {
			return class
		}
	}
	if node.Kind == ast.KindConditionalExpression {
		conditional := node.AsConditionalExpression()
		class := combineSourceTypeUnion([]TypeClass{
			classifyArrayReceiverInner(ctx, conditional.WhenTrue, targetNames, nonTargetNames, state),
			classifyArrayReceiverInner(ctx, conditional.WhenFalse, targetNames, nonTargetNames, state),
		}, arrayTypeOptions(targetNames, nonTargetNames, state.options))
		if class != arrayClassUnknown || state.useTypeInformation {
			return class
		}
	}
	if ast.IsBinaryExpression(node) {
		binary := node.AsBinaryExpression()
		operator := binary.OperatorToken.Kind
		if operator == ast.KindCommaToken || state.options.CheckArrayProducers && operator == ast.KindEqualsToken {
			return classifyArrayReceiverInner(ctx, binary.Right, targetNames, nonTargetNames, state)
		}
		if state.options.CheckArrayProducers && ast.IsLogicalOrCoalescingBinaryOperator(operator) {
			class := combineSourceTypeUnion([]TypeClass{
				classifyArrayReceiverInner(ctx, binary.Left, targetNames, nonTargetNames, state),
				classifyArrayReceiverInner(ctx, binary.Right, targetNames, nonTargetNames, state),
			}, arrayTypeOptions(targetNames, nonTargetNames, state.options))
			if class != arrayClassUnknown {
				return class
			}
		}
	}
	if state.options.CheckClassSyntax && node.Kind == ast.KindSuperKeyword {
		for parent := node.Parent; parent != nil; parent = parent.Parent {
			if parent.Kind == ast.KindClassStaticBlockDeclaration ||
				ast.GetCombinedModifierFlags(parent)&ast.ModifierFlagsStatic != 0 {
				return arrayClassNonTarget
			}
			if ast.IsClassLike(parent) {
				if base := ast.GetClassExtendsHeritageElement(parent); base != nil {
					if class := classifyClassReference(ctx, base.AsExpressionWithTypeArguments().Expression, map[*ast.Symbol]bool{}, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
						return class
					}
					break
				}
				return arrayClassNonTarget
			}
		}
	}

	// getStaticValue runs before Unicorn's syntactic target/non-target checks.
	// Identifier and member expressions are intentionally excluded even when
	// eslint-utils can fold them; upstream keeps those shapes unknown. In
	// source-only files, calls take the guarded path below so tsgo's ambient
	// return types cannot classify arbitrary user calls.
	classifyArrays := targetNames.Has("Array")
	if classifyArrays && !state.useTypeInformation && ast.IsCallExpression(node) {
		if class := classifySourceOnlyStaticCall(ctx, node); class != arrayClassUnknown {
			return class
		}
	} else if classifyArrays && !ast.IsIdentifier(node) && !ast.IsAccessExpression(node) {
		// Keep source-only evaluation bounded. The shared evaluator is recursive;
		// repeatedly folding the same adversarial const chain here would otherwise
		// be both more permissive than eslint-utils and quadratic in practice.
		if state.useTypeInformation ||
			(!containsInvocationExpression(node) && isBoundedSourceStaticExpression(ctx, node)) {
			staticEvaluator := arrayReceiverStaticEvaluator(ctx)
			if isArray, known := staticEvaluator.EvalArrayValue(node); known {
				if isArray {
					return arrayClassTarget
				}
				return arrayClassNonTarget
			}
		}
	}
	if state.options.CheckClassSyntax && ast.IsNewExpression(node) {
		if class := classifyClassReference(ctx, node.Expression(), map[*ast.Symbol]bool{}, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
			return class
		}
	}
	if classifyArrays && isSyntacticArrayNode(node) {
		return arrayClassTarget
	}
	if isSyntacticTargetConstructor(node, targetNames) {
		return arrayClassTarget
	}
	if call, ok := MatchDotMethodCall(node, DotMethodCallOptions{}); ok {
		switch call.Property.Text() {
		case "from", "of":
			constructor := utils.ESTreeRuntimeExpression(call.Object)
			if ast.IsIdentifier(constructor) && IsTypedArrayName(constructor.Text()) {
				if targetNames.Has(constructor.Text()) {
					return arrayClassTarget
				}
				return arrayClassNonTarget
			}
		case "keys", "values", "entries", "getOwnPropertyNames", "getOwnPropertySymbols":
			if state.options.CheckArrayProducers && classifyArrays && NodeMatchesPath(call.Object, "Object") {
				return arrayClassTarget
			}
		case "copyWithin", "fill", "reverse", "sort", "toReversed", "toSorted", "toSpliced", "with":
			if state.options.CheckArrayProducers && targetNames == arrayTargets &&
				classifyArrayReceiverInner(ctx, call.Object, targetNames, nonTargetNames, state) == arrayClassTarget {
				return arrayClassTarget
			}
		}
	}

	if state.useTypeInformation && ctx.TypeChecker != nil {
		t := ctx.TypeChecker.GetTypeAtLocation(node)
		if class := classifyArrayType(ctx, t, targetNames, state.options); class != arrayClassUnknown {
			return class
		}
	}

	if isSyntacticNonArrayNode(node) {
		return arrayClassNonTarget
	}
	return arrayClassUnknown
}

func arrayReceiverStaticEvaluator(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	return rule.CachedByFile(ctx, arrayReceiverStaticEvaluatorFileCacheKey{}, func() *staticeval.StaticStringEvaluator {
		evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker, ctx.SourceFile, ctx.Refs,
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

const staticCallGlobalMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
const maxSourceStaticNodeCount = 256

// classifySourceOnlyStaticCall delegates value proofs to rslint's evaluator.
// This function only carries eslint-utils' missing policy: which built-ins may
// be called, which argument conversions can throw, and the result category.
func classifySourceOnlyStaticCall(
	ctx rule.RuleContext,
	node *ast.Node,
) arrayClass {
	call := node.AsCallExpression()
	if call == nil {
		return arrayClassUnknown
	}
	evaluator := arrayReceiverStaticEvaluator(ctx)
	if isArray, known := evaluator.EvalControlFlowArrayValue(node); known {
		if isArray {
			return arrayClassTarget
		}
		return arrayClassNonTarget
	}
	bounded := isBoundedSourceStaticExpression(ctx, node)
	root, method, builtin := staticBuiltinCall(ctx, call.Expression)
	if !bounded && !builtin {
		return arrayClassUnknown
	}
	arguments := node.Arguments()
	if !staticCallArgumentsKnown(ctx, evaluator, arguments) {
		return arrayClassUnknown
	}
	if bounded {
		if isArray, known := evaluator.EvalArrayValue(node); known {
			if isArray {
				return arrayClassTarget
			}
			return arrayClassNonTarget
		}
	}
	if builtin {
		switch {
		case method == "" && root == "Boolean":
			return arrayClassNonTarget
		case method == "" && (root == "Number" || root == "String" || root == "parseFloat"):
			if len(arguments) == 0 || canStaticallyConvertToString(evaluator, arguments[0]) {
				return arrayClassNonTarget
			}
		case method == "" && root == "parseInt":
			if (len(arguments) == 0 || canStaticallyConvertToString(evaluator, arguments[0])) &&
				(len(arguments) < 2 || IsStaticPrimitiveArgument(evaluator, arguments[1])) {
				return arrayClassNonTarget
			}
		case method == "" && (root == "isFinite" || root == "isNaN"):
			if len(arguments) == 0 || IsStaticPrimitiveArgument(evaluator, arguments[0]) {
				return arrayClassNonTarget
			}
		case method == "" && root == "BigInt":
			if len(arguments) > 0 && isStaticallyValidBigIntArgument(arguments[0]) {
				return arrayClassNonTarget
			}
		case method == "" && root == "Object":
			if len(arguments) == 0 {
				return arrayClassNonTarget
			}
			if isArray, known := evaluator.EvalArrayValue(arguments[0]); known {
				if isArray {
					return arrayClassTarget
				}
				return arrayClassNonTarget
			}
		case root == "Array" && method == "isArray":
			return arrayClassNonTarget
		case root == "Math" && isStaticMathMethod(method) && staticPrimitiveArguments(evaluator, arguments):
			return arrayClassNonTarget
		}
	}
	return arrayClassUnknown
}

// isBoundedSourceStaticExpression is a resource guard around the shared
// evaluator, not a second evaluator. Built-in globals are allowed; local value
// references stay on the recursive classifier's memoized path.
func isBoundedSourceStaticExpression(ctx rule.RuleContext, root *ast.Node) bool {
	stack := []*ast.Node{root}
	for visited := 0; len(stack) > 0; visited++ {
		if visited >= maxSourceStaticNodeCount {
			return false
		}
		last := len(stack) - 1
		node := stack[last]
		stack = stack[:last]
		if ast.IsIdentifier(node) && !utils.IsNonReferenceIdentifier(node) &&
			!isUnshadowedGlobal(ctx, node) {
			return false
		}
		node.ForEachChild(func(child *ast.Node) bool {
			stack = append(stack, child)
			return false
		})
	}
	return true
}

// Calls and constructions have their own source-only policies. Do not let a
// compound expression feed a nested invocation back into the generic
// evaluator and bypass its argument/global checks.
func containsInvocationExpression(root *ast.Node) bool {
	stack := []*ast.Node{root}
	for len(stack) > 0 {
		last := len(stack) - 1
		node := stack[last]
		stack = stack[:last]
		if ast.IsCallExpression(node) || ast.IsNewExpression(node) {
			return true
		}
		node.ForEachChild(func(child *ast.Node) bool {
			stack = append(stack, child)
			return false
		})
	}
	return false
}

func staticBuiltinCall(ctx rule.RuleContext, rawCallee *ast.Node) (root, method string, ok bool) {
	callee := ast.SkipOuterExpressions(rawCallee, ast.OEKParentheses|ast.OEKAssertions)
	if ast.IsIdentifier(callee) && isUnshadowedGlobal(ctx, callee) {
		return callee.AsIdentifier().Text, "", true
	}
	if !ast.IsAccessExpression(callee) {
		return "", "", false
	}
	object := ast.SkipParentheses(utils.AccessExpressionObject(callee))
	method, ok = utils.AccessExpressionStaticName(callee)
	if !ok || !ast.IsIdentifier(object) || !isUnshadowedGlobal(ctx, object) {
		return "", "", false
	}
	return object.AsIdentifier().Text, method, true
}

func staticCallArgumentsKnown(
	ctx rule.RuleContext,
	evaluator *staticeval.StaticStringEvaluator,
	arguments []*ast.Node,
) bool {
	for _, argument := range arguments {
		if ast.IsSpreadElement(argument) {
			return false
		}
		if isBigIntLiteral(argument) {
			continue
		}
		if !isBoundedSourceStaticExpression(ctx, argument) {
			return false
		}
		if _, known := evaluator.EvalValue(argument); !known {
			return false
		}
	}
	return true
}

func isBigIntLiteral(node *ast.Node) bool {
	node = ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKAssertions)
	return node != nil && node.Kind == ast.KindBigIntLiteral
}

func isStaticallyValidBigIntArgument(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKAssertions)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindBigIntLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword:
		return true
	case ast.KindNumericLiteral:
		value, ok := ecmascript.StringToNumber(utils.NormalizeNumericLiteral(node.Text()))
		return ok && !math.IsInf(value, 0) && !math.IsNaN(value) && value == math.Trunc(value)
	}
	return false
}

func canStaticallyConvertToString(evaluator *staticeval.StaticStringEvaluator, node *ast.Node) bool {
	if isBigIntLiteral(node) {
		return true
	}
	_, ok := evaluator.EvalToString(node)
	return ok
}

func staticPrimitiveArguments(evaluator *staticeval.StaticStringEvaluator, arguments []*ast.Node) bool {
	for _, argument := range arguments {
		if !IsStaticPrimitiveArgument(evaluator, argument) {
			return false
		}
	}
	return true
}

func isUnshadowedGlobal(ctx rule.RuleContext, identifier *ast.Node) bool {
	name := identifier.AsIdentifier().Text
	return ctx.Globals.Access(name).IsDeclared() && ctx.Refs != nil &&
		ctx.Refs.IsGlobalNameReference(identifier, name, staticCallGlobalMeaning)
}

func isStaticMathMethod(name string) bool {
	switch name {
	case "abs", "acos", "acosh", "asin", "asinh", "atan", "atan2", "atanh",
		"cbrt", "ceil", "clz32", "cos", "cosh", "exp", "expm1", "floor", "fround",
		"hypot", "imul", "log", "log10", "log1p", "log2", "max", "min",
		"pow", "round", "sign", "sin", "sinh", "sqrt", "tan", "tanh", "trunc":
		return true
	}
	return false
}

func classifyArrayIdentifier(
	ctx rule.RuleContext,
	idNode *ast.Node,
	targetNames, nonTargetNames *utils.Set[string],
	state *arrayReceiverWalkState,
) arrayClass {
	if ctx.Refs == nil || idNode == nil {
		return arrayClassUnknown
	}
	symbol := ctx.Refs.ResolveInFile(idNode)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return arrayClassUnknown
	}
	if state.visiting[symbol] {
		state.hitCycle = true
		return arrayClassUnknown
	}
	declaration := symbol.Declarations()[0]
	if declaration == nil {
		return arrayClassUnknown
	}
	if ast.IsVariableDeclaration(declaration) {
		if state.memo == nil {
			if !state.useTypeInformation {
				// Const initializer proofs are independent of where the binding is read.
				// Receiver policies and target types can produce different proofs.
				key := sourceOnlyArrayReceiverCacheKey{targetNames, nonTargetNames, state.options}
				state.memo = rule.CachedByFile(ctx, key, func() map[*ast.Symbol]arrayClass {
					return map[*ast.Symbol]arrayClass{}
				})
			} else {
				state.memo = map[*ast.Symbol]arrayClass{}
			}
		}
		if class, ok := state.memo[symbol]; ok {
			return class
		}
	}
	state.visiting[symbol] = true
	defer func() {
		delete(state.visiting, symbol)
	}()

	if state.useTypeInformation || state.options.ReadJSDoc {
		annotation := arrayBindingTypeAnnotation(declaration)
		var optional bool
		if state.options.ReadJSDoc && (declaration.Kind == ast.KindVariableDeclaration || declaration.Kind == ast.KindParameter) {
			annotation, optional = valueTypeAnnotation(ctx, declaration, true)
		}
		options := arrayTypeOptions(targetNames, nonTargetNames, state.options)
		class := ClassifyTypeAnnotation(ctx, annotation, options)
		if optional {
			return includeNullishSourceType(class, options)
		}
		// An explicit JSDoc annotation may deliberately leave the type unknown,
		// except a variadic `@param {...T}` on a rest parameter, which still
		// produces an array unless reassigned.
		if class != arrayClassUnknown || (state.options.ReadJSDoc && utils.IsJSDocSyntaxNode(annotation) &&
			(annotation.Kind != ast.KindJSDocVariadicType || !utils.IsRestParameterDeclaration(declaration))) {
			return class
		}
	}
	if state.options.CheckArrayProducers && targetNames.Has("Array") && utils.IsRestParameterDeclaration(declaration) && ast.IsIdentifier(declaration.Name()) &&
		!slices.ContainsFunc(ctx.Refs.References(symbol), utils.IsWriteReference) {
		return arrayClassTarget
	}
	if !ast.IsVariableDeclaration(declaration) {
		return arrayClassUnknown
	}
	declarationList := declaration.Parent
	variable := declaration.AsVariableDeclaration()
	if declarationList == nil || !ast.IsVariableDeclarationList(declarationList) ||
		(!state.useTypeInformation && (ast.IsVarUsing(declarationList) || ast.IsVarAwaitUsing(declarationList))) ||
		declarationList.Flags&ast.NodeFlagsConst == 0 || variable.Name() == nil ||
		!ast.IsIdentifier(variable.Name()) || variable.Initializer == nil {
		return arrayClassUnknown
	}
	previousCycle := state.hitCycle
	state.hitCycle = false
	class := classifyArrayReceiverInner(ctx, variable.Initializer, targetNames, nonTargetNames, state)
	cycled := state.hitCycle
	state.hitCycle = previousCycle || cycled
	// A cycle or a walk limit can make this query inconclusive.
	if state.memo != nil && !cycled && (state.useTypeInformation || class != arrayClassUnknown) {
		state.memo[symbol] = class
	}
	return class
}

// arrayBindingTypeAnnotation mirrors definition.name?.typeAnnotation in
// @typescript-eslint/scope-manager, whose Definition kinds carry a binding
// annotation only for variables and parameters. Function-like declarations are
// excluded because Node.Type() exposes their return type, which is not an
// annotation on the identifier binding. Class properties and interface members
// are not reachable here: the caller resolves a bare identifier, which never
// binds to one.
func arrayBindingTypeAnnotation(declaration *ast.Node) *ast.Node {
	if declaration == nil {
		return nil
	}
	switch declaration.Kind {
	case ast.KindVariableDeclaration, ast.KindParameter:
		return declaration.Type()
	default:
		return nil
	}
}

const factoryCalleeWrappers = ast.OEKParentheses | ast.OEKNonNullAssertions | ast.OEKSatisfies

func isAnyOrUnknownTypeAnnotation(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipTypeParentheses(node)
	return node != nil && (node.Kind == ast.KindAnyKeyword || node.Kind == ast.KindUnknownKeyword || node.Kind == ast.KindJSDocAllType)
}

const allTSExpressionWrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKSatisfies | ast.OEKNonNullAssertions | ast.OEKExpressionsWithTypeArguments

func hasExplicitTSType(node *ast.Node) bool {
	return node != nil && node.Type() != nil && !utils.IsJSDocSyntaxNode(node.Type())
}

// hasExplicitTSAssertion reports whether node is wrapped in a TypeScript `as`
// or `<T>` assertion, ignoring JSDoc `@type` casts reparsed in `.js` files.
func hasExplicitTSAssertion(node *ast.Node) bool {
	for node != nil {
		if ast.IsAssertionExpression(node) && hasExplicitTSType(node) {
			return true
		}
		switch node.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindSatisfiesExpression, ast.KindExpressionWithTypeArguments:
			node = node.Expression()
		default:
			return false
		}
	}
	return false
}

// A local factory's explicit return annotation is useful when source-only
// linting has no checker, or for JSDoc annotations that TypeScript ignores in
// `.ts` files. Explicit TypeScript annotations on a binding, a directly
// assigned function or assertion, or a parameter default take precedence over
// JSDoc, and defer to the TypeChecker when one is active so generics,
// overloads, and assertions resolve at the call site.
func classifyArrayFactoryReturn(ctx rule.RuleContext, callee *ast.Node, targetNames, nonTargetNames *utils.Set[string], state *arrayReceiverWalkState) arrayClass {
	return classifyArrayFactoryReturnInner(ctx, callee, targetNames, nonTargetNames, state, true)
}

func classifyArrayFactoryReturnInner(ctx rule.RuleContext, callee *ast.Node, targetNames, nonTargetNames *utils.Set[string], state *arrayReceiverWalkState, allowJSDoc bool) arrayClass {
	if callee == nil {
		return arrayClassUnknown
	}
	callee = ast.SkipOuterExpressions(callee, factoryCalleeWrappers)
	if callee == nil {
		return arrayClassUnknown
	}
	jsDocOnly := state.useTypeInformation && ctx.TypeChecker != nil
	if ast.IsAssertionExpression(callee) && hasExplicitTSType(callee) {
		if jsDocOnly {
			return arrayClassUnknown
		}
		return ClassifyTypeAnnotation(ctx, callableBindingReturnType(callee.Type()), arrayTypeOptions(targetNames, nonTargetNames, state.options))
	}
	if ast.IsIdentifier(callee) {
		if ctx.Refs == nil {
			return arrayClassUnknown
		}
		symbol := ctx.Refs.ResolveInFile(callee)
		if symbol == nil || len(symbol.Declarations()) != 1 || state.visiting[symbol] {
			return arrayClassUnknown
		}
		state.visiting[symbol] = true
		defer delete(state.visiting, symbol)
		declaration := symbol.Declarations()[0]
		if ast.IsVariableDeclaration(declaration) {
			initializer, ok := arrayReceiverStaticEvaluator(ctx).ResolveIdentifierInitializer(callee)
			if !ok && (declaration.AsVariableDeclaration().Initializer != nil || slices.ContainsFunc(ctx.Refs.References(symbol), utils.IsWriteReference)) {
				return arrayClassUnknown
			}
			if hasExplicitTSType(declaration) {
				if jsDocOnly {
					return arrayClassUnknown
				}
				return ClassifyTypeAnnotation(ctx, callableBindingReturnType(declaration.Type()), arrayTypeOptions(targetNames, nonTargetNames, state.options))
			}
			var directInit *ast.Node
			if ok {
				unwrapped := ast.SkipOuterExpressions(initializer, allTSExpressionWrappers)
				if state.options.ReadJSDoc && unwrapped != nil && ast.IsFunctionLike(unwrapped) && isAsyncOrGenerator(unwrapped) {
					return arrayClassUnknown
				}
				directInit = ast.SkipOuterExpressions(initializer, factoryCalleeWrappers)
				if directInit != nil && ast.IsFunctionLike(directInit) && len(directInit.TypeParameters()) != 0 {
					return arrayClassUnknown
				}
				if directInit != nil && ((ast.IsFunctionLike(directInit) && hasExplicitTSType(directInit)) ||
					(ast.IsAssertionExpression(directInit) && hasExplicitTSType(directInit))) {
					return classifyArrayFactoryReturnInner(ctx, directInit, targetNames, nonTargetNames, state, allowJSDoc)
				}
			}
			if allowJSDoc {
				if returnAnnotation := CallableReturnTypeAnnotation(ctx, declaration); returnAnnotation != nil {
					if jsDocOnly && !utils.IsJSDocSyntaxNode(returnAnnotation) {
						return arrayClassUnknown
					}
					return ClassifyTypeAnnotation(ctx, returnAnnotation, arrayTypeOptions(targetNames, nonTargetNames, state.options))
				}
			}
			if declaration.Type() != nil || !ok {
				return arrayClassUnknown
			}
			// Only a directly assigned function literal inherits JSDoc traversal;
			// following an identifier alias preserves explicit TS types only.
			nextAllowJSDoc := allowJSDoc && directInit != nil && ast.IsFunctionLike(directInit)
			return classifyArrayFactoryReturnInner(ctx, initializer, targetNames, nonTargetNames, state, nextAllowJSDoc)
		}
		if slices.ContainsFunc(ctx.Refs.References(symbol), utils.IsWriteReference) {
			return arrayClassUnknown
		}
		callee = declaration
	}
	if ast.IsFunctionLike(callee) || state.options.ReadJSDoc && ast.IsParameterDeclaration(callee) {
		if hasContextDependentFactoryReturn(callee, state.options.ReadJSDoc) {
			return arrayClassUnknown
		}
		if hasExplicitTSType(callee) {
			if jsDocOnly {
				return arrayClassUnknown
			}
			returnAnnotation := callee.Type()
			if ast.IsParameterDeclaration(callee) {
				if ast.HasQuestionToken(callee) {
					return arrayClassUnknown
				}
				returnAnnotation = callableBindingReturnType(returnAnnotation)
			}
			return ClassifyTypeAnnotation(ctx, returnAnnotation, arrayTypeOptions(targetNames, nonTargetNames, state.options))
		}
		if !allowJSDoc {
			return arrayClassUnknown
		}
		if ast.IsParameterDeclaration(callee) {
			if defaultInit := callee.Initializer(); defaultInit != nil {
				defaultValue := ast.SkipOuterExpressions(defaultInit, allTSExpressionWrappers)
				if (defaultValue != nil && ast.IsFunctionLike(defaultValue) && (isAsyncOrGenerator(defaultValue) || hasExplicitTSType(defaultValue))) ||
					hasExplicitTSAssertion(defaultInit) {
					return arrayClassUnknown
				}
			}
		}
		returnAnnotation := CallableReturnTypeAnnotation(ctx, callee)
		if jsDocOnly && !utils.IsJSDocSyntaxNode(returnAnnotation) {
			return arrayClassUnknown
		}
		return ClassifyTypeAnnotation(ctx, returnAnnotation, arrayTypeOptions(targetNames, nonTargetNames, state.options))
	}
	return arrayClassUnknown
}

// Syntax alone cannot instantiate generic type parameters, and JSDoc return
// annotations on async or generator functions do not reliably reflect the call
// result type.
func hasContextDependentFactoryReturn(node *ast.Node, checkAsyncOrGenerator bool) bool {
	return node != nil && ast.IsFunctionLike(node) &&
		(len(node.TypeParameters()) != 0 || checkAsyncOrGenerator && isAsyncOrGenerator(node))
}

func isSyntacticArrayNode(node *ast.Node) bool {
	if node.Kind == ast.KindArrayLiteralExpression {
		return true
	}
	if ast.IsCallExpression(node) {
		callee := ast.SkipParentheses(node.AsCallExpression().Expression)
		if callee == nil {
			return false
		}
		if ast.IsPropertyAccessExpression(callee) && !ast.IsOptionalChain(callee) {
			propertyAccess := callee.AsPropertyAccessExpression()
			object := ast.SkipParentheses(propertyAccess.Expression)
			name := propertyAccess.Name()
			if object != nil && ast.IsIdentifier(object) && object.AsIdentifier().Text == "Array" &&
				name != nil && ast.IsIdentifier(name) {
				method := name.AsIdentifier().Text
				return method == "from" || method == "of"
			}
			return false
		}
		return ast.IsIdentifier(callee) && callee.AsIdentifier().Text == "Array"
	}
	if ast.IsNewExpression(node) {
		callee := ast.SkipParentheses(node.AsNewExpression().Expression)
		return callee != nil && ast.IsIdentifier(callee) && callee.AsIdentifier().Text == "Array"
	}
	return false
}

func isSyntacticTargetConstructor(node *ast.Node, targetNames *utils.Set[string]) bool {
	if node == nil || !ast.IsNewExpression(node) {
		return false
	}
	callee := ast.SkipParentheses(node.AsNewExpression().Expression)
	if callee == nil || !ast.IsIdentifier(callee) {
		return false
	}
	name := callee.AsIdentifier().Text
	return targetNames.Has(name) && (name == "Array" || knownNonArrayNames.Has(name))
}

func isSyntacticNonArrayNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindNewExpression,
		ast.KindObjectLiteralExpression,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindClassExpression,
		ast.KindTemplateExpression,
		ast.KindNoSubstitutionTemplateLiteral:
		return true
	}
	return false
}

// classifyArrayType mirrors unicorn's getTypeScriptType by delegating to the
// shared type classifier. It takes no non-target name set: upstream ends with
// targetTypeNames.has(typeName) ? target : nonTarget, so a name that is not a
// target is already non-target. Name-based non-target matching belongs to the
// syntactic path, in classifyKnownArrayTypeName.
func arrayTypeOptions(targetNames, nonTargetNames *utils.Set[string], options ArrayReceiverOptions) TypeClassifierOptions {
	var heritage ast.SymbolFlags
	if options.CheckInterfaceHeritage {
		heritage |= ast.SymbolFlagsInterface
	}
	if options.CheckClassHeritage {
		heritage |= ast.SymbolFlagsClass | ast.SymbolFlagsInterface
	}
	return TypeClassifierOptions{
		TargetTypeNames:            targetNames,
		NonTargetTypeNames:         nonTargetNames,
		HeritageSymbolFlags:        heritage,
		AllowNullishInMixedUnion:   options.AllowNullishInMixedUnion,
		TreatMixedUnionAsNonTarget: options.TreatMixedUnionAsNonTarget,
		PreferKnownAnnotationNames: options.preferKnownAnnotationNames,
		TreatMixedUnionAsTarget:    options.treatMixedUnionAsTarget,
	}
}

func classifyArrayType(ctx rule.RuleContext, t *checker.Type, targetNames *utils.Set[string], options ArrayReceiverOptions) arrayClass {
	typeOptions := arrayTypeOptions(targetNames, nil, options)
	typeOptions.IsTargetType = func(t *checker.Type) bool {
		return targetNames.Has("Array") && checker.Checker_isArrayOrTupleType(ctx.TypeChecker, t)
	}
	return ClassifyType(ctx, t, typeOptions)
}
