package prop_types

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPropTypesRuleExtras(t *testing.T) {
	var longAlias strings.Builder
	for i := range 65 {
		fmt.Fprintf(&longAlias, "type A%02d = A%02d; ", i, i+1)
	}
	longAlias.WriteString("type A65 = { name: string }; function Hello(props: A00) { return <div>{props.name}</div>; }")

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PropTypesRule,
		[]rule_tester.ValidTestCase{
			{Code: `function Hello({ user }) { return <div>{user.name}</div>; } Hello.propTypes = { user: PropTypes.shape({ name: PropTypes.string }) };`, Tsx: true},
			{Code: `function Hello({ user }) { return <div>{user.name}</div>; } Hello.propTypes = { user: PropTypes.shape({ name: PropTypes.string }).isRequired };`, Tsx: true},
			{Code: `function Hello({ user }) { return <div>{user.name}</div>; } Hello.propTypes = { user: PropTypes.oneOfType([PropTypes.string, PropTypes.shape({ name: PropTypes.string })]) };`, Tsx: true},
			{Code: `function Hello({ ...rest }) { return <div>{rest.name}</div>; }`, Tsx: true},
			{Code: `function Hello({ name }) { return <div>{name}</div>; } Hello.propTypes = { ...externalPropTypes };`, Tsx: true},
			{Code: `function Hello({ name, children }) { return <div>{name}{children}</div>; }`, Options: map[string]interface{}{"ignore": []interface{}{"name", "children"}}, Tsx: true},
			{Code: `function Hello({ name }) { return <div>{name}</div>; }`, Options: map[string]interface{}{"skipUndeclared": true}, Tsx: true},
			{Code: `function Hello({ user }) { return <div>{user.name}</div>; } Hello.propTypes = externalPropTypes;`, Tsx: true},
			{Code: `const Hello = props => <div>{props.name}</div>; Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `class Hello extends React.Component { render() { return <div>{this.props.name.firstname}</div>; } } Hello.propTypes = { name: PropTypes.object.isRequired };`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.a.b}</div>; } Hello.propTypes = {}; Hello.propTypes.a = PropTypes.shape({ b: PropTypes.string });`, Tsx: true},
			{Code: `class Hello extends React.Component { static get propTypes() { return { name: PropTypes.string }; } render() { return <div>{this.props.name}</div>; } }`, Tsx: true},
			{Code: `function Hello(props) { const { user: { name } } = props; return <div>{name}</div>; } Hello.propTypes = { user: PropTypes.shape({ name: PropTypes.string }) };`, Tsx: true},
			{Code: `class Hello extends React.Component { render() { const allProps = this.props; const { name } = allProps; return <div>{name}</div>; } } Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `function Hello(props) { const user = props.user; return <div>{user.name}</div>; } Hello.propTypes = { user: PropTypes.shape({ name: PropTypes.string }) };`, Tsx: true},
			{Code: `const Hello = React.memo(props => <div>{props.name}</div>); Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `import React from 'react'; function Hello(props: React.PropsWithChildren<{ name: string }>) { return <div>{props.name}</div>; }`, Tsx: true},
			{Code: `import R from 'react'; const Hello: R.FC<{ name: string }> = props => <div>{props.name}</div>;`, Tsx: true},
			{Code: `const Hello = myObserver(props => <div>{props.name}</div>); Hello.propTypes = { name: PropTypes.string };`, Settings: map[string]interface{}{"componentWrapperFunctions": []interface{}{"myObserver"}}, Tsx: true},
			{Code: `const Hello = React.memo((props => <div>{props.name}</div>) as unknown); Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `class Hello extends React.Component { render() { const { props: { name } } = this; return <div>{name}</div>; } } Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.user.name}</div>; } Hello.propTypes = { user: CustomValidator.object() };`, Options: map[string]interface{}{"customValidators": []interface{}{"CustomValidator"}}, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.user.name}</div>; } Hello.propTypes = forbidExtraProps({ user: PropTypes.shape({ name: PropTypes.string }) });`, Settings: map[string]interface{}{"propWrapperFunctions": []interface{}{"forbidExtraProps"}}, Tsx: true},
			{Code: `function Hello(props) { props.name = "local"; return <div />; }`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.toString()}</div>; }`, Tsx: true},
			{Code: `const Greetings = {}; Greetings.Hello = props => <div>{props.name}</div>; Greetings.Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `const Greetings = { Hello: class extends React.Component { render() { return <div>{this.props.name}</div>; } } }; Greetings.Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `function Hello(props: { user: { name: string } }) { return <div>{props.user.name}</div>; }`, Tsx: true},
			{Code: `interface Props { user: { name: string } } function Hello(props: Props) { return <div>{props.user.name}</div>; }`, Tsx: true},
			{Code: `type First = { first: string }; type Last = { last: string }; function Hello(props: First & Last) { return <div>{props.first}{props.last}</div>; }`, Tsx: true},
			{Code: `class Hello extends React.Component<{ user: { name: string } }> { render() { return <div>{this.props.user.name}</div>; } }`, Tsx: true},
			{Code: `class Hello extends React.Component { props: { name: string }; render() { return <div>{this.props.name}</div>; } }`, Tsx: true},
			{Code: `import React from 'react'; const Hello: React.FC<{ name: string }> = props => <div>{props.name}</div>;`, Tsx: true},
			{Code: `let Hello; Hello = props => <div>{props.name}</div>; Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `const Hello = createReactClass({ render: function() { return <div>{this.props.name}</div>; } }); Hello.propTypes = { name: PropTypes.string };`, Tsx: true},
			{Code: `const types = { name: PropTypes.string }; function Hello(props) { return <div>{props.name}</div>; } Hello.propTypes = types;`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.user.name}</div>; } Hello.propTypes = { user: PropTypes.instanceOf(User) };`, Tsx: true},
			{Code: `import type { Props } from './types'; function Hello(props: Props) { return <div>{props.name}</div>; }`, Tsx: true},
			{Code: `interface Base { inherited: string } interface Props extends Base { onClick(): void } function Hello(props: Props) { return <div>{props.inherited}{props.onClick()}</div>; }`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.first}{props.last}</div>; } Hello.propTypes = { first: PropTypes.string }; Hello.propTypes = { last: PropTypes.string };`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.user.toString()}</div>; } Hello.propTypes = { user: PropTypes.shape({}) };`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.name}</div>; } Hello.propTypes = { name() {} };`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props[1n]}</div>; }`, Tsx: true},
			{Code: `import React from 'react'; const Hello: React.FC<{ name: string }> = props => <div>{props.name}</div>;`, Tsx: true},
			{Code: `const Hello = React.forwardRef<HTMLDivElement, { name: string }>((props, ref) => <div ref={ref}>{props.name}</div>);`, Tsx: true},
			{Code: longAlias.String(), Tsx: true},
			{Code: `Hello.propTypes = { name: PropTypes.string }; function Hello(props) { return <div>{props.name}</div>; }`, Tsx: true},
			{Code: `interface Props { outer: string } { interface Props { inner: string } function Inner(props: Props) { return <div>{props.inner}</div>; } } function Outer(props: Props) { return <div>{props.outer}</div>; }`, Tsx: true},
			{Code: `function Hello(props) { return <div>{props.outer}</div>; } Hello.propTypes = { outer: PropTypes.string }; { function Hello(props) { return <div>{props.inner}</div>; } Hello.propTypes = { inner: PropTypes.string }; }`, Tsx: true},
			{Code: `function Hello(input) { return <div>{input.name}</div>; }`, Tsx: true},
			{Code: `function Hello(props) { const copy = props; return <div>{copy.name}</div>; }`, Tsx: true},
			{Code: `import { FC as Component, forwardRef } from 'react'; type Props = { name: string }; const One: Component<Props> = props => <div>{props.name}</div>; const Two = forwardRef<HTMLDivElement, Props>((props, ref) => <div ref={ref}>{props.name}</div>);`, Tsx: true},
			{Code: `type Props = { user: { name: string } }; function Hello(props: Props) { return <div>{props.user.missing}</div>; }`, Tsx: true},
			{Code: `type A = { name: string }; type B = { other: string }; function Hello(props: A | B) { return <div>{props.name}</div>; }`, Tsx: true},
			{Code: `interface Props { first: string } interface Props { last: string } function Hello(props: Props) { return <div>{props.first}{props.last}</div>; }`, Tsx: true},
			{Code: `type A = B; type B = C; type C = D; type D = E; type E = F; type F = { name: string }; function Hello(props: A) { return <div>{props.name}</div>; }`, Tsx: true},
			// ---- Regression: React.FC without type arguments is safe ----
			{Code: "import React from 'react'; const Hello: React.FC = props => <div />;", Tsx: true},
			// Computed element-access reads (template, boolean, null, regex) are skipped upstream.
			{Code: "function Hello(props) { return <div>{props[`foo`]}{props[true]}{props[false]}{props[null]}{props[/a/gi]}</div>; }", Tsx: true},
			// TypeAlias / Interface declared AFTER component and BEFORE component both resolve at EndOfFile.
			{Code: `function Hello(props: LaterProps) { return <div>{props.name}</div>; } type LaterProps = { name: string };`, Tsx: true},
			{Code: `function Hello(props: LaterInterface) { return <div>{props.name}</div>; } interface LaterInterface { name: string }`, Tsx: true},
		}, []rule_tester.InvalidTestCase{
			// Hoisted propTypes BinaryExpression BEFORE component declaration still binds and reports missing sibling props.
			{Code: `Hello.propTypes = { name: PropTypes.string }; function Hello(props) { return <div>{props.name}{props.missing}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}}},
			// TypeAlias / Interface declared BEFORE component is never skipped when len(comps) == 0.
			{Code: `type EarlyProps = { name: string }; function Hello(props: EarlyProps) { return <div>{props.name}{props.missing}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}}},
			{Code: `interface EarlyInterface { name: string } function Hello(props: EarlyInterface) { return <div>{props.name}{props.missing}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props[0]}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'0' is missing in props validation`}}},
			{Code: `function Hello({ user }) { return <div>{user.name}</div>; } Hello.propTypes = { user: PropTypes.shape({}) };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType"}}},
			{Code: `function Hello(props) { return <div>{props.missing}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType"}}},
			{Code: `function Hello(props) { const { name } = props; return <div>{name}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Hello(props) { const { user: { name } } = props; return <div>{name}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user' is missing in props validation`}, {MessageId: "missingPropType", Message: `'user.name' is missing in props validation`}}},
			{Code: `class Hello extends React.Component { get propTypes() { return { name: PropTypes.string }; } render() { return <div>{this.props.name}</div>; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `class Hello extends React.Component { render() { const { props: { name } } = this; return <div>{name}</div>; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `class Hello extends React.Component { constructor(props) { super(props); this.name = props.name; } render() { return <div />; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `class Hello extends React.Component { componentWillReceiveProps(nextProps) { this.name = nextProps.name; } render() { return <div />; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `const userType = PropTypes.shape({}); function Hello(props) { return <div>{props.user.name}</div>; } Hello.propTypes = { user: userType };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.name' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.user.name}</div>; } Hello.propTypes = forbidExtraProps({ user: PropTypes.shape({}) });`, Settings: map[string]interface{}{"propWrapperFunctions": []interface{}{"forbidExtraProps"}}, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.name' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.users[0].name}</div>; } Hello.propTypes = { users: PropTypes.arrayOf(PropTypes.shape({})) };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'users[].name' is missing in props validation`}}},
			{Code: `class Hello extends React.Component { render() { this.setState((state, props) => ({ name: props.name })); return <div />; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `const types = { name: PropTypes.string }; function Hello(props) { return <div>{props.name}{props.missing}</div>; } Hello.propTypes = types;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}}},
			{Code: `function Hello(props) { props = {}; return <div>{props.name}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.user.missing}</div>; } Hello.propTypes = { user: PropTypes.shape({ ...fields, name: PropTypes.string }) };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.missing' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.name}{props.name}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType"}, {MessageId: "missingPropType"}}},
			{Code: `const nodeType = PropTypes.shape({ child: nodeType }); function Tree(props) { return <div>{props.node.child}</div>; } Tree.propTypes = { node: nodeType };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'node' is missing in props validation`}, {MessageId: "missingPropType", Message: `'node.child' is missing in props validation`}}},
			{Code: `const Hello: Wrapper<{ name: string }> = props => <div>{props.name}</div>;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Outer(props) { function Inner(innerProps) { return <span>{props.outer}</span>; } Inner.propTypes = {}; return <Inner />; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'outer' is missing in props validation`}}},
			{Code: `var first = second; var second = first; function Hello(props) { return <div>{props.name}</div>; } Hello.propTypes = first;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Hello({ name }) { return <div>Hello</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Hello(props) { const { name } = props; return <div>Hello</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.users[i].name}</div>; } Hello.propTypes = { users: PropTypes.arrayOf(PropTypes.shape({})) };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'users[].name' is missing in props validation`}}},
			{Code: `function Hello(props) { return <div>{props.name}</div>; } Hello.propTypes = makePropTypes();`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `type Props = {}; namespace Fake { export type FC<T> = T } const Hello: Fake.FC<Props> = props => <div>{props.name}</div>;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `function Outer({ outer }) { function Inner() { return <span>{outer}</span>; } return <Inner />; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'outer' is missing in props validation`}}},
			{Code: `const key = 'other'; function Hello(props) { return <div>{props.name}</div>; } Hello.propTypes = { [key]: PropTypes.string };`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `interface Props { outer: string } { interface Props { inner: string } function Inner(props: Props) { return <div>{props.inner}</div>; } } function Outer(props: Props) { return <div>{props.inner}</div>; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'inner' is missing in props validation`}}},
			{Code: `import * as R from 'not-react'; import React from 'react'; type Props = { name: string }; const Hello: R.FC<Props> = props => <div>{props.name}</div>;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `type Props = { name: string }; class Hello extends React.Component implements Other<Props> { render() { return <div>{this.props.name}</div>; } }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `type Props = { name: string }; const Hello: React.ComponentType<Props> = props => <div>{props.name}</div>;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `type Props = { name: string }; const Hello = Foo.forwardRef<HTMLDivElement, Props>(props => <div>{props.name}</div>);`, Settings: map[string]interface{}{"react": map[string]interface{}{"pragma": "Foo"}}, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `type Props = { name: string }; const Hello: React.FC<Props> = props => <div>{props.name}</div>;`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'name' is missing in props validation`}}},
			{Code: `const A = {}; A.X = props => <div>{props.outer}</div>; A.X.propTypes = { outer: PropTypes.string }; { const A = {}; A.X = props => <div>{props.outer}</div>; A.X.propTypes = { inner: PropTypes.string }; }`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'outer' is missing in props validation`}}},
		})
}

func TestPropTypesDiamondDAGAndCopyOnWrite(t *testing.T) {
	const depth = 35

	var tsDiamond strings.Builder
	tsDiamond.WriteString("type T0 = { name: string };\n")
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&tsDiamond, "type T%d = T%d & T%d;\n", i, i-1, i-1)
	}

	var ifaceDiamond strings.Builder
	ifaceDiamond.WriteString("interface I0 { name: string }\n")
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&ifaceDiamond, "interface I%d extends I%d, I%d {}\n", i, i-1, i-1)
	}

	var oneOfDiamond strings.Builder
	oneOfDiamond.WriteString("const V0 = PropTypes.shape({ name: PropTypes.string });\n")
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&oneOfDiamond, "const V%d = PropTypes.oneOfType([V%d, V%d]);\n", i, i-1, i-1)
	}

	var shapeDiamond strings.Builder
	shapeDiamond.WriteString("const S0 = PropTypes.shape({ name: PropTypes.string });\n")
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&shapeDiamond, "const S%d = PropTypes.shape({ left: S%d, right: S%d });\n", i, i-1, i-1)
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PropTypesRule,
		[]rule_tester.ValidTestCase{
			{Code: tsDiamond.String() + fmt.Sprintf("function C(props: T%d) { return <div>{props.name}</div>; }", depth), Tsx: true},
			{Code: ifaceDiamond.String() + fmt.Sprintf("function C(props: I%d) { return <div>{props.name}</div>; }", depth), Tsx: true},
			{Code: oneOfDiamond.String() + fmt.Sprintf("function C(props) { return <div>{props.user.name}</div>; } C.propTypes = { user: V%d };", depth), Tsx: true},
			{Code: shapeDiamond.String() + fmt.Sprintf("function C(props) { return <div>{props.tree.left.right}</div>; } C.propTypes = { tree: S%d };", depth), Tsx: true},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   tsDiamond.String() + fmt.Sprintf("function C(props: T%d) { return <div>{props.missing}</div>; }", depth),
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}},
			},
			{
				Code:   ifaceDiamond.String() + fmt.Sprintf("function C(props: I%d) { return <div>{props.missing}</div>; }", depth),
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}},
			},
			{
				Code:   oneOfDiamond.String() + fmt.Sprintf("function C(props) { return <div>{props.user.missing}</div>; } C.propTypes = { user: V%d };", depth),
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.missing' is missing in props validation`}},
			},
			{
				Code:   shapeDiamond.String() + fmt.Sprintf("function C(props) { return <div>{props.tree.missing}</div>; } C.propTypes = { tree: S%d };", depth),
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'tree.missing' is missing in props validation`}},
			},
			// Copy-on-write isolation: React.FC<Shared> adds implicit children only to A, never mutating Shared for B.
			{
				Code: `import React from 'react';
type Shared = { name: string };
const A: React.FC<Shared> = props => <div>{props.name}{props.children}</div>;
function B(props: Shared) { return <div>{props.name}{props.children}</div>; }`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'children' is missing in props validation`}},
			},
		})
}

