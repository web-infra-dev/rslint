package no_proto

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoProtoExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoProtoRule,
		[]rule_tester.ValidTestCase{
			{Code: `var a = obj.prototype;`},
			{Code: `var a = obj["\x61bc"];`},
		},
		[]rule_tester.InvalidTestCase{
			// Escaped identifiers and string literals must not be bypassed by the
			// SourceFileMayHaveIdentifier pre-filter.
			{
				Code: `obj["\x5f_proto__"];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedProto", Line: 1, Column: 1},
				},
			},
			{
				Code: `obj["\u005f_proto__"];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedProto", Line: 1, Column: 1},
				},
			},
			{
				Code: "obj[\"__pro\\\nto__\"];",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedProto", Line: 1, Column: 1},
				},
			},
			{
				Code: `obj.\u005f_proto__;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedProto", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestNoProtoMalformedSyntaxNoPanic(t *testing.T) {
	for _, code := range []string{
		`obj.`,
		`obj?.`,
		`obj.__proto__.`,
	} {
		sf := parser.ParseSourceFile(
			ast.SourceFileParseOptions{FileName: "/malformed.ts", PathKey: "/malformed.ts"},
			code,
			core.ScriptKindTS,
		)
		binder.BindSourceFile(sf)
		ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(NoProtoRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {})
		listeners := NoProtoRule.Run(ctx, nil)
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return false
			})
		}
		walk(sf.AsNode())
	}

	// Directly invoke the PropertyAccessExpression listener with a synthetic node
	// whose Name() is nil to verify the nil-deref guard independently of parser recovery.
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/synthetic.ts", PathKey: "/synthetic.ts"},
		"obj.__proto__",
		core.ScriptKindTS,
	)
	ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(NoProtoRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
		t.Fatal("unexpected diagnostic for nil-name PropertyAccessExpression")
	})
	listeners := NoProtoRule.Run(ctx, nil)
	factory := &ast.NodeFactory{}
	nilNameProp := factory.NewPropertyAccessExpression(factory.NewIdentifier("obj"), nil, nil, ast.NodeFlagsNone)
	listeners[ast.KindPropertyAccessExpression](nilNameProp)
}
