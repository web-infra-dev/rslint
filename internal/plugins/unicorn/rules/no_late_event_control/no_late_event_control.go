package no_late_event_control

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type pendingReport struct {
	node    *ast.Node
	message rule.RuleMessage
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v79.0.0/rules/no-late-event-control.js
var NoLateEventControlRule = rule.Rule{
	Name:   "unicorn/no-late-event-control",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		sf := ctx.SourceFile
		if !utils.SourceFileMayHaveAnyIdentifierInContext(ctx, "preventDefault", "stopPropagation", "stopImmediatePropagation") &&
			(sf == nil || (len(sf.Diagnostics()) == 0 && len(sf.JSDocDiagnostics()) == 0 && strings.IndexByte(sf.Text(), '[') < 0)) {
			return nil
		}
		ruleCtx := ctx
		var timing handlerTiming
		keys := unicornutil.NewComputedKeyEvaluator(&ruleCtx)
		// Repeated calls on the same parameter reuse its declaration's type.
		var lastBinding *ast.Node
		var lastIsEvent bool
		var reports []pendingReport
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				event, method := eventControlCall(node, &keys)
				if event == nil {
					return
				}
				parameter, binding := parameterBinding(ruleCtx.Refs.ResolveInFile(event))
				if parameter == nil {
					return
				}

				message := timing.lateCall(node, parameter.Parent)
				if message.Id == "" {
					return
				}
				if binding != lastBinding {
					lastBinding = binding
					lastIsEvent = isEventParameter(ruleCtx, parameter, binding)
				}
				if !lastIsEvent {
					return
				}
				message.Description = "`" + event.Text() + "." + method + "()` " + message.Description
				reports = append(reports, pendingReport{node: node, message: message})
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(reports) == 0 {
					return
				}
				if len(reports) > 1 {
					slices.SortFunc(reports, func(a, b pendingReport) int {
						if d := cmp.Compare(a.node.End(), b.node.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.node.Pos(), a.node.Pos())
					})
				}
				for _, r := range reports {
					ruleCtx.ReportNode(r.node, r.message)
				}
			},
		}
	},
}

func eventControlCall(node *ast.Node, keys *unicornutil.ComputedKeyEvaluator) (*ast.Node, string) {
	callee := utils.ESTreeCallCallee(node.Expression())
	if callee == nil || !ast.IsAccessExpression(callee) {
		return nil, ""
	}

	var method string
	if ast.IsElementAccessExpression(callee) {
		method, _ = keys.Eval(callee.AsElementAccessExpression().ArgumentExpression)
	} else {
		method, _ = utils.AccessExpressionStaticName(callee)
	}
	switch method {
	case "preventDefault", "stopPropagation", "stopImmediatePropagation":
	default:
		return nil, ""
	}

	event := ast.SkipOuterExpressions(callee.Expression(), ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
	if event == nil || !ast.IsIdentifier(event) {
		return nil, ""
	}
	return event, method
}

func parameterBinding(symbol *ast.Symbol) (parameter, binding *ast.Node) {
	if symbol == nil {
		return nil, nil
	}
	for _, declaration := range symbol.Declarations() {
		switch declaration.Kind {
		case ast.KindParameter:
			return declaration, declaration.Name()
		case ast.KindBindingElement:
			owner := ast.WalkUpBindingElementsAndPatterns(declaration)
			if owner != nil && owner.Kind == ast.KindParameter {
				return owner, declaration.Name()
			}
		}
	}
	return nil, nil
}
