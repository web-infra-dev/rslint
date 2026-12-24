package no_useless_default_assignment

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_useless_default_assignment.schema.json
var schemaJSON []byte

// NoUselessDefaultAssignmentRule mirrors
// @typescript-eslint/no-useless-default-assignment.
//
// It flags default values (`= expr`) attached to destructuring binding
// elements or anonymous-function parameters whose underlying type cannot
// possibly be `undefined` — the default is unreachable. It also collapses
// `= undefined` defaults to the optional-syntax form on parameters that
// admit undefined.
//
// https://typescript-eslint.io/rules/no-useless-default-assignment
// Upstream source: packages/eslint-plugin/src/rules/no-useless-default-assignment.ts
var NoUselessDefaultAssignmentRule = rule.CreateRule(rule.Rule{
	Name:             "no-useless-default-assignment",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run:              run,
})

type Options struct {
	allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing bool
}

func parseOptions(options []any) Options {
	opts := Options{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	if v, ok := optsMap["allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing"].(bool); ok {
		opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing = v
	}
	return opts
}

func buildNoStrictNullCheckMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noStrictNullCheck",
		Description: "This rule requires the `strictNullChecks` compiler option to be turned on to function correctly.",
	}
}

func buildPreferOptionalSyntaxMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferOptionalSyntax",
		Description: "Using `= undefined` to make a parameter optional adds unnecessary runtime logic. Use the `?` optional syntax instead.",
	}
}

func buildUselessDefaultAssignmentMessage(kind string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "uselessDefaultAssignment",
		Description: "Default value is useless because the " + kind + " is not optional.",
		Data:        map[string]string{"type": kind},
	}
}

func buildUselessUndefinedMessage(kind string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "uselessUndefined",
		Description: "Default value is useless because it is undefined. Optional " + kind + "s are already undefined by default.",
		Data:        map[string]string{"type": kind},
	}
}

func run(ctx rule.RuleContext, options []any) rule.RuleListeners {
	if ctx.TypeChecker == nil {
		return rule.RuleListeners{}
	}

	opts := parseOptions(options)
	compilerOptions := program.FromContext(&ctx).Options()
	isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(compilerOptions, compilerOptions.StrictNullChecks)
	if !isStrictNullChecks && !opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing {
		ctx.ReportRange(core.NewTextRange(0, 0), buildNoStrictNullCheckMessage())
	}

	return rule.RuleListeners{
		ast.KindParameter: func(node *ast.Node) {
			initializer := node.AsParameterDeclaration().Initializer
			if initializer == nil {
				return
			}
			checkAssignmentPattern(ctx, node, initializer)
		},
		ast.KindBindingElement: func(node *ast.Node) {
			initializer := node.AsBindingElement().Initializer
			if initializer == nil {
				return
			}
			checkAssignmentPattern(ctx, node, initializer)
		},
		ast.KindShorthandPropertyAssignment: func(node *ast.Node) {
			spa := node.AsShorthandPropertyAssignment()
			if spa == nil || spa.ObjectAssignmentInitializer == nil || !utils.IsInDestructuringAssignment(node) {
				return
			}
			checkAssignmentPattern(ctx, node, spa.ObjectAssignmentInitializer)
		},
		ast.KindBinaryExpression: func(node *ast.Node) {
			if !utils.IsDefaultValueInDestructuringAssignment(node) {
				return
			}
			checkAssignmentPattern(ctx, node, node.AsBinaryExpression().Right)
		},
	}
}

// checkAssignmentPattern is the tsgo equivalent of upstream's
// `checkAssignmentPattern(node)`. `node` is either a Parameter or a
// BindingElement that owns a non-nil Initializer (== ESLint's
// `AssignmentPattern.right`). `initializer` is the same field, already
// unwrapped so callers don't repeat the field access.
func checkAssignmentPattern(ctx rule.RuleContext, node *ast.Node, initializer *ast.Node) {
	// `= undefined` branch — mirrors upstream's
	// `node.right.type === Identifier && node.right.name === 'undefined'`.
	// Upstream's check is lexical (does not skip parens / TS wrappers); we
	// match that with IsUndefinedIdentifier's paren-only unwrap.
	if utils.IsUndefinedIdentifier(initializer) {
		if node.Kind == ast.KindParameter {
			param := node.AsParameterDeclaration()
			if param.Type != nil {
				typeFromAnno := checker.Checker_getTypeFromTypeNode(ctx.TypeChecker, param.Type)
				if canBeUndefined(typeFromAnno) {
					reportPreferOptionalSyntax(ctx, node, initializer)
					return
				}
			}
		}
		reportUselessUndefined(ctx, node, initializer, typeLabel(node))
		return
	}

	switch node.Kind {
	case ast.KindParameter:
		checkParameterContextualType(ctx, node, initializer)
	case ast.KindBindingElement:
		checkBindingElement(ctx, node, initializer)
	}
}

