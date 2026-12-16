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
	if len(typeArguments) == 0 {
		return false
	}
	// Fast path: check direct type arguments first with zero allocations for the
	// dominant depth-1 generic case (e.g. `string[]`, `Set<string>`, `Effect<A, E, R>`).
	hasNestedRef := false
	for _, arg := range typeArguments {
		if utils.IsTypeAnyType(arg) {
			return true
		}
		if utils.IsTypeReference(arg) {
			hasNestedRef = true
		}
	}
	if !hasNestedRef {
		return false
	}
	return typeReferenceHasNestedAny(t, typeArguments, typeChecker)
}

func typeReferenceHasNestedAny(
	t *checker.Type,
	typeArguments []*checker.Type,
	typeChecker *checker.Checker,
) bool {
	// Track visited TypeReferences in a small stack-allocated buffer (zero heap
	// allocations for common depth-2/depth-3 generics such as `Promise<Array<T>>`
	// or `Effect<Option<T>, E, R>`), spilling to a map only for larger graphs.
	var visited typeRefVisited
	visited.stack[0] = t
	visited.count = 1
	for _, arg := range typeArguments {
		if utils.IsTypeReference(arg) && typeReferenceMayContainAnyWorker(arg, typeChecker, &visited) {
			return true
		}
	}
	return false
}

type typeRefVisited struct {
	stack [8]*checker.Type
	count int
	large map[*checker.Type]struct{}
}

func (v *typeRefVisited) addIfNew(t *checker.Type) bool {
	if v.large != nil {
		if _, seen := v.large[t]; seen {
			return false
		}
		v.large[t] = struct{}{}
		return true
	}
	for i := range v.count {
		if v.stack[i] == t {
			return false
		}
	}
	if v.count < len(v.stack) {
		v.stack[v.count] = t
		v.count++
		return true
	}
	v.large = make(map[*checker.Type]struct{}, len(v.stack)+4)
	for _, existing := range v.stack {
		v.large[existing] = struct{}{}
	}
	v.large[t] = struct{}{}
	return true
}

func typeReferenceMayContainAnyWorker(
	t *checker.Type,
	typeChecker *checker.Checker,
	visited *typeRefVisited,
) bool {
	if !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	if !visited.addIfNew(t) {
		return false
	}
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
	name := fn.Name()
	if name == nil || ast.IsComputedPropertyName(name) {
		return false
	}
	sym := typeChecker.GetSymbolAtLocation(name)
	return sym != nil && len(sym.Declarations()) == 1
}

func isContextSensitiveFuncExpr(fn *ast.Node) bool {
	return (ast.IsArrowFunction(fn) || ast.IsFunctionExpression(fn)) &&
		ast.HasContextSensitiveParameters(fn)
}

// mayHaveUtilsContextualType mirrors utils.GetContextualType's parent check
// (plus static PropertyDeclaration conservatism) so we can tell syntactically
// when loadFunctionType will skip contextual typing for an ArrowFunction or
// FunctionExpression.
func mayHaveUtilsContextualType(fn *ast.Node) bool {
	parent := fn.Parent
	if parent == nil {
		return true
	}
	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		return fn != parent.Expression()
	case ast.KindVariableDeclaration, ast.KindParameter:
		return parent.Type() != nil
	case ast.KindPropertyDeclaration:
		return parent.Type() != nil || ast.IsStatic(parent)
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
// Results are cached per functionNode so multi-return functions do not repeat
// symbol or return-statement walks.
func canSkipUnannotatedFunctionReturnType(
	fn *ast.Node,
	reportingNode *ast.Node,
	typeChecker *checker.Checker,
	cache *map[*ast.Node]bool,
) bool {
	if fn == nil || fn.Type() != nil || ast.IsInJSFile(fn) {
		return false
	}
	if ast.GetFunctionFlags(fn)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) != 0 {
		return false
	}
	if *cache != nil {
		if cached, ok := (*cache)[fn]; ok {
			return cached
		}
	}

	body := fn.Body()
	if body == nil {
		return false
	}
	if !ast.IsBlock(body) {
		return fn.Kind == ast.KindArrowFunction && !mayHaveUtilsContextualType(fn)
	}
	// Single-statement `{ return x; }` blocks can only be visited once, so avoid
	// allocating the per-file cache map for them.
	if stmts := body.AsBlock().Statements; stmts != nil && len(stmts.Nodes) == 1 && stmts.Nodes[0] == reportingNode {
		return canSkipUnannotatedFunctionHeader(fn, typeChecker)
	}

	result := computeCanSkipUnannotatedBlockReturnType(fn, body, typeChecker)
	if *cache == nil {
		*cache = make(map[*ast.Node]bool)
	}
	(*cache)[fn] = result
	return result
}

