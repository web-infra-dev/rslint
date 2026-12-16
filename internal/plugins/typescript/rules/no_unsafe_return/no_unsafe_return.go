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

// typeReferenceMayContainAny reports whether a TypeReference may contain `any`
// anywhere along its nested TypeReference type-argument chain — the only
// positions utils.IsUnsafeAssignment inspects.
//
// Deferred TypeReferences (!checker.IsNonDeferredTypeReference) conservatively
// return true without calling Checker_getTypeArguments so recursive conditional
// or expansive type aliases (e.g. `Box<Link>`, `Inf<string>`) are never eagerly
// expanded here.
func typeReferenceMayContainAny(t *checker.Type, typeChecker *checker.Checker) bool {
	if !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	typeArguments := checker.Checker_getTypeArguments(typeChecker, t)
	var visited map[*checker.Type]struct{}
	for _, arg := range typeArguments {
		if utils.IsTypeAnyType(arg) {
			return true
		}
		if utils.IsTypeReference(arg) {
			if visited == nil {
				visited = map[*checker.Type]struct{}{t: {}}
			}
			if typeReferenceMayContainAnyWorker(arg, typeChecker, visited) {
				return true
			}
		}
	}
	return false
}

func typeReferenceMayContainAnyWorker(
	t *checker.Type,
	typeChecker *checker.Checker,
	visited map[*checker.Type]struct{},
) bool {
	if !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	if _, seen := visited[t]; seen {
		return false
	}
	visited[t] = struct{}{}
	for _, arg := range checker.Checker_getTypeArguments(typeChecker, t) {
		if utils.IsTypeAnyType(arg) {
			return true
		}
		if utils.IsTypeReference(arg) && typeReferenceMayContainAnyWorker(arg, typeChecker, visited) {
			return true
		}
	}
	return false
}

func hasSingleDeclarationSymbol(fn *ast.Node, typeChecker *checker.Checker) bool {
	var sym *ast.Symbol
	if name := fn.Name(); name != nil {
		if ast.IsComputedPropertyName(name) {
			return false
		}
		sym = typeChecker.GetSymbolAtLocation(name)
	} else {
		sym = fn.Symbol()
	}
	return sym != nil && len(sym.Declarations()) == 1
}

// hasNoContextualOrExplicitReturnType reports whether fn is syntactically
// guaranteed to have no explicit return type annotation, no overload signature,
// no JSDoc signature, and no contextual return type (including IIFE or
// object-literal contextual typing).
func hasNoContextualOrExplicitReturnType(fn *ast.Node, typeChecker *checker.Checker) bool {
	if fn == nil || fn.Type() != nil || ast.IsInJSFile(fn) {
		return false
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		return hasSingleDeclarationSymbol(fn, typeChecker)
	case ast.KindMethodDeclaration:
		if fn.Parent == nil || ast.IsObjectLiteralExpression(fn.Parent) {
			return false
		}
		return hasSingleDeclarationSymbol(fn, typeChecker)
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		parent := fn.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindVariableDeclaration:
			return parent.Type() == nil && !ast.IsBindingPattern(parent.Name())
		case ast.KindPropertyDeclaration:
			return parent.Type() == nil && !ast.IsStatic(parent)
		}
	}
	return false
}

// mayHaveUtilsContextualType mirrors utils.GetContextualType's parent check so
// we can tell syntactically when loadFunctionType will skip contextual typing
// for an ArrowFunction or FunctionExpression.
func mayHaveUtilsContextualType(fn *ast.Node) bool {
	parent := fn.Parent
	if parent == nil {
		return true
	}
	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		return fn != parent.Expression()
	case ast.KindVariableDeclaration, ast.KindPropertyDeclaration, ast.KindParameter:
		return parent.Type() != nil
	case ast.KindJsxExpression, ast.KindTemplateSpan:
		return true
	case ast.KindBinaryExpression:
		bin := parent.AsBinaryExpression()
		return bin.OperatorToken != nil &&
			bin.OperatorToken.Kind == ast.KindEqualsToken &&
			bin.Right == fn
	default:
		return false
	}
}