// checkParameterContextualType handles the
// `parent === ArrowFunctionExpression || FunctionExpression` arm. In tsgo the
// parent function kinds that map to it are ArrowFunction / FunctionExpression
// / MethodDeclaration / Constructor / GetAccessor / SetAccessor — the
// non-anonymous FunctionDeclaration kind is intentionally excluded, matching
// upstream's early-return for top-level function declarations. For each, we
// ask the checker for a contextual signature and use its parameter type; if
// no contextual type is available the rule says nothing.
func checkParameterContextualType(ctx rule.RuleContext, paramNode *ast.Node, initializer *ast.Node) {
	parent := paramNode.Parent
	if parent == nil {
		return
	}
	if !isAnonymousFunctionLike(parent) {
		return
	}

	paramIndex := indexOfParameter(parent, paramNode)
	if paramIndex < 0 {
		return
	}

	contextualType := checker.Checker_getContextualType(ctx.TypeChecker, parent, checker.ContextFlagsNone)
	if contextualType == nil {
		return
	}

	signatures := utils.GetCallSignatures(ctx.TypeChecker, contextualType)
	if len(signatures) == 0 {
		return
	}
	contextualSig := signatures[0]
	// Upstream short-circuits when the contextual signature IS this very
	// function's own declaration — there is no "outside" contract to enforce.
	if checker.Signature_declaration(contextualSig) == parent {
		return
	}

	params := checker.Signature_parameters(contextualSig)
	if paramIndex >= len(params) {
		return
	}
	paramSymbol := params[paramIndex]
	if paramSymbol == nil {
		return
	}

	// Rest parameter on the contextual side — the user's parameter resolves
	// to the element type of an iterable, so a default value remains
	// meaningful per element. Skip.
	if paramSymbol.ValueDeclaration() != nil && ast.IsParameterDeclaration(paramSymbol.ValueDeclaration()) {
		decl := paramSymbol.ValueDeclaration().AsParameterDeclaration()
		if decl.DotDotDotToken != nil {
			return
		}
	}

	if utils.IsSymbolFlagSet(paramSymbol, ast.SymbolFlagsOptional) {
		return
	}

	paramType := checker.Checker_getTypeOfSymbol(ctx.TypeChecker, paramSymbol)
	if utils.IsTypeParameter(paramType) {
		return
	}
	if canBeUndefined(paramType) {
		return
	}

	reportUselessDefaultAssignment(ctx, paramNode, initializer, "parameter")
}

// checkBindingElement handles the `parent === Property || ArrayPattern` arm:
// for an object-pattern element we look up the property in the source type;
// for an array-pattern element we resolve the tuple slot.
func checkBindingElement(ctx rule.RuleContext, beNode *ast.Node, initializer *ast.Node) {
	parent := beNode.Parent
	if parent == nil {
		return
	}
	switch parent.Kind {
	case ast.KindObjectBindingPattern:
		propType := getTypeOfBindingElementProperty(ctx, beNode)
		if propType == nil {
			return
		}
		if canBeUndefined(propType) {
			return
		}
		reportUselessDefaultAssignment(ctx, beNode, initializer, "property")
	case ast.KindArrayBindingPattern:
		sourceType := getSourceTypeForPattern(ctx, parent)
		if sourceType == nil {
			return
		}
		if !checker.IsTupleType(sourceType) {
			return
		}
		elementIndex := indexOfBindingElement(parent, beNode)
		if elementIndex < 0 {
			return
		}
		visited := make(map[*checker.Type]bool)
		minLength, _ := tupleLengthBounds(ctx.TypeChecker, sourceType, visited)
		if elementIndex >= minLength {
			return
		}
		if tupleElementCanBeUndefined(ctx.TypeChecker, sourceType, elementIndex, elementIndex, visited) {
			return
		}
		reportUselessDefaultAssignment(ctx, beNode, initializer, "property")
	}
}

