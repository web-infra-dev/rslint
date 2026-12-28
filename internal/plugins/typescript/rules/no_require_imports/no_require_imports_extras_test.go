// cspell:ignore equire
package no_require_imports

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoRequireImportsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRequireImportsRule, []rule_tester.ValidTestCase{
		// Clean ESM file without any require mention.
		{Code: `
import { foo } from './foo';
export function run(x: number) {
  return foo(x) + String(x);
}
`},
		// Unicode-escaped shadowed require remains allowed.
		{Code: `
const r\u0065quire = (id: string) => id;
\u0072equire('local');
`},
		// Unicode-escaped require with allow pattern.
		{
			Code:    `const pkg = \u0072equire('./package.json');`,
			Options: map[string]any{"allow": []any{"/package\\.json$"}},
		},
	}, []rule_tester.InvalidTestCase{
		// Unicode-escaped require must NOT be skipped by SourceFileMayHaveIdentifier pre-filter.
		{
			Code:   `const mod = \u0072equire('foo');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noRequireImports", Line: 1, Column: 13}},
		},
		{
			Code:   `const mod = r\u{65}quire('bar');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noRequireImports", Line: 1, Column: 13}},
		},
	})
}
