package unicornutil

import (
	"math"
	"math/big"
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
	ConstOnlyBindings          bool // Follow only `const` bindings (excluding `using` / `await using`).
	ReadJSDoc                  bool
	TreatMixedUnionAsNonTarget bool
	UseTypeInformation         bool // Always consult annotations and TypeChecker, even in `.js` files.
	allowFalsyInMixedUnion     bool
	stripNullishExpressions    bool
	skipUnknownNewFallback     bool
	preferKnownAnnotationNames bool
	treatMixedUnionAsTarget    bool
}

// IsKnownNonArrayWithOptions applies rule-specific receiver policies to plain
// arrays (excluding typed arrays and keyed collections).
func IsKnownNonArrayWithOptions(ctx rule.RuleContext, node *ast.Node, options ArrayReceiverOptions) bool {
	class := classifyArrayReceiverWithOptions(ctx, node, arrayTargets, knownNonArrayNames, options)
	return class == arrayClassNonTarget || class == arrayClassNullish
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
	arrayClassFalsy     = typeFalsy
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

type arrayReceiverStaticEvaluatorFileCacheKey struct {
	hasTypeChecker bool
}
type arrayReceiverCacheKey struct {
	targetNames, nonTargetNames *utils.Set[string]
	options                     ArrayReceiverOptions
	useTypeInformation          bool
	hasTypeChecker              bool
}

type arrayReceiverWalkState struct {
	options            ArrayReceiverOptions
	useTypeInformation bool
	visitingBuf        [4]*ast.Symbol
	visitingLen        int
	visitingOverflow   []*ast.Symbol
	memo               map[*ast.Symbol]arrayClass
	depth              int
	steps              int
	hitCycle           bool
	hitLimit           bool
}

func (s *arrayReceiverWalkState) pushVisiting(symbol *ast.Symbol) bool {
	for i := range s.visitingLen {
		if s.visitingBuf[i] == symbol {
			return false
		}
	}
	if slices.Contains(s.visitingOverflow, symbol) {
		return false
	}
	if s.visitingLen < len(s.visitingBuf) {
		s.visitingBuf[s.visitingLen] = symbol
		s.visitingLen++
	} else {
		s.visitingOverflow = append(s.visitingOverflow, symbol)
	}
	return true
}

func (s *arrayReceiverWalkState) popVisiting() {
	if len(s.visitingOverflow) > 0 {
		s.visitingOverflow = s.visitingOverflow[:len(s.visitingOverflow)-1]
	} else {
		s.visitingLen--
	}
}

const (
	maxArrayReceiverDepth = 1024
	maxArrayReceiverSteps = 4096
)

// classifyArrayReceiver mirrors the syntactic short-circuits of unicorn's
// getType (array literals, Array()/new Array()/Array.from/Array.of), then falls
// back to a type-checker classification analogous to getTypeScriptType.
func classifyArrayReceiver(ctx rule.RuleContext, node *ast.Node, targetNames, nonTargetNames *utils.Set[string]) arrayClass {
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{
		useTypeInformation: true,
	})
}

