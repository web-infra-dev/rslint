package no_unsafe_return

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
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

func isSingleDeclNonContextualFunction(fn *ast.Node) bool {
	if (fn.Kind != ast.KindFunctionDeclaration && fn.Kind != ast.KindMethodDeclaration) ||
		ast.IsInJSFile(fn) ||
		fn.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	// Computed method names can have overloads merged lazily by the checker
	// even when the binder symbol on the implementation has a single declaration.
	if fn.Kind == ast.KindMethodDeclaration && (fn.Name() == nil || ast.IsComputedPropertyName(fn.Name())) {
		return false
	}
	sym := fn.Symbol()
	return sym != nil &&
		len(sym.Declarations()) == 1 &&
		sym.Flags()&(ast.SymbolFlagsAccessor|ast.SymbolFlagsVariable|ast.SymbolFlagsProperty) == 0
}

type globalThenProbeKey struct{}

type globalThenProbe struct {
	checked bool
	present bool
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

		var globalThen *globalThenProbe
		globalObjectOrRegExpHasThen := func() bool {
			if globalThen == nil {
				globalThen = rule.CachedByChecker(ctx, globalThenProbeKey{}, func() *globalThenProbe {
					return &globalThenProbe{}
				})
			}
			if !globalThen.checked {
				globalThen.checked = true
				globalThen.present = checker.Checker_getPropertyOfType(
					ctx.TypeChecker,
					checker.Checker_globalRegExpType(ctx.TypeChecker),
					"then",
				) != nil
			}
			return globalThen.present
		}

		checkReturn := func(
			returnNode *ast.Node,
			reportingNode *ast.Node,
		) {
			if utils.IsPurePrimitiveExpression(returnNode) {
				return
			}

			functionNode := utils.GetParentFunctionNode(returnNode)
			if functionNode == nil {
				return
			}

			isAsync := ast.HasSyntacticModifier(functionNode, ast.ModifierFlagsAsync)
			if !isAsync {
				if utils.IsPureScalarExpression(returnNode) ||
					utils.IsContextFreeSideEffectFreeFunction(returnNode) ||
					utils.IsSideEffectFreeObjectLiteral(returnNode, false) {
					return
				}
			} else if unwrapped := utils.SkipParensAndConstAssertionsSafe(returnNode); unwrapped != nil &&
				!ast.IsInJSFile(unwrapped) && unwrapped.Parent != nil && ast.IsInExpressionContext(unwrapped) {
				switch unwrapped.Kind {
				case ast.KindRegularExpressionLiteral:
					if !globalObjectOrRegExpHasThen() {
						return
					}
				case ast.KindObjectLiteralExpression:
					if utils.IsSideEffectFreeObjectLiteral(returnNode, true) && !globalObjectOrRegExpHasThen() {
						return
					}
				}
			}

			if isSingleDeclNonContextualFunction(functionNode) {
				if retType := functionNode.Type(); retType != nil {
					if (retType.Kind == ast.KindAnyKeyword || retType.Kind == ast.KindUnknownKeyword) &&
						utils.HasNoContextualTargets(returnNode) {
						return
					}
				} else if !ast.IsObjectLiteralMethod(functionNode) && utils.IsSideEffectFreeTemplateExpression(returnNode) {
					return
				}
			}

			returnNodeType := ctx.TypeChecker.GetTypeAtLocation(returnNode)

			var anyType utils.DiscriminatedAnyType
			needAsyncDiscriminate := false
			if utils.IsTypeAnyType(returnNodeType) {
				anyType = utils.DiscriminatedAnyTypeAny
			} else if utils.IsTypeFlagSet(returnNodeType, checker.TypeFlagsPrimitive|checker.TypeFlagsUnknown|checker.TypeFlagsNever) {
				return
			} else if checker.Checker_isArrayType(ctx.TypeChecker, returnNodeType) {
				typeArgs := checker.Checker_getTypeArguments(ctx.TypeChecker, returnNodeType)
				if len(typeArgs) > 0 && utils.IsTypeAnyType(typeArgs[0]) {
					anyType = utils.DiscriminatedAnyTypeAnyArray
				} else if !isAsync {
					if len(typeArgs) == 0 || !utils.TypeReferenceMayContainAnyCached(ctx, typeArgs[0]) {
						return
					}
					anyType = utils.DiscriminatedAnyTypeSafe
				} else {
					needAsyncDiscriminate = true
				}
			} else if !isAsync {
				if !utils.TypeReferenceMayContainAnyCached(ctx, returnNodeType) {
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
					if ast.IsFunctionExpression(functionNode) || ast.IsArrowFunction(functionNode) {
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
				if anyType == utils.DiscriminatedAnyTypeSafe && !utils.TypeReferenceMayContainAnyCached(ctx, returnNodeType) {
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
			functionReturnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)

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
			ast.KindArrowFunction: func(node *ast.Node) {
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
