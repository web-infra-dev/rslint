package no_unused_vars

import (
	"testing"

	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnusedVarsParserOptionsJSXPragma(t *testing.T) {
	preactLangOpts := rslintconfig.ExtractLanguageOptions(&rslintconfig.LanguageOptions{
		Raw: map[string]any{
			"parserOptions": map[string]any{
				"jsxPragma":       "h",
				"jsxFragmentName": "Fragment",
			},
		},
	})
	autoLangOpts := rslintconfig.ExtractLanguageOptions(&rslintconfig.LanguageOptions{
		Raw: map[string]any{
			"parserOptions": map[string]any{
				"jsxPragma": nil,
			},
		},
	})

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `import { h, Fragment } from 'preact';
export function App() {
  return <><div>Hello Preact</div></>;
}
`,
				Tsx:             true,
				LanguageOptions: preactLangOpts,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const React = 1;
export function App() {
  return <div>Hello</div>;
}
`,
				Tsx:             true,
				LanguageOptions: preactLangOpts,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar"},
				},
			},
			{
				Code: `const React = 1;
export function App() {
  return <div>Hello</div>;
}
`,
				Tsx:             true,
				LanguageOptions: autoLangOpts,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar"},
				},
			},
		},
	)
}
