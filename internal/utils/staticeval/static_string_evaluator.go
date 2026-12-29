package staticeval

import (
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/evaluator"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// StaticStringEvaluator folds expressions to static JavaScript values and exposes
// string/property-name conversions to callers. It wraps tsgo's evaluator and adds
// stable local variable resolution through the TypeChecker. Internal values such
// as Symbols stay typed until a conversion boundary instead of being stringified.
// Create one evaluator per linted file; it keeps write-reference and recursion
// state for that file.
type StaticStringEvaluator struct {
	// GlobalAccess optionally supplies the rule context's configured globals.
	// When nil, unshadowed standard globals are assumed to be available.
	GlobalAccess func(string) utils.GlobalAccess
	// HasBlockFunctionCopy accounts for implicit bindings missing from the binder.
	HasBlockFunctionCopy   func(*ast.Node, string) bool
	typeChecker            *checker.Checker
	sourceFile             *ast.SourceFile
	referenceResolver      StaticReferenceResolver
	evaluator              evaluator.Evaluator
	primitiveConstantsOnly bool
	allowLiteralOwnMembers bool
	requirePureEvaluation  bool
	resolveIdentifiers     bool
	resolving              map[*ast.Symbol]bool
	evaluation             *staticEvaluationState
	scratchEvaluation      staticEvaluationState
	referenceFlagsComputed bool
	probing                bool
	needsReferenceScan     bool
	inForeignFile          bool
	referenceFlags         map[*ast.Symbol]staticReferenceFlags
	storedReferences       map[*ast.Symbol][]staticReferenceTransfer
	markedReferences       map[*ast.Node]staticReferenceFlags
	trackCallEscapes       bool
	escapeFacts            *staticEscapeFacts
	capturePoint           *ast.Node
	arrayPrototypeMutated  bool
	stringPrototypeMutated bool
	objectPrototypeMutated bool
}

func NewStaticStringEvaluator(typeChecker *checker.Checker) *StaticStringEvaluator {
	return NewStaticStringEvaluatorWithSourceFile(typeChecker, nil)
}

func NewStaticStringEvaluatorWithSourceFile(typeChecker *checker.Checker, sourceFile *ast.SourceFile) *StaticStringEvaluator {
	return NewStaticStringEvaluatorWithReferenceResolver(typeChecker, sourceFile, nil)
}

// StaticReferenceResolver is the subset of rule.RefStore used by the evaluator.
// Supplying it reuses the linter's binder-based symbol resolution while the
// evaluator performs its single mutation scan.
type StaticReferenceResolver interface {
	Resolve(node *ast.Node) *ast.Symbol
}

func NewStaticStringEvaluatorWithReferenceResolver(
	typeChecker *checker.Checker,
	sourceFile *ast.SourceFile,
	referenceResolver StaticReferenceResolver,
) *StaticStringEvaluator {
	if referenceResolver != nil {
		if value := reflect.ValueOf(referenceResolver); value.Kind() == reflect.Pointer && value.IsNil() {
			referenceResolver = nil
		}
	}
	staticEvaluator := &StaticStringEvaluator{
		typeChecker:        typeChecker,
		sourceFile:         sourceFile,
		referenceResolver:  referenceResolver,
		resolveIdentifiers: true,
		resolving:          map[*ast.Symbol]bool{},
	}
	staticEvaluator.evaluator = evaluator.NewEvaluator(staticEvaluator.evaluateEntity, ast.OEKAssertions)
	return staticEvaluator
}

// Isolate evaluation state while preserving the same name lookup rules.
func (e *StaticStringEvaluator) fresh() *StaticStringEvaluator {
	view := NewStaticStringEvaluatorWithReferenceResolver(e.typeChecker, e.sourceFile, e.referenceResolver)
	view.GlobalAccess = e.GlobalAccess
	view.HasBlockFunctionCopy = e.HasBlockFunctionCopy
	view.primitiveConstantsOnly = e.primitiveConstantsOnly
	view.allowLiteralOwnMembers = e.allowLiteralOwnMembers
	view.requirePureEvaluation = e.requirePureEvaluation
	view.resolveIdentifiers = e.resolveIdentifiers
	return view
}

// NewStaticStringEvaluatorWithPrimitiveConstants allows local constants
// without carrying object identity across reads. An alias can mutate an
// object after initialization, including changing its then method.
func NewStaticStringEvaluatorWithPrimitiveConstants(typeChecker *checker.Checker, file *ast.SourceFile, refs StaticReferenceResolver) *StaticStringEvaluator {
	// A prototype passed to another function can acquire a getter
	// even if the write is not made through a direct built-in call.
	e := NewStaticStringEvaluatorWithCallEscapes(typeChecker, file, refs)
	e.primitiveConstantsOnly = true
	return e
}

// NewStaticStringEvaluatorWithCallEscapes adds conservative object-escape
// tracking for consumers that need to trust a computed key after earlier calls.
// Ordinary evaluators retain their existing contract for consumers evaluating
// arguments before the inspected call executes.
func NewStaticStringEvaluatorWithCallEscapes(typeChecker *checker.Checker, sourceFile *ast.SourceFile, referenceResolver StaticReferenceResolver) *StaticStringEvaluator {
	staticEvaluator := NewStaticStringEvaluatorWithReferenceResolver(typeChecker, sourceFile, referenceResolver)
	staticEvaluator.trackCallEscapes = true
	return staticEvaluator
}

// NewStaticStringEvaluatorWithoutScope mirrors eslint-utils getStaticValue
// when no initial scope is supplied: literal expressions can still be folded,
// but identifiers (including built-in globals) cannot be resolved.
func NewStaticStringEvaluatorWithoutScope() *StaticStringEvaluator {
	staticEvaluator := NewStaticStringEvaluator(nil)
	staticEvaluator.resolveIdentifiers = false
	return staticEvaluator
}

// NewStaticStringEvaluatorForLiteralKeys folds primitive expressions and own
// data property reads on fresh literals without assuming prototype lookups,
// method calls, or object coercions use builtins.
func NewStaticStringEvaluatorForLiteralKeys() *StaticStringEvaluator {
	e := NewStaticStringEvaluatorWithoutScope()
	e.primitiveConstantsOnly = true
	e.allowLiteralOwnMembers = true
	return e
}

// NewStaticStringEvaluatorForPureLiteralKeys folds literal key expressions only
// when the entire expression—including discarded comma/void operands,
// unselected conditional/logical branches, and every element/property of
// evaluated literals—is a pure, non-throwing, engine-deterministic literal
// computation (rejecting assignments, array spreads, prototype lookups, and
// implementation-approximated Number exponentiation). Use this when a fix
// replaces or removes the key expression instead of merely inspecting its name.
func NewStaticStringEvaluatorForPureLiteralKeys() *StaticStringEvaluator {
	e := NewStaticStringEvaluatorForLiteralKeys()
	e.requirePureEvaluation = true
	return e
}

type staticNullValue struct{}
type staticUndefinedValue struct{}

// Keep folded numbers in tsgo's representation, including its JS arithmetic.
type staticNumberValue = jsnum.Number

// staticStringNode keeps literal strings backed by their existing AST node so
// nested aggregate evaluation doesn't allocate an interface box per literal.
type staticStringNode ast.Node

// staticRegExpNode keeps a regular-expression literal backed by its AST node.
// It is private because callers only observe its static properties or String
// conversion, never a host-language regexp object.
type staticRegExpNode ast.Node

// staticObjectValue and staticArrayValue hold folded object and array literals
// so member access and JavaScript's default string coercion can be modeled.
type staticObjectValue struct {
	property        staticObjectProperty
	extraProperties []staticObjectProperty
	propertyCount   int
	prototype       any
	prototypeSet    bool
}

type staticObjectProperty struct {
	name  string
	value any
}

type staticArrayValue struct {
	length int
	// Nil slots are holes; reading or iterating a hole produces undefined.
	inline   [2]any
	overflow []any
}

type staticReferenceFlags uint8

const (
	staticReferenceWrite staticReferenceFlags = 1 << iota
	staticReferencePropertyMutation
	// A nested write can reach values held in a fresh object or array. A write
	// to the container itself cannot mutate values copied into that container.
	staticReferenceNestedMutation
	// An unknown call can retain references, invoke callbacks, and mutate
	// objects reachable through the values it receives.
	staticReferenceCallEscape
	staticReferenceCallReceiver
)

// objectPassThroughMethods are the `Object` methods that return their argument
// unchanged, so folding can see through them.
var objectPassThroughMethods = map[string]bool{
	"freeze":            true,
	"preventExtensions": true,
	"seal":              true,
}

// Static evaluation must not turn a compact expression into an unbounded
// allocation. The limit is deliberately much larger than a useful diagnostic
// message while still bounding nested Array#join coercion.
const maxStaticStringLength = 1 << 20

// Nested spreads can expand a short expression into a much larger array.
const maxStaticArrayLength = 1 << 16

const maxStaticObjectProperties = 1 << 16

type staticEvalResult struct {
	value any
	ok    bool
}

// StaticEvalValueKind classifies a static evaluation result for callers that
// only need to distinguish strings from known non-strings and unknown values.
type StaticEvalValueKind uint8

const (
	StaticEvalUnknown StaticEvalValueKind = iota
	StaticEvalString
	StaticEvalNonString
)

// Eval returns the static string value of node, if it can be determined. It
// covers the string-producing subset of ESLint's getStaticValue that rules use
// for computed property names, key arguments, constructor arguments, and other
// string-only rule inputs. It includes nested conditionals, logical
// short-circuiting, String(), String.raw, and local variables with stable
// initializers.
func (staticEvaluator *StaticStringEvaluator) Eval(node *ast.Node) (string, bool) {
	if staticEvaluator == nil || node == nil {
		return "", false
	}
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return "", false
	}
	switch expr.Kind {
	case ast.KindStringLiteral:
		return expr.AsStringLiteral().Text, true
	case ast.KindNoSubstitutionTemplateLiteral:
		return expr.AsNoSubstitutionTemplateLiteral().Text, true
	case ast.KindIdentifier:
		if !staticEvaluator.resolveIdentifiers {
			return "", false
		}
		name := expr.AsIdentifier().Text
		if (name == "undefined" || name == "Infinity" || name == "NaN") && staticEvaluator.isBuiltinIdentifier(expr, name) {
			return "", false
		}
		init, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(expr)
		if !ok || staticEvaluator.resolving[symbol] {
			return "", false
		}
		unwrapped := utils.SkipAssertionsAndParens(init)
		if unwrapped == nil || isIntrinsicallyNonStringNode(unwrapped) {
			return "", false
		}
		if isConst {
			switch unwrapped.Kind {
			case ast.KindStringLiteral:
				return unwrapped.AsStringLiteral().Text, true
			case ast.KindNoSubstitutionTemplateLiteral:
				return unwrapped.AsNoSubstitutionTemplateLiteral().Text, true
			}
		}
	default:
		if isIntrinsicallyNonStringNode(expr) {
			return "", false
		}
		if expr.Kind == ast.KindCallExpression {
			if callee := utils.SkipAssertionsAndParens(expr.AsCallExpression().Expression); callee != nil && ast.IsAccessExpression(callee) {
				if name, ok := utils.AccessExpressionStaticName(callee); ok && name == "slice" &&
					!staticEvaluator.mayEvaluateToStringReceiver(utils.AccessExpressionObject(callee)) {
					return "", false
				}
			}
		}
	}
	result := staticEvaluator.evalValue(expr)
	if !result.ok {
		return "", false
	}
	return staticValueAsString(result.value)
}

// EvalToString returns JavaScript's String conversion of a statically known
// value. This matches eslint-utils getStringIfConstant after getStaticValue has
// evaluated an expression.
func (staticEvaluator *StaticStringEvaluator) EvalToString(node *ast.Node) (string, bool) {
	if staticEvaluator == nil || node == nil {
		return "", false
	}
	result := staticEvaluator.evalCoercionOperand(node)
	if !result.ok {
		return "", false
	}
	return staticValueToString(result.value)
}

// EvalAccessExpressionName returns the string property name of a member access.
// Computed keys use this evaluator's scope and JavaScript String conversion;
// private names and unknown keys have no string name. Use a no-scope evaluator
// for eslint-utils ReferenceTracker semantics, which never resolves key identifiers.
func (staticEvaluator *StaticStringEvaluator) EvalAccessExpressionName(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if node.Kind == ast.KindElementAccessExpression {
		return staticEvaluator.EvalToString(node.AsElementAccessExpression().ArgumentExpression)
	}
	return utils.AccessExpressionStaticName(node)
}

// EvalPropertyName returns the string name of an object/class property or
// binding key. It extends utils.GetStaticPropertyName with computed-expression
// evaluation and the template keys unwrapped by tsgo's binding helpers.
// Non-computed identifiers are names, never variable references.
func (staticEvaluator *StaticStringEvaluator) EvalPropertyName(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	switch node.Kind {
	case ast.KindComputedPropertyName:
		return staticEvaluator.EvalToString(node.AsComputedPropertyName().Expression)
	case ast.KindNoSubstitutionTemplateLiteral:
		return utils.GetStaticExpressionValue(node)
	default:
		return utils.GetStaticPropertyName(node)
	}
}

// EvalValue returns the static value of node if it can be determined, regardless
// of its type. It allows rules to check if a value is statically known to be a
// non-string (like a boolean or number).
func (staticEvaluator *StaticStringEvaluator) EvalValue(node *ast.Node) (any, bool) {
	if staticEvaluator == nil || node == nil {
		return nil, false
	}
	result := staticEvaluator.evalValue(node)
	if !result.ok {
		return nil, false
	}
	if value, ok := staticValueAsString(result.value); ok {
		return value, true
	}
	return result.value, true
}

// StaticPlainObjectOnlyProperty reads the sole own property of a folded object
// with the default prototype. Repeated keys count as one property, with the
// value of the last assignment.
func StaticPlainObjectOnlyProperty(value any, name string) (any, bool) {
	object, ok := value.(*staticObjectValue)
	if !ok || object.propertyCount == 0 || object.prototypeSet ||
		ecmascript.CompareStrings(object.property.name, name) != 0 {
		return nil, false
	}
	propertyValue := object.property.value
	for _, property := range object.extraProperties {
		if ecmascript.CompareStrings(property.name, name) != 0 {
			return nil, false
		}
		propertyValue = property.value
	}
	if text, ok := staticValueAsString(propertyValue); ok {
		return text, true
	}
	return propertyValue, true
}

// IsStringCoerciblePrimitive excludes Symbol, which throws during
// implicit string conversion even though it is a valid property key.
func IsStringCoerciblePrimitive(value any) bool {
	kind := staticValueKindOf(value)
	return kind != staticKindUnknown && kind != staticKindSymbol
}

// IsNonThenableStaticValue requires a primitive or a known own data property.
// An absent property could leave an inherited then method or getter visible.
func IsNonThenableStaticValue(value any) bool {
	if object, ok := value.(*staticObjectValue); ok {
		then, own := staticObjectOwnProperty(object, "then")
		return own && IsPrimitiveStaticValue(then)
	}
	return IsPrimitiveStaticValue(value)
}

// BindingFacts describes receiver safety and which initializers are skipped
// on every input. Keys and assignment destinations still need evaluation.
type BindingFacts struct {
	Safe            bool
	SkippedDefaults map[*ast.Node]bool
}

// EvalBinding checks a pattern against the source or, in a for-of loop,
// against every element of the source.
func (e *StaticStringEvaluator) EvalBinding(pattern, source *ast.Node, forOf bool) BindingFacts {
	var facts BindingFacts
	facts.Safe = e.everyBindingInput(source, func(value any) bool {
		if !forOf {
			return e.canDestructureValue(pattern, value, &facts)
		}
		array, ok := e.bindingElements(value)
		if !ok {
			return false
		}
		for i := range array.length {
			if !e.canDestructureValue(pattern, array.element(i), &facts) {
				return false
			}
		}
		return true
	})
	if !facts.Safe {
		return BindingFacts{}
	}
	return facts
}

func (e *StaticStringEvaluator) everyBindingInput(source *ast.Node, accepts func(any) bool) bool {
	source = ast.SkipOuterExpressions(source, ast.OEKAll)
	if ast.IsConditionalExpression(source) {
		cond := source.AsConditionalExpression()
		if test := e.evalValue(cond.Condition); test.ok {
			if truthy, known := staticValueTruthy(test.value); known {
				if truthy {
					return e.everyBindingInput(cond.WhenTrue, accepts)
				}
				return e.everyBindingInput(cond.WhenFalse, accepts)
			}
		}
		return e.everyBindingInput(cond.WhenTrue, accepts) && e.everyBindingInput(cond.WhenFalse, accepts)
	}
	input := e.evalValue(source)
	return input.ok && accepts(input.value)
}

func (e *StaticStringEvaluator) bindingElements(value any) (*staticArrayValue, bool) {
	if e.hasModifiedIterator(value) {
		return nil, false
	}
	if array, ok := value.(*staticArrayValue); ok {
		return array, true
	}
	text, ok := staticValueAsString(value)
	if !ok {
		return nil, false
	}
	items, ok := appendStaticStringElements(nil, text)
	if !ok {
		return nil, false
	}
	return staticArrayFromValues(items), true
}

// Own data properties shadow inherited getters, even when their value
// is undefined. Use the evaluator's standard prototype assumptions for
// a missing key only if the reference analysis found no mutation.
func (e *StaticStringEvaluator) bindingProperty(value any, key string) staticEvalResult {
	if !e.primitiveConstantsOnly {
		return staticMemberValue(value, key)
	}
	switch v := value.(type) {
	case *staticObjectValue:
		if item, own := staticObjectOwnProperty(v, key); own {
			return staticEvalResult{value: item, ok: true}
		}
		if !v.prototypeSet {
			e.ensureReferenceFlags()
			if e.objectPrototypeMutated {
				return staticEvalResult{}
			}
			return staticDefaultObjectMember(key)
		}
		if v.prototype == nil {
			return staticEvalResult{value: staticUndefinedValue{}, ok: true}
		}
		return e.bindingProperty(v.prototype, key)
	case *staticArrayValue:
		if index, ok := staticArrayIndex(key); ok && index < v.length {
			item, own := v.ownElement(index)
			if own {
				return staticEvalResult{value: item, ok: true}
			}
		}
	}
	// Strings have own indexed code units. Arrays and strings have
	// their own length, and a RegExp has its own lastIndex.
	member := staticPrototypeMemberValue(value, key)
	if member.ok && staticValueUndefined(member.value) {
		e.ensureReferenceFlags()
		if e.objectPrototypeMutated || e.hasModifiedIterator(value) {
			return staticEvalResult{}
		}
	}
	return member
}