// typeCanBeUndefined conservatively reports whether a runtime value of type `t`
// can evaluate to `undefined`. Unlike `canBeUndefined`, it resolves base
// constraints for type parameters, indexed accesses, conditional types,
// substitutions, and string-mapping types, treats `void` and unconstrained
// instantiable types as potentially `undefined`, and checks intersections so
// that an intersection rules out `undefined` if any constituent does.
func typeCanBeUndefined(tc *checker.Checker, t *checker.Type, visited map[*checker.Type]bool) bool {
	if t == nil {
		return true
	}
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsUndefined|checker.TypeFlagsVoid) != 0 {
		return true
	}
	isMappedObject := flags&checker.TypeFlagsObject != 0 && checker.Type_objectFlags(t)&checker.ObjectFlagsMapped != 0
	if !isMappedObject && flags&(checker.TypeFlagsUnion|
		checker.TypeFlagsIntersection|
		checker.TypeFlagsTypeParameter|
		checker.TypeFlagsIndexedAccess|
		checker.TypeFlagsConditional|
		checker.TypeFlagsSubstitution|
		checker.TypeFlagsStringMapping) == 0 {
		return false
	}
	if visited == nil {
		visited = make(map[*checker.Type]bool)
	} else if visited[t] {
		return true
	}
	visited[t] = true
	defer delete(visited, t)

	if flags&checker.TypeFlagsUnion != 0 {
		for _, part := range t.Types() {
			if typeCanBeUndefined(tc, part, visited) {
				return true
			}
		}
		return false
	}
	if flags&checker.TypeFlagsIntersection != 0 {
		parts := t.Types()
		if len(parts) == 0 {
			return true
		}
		for _, part := range parts {
			if !typeCanBeUndefined(tc, part, visited) {
				return false
			}
		}
		return true
	}
	// Deferred `keyof` mapped types (`Partial<T>`, `Readonly<T>`, `Required<T>`,
	// `{ [K in keyof T]: ... }`, `Partial<T['a']>`) preserve `undefined` when their
	// mapped target instantiates to `undefined`.
	if isMappedObject {
		constraintType := checker.Checker_getConstraintTypeFromMappedType(tc, t)
		if constraintType != nil && checker.Type_flags(constraintType)&checker.TypeFlagsIndex != 0 {
			return typeCanBeUndefined(tc, constraintType.AsIndexType().Target(), visited)
		}
		return false
	}
	constraint := checker.Checker_getBaseConstraintOfType(tc, t)
	if constraint == nil || constraint == t {
		return true
	}
	return typeCanBeUndefined(tc, constraint, visited)
}

// tupleLengthBounds computes the guaranteed minimum runtime length and maximum
// runtime length (or -1 if unbounded) of a tuple type, union/intersection of
// tuple types, or type parameter constrained to one. Non-tuple arrays and
// unconstrained types return (0, -1).
func tupleLengthBounds(tc *checker.Checker, t *checker.Type, visited map[*checker.Type]bool) (int, int) {
	if t == nil || visited[t] {
		return 0, -1
	}
	visited[t] = true
	defer delete(visited, t)

	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		minLen := -1
		maxLen := 0
		for _, part := range t.Types() {
			pMin, pMax := tupleLengthBounds(tc, part, visited)
			if minLen < 0 || pMin < minLen {
				minLen = pMin
			}
			if maxLen >= 0 {
				if pMax < 0 {
					maxLen = -1
				} else if pMax > maxLen {
					maxLen = pMax
				}
			}
		}
		if minLen < 0 {
			return 0, -1
		}
		return minLen, maxLen
	}

	if flags&checker.TypeFlagsIntersection != 0 {
		minLen := 0
		maxLen := -1
		for _, part := range t.Types() {
			pMin, pMax := tupleLengthBounds(tc, part, visited)
			if pMin > minLen {
				minLen = pMin
			}
			if pMax >= 0 && (maxLen < 0 || pMax < maxLen) {
				maxLen = pMax
			}
		}
		if maxLen >= 0 && minLen > maxLen {
			return 0, -1
		}
		return minLen, maxLen
	}

	if checker.IsTupleType(t) {
		target := t.TargetTupleType()
		infos := target.ElementInfos()
		args := checker.Checker_getTypeArguments(tc, t)
		minLen := 0
		maxLen := 0
		for i, info := range infos {
			elFlags := info.TupleElementFlags()
			switch {
			case elFlags&checker.ElementFlagsRequired != 0:
				minLen++
				if maxLen >= 0 {
					maxLen++
				}
			case elFlags&checker.ElementFlagsOptional != 0:
				if maxLen >= 0 {
					maxLen++
				}
			case elFlags&checker.ElementFlagsRest != 0:
				maxLen = -1
			case elFlags&checker.ElementFlagsVariadic != 0:
				if i < len(args) {
					vMin, vMax := tupleLengthBounds(tc, args[i], visited)
					minLen += vMin
					if maxLen >= 0 {
						if vMax < 0 {
							maxLen = -1
						} else {
							maxLen += vMax
						}
					}
				} else {
					maxLen = -1
				}
			}
		}
		return minLen, maxLen
	}

	if constraint := checker.Checker_getBaseConstraintOfType(tc, t); constraint != nil && constraint != t {
		return tupleLengthBounds(tc, constraint, visited)
	}
	return 0, -1
}