func classifyArrayReceiverWithOptions(ctx rule.RuleContext, node *ast.Node, targetNames, nonTargetNames *utils.Set[string], options ArrayReceiverOptions) arrayClass {
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{
		useTypeInformation: options.UseTypeInformation || !isSourceOnlyFile(ctx),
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
	return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &arrayReceiverWalkState{})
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
	if state.depth >= maxArrayReceiverDepth ||
		state.steps >= maxArrayReceiverSteps {
		state.hitLimit = true
		return arrayClassUnknown
	}
	state.depth++
	state.steps++
	defer func() { state.depth-- }()

	// Unicorn deliberately ignores a satisfies annotation and classifies the
	// expression itself. Assertions are different: an informative annotation
	// wins, while any / unknown / const falls through to the wrapped expression;
	// other unresolved targets fall through to static value evaluation and the
	// TypeChecker on the assertion node itself (matching upstream's getType).
	if node.Kind == ast.KindSatisfiesExpression {
		return classifyArrayReceiverInner(
			ctx, node.AsSatisfiesExpression().Expression, targetNames, nonTargetNames, state,
		)
	}
	if node.Kind == ast.KindAsExpression || node.Kind == ast.KindTypeAssertionExpression {
		if state.useTypeInformation || state.options.ReadJSDoc && utils.IsJSDocTypeCastWrapper(node) {
			typeNode := node.Type()
			if state.options.ReadJSDoc && utils.IsJSDocTypeCastWrapper(node) {
				typeNode = adaptJSDocCastType(ctx, node)
			}
			if class := ClassifyTypeAnnotation(ctx, typeNode, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
				return class
			}
			if isTransparentAssertionTarget(typeNode) {
				return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
			}
		} else {
			return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
		}
	}
	if node.Kind == ast.KindNonNullExpression {
		return classifyArrayReceiverInner(ctx, node.Expression(), targetNames, nonTargetNames, state)
	}

	if state.options.stripNullishExpressions &&
		(node.Kind == ast.KindNullKeyword || node.Kind == ast.KindVoidExpression) {
		return arrayClassNullish
	}
	if state.options.allowFalsyInMixedUnion && isFalsyLiteralNode(node) {
		return arrayClassFalsy
	}
	if isDirectNonArrayExpression(node) {
		return arrayClassNonTarget
	}

	if ast.IsIdentifier(node) {
		if class := classifyArrayIdentifier(ctx, node, targetNames, nonTargetNames, state); class != arrayClassUnknown {
			return class
		}
		if state.options.stripNullishExpressions && node.Text() == "undefined" && isUnshadowedGlobal(ctx, node) {
			return arrayClassNullish
		}
		if state.options.allowFalsyInMixedUnion && node.Text() == "NaN" && isUnshadowedGlobal(ctx, node) {
			return arrayClassFalsy
		}
	}
	if ast.IsCallExpression(node) && !ast.IsOptionalChain(node) && (state.options.ReadJSDoc || (state.useTypeInformation && ctx.TypeChecker == nil)) {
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
			if class := classifyLogicalArrayReceiver(ctx, binary, targetNames, nonTargetNames, state); class != arrayClassUnknown {
				return class
			}
		}
	}
	if state.options.CheckClassSyntax && node.Kind == ast.KindThisKeyword {
		if class := classifyThisExpression(ctx, node, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
			return class
		}
	}
	if state.options.CheckClassSyntax && node.Kind == ast.KindSuperKeyword {
		if class := classifySuperExpression(ctx, node, arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
			return class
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
				if state.options.stripNullishExpressions || state.options.allowFalsyInMixedUnion {
					if value, ok := staticEvaluator.EvalValue(node); ok {
						if state.options.stripNullishExpressions && staticeval.IsNullishStaticValue(value) {
							return arrayClassNullish
						}
						if state.options.allowFalsyInMixedUnion && isFalsyStaticValue(value) {
							return arrayClassFalsy
						}
					}
				}
				return arrayClassNonTarget
			}
		}
	}
	if state.options.CheckClassSyntax && ast.IsNewExpression(node) {
		if class := classifyClassExpression(ctx, node.Expression(), arrayTypeOptions(targetNames, nonTargetNames, state.options)); class != arrayClassUnknown {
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

	if node.Kind == ast.KindNewExpression && !state.options.skipUnknownNewFallback {
		return arrayClassNonTarget
	}
	// TypeScript assertions are erased at runtime. When an assertion's target
	// type stays unresolved (e.g. without a TypeChecker), preserve the runtime
	// classification of syntactic non-array literals/objects and array nodes
	// without requiring every property or element to fold statically.
	if node.Kind == ast.KindAsExpression || node.Kind == ast.KindTypeAssertionExpression {
		if inner := utils.SkipAssertionsAndParens(node); inner != nil {
			if state.options.stripNullishExpressions &&
				(inner.Kind == ast.KindNullKeyword || inner.Kind == ast.KindVoidExpression) {
				return arrayClassNullish
			}
			if state.options.allowFalsyInMixedUnion && isFalsyLiteralNode(inner) {
				return arrayClassFalsy
			}
			if isDirectNonArrayExpression(inner) {
				return arrayClassNonTarget
			}
			if classifyArrays && isSyntacticArrayNode(inner) {
				return arrayClassTarget
			}
		}
	}
	return arrayClassUnknown
}

func classifyLogicalArrayReceiver(
	ctx rule.RuleContext,
	binary *ast.BinaryExpression,
	targetNames, nonTargetNames *utils.Set[string],
	state *arrayReceiverWalkState,
) arrayClass {
	operator := binary.OperatorToken.Kind
	switch operator {
	case ast.KindQuestionQuestionToken, ast.KindBarBarToken:
		rightClass := classifyArrayReceiverInner(ctx, binary.Right, targetNames, nonTargetNames, state)
		canStripLeft := rightClass == arrayClassTarget ||
			(state.options.stripNullishExpressions && rightClass == arrayClassNullish) ||
			(state.options.allowFalsyInMixedUnion && rightClass == arrayClassFalsy)
		if canStripLeft {
			leftOptions := state.options
			leftOptions.AllowNullishInMixedUnion = true
			leftOptions.stripNullishExpressions = true
			if operator == ast.KindBarBarToken {
				leftOptions.allowFalsyInMixedUnion = true
			}
			leftClass := classifyArrayReceiverWithChildOptions(ctx, binary.Left, targetNames, nonTargetNames, state, leftOptions)
			if leftClass == arrayClassNullish || (operator == ast.KindBarBarToken && leftClass == arrayClassFalsy) {
				return rightClass
			}
			if leftClass == arrayClassTarget || leftClass == arrayClassNonTarget ||
				leftOptions == state.options || !state.options.TreatMixedUnionAsNonTarget {
				return combineSourceTypeUnion(
					[]TypeClass{leftClass, rightClass},
					arrayTypeOptions(targetNames, nonTargetNames, state.options),
				)
			}
		}
		return combineSourceTypeUnion([]TypeClass{
			classifyArrayReceiverInner(ctx, binary.Left, targetNames, nonTargetNames, state),
			rightClass,
		}, arrayTypeOptions(targetNames, nonTargetNames, state.options))
	default:
		return combineSourceTypeUnion([]TypeClass{
			classifyArrayReceiverInner(ctx, binary.Left, targetNames, nonTargetNames, state),
			classifyArrayReceiverInner(ctx, binary.Right, targetNames, nonTargetNames, state),
		}, arrayTypeOptions(targetNames, nonTargetNames, state.options))
	}
}

func classifyArrayReceiverWithChildOptions(
	ctx rule.RuleContext,
	node *ast.Node,
	targetNames, nonTargetNames *utils.Set[string],
	state *arrayReceiverWalkState,
	options ArrayReceiverOptions,
) arrayClass {
	if options == state.options {
		return classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, state)
	}
	child := arrayReceiverWalkState{
		options:            options,
		useTypeInformation: state.useTypeInformation,
		visitingBuf:        state.visitingBuf,
		visitingLen:        state.visitingLen,
		depth:              state.depth,
		steps:              state.steps,
	}
	if len(state.visitingOverflow) > 0 {
		child.visitingOverflow = slices.Clone(state.visitingOverflow)
	}
	class := classifyArrayReceiverInner(ctx, node, targetNames, nonTargetNames, &child)
	state.steps = child.steps
	state.hitCycle = state.hitCycle || child.hitCycle
	state.hitLimit = state.hitLimit || child.hitLimit
	return class
}