func (e *StaticStringEvaluator) canDestructureValue(pattern *ast.Node, value any, facts *BindingFacts) bool {
	if staticValueNullish(value) {
		return false
	}
	arrayPattern := ast.IsArrayBindingPattern(pattern) || ast.IsArrayLiteralExpression(pattern)
	var array *staticArrayValue
	if arrayPattern {
		var ok bool
		array, ok = e.bindingElements(value)
		if !ok {
			return false
		}
	}
	object, _ := value.(*staticObjectValue)
	customPrototype := object != nil && object.prototypeSet && object.prototype != nil
	for i, element := range ast.GetElementsOfBindingOrAssignmentPattern(pattern) {
		target := ast.GetTargetOfBindingOrAssignmentElement(element)
		nested := target != nil && (ast.IsBindingPattern(target) || ast.IsArrayLiteralExpression(target) || ast.IsObjectLiteralExpression(target))
		init := element
		if ast.IsPropertyAssignment(init) {
			init = init.Initializer()
		}
		var fallback *ast.Node
		switch {
		case ast.IsBindingElement(init):
			fallback = init.Initializer()
		case ast.IsShorthandPropertyAssignment(init):
			fallback = init.AsShorthandPropertyAssignment().ObjectAssignmentInitializer
		case ast.IsAssignmentExpression(init, true):
			fallback = init.AsBinaryExpression().Right
		}
		if !nested && fallback == nil && !customPrototype && (arrayPattern || !e.primitiveConstantsOnly) {
			continue
		}
		var item any
		switch {
		case ast.GetRestIndicatorOfBindingOrAssignmentElement(element) != nil:
			if !arrayPattern {
				// Object rest copies own enumerable properties only.
				continue
			}
			// Array rest constructs a fresh array, even when empty.
			var rest []any
			for j := i; j < array.length; j++ {
				rest = append(rest, array.element(j))
			}
			item = staticArrayFromValues(rest)
		case arrayPattern:
			item = staticUndefinedValue{}
			if i < array.length {
				item = array.element(i)
			}
		default:
			key, ok := e.EvalPropertyName(ast.TryGetPropertyNameOfBindingOrAssignmentElement(element))
			var member staticEvalResult
			if ok {
				member = e.bindingProperty(value, key)
			}
			if !member.ok && (e.primitiveConstantsOnly || customPrototype) {
				return false
			}
			if member.ok {
				item = member.value
			}
		}
		// An unknown item leaves the default reachable. Its value is
		// required for receiver safety only when the target is nested.
		if fallback != nil {
			if facts.SkippedDefaults == nil {
				facts.SkippedDefaults = make(map[*ast.Node]bool)
			}
			skipped, seen := facts.SkippedDefaults[fallback]
			// A nested default has the same source for every undefined
			// input. Its first visit checked all possible results.
			if nested && seen && !skipped && staticValueUndefined(item) {
				continue
			}
			facts.SkippedDefaults[fallback] = (!seen || skipped) && item != nil && !staticValueUndefined(item)
		}
		if !nested {
			continue
		}
		if item == nil {
			return false
		}
		if staticValueUndefined(item) {
			if fallback == nil || !e.everyBindingInput(fallback, func(value any) bool {
				return e.canDestructureValue(target, value, facts)
			}) {
				return false
			}
		} else if !e.canDestructureValue(target, item, facts) {
			return false
		}
	}
	return true
}

// EvalArrayValue classifies a statically known value by whether it is an
// array. The second result is false when the expression cannot be folded. It
// keeps the evaluator's private aggregate representation encapsulated while
// allowing callers that mirror eslint-utils' getStaticValue + Array.isArray
// pattern to distinguish arrays from other known values.
func (staticEvaluator *StaticStringEvaluator) EvalArrayValue(node *ast.Node) (isArray bool, known bool) {
	if staticEvaluator == nil || node == nil {
		return false, false
	}
	result := staticEvaluator.evalValue(node)
	if !result.ok {
		return false, false
	}
	_, isArray = result.value.(*staticArrayValue)
	return isArray, true
}

// EvalStringValue returns a string without boxing it into an interface, or
// classifies the result as a known non-string or an unknown value.
func (staticEvaluator *StaticStringEvaluator) EvalStringValue(node *ast.Node) (string, StaticEvalValueKind) {
	if staticEvaluator == nil || node == nil {
		return "", StaticEvalUnknown
	}

	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return "", StaticEvalUnknown
	}
	switch node.Kind {
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text, StaticEvalString
	case ast.KindNoSubstitutionTemplateLiteral:
		return node.AsNoSubstitutionTemplateLiteral().Text, StaticEvalString
	case ast.KindCallExpression:
		if ast.IsOptionalChain(node) {
			break
		}
		if value, matched, ok := staticEvaluator.evalArrayJoin(node); matched {
			if ok {
				return value, StaticEvalString
			}
			return "", StaticEvalUnknown
		}
	}

	result := staticEvaluator.evalValue(node)
	if !result.ok {
		return "", StaticEvalUnknown
	}
	if value, ok := staticValueAsString(result.value); ok {
		return value, StaticEvalString
	}
	return "", StaticEvalNonString
}

func (staticEvaluator *StaticStringEvaluator) evalUncachedValue(node *ast.Node) staticEvalResult {
	// A call or property read can yield an arbitrary value. Even a fresh
	// literal can inherit a property, and global constructors are writable.
	// Literal-key evaluators (allowLiteralOwnMembers) narrow this to allow own
	// data property reads and pure nullish optional member short-circuits on
	// fresh literals.
	if staticEvaluator.primitiveConstantsOnly {
		if !staticEvaluator.allowLiteralOwnMembers {
			if ast.IsAccessExpression(node) || ast.IsCallExpression(node) || ast.IsTaggedTemplateExpression(node) || ast.IsOptionalChain(node) {
				return staticEvalResult{}
			}
		} else if ast.IsCallExpression(node) || ast.IsTaggedTemplateExpression(node) {
			return staticEvalResult{}
		}
	}
	if staticEvaluator.evaluation.optionalChainShortCircuits(node, staticEvaluator) {
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}

	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return staticEvalResult{value: (*staticStringNode)(node), ok: true}
	case ast.KindRegularExpressionLiteral:
		return staticEvalResult{value: (*staticRegExpNode)(node), ok: true}
	case ast.KindBigIntLiteral:
		text := strings.TrimSuffix(node.Text(), "n")
		if len(text) > maxStaticBigIntBits {
			return staticEvalResult{}
		}
		value, ok := ecmascript.StringToBigInt(text)
		return staticEvalResult{value: value, ok: ok && value.BitLen() <= maxStaticBigIntBits}
	case ast.KindTrueKeyword:
		return staticEvalResult{value: true, ok: true}
	case ast.KindFalseKeyword:
		return staticEvalResult{value: false, ok: true}
	case ast.KindNullKeyword:
		return staticEvalResult{value: staticNullValue{}, ok: true}
	case ast.KindUndefinedKeyword:
		if !staticEvaluator.resolveIdentifiers {
			return staticEvalResult{}
		}
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	case ast.KindIdentifier:
		return staticEvaluator.evalIdentifier(node)
	case ast.KindTemplateExpression:
		return staticEvaluator.evalTemplateExpression(node, false)
	case ast.KindBinaryExpression:
		return staticEvaluator.evalBinaryExpression(node)
	case ast.KindPrefixUnaryExpression:
		return staticEvaluator.evalPrefixUnaryExpression(node)
	case ast.KindConditionalExpression:
		return staticEvaluator.evalConditionalExpression(node)
	case ast.KindVoidExpression:
		if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(node.Expression()).ok {
			return staticEvalResult{}
		}
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	case ast.KindTypeOfExpression:
		operand := staticEvaluator.evalValue(node.Expression())
		if !operand.ok {
			return staticEvalResult{}
		}
		var name string
		switch staticValueKindOf(operand.value) {
		case staticKindString:
			name = "string"
		case staticKindNumber:
			name = "number"
		case staticKindBigInt:
			name = "bigint"
		case staticKindBoolean:
			name = "boolean"
		case staticKindUndefined:
			name = "undefined"
		case staticKindNull:
			name = "object"
		default:
			if staticValueIsAggregate(operand.value) {
				name = "object"
			}
		}
		return staticEvalResult{value: name, ok: name != ""}
	case ast.KindObjectLiteralExpression:
		if result := staticEvaluator.evalObjectLiteral(node); result.ok {
			return result
		}
	case ast.KindArrayLiteralExpression:
		if result := staticEvaluator.evalArrayLiteral(node); result.ok {
			return result
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if !staticEvaluator.primitiveConstantsOnly {
			if result := staticEvaluator.evalWellKnownSymbolMember(node); result.ok {
				return result
			}
		}
		return staticEvaluator.evalMemberAccess(node)
	case ast.KindCallExpression:
		return staticEvaluator.evalCallExpression(node)
	case ast.KindTaggedTemplateExpression:
		return staticEvaluator.evalStringRawTag(node)
	case ast.KindThisKeyword,
		ast.KindSuperKeyword,
		ast.KindNewExpression,
		ast.KindAwaitExpression,
		ast.KindYieldExpression,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment,
		ast.KindSpreadElement:
		return staticEvalResult{}
	}

	return staticEvaluator.evalWithTsgo(node)
}

// MayEvaluateToString is a conservative negative syntactic filter for
// StaticStringEvaluator.Eval. It returns false only for expression forms whose
// values are intrinsically non-string in ECMAScript/TypeScript; unknown and
// future syntax returns true so extending the evaluator cannot introduce false
// negatives.
func MayEvaluateToString(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	return node != nil && !isIntrinsicallyNonStringNode(node)
}

func isIntrinsicallyNonStringNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindObjectLiteralExpression,
		ast.KindArrayLiteralExpression,
		ast.KindRegularExpressionLiteral,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression,
		ast.KindPrefixUnaryExpression,
		ast.KindPostfixUnaryExpression,
		ast.KindDeleteExpression,
		ast.KindVoidExpression,
		ast.KindSpreadElement,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment:
		return true
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return true
		}
		switch binary.OperatorToken.Kind {
		case ast.KindMinusToken,
			ast.KindAsteriskToken,
			ast.KindSlashToken,
			ast.KindPercentToken,
			ast.KindAsteriskAsteriskToken,
			ast.KindBarToken,
			ast.KindAmpersandToken,
			ast.KindCaretToken,
			ast.KindLessThanLessThanToken,
			ast.KindGreaterThanGreaterThanToken,
			ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken,
			ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken,
			ast.KindGreaterThanEqualsToken,
			ast.KindInKeyword,
			ast.KindInstanceOfKeyword:
			return true
		}
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) evalCallExpression(node *ast.Node) staticEvalResult {
	callee := utils.SkipAssertionsAndParens(node.AsCallExpression().Expression)
	if callee == nil {
		return staticEvalResult{}
	}
	if callee.Kind == ast.KindIdentifier {
		if !staticEvaluator.resolveIdentifiers {
			return staticEvalResult{}
		}
		name := callee.AsIdentifier().Text
		switch name {
		case "String":
			if result := staticEvaluator.evalStringCall(node); result.ok {
				return result
			}
			if staticEvaluator.isBuiltinIdentifier(callee, "String") {
				return staticEvalResult{}
			}
		case "Boolean", "Number", "parseInt", "parseFloat", "isNaN", "isFinite":
			if result := staticEvaluator.evalNumericBuiltinCall(node); result.ok {
				return result
			}
			if staticEvaluator.isBuiltinIdentifier(callee, name) {
				return staticEvalResult{}
			}
		default:
			init, _, _, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(callee)
			if !ok {
				return staticEvalResult{}
			}
			unwrappedInit := utils.SkipAssertionsAndParens(init)
			if unwrappedInit == nil || (unwrappedInit.Kind != ast.KindIdentifier && !ast.IsAccessExpression(unwrappedInit)) {
				return staticEvalResult{}
			}
		}
		if result := staticEvaluator.evalSymbolCall(node); result.ok {
			return result
		}
		if name != "Boolean" && name != "Number" && name != "parseInt" && name != "parseFloat" && name != "isNaN" && name != "isFinite" {
			if result := staticEvaluator.evalNumericBuiltinCall(node); result.ok {
				return result
			}
		}
		if name != "String" {
			if result := staticEvaluator.evalStringCall(node); result.ok {
				return result
			}
		}
		return staticEvalResult{}
	}
	if ast.IsAccessExpression(callee) {
		if result := staticEvaluator.evalSymbolCall(node); result.ok {
			return result
		}
		if result := staticEvaluator.evalNumericBuiltinCall(node); result.ok {
			return result
		}
		if result := staticEvaluator.evalBuiltinStaticCall(node); result.ok {
			return result
		}
		if result := staticEvaluator.evalArrayJoinCall(node); result.ok {
			return result
		}
		return staticEvaluator.evalObjectPassThroughCall(node)
	}
	return staticEvaluator.evalObjectPassThroughCall(node)
}

func (staticEvaluator *StaticStringEvaluator) evalIdentifier(node *ast.Node) staticEvalResult {
	if !staticEvaluator.resolveIdentifiers {
		return staticEvalResult{}
	}
	if ast.IsIdentifier(node) {
		name := node.Text()
		if (name == "undefined" || name == "Infinity" || name == "NaN") && staticEvaluator.isBuiltinIdentifier(node, name) {
			switch name {
			case "undefined":
				return staticEvalResult{value: staticUndefinedValue{}, ok: true}
			case "Infinity":
				return staticEvalResult{value: staticNumberValue(math.Inf(1)), ok: true}
			case "NaN":
				return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
			}
		}
	}
	initializer, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !ok || staticEvaluator.resolving[symbol] {
		return staticEvalResult{}
	}
	staticEvaluator.resolving[symbol] = true
	defer delete(staticEvaluator.resolving, symbol)
	defer staticEvaluator.restoreNodeFile(staticEvaluator.enterNodeFile(initializer))
	if staticEvaluator.primitiveConstantsOnly {
		result := staticEvaluator.evalValue(initializer)
		if result.ok && IsPrimitiveStaticValue(result.value) {
			return result
		}
		return staticEvalResult{}
	}
	aggregateInit := isAggregateLiteral(initializer)
	if aggregateInit {
		if !isConst && staticEvaluator.hasWrites(symbol) || staticEvaluator.hasPropertyMutation(symbol) {
			return staticEvalResult{}
		}
		if result := staticEvaluator.capturedInitializer(initializer, symbol); result.ok {
			return result
		}
	}
	result := staticEvaluator.evalValue(initializer)
	// A primitive read can predate a call that invalidated its source.
	// Only retry at initialization if folding actually needed escape facts.
	if !result.ok && !aggregateInit && staticEvaluator.escapeFacts != nil {
		result = staticEvaluator.capturedInitializer(initializer, symbol)
	}
	if !result.ok {
		return staticEvalResult{}
	}
	if !isConst && !aggregateInit {
		if !staticEvaluator.referenceFlagsComputed && staticEvaluator.evaluation != nil {
			state := staticEvaluator.evaluation
			state.pendingWrites = append(state.pendingWrites, symbol)
		} else if staticEvaluator.hasWrites(symbol) {
			return staticEvalResult{}
		}
	}
	if staticValueIsAggregate(result.value) &&
		!aggregateInit && staticEvaluator.hasPropertyMutation(symbol) {
		return staticEvalResult{}
	}
	return result
}

func isAggregateLiteral(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	return node != nil && (node.Kind == ast.KindObjectLiteralExpression ||
		node.Kind == ast.KindArrayLiteralExpression ||
		node.Kind == ast.KindRegularExpressionLiteral)
}

// ResolveContainerInitializer follows stable aliases and checks whether the
// contents of the initializer are still available at this read.
func (e *StaticStringEvaluator) ResolveContainerInitializer(node *ast.Node) (*ast.Node, bool) {
	return e.resolveContainerInitializer(node, node, nil, false)
}

// ResolveCallArgument checks a container when the callee uses it, after all
// arguments have been evaluated. Binding captures the reference, so changes
// between binding and invocation still count.
func (e *StaticStringEvaluator) ResolveCallArgument(node, call *ast.Node) (*ast.Node, bool) {
	point := call.Expression()
	if args := call.Arguments(); len(args) != 0 {
		point = args[len(args)-1]
	}
	return e.resolveContainerInitializer(node, point, node.Parent, false)
}

// HasBuiltinArrayMethods checks both the prototype and the instance at the
// method read. Changes to objects in the list cannot replace its methods.
func (e *StaticStringEvaluator) HasBuiltinArrayMethods(node *ast.Node) bool {
	if !e.ensureReferenceFlags() || e.arrayPrototypeMutated {
		return false
	}
	init, unchanged := e.resolveContainerInitializer(node, node, nil, true)
	return unchanged && ast.IsArrayLiteralExpression(init)
}

func (e *StaticStringEvaluator) resolveContainerInitializer(node, point, capture *ast.Node, shallow bool) (*ast.Node, bool) {
	if e == nil || node == nil {
		return nil, false
	}
	nodeSF := ast.GetSourceFileOfNode(node)
	if nodeSF == nil || (e.sourceFile != nil && nodeSF != e.sourceFile) {
		return nil, false
	}
	if !canCaptureAt(point) {
		point = nil
	}
	node = utils.SkipAssertionsAndParens(node)
	unchanged := true
	seen := make(map[*ast.Symbol]bool)
	for {
		if ast.IsCallExpression(node) {
			// Freezing or sealing a list preserves its elements. Check
			// mutations through aliases on either side of the call.
			if arg, ok := e.objectPassThroughArgument(node); ok {
				node = utils.SkipAssertionsAndParens(arg)
				continue
			}
		}
		if !ast.IsIdentifier(node) {
			break
		}
		init, symbol, ok := e.resolveIdentifierInitializer(node)
		if !ok || seen[symbol] || ast.GetSourceFileOfNode(init) != nodeSF {
			return nil, false
		}
		seen[symbol] = true
		unchanged = unchanged && !e.hasPropertyMutationAt(symbol, point, capture, shallow)
		node = utils.SkipAssertionsAndParens(init)
	}
	return node, unchanged
}

