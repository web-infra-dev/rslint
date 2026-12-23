// This file contains rslint-specific edge-shape, regression, and branch
// lock-in cases. The upstream mirror is in no_arrow_function_lifecycle_upstream_test.go.
package no_arrow_function_lifecycle

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const upstreamLifecycleMessage = " is a React lifecycle method, and should not be an arrow function or in a class field. Use an instance method instead."

func TestNoArrowFunctionLifecycleRuleExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// ---- Dimension 1: class expression ----
		{Code: "const Hello = class extends React.Component { render() { return null; } };", Tsx: true},
		// ---- Dimension 1: async arrow and empty class body ----
		{Code: "class Hello extends React.Component { handle = async () => {}; }", Tsx: true},
		{Code: "class Hello extends React.Component {}", Tsx: true},
		// ---- Dimension 1: type-only field has no initializer ----
		{Code: "class Hello extends React.Component { onChange: () => void; }", Tsx: true},
		// ---- Dimension 2: non-React nested class must not be treated as a component ----
		{Code: "class Outer extends React.Component { render() { return class Inner { render = () => null; }; } }", Tsx: true},
		// ---- Dimension 2: an unrelated class remains outside the component set ----
		{Code: "class Hello { render = () => null; }", Tsx: true},
		// ---- Dimension 2: parenthesized class heritage is transparent ----
		{Code: "class Hello extends (React.Component) { render() { return null; } }", Tsx: true},
		// ---- Dimension 2: configured pragma and createClass names ----
		{Code: "class Hello extends React.Component { render = () => null; }", Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"pragma": "Preact"}}},
		{Code: "const Hello = createReactClass({ render: () => null });", Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"createClass": "makeClass"}}},
		// ---- Dimension 4: string and computed keys are not `key.name` ----
		{Code: "class Hello extends React.Component { ['render'] = () => null; }", Tsx: true},
		{Code: "var Hello = createReactClass({ ['render']: () => null });", Tsx: true},
		{Code: "var Hello = createReactClass({ [name]: () => null });", Tsx: true},
		// ---- Dimension 4: spread members do not mask sibling properties ----
		{Code: "var Hello = createReactClass({ ...defaults, render() { return null; } });", Tsx: true},
		// ---- Dimension 4: overload-like / body-absent members are ignored ----
		{Code: "abstract class Hello extends React.Component { abstract render(): unknown; }", Tsx: true},
		// ---- Branch lock-in: a non-createReactClass object is not a component ----
		{Code: "const options = { render: () => null };", Tsx: true},
		// ---- Branch lock-in: object method values are not arrow functions ----
		{Code: "var Hello = createReactClass({ render() { return null; } });", Tsx: true},
		// ---- Regression: TypeScript field without an initializer ----
		{Code: "import * as React from 'react'; class ParameterEditor extends React.Component { onChange: () => void; render() { return null; } }", Tsx: true},
	}

	invalid := []rule_tester.InvalidTestCase{
		// ---- Dimension 3: expression body ----
		{
			Code:   "class Hello extends React.Component { render = (() => <div />) }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render() { return <div />; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage, Line: 1, Column: 39, EndLine: 1, EndColumn: 63}},
		},
		// ---- Regression: parenthesized object expression body ----
		{
			Code:   "export default class Root extends Component {\n  getInitialState = () => ({\n    errorImporting: null,\n    file: null,\n  });\n}",
			Tsx:    true,
			Output: []string{"export default class Root extends Component {\n  getInitialState() { return {\n    errorImporting: null,\n    file: null,\n  }; }\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "getInitialState" + upstreamLifecycleMessage}},
		},
		// ---- Dimension 4: private identifier names behave like ESTree names ----
		{
			Code:   "class Hello extends React.Component { #render = () => null; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { #render() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { [render] = () => null; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { [render]() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "createReactClass({ [render]: () => null });",
			Tsx:    true,
			Output: []string{"createReactClass({ [render]: function() { return null; } });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		// ---- Branch lock-in: static members use the separate static lifecycle list ----
		{
			Code:   "class Hello extends React.Component { static getDerivedStateFromProps = () => null; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { static getDerivedStateFromProps() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "getDerivedStateFromProps" + upstreamLifecycleMessage, Line: 1, Column: 39, EndLine: 1, EndColumn: 84}},
		},
		{
			Code:   "class Hello extends React.Component { static [getDerivedStateFromProps] = () => null; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { static [getDerivedStateFromProps]() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "getDerivedStateFromProps" + upstreamLifecycleMessage}},
		},
		{
			Code:   "createReactClass(factory(), { render: () => null });",
			Tsx:    true,
			Output: []string{"createReactClass(factory(), { render: function() { return null; } });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { render = (value = 1, ...rest) => value; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render(value = 1, ...rest) { return value; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "var Hello = createReactClass({ render: ({ value }, [item]) => value });",
			Tsx:    true,
			Output: []string{"var Hello = createReactClass({ render: function({ value }, [item]) { return value; } });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "/* @jsx Preact.h */ class Hello extends Preact.Component { render = () => null; }",
			Tsx:    true,
			Output: []string{"/* @jsx Preact.h */ class Hello extends Preact.Component { render() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "/** @extends React.Component */ class Hello { render = () => null; }",
			Tsx:    true,
			Output: []string{"/** @extends React.Component */ class Hello { render() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "/** @augments React.PureComponent */ class Hello { render = () => null; }",
			Tsx:    true,
			Output: []string{"/** @augments React.PureComponent */ class Hello { render() { return null; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code: "/** @extends {React.Component} */ class Hello { render = () => null; }",
			Tsx:  true,
		},
		{Code: "/** @extends {React.Component<Props>} */ class Hello { render = () => null; }", Tsx: true},
		{Code: "/** @extends React.Component */ /** other */ class Hello { render = () => null; }", Tsx: true},
		{
			Code:   "class Hello extends React.Component { componentDidMount = async () => { await connect(); } }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { async componentDidMount() { await connect(); } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "componentDidMount" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { render = <T,>(x: T): T => x }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render<T,>(x: T) { return x; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { readonly render = () => null; }",
			Tsx:    true,
			Output: []string{},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { accessor render = () => null; }",
			Tsx:    true,
			Output: []string{},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "new createReactClass({ render: () => null });",
			Tsx:    true,
			Output: []string{"new createReactClass({ render: function() { return null; } });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { render = () => /*keep*/ {} }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render() {} }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		// ---- P0-29 regressions: single-line & multi-line comments around expression bodies ----
		{
			Code:   "class Hello extends React.Component {\n  render = () =>\n    // comment\n    <div />;\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { // comment\nreturn <div />; }\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component {\n  render = () => <div /> // comment\n  ;\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { return <div />; // comment\n}\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Field without a trailing semicolon and a trailing `//` comment
			// leaves the comment outside `}` so directives like
			// `// @ts-expect-error` stay attached to the following line.
			Code:   "class Card extends React.Component {\n  render = () => (null) // @ts-expect-error\n  label: string = 42\n}",
			Tsx:    true,
			Output: []string{"class Card extends React.Component {\n  render() { return null; } // @ts-expect-error\n  label: string = 42\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component {\n  render = () => <div /> // comment\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { return <div />; } // comment\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Both leading and trailing single-line comments, including multiple lines.
			Code:   "class Hello extends React.Component {\n  render = () =>\n    // line 1\n    // line 2\n    <div /> // trailing\n  ;\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { // line 1\n// line 2\nreturn <div />; // trailing\n}\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Multi-line block comment before expression body must not trigger ASI after `return`.
			Code:   "class Hello extends React.Component {\n  render = () =>\n    /* multi\n       line */\n    <div />;\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { /* multi\n       line */ return <div />; }\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Multi-line block comment after expression body.
			Code:   "class Hello extends React.Component {\n  render = () => <div /> /* multi\n    line */;\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { return <div />; /* multi\n    line */ }\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Parenthesized expression body with single-line comments inside parens.
			Code:   "class Hello extends React.Component {\n  render = () => (\n    // before\n    <div />\n    // after\n  );\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { // before\nreturn <div />; // after\n}\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// CRLF, CR, U+2028, and U+2029 line terminators are preserved.
			Code:   "class Hello extends React.Component {\r\n  render = () =>\r\n    // before\r\n    <div /> // after\r\n  ;\r\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\r\n  render() { // before\r\nreturn <div />; // after\r\n}\r\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component {\r  render = () =>\r    // before\r    <div /> // after\r  ;\r}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\r  render() { // before\rreturn <div />; // after\r}\r}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component {\u2028  render = () =>\u2028    // before\u2028    <div /> // after\u2028  ;\u2028}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\u2028  render() { // before\u2028return <div />; // after\u2028}\u2028}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component {\u2029  render = () =>\u2029    // before\u2029    <div /> // after\u2029  ;\u2029}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\u2029  render() { // before\u2029return <div />; // after\u2029}\u2029}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Object-literal expression body with trailing block comment must not eat following `}`.
			Code:   "class Hello extends React.Component { getInitialState = () => ({}) /* comment */}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { getInitialState() { return {}/* comment */; }}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "getInitialState" + upstreamLifecycleMessage}},
		},
		{
			// createReactClass property assignment with single-line comments.
			Code:   "var Hello = createReactClass({\n  render: () =>\n    // before\n    <div /> // after\n  ,\n  other: 1,\n});",
			Tsx:    true,
			Output: []string{"var Hello = createReactClass({\n  render: function() { // before\nreturn <div />; } // after\n  ,\n  other: 1,\n});"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Leading comment on a subsequent class member stays outside the fixed method.
			Code:   "class Hello extends React.Component {\n  render = () => <div />\n  // next method\n  componentDidMount() {}\n}",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component {\n  render() { return <div />; }\n  // next method\n  componentDidMount() {}\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		// ---- Parenthesized block-body arrow functions ----
		{
			Code:   "class Hello extends React.Component { render = (() => { return <div />; }); }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render() { return <div />; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { render = ((() => { return <div />; })) }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render() { return <div />; } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "class Hello extends React.Component { render = (() => { return <div />; }) /* keep */; }",
			Tsx:    true,
			Output: []string{"class Hello extends React.Component { render() { return <div />; } /* keep */; }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			// Comment between `}` and closing `)` suppresses autofix so comment is not deleted.
			Code:   "class Hello extends React.Component { render = (() => { return <div />; } /* keep */); }",
			Tsx:    true,
			Output: []string{},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
		{
			Code:   "var Hello = createReactClass({ render: (() => { return <div />; }) });",
			Tsx:    true,
			Output: []string{"var Hello = createReactClass({ render: function() { return <div />; } });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "lifecycle", Message: "render" + upstreamLifecycleMessage}},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoArrowFunctionLifecycleRule, valid, invalid)
}
