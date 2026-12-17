package no_unsafe_return

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const unsafeReturnThisHelp = "\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function."

func buildUnsafeReturnMessage(t string) rule.RuleMessage {
	var description string
	switch t {
	case "error":
		description = "Unsafe return of a value of type error."
	case "`any`":
		description = "Unsafe return of a value of type `any`."
	case "`Promise<any>`":
		description = "Unsafe return of a value of type `Promise<any>`."
	case "`any[]`":
		description = "Unsafe return of a value of type `any[]`."
	default:
		description = "Unsafe return of a value of type " + t + "."
	}
	return rule.RuleMessage{
		Id:          "unsafeReturn",
		Description: description,
	}
}
func buildUnsafeReturnAssignmentMessage(sender, receiver string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeReturnAssignment",
		Description: "Unsafe return of type `" + sender + "` from function with return type `" + receiver + "`.",
	}
}
func buildUnsafeReturnThisMessage(t string) rule.RuleMessage {
	var description string
	switch t {
	case "error":
		description = "Unsafe return of a value of type `error`. `this` is typed as `any`." + unsafeReturnThisHelp
	case "`any`":
		description = "Unsafe return of a value of type ``any``. `this` is typed as `any`." + unsafeReturnThisHelp
	case "`Promise<any>`":
		description = "Unsafe return of a value of type ``Promise<any>``. `this` is typed as `any`." + unsafeReturnThisHelp
	case "`any[]`":
		description = "Unsafe return of a value of type ``any[]``. `this` is typed as `any`." + unsafeReturnThisHelp
	default:
		description = "Unsafe return of a value of type `" + t + "`. `this` is typed as `any`." + unsafeReturnThisHelp
	}
	return rule.RuleMessage{
		Id:          "unsafeReturnThis",
		Description: description,
	}
}

// Cache whether a type contains any or a deferred reference. The result
// of IsUnsafeAssignment still depends on both types and the return site.
type typeArgumentCache struct {
	needsComparison map[*checker.Type]bool
}

// IsUnsafeAssignment only follows type reference arguments. Inspect already
// resolved arguments (including tuple elements) and leave deferred references
// to the normal sender/receiver comparison.
func (c *typeArgumentCache) mayHaveUnsafeTypeArguments(t *checker.Type, typeChecker *checker.Checker) bool {
	if result, ok := c.needsComparison[t]; ok {
		return result
	}
	if !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	if c.needsComparison == nil {
		c.needsComparison = make(map[*checker.Type]bool)
	}
	// A reference stays pending while it or a dependency is still being
	// visited. A back edge cannot prove safety until the walk succeeds.
	pending := map[*checker.Type]bool{}
	var visit func(*checker.Type) bool
	visit = func(ref *checker.Type) bool {
		pending[ref] = true
		complete := true
		for _, arg := range typeChecker.GetTypeArguments(ref) {
			if utils.IsTypeAnyType(arg) {
				return true
			}
			if !utils.IsTypeReference(arg) {
				continue
			}
			needsComparison, known := c.needsComparison[arg]
			if !known && !pending[arg] {
				needsComparison = !checker.IsNonDeferredTypeReference(arg) || visit(arg)
			}
			if needsComparison {
				c.needsComparison[arg] = true
				return true
			}
			if pending[arg] {
				complete = false
			}
		}
		if complete {
			// A later sibling may require comparison. Keep this result either way.
			c.needsComparison[ref] = false
			delete(pending, ref)
		}
		return false
	}
	if visit(t) {
		c.needsComparison[t] = true
		return true
	}
	for ref := range pending {
		c.needsComparison[ref] = false
	}
	return false
}