// tupleElementCanBeUndefined reports whether an element landing at any runtime
// offset in `[minIdx, maxIdx]` (where `maxIdx < 0` means unbounded above) of
// `t` can evaluate to `undefined`.
func tupleElementCanBeUndefined(tc *checker.Checker, t *checker.Type, minIdx int, maxIdx int, visited map[*checker.Type]bool) bool {
	if t == nil || minIdx < 0 || (maxIdx >= 0 && minIdx > maxIdx) || visited[t] {
		return true
	}
	visited[t] = true
	defer delete(visited, t)

	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		for _, part := range t.Types() {
			_, pMax := tupleLengthBounds(tc, part, visited)
			if pMax >= 0 && pMax <= minIdx {
				// This union branch can never be long enough to supply an offset >= minIdx.
				continue
			}
			partMaxIdx := maxIdx
			if pMax >= 0 && (partMaxIdx < 0 || partMaxIdx >= pMax) {
				partMaxIdx = pMax - 1
			}
			if tupleElementCanBeUndefined(tc, part, minIdx, partMaxIdx, visited) {
				return true
			}
		}
		return false
	}

	if flags&checker.TypeFlagsIntersection != 0 {
		parts := t.Types()
		if len(parts) == 0 {
			return true
		}
		partMaxLens := make([]int, len(parts))
		minLen := 0
		tMax := -1
		for i, part := range parts {
			pMin, pMax := tupleLengthBounds(tc, part, visited)
			partMaxLens[i] = pMax
			if pMin > minLen {
				minLen = pMin
			}
			if pMax >= 0 && (tMax < 0 || pMax < tMax) {
				tMax = pMax
			}
		}
		if tMax >= 0 && minLen > tMax {
			tMax = -1
		}
		if tMax >= 0 && tMax <= minIdx {
			return false
		}
		effMaxIdx := maxIdx
		if tMax >= 0 && (effMaxIdx < 0 || effMaxIdx >= tMax) {
			effMaxIdx = tMax - 1
		}
		for i, part := range parts {
			pMax := partMaxLens[i]
			if pMax >= 0 && (effMaxIdx < 0 || effMaxIdx >= pMax) {
				continue
			}
			if !tupleElementCanBeUndefined(tc, part, minIdx, effMaxIdx, visited) {
				return false
			}
		}
		return true
	}

	if checker.IsTupleType(t) {
		target := t.TargetTupleType()
		infos := target.ElementInfos()
		args := checker.Checker_getTypeArguments(tc, t)
		cumMin := 0
		cumMax := 0
		for i, info := range infos {
			elFlags := info.TupleElementFlags()
			var eMin, eMax int
			switch {
			case elFlags&checker.ElementFlagsRequired != 0:
				eMin, eMax = 1, 1
			case elFlags&checker.ElementFlagsOptional != 0:
				eMin, eMax = 0, 1
			case elFlags&checker.ElementFlagsRest != 0:
				eMin, eMax = 0, -1
			case elFlags&checker.ElementFlagsVariadic != 0:
				if i < len(args) {
					eMin, eMax = tupleLengthBounds(tc, args[i], visited)
				} else {
					eMin, eMax = 0, -1
				}
			}

			if eMax != 0 && (maxIdx < 0 || cumMin <= maxIdx) && (cumMax < 0 || eMax < 0 || cumMax+eMax-1 >= minIdx) {
				switch {
				case elFlags&checker.ElementFlagsOptional != 0:
					// Optional elements may be omitted/undefined even when
					// strictNullChecks is disabled.
					return true
				case elFlags&(checker.ElementFlagsRequired|checker.ElementFlagsRest) != 0:
					if i >= len(args) || typeCanBeUndefined(tc, args[i], nil) {
						return true
					}
				case elFlags&checker.ElementFlagsVariadic != 0:
					if i >= len(args) {
						return true
					}
					localMin := 0
					if cumMax >= 0 && minIdx > cumMax {
						localMin = minIdx - cumMax
					}
					localMax := -1
					if maxIdx >= 0 {
						localMax = maxIdx - cumMin
					}
					if eMax >= 0 && (localMax < 0 || localMax > eMax-1) {
						localMax = eMax - 1
					}
					if tupleElementCanBeUndefined(tc, args[i], localMin, localMax, visited) {
						return true
					}
				}
			}

			cumMin += eMin
			if cumMax >= 0 {
				if eMax < 0 {
					cumMax = -1
				} else {
					cumMax += eMax
				}
			}
		}
		return false
	}

	if constraint := checker.Checker_getBaseConstraintOfType(tc, t); constraint != nil && constraint != t {
		return tupleElementCanBeUndefined(tc, constraint, minIdx, maxIdx, visited)
	}

	elemType := checker.Checker_getIndexTypeOfType(tc, t, checker.Checker_numberType(tc))
	return elemType == nil || typeCanBeUndefined(tc, elemType, nil)
}

