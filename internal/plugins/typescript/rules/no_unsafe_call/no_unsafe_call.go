package no_unsafe_call

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type callMessageSet struct {
	unsafeAny      rule.RuleMessage
	unsafeFunction rule.RuleMessage
	errorType      rule.RuleMessage
	isNew          bool
}

var (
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

var NoUnsafeCallRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-call",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		program := ctx.Program()
		compilerOptions := program.Options()
		isNoImplicitThis := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.NoImplicitThis,
		)

		checkCall := func(
			node *ast.Node,
			reportingNode *ast.Node,
			messages callMessageSet,
		) {
			if node == nil {
				return
			}

			// Directly invoked function/class expressions always have a known
			// non-any, non-Function signature type and never trigger this rule.
			switch node.Kind {
			case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindClassExpression:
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

			if utils.IsBuiltinSymbolLike(program, ctx.TypeChecker, t, "Function") {
				// this also matches subtypes of `Function`, like `interface Foo extends Function {}`.
				//
				// For weird TS reasons that I don't understand, these are
				//
				// safe to construct if:
				// - they have at least one call signature _that is not void-returning_,
				// - OR they have at least one construct signature.
				//
				// safe to call (including as template) if:
				// - they have at least one call signature
				// - OR they have at least one construct signature.

				if len(utils.GetConstructSignatures(ctx.TypeChecker, t)) > 0 {
					return
				}

				callSignatures := utils.GetCallSignatures(ctx.TypeChecker, t)
				if messages.isNew {
					for _, signature := range callSignatures {
						if !utils.IsIntrinsicVoidType(checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)) {
							return
						}
					}
				} else if len(callSignatures) > 0 {
					return
				}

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