// ResolveIdentifierInitializer resolves an identifier to a stable variable
// initializer in the same source file: const bindings, or let/var bindings
// with no write references in the current source file. It returns false for
// cross-file bindings, destructuring, using bindings, ambiguous symbols, or
// files where let/var writes cannot be checked.
func (staticEvaluator *StaticStringEvaluator) ResolveIdentifierInitializer(node *ast.Node) (*ast.Node, bool) {
	if staticEvaluator == nil || node == nil {
		return nil, false
	}
	nodeSF := ast.GetSourceFileOfNode(node)
	if nodeSF == nil || (staticEvaluator.sourceFile != nil && nodeSF != staticEvaluator.sourceFile) {
		return nil, false
	}
	initializer, _, ok := staticEvaluator.resolveIdentifierInitializer(node)
	if !ok || ast.GetSourceFileOfNode(initializer) != nodeSF {
		return nil, false
	}
	return initializer, true
}

// ResolveInitializerAcrossFiles resolves an identifier to its single
// non-ambient variable initializer, including declarations in other source
// files.
//
// When sameFile is true, the binding satisfies ResolveIdentifierInitializer's
// same-file stability contract (const, or let/var with no writes in the
// current source file) and initializer belongs to the evaluator's source file.
//
// When sameFile is false, initializer belongs to a foreign source file whose
// writes and mutations are not scanned. Callers must only use foreign
// initializers for conservative fail-closed safety guards and must never pass
// them to source-file-scoped APIs (such as ctx.Refs, source-file text slicing,
// or byte-offset comparisons). Wrap any evaluator queries on a foreign
// initializer or its descendants in InNodeFile.
func (staticEvaluator *StaticStringEvaluator) ResolveInitializerAcrossFiles(node *ast.Node) (initializer *ast.Node, sameFile bool, ok bool) {
	if staticEvaluator == nil || node == nil {
		return nil, false, false
	}
	prevForeign := staticEvaluator.enterNodeFile(node)
	defer staticEvaluator.restoreNodeFile(prevForeign)
	init, symbol, isConst, resolved := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !resolved {
		return nil, false, false
	}
	initSF := ast.GetSourceFileOfNode(init)
	if initSF == nil {
		return nil, false, false
	}
	localSF := staticEvaluator.sourceFile
	if localSF == nil {
		localSF = ast.GetSourceFileOfNode(node)
	}
	if initSF == localSF {
		if !isConst && staticEvaluator.hasWrites(symbol) {
			return nil, false, false
		}
		return init, true, true
	}
	return init, false, true
}

// InNodeFile temporarily aligns file-local hook isolation with node's source
// file while fn executes, restoring the previous state on return. Callers
// inspecting a foreign AST node returned by ResolveInitializerAcrossFiles must
// wrap evaluator queries on that node or its descendants in InNodeFile.
func (staticEvaluator *StaticStringEvaluator) InNodeFile(node *ast.Node, fn func()) {
	if staticEvaluator == nil {
		fn()
		return
	}
	prev := staticEvaluator.enterNodeFile(node)
	defer staticEvaluator.restoreNodeFile(prev)
	fn()
}

func (staticEvaluator *StaticStringEvaluator) resolveIdentifierInitializer(node *ast.Node) (*ast.Node, *ast.Symbol, bool) {
	initializer, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !ok {
		return nil, nil, false
	}
	if !isConst && staticEvaluator.hasWrites(symbol) {
		return nil, nil, false
	}
	return initializer, symbol, true
}

func (staticEvaluator *StaticStringEvaluator) resolveIdentifierInitializerUnchecked(node *ast.Node) (*ast.Node, *ast.Symbol, bool, bool) {
	if staticEvaluator == nil || (staticEvaluator.typeChecker == nil && staticEvaluator.referenceResolver == nil) {
		return nil, nil, false, false
	}

	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil || expr.Kind != ast.KindIdentifier {
		return nil, nil, false, false
	}

	symbol := staticEvaluator.readSymbol(expr)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return nil, nil, false, false
	}

	declarationNode := symbol.Declarations()[0]
	if declarationNode == nil || declarationNode.Kind != ast.KindVariableDeclaration ||
		declarationNode.Flags&ast.NodeFlagsAmbient != 0 ||
		staticEvaluator.isShadowedByMergedContainer(expr, declarationNode, symbol) {
		return nil, nil, false, false
	}

	declaration := declarationNode.AsVariableDeclaration()
	if declaration == nil || declaration.Initializer == nil || !isIdentifierWithText(declaration.Name(), expr.AsIdentifier().Text) {
		return nil, nil, false, false
	}

	declarationList := declarationNode.Parent
	if declarationList == nil || declarationList.Kind != ast.KindVariableDeclarationList {
		return nil, nil, false, false
	}
	isConst := ast.IsVarConst(declarationList)
	if staticEvaluator.primitiveConstantsOnly && (!isConst ||
		isExportedNamespaceVar(declarationNode) ||
		!sameSourceFile(declarationNode, expr) ||
		declarationNode.End() > expr.Pos() || isAggregateLiteral(declaration.Initializer)) {
		return nil, nil, false, false
	}
	if ast.IsVarUsing(declarationList) || ast.IsVarAwaitUsing(declarationList) {
		return nil, nil, false, false
	}
	return declaration.Initializer, symbol, isConst, true
}

// isExportedNamespaceVar reports whether decl is an exported TypeScript
// namespace variable, which compiles to a mutable property on the namespace
// object even when declared with `const`.
func isExportedNamespaceVar(decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Parent == nil {
		return false
	}
	varStmt := decl.Parent.Parent
	return varStmt != nil && varStmt.Kind == ast.KindVariableStatement &&
		varStmt.Parent != nil && varStmt.Parent.Kind == ast.KindModuleBlock &&
		varStmt.ModifierFlags()&ast.ModifierFlagsExport != 0
}

// isShadowedByMergedContainer reports whether expr inside a TypeScript
// namespace or enum may be shadowed by a merged or augmented member that
// single-file lookup cannot see. When decl == nil, expr is a global builtin
// identifier checked against container members.
func (staticEvaluator *StaticStringEvaluator) isShadowedByMergedContainer(expr, decl *ast.Node, symbol *ast.Symbol) bool {
	container := findEnclosingMergedContainer(expr.Parent)
	if container == nil {
		return false
	}
	if decl != nil && (ast.IsNodeDescendantOf(decl, container) ||
		symbol != nil && container.Symbol() != nil && symbol.Parent() == container.Symbol()) {
		return false
	}
	if staticEvaluator.typeChecker != nil {
		if decl != nil {
			if staticEvaluator.referenceResolver == nil || staticEvaluator.inForeignFile {
				// readSymbol already resolved expr via the type checker.
				return false
			}
			tcSym := utils.GetReferenceSymbol(expr, staticEvaluator.typeChecker)
			return tcSym == nil || !slices.Contains(tcSym.Declarations(), decl)
		}
		tcSym := utils.GetReferenceSymbol(expr, staticEvaluator.typeChecker)
		return tcSym != nil && tcSym.Parent() != nil && tcSym.Parent().Name() != ast.InternalSymbolNameGlobal
	}
	sf := staticEvaluator.sourceFile
	if sf == nil {
		sf = ast.GetSourceFileOfNode(expr)
	}
	name := expr.Text()
	for cur := container; cur != nil; cur = findEnclosingMergedContainer(cur.Parent) {
		if decl != nil && (ast.IsNodeDescendantOf(decl, cur) ||
			symbol != nil && cur.Symbol() != nil && symbol.Parent() == cur.Symbol()) {
			return false
		}
		if sym := cur.Symbol(); sym != nil && sym.Exports() != nil && sym.Exports().Get(name) != nil {
			return true
		}
		if isExternallyMergeableContainer(cur, sf) {
			return true
		}
	}
	return false
}

func findEnclosingMergedContainer(node *ast.Node) *ast.Node {
	for cur := node; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindModuleDeclaration || cur.Kind == ast.KindEnumDeclaration {
			return cur
		}
	}
	return nil
}

// isExternallyMergeableContainer reports whether a namespace, enum, or module
// augmentation sits at file/namespace level where another file can merge or
// augment members (e.g. global scripts, exported/re-exported/aliased
// namespaces and enums, or `declare module "..."`). `declare global` itself
// does not inject module-local shadowing over module-scope bindings.
func isExternallyMergeableContainer(container *ast.Node, sourceFile *ast.SourceFile) bool {
	if container == nil || sourceFile == nil || ast.IsGlobalScopeAugmentation(container) {
		return false
	}
	sfNode := sourceFile.AsNode()
	for cur := container; cur != nil; {
		parent := cur.Parent
		if parent == sfNode {
			return true
		}
		if parent == nil {
			return false
		}
		if parent.Kind == ast.KindModuleDeclaration && parent.Body() == cur {
			cur = parent
			continue
		}
		if parent.Kind == ast.KindModuleBlock && parent.Parent != nil && parent.Parent.Kind == ast.KindModuleDeclaration {
			cur = parent.Parent
			continue
		}
		return false
	}
	return false
}

// Coercing an object can invoke user code, including inherited methods.
// The dataflow evaluator can inspect fresh literal structure for binding
// patterns, but cannot use its assumed string or numeric representation.
func (e *StaticStringEvaluator) evalCoercionOperand(node *ast.Node) staticEvalResult {
	result := e.evalValue(node)
	if e.primitiveConstantsOnly && result.ok && !IsPrimitiveStaticValue(result.value) {
		return staticEvalResult{}
	}
	return result
}

func (staticEvaluator *StaticStringEvaluator) evalTemplateExpression(node *ast.Node, raw bool) staticEvalResult {
	template := node.AsTemplateExpression()
	if template == nil {
		return staticEvalResult{}
	}
	if template.TemplateSpans == nil || len(template.TemplateSpans.Nodes) == 0 {
		head := ""
		if template.Head != nil {
			head = templateLiteralText(template.Head, raw)
		}
		return staticEvalResult{value: ecmascript.CombineSurrogatePairs(head), ok: true}
	}

	// Evaluate the first span before allocating a builder so templates with a
	// dynamic leading interpolation (e.g. `prefix-${param}`) return with zero
	// heap allocations.
	spans := template.TemplateSpans.Nodes
	firstSpan := spans[0].AsTemplateSpan()
	if firstSpan == nil {
		return staticEvalResult{}
	}
	firstResult := staticEvaluator.evalCoercionOperand(firstSpan.Expression)
	if !firstResult.ok {
		return staticEvalResult{}
	}
	firstValue, ok := staticValueToString(firstResult.value)
	if !ok {
		return staticEvalResult{}
	}

	var builder strings.Builder
	if template.Head != nil {
		builder.WriteString(templateLiteralText(template.Head, raw))
	}
	builder.WriteString(firstValue)
	if firstSpan.Literal != nil {
		builder.WriteString(templateLiteralText(firstSpan.Literal, raw))
	}
	for _, spanNode := range spans[1:] {
		span := spanNode.AsTemplateSpan()
		if span == nil {
			return staticEvalResult{}
		}
		result := staticEvaluator.evalCoercionOperand(span.Expression)
		if !result.ok {
			return staticEvalResult{}
		}
		value, ok := staticValueToString(result.value)
		if !ok {
			return staticEvalResult{}
		}
		builder.WriteString(value)
		if span.Literal != nil {
			builder.WriteString(templateLiteralText(span.Literal, raw))
		}
	}
	return staticEvalResult{value: ecmascript.CombineSurrogatePairs(builder.String()), ok: true}
}