// Only the implementation's own signature infers its result from this body.
// An annotation, overload or contextual signature can reference other code
// through a type query, even when the returned value itself is safe.
func canSkipReturnInference(
	tc *checker.Checker,
	fn, reportingNode *ast.Node,
	signature *checker.Signature,
	multipleReturns *collections.Set[*ast.Node],
) bool {
	if fn.Type() != nil || ast.IsInJSFile(fn) || ast.GetFunctionFlags(fn) != ast.FunctionFlagsNormal {
		return false
	}
	switch fn.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindFunctionDeclaration, ast.KindMethodDeclaration:
		if signature != tc.GetSignatureFromDeclaration(fn) {
			return false
		}
	default:
		// Constructors and accessors can have implicit return annotations.
		return false
	}
	// Other returns can contextualize callbacks and affect subtype reduction.
	body := fn.Body()
	if body == nil {
		return false
	}
	if !ast.IsBlock(body) {
		return true
	}
	// Checking whether the end of the block is reachable can resolve
	// assertion and never-returning calls, including their callbacks.
	if fn.Flags&ast.NodeFlagsHasImplicitReturn != 0 {
		return false
	}
	if statements := body.Statements(); len(statements) == 1 && statements[0] == reportingNode {
		return true
	}
	if multipleReturns.Has(fn) {
		return false
	}
	if ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
		return stmt != reportingNode && stmt.Expression() != nil
	}) {
		multipleReturns.Add(fn)
		return false
	}
	return true
}

var NoUnsafeReturnRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-return",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compilerOptions := program.FromContext(&ctx).Options()
		// When noImplicitThis is not enabled (considering strict mode), object literal methods
		// can have implicit any this. We need to use IsStrictCompilerOptionEnabled to properly
		// handle the case where noImplicitThis is inherited from strict mode.
		shouldCheckImplicitAnyThis := !utils.IsStrictCompilerOptionEnabled(compilerOptions, compilerOptions.NoImplicitThis)

		var parameters utils.ContextualParameters
		var multipleReturns collections.Set[*ast.Node]
		var typeArguments typeArgumentCache
		checkReturn := func(
			returnNode *ast.Node,
			reportingNode *ast.Node,
		) {
			switch returnNode.Kind {
			case ast.KindNumericLiteral,
				ast.KindStringLiteral,
				ast.KindBigIntLiteral,
				ast.KindTrueKeyword,
				ast.KindFalseKeyword,
				ast.KindNullKeyword,
				ast.KindVoidExpression:
				if returnNode.Parent != nil &&
					returnNode.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) == 0 &&
					ast.IsInExpressionContext(returnNode) {
					return
				}
			case ast.KindNoSubstitutionTemplateLiteral:
				if returnNode.Parent != nil &&
					returnNode.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) == 0 &&
					(returnNode.Parent.Kind != ast.KindTaggedTemplateExpression ||
						returnNode.Parent.AsTaggedTemplateExpression().Template != returnNode) &&
					ast.IsInExpressionContext(returnNode) {
					return
				}
			case ast.KindPrefixUnaryExpression,
				ast.KindParenthesizedExpression,
				ast.KindAsExpression,
				ast.KindTypeAssertionExpression:
				if utils.IsGuaranteedSafePrimitiveExpression(returnNode) {
					return
				}
			}

			functionNode := utils.GetParentFunctionNode(returnNode)
			if functionNode == nil {
				return
			}

			isAsync := ast.HasSyntacticModifier(functionNode, ast.ModifierFlagsAsync)
			parameters.Resolve(ctx.TypeChecker)

			returnNodeType := ctx.TypeChecker.GetTypeAtLocation(returnNode)

			var anyType utils.DiscriminatedAnyType
			needAsyncDiscriminate := false
			if utils.IsTypeAnyType(returnNodeType) {
				anyType = utils.DiscriminatedAnyTypeAny
			} else if utils.IsTypeFlagSet(returnNodeType, checker.TypeFlagsPrimitive|checker.TypeFlagsUnknown|checker.TypeFlagsNever) {
				return
			} else if utils.IsTypeAnyArrayType(returnNodeType, ctx.TypeChecker) {
				anyType = utils.DiscriminatedAnyTypeAnyArray
			} else if !isAsync {
				if !utils.IsTypeReference(returnNodeType) {
					return
				}
				// Defer DiscriminateAnyType until the function return type is confirmed to be a
				// distinct TypeReference with the same generic target (where we check for
				// Promise<any> before IsUnsafeAssignment), avoiding eager type-argument/thenable
				// expansion on non-async functions returning to `unknown`, `any`, or identical types.
				anyType = utils.DiscriminatedAnyTypeSafe
			} else {
				// Defer DiscriminateAnyType until after checking explicit return type
				// annotations (e.g. `Promise<unknown>`), avoiding probing `.then` on
				// deferred recursive types when the signature already allows the return.
				needAsyncDiscriminate = true
			}

			// function expressions will not have their return type modified based on receiver typing
			// so we have to use the contextual typing in these cases, i.e.
			// const foo1: () => Set<string> = () => new Set<any>();
			// the return type of the arrow function is Set<any> even though the variable is typed as Set<string>
			var functionType *checker.Type
			loadFunctionType := func() *checker.Type {
				if functionType == nil {
					if ast.IsFunctionExpressionOrArrowFunction(functionNode) {
						functionType = utils.GetContextualType(ctx.TypeChecker, functionNode)
					}
					if functionType == nil {
						functionType = ctx.TypeChecker.GetTypeAtLocation(functionNode)
					}
				}
				return functionType
			}
			var callSignatures []*checker.Signature
			callSignaturesLoaded := false
			// If there is an explicit type annotation *and* that type matches the actual
			// function return type, we shouldn't complain (it's intentional, even if unsafe)
			if functionNode.Type() != nil {
				callSignatures = utils.CollectAllCallSignatures(ctx.TypeChecker, loadFunctionType())
				callSignaturesLoaded = true
				for _, signature := range callSignatures {
					signatureReturnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)

					if returnNodeType == signatureReturnType ||
						utils.IsTypeFlagSet(
							signatureReturnType,
							checker.TypeFlagsAny|checker.TypeFlagsUnknown,
						) {
						return
					}
					if isAsync {
						awaitedSignatureReturnType := checker.Checker_getAwaitedType(ctx.TypeChecker, signatureReturnType)
						if awaitedSignatureReturnType != nil && utils.IsTypeFlagSet(awaitedSignatureReturnType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
							return
						}
						awaitedReturnNodeType := checker.Checker_getAwaitedType(ctx.TypeChecker, returnNodeType)
						if awaitedSignatureReturnType == awaitedReturnNodeType {
							return
						}
					}
				}
			}

			if needAsyncDiscriminate {
				anyType = utils.DiscriminateAnyType(returnNodeType, ctx.TypeChecker, returnNode)
				if anyType == utils.DiscriminatedAnyTypeSafe && !utils.IsTypeReference(returnNodeType) {
					return
				}
			}

			if anyType != utils.DiscriminatedAnyTypeSafe {
				if !callSignaturesLoaded {
					callSignatures = utils.CollectAllCallSignatures(ctx.TypeChecker, loadFunctionType())
				}
				// Allow cases when the declared return type of the function is either unknown or unknown[]
				// and the function is returning any or any[].
				for _, signature := range callSignatures {
					functionReturnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)
					if anyType == utils.DiscriminatedAnyTypeAny && utils.IsTypeUnknownType(functionReturnType) {
						return
					}

					if anyType == utils.DiscriminatedAnyTypeAnyArray && utils.IsTypeUnknownArrayType(functionReturnType, ctx.TypeChecker) {
						return
					}
					if anyType == utils.DiscriminatedAnyTypePromiseAny {
						awaitedType := checker.Checker_getAwaitedType(ctx.TypeChecker, functionReturnType)
						if awaitedType != nil && utils.IsTypeUnknownType(awaitedType) {
							return
						}
					}
				}

				var typeString string
				if anyType == utils.DiscriminatedAnyTypeAny &&
					utils.IsIntrinsicErrorType(utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, returnNode)) {
					typeString = "error"
				} else if anyType == utils.DiscriminatedAnyTypeAny {
					typeString = "`any`"
				} else if anyType == utils.DiscriminatedAnyTypePromiseAny {
					typeString = "`Promise<any>`"
				} else {
					typeString = "`any[]`"
				}

				// Check this type only when noImplicitThis is not enabled
				// This matches upstream typescript-eslint/no-unsafe-return behavior
				// See: https://github.com/typescript-eslint/typescript-eslint/blob/main/packages/eslint-plugin/src/rules/no-unsafe-return.ts
				if shouldCheckImplicitAnyThis {
					// `return this`
					thisExpression := utils.GetThisExpression(returnNode)
					if thisExpression != nil && utils.IsTypeAnyType(utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, thisExpression)) {
						ctx.ReportNode(reportingNode, buildUnsafeReturnThisMessage(typeString))
						return
					}
				}
				// If the function return type was not unknown/unknown[], mark usage as unsafeReturn.
				ctx.ReportNode(reportingNode, buildUnsafeReturnMessage(typeString))
				return
			}

			ft := loadFunctionType()
			if !callSignaturesLoaded || utils.IsUnionType(ft) || utils.IsIntersectionType(ft) {
				callSignatures = utils.GetCallSignatures(ctx.TypeChecker, ft)
			}
			if len(callSignatures) < 1 {
				return
			}

			signature := callSignatures[0]
			if canSkipReturnInference(ctx.TypeChecker, functionNode, reportingNode, signature, &multipleReturns) {
				// Keep the same cached expression check as getReturnTypeFromBody.
				// GetTypeAtLocation alone can omit argument binding and comparisons.
				expr := functionNode.Body()
				if ast.IsBlock(expr) {
					expr = ast.SkipParentheses(returnNode)
				}
				checker.Checker_checkExpressionCached(ctx.TypeChecker, ast.GetReparsedNodeForNode(expr))
				return
			}
			functionReturnType := ctx.TypeChecker.GetReturnTypeOfSignature(signature)

			if returnNodeType == functionReturnType ||
				!utils.IsTypeReference(functionReturnType) ||
				returnNodeType.Target() != functionReturnType.Target() {
				return
			}
			// Non-async functions do not flag returning Promise<any> (matching upstream
			// where DiscriminateAnyType returns PromiseAny and !isAsync returns early).
			// Check this before IsUnsafeAssignment so matching generic targets that
			// extend Promise<any> (e.g. `Job<any, Box<Link>>` -> `Job<unknown, [unknown]>`)
			// hit the Promise<any> exemption without expanding unrelated type arguments.
			if !isAsync && utils.DiscriminateAnyType(returnNodeType, ctx.TypeChecker, returnNode) == utils.DiscriminatedAnyTypePromiseAny {
				return
			}
			// Checking the thenable above can resolve a type query. Only skip
			// the argument comparison when neither side has deferred arguments.
			if !typeArguments.mayHaveUnsafeTypeArguments(returnNodeType, ctx.TypeChecker) &&
				!typeArguments.mayHaveUnsafeTypeArguments(functionReturnType, ctx.TypeChecker) {
				return
			}

			receiver, sender, unsafe := utils.IsUnsafeAssignment(
				returnNodeType,
				functionReturnType,
				ctx.TypeChecker,
				returnNode,
			)

			if !unsafe {
				return
			}

			ctx.ReportNode(reportingNode, buildUnsafeReturnAssignmentMessage(ctx.TypeChecker.TypeToString(sender), ctx.TypeChecker.TypeToString(receiver)))
		}

		return rule.RuleListeners{
			ast.KindFunctionExpression:                      parameters.Enter,
			ast.KindMethodDeclaration:                       parameters.Enter,
			rule.ListenerOnExit(ast.KindFunctionExpression): parameters.Exit,
			rule.ListenerOnExit(ast.KindMethodDeclaration):  parameters.Exit,
			rule.ListenerOnExit(ast.KindArrowFunction):      parameters.Exit,
			ast.KindArrowFunction: func(node *ast.Node) {
				parameters.Enter(node)
				body := node.Body()
				if !ast.IsBlock(body) {
					body = ast.SkipParentheses(body)
					checkReturn(body, body)
				}
			},
			ast.KindReturnStatement: func(node *ast.Node) {
				argument := node.Expression()
				if argument == nil {
					return
				}

				checkReturn(argument, node)
			},
		}
	},
})