// getTypeOfBindingElementProperty is the tsgo equivalent of upstream's
// `getTypeOfProperty(property)`. The binding element sits inside an
// ObjectBindingPattern; the source of that pattern is what carries the
// property whose type we want.
//
// The optional-symbol branch mirrors the upstream subtlety where an
// optional property destructured directly from a conditional initializer
// (`const { a = ... } = cond ? {a: ...} : {a: ...}`) is treated as
// non-optional iff the property appears in every branch of the conditional.
func getTypeOfBindingElementProperty(ctx rule.RuleContext, beNode *ast.Node) *checker.Type {
	objectPattern := beNode.Parent
	if objectPattern == nil {
		return nil
	}
	sourceType := getSourceTypeForPattern(ctx, objectPattern)
	if sourceType == nil {
		return nil
	}

	be := beNode.AsBindingElement()
	propertyName, ok := getPropertyName(be)
	if !ok {
		return nil
	}

	symbol := checker.Checker_getPropertyOfType(ctx.TypeChecker, sourceType, propertyName)
	if symbol == nil {
		return nil
	}

	if utils.IsSymbolFlagSet(symbol, ast.SymbolFlagsOptional) {
		parent := objectPattern.Parent
		if parent != nil && parent.Kind == ast.KindVariableDeclaration {
			initializer := parent.AsVariableDeclaration().Initializer
			if initializer != nil && hasConditionalInitializer(objectPattern) {
				if !hasPropertyInAllBranches(initializer, propertyName) {
					return nil
				}
			}
		}
	}

	return checker.Checker_getTypeOfSymbol(ctx.TypeChecker, symbol)
}

// getSourceTypeForPattern walks upstream's recursive `getSourceTypeForPattern`,
// translated to tsgo's pattern containers. `pattern` is always a BindingPattern
// (Object/Array) — the binding name of some Parameter, VariableDeclaration,
// or BindingElement.
func getSourceTypeForPattern(ctx rule.RuleContext, pattern *ast.Node) *checker.Type {
	parent := pattern.Parent
	if parent == nil {
		return nil
	}

	switch parent.Kind {
	case ast.KindVariableDeclaration:
		vd := parent.AsVariableDeclaration()
		if vd.Initializer == nil {
			return nil
		}
		return ctx.TypeChecker.GetTypeAtLocation(vd.Initializer)
	case ast.KindParameter:
		return getParameterType(ctx, parent)
	case ast.KindBindingElement:
		beParent := parent.Parent
		if beParent == nil {
			return nil
		}
		switch beParent.Kind {
		case ast.KindObjectBindingPattern:
			return getTypeOfBindingElementProperty(ctx, parent)
		case ast.KindArrayBindingPattern:
			arrayType := getSourceTypeForPattern(ctx, beParent)
			if arrayType == nil {
				return nil
			}
			elementIndex := indexOfBindingElement(beParent, parent)
			return getArrayElementType(ctx, arrayType, elementIndex)
		}
	}
	return nil
}