func (staticEvaluator *StaticStringEvaluator) evalBinaryExpression(node *ast.Node) staticEvalResult {
	binary := node.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil {
		return staticEvalResult{}
	}

	switch binary.OperatorToken.Kind {
	case ast.KindCommaToken:
		if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(binary.Left).ok {
			return staticEvalResult{}
		}
		// A sequence expression evaluates to its final operand. This mirrors
		// eslint-utils getStaticValue for the expression shapes that consume the
		// result rather than its side effects.
		return staticEvaluator.evalValue(binary.Right)
	case ast.KindEqualsToken:
		if staticEvaluator.requirePureEvaluation {
			return staticEvalResult{}
		}
		result := staticEvaluator.evalValue(binary.Right)
		if result.ok && staticValueIsAggregate(result.value) {
			// The assigned aggregate can be mutated by another operand or call
			// argument before the containing expression consumes it.
			return staticEvalResult{}
		}
		return result
	case ast.KindBarBarToken:
		left := staticEvaluator.evalValue(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		truthy, ok := staticValueTruthy(left.value)
		if !ok {
			return staticEvalResult{}
		}
		if truthy {
			if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(binary.Right).ok {
				return staticEvalResult{}
			}
			return left
		}
		return staticEvaluator.evalValue(binary.Right)
	case ast.KindAmpersandAmpersandToken:
		left := staticEvaluator.evalValue(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		truthy, ok := staticValueTruthy(left.value)
		if !ok {
			return staticEvalResult{}
		}
		if !truthy {
			if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(binary.Right).ok {
				return staticEvalResult{}
			}
			return left
		}
		return staticEvaluator.evalValue(binary.Right)
	case ast.KindQuestionQuestionToken:
		left := staticEvaluator.evalValue(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		if staticValueNullish(left.value) {
			return staticEvaluator.evalValue(binary.Right)
		}
		if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(binary.Right).ok {
			return staticEvalResult{}
		}
		return left
	case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
		left := staticEvaluator.evalValue(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		right := staticEvaluator.evalValue(binary.Right)
		if !right.ok {
			return staticEvalResult{}
		}
		equal, ok := staticValuesStrictEqual(left.value, right.value)
		if !ok {
			return staticEvalResult{}
		}
		if binary.OperatorToken.Kind == ast.KindExclamationEqualsEqualsToken {
			equal = !equal
		}
		return staticEvalResult{value: equal, ok: true}
	case ast.KindPlusToken:
		left := staticEvaluator.evalCoercionOperand(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		right := staticEvaluator.evalCoercionOperand(binary.Right)
		if !right.ok {
			return staticEvalResult{}
		}
		return staticEvaluator.evalBinaryValues(binary.OperatorToken.Kind, left.value, right.value)
	case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
		ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken,
		ast.KindPercentToken, ast.KindAsteriskAsteriskToken, ast.KindBarToken, ast.KindAmpersandToken,
		ast.KindCaretToken, ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken:
		left := staticEvaluator.evalCoercionOperand(binary.Left)
		if !left.ok {
			return staticEvalResult{}
		}
		right := staticEvaluator.evalCoercionOperand(binary.Right)
		if !right.ok {
			return staticEvalResult{}
		}
		return staticEvaluator.evalBinaryValues(binary.OperatorToken.Kind, left.value, right.value)
	}
	return staticEvalResult{}
}

func (staticEvaluator *StaticStringEvaluator) concatStaticValues(left any, right any) staticEvalResult {
	leftString, ok := staticValueToString(left)
	if !ok {
		return staticEvalResult{}
	}
	rightString, ok := staticValueToString(right)
	if !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{value: ecmascript.CombineSurrogatePairs(leftString + rightString), ok: true}
}

func (staticEvaluator *StaticStringEvaluator) evalPrefixUnaryExpression(node *ast.Node) staticEvalResult {
	prefix := node.AsPrefixUnaryExpression()
	if prefix == nil {
		return staticEvaluator.evalWithTsgo(node)
	}

	switch prefix.Operator {
	case ast.KindExclamationToken:
		operand := staticEvaluator.evalValue(prefix.Operand)
		if !operand.ok {
			return staticEvalResult{}
		}
		truthy, ok := staticValueTruthy(operand.value)
		if !ok {
			return staticEvalResult{}
		}
		return staticEvalResult{value: !truthy, ok: true}
	case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken:
		return staticEvaluator.evalNumericPrefix(prefix)
	}

	return staticEvaluator.evalWithTsgo(node)
}

// evalNumericPrefix folds `+`, `-` and `~` over any static operand. tsgo's
// evaluator folds these operators only when the operand is already a number,
// so string, boolean and nullish operands reach here unfolded.
func (staticEvaluator *StaticStringEvaluator) evalNumericPrefix(prefix *ast.PrefixUnaryExpression) staticEvalResult {
	operand := staticEvaluator.evalCoercionOperand(prefix.Operand)
	if !operand.ok {
		return staticEvalResult{}
	}
	if value, ok := operand.value.(*big.Int); ok {
		switch prefix.Operator {
		case ast.KindMinusToken:
			return staticEvalResult{value: new(big.Int).Neg(value), ok: true}
		case ast.KindTildeToken:
			return staticEvalResult{value: new(big.Int).Not(value), ok: true}
		default:
			// Unary + applies ToNumber, which throws for a BigInt.
			return staticEvalResult{}
		}
	}
	number, ok := staticValueToNumber(operand.value)
	if !ok {
		return staticEvalResult{}
	}

	switch prefix.Operator {
	case ast.KindPlusToken:
		return staticEvalResult{value: staticNumberValue(number), ok: true}
	case ast.KindMinusToken:
		return staticEvalResult{value: staticNumberValue(-number), ok: true}
	case ast.KindTildeToken:
		return staticEvalResult{value: staticNumberValue(^toInt32(number)), ok: true}
	}
	return staticEvalResult{}
}

func (staticEvaluator *StaticStringEvaluator) evalConditionalExpression(node *ast.Node) staticEvalResult {
	conditional := node.AsConditionalExpression()
	if conditional == nil {
		return staticEvalResult{}
	}

	condition := staticEvaluator.evalValue(conditional.Condition)
	if !condition.ok {
		return staticEvalResult{}
	}
	truthy, ok := staticValueTruthy(condition.value)
	if !ok {
		return staticEvalResult{}
	}
	if truthy {
		if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(conditional.WhenFalse).ok {
			return staticEvalResult{}
		}
		return staticEvaluator.evalValue(conditional.WhenTrue)
	}
	if staticEvaluator.requirePureEvaluation && !staticEvaluator.evalValue(conditional.WhenTrue).ok {
		return staticEvalResult{}
	}
	return staticEvaluator.evalValue(conditional.WhenFalse)
}

func (staticEvaluator *StaticStringEvaluator) evalObjectLiteral(node *ast.Node) staticEvalResult {
	object := node.AsObjectLiteralExpression()
	if object == nil || object.Properties == nil {
		return staticEvalResult{}
	}

	value := &staticObjectValue{}
	for _, property := range object.Properties.Nodes {
		var valueNode *ast.Node
		switch property.Kind {
		case ast.KindPropertyAssignment:
			valueNode = property.AsPropertyAssignment().Initializer
		case ast.KindShorthandPropertyAssignment:
			valueNode = property.Name()
		case ast.KindSpreadAssignment:
			spread := staticEvaluator.evalValue(property.AsSpreadAssignment().Expression)
			if !spread.ok || !value.copyDataProperties(spread.value) {
				return staticEvalResult{}
			}
			continue
		default:
			return staticEvalResult{}
		}

		if isObjectLiteralPrototypeSetter(property) {
			propertyValue := staticEvaluator.evalValue(valueNode)
			if !propertyValue.ok {
				return staticEvalResult{}
			}
			switch propertyValue.value.(type) {
			case *staticRegExpNode, *staticObjectValue, *staticArrayValue:
				value.prototype = propertyValue.value
				value.prototypeSet = true
			case staticNullValue:
				value.prototype = nil
				value.prototypeSet = true
			default:
				// JavaScript ignores primitive prototype-setter values.
			}
			continue
		}

		key, ok := staticEvaluator.evalPropertyKey(property.Name())
		if !ok {
			return staticEvalResult{}
		}
		propertyValue := staticEvaluator.evalValue(valueNode)
		if !propertyValue.ok {
			return staticEvalResult{}
		}
		value.addProperty(key, propertyValue.value)
	}
	return staticEvalResult{value: value, ok: true}
}

func (value *staticObjectValue) addProperty(name string, propertyValue any) {
	property := staticObjectProperty{name: name, value: propertyValue}
	if value.propertyCount == 0 {
		value.property = property
	} else {
		value.extraProperties = append(value.extraProperties, property)
	}
	value.propertyCount++
}

// Object spread copies own enumerable data properties, not the prototype.
func (value *staticObjectValue) copyDataProperties(source any) bool {
	if text, ok := staticValueAsString(source); ok {
		units := ecmascript.StringCodeUnits(text)
		if len(units) > maxStaticObjectProperties-value.propertyCount {
			return false
		}
		for index := range units {
			value.addProperty(strconv.Itoa(index), ecmascript.StringFromCodeUnits(units[index:index+1]))
		}
		return true
	}
	switch source := source.(type) {
	case *staticObjectValue:
		if source.propertyCount > maxStaticObjectProperties-value.propertyCount {
			return false
		}
		if source.propertyCount > 0 {
			value.addProperty(source.property.name, source.property.value)
		}
		for _, property := range source.extraProperties {
			value.addProperty(property.name, property.value)
		}
	case *staticArrayValue:
		for index := range source.length {
			if element, present := source.ownElement(index); present {
				if value.propertyCount >= maxStaticObjectProperties {
					return false
				}
				value.addProperty(strconv.Itoa(index), element)
			}
		}
	case staticNullValue, staticUndefinedValue, bool, staticNumberValue, *big.Int, *staticRegExpNode:
		// These values have no own enumerable properties.
	default:
		return false
	}
	return true
}

func isObjectLiteralPrototypeSetter(property *ast.Node) bool {
	return property != nil && property.Kind == ast.KindPropertyAssignment && ast.IsProtoSetter(property.Name())
}

func (staticEvaluator *StaticStringEvaluator) evalObjectLiteralMember(node *ast.Node, key string) staticEvalResult {
	object := node.AsObjectLiteralExpression()
	if object == nil || object.Properties == nil {
		return staticEvalResult{}
	}
	if slices.ContainsFunc(object.Properties.Nodes, ast.IsSpreadAssignment) {
		value := staticEvaluator.evalObjectLiteral(node)
		if !value.ok {
			return staticEvalResult{}
		}
		if staticEvaluator.primitiveConstantsOnly {
			return staticOwnMemberValue(value.value, key)
		}
		return staticMemberValue(value.value, key)
	}

	var ownValue staticEvalResult
	ownFound := false
	prototypeValue := staticEvalResult{value: staticUndefinedValue{}, ok: true}
	prototypeSet := false
	for _, property := range object.Properties.Nodes {
		var valueNode *ast.Node
		switch property.Kind {
		case ast.KindPropertyAssignment:
			valueNode = property.AsPropertyAssignment().Initializer
		case ast.KindShorthandPropertyAssignment:
			valueNode = property.Name()
		default:
			return staticEvalResult{}
		}

		if isObjectLiteralPrototypeSetter(property) {
			prototypeNode := utils.SkipAssertionsAndParens(valueNode)
			if !staticEvaluator.primitiveConstantsOnly && prototypeNode != nil && prototypeNode.Kind == ast.KindObjectLiteralExpression {
				prototypeValue = staticEvaluator.evalObjectLiteralMember(prototypeNode, key)
				prototypeSet = true
				continue
			}

			value := staticEvaluator.evalValue(valueNode)
			if !value.ok {
				return staticEvalResult{}
			}
			if !staticEvaluator.primitiveConstantsOnly {
				switch value.value.(type) {
				case *staticRegExpNode, *staticObjectValue, *staticArrayValue:
					prototypeValue = staticPrototypeMemberValue(value.value, key)
					prototypeSet = true
				case staticNullValue:
					prototypeValue = staticEvalResult{value: staticUndefinedValue{}, ok: true}
					prototypeSet = true
				default:
					// JavaScript ignores primitive prototype-setter values.
				}
			}
			continue
		}

		propertyKey, ok := staticEvaluator.evalPropertyKey(property.Name())
		if !ok {
			return staticEvalResult{}
		}
		value := staticEvaluator.evalValue(valueNode)
		if !value.ok {
			return staticEvalResult{}
		}
		if ecmascript.CompareStrings(propertyKey, key) == 0 {
			ownValue = value
			ownFound = true
		}
	}

	if ownFound {
		return ownValue
	}
	if staticEvaluator.primitiveConstantsOnly {
		return staticEvalResult{}
	}
	if prototypeSet {
		return prototypeValue
	}
	return staticDefaultObjectMember(key)
}

func (staticEvaluator *StaticStringEvaluator) evalArrayLiteral(node *ast.Node) staticEvalResult {
	value, ok := staticEvaluator.evalArrayLiteralValue(node)
	if !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{value: &value, ok: true}
}

func (staticEvaluator *StaticStringEvaluator) evalArrayLiteralValue(node *ast.Node) (staticArrayValue, bool) {
	array := node.AsArrayLiteralExpression()
	if array == nil || array.Elements == nil {
		return staticArrayValue{}, false
	}
	if slices.ContainsFunc(array.Elements.Nodes, ast.IsSpreadElement) {
		if staticEvaluator.requirePureEvaluation || staticEvaluator.allowLiteralOwnMembers {
			return staticArrayValue{}, false
		}
		values, ok := staticEvaluator.evalElementValues(array.Elements.Nodes)
		if !ok {
			return staticArrayValue{}, false
		}
		return *staticArrayFromValues(values), true
	}

	arrayValue := staticArrayValue{length: len(array.Elements.Nodes)}
	if arrayValue.length > len(arrayValue.inline) {
		arrayValue.overflow = make([]any, arrayValue.length-len(arrayValue.inline))
	}
	for i, element := range array.Elements.Nodes {
		if element.Kind == ast.KindOmittedExpression {
			continue
		}
		elementValue := staticEvaluator.evalValue(element)
		if !elementValue.ok {
			return staticArrayValue{}, false
		}
		arrayValue.set(i, elementValue.value)
	}
	return arrayValue, true
}

func (value *staticArrayValue) set(index int, element any) {
	if index < len(value.inline) {
		value.inline[index] = element
		return
	}
	value.overflow[index-len(value.inline)] = element
}

func (value *staticArrayValue) element(index int) any {
	if element, present := value.ownElement(index); present {
		return element
	}
	return staticUndefinedValue{}
}

func (value *staticArrayValue) ownElement(index int) (any, bool) {
	if index < len(value.inline) {
		element := value.inline[index]
		return element, element != nil
	}
	element := value.overflow[index-len(value.inline)]
	return element, element != nil
}

func (staticEvaluator *StaticStringEvaluator) evalPropertyKey(name *ast.Node) (string, bool) {
	if name == nil {
		return "", false
	}

	switch name.Kind {
	case ast.KindIdentifier:
		return name.AsIdentifier().Text, true
	case ast.KindStringLiteral:
		return name.AsStringLiteral().Text, true
	case ast.KindNoSubstitutionTemplateLiteral:
		return name.AsNoSubstitutionTemplateLiteral().Text, true
	case ast.KindNumericLiteral:
		// Not the source text: `{1e3: x}` has the key "1000", which is what an
		// index expression folds to.
		result := staticEvaluator.evalValue(name)
		if !result.ok {
			return "", false
		}
		return staticValueToString(result.value)
	case ast.KindComputedPropertyName:
		computed := name.AsComputedPropertyName()
		if computed == nil {
			return "", false
		}
		result := staticEvaluator.evalCoercionOperand(computed.Expression)
		if !result.ok {
			return "", false
		}
		return staticValueToString(result.value)
	}
	return "", false
}

func (staticEvaluator *StaticStringEvaluator) evalMemberAccess(node *ast.Node) staticEvalResult {
	objectNode := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(node))
	if objectNode == nil {
		return staticEvalResult{}
	}

	// An unknown index needs no receiver value. In particular, avoid
	// materializing a whole array literal on every table[i] access.
	key, ok := staticEvaluator.evalAccessExpressionKey(node)
	if !ok {
		return staticEvalResult{}
	}
	if !staticEvaluator.primitiveConstantsOnly && staticEvaluator.resolveIdentifiers && ast.IsIdentifier(objectNode) {
		name := objectNode.AsIdentifier().Text
		if number, ok := BuiltinNumberConstant(name, key); ok && staticEvaluator.isBuiltinIdentifier(objectNode, name) {
			return staticEvalResult{value: staticNumberValue(number), ok: true}
		}
		if staticEvaluator.probing {
			if result := staticEvaluator.probeLiteralMember(objectNode, key); result.ok {
				return result
			}
		}
	}
	if objectNode.Kind == ast.KindObjectLiteralExpression {
		return staticEvaluator.evalObjectLiteralMember(objectNode, key)
	}
	object := staticEvaluator.evalValue(objectNode)
	if !object.ok {
		if !staticEvaluator.primitiveConstantsOnly && staticEvaluator.escapeFacts != nil {
			return staticEvaluator.capturedOwnMember(objectNode, key)
		}
		return staticEvalResult{}
	}
	if staticEvaluator.primitiveConstantsOnly {
		return staticOwnMemberValue(object.value, key)
	}
	if key == "length" {
		if text, ok := staticValueAsString(object.value); ok {
			return staticEvalResult{value: staticNumberValue(ecmascript.StringCodeUnitCount(text)), ok: true}
		}
	}
	return staticMemberValue(object.value, key)
}

// Read one candidate without folding the rest of a lookup table. The full
// evaluation still checks writes, aliases and calls before using its value.
func (e *StaticStringEvaluator) probeLiteralMember(receiver *ast.Node, key string) staticEvalResult {
	init, symbol, _, ok := e.resolveIdentifierInitializerUnchecked(receiver)
	if !ok || e.resolving[symbol] || !e.inSameLocalFile(init, receiver) {
		return staticEvalResult{}
	}
	literal := utils.SkipAssertionsAndParens(init)
	if literal == nil {
		return staticEvalResult{}
	}
	var value *ast.Node
	switch literal.Kind {
	case ast.KindArrayLiteralExpression:
		index, ok := staticArrayIndex(key)
		if !ok || index >= len(literal.Elements()) || literal.SubtreeFacts()&ast.SubtreeContainsRestOrSpread != 0 {
			return staticEvalResult{}
		}
		value = literal.Elements()[index]
	case ast.KindObjectLiteralExpression:
		// The binder indexes static keys. A spread, dynamic name or duplicate
		// key prevents a one-to-one mapping from properties to members.
		object := literal.Symbol()
		if object == nil || object.Members().Len() != len(literal.Properties()) || hasSurrogateOrAstralByte(key) {
			return staticEvalResult{}
		}
		members := object.Members()
		member := members.Get(key)
		if member == nil {
			return staticEvalResult{}
		}
		property := member.ValueDeclaration()
		if property == nil || !ast.IsPropertyAssignment(property) || isObjectLiteralPrototypeSetter(property) {
			return staticEvalResult{}
		}
		// The binder keeps the sign in [+n] and [-0], but JavaScript writes
		// to "n" and "0". Either spelling can hide a later assignment.
		if members.Get("+"+key) != nil || key == "0" && members.Get("-0") != nil {
			return staticEvalResult{}
		}
		if name := property.Name(); ast.IsComputedPropertyName(name) {
			if actual, ok := e.evalPropertyKey(name); !ok || actual != key {
				return staticEvalResult{}
			}
		}
		value = property.Initializer()
	default:
		return staticEvalResult{}
	}
	if isAggregateLiteral(value) {
		return staticEvalResult{}
	}
	e.needsReferenceScan = true
	e.resolving[symbol] = true
	defer delete(e.resolving, symbol)
	return e.evalValue(value)
}

// hasSurrogateOrAstralByte reports whether s contains a WTF-8 surrogate
// sequence (0xED 0xA0..0xBF) or a 4-byte UTF-8 astral lead byte (0xF0..0xF4).
// The scanner keeps a surrogate pair split by a line continuation as 6-byte
// WTF-8 alongside the 4-byte UTF-8 spelling, so binder member maps can store
// both as distinct keys even though JavaScript treats them as the same
// property name. Regular BMP characters starting with 0xED stay on the binder
// fast path.
func hasSurrogateOrAstralByte(s string) bool {
	for i := range len(s) {
		if s[i] >= 0xF0 || s[i] == 0xED && i+1 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF {
			return true
		}
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) evalAccessExpressionKey(node *ast.Node) (string, bool) {
	if !staticEvaluator.primitiveConstantsOnly {
		if key, ok := utils.AccessExpressionStaticName(node); ok {
			return key, true
		}
	} else if node != nil && node.Kind == ast.KindPropertyAccessExpression {
		return utils.AccessExpressionStaticName(node)
	}
	if node == nil || node.Kind != ast.KindElementAccessExpression {
		return "", false
	}
	argument := staticEvaluator.evalCoercionOperand(node.AsElementAccessExpression().ArgumentExpression)
	if !argument.ok {
		return "", false
	}
	return staticValueToString(argument.value)
}

// staticOwnMemberValue reads only guaranteed own non-accessor data properties
// of a freshly evaluated value, without consulting any prototype chain or
// synthesizing undefined for missing, hole, or out-of-bounds properties.
func staticOwnMemberValue(object any, key string) staticEvalResult {
	switch object := object.(type) {
	case *staticObjectValue:
		if value, ok := staticObjectOwnProperty(object, key); ok {
			return staticEvalResult{value: value, ok: true}
		}
	case *staticArrayValue:
		if key == "length" {
			return staticEvalResult{value: staticNumberValue(object.length), ok: true}
		}
		index, ok := staticArrayIndex(key)
		if !ok || index >= object.length {
			return staticEvalResult{}
		}
		if value, own := object.ownElement(index); own {
			return staticEvalResult{value: value, ok: true}
		}
	case string, *staticStringNode:
		str, ok := staticValueAsString(object)
		if !ok {
			return staticEvalResult{}
		}
		if key == "length" {
			return staticEvalResult{value: staticNumberValue(ecmascript.StringCodeUnitCount(str)), ok: true}
		}
		index, ok := staticArrayIndex(key)
		if !ok {
			return staticEvalResult{}
		}
		unit, ok := staticStringCodeUnitAt(str, index)
		if !ok {
			return staticEvalResult{}
		}
		return staticEvalResult{value: unit, ok: true}
	}
	return staticEvalResult{}
}

// staticMemberValue reads key off a folded object, array, or string literal.
// Reading a key that isn't there yields `undefined`, as it would at runtime. A
// callable key such as `join` stays unresolved; string indexing is narrower
// (a canonical index only) and
// returns the UTF-16 code unit at that index, matching how JavaScript indexes
// a string.
func staticMemberValue(object any, key string) staticEvalResult {
	switch object := object.(type) {
	case string:
		return staticStringMemberValue(object, key)
	case *staticStringNode:
		str, ok := staticValueAsString(object)
		if !ok {
			return staticEvalResult{}
		}
		return staticStringMemberValue(str, key)
	case *staticRegExpNode:
		return staticRegExpMemberValue((*ast.Node)(object), key)
	case *staticObjectValue:
		if value, ok := staticObjectOwnProperty(object, key); ok {
			return staticEvalResult{value: value, ok: true}
		}
		if object.prototypeSet {
			if object.prototype != nil {
				return staticPrototypeMemberValue(object.prototype, key)
			}
			return staticEvalResult{value: staticUndefinedValue{}, ok: true}
		}
		return staticDefaultObjectMember(key)
	case *staticArrayValue:
		if key == "length" {
			return staticEvalResult{value: staticNumberValue(object.length), ok: true}
		}
		index, ok := staticArrayIndex(key)
		if !ok {
			if staticNumberShapedKey(key) {
				return staticEvalResult{value: staticUndefinedValue{}, ok: true}
			}
			return staticEvalResult{}
		}
		if index >= object.length {
			return staticEvalResult{value: staticUndefinedValue{}, ok: true}
		}
		return staticEvalResult{value: object.element(index), ok: true}
	}
	return staticEvalResult{}
}

func staticDefaultObjectMember(key string) staticEvalResult {
	switch key {
	case "constructor", "toString", "toLocaleString", "valueOf", "hasOwnProperty",
		"isPrototypeOf", "propertyIsEnumerable", "__proto__", "__defineGetter__",
		"__defineSetter__", "__lookupGetter__", "__lookupSetter__":
		return staticEvalResult{}
	default:
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
}

// staticPrototypeMemberValue reads a property through an authored __proto__
// setter. RegExp's lastIndex is an own data property and is safe to inherit,
// but its standard getters live on RegExp.prototype and brand-check the
// original receiver. Calling one with the outer object would throw, so those
// reads remain unknown instead of reusing direct-literal getter evaluation.
func staticPrototypeMemberValue(prototype any, key string) staticEvalResult {
	if _, ok := prototype.(*staticRegExpNode); ok {
		if key == "lastIndex" {
			return staticEvalResult{value: staticNumberValue(0), ok: true}
		}
		return staticEvalResult{}
	}
	return staticMemberValue(prototype, key)
}

// staticRegExpMemberValue models the stable own property and getter subset
// eslint-utils exposes for a newly-created RegExp literal. `unicodeSets` is
// deliberately absent because eslint-utils 4.10.1 does not whitelist that
// getter yet.
func staticRegExpMemberValue(node *ast.Node, key string) staticEvalResult {
	pattern, flags := utils.ExtractRegexPatternAndFlags(node.Text())
	switch key {
	case "source":
		return staticEvalResult{value: pattern, ok: true}
	case "flags":
		_, canonicalFlags := utils.ExtractRegexPatternAndFlags(utils.RegExpLiteralStringValue(node.Text()))
		return staticEvalResult{value: canonicalFlags, ok: true}
	case "dotAll":
		return staticEvalResult{value: strings.Contains(flags, "s"), ok: true}
	case "global":
		return staticEvalResult{value: strings.Contains(flags, "g"), ok: true}
	case "hasIndices":
		return staticEvalResult{value: strings.Contains(flags, "d"), ok: true}
	case "ignoreCase":
		return staticEvalResult{value: strings.Contains(flags, "i"), ok: true}
	case "multiline":
		return staticEvalResult{value: strings.Contains(flags, "m"), ok: true}
	case "sticky":
		return staticEvalResult{value: strings.Contains(flags, "y"), ok: true}
	case "unicode":
		return staticEvalResult{value: strings.Contains(flags, "u"), ok: true}
	case "lastIndex":
		return staticEvalResult{value: staticNumberValue(0), ok: true}
	default:
		return staticEvalResult{}
	}
}

// staticStringMemberValue indexes a string by a canonical array-index key, the
// way JavaScript's string indexing does: by UTF-16 code unit, not by byte or
// rune. A non-canonical numeric-shaped key (`"-1"`, `"01"`) yields `undefined`
// like an absent array element; any other key stays unresolved, since this
// evaluator carries no representation for `String.prototype` methods.
func staticStringMemberValue(s string, key string) staticEvalResult {
	index, ok := staticArrayIndex(key)
	if !ok {
		if staticNumberShapedKey(key) {
			return staticEvalResult{value: staticUndefinedValue{}, ok: true}
		}
		return staticEvalResult{}
	}
	unit, ok := staticStringCodeUnitAt(s, index)
	if !ok {
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
	return staticEvalResult{value: unit, ok: true}
}

// staticStringCodeUnitAt returns the index-th UTF-16 code unit of s without
// allocating a full []uint16 slice.
func staticStringCodeUnitAt(s string, index int) (string, bool) {
	if index < 0 || index >= len(s) {
		return "", false
	}
	unitIndex := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			if unitIndex == index {
				return s[i : i+1], true
			}
			unitIndex++
			i++
			continue
		}
		r, size := ecmascript.DecodeStringRune(s[i:])
		if r > 0xFFFF {
			if unitIndex == index || unitIndex+1 == index {
				high, low := utf16.EncodeRune(r)
				if unitIndex == index {
					return stringFromCodeUnit(uint16(high)), true
				}
				return stringFromCodeUnit(uint16(low)), true
			}
			unitIndex += 2
		} else {
			if unitIndex == index {
				if r == utf8.RuneError && size == 1 {
					return string(utf8.RuneError), true
				}
				return s[i : i+size], true
			}
			unitIndex++
		}
		i += size
	}
	return "", false
}

func stringFromCodeUnit(unit uint16) string {
	if unit >= 0xD800 && unit <= 0xDFFF {
		buf := [3]byte{
			byte(0xE0 | unit>>12),
			byte(0x80 | unit>>6&0x3F),
			byte(0x80 | unit&0x3F),
		}
		return string(buf[:])
	}
	return string(rune(unit))
}

func staticObjectOwnProperty(object *staticObjectValue, key string) (any, bool) {
	for i := len(object.extraProperties) - 1; i >= 0; i-- {
		if ecmascript.CompareStrings(object.extraProperties[i].name, key) == 0 {
			return object.extraProperties[i].value, true
		}
	}
	if object.propertyCount > 0 && ecmascript.CompareStrings(object.property.name, key) == 0 {
		return object.property.value, true
	}
	return nil, false
}

// staticNumberShapedKey reports whether key opens the way a number's string
// form can. Such a key is neither an own property of an array literal nor one
// it inherits, so reading it yields `undefined`.
func staticNumberShapedKey(key string) bool {
	if key == "" {
		return false
	}
	switch key[0] {
	case '-', '+', '.':
		return true
	default:
		return key[0] >= '0' && key[0] <= '9'
	}
}

// HasOwnArrayProperty reports whether a literal defines a data property for
// key. A hole can expose an inherited accessor, and a spread shifts indices.
func HasOwnArrayProperty(array *ast.Node, key string) bool {
	elements := array.AsArrayLiteralExpression().Elements.Nodes
	if slices.ContainsFunc(elements, ast.IsSpreadElement) {
		return false
	}
	if key == "length" {
		return true
	}
	index, ok := staticArrayIndex(key)
	return ok && index < len(elements) && elements[index].Kind != ast.KindOmittedExpression
}

// staticArrayIndex parses key as a canonical array index string: decimal
// digits only, with no leading zero unless key is exactly "0". JavaScript
// treats any other shape (`"00"`, `"1e3"`, `"-1"`) as an ordinary property
// name, which array literals don't have.
func staticArrayIndex(key string) (int, bool) {
	if key == "0" {
		return 0, true
	}
	if key == "" || key[0] < '1' || key[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(key); i++ {
		if key[i] < '0' || key[i] > '9' {
			return 0, false
		}
	}
	index, err := strconv.Atoi(key)
	if err != nil {
		return 0, false
	}
	return index, true
}

// evalObjectPassThroughCall folds `Object.freeze(x)` and its siblings to the
// value of x.
func (staticEvaluator *StaticStringEvaluator) evalObjectPassThroughCall(node *ast.Node) staticEvalResult {
	if !staticEvaluator.resolveIdentifiers {
		return staticEvalResult{}
	}
	argument, ok := staticEvaluator.objectPassThroughArgument(node)
	if !ok {
		return staticEvalResult{}
	}
	return staticEvaluator.evalValue(argument)
}

func (staticEvaluator *StaticStringEvaluator) objectPassThroughArgument(node *ast.Node) (*ast.Node, bool) {
	call := node.AsCallExpression()
	if call == nil {
		return nil, false
	}

	callee := ast.SkipOuterExpressions(call.Expression, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return nil, false
	}
	methodName, ok := staticEvaluator.evalAccessExpressionKey(callee)
	if !ok || !objectPassThroughMethods[methodName] {
		return nil, false
	}

	object := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(callee))
	if !staticEvaluator.isBuiltinIdentifier(object, "Object") {
		return nil, false
	}

	args := node.Arguments()
	if len(args) == 0 || ast.IsSpreadElement(args[0]) {
		return nil, false
	}
	return args[0], true
}

func (staticEvaluator *StaticStringEvaluator) evalArrayJoinCall(node *ast.Node) staticEvalResult {
	value, _, ok := staticEvaluator.evalArrayJoin(node)
	return staticEvalResult{value: value, ok: ok}
}

func (staticEvaluator *StaticStringEvaluator) evalArrayJoin(node *ast.Node) (value string, matched bool, ok bool) {
	call := node.AsCallExpression()
	if call == nil {
		return "", false, false
	}

	callee := utils.SkipAssertionsAndParens(call.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return "", false, false
	}
	methodName, nameOK := staticEvaluator.evalAccessExpressionKey(callee)
	if !nameOK || methodName != "join" {
		return "", false, false
	}

	receiverNode := utils.AccessExpressionObject(callee)
	if literal := utils.SkipAssertionsAndParens(receiverNode); literal != nil && literal.Kind == ast.KindArrayLiteralExpression {
		arrayLiteral := literal.AsArrayLiteralExpression()
		if arrayLiteral != nil && arrayLiteral.Elements != nil &&
			len(arrayLiteral.Elements.Nodes) <= len((staticArrayValue{}).inline) {
			array, arrayOK := staticEvaluator.evalArrayLiteralValue(literal)
			if !arrayOK {
				return "", true, false
			}
			separator, separatorOK := staticEvaluator.evalArrayJoinSeparator(node)
			if !separatorOK {
				return "", true, false
			}
			value, ok := staticArrayJoin(&array, separator)
			return value, true, ok
		}
	}

	receiver := staticEvaluator.evalValue(receiverNode)
	if !receiver.ok {
		return "", true, false
	}
	array, arrayOK := receiver.value.(*staticArrayValue)
	if !arrayOK {
		return "", true, false
	}

	separator, separatorOK := staticEvaluator.evalArrayJoinSeparator(node)
	if !separatorOK {
		return "", true, false
	}
	value, ok = staticArrayJoin(array, separator)
	return value, true, ok
}

func (staticEvaluator *StaticStringEvaluator) evalArrayJoinSeparator(node *ast.Node) (string, bool) {
	separator := ","
	for i, argumentNode := range node.Arguments() {
		if ast.IsSpreadElement(argumentNode) {
			return "", false
		}
		argument := staticEvaluator.evalValue(argumentNode)
		if !argument.ok {
			return "", false
		}
		if i == 0 && !staticValueUndefined(argument.value) {
			var ok bool
			separator, ok = staticValueToString(argument.value)
			if !ok {
				return "", false
			}
		}
	}
	return separator, true
}

func (staticEvaluator *StaticStringEvaluator) evalStringCall(node *ast.Node) staticEvalResult {
	call := node.AsCallExpression()
	if call == nil {
		return staticEvalResult{}
	}

	callee := ast.SkipOuterExpressions(call.Expression, ast.OEKParentheses|ast.OEKAssertions)
	if !staticEvaluator.isBuiltinValue(callee, "String") {
		return staticEvalResult{}
	}

	arguments, ok := staticEvaluator.evalCallArguments(node)
	if !ok {
		return staticEvalResult{}
	}
	if len(arguments) == 0 {
		return staticEvalResult{value: "", ok: true}
	}
	if symbol, ok := arguments[0].(staticSymbolValue); ok {
		key := symbol.key
		if symbol.kind == staticSymbolWellKnown {
			key = "Symbol." + key
		}
		return staticEvalResult{value: "Symbol(" + key + ")", ok: true}
	}
	value, ok := staticValueToString(arguments[0])
	if !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{value: value, ok: true}
}

// evalBuiltinStaticCall folds the narrow built-in call subset that
// eslint-utils' getStaticValue permits and that string-consuming native rules
// need. It intentionally recognizes only the real String / Array constructors
// (or stable aliases) and only fully static arguments, never arbitrary methods
// named like a built-in.
func (staticEvaluator *StaticStringEvaluator) evalBuiltinStaticCall(node *ast.Node) staticEvalResult {
	call := node.AsCallExpression()
	if call == nil {
		return staticEvalResult{}
	}

	callee := ast.SkipOuterExpressions(call.Expression, ast.OEKParentheses|ast.OEKAssertions)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return staticEvalResult{}
	}
	method, ok := staticEvaluator.evalAccessExpressionKey(callee)
	if !ok {
		return staticEvalResult{}
	}

	receiverNode := utils.AccessExpressionObject(callee)
	switch method {
	case "fromCharCode":
		if !staticEvaluator.isBuiltinValue(receiverNode, "String") {
			return staticEvalResult{}
		}
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticStringFromCharCode(arguments)
	case "of":
		if !staticEvaluator.isBuiltinValue(receiverNode, "Array") {
			return staticEvalResult{}
		}
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticEvalResult{value: staticArrayFromValues(arguments), ok: true}
	case "at", "slice", "toString":
		if text, ok := staticEvaluator.Eval(receiverNode); ok {
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			switch method {
			case "at":
				return staticStringAt(text, arguments)
			case "slice":
				return staticStringSlice(text, arguments)
			case "toString":
				return staticEvalResult{value: text, ok: true}
			}
		}
		if array, ok := staticEvaluator.evalStaticArrayReceiver(receiverNode); ok {
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			switch method {
			case "at":
				return staticArrayAt(array, arguments)
			case "slice":
				return staticArraySlice(array, arguments)
			case "toString":
				text, ok := staticArrayToString(array)
				return staticEvalResult{value: text, ok: ok}
			}
		}
	case "indexOf", "toUpperCase", "toLowerCase", "trim", "trimStart", "trimLeft", "trimEnd", "trimRight", "substring", "substr", "charAt", "charCodeAt", "codePointAt", "concat":
		text, ok := staticEvaluator.Eval(receiverNode)
		if !ok {
			return staticEvalResult{}
		}
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		switch method {
		case "indexOf":
			return staticStringIndexOf(text, arguments)
		case "toUpperCase":
			return staticEvalResult{value: ecmascript.StringToUpperCase(text), ok: true}
		case "toLowerCase":
			return staticEvalResult{value: ecmascript.StringToLowerCase(text), ok: true}
		case "trim":
			return staticEvalResult{value: ecmascript.StringTrim(text), ok: true}
		case "trimStart", "trimLeft":
			return staticEvalResult{value: strings.TrimLeftFunc(text, ecmascript.IsWhiteSpaceOrLineTerminator), ok: true}
		case "trimEnd", "trimRight":
			return staticEvalResult{value: strings.TrimRightFunc(text, ecmascript.IsWhiteSpaceOrLineTerminator), ok: true}
		case "substring":
			return staticStringSubstring(text, arguments)
		case "substr":
			return staticStringSubstr(text, arguments)
		case "charAt":
			return staticStringCharAt(text, arguments)
		case "charCodeAt":
			return staticStringCharCodeAt(text, arguments)
		case "codePointAt":
			return staticStringCodePointAt(text, arguments)
		case "concat":
			return staticStringConcat(text, arguments)
		}
	}

	return staticEvalResult{}
}

func staticStringIndexOf(text string, arguments []any) staticEvalResult {
	needle := "undefined"
	if len(arguments) > 0 {
		var ok bool
		needle, ok = staticValueToString(arguments[0])
		if !ok {
			return staticEvalResult{}
		}
	}

	start, ok := staticArgumentInteger(arguments, 1, 0)
	if !ok {
		return staticEvalResult{}
	}

	textUnits := ecmascript.StringCodeUnits(text)
	needleUnits := ecmascript.StringCodeUnits(needle)
	start = min(max(start, 0), len(textUnits))
	index := indexOfCodeUnits(textUnits, needleUnits, start)
	return staticEvalResult{value: staticNumberValue(index), ok: true}
}

func indexOfCodeUnits(text, needle []uint16, start int) int {
	if len(needle) == 0 {
		return start
	}
	if start >= len(text) || len(needle) > len(text)-start {
		return -1
	}
	if len(needle) == 1 {
		index := slices.Index(text[start:], needle[0])
		if index < 0 {
			return -1
		}
		return start + index
	}

	prefixLength := make([]int, len(needle))
	for i, matched := 1, 0; i < len(needle); i++ {
		for matched > 0 && needle[i] != needle[matched] {
			matched = prefixLength[matched-1]
		}
		if needle[i] == needle[matched] {
			matched++
		}
		prefixLength[i] = matched
	}

	for i, matched := start, 0; i < len(text); i++ {
		for matched > 0 && text[i] != needle[matched] {
			matched = prefixLength[matched-1]
		}
		if text[i] == needle[matched] {
			matched++
			if matched == len(needle) {
				return i - len(needle) + 1
			}
		}
	}
	return -1
}

func (staticEvaluator *StaticStringEvaluator) evalCallArguments(node *ast.Node) ([]any, bool) {
	return staticEvaluator.evalElementValues(node.Arguments())
}

func (staticEvaluator *StaticStringEvaluator) evalElementValues(nodes []*ast.Node) ([]any, bool) {
	values := make([]any, 0, len(nodes))
	for _, argumentNode := range nodes {
		if ast.IsSpreadElement(argumentNode) {
			spread := staticEvaluator.evalValue(argumentNode.AsSpreadElement().Expression)
			if !spread.ok || staticEvaluator.hasModifiedIterator(spread.value) {
				return nil, false
			}
			if array, ok := spread.value.(*staticArrayValue); ok {
				if array.length > maxStaticArrayLength-len(values) {
					return nil, false
				}
				for index := range array.length {
					values = append(values, array.element(index))
				}
			} else if text, ok := staticValueAsString(spread.value); ok {
				values, ok = appendStaticStringElements(values, text)
				if !ok {
					return nil, false
				}
			} else {
				return nil, false
			}
			continue
		}
		if len(values) == maxStaticArrayLength {
			return nil, false
		}
		if argumentNode.Kind == ast.KindOmittedExpression {
			values = append(values, nil)
			continue
		}
		argument := staticEvaluator.evalValue(argumentNode)
		if !argument.ok {
			return nil, false
		}
		values = append(values, argument.value)
	}
	return values, true
}

func appendStaticStringElements(values []any, text string) ([]any, bool) {
	// String iteration uses code points, preserving lone surrogates.
	text = ecmascript.CombineSurrogatePairs(text)
	for len(text) > 0 {
		if len(values) == maxStaticArrayLength {
			return nil, false
		}
		_, size := ecmascript.DecodeStringRune(text)
		values = append(values, text[:size])
		text = text[size:]
	}
	return values, true
}

func newStaticArrayValue(length int) *staticArrayValue {
	array := &staticArrayValue{length: length}
	if length > len(array.inline) {
		array.overflow = make([]any, length-len(array.inline))
	}
	return array
}

func staticArrayFromValues(values []any) *staticArrayValue {
	array := newStaticArrayValue(len(values))
	for index, value := range values {
		array.set(index, value)
	}
	return array
}

func staticStringFromCharCode(arguments []any) staticEvalResult {
	units := make([]uint16, 0, len(arguments))
	for _, argument := range arguments {
		number, ok := staticValueToNumber(argument)
		if !ok {
			return staticEvalResult{}
		}
		units = append(units, uint16(toUint32(number)))
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units), ok: true}
}

func staticStringSlice(text string, arguments []any) staticEvalResult {
	start, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	end, ok := staticArgumentInteger(arguments, 1, math.MaxInt)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	length := len(units)
	from := normalizeSliceIndex(start, length)
	to := normalizeSliceIndex(end, length)
	if to < from {
		to = from
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units[from:to]), ok: true}
}

func staticStringSubstring(text string, arguments []any) staticEvalResult {
	start, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	end, ok := staticArgumentInteger(arguments, 1, math.MaxInt)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	length := len(units)
	from := clampSubstringIndex(start, length)
	to := clampSubstringIndex(end, length)
	if from > to {
		from, to = to, from
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units[from:to]), ok: true}
}

// staticStringSubstr implements the Annex B String#substr, whose second
// argument is a length rather than an end index.
func staticStringSubstr(text string, arguments []any) staticEvalResult {
	start, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	count, ok := staticArgumentInteger(arguments, 1, math.MaxInt)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	length := len(units)
	from := normalizeSliceIndex(start, length)
	if count <= 0 {
		return staticEvalResult{value: "", ok: true}
	}
	to := length
	if count < length-from {
		to = from + count
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units[from:to]), ok: true}
}

