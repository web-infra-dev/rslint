package destructuring_assignment

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestDestructuringAssignmentExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &DestructuringAssignmentRule, []rule_tester.ValidTestCase{
		// `always` mode: destructured components and 0-arg callbacks stay valid.
		{
			Code:    `const Outer = ({ title }) => { const onClick = () => console.log(title); return <div onClick={onClick}>{title}</div>; };`,
			Tsx:     true,
			Options: []interface{}{"always"},
		},
		// `always` mode: default destructureInSignature ("ignore") allows body destructuring.
		{
			Code:    `const Card = (props) => { const { title } = props; return <div>{title}</div>; };`,
			Tsx:     true,
			Options: []interface{}{"always"},
		},
		// `never` mode: plain identifier params and 0-arg callbacks stay valid.
		{
			Code:    `const Card = (props, context) => { const onClick = () => console.log(props.title); return <div onClick={onClick}>{props.title}{context.theme}</div>; };`,
			Tsx:     true,
			Options: []interface{}{"never"},
		},
		{
			Code:    `const Empty = () => <div />;`,
			Tsx:     true,
			Options: []interface{}{"never"},
		},
	}, []rule_tester.InvalidTestCase{
		// `always` mode: nested destructured inner SFC must not hide outer plain-identifier props on stack.
		{
			Code: `
				function Outer(props) {
					function Inner({ a }) {
						return <div>{props.x}{a}</div>;
					}
					return <Inner a={1} />;
				}
			`,
			Tsx:     true,
			Options: []interface{}{"always"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDestructAssignment", Line: 4}},
		},
		// `always` mode: destructured param 0 with plain-identifier context param 1 still reports context access.
		{
			Code:    `function Foo({ a }, context) { return <div>{a}{context.b}</div>; }`,
			Tsx:     true,
			Options: []interface{}{"always"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDestructAssignment", Line: 1}},
		},
		// `always` mode + destructureInSignature: "always" reports body destructuring of props.
		{
			Code:    `function Card(props) { const { title } = props; return <div>{title}</div>; }`,
			Output:  []string{`function Card({ title }) {  return <div>{title}</div>; }`},
			Tsx:     true,
			Options: []interface{}{"always", map[string]interface{}{"destructureInSignature": "always"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "destructureInSignature", Line: 1}},
		},
		// `never` mode: destructured param 0 reports noDestructPropsInSFCArg.
		{
			Code:    `const Card = ({ title }) => <div>{title}</div>;`,
			Tsx:     true,
			Options: []interface{}{"never"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "noDestructPropsInSFCArg", Line: 1}},
		},
		// `never` mode: destructured param 1 reports noDestructContextInSFCArg.
		{
			Code:    `const Card = (props, { theme }) => <div>{props.title}{theme}</div>;`,
			Tsx:     true,
			Options: []interface{}{"never"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "noDestructContextInSFCArg", Line: 1}},
		},
		// `never` mode: body destructuring of props reports noDestructAssignment.
		{
			Code:    `const Card = (props) => { const { title } = props; return <div>{title}</div>; };`,
			Tsx:     true,
			Options: []interface{}{"never"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "noDestructAssignment", Line: 1}},
		},
		// `always` mode: nested and sibling SFCs prune stack cleanly without exit listeners.
		{
			Code: `
				function Outer(props) {
					function Inner(innerProps) {
						return <div>{innerProps.a}</div>;
					}
					type T = typeof props.b;
					return <div>{props.c}<Inner /></div>;
				}
				function Sibling(other) {
					return <span>{other.d}</span>;
				}
				const outside = (props) => props.ignored;
			`,
			Tsx:     true,
			Options: []interface{}{"always"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useDestructAssignment", Line: 4},
				{MessageId: "useDestructAssignment", Line: 6},
				{MessageId: "useDestructAssignment", Line: 7},
				{MessageId: "useDestructAssignment", Line: 10},
			},
		},
	})
}

func TestDestructuringAssignmentHasNoExitListeners(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/comp.tsx",
		PathKey:  "/comp.tsx",
	}, "function Card(props) { return <div>{props.title}</div>; }\n", core.ScriptKindTSX)
	for _, mode := range []string{"always", "never"} {
		listeners := DestructuringAssignmentRule.Run(rule.RuleContext{SourceFile: sf}, []any{mode})
		for kind := range listeners {
			phase := uint(kind) / uint(rule.ListenerPhaseStride)
			if phase&1 != 0 {
				t.Fatalf("mode %q registered unexpected exit listener kind %d", mode, kind)
			}
		}
	}
}