// getParameterType resolves a destructuring pattern's source via the
// containing function's signature. Mirrors upstream's `isFunction(parent)`
// arm — uses `GetSignatureFromDeclaration` and indexes into the resulting
// parameter symbol list, accounting for `thisParameter` shifting the index
// (the signature parameters slice excludes the `this:` parameter, but the
// function declaration's parameter list includes it at index 0).
func getParameterType(ctx rule.RuleContext, paramNode *ast.Node) *checker.Type {
	funcNode := paramNode.Parent
	if funcNode == nil {
		return nil
	}
	paramIndex := indexOfParameter(funcNode, paramNode)
	if paramIndex < 0 {
		return nil
	}
	signature := ctx.TypeChecker.GetSignatureFromDeclaration(funcNode)
	if signature == nil {
		return nil
	}
	if ast.GetThisParameter(funcNode) != nil {
		paramIndex--
	}
	params := checker.Signature_parameters(signature)
	if paramIndex < 0 || paramIndex >= len(params) {
		return nil
	}
	return checker.Checker_getTypeOfSymbol(ctx.TypeChecker, params[paramIndex])
}

// getArrayElementType mirrors upstream's helper of the same name: tuple slots
// resolve to a fixed element type; non-tuple arrays fall back to the number
// index signature (so `Array<string>` reads as `string`).
func getArrayElementType(ctx rule.RuleContext, arrayType *checker.Type, elementIndex int) *checker.Type {
	if elementIndex < 0 {
		return nil
	}
	if checker.IsTupleType(arrayType) {
		tupleArgs := checker.Checker_getTypeArguments(ctx.TypeChecker, arrayType)
		if elementIndex < len(tupleArgs) {
			return tupleArgs[elementIndex]
		}
		return nil
	}
	numberType := checker.Checker_numberType(ctx.TypeChecker)
	return checker.Checker_getIndexTypeOfType(ctx.TypeChecker, arrayType, numberType)
}

// canBeUndefined is upstream's local helper. Lifts a type to its union
// constituents (a single non-union type is wrapped into a 1-element list by
// UnionTypeParts) and checks for the Undefined flag, plus the any/unknown
// short-circuits that suppress almost every type test in TS.
func canBeUndefined(t *checker.Type) bool {
	if utils.IsTypeAnyType(t) || utils.IsTypeUnknownType(t) {
		return true
	}
	for _, part := range utils.UnionTypeParts(t) {
		if utils.IsTypeFlagSet(part, checker.TypeFlagsUndefined) {
			return true
		}
	}
	return false
}

// hasConditionalInitializer walks up the BindingPattern's ancestors looking
// for the nearest enclosing VariableDeclaration WITH an Initializer that
// happens to be a ConditionalExpression or a LogicalExpression-shaped
// BinaryExpression (`a || b`, `a && b`, `a ?? b` — tsgo flattens these into
// BinaryExpression, where upstream tags them as LogicalExpression).
//
// Mirrors upstream's recursive structure exactly: a VariableDeclaration
// without an Initializer (e.g., the head of `for (const {x = 5} of arr)`)
// does NOT short-circuit — we keep walking up in case an outer
// VariableDeclaration carries the conditional init. In practice the outer
// walk almost always terminates without finding one, but matching upstream
// keeps any edge-case parity intact.
func hasConditionalInitializer(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	if parent.Kind == ast.KindVariableDeclaration {
		if init := parent.AsVariableDeclaration().Initializer; init != nil {
			return isConditionalLike(init)
		}
	}
	return hasConditionalInitializer(parent)
}

func isConditionalLike(expr *ast.Node) bool {
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return false
	}
	if expr.Kind == ast.KindConditionalExpression {
		return true
	}
	if expr.Kind == ast.KindBinaryExpression {
		op := expr.AsBinaryExpression().OperatorToken.Kind
		switch op {
		case ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindQuestionQuestionToken:
			return true
		}
	}
	return false
}