func staticStringCharAt(text string, arguments []any) staticEvalResult {
	index, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	if index < 0 || index >= len(units) {
		return staticEvalResult{value: "", ok: true}
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units[index : index+1]), ok: true}
}

func staticStringCharCodeAt(text string, arguments []any) staticEvalResult {
	index, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	if index < 0 || index >= len(units) {
		return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
	}
	return staticEvalResult{value: staticNumberValue(units[index]), ok: true}
}

func staticStringCodePointAt(text string, arguments []any) staticEvalResult {
	index, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	if index < 0 || index >= len(units) {
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
	first := units[index]
	if first >= 0xD800 && first <= 0xDBFF && index+1 < len(units) {
		second := units[index+1]
		if second >= 0xDC00 && second <= 0xDFFF {
			codePoint := 0x10000 + (int(first-0xD800) << 10) + int(second-0xDC00)
			return staticEvalResult{value: staticNumberValue(codePoint), ok: true}
		}
	}
	return staticEvalResult{value: staticNumberValue(first), ok: true}
}

func staticStringAt(text string, arguments []any) staticEvalResult {
	index, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	units := ecmascript.StringCodeUnits(text)
	if index < 0 {
		index += len(units)
	}
	if index < 0 || index >= len(units) {
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
	return staticEvalResult{value: ecmascript.StringFromCodeUnits(units[index : index+1]), ok: true}
}

func (staticEvaluator *StaticStringEvaluator) mayEvaluateToStringReceiver(node *ast.Node) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil || isIntrinsicallyNonStringNode(expr) {
		return false
	}
	if expr.Kind == ast.KindIdentifier {
		if !staticEvaluator.resolveIdentifiers {
			return false
		}
		name := expr.AsIdentifier().Text
		if (name == "undefined" || name == "Infinity" || name == "NaN") && staticEvaluator.isBuiltinIdentifier(expr, name) {
			return false
		}
		init, symbol, _, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(expr)
		if !ok || staticEvaluator.resolving[symbol] {
			return false
		}
		unwrapped := utils.SkipAssertionsAndParens(init)
		return unwrapped != nil && !isIntrinsicallyNonStringNode(unwrapped)
	}
	return true
}

func (staticEvaluator *StaticStringEvaluator) evalStaticArrayReceiver(node *ast.Node) (*staticArrayValue, bool) {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil || isIntrinsicallyNonArrayNode(expr) {
		return nil, false
	}
	if expr.Kind == ast.KindIdentifier {
		if !staticEvaluator.resolveIdentifiers {
			return nil, false
		}
		init, symbol, _, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(expr)
		if !ok || staticEvaluator.resolving[symbol] {
			return nil, false
		}
		unwrapped := utils.SkipAssertionsAndParens(init)
		if unwrapped == nil || isIntrinsicallyNonArrayNode(unwrapped) {
			return nil, false
		}
	}
	receiver := staticEvaluator.evalValue(expr)
	if !receiver.ok {
		return nil, false
	}
	array, ok := receiver.value.(*staticArrayValue)
	return array, ok
}

func isIntrinsicallyNonArrayNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindObjectLiteralExpression,
		ast.KindRegularExpressionLiteral,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression,
		ast.KindPrefixUnaryExpression,
		ast.KindPostfixUnaryExpression,
		ast.KindDeleteExpression,
		ast.KindVoidExpression,
		ast.KindTypeOfExpression:
		return true
	}
	return false
}