func TestPropTypesValidatorAliasAndCustomValidatorCacheIsolation(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PropTypesRule,
		[]rule_tester.ValidTestCase{
			// Nested validator alias chain inside PropTypes.shape must not be flagged as a cycle.
			{
				Code: `const base = PropTypes.string;
const alias = base;
function C(props) { return <div>{props.info.name}</div>; }
C.propTypes = { info: PropTypes.shape({ name: alias }) };`,
				Tsx: true,
			},
			// ReturnType evaluates `shared` without customValidators; it must not poison
			// runtime validation of `User.propTypes = { user: shared }` when customValidators is set.
			{
				Code: `const shared = Custom.shape({});
function makeProps() { return { user: shared }; }
function Meta(props: ReturnType<typeof makeProps>) { return <div>{props.user}</div>; }
function User(props) { return <div>{props.user.name}</div>; }
User.propTypes = { user: shared };`,
				Options: map[string]interface{}{"customValidators": []interface{}{"Custom"}},
				Tsx:     true,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Nested validator alias still reports missing sibling properties on the shape.
			{
				Code: `const base = PropTypes.string;
const alias = base;
function C(props) { return <div>{props.info.missing}</div>; }
C.propTypes = { info: PropTypes.shape({ name: alias }) };`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'info.missing' is missing in props validation`}},
			},
			// Without customValidators, Custom.shape({}) stays a closed empty shape.
			{
				Code: `const shared = Custom.shape({});
function makeProps() { return { user: shared }; }
function Meta(props: ReturnType<typeof makeProps>) { return <div>{props.user}</div>; }
function User(props) { return <div>{props.user.name}</div>; }
User.propTypes = { user: shared };`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.name' is missing in props validation`}},
			},
		})
}