func isFalsyStaticValue(value any) bool {
	switch v := value.(type) {
	case bool:
		return !v
	case string:
		return v == ""
	case *big.Int:
		return v != nil && v.Sign() == 0
	}
	if num, ok := staticeval.StaticNumberValue(value); ok {
		return num == 0 || math.IsNaN(num)
	}
	return false
}

func arrayReceiverStaticEvaluator(ctx rule.RuleContext) *staticeval.StaticStringEvaluator {
	return rule.CachedByFile(ctx, arrayReceiverStaticEvaluatorFileCacheKey{hasTypeChecker: ctx.TypeChecker != nil}, func() *staticeval.StaticStringEvaluator {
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
	callee := utils.ESTreeCallCallee(rawCallee)
	if callee == nil {
		return "", "", false
	}
	if ast.IsIdentifier(callee) && isUnshadowedGlobal(ctx, callee) {
		return callee.AsIdentifier().Text, "", true
	}
	if !ast.IsAccessExpression(callee) {
		return "", "", false
	}
	object := utils.ESTreeRuntimeExpression(utils.AccessExpressionObject(callee))
	method, ok = utils.AccessExpressionStaticName(callee)
	if !ok || object == nil || !ast.IsIdentifier(object) || !isUnshadowedGlobal(ctx, object) {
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
	return identifier.Flags&ast.NodeFlagsInWithStatement == 0 &&
		ctx.Globals.Access(name).IsDeclared() && ctx.Refs != nil &&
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
	declaration := symbol.Declarations()[0]
	if declaration == nil {
		return arrayClassUnknown
	}
	if ast.IsVariableDeclaration(declaration) {
		// Const initializer proofs are independent of where the binding is read.
		// Receiver policies and target types can produce different proofs.
		if state.memo == nil {
			key := arrayReceiverCacheKey{targetNames, nonTargetNames, state.options, state.useTypeInformation, ctx.TypeChecker != nil}
			state.memo = rule.CachedByFile(ctx, key, func() map[*ast.Symbol]arrayClass {
				return map[*ast.Symbol]arrayClass{}
			})
		}
		if class, ok := state.memo[symbol]; ok {
			return class
		}
	}
	if !state.pushVisiting(symbol) {
		state.hitCycle = true
		return arrayClassUnknown
	}
	defer state.popVisiting()

	if state.useTypeInformation || state.options.ReadJSDoc {
		annotation := arrayBindingTypeAnnotation(declaration)
		optional := hasNativeQuestionToken(declaration)
		if state.options.ReadJSDoc && (declaration.Kind == ast.KindVariableDeclaration || declaration.Kind == ast.KindParameter) {
			annotation, optional = valueTypeAnnotation(ctx, declaration, true)
		}
		// A variadic `@param {...T}` on a rest parameter still produces an array
		// unless reassigned, so skip JSDoc classification for that case.
		isVariadicRestParam := state.options.ReadJSDoc && annotation != nil &&
			annotation.Kind == ast.KindJSDocVariadicType && utils.IsRestParameterDeclaration(declaration)
		if !isVariadicRestParam {
			options := arrayTypeOptions(targetNames, nonTargetNames, state.options)
			class := ClassifyTypeAnnotation(ctx, annotation, options)
			if optional {
				return includeNullishSourceType(class, options)
			}
			// An explicit JSDoc annotation may deliberately leave the type unknown.
			if class != arrayClassUnknown || (state.options.ReadJSDoc && utils.IsJSDocSyntaxNode(annotation)) {
				return class
			}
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
		variable.Name() == nil || !ast.IsIdentifier(variable.Name()) || variable.Initializer == nil {
		return arrayClassUnknown
	}
	isConst := ast.IsVarConst(declarationList)
	if state.options.ConstOnlyBindings {
		if !isConst {
			return arrayClassUnknown
		}
	} else if !isConst && !ast.IsVarConstLike(declarationList) {
		return arrayClassUnknown
	}
	prevCycle, prevLimit := state.hitCycle, state.hitLimit
	state.hitCycle, state.hitLimit = false, false
	var class arrayClass
	if !isConst {
		// For `using` / `await using` resource bindings, check class ancestry
		// before ruling out a constructor initializer so disposable Array
		// subclasses keep reporting while non-array resources remain guarded.
		initOptions := state.options
		initOptions.CheckClassHeritage = true
		initOptions.CheckClassSyntax = true
		initOptions.skipUnknownNewFallback = true
		class = classifyArrayReceiverWithChildOptions(ctx, variable.Initializer, targetNames, nonTargetNames, state, initOptions)
	} else {
		class = classifyArrayReceiverInner(ctx, variable.Initializer, targetNames, nonTargetNames, state)
	}
	subCycle, subLimit := state.hitCycle, state.hitLimit
	state.hitCycle = prevCycle || subCycle
	state.hitLimit = prevLimit || subLimit
	// A cycle or a walk limit can make this query inconclusive.
	if state.memo != nil && !subCycle && !subLimit {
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

const allTSExpressionWrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKSatisfies | ast.OEKNonNullAssertions | ast.OEKExpressionsWithTypeArguments

// A local factory's explicit return annotation is useful when source-only
// linting has no checker, or for JSDoc annotations that TypeScript ignores in
// `.ts` files. Explicit TypeScript annotations on a binding, a directly
// assigned function, or a parameter default take precedence over JSDoc, and
// defer to the TypeChecker when one is active so generics, overloads, and
// assertions resolve at the call site.
func classifyArrayFactoryReturn(ctx rule.RuleContext, callee *ast.Node, targetNames, nonTargetNames *utils.Set[string], state *arrayReceiverWalkState) arrayClass {
	// At the call site, strip parentheses and synthetic JavaScript JSDoc cast
	// wrappers only, requiring a bare identifier (matching Unicorn's
	// getTypeFromFunctionCall): authored TypeScript wrappers like `load!()`,
	// `(load satisfies T)()`, `(load as T)()`, and IIFEs must not consult JSDoc.
	callee = utils.ESTreeCallCallee(callee)
	if callee == nil || !ast.IsIdentifier(callee) {
		return arrayClassUnknown
	}
	return classifyArrayFactoryReturnInner(ctx, callee, targetNames, nonTargetNames, state, true)
}

func classifyArrayFactoryReturnInner(ctx rule.RuleContext, callee *ast.Node, targetNames, nonTargetNames *utils.Set[string], state *arrayReceiverWalkState, allowJSDoc bool) arrayClass {
	if ctx.Refs == nil || callee == nil || !ast.IsIdentifier(callee) {
		return arrayClassUnknown
	}
	symbol := ctx.Refs.ResolveInFile(callee)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return arrayClassUnknown
	}
	if !state.pushVisiting(symbol) {
		state.hitCycle = true
		return arrayClassUnknown
	}
	defer state.popVisiting()
	declaration := symbol.Declarations()[0]
	if declaration == nil {
		return arrayClassUnknown
	}
	for _, ref := range ctx.Refs.References(symbol) {
		if ref != declaration.Name() && utils.IsWriteReference(ref) {
			return arrayClassUnknown
		}
	}
	options := arrayTypeOptions(targetNames, nonTargetNames, state.options)
	jsDocOnly := state.useTypeInformation && ctx.TypeChecker != nil
	// Legacy IsKnownNonIndexedCollection calls without a checker (ReadJSDoc=false)
	// retain direct callable binding and alias resolution for no-useless-length-check.
	legacyNoCheckerFactory := !state.options.ReadJSDoc && state.useTypeInformation && ctx.TypeChecker == nil

	if declaration.Kind != ast.KindFunctionDeclaration && utils.ESTreeType(declaration) != nil {
		if legacyNoCheckerFactory && !hasNativeQuestionToken(declaration) {
			return ClassifyTypeAnnotation(ctx, callableBindingReturnType(utils.ESTreeType(declaration)), options)
		}
		return arrayClassUnknown
	}

	var functionNode *ast.Node
	var aliasTarget *ast.Node
	switch declaration.Kind {
	case ast.KindFunctionDeclaration:
		functionNode = declaration
	case ast.KindVariableDeclaration:
		rawInit := declaration.AsVariableDeclaration().Initializer
		if rawInit != nil && isAsyncOrGenerator(ast.SkipOuterExpressions(rawInit, allTSExpressionWrappers)) {
			return arrayClassUnknown
		}
		if init := unwrapFactoryInitializer(rawInit); init != nil {
			if ast.IsFunctionLike(init) {
				functionNode = init
			} else if legacyNoCheckerFactory && ast.IsIdentifier(init) {
				aliasTarget = init
			}
		}
	case ast.KindParameter:
		if !state.options.ReadJSDoc {
			return arrayClassUnknown
		}
		if rawInit := declaration.Initializer(); rawInit != nil {
			defaultValue := ast.SkipOuterExpressions(rawInit, allTSExpressionWrappers)
			if isAsyncOrGenerator(defaultValue) || hasExplicitTSAssertion(rawInit) ||
				(defaultValue != nil && ast.IsFunctionLike(defaultValue) && utils.ESTreeType(defaultValue) != nil) {
				return arrayClassUnknown
			}
		}
	default:
		return arrayClassUnknown
	}

	if functionNode != nil {
		if hasContextDependentFactoryReturn(functionNode) {
			return arrayClassUnknown
		}
		if ret := utils.ESTreeType(functionNode); ret != nil {
			if jsDocOnly {
				return arrayClassUnknown
			}
			return ClassifyTypeAnnotation(ctx, ret, options)
		}
	}

	if !allowJSDoc {
		if aliasTarget != nil {
			return classifyArrayFactoryReturnInner(ctx, aliasTarget, targetNames, nonTargetNames, state, false)
		}
		return arrayClassUnknown
	}

	readJSDoc := state.options.ReadJSDoc || legacyNoCheckerFactory
	if readJSDoc && (ast.IsVariableDeclaration(declaration) || ast.IsParameterDeclaration(declaration)) {
		if annotation, optional := valueTypeAnnotation(ctx, declaration, true); annotation != nil {
			if optional {
				return arrayClassUnknown
			}
			return ClassifyTypeAnnotation(ctx, callableBindingReturnType(annotation), options)
		}
	}
	if aliasTarget != nil {
		return classifyArrayFactoryReturnInner(ctx, aliasTarget, targetNames, nonTargetNames, state, false)
	}
	if functionNode != nil && readJSDoc {
		return ClassifyTypeAnnotation(ctx, CallableReturnTypeAnnotation(ctx, functionNode), options)
	}
	return arrayClassUnknown
}

// unwrapFactoryInitializer strips only non-asserting transparent wrappers
// (`satisfies`, `!`, parens, and JSDoc casts), preserving authored `as`/`<T>`
// assertions that can widen or replace a factory's return type.
func unwrapFactoryInitializer(node *ast.Node) *ast.Node {
	for node != nil {
		node = utils.ESTreeRuntimeExpression(node)
		if node == nil {
			return nil
		}
		if node.Kind == ast.KindSatisfiesExpression || node.Kind == ast.KindNonNullExpression {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

// isTransparentAssertionTarget reports whether an assertion type (`any`,
// `unknown`, JSDoc `*`, or `const`) leaves the wrapped expression's
// classification intact when syntactic type classification returns unknown.
func isTransparentAssertionTarget(typeNode *ast.Node) bool {
	if typeNode == nil {
		return false
	}
	typeNode = ast.SkipTypeParentheses(typeNode)
	switch typeNode.Kind {
	case ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindJSDocAllType:
		return true
	case ast.KindTypeReference:
		typeName := typeNode.AsTypeReferenceNode().TypeName
		return typeName != nil && ast.IsIdentifier(typeName) && typeName.AsIdentifier().Text == "const"
	}
	return false
}

// Syntax alone cannot use a return annotation to classify the result of an
// async, generator, or generic function call.
func hasContextDependentFactoryReturn(node *ast.Node) bool {
	return node != nil && ast.IsFunctionLike(node) && (isAsyncOrGenerator(node) || len(utils.ESTreeTypeParameters(node)) != 0)
}

func isSyntacticArrayNode(node *ast.Node) bool {
	if node.Kind == ast.KindArrayLiteralExpression {
		return true
	}
	if ast.IsCallExpression(node) && !ast.IsOptionalChain(node) {
		callee := utils.ESTreeCallCallee(node.AsCallExpression().Expression)
		if callee == nil {
			return false
		}
		if ast.IsPropertyAccessExpression(callee) && !ast.IsOptionalChain(callee) {
			propertyAccess := callee.AsPropertyAccessExpression()
			object := utils.ESTreeRuntimeExpression(propertyAccess.Expression)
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
		callee := utils.ESTreeRuntimeExpression(node.AsNewExpression().Expression)
		return callee != nil && ast.IsIdentifier(callee) && callee.AsIdentifier().Text == "Array"
	}
	return false
}

func isSyntacticTargetConstructor(node *ast.Node, targetNames *utils.Set[string]) bool {
	if node == nil || !ast.IsNewExpression(node) {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(node.AsNewExpression().Expression)
	if callee == nil || !ast.IsIdentifier(callee) {
		return false
	}
	name := callee.AsIdentifier().Text
	return targetNames.Has(name) && (name == "Array" || knownNonArrayNames.Has(name))
}

// isDirectNonArrayExpression matches syntactic expressions that can never
// evaluate to an Array or TypedArray, avoiding unnecessary static evaluation
// and type-checker queries on literals, object/function/class expressions, and
// template literals.
func isDirectNonArrayExpression(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindObjectLiteralExpression,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindClassExpression,
		ast.KindTemplateExpression,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindStringLiteral,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindRegularExpressionLiteral:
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
		allowFalsyInMixedUnion:     options.allowFalsyInMixedUnion,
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

type thisBindingKind uint8

const (
	thisBindingUnknown thisBindingKind = iota
	thisBindingExplicitType
	thisBindingClass
	thisBindingStaticOrObject
)

func resolveThisBinding(node *ast.Node) (thisBindingKind, *ast.Node) {
	if node == nil || node.Parent == nil {
		return thisBindingUnknown, nil
	}
	container := ast.GetThisContainer(node, false, false)
	if container == nil {
		return thisBindingUnknown, nil
	}
	switch container.Kind {
	case ast.KindClassStaticBlockDeclaration:
		return thisBindingStaticOrObject, nil
	case ast.KindPropertyDeclaration:
		if ast.HasStaticModifier(container) {
			return thisBindingStaticOrObject, nil
		}
		if container.Parent != nil && ast.IsClassLike(container.Parent) {
			return thisBindingClass, container.Parent
		}
		return thisBindingUnknown, nil
	case ast.KindConstructor:
		if container.Parent != nil && ast.IsClassLike(container.Parent) {
			return thisBindingClass, container.Parent
		}
		return thisBindingUnknown, nil
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		if thisType := explicitThisParameterType(container); thisType != nil {
			return thisBindingExplicitType, thisType
		}
		if container.Parent == nil {
			return thisBindingUnknown, nil
		}
		if container.Parent.Kind == ast.KindObjectLiteralExpression {
			return thisBindingStaticOrObject, nil
		}
		if ast.IsClassLike(container.Parent) {
			if ast.HasStaticModifier(container) {
				return thisBindingStaticOrObject, nil
			}
			return thisBindingClass, container.Parent
		}
		return thisBindingUnknown, nil
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
		if thisType := explicitThisParameterType(container); thisType != nil {
			return thisBindingExplicitType, thisType
		}
		if container.Kind == ast.KindFunctionExpression {
			if prop := utils.ESTreeParent(container); prop != nil &&
				prop.Kind == ast.KindPropertyAssignment &&
				utils.ESTreeRuntimeExpression(prop.Initializer()) == container &&
				prop.Parent != nil && prop.Parent.Kind == ast.KindObjectLiteralExpression {
				return thisBindingStaticOrObject, nil
			}
		}
		return thisBindingUnknown, nil
	default:
		return thisBindingUnknown, nil
	}
}

func explicitThisParameterType(fn *ast.Node) *ast.Node {
	thisParam := ast.GetThisParameter(fn)
	if thisParam == nil || thisParam.Type() == nil || utils.IsJSDocSyntaxNode(thisParam) {
		return nil
	}
	// `this: this` preserves the enclosing class/object receiver.
	if ast.SkipTypeParentheses(thisParam.Type()).Kind == ast.KindThisType {
		return nil
	}
	return thisParam.Type()
}

func resolveSuperBinding(node *ast.Node) (thisBindingKind, *ast.Node) {
	if node == nil || node.Parent == nil {
		return thisBindingUnknown, nil
	}
	container := ast.GetSuperContainer(node, false)
	if container == nil {
		return thisBindingUnknown, nil
	}
	if container.Kind == ast.KindClassStaticBlockDeclaration || ast.HasStaticModifier(container) {
		return thisBindingStaticOrObject, nil
	}
	if container.Parent != nil && ast.IsClassLike(container.Parent) {
		if base := ast.GetClassExtendsHeritageElement(container.Parent); base != nil {
			return thisBindingClass, base.AsExpressionWithTypeArguments().Expression
		}
		return thisBindingStaticOrObject, nil
	}
	return thisBindingUnknown, nil
}

func classifyThisExpression(ctx rule.RuleContext, node *ast.Node, options TypeClassifierOptions) arrayClass {
	kind, target := resolveThisBinding(node)
	switch kind {
	case thisBindingExplicitType:
		return ClassifyTypeAnnotation(ctx, target, options)
	case thisBindingClass:
		return classifyClassExpression(ctx, target, options)
	case thisBindingStaticOrObject:
		return arrayClassNonTarget
	default:
		return arrayClassUnknown
	}
}

func classifySuperExpression(ctx rule.RuleContext, node *ast.Node, options TypeClassifierOptions) arrayClass {
	kind, target := resolveSuperBinding(node)
	switch kind {
	case thisBindingClass:
		return classifyClassExpression(ctx, target, options)
	case thisBindingStaticOrObject:
		return arrayClassNonTarget
	default:
		return arrayClassUnknown
	}
}