func staticArrayAt(array *staticArrayValue, arguments []any) staticEvalResult {
	index, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	if index < 0 {
		index += array.length
	}
	if index < 0 || index >= array.length {
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
	return staticEvalResult{value: array.element(index), ok: true}
}

func staticArraySlice(array *staticArrayValue, arguments []any) staticEvalResult {
	start, ok := staticArgumentInteger(arguments, 0, 0)
	if !ok {
		return staticEvalResult{}
	}
	end, ok := staticArgumentInteger(arguments, 1, array.length)
	if !ok {
		return staticEvalResult{}
	}
	from := normalizeSliceIndex(start, array.length)
	to := normalizeSliceIndex(end, array.length)
	if to <= from {
		return staticEvalResult{value: &staticArrayValue{}, ok: true}
	}
	result := newStaticArrayValue(to - from)
	for i := from; i < to; i++ {
		if elem, own := array.ownElement(i); own {
			result.set(i-from, elem)
		}
	}
	return staticEvalResult{value: result, ok: true}
}

func staticStringConcat(text string, arguments []any) staticEvalResult {
	var builder strings.Builder
	builder.WriteString(text)
	for _, argument := range arguments {
		part, ok := staticValueToString(argument)
		if !ok {
			return staticEvalResult{}
		}
		if len(part) > maxStaticStringLength-builder.Len() {
			return staticEvalResult{}
		}
		builder.WriteString(part)
	}
	return staticEvalResult{value: ecmascript.CombineSurrogatePairs(builder.String()), ok: true}
}

func staticArgumentInteger(arguments []any, index int, defaultValue int) (int, bool) {
	if index >= len(arguments) || staticValueUndefined(arguments[index]) {
		return defaultValue, true
	}
	number, ok := staticValueToNumber(arguments[index])
	if !ok {
		return 0, false
	}
	if math.IsNaN(number) || number == 0 {
		return 0, true
	}
	if math.IsInf(number, 1) {
		return math.MaxInt, true
	}
	if math.IsInf(number, -1) {
		return math.MinInt, true
	}
	if number >= float64(math.MaxInt) {
		return math.MaxInt, true
	}
	if number <= float64(math.MinInt) {
		return math.MinInt, true
	}
	return int(math.Trunc(number)), true
}

func normalizeSliceIndex(index, length int) int {
	if index < 0 {
		return max(length+index, 0)
	}
	return min(index, length)
}

func clampSubstringIndex(index, length int) int {
	return min(max(index, 0), length)
}

func toUint32(number float64) uint32 {
	return ecmascript.NumberToUint32(number)
}

func toInt32(number float64) int32 {
	return int32(toUint32(number))
}

func staticValueToNumber(value any) (float64, bool) {
	switch value := value.(type) {
	case *big.Int:
		return 0, false
	case staticNumberValue:
		return float64(value), true
	case bool:
		if value {
			return 1, true
		}
		return 0, true
	case staticNullValue:
		return 0, true
	case staticUndefinedValue:
		return math.NaN(), true
	case string:
		return parseStaticNumber(value)
	case *staticStringNode:
		text, _ := staticValueAsString(value)
		return parseStaticNumber(text)
	default:
		text, ok := staticValueToString(value)
		if !ok {
			return 0, false
		}
		return parseStaticNumber(text)
	}
}

func parseStaticNumber(text string) (float64, bool) {
	value, ok := ecmascript.StringToNumber(text)
	if !ok {
		// StringToNumber returns NaN for an invalid numeric string. NaN is still
		// a statically known value and downstream coercions must be allowed to
		// observe it (for example, String.fromCharCode(NaN) produces a NUL).
		return math.NaN(), true
	}
	return value, true
}

func (staticEvaluator *StaticStringEvaluator) evalStringRawTag(node *ast.Node) staticEvalResult {
	tagged := node.AsTaggedTemplateExpression()
	if tagged == nil || tagged.Template == nil || !staticEvaluator.isStringRawTag(tagged.Tag) {
		return staticEvalResult{}
	}

	switch tagged.Template.Kind {
	case ast.KindNoSubstitutionTemplateLiteral:
		return staticEvalResult{value: templateLiteralText(tagged.Template, true), ok: true}
	case ast.KindTemplateExpression:
		return staticEvaluator.evalTemplateExpression(tagged.Template, true)
	default:
		return staticEvalResult{}
	}
}

func templateLiteralText(node *ast.Node, raw bool) string {
	if !raw {
		return node.Text()
	}
	text := node.TemplateLiteralLikeData().RawText
	if text == "" {
		// Like tsgo's tagged-template transform, recover raw text from source
		// for no-substitution literals, which do not store a separate RawText.
		text = scanner.GetSourceTextOfNodeFromSourceFile(ast.GetSourceFileOfNode(node), node, false)
		endLength := 2 // Heads and middles end with ${.
		if node.Kind == ast.KindNoSubstitutionTemplateLiteral || node.Kind == ast.KindTemplateTail {
			endLength = 1
		}
		text = text[1 : len(text)-endLength]
	}
	// Both cooked and raw template values normalize CRLF and CR to LF.
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func (staticEvaluator *StaticStringEvaluator) isStringRawTag(tag *ast.Node) bool {
	tag = ast.SkipOuterExpressions(tag, ast.OEKParentheses|ast.OEKAssertions)
	if tag == nil || !ast.IsAccessExpression(tag) {
		return false
	}
	propertyName, ok := staticEvaluator.evalAccessExpressionKey(tag)
	if !ok || propertyName != "raw" {
		return false
	}
	return staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(tag), "String")
}

func (staticEvaluator *StaticStringEvaluator) isBuiltinValue(node *ast.Node, name string) bool {
	if !staticEvaluator.resolveIdentifiers {
		return false
	}
	node = utils.SkipAssertionsAndParens(node)
	if node == nil || !ast.IsIdentifier(node) {
		return false
	}
	if staticEvaluator.isBuiltinIdentifier(node, name) {
		return true
	}
	initializer, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !ok || staticEvaluator.resolving[symbol] {
		return false
	}
	staticEvaluator.resolving[symbol] = true
	defer delete(staticEvaluator.resolving, symbol)
	defer staticEvaluator.restoreNodeFile(staticEvaluator.enterNodeFile(initializer))
	return staticEvaluator.isBuiltinValue(initializer, name) && (isConst || !staticEvaluator.hasWrites(symbol))
}

func (staticEvaluator *StaticStringEvaluator) isBuiltinIdentifier(node *ast.Node, name string) bool {
	if !isIdentifierWithText(node, name) || node.Flags&ast.NodeFlagsInWithStatement != 0 ||
		(!staticEvaluator.inForeignFile && staticEvaluator.HasBlockFunctionCopy != nil && staticEvaluator.HasBlockFunctionCopy(node, name)) ||
		staticEvaluator.GlobalAccess != nil && !staticEvaluator.GlobalAccess(name).IsDeclared() ||
		staticEvaluator.isShadowedByMergedContainer(node, nil, nil) {
		return false
	}
	if !staticEvaluator.inForeignFile {
		if refs, ok := staticEvaluator.referenceResolver.(interface {
			IsGlobalNameReference(location *ast.Node, name string, meaning ast.SymbolFlags) bool
		}); ok {
			// eslint-utils' static lookup considers type-only bindings too. Reuse
			// the existing reference index instead of scanning every enclosing scope.
			return refs.IsGlobalNameReference(node, name, ast.SymbolFlagsAll)
		}
	}
	return !utils.IsShadowed(node, name)
}

func (staticEvaluator *StaticStringEvaluator) evalWithTsgo(node *ast.Node) (result staticEvalResult) {
	defer func() {
		if recover() != nil {
			result = staticEvalResult{}
		}
	}()

	value := staticEvaluator.evaluator(node, node).Value
	if value == nil {
		return staticEvalResult{}
	}
	return staticEvalResult{value: value, ok: true}
}

func (staticEvaluator *StaticStringEvaluator) evaluateEntity(expr *ast.Node, location *ast.Node) evaluator.Result {
	result := staticEvaluator.evalIdentifier(expr)
	if !result.ok {
		return evaluator.Result{}
	}
	if value, ok := staticValueAsString(result.value); ok {
		return evaluator.Result{Value: value}
	}
	if !staticValueIsTsgoSafe(result.value) {
		return evaluator.Result{}
	}

	return evaluator.Result{Value: result.value}
}

func sameSourceFile(a, b *ast.Node) bool {
	if a == nil || b == nil {
		return false
	}
	sfA := ast.GetSourceFileOfNode(a)
	return sfA != nil && sfA == ast.GetSourceFileOfNode(b)
}

// inSameLocalFile reports whether node belongs to a non-nil SourceFile matching
// staticEvaluator.sourceFile (when set) and ref's SourceFile (when ref != nil).
func (staticEvaluator *StaticStringEvaluator) inSameLocalFile(node, ref *ast.Node) bool {
	if node == nil {
		return false
	}
	sf := ast.GetSourceFileOfNode(node)
	if sf == nil {
		return false
	}
	if staticEvaluator.sourceFile != nil && sf != staticEvaluator.sourceFile {
		return false
	}
	return ref == nil || sf == ast.GetSourceFileOfNode(ref)
}

// enterNodeFile updates inForeignFile when stepping into a resolved
// identifier initializer, isolating file-local hooks (referenceResolver and
// HasBlockFunctionCopy) while evaluating foreign AST nodes and restoring them
// when a cross-file chain returns to staticEvaluator.sourceFile.
func (staticEvaluator *StaticStringEvaluator) enterNodeFile(node *ast.Node) bool {
	prev := staticEvaluator.inForeignFile
	if staticEvaluator.sourceFile == nil ||
		(staticEvaluator.referenceResolver == nil && staticEvaluator.HasBlockFunctionCopy == nil) ||
		node == nil {
		return prev
	}
	staticEvaluator.inForeignFile = ast.GetSourceFileOfNode(node) != staticEvaluator.sourceFile
	return prev
}

func (staticEvaluator *StaticStringEvaluator) restoreNodeFile(prev bool) {
	staticEvaluator.inForeignFile = prev
}

func (staticEvaluator *StaticStringEvaluator) isDeclaredInSourceFile(symbol *ast.Symbol) bool {
	if staticEvaluator.sourceFile == nil || symbol == nil {
		return false
	}
	decls := symbol.Declarations()
	if len(decls) == 0 {
		return false
	}
	for _, decl := range decls {
		if ast.GetSourceFileOfNode(decl) != staticEvaluator.sourceFile {
			return false
		}
	}
	return true
}

func (staticEvaluator *StaticStringEvaluator) hasWrites(symbol *ast.Symbol) bool {
	if staticEvaluator.sourceFile == nil ||
		(staticEvaluator.typeChecker == nil && staticEvaluator.referenceResolver == nil) ||
		!staticEvaluator.isDeclaredInSourceFile(symbol) {
		return true
	}
	return staticEvaluator.referenceFlagsFor(symbol)&staticReferenceWrite != 0
}

func (staticEvaluator *StaticStringEvaluator) hasPropertyMutation(symbol *ast.Symbol) bool {
	return staticEvaluator.hasPropertyMutationAt(symbol, staticEvaluator.capturePoint, nil, false)
}

func (staticEvaluator *StaticStringEvaluator) hasPropertyMutationAt(symbol *ast.Symbol, point, capture *ast.Node, shallow bool) bool {
	if staticEvaluator.sourceFile == nil ||
		(staticEvaluator.typeChecker == nil && staticEvaluator.referenceResolver == nil) ||
		!staticEvaluator.isDeclaredInSourceFile(symbol) {
		return true
	}
	if staticEvaluator.referenceFlagsFor(symbol)&staticReferencePropertyMutation == 0 {
		return false
	}
	facts := staticEvaluator.escapeFacts
	if point == nil || facts == nil || facts.explicit[symbol] {
		return true
	}
	// A captured outer binding can outlive a single function invocation.
	root := executionRoot(point)
	if executionRoot(symbol.Declarations()[0]) != root {
		return true
	}
	for site, direct := range facts.sites[symbol] {
		if site == capture || shallow && !direct {
			continue
		}
		if executionRoot(site) != root || evaluatedBy(site, point) {
			return true
		}
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) referenceFlagsFor(symbol *ast.Symbol) staticReferenceFlags {
	if !staticEvaluator.ensureReferenceFlags() {
		return staticReferenceWrite | staticReferencePropertyMutation
	}
	return staticEvaluator.referenceFlags[symbol]
}

// All requests for mutation facts, including iterator checks, go through
// this gate. A probe leaves the scan to the caller that needs a final value.
func (staticEvaluator *StaticStringEvaluator) ensureReferenceFlags() bool {
	if staticEvaluator.probing {
		staticEvaluator.needsReferenceScan = true
		return false
	}
	if !staticEvaluator.referenceFlagsComputed && staticEvaluator.sourceFile != nil {
		// A computed mutator name may depend on a symbol the caller is already
		// resolving. Analyze it with an independent recursion stack, then publish
		// the completed facts without disturbing the caller's evaluation.
		analysis := staticEvaluator.fresh()
		analysis.trackCallEscapes = staticEvaluator.trackCallEscapes
		analysis.computeReferenceFlags()
		staticEvaluator.useReferenceFacts(analysis)
	}
	return true
}

// ModifiedBuiltinIterators reports the two possible iterator sources
// independently so a change to one cannot invalidate the other.
func (e *StaticStringEvaluator) ModifiedBuiltinIterators() (array, str bool) {
	if !e.ensureReferenceFlags() {
		return true, true
	}
	// Array iteration reads holes through the prototype chain.
	return e.arrayPrototypeMutated || e.primitiveConstantsOnly && e.objectPrototypeMutated, e.stringPrototypeMutated
}

func (e *StaticStringEvaluator) hasModifiedIterator(value any) bool {
	array, str := e.ModifiedBuiltinIterators()
	if _, ok := value.(*staticArrayValue); ok {
		return array
	}
	if staticValueIsString(value) {
		return str
	}
	return array || str
}

type staticMutationCandidate struct {
	call, access *ast.Node
}

func (staticEvaluator *StaticStringEvaluator) computeReferenceFlags() {
	parentEvaluation := staticEvaluator.evaluation
	savedScratch := staticEvaluator.scratchEvaluation
	staticEvaluator.evaluation = nil
	if parentEvaluation == &staticEvaluator.scratchEvaluation {
		staticEvaluator.scratchEvaluation = staticEvaluationState{}
	}
	defer func() {
		if parentEvaluation == &staticEvaluator.scratchEvaluation {
			staticEvaluator.scratchEvaluation = savedScratch
		}
		staticEvaluator.evaluation = parentEvaluation
	}()

	staticEvaluator.referenceFlagsComputed = true
	staticEvaluator.referenceFlags = nil
	staticEvaluator.storedReferences = nil
	staticEvaluator.markedReferences = nil
	if staticEvaluator.trackCallEscapes {
		staticEvaluator.escapeFacts = newStaticEscapeFacts()
		staticEvaluator.escapeFacts.collecting = true
		defer func() { staticEvaluator.escapeFacts.collecting = false }()
	}
	trackCallEscapes := staticEvaluator.trackCallEscapes
	var mutationCandidates []staticMutationCandidate
	var calls []*ast.Node

	var visit ast.Visitor
	visitParameterBody := func(param *ast.Node) {
		p := param.AsParameterDeclaration()
		name := p.Name()
		if name != nil && ast.IsBindingPattern(name) {
			if p.Initializer != nil {
				visit(p.Initializer)
			}
			visit(name)
		} else if p.Initializer != nil {
			visit(p.Initializer)
		}
	}
	visitClassMemberHeader := func(member *ast.Node) {
		if mods := member.Modifiers(); mods != nil {
			for _, mod := range mods.Nodes {
				if ast.IsDecorator(mod) {
					visit(mod)
				}
			}
		}
		if name := member.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			visit(name)
		}
		switch member.Kind {
		case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			for _, param := range member.Parameters() {
				if pMods := param.Modifiers(); pMods != nil {
					for _, mod := range pMods.Nodes {
						if ast.IsDecorator(mod) {
							visit(mod)
						}
					}
				}
			}
		}
	}
	visitClassMemberBody := func(member *ast.Node) {
		switch member.Kind {
		case ast.KindPropertyDeclaration:
			if init := member.AsPropertyDeclaration().Initializer; init != nil {
				visit(init)
			}
		case ast.KindClassStaticBlockDeclaration:
			if body := member.AsClassStaticBlockDeclaration().Body; body != nil {
				visit(body)
			}
		case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			for _, param := range member.Parameters() {
				visitParameterBody(param)
			}
			if body := member.Body(); body != nil {
				visit(body)
			}
		case ast.KindIndexSignature, ast.KindSemicolonClassElement:
			// Type-only or empty class element.
		default:
			name := member.Name()
			member.ForEachChild(func(child *ast.Node) bool {
				if ast.IsDecorator(child) || child == name {
					return false
				}
				if child.Kind == ast.KindParameter {
					visitParameterBody(child)
					return false
				}
				visit(child)
				return false
			})
		}
	}
	visit = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		kind := node.Kind
		if kind <= ast.KindLastToken {
			if kind == ast.KindIdentifier && utils.IsWriteReference(node) && !utils.IsNonReferenceIdentifier(node) {
				staticEvaluator.markReference(node, staticReferenceWrite)
			}
			return false
		}
		if kind >= ast.KindFirstTypeNode && kind <= ast.KindLastTypeNode {
			return false
		}
		switch kind {
		case ast.KindTypeParameter,
			ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindImportDeclaration,
			ast.KindExportDeclaration,
			ast.KindQualifiedName,
			ast.KindEmptyStatement,
			ast.KindDebuggerStatement,
			ast.KindBreakStatement,
			ast.KindContinueStatement,
			ast.KindOmittedExpression,
			ast.KindSemicolonClassElement,
			ast.KindJsxOpeningFragment,
			ast.KindJsxClosingFragment:
			return false

		case ast.KindHeritageClause:
			if node.AsHeritageClause().Token == ast.KindImplementsKeyword {
				return false
			}
			node.ForEachChild(visit)
			return false

		case ast.KindClassDeclaration, ast.KindClassExpression:
			// Class decorators, heritage clauses, member/parameter decorators,
			// and computed member names evaluate before any static field
			// initializer, static block, or member body runs.
			classData := node.ClassLikeData()
			if mods := node.Modifiers(); mods != nil {
				for _, mod := range mods.Nodes {
					if ast.IsDecorator(mod) {
						visit(mod)
					}
				}
			}
			if classData.HeritageClauses != nil {
				for _, clause := range classData.HeritageClauses.Nodes {
					if clause.AsHeritageClause().Token != ast.KindImplementsKeyword {
						visit(clause)
					}
				}
			}
			members := node.Members()
			for _, member := range members {
				visitClassMemberHeader(member)
			}
			for _, member := range members {
				visitClassMemberBody(member)
			}
			return false

		case ast.KindCallExpression:
			call := node.AsCallExpression()
			callee := utils.SkipAssertionsAndParens(call.Expression)
			if name, known := utils.AccessExpressionStaticName(callee); known {
				if staticEvaluator.escapeFacts != nil {
					staticEvaluator.escapeFacts.call = node
				}
				staticEvaluator.markCallMutation(node, callee, name)
				if staticEvaluator.escapeFacts != nil {
					staticEvaluator.escapeFacts.call = nil
				}
			} else if ast.IsAccessExpression(callee) {
				mutationCandidates = append(mutationCandidates, staticMutationCandidate{call: node, access: callee})
			}
			visit(call.Expression)
			if call.Arguments != nil {
				for _, arg := range call.Arguments.Nodes {
					visit(arg)
				}
			}
			// Process calls after their callee and arguments so nested built-in
			// stores are available when propagating the outer invocation's escapes.
			if trackCallEscapes {
				calls = append(calls, node)
			}
			return false

		case ast.KindBinaryExpression:
			assignment := node.AsBinaryExpression()
			opKind := assignment.OperatorToken.Kind
			isDestructuring := opKind == ast.KindEqualsToken && ast.IsDestructuringAssignment(node)
			if trackCallEscapes {
				if isDestructuring {
					utils.VisitDestructuringIdentifiers(assignment.Left, func(target *ast.Node) {
						staticEvaluator.recordBindingTransfer(target, assignment.Right, node)
					})
				} else if ast.IsAssignmentOperator(opKind) && ast.IsIdentifier(utils.SkipAssertionsAndParens(assignment.Left)) {
					staticEvaluator.recordBindingTransfer(assignment.Left, assignment.Right, node)
				}
			}
			if isDestructuring {
				// Collect stores on the right before calls in the pattern can use them.
				visit(assignment.Right)
				visit(assignment.Left)
			} else {
				visit(assignment.Left)
				visit(assignment.Right)
			}
			if trackCallEscapes && isEscapeSite(node) {
				calls = append(calls, node)
			}
			return false

		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			outer := node
			for outer.Parent != nil && ast.IsOuterExpression(outer.Parent, ast.OEKParentheses|ast.OEKAssertions) {
				outer = outer.Parent
			}
			if outer.Parent != nil && (ast.IsAssignmentTarget(outer) || outer.Parent.Kind == ast.KindDeleteExpression) {
				staticEvaluator.markReference(utils.AccessExpressionObject(node), staticReferencePropertyMutation)
				if trackCallEscapes && outer.Parent.Kind == ast.KindBinaryExpression {
					assignment := outer.Parent.AsBinaryExpression()
					switch assignment.OperatorToken.Kind {
					case ast.KindEqualsToken, ast.KindAmpersandAmpersandEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken:
						staticEvaluator.recordStoredReferences(utils.AccessExpressionObject(node), assignment.Right, outer.Parent, false)
					}
				}
			}
			if kind == ast.KindPropertyAccessExpression {
				visit(node.AsPropertyAccessExpression().Expression)
			} else {
				ea := node.AsElementAccessExpression()
				visit(ea.Expression)
				visit(ea.ArgumentExpression)
			}
			return false

		case ast.KindVariableDeclaration:
			decl := node.AsVariableDeclaration()
			name := decl.Name()
			if name != nil && ast.IsBindingPattern(name) {
				if decl.Initializer != nil {
					visit(decl.Initializer)
				}
				visit(name)
			} else if decl.Initializer != nil {
				visit(decl.Initializer)
			}
			if trackCallEscapes && isEscapeSite(node) {
				calls = append(calls, node)
			}
			return false

		case ast.KindParameter:
			if mods := node.Modifiers(); mods != nil {
				for _, mod := range mods.Nodes {
					if ast.IsDecorator(mod) {
						visit(mod)
					}
				}
			}
			visitParameterBody(node)
			return false

		case ast.KindBindingElement:
			elem := node.AsBindingElement()
			if elem.PropertyName != nil {
				visit(elem.PropertyName)
			}
			name := elem.Name()
			if name != nil && ast.IsBindingPattern(name) {
				if elem.Initializer != nil {
					visit(elem.Initializer)
				}
				visit(name)
			} else {
				if name != nil {
					visit(name)
				}
				if elem.Initializer != nil {
					visit(elem.Initializer)
				}
			}
			return false
		}

		node.ForEachChild(visit)
		// Process calls after their callee and arguments so nested built-in
		// stores are available when propagating the outer invocation's escapes.
		if trackCallEscapes && isEscapeSite(node) {
			calls = append(calls, node)
		}
		return false
	}
	visit(&staticEvaluator.sourceFile.Node)

	for _, candidate := range mutationCandidates {
		if methodName, ok := staticEvaluator.evalAccessExpressionKey(candidate.access); ok {
			if staticEvaluator.escapeFacts != nil {
				staticEvaluator.escapeFacts.call = candidate.call
			}
			staticEvaluator.markCallMutation(candidate.call, candidate.access, methodName)
			if staticEvaluator.escapeFacts != nil {
				staticEvaluator.escapeFacts.call = nil
			}
		}
	}
	if len(calls) > 0 {
		// First collect all explicit writes, so a call cannot be classified using
		// a binding whose reassignment appears later in the file.
		staticEvaluator.evaluation = &staticEvaluationState{
			values:                make(map[*ast.Node]staticEvalResult),
			optionalShortCircuits: make(map[*ast.Node]bool),
		}
		// Collect built-in property transfers before propagating call escapes so
		// out-of-order execution roots (such as instance field initializers run
		// via `new C()` in a static field) expose their stored references.
		for _, call := range calls {
			if call.Kind == ast.KindCallExpression {
				staticEvaluator.recordBuiltinTransfers(call)
			}
		}
		for _, call := range calls {
			staticEvaluator.escapeFacts.call = call
			clear(staticEvaluator.escapeFacts.visited)
			clear(staticEvaluator.markedReferences)
			staticEvaluator.markCallEscapes(call)
		}
		staticEvaluator.markedReferences = nil
	}
	if staticEvaluator.escapeFacts != nil {
		staticEvaluator.escapeFacts.call = nil
		staticEvaluator.escapeFacts.visited = nil
	}
}

