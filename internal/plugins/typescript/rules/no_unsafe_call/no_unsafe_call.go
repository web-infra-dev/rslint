package no_unsafe_call

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

type callMessageSet struct {
	unsafeAny      rule.RuleMessage
	unsafeFunction rule.RuleMessage
	errorType      rule.RuleMessage
	isNew          bool
}

var (
	functionSymbolNames = []string{"Function"}

	unsafeCallThisMessage = rule.RuleMessage{
		Id: "unsafeCallThis",
		Description: "Unsafe call of an `any` typed value. `this` is typed as an `any`.\n" +
			"You can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
	}
	errorCallThisMessage = rule.RuleMessage{
		Id:          "errorCallThis",
		Description: "Unsafe call of a `this` type that could not be resolved.",
	}
	callMessages = callMessageSet{
		unsafeAny: rule.RuleMessage{
			Id:          "unsafeCall",
			Description: "Unsafe call of an `any` typed value.",
		},
		unsafeFunction: rule.RuleMessage{
			Id:          "unsafeCall",
			Description: "Unsafe call of a `Function` typed value.",
		},
		errorType: rule.RuleMessage{
			Id:          "errorCall",
			Description: "Unsafe call of a type that could not be resolved.",
		},
	}
	newMessages = callMessageSet{
		unsafeAny: rule.RuleMessage{
			Id:          "unsafeNew",
			Description: "Unsafe construction of an `any` typed value.",
		},
		unsafeFunction: rule.RuleMessage{
			Id:          "unsafeNew",
			Description: "Unsafe construction of a `Function` typed value.",
		},
		errorType: rule.RuleMessage{
			Id:          "errorNew",
			Description: "Unsafe construction of a type that could not be resolved.",
		},
		isNew: true,
	}
	templateTagMessages = callMessageSet{
		unsafeAny: rule.RuleMessage{
			Id:          "unsafeTemplateTag",
			Description: "Unsafe use of an `any` typed template tag.",
		},
		unsafeFunction: rule.RuleMessage{
			Id:          "unsafeTemplateTag",
			Description: "Unsafe use of a `Function` typed template tag.",
		},
		errorType: rule.RuleMessage{
			Id:          "errorTemplateTag",
			Description: "Unsafe use of a template tag whose type could not be resolved.",
		},
	}
)

const (
	functionCacheCallChecked uint8 = 1 << iota
	functionCacheCallUnsafe
	functionCacheNewChecked
	functionCacheNewUnsafe
)

var NoUnsafeCallRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-call",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		program := lintprogram.FromContext(&ctx)
		compilerOptions := program.Options()
		isNoImplicitThis := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.NoImplicitThis,
		)
		// Per-file memoization for non-trivial callee types (classes, extending
		// interfaces, unions/intersections/type parameters, and `Function`).
		// Strictly local to this Run (single file + single checker).
		var functionTypeCache map[*checker.Type]uint8

		isUnsafeFunctionType := func(t *checker.Type, isNew bool) bool {
			// Fast-path: a non-compound type without a `Function` symbol or any
			// possible base types (plain functions, methods, arrow functions)
			// cannot match `Function` or its subtypes.
			if checker.Type_flags(t)&(checker.TypeFlagsUnion|checker.TypeFlagsIntersection|checker.TypeFlagsTypeParameter) == 0 {
				symbol := checker.Type_symbol(t)
				if symbol == nil || (symbol.Name() != "Function" && !typeutil.SymbolMayHaveBaseTypes(symbol)) {
					return false
				}
			}

			checkedBit := functionCacheCallChecked
			unsafeBit := functionCacheCallUnsafe
			if isNew {
				checkedBit = functionCacheNewChecked
				unsafeBit = functionCacheNewUnsafe
			}
			if cached := functionTypeCache[t]; cached&checkedBit != 0 {
				return cached&unsafeBit != 0
			}

			var unsafe bool
			if isNew {
				// Check construct signatures BEFORE walking base types in
				// IsBuiltinSymbolLike: constructible classes (including
				// `new Function(...)` whose type is `FunctionConstructor` and
				// `class Sub extends Function {}`) are always safe to construct.
				if len(utils.GetConstructSignatures(ctx.TypeChecker, t)) == 0 &&
					typeutil.IsBuiltinSymbolLike(program, ctx.TypeChecker, t, functionSymbolNames...) {
					// Safe to construct if there is at least one non-void call signature.
					unsafe = true
					for _, signature := range utils.GetCallSignatures(ctx.TypeChecker, t) {
						if !utils.IsIntrinsicVoidType(checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)) {
							unsafe = false
							break
						}
					}
				}
			} else {
				// Safe to call (including as template tag) if there is at least
				// one call signature or construct signature.
				if len(utils.GetCallSignatures(ctx.TypeChecker, t)) == 0 &&
					len(utils.GetConstructSignatures(ctx.TypeChecker, t)) == 0 &&
					typeutil.IsBuiltinSymbolLike(program, ctx.TypeChecker, t, functionSymbolNames...) {
					unsafe = true
				}
			}

			if functionTypeCache == nil {
				functionTypeCache = make(map[*checker.Type]uint8)
			}
			entry := functionTypeCache[t] | checkedBit
			if unsafe {
				entry |= unsafeBit
			}
			functionTypeCache[t] = entry
			return unsafe
		}

		checkCall := func(
			node *ast.Node,
			reportingNode *ast.Node,
			messages callMessageSet,
		) {
			if node == nil {
				return
			}

			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node)
			if t == nil {
				return
			}

			if utils.IsTypeAnyType(t) {
				isErrorType := utils.IsIntrinsicErrorType(t)
				if !isNoImplicitThis {
					// `this()` or `this.foo()` or `this.foo[bar]()`
					thisExpression := utils.GetThisExpression(node)
					if thisExpression != nil && utils.IsTypeAnyType(
						utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, thisExpression),
					) {
						if isErrorType {
							ctx.ReportNode(reportingNode, errorCallThisMessage)
						} else {
							ctx.ReportNode(reportingNode, unsafeCallThisMessage)
						}
						return
					}
				}

				if isErrorType {
					ctx.ReportNode(reportingNode, messages.errorType)
				} else {
					ctx.ReportNode(reportingNode, messages.unsafeAny)
				}
				return
			}

			if isUnsafeFunctionType(t, messages.isNew) {
				ctx.ReportNode(reportingNode, messages.unsafeFunction)
			}
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				if ast.IsImportCall(node) {
					return
				}
				callee := node.Expression()
				if callee == nil {
					return
				}
				callee = ast.SkipParentheses(callee)
				checkCall(callee, callee, callMessages)
			},
			ast.KindNewExpression: func(node *ast.Node) {
				callee := node.Expression()
				if callee == nil {
					return
				}
				checkCall(ast.SkipParentheses(callee), node, newMessages)
			},
			ast.KindTaggedTemplateExpression: func(node *ast.Node) {
				tag := node.AsTaggedTemplateExpression().Tag
				if tag == nil {
					return
				}
				tag = ast.SkipParentheses(tag)
				checkCall(tag, tag, templateTagMessages)
			},
		}
	},
})
