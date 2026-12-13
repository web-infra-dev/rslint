package no_misused_promises

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_misused_promises.schema.json
var schemaJSON []byte

// Keyword and string literal expressions resolve in tsgo without numeric text
// parsing, sub-expression evaluation, anonymous object/template construction,
// or contextual type queries.
func isIntrinsicLiteralExpression(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	expr = ast.SkipParentheses(expr)
	switch expr.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	default:
		return false
	}
}

// Unknown expressions, spreads and assertions keep the callee-first path.
// For call arguments, these literal and unary forms usually make checking the
// arguments cheaper than resolving all callee signatures first.
func preferArgumentTypeCheck(arguments []*ast.Node) bool {
	for _, argument := range arguments {
		if isIntrinsicLiteralExpression(argument) {
			continue
		}
		if argument == nil {
			return false
		}
		switch ast.SkipParentheses(argument).Kind {
		case ast.KindNumericLiteral, ast.KindBigIntLiteral,
			ast.KindTemplateExpression, ast.KindObjectLiteralExpression,
			ast.KindVoidExpression, ast.KindTypeOfExpression, ast.KindDeleteExpression:
			continue
		default:
			return false
		}
	}
	return true
}

func buildConditionalMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditional",
		Description: "Expected non-Promise value in a boolean conditional.",
	}
}
func buildPredicateMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "predicate",
		Description: "Expected a non-Promise value to be returned.",
	}
}
func buildSpreadMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "spread",
		Description: "Expected a non-Promise value to be spread in an object.",
	}
}
func buildVoidReturnArgumentMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnArgument",
		Description: "Promise returned in function argument where a void return was expected.",
	}
}
func buildVoidReturnAttributeMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnAttribute",
		Description: "Promise-returning function provided to attribute where a void return was expected.",
	}
}
func buildVoidReturnInheritedMethodMessage(heritageTypeName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnInheritedMethod",
		Description: fmt.Sprintf("Promise-returning method provided where a void return was expected by extended/implemented type '%v'.", heritageTypeName),
	}
}
func buildVoidReturnPropertyMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnProperty",
		Description: "Promise-returning function provided to property where a void return was expected.",
	}
}
func buildVoidReturnReturnValueMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnReturnValue",
		Description: "Promise-returning function provided to return value where a void return was expected.",
	}
}
func buildVoidReturnVariableMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnVariable",
		Description: "Promise-returning function provided to variable where a void return was expected.",
	}
}

type NoMisusedPromisesChecksVoidReturnOptions struct {
	Arguments        bool
	Attributes       bool
	InheritedMethods bool
	Properties       bool
	Returns          bool
	Variables        bool
}

type NoMisusedPromisesOptions struct {
	ChecksConditionals   bool
	ChecksSpreads        bool
	ChecksVoidReturn     bool
	ChecksVoidReturnOpts NoMisusedPromisesChecksVoidReturnOptions
}