func (staticEvaluator *StaticStringEvaluator) markCallMutation(call, callee *ast.Node, name string) {
	object := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(callee))
	if isMutatingArrayMethod(name) {
		staticEvaluator.markReference(object, staticReferencePropertyMutation)
	}
	var objectMutation, reflectMutation bool
	switch name {
	case "defineProperty", "setPrototypeOf":
		objectMutation, reflectMutation = true, true
	case "defineProperties", "assign":
		objectMutation = true
	case "deleteProperty", "set":
		reflectMutation = true
	}
	if len(call.Arguments()) > 0 && ((objectMutation && staticEvaluator.isBuiltinIdentifier(object, "Object")) ||
		(reflectMutation && staticEvaluator.isBuiltinIdentifier(object, "Reflect"))) {
		staticEvaluator.markMutationArgument(call.Arguments(), 0)
		// Reflect.set can define the property on its explicit receiver even
		// when its target is a different object.
		if name == "set" {
			staticEvaluator.markMutationArgument(call.Arguments(), 3)
		}
	}
}

func (staticEvaluator *StaticStringEvaluator) markMutationArgument(arguments []*ast.Node, position int) {
	spreadSeen := false
	for _, argument := range arguments {
		if ast.IsSpreadElement(argument) {
			// A spread may occupy the requested position or be empty.
			staticEvaluator.markReference(argument.Expression(), staticReferencePropertyMutation|staticReferenceNestedMutation)
			spreadSeen = true
			continue
		}
		if position == 0 || spreadSeen {
			staticEvaluator.markReference(argument, staticReferencePropertyMutation)
		}
		if position == 0 {
			return
		}
		position--
	}
}

// The constructor can be a global identifier or a qualified property
// such as globalThis.String. A write through globalThis.console, for
// example, says nothing about the prototypes of literal values.
func (e *StaticStringEvaluator) markPrototypeMutation(node *ast.Node) {
	matches := func(name string) bool {
		if ast.IsIdentifier(node) {
			return e.isBuiltinIdentifier(node, name)
		}
		return utils.IsBuiltinGlobalCallee(node, name, func(global string) bool {
			return e.GlobalAccess == nil || e.GlobalAccess(global).IsDeclared()
		})
	}
	array, str := matches("Array"), matches("String")
	if array && !e.arrayPrototypeMutated || str && !e.stringPrototypeMutated {
		e.invalidateMutationValues()
	}
	e.arrayPrototypeMutated = e.arrayPrototypeMutated || array
	e.stringPrototypeMutated = e.stringPrototypeMutated || str
	e.objectPrototypeMutated = e.objectPrototypeMutated || matches("Object")
}