// canSkipUnannotatedFunctionReturnType reports whether loadFunctionType +
// Checker_getReturnTypeOfSignature is guaranteed to infer a return type that
// cannot trigger IsUnsafeAssignment on returnNodeType (returnNodeType itself,
// a union with undefined, or never/void).
//
// This avoids triggering checker.checkAndAggregateReturnExpressionTypes
// (ast.ForEachReturnStatement) on unannotated single-return functions returning
// deferred TypeReferences or TypeReferences containing `any`. Multi-return
// unannotated functions are not skipped here because UnionReductionSubtype can
// collapse contravariant generics (e.g. `Sink<string> | Sink<any>` -> `Sink<string>`).
func canSkipUnannotatedFunctionReturnType(
	fn *ast.Node,
	reportingNode *ast.Node,
	typeChecker *checker.Checker,
	singleValueReturnCache *map[*ast.Node]bool,
) bool {
	if fn == nil || fn.Type() != nil || ast.IsInJSFile(fn) {
		return false
	}
	if ast.GetFunctionFlags(fn)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) != 0 {
		return false
	}
	switch fn.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		if mayHaveUtilsContextualType(fn) {
			return false
		}
	case ast.KindFunctionDeclaration, ast.KindMethodDeclaration:
		if !hasSingleDeclarationSymbol(fn, typeChecker) {
			return false
		}
	default:
		return false
	}

	body := fn.Body()
	if body == nil {
		return false
	}
	if !ast.IsBlock(body) {
		return true
	}
	if stmts := body.AsBlock().Statements; stmts != nil && len(stmts.Nodes) == 1 && stmts.Nodes[0] == reportingNode {
		return true
	}
	if *singleValueReturnCache != nil {
		if cached, ok := (*singleValueReturnCache)[fn]; ok {
			return cached
		}
	}
	valueReturns := 0
	ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
		if stmt.Expression() != nil {
			valueReturns++
			return valueReturns > 1
		}
		return false
	})
	isSingle := valueReturns <= 1
	if *singleValueReturnCache == nil {
		*singleValueReturnCache = make(map[*ast.Node]bool)
	}
	(*singleValueReturnCache)[fn] = isSingle
	return isSingle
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

		var singleValueReturnCache map[*ast.Node]bool

		checkReturn := func(
			returnNode *ast.Node,
			reportingNode *ast.Node,
		) {
			if utils.IsGuaranteedSafePrimitiveExpression(returnNode) {
				return
			}

			functionNode := utils.GetParentFunctionNode(returnNode)
			if functionNode == nil {
				return
			}

			isAsync := ast.HasSyntacticModifier(functionNode, ast.ModifierFlagsAsync)
			if !isAsync && utils.IsGuaranteedSafeRegExpLiteral(returnNode) {
				return
			}
			if utils.IsGuaranteedSafePlainTemplate(returnNode) &&
				hasNoContextualOrExplicitReturnType(functionNode, ctx.TypeChecker) {
				return
			}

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
				if !utils.IsTypeReference(returnNodeType) ||
					!typeReferenceMayContainAny(returnNodeType, ctx.TypeChecker) {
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
				if anyType == utils.DiscriminatedAnyTypeSafe &&
					(!utils.IsTypeReference(returnNodeType) || !typeReferenceMayContainAny(returnNodeType, ctx.TypeChecker)) {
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

			if !isAsync &&
				canSkipUnannotatedFunctionReturnType(functionNode, reportingNode, ctx.TypeChecker, &singleValueReturnCache) {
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
					reportingNode := ast.SkipParentheses(body)
					returnNode := reportingNode
					if body.Flags&ast.NodeFlagsJSDoc != 0 {
						returnNode = body
					}
					checkReturn(returnNode, reportingNode)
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