// hasPropertyInAllBranches recursively descends into a ConditionalExpression's
// `consequent` and `alternate` arms (and the tsgo equivalent for `&&`/`||`/`??`,
// which flatten to BinaryExpression). At each leaf, the value MUST be an
// ObjectExpression that defines `propertyName` as a non-spread, non-computed,
// non-method-shorthand property — anything looser would let upstream's symbol
// lookup miss the property, so we mirror its strictness.
func hasPropertyInAllBranches(expression *ast.Node, propertyName string) bool {
	expression = ast.SkipParentheses(expression)
	if expression == nil {
		return false
	}

	switch expression.Kind {
	case ast.KindObjectLiteralExpression:
		for _, prop := range expression.AsObjectLiteralExpression().Properties.Nodes {
			// Upstream filters by `prop.type === Property`, which in ESTree
			// covers all keyed forms: `a: 1` (PropertyAssignment), `a`
			// (ShorthandPropertyAssignment), `a() {}` (MethodDeclaration in
			// object-literal position), `get a() / set a()` (accessors).
			// SpreadAssignment is NOT Property in ESTree, so it's excluded.
			if prop.Kind == ast.KindSpreadAssignment {
				continue
			}
			name := prop.Name()
			if name == nil {
				continue
			}
			parsed, ok := utils.GetStaticPropertyName(name)
			if ok && parsed == propertyName {
				return true
			}
		}
		return false
	case ast.KindConditionalExpression:
		ce := expression.AsConditionalExpression()
		return hasPropertyInAllBranches(ce.WhenTrue, propertyName) &&
			hasPropertyInAllBranches(ce.WhenFalse, propertyName)
	}
	return false
}

// getPropertyName is the BindingElement counterpart of upstream's
// `getPropertyName(node.key)`. The "key" we examine is `PropertyName` when
// the binding was renamed (`{ foo: bar }`) and the binding `Name` (an
// Identifier) when it was shorthand (`{ foo }`).
//
// We delegate the actual literal-form recognition to
// `utils.GetStaticPropertyName`, which already covers every form upstream
// recognizes (Identifier / StringLiteral / NumericLiteral / BigIntLiteral /
// NoSubstitutionTemplateLiteral / null / true / false / RegExp wrapped in
// a ComputedPropertyName) plus normalizes numeric-literal cooked values.
func getPropertyName(be *ast.BindingElement) (string, bool) {
	var key *ast.Node
	if be.PropertyName != nil {
		key = be.PropertyName
	} else {
		key = be.Name()
	}
	if key == nil {
		return "", false
	}
	return utils.GetStaticPropertyName(key)
}

// typeLabel reports `'parameter'` for Parameter nodes and `'property'` for
// BindingElement and destructuring assignment default nodes. Mirrors upstream's
// `node.parent.type === Property || ArrayPattern ? 'property' : 'parameter'`
// without re-checking the parent — the listener routing has already
// established the kind.
func typeLabel(node *ast.Node) string {
	if node.Kind == ast.KindParameter {
		return "parameter"
	}
	return "property"
}

// isAnonymousFunctionLike mirrors upstream's
// `parent === ArrowFunctionExpression || FunctionExpression` check, expanded
// to cover tsgo's separate kinds for methods, constructors, and accessors
// (in ESTree these wrap a FunctionExpression; in tsgo they have dedicated
// kinds). FunctionDeclaration is intentionally excluded — upstream returns
// from `checkAssignmentPattern` without entering the contextual-type arm
// for top-level function declarations.
func isAnonymousFunctionLike(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor:
		return true
	}
	return false
}

// indexOfParameter returns the 0-based position of `paramNode` within the
// enclosing function-like declaration's parameter list. Returns -1 if not
// found.
func indexOfParameter(funcNode *ast.Node, paramNode *ast.Node) int {
	params := funcNode.Parameters()
	for i, p := range params {
		if p == paramNode {
			return i
		}
	}
	return -1
}

