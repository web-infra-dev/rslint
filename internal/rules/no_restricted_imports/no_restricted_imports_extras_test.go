package no_restricted_imports

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func patternsOption(patterns ...interface{}) []interface{} {
	return []interface{}{map[string]interface{}{"patterns": patterns}}
}

func groupOption(group ...interface{}) []interface{} {
	return patternsOption(map[string]interface{}{"group": group})
}

// Rslint-specific regressions for gitignore-style patterns, which ESLint
// matches with the npm package ignore. Expectations are checked against ESLint
// v10.16.0 (`ignore` 5.3.2).
func TestNoRestrictedImportsExtras(t *testing.T) {
	patternsError := []rule_tester.InvalidTestCaseError{{MessageId: "patterns", Line: 1, Column: 1}}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoRestrictedImportsRule,
		[]rule_tester.ValidTestCase{
			// --- Trailing "/**" matches entries inside a directory, not the directory itself ---
			{Code: `import x from 'shared/lib';`, Options: patternsOption("shared/lib/**")},
			{Code: `import x from 'a/b';`, Options: groupOption("a/**/b/**")},

			// --- Trailing "/" matches directories only ---
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/lib/**/")},
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/*/", "!shared/lib/**")},
			{Code: `import x from 'lib';`, Options: patternsOption("lib/")},

			// --- An import path ending in "/" is the directory itself ---
			{Code: `import x from 'shared/';`, Options: patternsOption("shared/*")},

			// --- Separators in the import source are kept as written ---
			{Code: `import x from '/';`, Options: groupOption("/*")},
			{Code: `import x from 'shared/lib//';`, Options: groupOption("shared/lib/*")},

			// --- A negation re-includes a directory that is not inside an excluded one ---
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/*", "!shared/lib")},
		},
		[]rule_tester.InvalidTestCase{
			// --- Trailing "/**" matches entries inside a directory ---
			{Code: `import x from 'shared/lib/internal';`, Options: patternsOption("shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'shared/lib/a/b';`, Options: groupOption("shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'a/b/c';`, Options: groupOption("a/**/b/**"), Errors: patternsError},
			{Code: `import x from 'foo';`, Options: patternsOption("**"), Errors: patternsError},

			// --- Trailing "/" matches directories and everything inside them ---
			{Code: `import x from 'shared/lib/';`, Options: groupOption("shared/lib/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib/x';`, Options: groupOption("shared/lib/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib/';`, Options: groupOption("shared/*/", "!shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'lib/x';`, Options: patternsOption("lib/"), Errors: patternsError},
			{Code: `import x from 'a/lib/';`, Options: patternsOption("lib/"), Errors: patternsError},

			// --- "*" and "**" also match empty: zero characters, zero directories ---
			{Code: `import x from 'shared/lib/internal';`, Options: groupOption("shared/lib*/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/**/**/"), Errors: patternsError},

			// --- The root directory of an absolute import is a parent directory ---
			{Code: `import x from '/index.js';`, Options: patternsOption("**/"), Errors: patternsError},

			// --- Separators in the import source are kept as written ---
			{Code: `import x from '/';`, Options: groupOption("**"), Errors: patternsError},
			{Code: `import x from 'shared/lib//';`, Options: groupOption("shared/lib/**"), Errors: patternsError},

			// --- A negation cannot re-include a path inside an excluded directory ---
			{Code: `import x from 'foo/bar';`, Options: groupOption("foo", "!foo/bar"), Errors: patternsError},
			{Code: `import x from 'shared/lib/x';`, Options: groupOption("shared/*/", "!shared/lib/**"), Errors: patternsError},
		},
	)
}