func canSkipUnannotatedFunctionHeader(fn *ast.Node, typeChecker *checker.Checker) bool {
	switch fn.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return !mayHaveUtilsContextualType(fn)
	case ast.KindFunctionDeclaration:
		return hasSingleDeclarationSymbol(fn, typeChecker)
	case ast.KindMethodDeclaration:
		return fn.Parent != nil && !ast.IsObjectLiteralExpression(fn.Parent) && hasSingleDeclarationSymbol(fn, typeChecker)
	default:
		return false
	}
}

func computeCanSkipUnannotatedBlockReturnType(
	fn *ast.Node,
	body *ast.Node,
	typeChecker *checker.Checker,
) bool {
	if !canSkipUnannotatedFunctionHeader(fn, typeChecker) {
		return false
	}
	valueReturns := 0
	ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
		if stmt.Expression() != nil {
			valueReturns++
			return valueReturns > 1
		}
		return false
	})
	return valueReturns <= 1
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

		var unannotatedReturnSkipCache map[*ast.Node]bool
		var primedContextSensitiveFns map[*ast.Node]struct{}

		// primeContextSensitiveFunction mirrors loadFunctionType()'s lazy
		// contextual-parameter checking side effect on context-sensitive arrow /
		// function expressions (running checkFunctionExpressionOrObjectLiteralMethod
		// when utils.GetContextualType returns nil, e.g. inside array literals,
		// object property assignments, parens, conditionals, `satisfies`, `??`,
		// or static class-expression fields) without resolving return types via
		// Checker_getReturnTypeOfSignature / ast.ForEachReturnStatement.
		primeContextSensitiveFunction := func(fn *ast.Node) {
			if !isContextSensitiveFuncExpr(fn) {
				return
			}
			// Expression-bodied arrows and single-return `{ return x; }` blocks can
			// only hit this path once, so avoid allocating the per-file primed set.
			if body := fn.Body(); body != nil {
				if !ast.IsBlock(body) {
					if utils.GetContextualType(ctx.TypeChecker, fn) == nil {
						ctx.TypeChecker.GetTypeAtLocation(fn)
					}
					return
				}
				if stmts := body.AsBlock().Statements; stmts != nil && len(stmts.Nodes) == 1 && stmts.Nodes[0].Kind == ast.KindReturnStatement {
					if utils.GetContextualType(ctx.TypeChecker, fn) == nil {
						ctx.TypeChecker.GetTypeAtLocation(fn)
					}
					return
				}
			}
			if primedContextSensitiveFns != nil {
				if _, ok := primedContextSensitiveFns[fn]; ok {
					return
				}
			} else {
				primedContextSensitiveFns = make(map[*ast.Node]struct{})
			}
			primedContextSensitiveFns[fn] = struct{}{}
			if utils.GetContextualType(ctx.TypeChecker, fn) == nil {
				ctx.TypeChecker.GetTypeAtLocation(fn)
			}
		}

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
			if !isAsync &&
				returnNode.Kind == ast.KindRegularExpressionLiteral &&
				returnNode.Parent != nil &&
				returnNode.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) == 0 &&
				ast.IsInExpressionContext(returnNode) {
				// RegularExpressionLiteral has ObjectFlagsReference in tsgo
				// (zero type args), so the full path would have called
				// loadFunctionType().
				primeContextSensitiveFunction(functionNode)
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
				if !utils.IsTypeReference(returnNodeType) {
					return
				}
				if !typeReferenceMayContainAny(returnNodeType, ctx.TypeChecker) {
					primeContextSensitiveFunction(functionNode)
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
				if anyType == utils.DiscriminatedAnyTypeSafe {
					if !utils.IsTypeReference(returnNodeType) {
						return
					}
					if !typeReferenceMayContainAny(returnNodeType, ctx.TypeChecker) {
						primeContextSensitiveFunction(functionNode)
						return
					}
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
				canSkipUnannotatedFunctionReturnType(functionNode, reportingNode, ctx.TypeChecker, &unannotatedReturnSkipCache) {
				primeContextSensitiveFunction(functionNode)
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
