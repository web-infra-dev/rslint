package no_useless_re_export_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_useless_re_export"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func redundantError(line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: "no-useless-re-export",
		Message:   "This export is redundant because the same module is already exported with `export *`.",
		Line:      line,
		Column:    column,
		EndLine:   endLine,
		EndColumn: endColumn,
	}
}

// Inputs and expected results from eslint-plugin-unicorn v81.0.2.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-useless-re-export.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/snapshots/no-useless-re-export.js.snapshot
func TestNoUselessReExportUpstream(t *testing.T) {
	upstreamRule := &no_useless_re_export.NoUselessReExportRule

	t.Run("DependencyOrder", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, upstreamRule,
			[]rule_tester.ValidTestCase{
				{FileName: "test.js", Code: `export {value} from "first"; import "second"; export * from "first";`},
				{FileName: "test.js", Code: `export {value} from "first"; export * as other from "second"; export * from "first";`},
				{FileName: "test.js", Code: `export {value} from "first" with {mode: "strict"}; import "first" with {mode: "loose"}; export * from "first" with {mode: "strict"};`},
				{FileName: "index.cts", Code: `export {value} from "first"; import second = require("second"); export * from "first"; console.log(second);`},
				{FileName: "index.cts", Code: `export {value} from "first"; console.log("before the wildcard"); export * from "first";`},
				{FileName: "index.cts", Code: `export {type Options} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first";`},
				{FileName: "index.cts", Code: `import {Options} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first"; type Config = Options;`},
				{FileName: "index.cts", Code: `export {} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first";`},
				{FileName: "index.cts", Code: `import "first"; export {value} from "first"; console.log(module.exports.value); export * from "first";`},
				{FileName: "index.cts", Code: `export * from "first"; console.log(module.exports.value); export {value} from "first";`},
				{FileName: "index.cts", Code: `export {value} from "first"; type Options = string; export * from "first";`},
				{FileName: "index.mts", Code: `import {Options} from "first"; export {value} from "first"; import "second"; export * from "first"; type Config = Options;`},
				{FileName: "index.mts", Code: `export {value} from "first"; console.log("before the wildcard"); export * from "first";`},
			},
			[]rule_tester.InvalidTestCase{
				{
					FileName: "test.js",
					Code:     `export {value} from "first"; export {other} from "first"; import "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 38, 1, 43)},
				},
				{
					FileName: "test.js",
					Code:     `import "first"; export {other} from "first"; import "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 25, 1, 30)},
				},
				{
					FileName: "test.js",
					Code:     `export * from "first"; import "second"; export {other} from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 49, 1, 54)},
				},
				{
					// Upstream runs this case with the TS parser and ESLint's default `<input>`
					// filename (so `isTypeScriptFile("<input>")` is false). Real `.ts` files
					// require wildcard adjacency in both upstream and rslint, while `.js` files
					// reject `import type` with TS8006. Covered via recovered JS AST and `.ts`
					// adjacency tests in no_useless_re_export_extras_test.go.
					Skip:     true,
					FileName: "test.js",
					Code:     `export {value} from "first"; import type {Options} from "types"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 14)},
				},
				{
					FileName: "test.js",
					Code:     `export {value} from "first"; import defer * as namespace from "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 14)},
				},
				{
					FileName: "index.cts",
					Code:     `export {value} from "first"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 14)},
				},
				{
					FileName: "index.cts",
					Code:     `export * from "first"; export {value} from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 32, 1, 37)},
				},
				{
					FileName: "test.js",
					Code:     `export {value} from "first"; console.log("before the wildcard"); export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 14)},
				},
			},
		)
	})

	t.Run("ImportAttributes", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, upstreamRule,
			[]rule_tester.ValidTestCase{
				{FileName: "test.js", Code: `export * from "lib" with {mode: "strict"}; export {value} from "lib" with {mode: "loose"};`},
				{FileName: "test.js", Code: `export * from "lib" with {mode: "strict"}; export {value} from "lib";`},
			},
			[]rule_tester.InvalidTestCase{
				{
					FileName: "test.js",
					Code:     `export * from "lib" with {mode: "strict", format: "text"}; export {value} from "lib" with {format: "text", mode: "strict"};`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 68, 1, 73)},
				},
				{
					FileName: "test.js",
					Code:     `export * from "lib" with {mode: "strict"}; export {value} from "lib" with {"mode": 'strict'};`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 52, 1, 57)},
				},
				{
					FileName: "test.js",
					Code:     `export * from "lib" with {mode: "strict"}; export * from "lib" with {"mode": "strict"}; export {value} from "lib" with {mode: "strict"};`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 97, 1, 102)},
				},
				{
					FileName: "test.js",
					Code:     `export * from "lib" with {mode: "strict"}; export {value} from "lib" with {"\u006d` + `ode": "strict"};`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 52, 1, 57)},
				},
			},
		)
	})

	t.Run("Snapshots", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, upstreamRule,
			[]rule_tester.ValidTestCase{
				{FileName: "test.js", Code: "export {foo} from './foo.js';"},
				{FileName: "test.js", Code: "import {foo} from './foo.js';\nexport {foo};"},
				{FileName: "test.js", Code: "export * as namespace from './foo.js';"},
				{FileName: "test.js", Code: "import foo from './foo.js';\nexport {foo as default};"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport {foo as bar} from './foo.js';"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport {foo as foo} from './foo.js';"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport {default} from './foo.js';"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport const foo = 1;"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport * from './foo.js';"},
				{FileName: "test.js", Code: "import {foo} from './bar.js';\nexport * from './foo.js';\nexport {foo};"},
				{FileName: "test.js", Code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport {foo as bar};"},
				{FileName: "test.js", Code: "export * from './foo.js';\nexport * from './bar.js';\nexport {foo} from './foo.js';"},
				{FileName: "test.js", Code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport * from './bar.js';\nexport {foo};"},
				{FileName: "test.js", Code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport {foo};"},
				{FileName: "test.js", Code: "import {foo as bar} from './foo.js';\nexport * from './foo.js';\nexport {bar as foo};"},
				{FileName: "test.js", Code: "export * from './foo.json' with {type: 'json'};\nexport {foo} from './foo.json';"},
				{FileName: "index.ts", Code: "export type * from './foo.js';\nexport {foo} from './foo.js';"},
				{FileName: "index.ts", Code: "import type {Foo} from './foo.js';\nexport * from './foo.js';\nexport {type Foo};"},
			},
			[]rule_tester.InvalidTestCase{
				{
					FileName: "test.js",
					Code:     "export * from './foo.js';\nexport {foo} from './foo.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 12)},
				},
				{
					FileName: "test.js",
					Code:     "export {foo} from './foo.js';\nexport * from './foo.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 12)},
				},
				{
					FileName: "index.ts",
					Code:     "export * from './foo.js';\nexport type {Foo} from './foo.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 14, 2, 17)},
				},
				{
					FileName: "test.js",
					Code:     "export * from './foo.js';\nexport {'foo'} from './foo.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 14)},
				},
			},
		)
	})
}