func (staticEvaluator *StaticStringEvaluator) markReference(node *ast.Node, flag staticReferenceFlags) {
	node = utils.SkipAssertionsAndParens(node)
	if flag&staticReferenceCallEscape != 0 && node != nil {
		value := staticEvaluator.evalValue(node)
		if value.ok && IsPrimitiveStaticValue(value.value) {
			return
		}
	}
	if node != nil && !ast.IsIdentifier(node) {
		if staticEvaluator.markedReferences[node]&flag == flag {
			return
		}
		if staticEvaluator.markedReferences == nil {
			staticEvaluator.markedReferences = make(map[*ast.Node]staticReferenceFlags)
		}
		staticEvaluator.markedReferences[node] |= flag
	}
	prevForeign := staticEvaluator.inForeignFile
	defer staticEvaluator.restoreNodeFile(prevForeign)
	for node != nil && ast.IsIdentifier(node) {
		if flag&staticReferenceNestedMutation != 0 && flag&staticReferenceCallReceiver == 0 {
			// Destructuring a constructor can reach its prototype without a
			// property-access node, e.g. const {prototype: proto} = Array.
			staticEvaluator.markPrototypeMutation(node)
		}
		symbol := staticEvaluator.referenceSymbol(node)
		if symbol == nil {
			return
		}
		if facts := staticEvaluator.escapeFacts; facts != nil && flag&staticReferencePropertyMutation != 0 {
			if facts.call == nil {
				facts.explicit[symbol] = true
			} else {
				if facts.sites[symbol] == nil {
					facts.sites[symbol] = make(map[*ast.Node]bool)
				}
				parent := utils.OutermostTransparentExpression(node).Parent
				direct := !ast.IsSpreadElement(parent) || parent.Parent != facts.call
				facts.sites[symbol][facts.call] = direct || facts.sites[symbol][facts.call]
			}
			if facts.call != nil && flag&staticReferenceCallEscape != 0 {
				if facts.visited[symbol]&flag == flag {
					return
				}
				facts.visited[symbol] |= flag
			} else if staticEvaluator.referenceFlags[symbol]&flag == flag {
				return
			}
		} else if staticEvaluator.referenceFlags[symbol]&flag == flag {
			return
		}
		if staticEvaluator.referenceFlags == nil {
			staticEvaluator.referenceFlags = make(map[*ast.Symbol]staticReferenceFlags, 8)
		}
		if staticEvaluator.referenceFlags[symbol]&flag != flag {
			staticEvaluator.referenceFlags[symbol] |= flag
			staticEvaluator.invalidateMutationValues()
		}
		latestBinding := staticEvaluator.latestBindingTransfer(symbol)
		if flag&staticReferencePropertyMutation != 0 && staticEvaluator.escapeFacts != nil {
			for _, transfer := range staticEvaluator.storedReferences[symbol] {
				// A direct property write follows aliases of the receiver.
				// Only an escaping call can also mutate its stored values.
				if !transfer.binding && flag&staticReferenceCallEscape == 0 {
					continue
				}
				if !staticEvaluator.transferAvailable(transfer) || transfer.binding && latestBinding != nil && transfer.site.End() < latestBinding.End() {
					continue
				}
				flags := flag &^ staticReferenceCallReceiver
				if transfer.binding && ast.IsDestructuringAssignment(transfer.site) {
					flags |= staticReferenceNestedMutation
				}
				// transfer.value is always an AST node from staticEvaluator.sourceFile.
				savedForeign := staticEvaluator.inForeignFile
				staticEvaluator.inForeignFile = false
				if transfer.copied {
					staticEvaluator.markCopiedReferences(transfer.value, flags)
				} else {
					staticEvaluator.markReference(transfer.value, flags)
				}
				staticEvaluator.inForeignFile = savedForeign
			}
		}
		if latestBinding != nil && flag&staticReferenceCallEscape != 0 {
			return
		}
		if flag&staticReferencePropertyMutation == 0 || len(symbol.Declarations()) != 1 {
			return
		}
		declaration := symbol.Declarations()[0]
		staticEvaluator.enterNodeFile(declaration)
		if declaration.Kind == ast.KindBindingElement {
			root := utils.EnclosingVariableDeclarationOfBindingElement(declaration)
			if root == nil {
				return
			}
			for binding := declaration; binding.Kind == ast.KindBindingElement; binding = binding.Parent.Parent {
				element := binding.AsBindingElement()
				// Rest creates a fresh container. Only a nested mutation can
				// reach the references copied into it.
				if element.DotDotDotToken != nil && flag&staticReferenceNestedMutation == 0 {
					return
				}
				if element.DotDotDotToken != nil && flag&staticReferenceCallEscape != 0 &&
					staticEvaluator.hasOnlyPrimitiveChildren(root.AsVariableDeclaration().Initializer) {
					return
				}
				staticEvaluator.markReference(element.Initializer, flag)
				flag |= staticReferenceNestedMutation
			}
			declaration = root
		}
		if declaration.Kind != ast.KindVariableDeclaration {
			if flag&staticReferenceCallEscape != 0 {
				staticEvaluator.markReturnedReferences(declaration, flag)
			}
			return
		}
		// A local alias may still share its initializer's aggregate even when
		// the binding has other writes. Propagate only property mutations;
		// replacing the alias itself must not taint the original value. The
		// already-marked check above also terminates circular alias chains.
		node = utils.SkipAssertionsAndParens(declaration.AsVariableDeclaration().Initializer)
	}
	if node == nil || flag&staticReferencePropertyMutation == 0 {
		return
	}
	// Follow only expressions that can return the same reference. Conditions,
	// computed keys and function bodies do not alias the expression's value.
	switch node.Kind {
	case ast.KindConditionalExpression:
		expression := node.AsConditionalExpression()
		staticEvaluator.markReference(expression.WhenTrue, flag)
		staticEvaluator.markReference(expression.WhenFalse, flag)
	case ast.KindBinaryExpression:
		expression := node.AsBinaryExpression()
		switch expression.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken,
			ast.KindAmpersandAmpersandEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken:
			staticEvaluator.markReference(expression.Left, flag)
			staticEvaluator.markReference(expression.Right, flag)
		case ast.KindCommaToken, ast.KindEqualsToken:
			staticEvaluator.markReference(expression.Right, flag)
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if flag&staticReferenceNestedMutation != 0 && flag&staticReferenceCallReceiver == 0 {
			staticEvaluator.markPrototypeMutation(node)
		}
		staticEvaluator.markReference(utils.AccessExpressionObject(node), (flag&^staticReferenceCallReceiver)|staticReferenceNestedMutation)
	case ast.KindObjectLiteralExpression:
		if flag&staticReferenceNestedMutation != 0 {
			for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
				switch property.Kind {
				case ast.KindPropertyAssignment:
					staticEvaluator.markReference(property.AsPropertyAssignment().Initializer, flag&^staticReferenceCallReceiver)
				case ast.KindShorthandPropertyAssignment:
					staticEvaluator.markReference(property.Name(), flag&^staticReferenceCallReceiver)
				case ast.KindSpreadAssignment:
					staticEvaluator.markCopiedReferences(property.Expression(), flag)
				case ast.KindMethodDeclaration, ast.KindGetAccessor:
					if flag&staticReferenceCallEscape != 0 {
						staticEvaluator.markReturnedReferences(property, flag)
					}
				}
			}
		}
	case ast.KindArrayLiteralExpression:
		if flag&staticReferenceNestedMutation != 0 {
			for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
				if ast.IsSpreadElement(element) {
					staticEvaluator.markCopiedReferences(element.Expression(), flag)
					continue
				}
				staticEvaluator.markReference(element, flag&^staticReferenceCallReceiver)
			}
		}
	case ast.KindCallExpression:
		if flag&staticReferenceCallEscape != 0 &&
			!staticEvaluator.isBuiltinMethodValue(node.Expression(), "Array", "of") &&
			!staticEvaluator.isKnownObjectOperation(node, node.Expression()) {
			staticEvaluator.markCallReceiver(node.Expression(), flag|staticReferenceCallReceiver)
		}
		if argument, ok := staticEvaluator.objectPassThroughArgument(node); ok {
			staticEvaluator.markReference(argument, flag)
		} else if staticEvaluator.isBuiltinMethodValue(node.Expression(), "Object", "assign") {
			for _, argument := range node.Arguments() {
				spread := ast.IsSpreadElement(argument)
				argumentFlag := flag
				if spread {
					argument = argument.Expression()
					argumentFlag |= staticReferenceNestedMutation
				}
				if spread {
					staticEvaluator.markCopiedReferences(argument, argumentFlag)
				} else if argumentFlag&staticReferenceNestedMutation != 0 {
					staticEvaluator.markCopiedReferences(argument, argumentFlag)
				} else {
					staticEvaluator.markReference(argument, argumentFlag)
				}
				// A leading spread may be empty, so the next argument can
				// still be the target returned by Object.assign.
				if !spread && flag&staticReferenceNestedMutation == 0 {
					break
				}
			}
		} else if flag&staticReferenceNestedMutation != 0 {
			callee := utils.SkipAssertionsAndParens(node.Expression())
			if name, ok := staticEvaluator.evalAccessExpressionKey(callee); ok && name == "of" &&
				staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(callee), "Array") {
				for _, argument := range node.Arguments() {
					if ast.IsSpreadElement(argument) {
						staticEvaluator.markCopiedReferences(argument.Expression(), flag)
					} else {
						staticEvaluator.markReference(argument, flag)
					}
				}
			}
		}
	case ast.KindNewExpression:
		if flag&staticReferenceCallEscape != 0 {
			staticEvaluator.markReference(node.Expression(), flag)
		}
	case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindClassExpression:
		if flag&staticReferenceCallEscape != 0 {
			staticEvaluator.markReturnedReferences(node, flag)
		}
	}
}

// A lexical binding is still a possible write target inside with, but
// reading the name can produce a property of the with object instead.
func (staticEvaluator *StaticStringEvaluator) readSymbol(node *ast.Node) *ast.Symbol {
	if !staticEvaluator.inForeignFile && staticEvaluator.HasBlockFunctionCopy != nil && staticEvaluator.HasBlockFunctionCopy(node, node.Text()) {
		return nil
	}
	symbol := staticEvaluator.referenceSymbol(node)
	if utils.CrossesWithScope(node, symbol) {
		return nil
	}
	return symbol
}

func (staticEvaluator *StaticStringEvaluator) referenceSymbol(node *ast.Node) *ast.Symbol {
	if !staticEvaluator.inForeignFile && staticEvaluator.referenceResolver != nil {
		if symbol := staticEvaluator.referenceResolver.Resolve(node); symbol != nil {
			return symbol
		}
	}
	// GetSymbolAtLocation gives no answer in a with body. ResolveName
	// still supplies the lexical candidate needed to track possible writes.
	if node.Flags&ast.NodeFlagsInWithStatement != 0 && staticEvaluator.typeChecker != nil {
		return staticEvaluator.typeChecker.ResolveName(node.Text(), node, ast.SymbolFlagsValue|ast.SymbolFlagsAlias, false)
	}
	return utils.GetReferenceSymbol(node, staticEvaluator.typeChecker)
}

func isMutatingArrayMethod(name string) bool {
	switch name {
	case "copyWithin", "fill", "pop", "push", "reverse", "shift", "sort", "splice", "unshift":
		return true
	default:
		return false
	}
}

func staticValueIsTsgoSafe(value any) bool {
	switch value.(type) {
	case bool, staticNullValue, staticUndefinedValue, staticNumberValue, staticSymbolValue, *big.Int, *staticStringNode, *staticRegExpNode, *staticObjectValue, *staticArrayValue:
		return false
	default:
		return value != nil
	}
}

func staticValueAsString(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case *staticStringNode:
		node := (*ast.Node)(value)
		switch node.Kind {
		case ast.KindStringLiteral:
			return node.AsStringLiteral().Text, true
		case ast.KindNoSubstitutionTemplateLiteral:
			return node.AsNoSubstitutionTemplateLiteral().Text, true
		}
	}
	return "", false
}

func staticValueIsString(value any) bool {
	_, ok := staticValueAsString(value)
	return ok
}

func staticValueNullish(value any) bool {
	switch value.(type) {
	case staticNullValue, staticUndefinedValue:
		return true
	default:
		return false
	}
}

func staticValueUndefined(value any) bool {
	_, ok := value.(staticUndefinedValue)
	return ok
}

// staticValueKind is the JavaScript typeof-like classification `===` needs.
// Objects and arrays compare by identity, which folding does not model.
type staticValueKind uint8

const (
	staticKindUnknown staticValueKind = iota
	staticKindString
	staticKindNumber
	staticKindBigInt
	staticKindBoolean
	staticKindSymbol
	staticKindNull
	staticKindUndefined
)

func staticValueKindOf(value any) staticValueKind {
	switch value.(type) {
	case *big.Int:
		return staticKindBigInt
	case bool:
		return staticKindBoolean
	case staticSymbolValue:
		return staticKindSymbol
	case staticNullValue:
		return staticKindNull
	case staticUndefinedValue:
		return staticKindUndefined
	}
	if staticValueIsString(value) {
		return staticKindString
	}
	if _, isNumber := value.(interface{ IsNaN() bool }); isNumber {
		return staticKindNumber
	}
	return staticKindUnknown
}

// staticSameValueZeroKey is a comparable map key for a folded primitive.
type staticSameValueZeroKey struct {
	kind  staticValueKind
	value any
}

// StaticValueSameValueZeroKey returns a comparable key such that two folded
// primitives have equal keys exactly when StaticValuesSameValueZero reports
// them equal, so callers can index values instead of comparing pairwise. It
// reports false for values without a modeled primitive identity.
func StaticValueSameValueZeroKey(value any) (any, bool) {
	kind := staticValueKindOf(value)
	switch kind {
	case staticKindBigInt:
		integer, ok := value.(*big.Int)
		if !ok {
			return nil, false
		}
		return staticSameValueZeroKey{kind, integer.String()}, true
	case staticKindString:
		text, _ := staticValueAsString(value)
		return staticSameValueZeroKey{kind, text}, true
	case staticKindNumber:
		number, ok := staticValueToNumber(value)
		if !ok {
			return nil, false
		}
		if math.IsNaN(number) {
			return staticSameValueZeroKey{kind, "NaN"}, true
		}
		if number == 0 {
			number = 0 // SameValueZero: -0 and +0 share a key.
		}
		return staticSameValueZeroKey{kind, number}, true
	case staticKindBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, false
		}
		return staticSameValueZeroKey{kind, flag}, true
	case staticKindSymbol:
		symbol, ok := value.(staticSymbolValue)
		if !ok {
			return nil, false
		}
		return staticSameValueZeroKey{kind, symbol}, true
	case staticKindNull, staticKindUndefined:
		return staticSameValueZeroKey{kind: kind}, true
	}
	return nil, false
}

// StaticValuesSameValueZero compares two folded primitives as JavaScript Map
// keys. Aggregate values have no modeled identity.
func StaticValuesSameValueZero(left, right any) (equal, known bool) {
	if !IsPrimitiveStaticValue(left) || !IsPrimitiveStaticValue(right) {
		return false, false
	}
	if leftNumber, ok := left.(jsnum.Number); ok && leftNumber.IsNaN() {
		rightNumber, ok := right.(jsnum.Number)
		return ok && rightNumber.IsNaN(), true
	}
	return staticValuesStrictEqual(left, right)
}

// staticValuesStrictEqual implements the strict equality comparison over folded
// values. Comparing across kinds is always false, including `1n === 1`.
func staticValuesStrictEqual(left any, right any) (equal bool, ok bool) {
	leftKind := staticValueKindOf(left)
	rightKind := staticValueKindOf(right)
	if leftKind == staticKindUnknown || rightKind == staticKindUnknown {
		if staticValueIsAggregate(left) && rightKind != staticKindUnknown ||
			staticValueIsAggregate(right) && leftKind != staticKindUnknown {
			return false, true
		}
		return false, false
	}
	if leftKind != rightKind {
		return false, true
	}

	switch leftKind {
	case staticKindBigInt:
		leftInteger, leftOK := left.(*big.Int)
		rightInteger, rightOK := right.(*big.Int)
		if !leftOK || !rightOK {
			return false, false
		}
		return leftInteger.Cmp(rightInteger) == 0, true
	case staticKindString:
		leftText, _ := staticValueAsString(left)
		rightText, _ := staticValueAsString(right)
		return ecmascript.CompareStrings(leftText, rightText) == 0, true
	case staticKindNumber:
		leftNumber, leftOk := staticValueToNumber(left)
		rightNumber, rightOk := staticValueToNumber(right)
		if !leftOk || !rightOk {
			return false, false
		}
		return leftNumber == rightNumber, true
	case staticKindBoolean:
		leftFlag, leftOk := left.(bool)
		rightFlag, rightOk := right.(bool)
		if !leftOk || !rightOk {
			return false, false
		}
		return leftFlag == rightFlag, true
	case staticKindSymbol:
		leftSymbol, leftOK := left.(staticSymbolValue)
		rightSymbol, rightOK := right.(staticSymbolValue)
		known := leftOK && rightOK
		return known && leftSymbol == rightSymbol, known
	}
	return true, true
}

func staticValueIsAggregate(value any) bool {
	switch value.(type) {
	case *staticRegExpNode, *staticObjectValue, *staticArrayValue:
		return true
	default:
		return false
	}
}

func staticValueTruthy(value any) (truthy bool, ok bool) {
	switch value := value.(type) {
	case *big.Int:
		return value.Sign() != 0, true
	case string:
		return value != "", true
	case staticNumberValue:
		return value != 0 && !value.IsNaN(), true
	case *staticStringNode:
		stringValue, _ := staticValueAsString(value)
		return stringValue != "", true
	case bool:
		return value, true
	case staticSymbolValue:
		return true, true
	case staticNullValue, staticUndefinedValue:
		return false, true
	case *staticRegExpNode, *staticObjectValue, *staticArrayValue:
		return true, true
	default:
		return evaluatorBool(func() bool { return evaluator.IsTruthy(value) })
	}
}

func staticValueToString(value any) (string, bool) {
	switch value := value.(type) {
	case *big.Int:
		return value.String(), true
	case string:
		return value, true
	case staticNumberValue:
		return ecmascript.NumberToString(float64(value)), true
	case *staticStringNode:
		return staticValueAsString(value)
	case *staticRegExpNode:
		return utils.RegExpLiteralStringValue((*ast.Node)(value).Text()), true
	case bool:
		if value {
			return "true", true
		}
		return "false", true
	case staticNullValue:
		return "null", true
	case staticUndefinedValue:
		return "undefined", true
	case staticSymbolValue:
		// JavaScript's implicit ToString(Symbol) throws. Symbol keys remain
		// first-class values and are never coerced into invented string names.
		return "", false
	case *staticArrayValue:
		return staticArrayToString(value)
	case *staticObjectValue:
		if _, overridesToString := staticObjectOwnProperty(value, "toString"); overridesToString || value.prototypeSet {
			return "", false
		}
		return "[object Object]", true
	default:
		return evaluatorString(func() string { return evaluator.AnyToString(value) })
	}
}

// staticArrayToString implements `Array.prototype.join(',')`, which is what
// an array coerces to via the default ToString. Nullish elements fold to "",
// not "null"/"undefined" as a direct string conversion would give.
func staticArrayToString(value *staticArrayValue) (string, bool) {
	return staticArrayJoin(value, ",")
}

func staticArrayJoin(value *staticArrayValue, separator string) (string, bool) {
	if value == nil || value.length < 0 {
		return "", false
	}
	var builder strings.Builder
	capacity := 0
	if value.length > 1 {
		separatorCount := value.length - 1
		if len(separator) > 0 && separatorCount > maxStaticStringLength/len(separator) {
			return "", false
		}
		capacity = separatorCount * len(separator)
	}
	for i := range value.length {
		element := value.element(i)
		elementLength := 0
		switch element := element.(type) {
		case string:
			elementLength = len(element)
		case *staticStringNode:
			stringValue, _ := staticValueAsString(element)
			elementLength = len(stringValue)
		case bool:
			if element {
				elementLength = len("true")
			} else {
				elementLength = len("false")
			}
		}
		if elementLength > maxStaticStringLength-capacity {
			return "", false
		}
		capacity += elementLength
	}
	builder.Grow(capacity)
	for i := range value.length {
		element := value.element(i)
		if i > 0 {
			if len(separator) > maxStaticStringLength-builder.Len() {
				return "", false
			}
			builder.WriteString(separator)
		}
		if staticValueNullish(element) {
			continue
		}
		part, ok := staticValueToString(element)
		if !ok {
			return "", false
		}
		if len(part) > maxStaticStringLength-builder.Len() {
			return "", false
		}
		builder.WriteString(part)
	}
	return ecmascript.CombineSurrogatePairs(builder.String()), true
}

func evaluatorBool(fn func() bool) (value bool, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return fn(), true
}

func evaluatorString(fn func() string) (value string, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return fn(), true
}

func isIdentifierWithText(node *ast.Node, text string) bool {
	return node != nil && node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == text
}