func parseOptions(options []any) NoMisusedPromisesOptions {
	opts := NoMisusedPromisesOptions{
		ChecksConditionals: true,
		ChecksSpreads:      true,
		ChecksVoidReturn:   true,
		ChecksVoidReturnOpts: NoMisusedPromisesChecksVoidReturnOptions{
			Arguments:        true,
			Attributes:       true,
			InheritedMethods: true,
			Properties:       true,
			Returns:          true,
			Variables:        true,
		},
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["checksConditionals"].(bool); ok {
		opts.ChecksConditionals = value
	}
	if value, ok := optsMap["checksSpreads"].(bool); ok {
		opts.ChecksSpreads = value
	}
	// `checksVoidReturn` is either a boolean enabling or disabling every
	// sub-check, or an object overriding them individually.
	switch value := optsMap["checksVoidReturn"].(type) {
	case bool:
		opts.ChecksVoidReturn = value
	case map[string]any:
		if v, ok := value["arguments"].(bool); ok {
			opts.ChecksVoidReturnOpts.Arguments = v
		}
		if v, ok := value["attributes"].(bool); ok {
			opts.ChecksVoidReturnOpts.Attributes = v
		}
		if v, ok := value["inheritedMethods"].(bool); ok {
			opts.ChecksVoidReturnOpts.InheritedMethods = v
		}
		if v, ok := value["properties"].(bool); ok {
			opts.ChecksVoidReturnOpts.Properties = v
		}
		if v, ok := value["returns"].(bool); ok {
			opts.ChecksVoidReturnOpts.Returns = v
		}
		if v, ok := value["variables"].(bool); ok {
			opts.ChecksVoidReturnOpts.Variables = v
		}
	}
	return opts
}

var NoMisusedPromisesRule = rule.CreateRule(rule.Rule{
	Name:             "no-misused-promises",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		anySignatureIsThenableType := func(
			node *ast.Node,
			t *checker.Type,
		) bool {
			for _, sig := range utils.GetCallSignatures(ctx.TypeChecker, t) {
				if utils.IsThenableType(ctx.TypeChecker, node, checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, sig)) {
					return true
				}
			}
			return false
		}

		isThenableReturningFunctionType := func(
			node *ast.Node,
			t *checker.Type,
		) bool {
			if utils.IsUnionType(t) {
				for _, part := range t.Types() {
					if anySignatureIsThenableType(node, part) {
						return true
					}
				}
				return false
			}
			return anySignatureIsThenableType(node, t)
		}

		returnsThenable := func(node *ast.Node) bool {
			return isThenableReturningFunctionType(
				node,
				checker.Checker_getApparentType(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(node)),
			)
		}

		checkArrayPredicates := func(node *ast.Node) {
			parent := node.Parent

			if !ast.IsCallExpression(parent) {
				return
			}

			expr := parent.AsCallExpression()
			// Original selector matches `CallExpression > MemberExpression.callee`,
			// so only fire when the access expression IS the callee. Without this
			// guard, the listener also fires for member-access arguments and would
			// double-report on the callback.
			if expr.Expression != node {
				return
			}

			arguments := expr.Arguments.Nodes
			if len(arguments) == 0 {
				return
			}

			callback := arguments[0]

			if utils.IsArrayMethodCallWithPredicate(ctx.TypeChecker, expr) && returnsThenable(callback) {
				ctx.ReportNode(callback, buildPredicateMessage())
			}
		}

		isFunctionParam := func(
			param *ast.Symbol,
			node *ast.Node,
		) bool {
			t := checker.Checker_getApparentType(ctx.TypeChecker, ctx.TypeChecker.GetTypeOfSymbolAtLocation(param, node))
			if t == nil {
				return false
			}
			return utils.Some(utils.UnionTypeParts(t), func(t *checker.Type) bool {
				return len(utils.GetCallSignatures(ctx.TypeChecker, t)) != 0
			})
		}

		// Variation on the thenable check which requires all forms of the type (read:
		// alternates in a union) to be thenable. Otherwise, you might be trying to
		// check if something is defined or undefined and get caught because one of the
		// branches is thenable.
		isAlwaysThenable := func(node *ast.Node) bool {
			t := ctx.TypeChecker.GetTypeAtLocation(node)

			for _, subType := range utils.UnionTypeParts(checker.Checker_getApparentType(ctx.TypeChecker, t)) {
				thenProp := checker.Checker_getPropertyOfType(ctx.TypeChecker, subType, "then")

				// If one of the alternates has no then property, it is not thenable in all
				// cases.
				if thenProp == nil {
					return false
				}

				// We walk through each variation of the then property. Since we know it
				// exists at this point, we just need at least one of the alternates to
				// be of the right form to consider it thenable.
				thenType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(thenProp, node)
				hasThenableSignature := false
				for _, subType := range utils.UnionTypeParts(thenType) {
					for _, signature := range utils.GetCallSignatures(ctx.TypeChecker, subType) {
						params := checker.Signature_parameters(signature)
						if len(params) != 0 && isFunctionParam(params[0], node) {
							hasThenableSignature = true
						}
					}

					// We only need to find one variant of the then property that has a
					// function signature for it to be thenable.
					if hasThenableSignature {
						break
					}
				}

				// If no flavors of the then property are thenable, we don't consider the
				// overall type to be thenable
				if !hasThenableSignature {
					return false
				}
			}

			// If all variants are considered thenable (i.e. haven't returned false), we
			// consider the overall type thenable
			return true
		}

		checkedNodes := map[*ast.Node](struct{}){}

		var checkConditional func(
			node *ast.Expression,
			isTestExpr bool,
		)
		checkConditional = func(
			node *ast.Expression,
			isTestExpr bool,
		) {
			if node == nil || ast.IsAssignmentExpression(node, false) {
				return
			}
			// prevent checking the same node multiple times
			if _, ok := checkedNodes[node]; ok {
				return
			}
			checkedNodes[node] = struct{}{}

			node = ast.SkipParentheses(node)

			if ast.IsBinaryExpression(node) && ast.IsLogicalExpression(node) {
				expr := node.AsBinaryExpression()
				// ignore the left operand for nullish coalescing expressions not in a context of a test expression
				if expr.OperatorToken.Kind != ast.KindQuestionQuestionToken || isTestExpr {
					checkConditional(expr.Left, isTestExpr)
				}
				// we ignore the right operand when not in a context of a test expression
				if isTestExpr {
					checkConditional(expr.Right, isTestExpr)
				}
				return
			}

			if isAlwaysThenable(node) {
				ctx.ReportNode(node, buildConditionalMessage())
			}
		}

		getMemberIfExists := func(
			t *checker.Type,
			memberName string,
		) *ast.Symbol {
			// tsgo's SymbolTable uses raw member names (internal symbols are
			// distinguished by an invalid-UTF8 prefix), so unlike upstream
			// typescript-eslint we don't need an escapeLeadingUnderscores step.
			symbol := checker.Type_symbol(t)
			if symbol != nil {
				if member, ok := symbol.Members().Lookup(memberName); ok {
					return member
				}
			}

			return checker.Checker_getPropertyOfType(ctx.TypeChecker, t, memberName)
		}

		isVoidReturningFunctionType := func(
			node *ast.Node,
			t *checker.Type,
		) bool {
			hadVoidReturn := false
			checkPart := func(part *checker.Type) bool {
				for _, sig := range utils.GetCallSignatures(ctx.TypeChecker, part) {
					returnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, sig)
					// If a certain positional argument accepts both thenable and void returns,
					// a promise-returning function is valid
					if utils.IsThenableType(ctx.TypeChecker, node, returnType) {
						return false
					}

					hadVoidReturn = hadVoidReturn || utils.IsTypeFlagSet(returnType, checker.TypeFlagsVoid)
				}
				return true
			}
			if utils.IsUnionType(t) {
				for _, part := range t.Types() {
					if !checkPart(part) {
						return false
					}
				}
				return hadVoidReturn
			}
			if !checkPart(t) {
				return false
			}
			return hadVoidReturn
		}

		/**
		 * Checks `heritageType` for a member named `memberName` that returns void; reports the
		 * 'voidReturnInheritedMethod' message if found.
		 * @param nodeMember Node member that returns a Promise
		 * @param heritageType Heritage type to check against
		 * @param memberName Name of the member to check for
		 */
		checkHeritageTypeForMemberReturningVoid := func(
			nodeMember *ast.Node,
			heritageType *checker.Type,
			memberName string,
		) {
			heritageMember := getMemberIfExists(heritageType, memberName)
			if heritageMember == nil {
				return
			}
			memberType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(
				heritageMember,
				nodeMember,
			)
			if !isVoidReturningFunctionType(nodeMember, memberType) {
				return
			}
			ctx.ReportNode(nodeMember, buildVoidReturnInheritedMethodMessage(ctx.TypeChecker.TypeToString(heritageType)))
		}

		checkJSXAttribute := func(node *ast.JsxAttribute) {
			if node.Initializer == nil || node.Initializer.Kind != ast.KindJsxExpression {
				return
			}
			expressionContainer := node.Initializer.AsJsxExpression()
			expression := expressionContainer.Expression
			if expression == nil {
				return
			}
			if isIntrinsicLiteralExpression(expression) {
				if !returnsThenable(expression) {
					return
				}
				contextualType := checker.Checker_getContextualType(ctx.TypeChecker, node.Initializer, checker.ContextFlagsNone)
				if contextualType != nil && isVoidReturningFunctionType(node.Initializer, contextualType) {
					ctx.ReportNode(node.Initializer, buildVoidReturnAttributeMessage())
				}
				return
			}
			contextualType := checker.Checker_getContextualType(ctx.TypeChecker, node.Initializer, checker.ContextFlagsNone)
			if contextualType != nil && isVoidReturningFunctionType(node.Initializer, contextualType) && returnsThenable(expression) {
				ctx.ReportNode(node.Initializer, buildVoidReturnAttributeMessage())
			}
		}

		checkSpread := func(node *ast.Node) {
			if utils.IsThenableType(ctx.TypeChecker, node.Expression(), nil) {
				ctx.ReportNode(node.Expression(), buildSpreadMessage())
			}
		}

		const (
			argTouched uint8 = 1 << iota
			argVoid
			argThenable
		)

		// Get the positions of arguments which are void functions (and not also
		// thenable functions). These are the candidates for the void-return check at
		// the current call site.
		// If the function parameters end with a 'rest' parameter, then we consider
		// the array type parameter (e.g. '...args:Array<SomeType>') when determining
		// if trailing arguments are candidates.
		voidFunctionArguments := func(
			node *ast.Expression,
		) []int {
			args := node.Arguments()
			if len(args) == 0 {
				return nil
			}
			callee := node.Expression()

			var statesStack [8]uint8
			var seenTypeStack [8]*checker.Type
			states := statesStack[:0]
			seenType := seenTypeStack[:0]
			ensureIndex := func(maxIndex int) {
				needed := maxIndex + 1
				if needed <= len(states) {
					return
				}
				if needed <= cap(states) {
					states = states[:needed]
					seenType = seenType[:needed]
					return
				}
				newCap := min(max(needed, cap(states)*2), len(args))
				nextStates := make([]uint8, needed, newCap)
				copy(nextStates, states)
				states = nextStates
				nextSeen := make([]*checker.Type, needed, newCap)
				copy(nextSeen, seenType)
				seenType = nextSeen
			}

			classifyTypeMask := func(paramType *checker.Type, currentState uint8) uint8 {
				if paramType == nil || currentState&argThenable != 0 {
					return 0
				}
				if isThenableReturningFunctionType(callee, paramType) {
					return argThenable
				}
				if currentState&argVoid == 0 && isVoidReturningFunctionType(callee, paramType) {
					return argVoid
				}
				return 0
			}

			recordAndClassify := func(paramType *checker.Type, argIndex int) {
				ensureIndex(argIndex)
				state := states[argIndex] | argTouched
				if paramType == nil || paramType == seenType[argIndex] || state&argThenable != 0 {
					states[argIndex] = state
					return
				}
				seenType[argIndex] = paramType
				states[argIndex] = state | classifyTypeMask(paramType, state)
			}

			t := ctx.TypeChecker.GetTypeAtLocation(callee)

			// We can't use checker.getResolvedSignature because it prefers an early '() => void' over a later '() => Promise<void>'
			// See https://github.com/microsoft/TypeScript/issues/48077

			var unionPartsStack [1]*checker.Type
			var subTypes []*checker.Type
			if utils.IsUnionType(t) {
				subTypes = t.Types()
			} else {
				unionPartsStack[0] = t
				subTypes = unionPartsStack[:]
			}

			isCall := ast.IsCallExpression(node)
			for _, subType := range subTypes {
				// Standard function calls and `new` have two different types of signatures
				var signatures []*checker.Signature
				if isCall {
					signatures = utils.GetCallSignatures(ctx.TypeChecker, subType)
				} else {
					signatures = utils.GetConstructSignatures(ctx.TypeChecker, subType)
				}
				if len(args) > len(statesStack) {
					maxFixed := 0
					for _, signature := range signatures {
						params := checker.Signature_parameters(signature)
						fixedCount := len(params)
						if fixedCount > 0 {
							lastDecl := params[fixedCount-1].ValueDeclaration()
							if signature.HasRestParameter() || (lastDecl != nil && utils.IsRestParameterDeclaration(lastDecl)) {
								fixedCount--
							}
							if fixedCount > maxFixed {
								maxFixed = fixedCount
							}
						}
					}
					if fixedInspected := min(len(args), maxFixed); fixedInspected > 0 {
						ensureIndex(fixedInspected - 1)
					}
				}
				for _, signature := range signatures {
					for index, parameter := range checker.Signature_parameters(signature) {
						if index >= len(args) {
							break
						}
						decl := parameter.ValueDeclaration()
						paramType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(parameter, callee)

						// If this is a array 'rest' parameter, check all of the argument indices
						// from the current argument to the end.
						if decl != nil && utils.IsRestParameterDeclaration(decl) {
							if checker.Checker_isArrayType(ctx.TypeChecker, paramType) {
								// Unwrap 'Array<MaybeVoidFunction>' to 'MaybeVoidFunction',
								// so that we'll handle it in the same way as a non-rest
								// 'param: MaybeVoidFunction'. Classify elemType once for the
								// entire variadic tail instead of once per passed argument.
								ensureIndex(len(args) - 1)
								elemType := checker.Checker_getTypeArguments(ctx.TypeChecker, paramType)[0]
								mask := argTouched
								if elemType != nil {
									needsCheck := false
									needVoidCheck := false
									for i := index; i < len(args); i++ {
										if states[i]&argThenable == 0 && seenType[i] != elemType {
											needsCheck = true
											if states[i]&argVoid == 0 {
												needVoidCheck = true
												break
											}
										}
									}
									if needsCheck {
										if isThenableReturningFunctionType(callee, elemType) {
											mask |= argThenable
										} else if needVoidCheck && isVoidReturningFunctionType(callee, elemType) {
											mask |= argVoid
										}
									}
									for i := index; i < len(args); i++ {
										if states[i]&argThenable == 0 {
											seenType[i] = elemType
										}
										states[i] |= mask
									}
								} else {
									for i := index; i < len(args); i++ {
										states[i] |= argTouched
									}
								}
							} else if checker.IsTupleType(paramType) {
								// Check each type in the tuple - for example, [boolean, () => void] would
								// add the index of the second tuple parameter to 'voidReturnIndices'
								typeArgs := checker.Checker_getTypeArguments(ctx.TypeChecker, paramType)
								end := min(len(args), index+len(typeArgs))
								if end > index {
									ensureIndex(end - 1)
									for i := index; i < end; i++ {
										recordAndClassify(typeArgs[i-index], i)
									}
								}
							}
						} else {
							recordAndClassify(paramType, index)
						}
					}
				}
			}

			if len(states) == 0 {
				return nil
			}

			var lastContextualType *checker.Type
			var lastContextualMask uint8
			for i, state := range states {
				if state&(argTouched|argThenable) != argTouched {
					continue
				}
				contextualType := checker.Checker_getContextualTypeForArgumentAtIndex(ctx.TypeChecker, node, i)
				if contextualType == nil || contextualType == seenType[i] {
					continue
				}
				if contextualType != lastContextualType {
					lastContextualType = contextualType
					lastContextualMask = classifyTypeMask(contextualType, 0)
				}
				states[i] = state | lastContextualMask
			}

			voidCount := 0
			for _, state := range states {
				if state&(argVoid|argThenable) == argVoid {
					voidCount++
				}
			}
			if voidCount == 0 {
				return nil
			}
			voidReturnIndices := make([]int, 0, voidCount)
			for i, state := range states {
				if state&(argVoid|argThenable) == argVoid {
					voidReturnIndices = append(voidReturnIndices, i)
				}
			}
			return voidReturnIndices
		}

		// isPromiseFinallyMethod mirrors typescript-eslint's `parseFinallyCall`
		// gate: skip `<Promise>.finally(callback)` call sites because returning
		// a Promise from a `finally` handler is a legitimate pattern.
		isPromiseFinallyMethod := func(node *ast.Node) bool {
			if !ast.IsCallExpression(node) {
				return false
			}
			callee := node.AsCallExpression().Expression
			if !ast.IsAccessExpression(callee) {
				return false
			}
			methodName, ok := checker.Checker_getAccessedPropertyName(ctx.TypeChecker, callee)
			if !ok || methodName != "finally" {
				return false
			}
			objectType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, callee.Expression())
			return typeutil.IsPromiseLike(program.FromContext(&ctx), ctx.TypeChecker, objectType)
		}

		checkArguments := func(
			node *ast.Expression,
		) {
			args := node.Arguments()
			if len(args) == 0 {
				return
			}
			if preferArgumentTypeCheck(args) {
				// Literal forms are usually non-callable, but global primitive
				// augmentation can add signatures. The checker remains authoritative.
				possible := false
				for _, argument := range args {
					if returnsThenable(argument) {
						possible = true
						break
					}
				}
				if !possible {
					return
				}
			}
			if isPromiseFinallyMethod(node) {
				return
			}

			for _, index := range voidFunctionArguments(node) {
				argument := args[index]
				if returnsThenable(argument) {
					ctx.ReportNode(argument, buildVoidReturnArgumentMessage())
				}
			}
		}

		checkClassLikeOrInterfaceNode := func(
			node *ast.Node,
		) {
			heritageClauses := utils.GetHeritageClauses(node)
			if heritageClauses == nil || len(heritageClauses.Nodes) == 0 {
				return
			}

			heritageTypes := utils.Flatten(utils.Map(heritageClauses.Nodes, func(h *ast.Node) []*checker.Type {
				return utils.Map(h.AsHeritageClause().Types.Nodes, func(n *ast.Node) *checker.Type {
					return ctx.TypeChecker.GetTypeAtLocation(n)
				})
			}))

			for _, nodeMember := range node.Members() {
				if nodeMember.Name() == nil {
					// Call/construct/index signatures don't have names. TS allows call signatures to mismatch,
					// and construct signatures can't be async.
					// TODO - Once we're able to use `checker.isTypeAssignableTo` (v8), we can check an index
					// signature here against its compatible index signatures in `heritageTypes`
					continue
				}
				if !ast.IsIdentifier(nodeMember.Name()) && !ast.IsPrivateIdentifier(nodeMember.Name()) && !ast.IsStringLiteral(nodeMember.Name()) && !ast.IsNumericLiteral(nodeMember.Name()) && !ast.IsBigIntLiteral(nodeMember.Name()) {
					continue
				}
				memberName := nodeMember.Name().Text()
				if ast.IsStatic(nodeMember) {
					continue
				}
				if !returnsThenable(nodeMember) {
					continue
				}
				for _, heritageType := range heritageTypes {
					checkHeritageTypeForMemberReturningVoid(
						nodeMember,
						heritageType,
						memberName,
					)
				}
			}
		}

		checkProperty := func(node *ast.Node) {
			if ast.IsPropertyAssignment(node) {
				property := node.AsPropertyAssignment()
				contextualType := checker.Checker_getContextualType(ctx.TypeChecker, property.Initializer, checker.ContextFlagsNone)

				if contextualType != nil && isVoidReturningFunctionType(
					property.Initializer,
					contextualType,
				) && returnsThenable(property.Initializer) {
					if ast.IsFunctionLike(property.Initializer) {
						returnType := property.Initializer.Type()
						if returnType != nil {
							ctx.ReportNode(returnType, buildVoidReturnPropertyMessage())
						} else {
							ctx.ReportRange(
								utils.GetFunctionHeadLoc(ctx.SourceFile, property.Initializer),
								buildVoidReturnPropertyMessage(),
							)
						}
					} else {
						ctx.ReportNode(property.Initializer, buildVoidReturnPropertyMessage())
					}
				}
			} else if ast.IsShorthandPropertyAssignment(node) {
				contextualType := checker.Checker_getContextualType(ctx.TypeChecker, node.Name(), checker.ContextFlagsNone)
				if contextualType != nil &&
					isVoidReturningFunctionType(node.Name(), contextualType) &&
					returnsThenable(node.Name()) {
					ctx.ReportNode(node.Name(), buildVoidReturnPropertyMessage())
				}
			} else if ast.IsMethodDeclaration(node) {
				if ast.IsComputedPropertyName(node.Name()) {
					return
				}
				obj := node.Parent

				// Below condition isn't satisfied unless something goes wrong,
				// but is needed for type checking.
				// 'node' does not include class method declaration so 'obj' is
				// always an object literal expression, but after converting 'node'
				// to TypeScript AST, its type includes MethodDeclaration which
				// does include the case of class method declaration.
				if !ast.IsObjectLiteralExpression(obj) {
					return
				}

				if !returnsThenable(node) {
					return
				}
				objType := checker.Checker_getContextualType(ctx.TypeChecker, obj, checker.ContextFlagsNone)
				if objType == nil {
					return
				}
				// Mirror upstream's `unionConstituents(objType).map(...).find(p => p)`:
				// for object literals assigned to `T | undefined` (or any union),
				// the member must be looked up on each constituent individually
				// because TS's getPropertyOfType on the union returns nothing when
				// the property is missing from any branch.
				memberName := node.Name().Text()
				var propertySymbol *ast.Symbol
				for _, part := range utils.UnionTypeParts(objType) {
					if sym := checker.Checker_getPropertyOfType(ctx.TypeChecker, part, memberName); sym != nil {
						propertySymbol = sym
						break
					}
				}
				if propertySymbol == nil {
					return
				}

				contextualType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(
					propertySymbol,
					node.Name(),
				)

				if isVoidReturningFunctionType(node.Name(), contextualType) {
					if node.Type() != nil {
						ctx.ReportNode(node.Type(), buildVoidReturnPropertyMessage())
					} else {
						ctx.ReportRange(
							utils.GetFunctionHeadLoc(ctx.SourceFile, node),
							buildVoidReturnPropertyMessage(),
						)
					}
				}
			}
		}

		/**
		 * A syntactic check to see if an annotated type is maybe a function type.
		 * This is a perf optimization to help avoid requesting types where possible
		 */
		isPossiblyFunctionType := func(node *ast.Node) bool {
			switch node.Kind {
			case ast.KindConditionalType,
				ast.KindConstructorType,
				ast.KindFunctionType,
				ast.KindImportType,
				ast.KindIndexedAccessType,
				ast.KindInferType,
				ast.KindIntersectionType,
				ast.KindQualifiedName,
				ast.KindThisType,
				ast.KindTypeOperator,
				ast.KindTypeQuery,
				ast.KindTypeReference,
				ast.KindUnionType:
				return true

			case ast.KindTypeLiteral:
				return utils.Some(node.AsTypeLiteralNode().Members.Nodes, func(member *ast.Node) bool {
					return member.Kind == ast.KindCallSignature || member.Kind == ast.KindConstructSignature
				})

			case ast.KindAbstractKeyword,
				ast.KindAnyKeyword,
				ast.KindArrayType,
				ast.KindAsyncKeyword,
				ast.KindBigIntKeyword,
				ast.KindBooleanKeyword,
				ast.KindDeclareKeyword,
				ast.KindExportKeyword,
				ast.KindIntrinsicKeyword,
				ast.KindLiteralType,
				ast.KindMappedType,
				ast.KindNamedTupleMember,
				ast.KindNeverKeyword,
				ast.KindNullKeyword,
				ast.KindNumberKeyword,
				ast.KindObjectKeyword,
				ast.KindOptionalType,
				ast.KindPrivateKeyword,
				ast.KindProtectedKeyword,
				ast.KindPublicKeyword,
				ast.KindReadonlyKeyword,
				ast.KindRestType,
				ast.KindStaticKeyword,
				ast.KindStringKeyword,
				ast.KindSymbolKeyword,
				ast.KindTemplateLiteralType,
				ast.KindTupleType,
				ast.KindTypePredicate,
				ast.KindUndefinedKeyword,
				ast.KindUnknownKeyword,
				ast.KindVoidKeyword:
				return false
			}
			return false
		}

		checkReturnStatement := func(node *ast.ReturnStatement) {
			if node.Expression == nil {
				return
			}

			// syntactically ignore some known-good cases to avoid touching type info
			functionNode := node.Parent
			for functionNode != nil && !ast.IsFunctionLike(functionNode) {
				functionNode = functionNode.Parent
			}
			if functionNode == nil {
				return
			}

			if functionNode.Type() != nil && !isPossiblyFunctionType(functionNode.Type()) {
				return
			}

			contextualType := checker.Checker_getContextualType(ctx.TypeChecker, node.Expression, checker.ContextFlagsNone)
			if contextualType != nil &&
				isVoidReturningFunctionType(
					node.Expression,
					contextualType,
				) && returnsThenable(node.Expression) {
				ctx.ReportNode(node.Expression, buildVoidReturnReturnValueMessage())
			}
		}

		checkAssignment := func(node *ast.BinaryExpression) {
			varType := ctx.TypeChecker.GetTypeAtLocation(node.Left)
			if !isVoidReturningFunctionType(node.Left, varType) {
				return
			}

			if returnsThenable(node.Right) {
				ctx.ReportNode(node.Right, buildVoidReturnVariableMessage())
			}
		}

		checkVariableDeclaration := func(node *ast.VariableDeclaration) {
			if node.Initializer == nil ||
				node.Type == nil {
				return
			}

			// syntactically ignore some known-good cases to avoid touching type info
			if !isPossiblyFunctionType(node.Type) {
				return
			}

			varType := ctx.TypeChecker.GetTypeAtLocation(node.Name())
			if !isVoidReturningFunctionType(node.Initializer, varType) {
				return
			}

			if returnsThenable(node.Initializer) {
				ctx.ReportNode(node.Initializer, buildVoidReturnVariableMessage())
			}
		}

		listeners := rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				if opts.ChecksConditionals {
					checkConditional(node, false)
				}

				if opts.ChecksVoidReturn && opts.ChecksVoidReturnOpts.Variables && ast.IsAssignmentExpression(node, false) {
					checkAssignment(node.AsBinaryExpression())
				}
			},
		}
		if opts.ChecksConditionals {
			listeners[ast.KindPropertyAccessExpression] = checkArrayPredicates
			listeners[ast.KindElementAccessExpression] = checkArrayPredicates

			listeners[ast.KindPrefixUnaryExpression] = func(node *ast.Node) {
				expr := node.AsPrefixUnaryExpression()
				if expr.Operator == ast.KindExclamationToken {
					checkConditional(expr.Operand, true)
				}
			}

			listeners[ast.KindConditionalExpression] = func(node *ast.Node) { checkConditional(node.AsConditionalExpression().Condition, true) }
			listeners[ast.KindForStatement] = func(node *ast.Node) { checkConditional(node.AsForStatement().Condition, true) }
			listeners[ast.KindDoStatement] = func(node *ast.Node) { checkConditional(node.Expression(), true) }
			listeners[ast.KindWhileStatement] = func(node *ast.Node) { checkConditional(node.Expression(), true) }
			listeners[ast.KindIfStatement] = func(node *ast.Node) { checkConditional(node.Expression(), true) }
		}

		if opts.ChecksVoidReturn {
			if opts.ChecksVoidReturnOpts.Arguments {
				listeners[ast.KindCallExpression] = checkArguments
				listeners[ast.KindNewExpression] = checkArguments
			}
			if opts.ChecksVoidReturnOpts.Attributes {
				listeners[ast.KindJsxAttribute] = func(node *ast.Node) { checkJSXAttribute(node.AsJsxAttribute()) }
			}
			if opts.ChecksVoidReturnOpts.InheritedMethods {
				listeners[ast.KindClassDeclaration] = checkClassLikeOrInterfaceNode
				listeners[ast.KindClassExpression] = checkClassLikeOrInterfaceNode
				listeners[ast.KindInterfaceDeclaration] = checkClassLikeOrInterfaceNode
			}
			if opts.ChecksVoidReturnOpts.Properties {
				listeners[ast.KindPropertyAssignment] = checkProperty
				listeners[ast.KindMethodDeclaration] = checkProperty
				listeners[ast.KindShorthandPropertyAssignment] = checkProperty
			}
			if opts.ChecksVoidReturnOpts.Returns {
				listeners[ast.KindReturnStatement] = func(node *ast.Node) { checkReturnStatement(node.AsReturnStatement()) }
			}
			if opts.ChecksVoidReturnOpts.Variables {
				listeners[ast.KindVariableDeclaration] = func(node *ast.Node) { checkVariableDeclaration(node.AsVariableDeclaration()) }
			}

		}
		if opts.ChecksSpreads {
			listeners[ast.KindSpreadElement] = checkSpread
			listeners[ast.KindSpreadAssignment] = checkSpread
		}

		return listeners

	},
})
