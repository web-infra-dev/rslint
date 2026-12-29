package no_namespace

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

const msgNoNamespace = "React component {{name}} must not be in a namespace, as React does not support them"

var NoNamespaceRule = rule.Rule{
	Name:   "react/no-namespace",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		hasJSX := reactutil.SourceFileMayHaveJSX(ctx.SourceFile)
		hasCreateElement := utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "createElement")
		if !hasJSX && !hasCreateElement {
			return nil
		}
		ruleCtx := ctx

		reportIfNamespaced := func(node *ast.Node, name string) {
			if name == "" || strings.IndexByte(name, ':') == -1 {
				return
			}
			ruleCtx.ReportNode(node, rule.RuleMessage{
				Id:          "noNamespace",
				Description: strings.Replace(msgNoNamespace, "{{name}}", name, 1),
			})
		}

		listeners := make(rule.RuleListeners, 3)
		if hasJSX {
			checkJSX := func(node *ast.Node) {
				// ESTree exposes both JSX element forms through JSXOpeningElement;
				// tsgo separates paired and self-closing JSX, so listen to both.
				reportIfNamespaced(node, reactutil.GetJsxElementTypeString(node))
			}
			listeners[ast.KindJsxOpeningElement] = checkJSX
			listeners[ast.KindJsxSelfClosingElement] = checkJSX
		}
		if hasCreateElement {
			isCreateElement := reactutil.NewCreateElementCallMatcher(ruleCtx, scopeAnalysis.For(ruleCtx))
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				call := node.AsCallExpression()
				// Unrelated bare calls are common and need no argument inspection.
				if callee := call.Expression; callee != nil && callee.Kind == ast.KindIdentifier && callee.Text() != "createElement" {
					return
				}
				if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
					return
				}

				// Upstream checks Literal, not TemplateLiteral or a TypeScript
				// wrapper. Parentheses are skipped because ESTree flattens them.
				argument := utils.ESTreeRuntimeExpression(call.Arguments.Nodes[0])
				if argument == nil || argument.Kind != ast.KindStringLiteral {
					return
				}
				name := argument.AsStringLiteral().Text
				// Most calls cannot report. Avoid building the binding model for
				// files that contain no namespace-qualified string argument.
				if strings.IndexByte(name, ':') == -1 || !isCreateElement(call.Expression) {
					return
				}
				reportIfNamespaced(node, name)
			}
		}
		return listeners
	},
}