// indexOfBindingElement returns the 0-based index of `child` inside its
// containing ObjectBindingPattern or ArrayBindingPattern. Returns -1 if not
// found. tsgo collapses both pattern kinds onto a single "Elements" accessor
// of `BindingPattern`, so we walk that list.
func indexOfBindingElement(pattern *ast.Node, child *ast.Node) int {
	bp := pattern.AsBindingPattern()
	if bp == nil {
		return -1
	}
	for i, el := range bp.Elements.Nodes {
		if el == child {
			return i
		}
	}
	return -1
}

// reportUselessDefaultAssignment emits the `uselessDefaultAssignment`
// diagnostic with the autofix that removes the ` = <initializer>` text.
func reportUselessDefaultAssignment(ctx rule.RuleContext, node *ast.Node, initializer *ast.Node, kind string) {
	ctx.ReportNodeWithDeferredFixes(initializer, buildUselessDefaultAssignmentMessage(kind), func() []rule.RuleFix {
		return []rule.RuleFix{removeDefaultFix(node, initializer)}
	})
}

func reportUselessUndefined(ctx rule.RuleContext, node *ast.Node, initializer *ast.Node, kind string) {
	ctx.ReportRangeWithDeferredFixes(undefinedRange(ctx.SourceFile, initializer), buildUselessUndefinedMessage(kind), func() []rule.RuleFix {
		return []rule.RuleFix{removeDefaultFix(node, initializer)}
	})
}

func undefinedRange(sourceFile *ast.SourceFile, initializer *ast.Node) core.TextRange {
	// Plain identifiers have a fixed spelling. Escaped identifiers and
	// parenthesized expressions still need the scanner's original range.
	const text = "undefined"
	end := initializer.End()
	start := end - len(text)
	if initializer.Kind == ast.KindIdentifier && start >= initializer.Pos() && start >= 0 && end <= len(sourceFile.Text()) && sourceFile.Text()[start:end] == text {
		return core.NewTextRange(start, end)
	}
	return utils.TrimNodeTextRange(sourceFile, initializer)
}

// reportPreferOptionalSyntax combines removeDefaultFix with the `?` insertion
// after the parameter's binding identifier. Upstream only inserts when the
// binding is an Identifier — array/object patterns can't carry the `?`
// syntactically, so we mirror the gate.
func reportPreferOptionalSyntax(ctx rule.RuleContext, node *ast.Node, initializer *ast.Node) {
	ctx.ReportRangeWithDeferredFixes(undefinedRange(ctx.SourceFile, initializer), buildPreferOptionalSyntaxMessage(), func() []rule.RuleFix {
		fix := removeDefaultFix(node, initializer)
		name := node.AsParameterDeclaration().Name()
		if name != nil && name.Kind == ast.KindIdentifier {
			insertPos := name.End()
			return []rule.RuleFix{fix, {Text: "?", Range: core.NewTextRange(insertPos, insertPos)}}
		}
		return []rule.RuleFix{fix}
	})
}

// removeDefaultFix produces the `[leftEnd, initializer.End()]` removal range
// — the same span upstream's `removeDefault(fixer, node)` computes via
// `[node.left.range[1], node.range[1]]`. In ESTree the "left" range includes
// the type annotation (TS attaches `typeAnnotation` to the Identifier); in
// tsgo the type sits on the Parameter itself, so we compute leftEnd as the
// last of Name.End(), QuestionToken.End(), and Type.End() for parameters.
func removeDefaultFix(node *ast.Node, initializer *ast.Node) rule.RuleFix {
	leftEnd := initializer.Pos()
	switch node.Kind {
	case ast.KindParameter:
		param := node.AsParameterDeclaration()
		if name := param.Name(); name != nil {
			leftEnd = name.End()
		}
		if param.QuestionToken != nil && param.QuestionToken.End() > leftEnd {
			leftEnd = param.QuestionToken.End()
		}
		if param.Type != nil && param.Type.End() > leftEnd {
			leftEnd = param.Type.End()
		}
	case ast.KindBindingElement:
		if name := node.AsBindingElement().Name(); name != nil {
			leftEnd = name.End()
		}
	case ast.KindShorthandPropertyAssignment:
		if name := node.AsShorthandPropertyAssignment().Name(); name != nil {
			leftEnd = name.End()
		}
	case ast.KindBinaryExpression:
		if left := node.AsBinaryExpression().Left; left != nil {
			leftEnd = left.End()
		}
	}
	return rule.RuleFix{
		Range: core.NewTextRange(leftEnd, initializer.End()),
		Text:  "",
	}
}
