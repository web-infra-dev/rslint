// cspell:disable — test cases deliberately contain casing-typo identifiers
// (e.g. `proptypes`, `getderivedstatefromprops`) that this rule flags.
package no_typos

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoTyposExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoTyposRule, []rule_tester.ValidTestCase{
		// Non-component function with static-property-like assignment is ignored.
		{Code: `
			function helper() { return 1; }
			helper.PropTypes = {};
			helper.DefaultProps = {};
		`, Tsx: true},
		// Valid exact casing on component class lifecycle methods and static properties.
		{Code: `
			class App extends React.Component {
				static propTypes = {};
				static defaultProps = {};
				static contextTypes = {};
				static childContextTypes = {};
				static getDerivedStateFromProps() { return null; }
				componentDidMount() {}
				render() { return <div />; }
			}
		`, Tsx: true},
		// Unrelated methods on a component class do not false-positive.
		{Code: `
			class App extends React.Component {
				handleClick() {}
				getData() {}
				render() { return <div />; }
			}
		`, Tsx: true},
		// Non-JSX function inside a `declare class` decorator containing '<' is not treated as a component.
		{Code: `declare function preview(value: unknown): (...args: unknown[]) => void;
@preview(() => {
  const helper = (a: number, b: number) => a < b;
  helper.PropTypes = {};
  return helper;
})
declare class Button {}`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		// Arrow function component inside a `declare class` decorator where file-level SubtreeContainsJsx is clear.
		{
			Code: `declare function preview(value: unknown): (...args: unknown[]) => void;
@preview(() => {
  const Label = () => <>OK</>;
  Label.PropTypes = {};
  return Label;
})
declare class Button {}`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoStaticClassProp", Line: 4, Column: 9}},
		},
		// Function declaration component inside a `declare class` decorator where file-level SubtreeContainsJsx is clear.
		{
			Code: `declare function preview(value: unknown): (...args: unknown[]) => void;
@preview(() => {
  function Label() {
    return <>OK</>;
  }
  Label.PropTypes = {};
  return Label;
})
declare class Button {}`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoStaticClassProp", Line: 6, Column: 9}},
		},
		// Lazy componentsByName detects function, arrow, and class components on static property assignments.
		{
			Code:   "function FnComp() { return <div />; }\nFnComp.PropTypes = {};",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoStaticClassProp", Line: 2, Column: 8}},
		},
		{
			Code:   "const ArrowComp = () => <span />;\nArrowComp.ChildContextTypes = {};",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoStaticClassProp", Line: 2, Column: 11}},
		},
		// Hoisted import after component propTypes assignment still validates PropTypes.* members.
		{
			Code:   "function FnComp() { return <div />; }\nFnComp.propTypes = { x: PropTypes.String };\nimport PropTypes from 'prop-types';",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoPropType", Line: 2, Column: 35}},
		},
		// Non-static getDerivedStateFromProps with exact casing reports only staticLifecycleMethod.
		{
			Code:   "class App extends React.Component {\n  getDerivedStateFromProps() { return null; }\n}",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "staticLifecycleMethod", Line: 2, Column: 3}},
		},
		// Non-static mis-cased GetDerivedStateFromProps reports both staticLifecycleMethod and typoLifecycleMethod.
		{
			Code: "class App extends React.Component {\n  GetDerivedStateFromProps() { return null; }\n}",
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "staticLifecycleMethod", Line: 2, Column: 3},
				{MessageId: "typoLifecycleMethod", Line: 2, Column: 3},
			},
		},
		// Static mis-cased getderivedstatefromprops reports only typoLifecycleMethod.
		{
			Code:   "class App extends React.Component {\n  static getderivedstatefromprops() { return null; }\n}",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoLifecycleMethod", Line: 2, Column: 3}},
		},
		// Ambient module block import without binding still reports noReactBinding.
		{
			Code:   "declare module 'virtual' {\n  import 'react';\n}",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noReactBinding", Line: 2, Column: 3}},
		},
		// Dotted namespace imports without binding still report noReactBinding.
		{
			Code:   "declare namespace A.B {\n  import 'react';\n}",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noReactBinding", Line: 2, Column: 3}},
		},
		// Dotted namespace PropTypes import still validates PropTypes.* members.
		{
			Code:   "declare namespace A.B {\n  import PropTypes from 'prop-types';\n}\nclass C extends React.Component {\n  static propTypes = { x: PropTypes.String };\n}",
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typoPropType", Line: 5, Column: 37}},
		},
	})
}
