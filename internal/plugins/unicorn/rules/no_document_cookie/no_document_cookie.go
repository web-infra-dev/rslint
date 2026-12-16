package no_document_cookie

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

const messageID = "no-document-cookie"

var globalObjectNames = [...]string{"globalThis", "window", "self", "global"}

// NoDocumentCookieRule disallows assigning to document.cookie directly.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v74.0.0/rules/no-document-cookie.js
var NoDocumentCookieRule = rule.Rule{
	Name:   "unicorn/no-document-cookie",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !sourceMayReferenceDocument(ctx) {
			return nil
		}

		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				tracker := referencetracker.New(ctx)
				document := &referencetracker.Trace{Properties: map[string]*referencetracker.Trace{
					"cookie": {Read: func(node *ast.Node) {
						if ast.IsAccessExpression(node) && isDirectAssignmentTarget(node) {
							ctx.ReportNode(node, rule.RuleMessage{
								Id:          messageID,
								Description: "Do not use `document.cookie` directly.",
							})
						}
					}},
				}}
				tracker.TrackGlobal("document", document)
				globalObject := &referencetracker.Trace{Properties: map[string]*referencetracker.Trace{"document": document}}
				for _, name := range globalObjectNames {
					tracker.TrackGlobal(name, globalObject)
				}
			},
		}
	},
}

func sourceMayReferenceDocument(ctx rule.RuleContext) bool {
	var names [len(globalObjectNames) + 1]string
	n := 0
	if ctx.Globals.Access("document").IsDeclared() {
		names[n] = "document"
		n++
	}
	for _, name := range globalObjectNames {
		if ctx.Globals.Access(name).IsDeclared() {
			names[n] = name
			n++
		}
	}
	return utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, names[:n]...)
}

func isDirectAssignmentTarget(node *ast.Node) bool {
	current := node
	for current.Parent != nil && current.Parent.Kind == ast.KindParenthesizedExpression {
		current = current.Parent
	}
	parent := current.Parent
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := parent.AsBinaryExpression()
	return binary != nil && binary.Left == current && binary.OperatorToken != nil &&
		ast.IsAssignmentOperator(binary.OperatorToken.Kind)
}