func TestPropTypesIntersectionChainCOWAndSelfInitializer(t *testing.T) {
	const chainLen = 256
	var intersectionChain strings.Builder
	intersectionChain.WriteString("type P1 = { k1: number };\n")
	for i := 2; i <= chainLen; i++ {
		fmt.Fprintf(&intersectionChain, "type P%d = P%d & { k%d: number };\n", i, i-1, i)
	}

	var nestedAssigns strings.Builder
	for i := 1; i <= chainLen; i++ {
		fmt.Fprintf(&nestedAssigns, "A.propTypes.user.k%d = PropTypes.string;\n", i)
	}

	const returnTypeDiamondDepth = 12
	var returnTypeDiamond strings.Builder
	returnTypeDiamond.WriteString("const s0 = PropTypes.shape({ leaf: PropTypes.string });\n")
	for i := 1; i <= returnTypeDiamondDepth; i++ {
		fmt.Fprintf(&returnTypeDiamond, "const s%d = PropTypes.shape({ left: s%d, right: s%d });\n", i, i-1, i-1)
	}
	fmt.Fprintf(&returnTypeDiamond, "const makeA = () => ({ user: s%d });\nconst makeB = () => ({ user: s%d });\n", returnTypeDiamondDepth, returnTypeDiamondDepth)
	returnTypeDiamond.WriteString("type P = ReturnType<typeof makeA> & ReturnType<typeof makeB>;\n")

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PropTypesRule,
		[]rule_tester.ValidTestCase{
			// 256-type intersection chain resolves in O(N) time and memory.
			{
				Code: intersectionChain.String() + fmt.Sprintf("function C(props: P%d) { return <div>{props.k1}{props.k%d}</div>; }", chainLen, chainLen),
				Tsx:  true,
			},
			// Explicit TypeScript property signature takes precedence over intersected ReturnType shapes.
			{
				Code: `const makeA = () => ({ user: PropTypes.shape({ a: PropTypes.string }) });
const makeB = () => ({ user: PropTypes.shape({ b: PropTypes.string }) });
type P = ReturnType<typeof makeA> & { user: string } & ReturnType<typeof makeB>;
function C(props: P) { return <div>{props.user.a}{props.user.b}</div>; }`,
				Tsx: true,
			},
			// Grouped intersection with explicit TypeScript property signature still overrides ReturnType shapes.
			{
				Code: `const makeA = () => ({ user: PropTypes.shape({ a: PropTypes.string }) });
const makeB = () => ({ user: PropTypes.shape({ b: PropTypes.string }) });
type Right = { user: object } & ReturnType<typeof makeB>;
type P = ReturnType<typeof makeA> & Right;
function C(props: P) { return <div>{props.user.a}{props.user.b}</div>; }`,
				Tsx: true,
			},
			// Intersecting two ReturnType factories sharing a depth-12 diamond shape does O(1) key replacement without cloning.
			{
				Code: returnTypeDiamond.String() + `function C(props: P) { return <div>{props.user.left.right}</div>; }`,
				Tsx:  true,
			},
			// 256 nested assignments on an inline shape run in O(1) per assignment without repeated cloning.
			{
				Code: `function A(props) { return <div>{props.user.k1}{props.user.k256}</div>; }
A.propTypes = { user: PropTypes.shape({}) };
` + nestedAssigns.String(),
				Tsx: true,
			},
			// Self-referencing variable initializer is treated as an opaque leaf validator, not a recursive shape cycle.
			{
				Code: `var labelType = labelType;
labelType ??= PropTypes.string;
function C(props) { return <div>{props.entry.label}</div>; }
C.propTypes = { entry: PropTypes.shape({ label: labelType }) };`,
				Tsx: true,
			},
		},
		[]rule_tester.InvalidTestCase{
			// 256-type intersection chain still reports undeclared properties.
			{
				Code:   intersectionChain.String() + fmt.Sprintf("function C(props: P%d) { return <div>{props.missing}</div>; }", chainLen),
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'missing' is missing in props validation`}},
			},
			// Intersected ReturnType shapes replace by key (last ReturnType wins, matching upstream).
			{
				Code: `const makeA = () => ({ user: PropTypes.shape({ a: PropTypes.string }) });
const makeB = () => ({ user: PropTypes.shape({ b: PropTypes.string }) });
type P = ReturnType<typeof makeA> & ReturnType<typeof makeB>;
function C(props: P) { return <div>{props.user.a}{props.user.b}</div>; }`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.a' is missing in props validation`}},
			},
			// Depth-12 shared diamond shape across intersected ReturnType factories still reports missing keys.
			{
				Code:   returnTypeDiamond.String() + `function C(props: P) { return <div>{props.user.missing}</div>; }`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'user.missing' is missing in props validation`}},
			},
			// Shared cached shape copies on first nested write only while keeping sibling components isolated.
			{
				Code: `const shared = PropTypes.shape({ inner: PropTypes.shape({ base: PropTypes.string }) });
function A(props) { return <div>{props.user.inner.base}{props.user.inner.added}{props.user.k1}{props.user.k256}</div>; }
function B(props) { return <div>{props.user.inner.base}{props.user.inner.added}{props.user.k1}</div>; }
A.propTypes = { user: shared };
B.propTypes = { user: shared };
A.propTypes.user.inner.added = PropTypes.string;
` + nestedAssigns.String(),
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingPropType", Message: `'user.inner.added' is missing in props validation`},
					{MessageId: "missingPropType", Message: `'user.k1' is missing in props validation`},
				},
			},
			// Self-referencing variable initializer preserves the enclosing shape so only unknown sibling props report.
			{
				Code: `var labelType = labelType;
labelType ??= PropTypes.string;
function C(props) { return <div>{props.entry.label}{props.entry.other}</div>; }
C.propTypes = { entry: PropTypes.shape({ label: labelType }) };`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingPropType", Message: `'entry.other' is missing in props validation`}},
			},
		})
}

func TestSetDeclaredExistingCopyOnWriteClonesOnce(t *testing.T) {
	origChildren := map[string]propType{"base": {open: true}}
	origPtr := reflect.ValueOf(origChildren).Pointer()
	declared := map[string]propType{
		"user": markShared(propType{children: origChildren}),
	}

	if !setDeclaredExisting(declared, []string{"user", "k1"}, propType{open: true}) {
		t.Fatal("expected first nested assignment to succeed")
	}
	ownedPtr := reflect.ValueOf(declared["user"].children).Pointer()
	if ownedPtr == origPtr {
		t.Fatal("expected first write to a shared shape to copy-on-write clone")
	}
	if _, leaked := origChildren["k1"]; leaked {
		t.Fatal("copy-on-write mutated original shared map")
	}
	if declared["user"].shared {
		t.Fatal("expected shared flag to be cleared after copy-on-write clone")
	}

	for i := 2; i <= 256; i++ {
		if !setDeclaredExisting(declared, []string{"user", fmt.Sprintf("k%d", i)}, propType{open: true}) {
			t.Fatalf("expected nested assignment k%d to succeed", i)
		}
		if gotPtr := reflect.ValueOf(declared["user"].children).Pointer(); gotPtr != ownedPtr {
			t.Fatalf("subsequent write k%d unexpectedly cloned component-owned children map", i)
		}
	}
	if len(declared["user"].children) != 257 {
		t.Fatalf("got %d children, want 257", len(declared["user"].children))
	}
}
