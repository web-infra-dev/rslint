package forbid_prop_types

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestForbidPropTypesGatingAndLazyScopeBindings(t *testing.T) {
	// Verify PropTypes.shape still reports when `propTypes` does not appear,
	// and lazy scopeBindings still resolves identifier-assigned propTypes.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &ForbidPropTypesRule, []rule_tester.ValidTestCase{
		{Code: `export const App = () => <div />;`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
				import PropTypes from 'prop-types';
				export const schema = PropTypes.shape({ x: PropTypes.any });
			`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "forbiddenPropType"}},
		},
		{
			Code: `
				import PropTypes from 'prop-types';
				const shared = { x: PropTypes.object };
				function Comp() { return <div />; }
				Comp.propTypes = shared;
			`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "forbiddenPropType"}},
		},
	})

	sfPlain := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/plain.tsx", PathKey: "/plain.tsx"}, `export const App = () => <div />;`, core.ScriptKindTSX)
	if listeners := ForbidPropTypesRule.Run(rule.RuleContext{SourceFile: sfPlain}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners when propTypes/shape are absent, got %d", len(listeners))
	}
	sfShapeOnly := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/shape.tsx", PathKey: "/shape.tsx"}, `PropTypes.shape({ x: PropTypes.any });`, core.ScriptKindTSX)
	if listeners := ForbidPropTypesRule.Run(rule.RuleContext{SourceFile: sfShapeOnly}, nil); listeners[ast.KindCallExpression] == nil || listeners[ast.KindObjectLiteralExpression] != nil {
		t.Fatal("expected only CallExpression + ImportDeclaration listeners when only `shape` is present")
	}
}
