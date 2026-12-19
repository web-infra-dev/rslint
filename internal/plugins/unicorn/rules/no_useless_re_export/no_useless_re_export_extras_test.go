package no_useless_re_export_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_useless_re_export"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUselessReExportExtras(t *testing.T) {
	targetRule := &no_useless_re_export.NoUselessReExportRule

	t.Run("TypeOnlyAndSpecifiers", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, targetRule,
			[]rule_tester.ValidTestCase{
				// String literal default export and aliased string literal re-exports.
				{FileName: "test.js", Code: `export * from './foo.js'; export {'default'} from './foo.js';`},
				{FileName: "test.js", Code: `export * from './foo.js'; export {'\u0064efault'} from './foo.js';`},
				{FileName: "test.js", Code: `export * from './foo.js'; export {\u0064efault} from './foo.js';`},
				{FileName: "test.js", Code: `export * from './foo.js'; export {'foo' as 'foo'} from './foo.js';`},
				{FileName: "test.js", Code: `export * from './foo.js'; export {'foo' as foo} from './foo.js';`},
				{FileName: "test.js", Code: `export * from './foo.js'; export {foo as 'foo'} from './foo.js';`},

				// Type-only default, aliased type-only, and value export named `type` under `export type *`.
				{FileName: "index.ts", Code: `export type * from './foo.js'; export type {default} from './foo.js';`},
				{FileName: "index.ts", Code: `export type * from './foo.js'; export {type default} from './foo.js';`},
				{FileName: "index.ts", Code: `export type * from './foo.js'; export {type Foo as Foo} from './foo.js';`},
				{FileName: "index.ts", Code: `export type * from './foo.js'; export {type} from './foo.js';`},

				// Distinct wildcards across type and value wildcards.
				{FileName: "index.ts", Code: `export type * from './foo.js'; export * from './bar.js'; export type {Foo} from './foo.js';`},

				// Value declaration with inline type specifier is not adjacent to value wildcard in TS.
				{FileName: "index.ts", Code: `export * from './foo.js'; console.log('x'); export {type Foo} from './foo.js';`},

				// Adjacent to `export type *` does not satisfy value-wildcard adjacency in TS.
				{FileName: "index.ts", Code: `export type * from './foo.js'; export {value} from './foo.js'; console.log('x'); export * from './foo.js';`},

				// Non-adjacent value re-exports in TS, including separated by import type or empty statement.
				{FileName: "index.ts", Code: `export {value} from "first"; import type {Options} from "types"; export * from "first";`},
				{FileName: "index.ts", Code: `export * from "first"; ; export {value} from "first";`},
				{FileName: "index.tsx", Code: `export {value} from "first"; console.log('x'); export * from "first";`},

				// Deferred/source import of the same module does not satisfy evaluation-phase ordering.
				{FileName: "test.js", Code: `import defer * as ns from "first"; export {value} from "first"; import "second"; export * from "first";`},
				{FileName: "test.js", Code: `import source mod from "first"; export {value} from "first"; import "second"; export * from "first";`},

				// Duplicate import attribute keys are invalid and never matched.
				{FileName: "test.js", Code: `export * from './foo.js' with {mode: 'a', mode: 'b'}; export {foo} from './foo.js' with {mode: 'a', mode: 'b'};`},
			},
			[]rule_tester.InvalidTestCase{
				// Inline `type` specifier covered by `export type *` and by `export *`.
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; export {type Foo} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 40, 1, 48)},
				},
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; export {foo, type Bar} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 45, 1, 53)},
				},
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; export type {Foo} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 45, 1, 48)},
				},
				{
					FileName: "index.ts",
					Code:     `export * from './foo.js'; export {type Foo} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 35, 1, 43)},
				},
				// `export type { ... }` does not require adjacency even when a value wildcard exists in TS.
				{
					FileName: "index.ts",
					Code:     `export * from './foo.js'; console.log('x'); export type {Foo} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 58, 1, 61)},
				},
				// Both `export type *` and `export *` for the same module, with value export adjacent to `export *`.
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; export {value} from './foo.js'; export * from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 40, 1, 45)},
				},
				// Comments between statements do not break TS adjacency.
				{
					FileName: "index.ts",
					Code:     "export * from './foo.js'; /* comment */ export {value} from './foo.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 49, 1, 54)},
				},
				// `type` and `as` as export names.
				{
					FileName: "index.ts",
					Code:     `export * from './foo.js'; export {type} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 35, 1, 39)},
				},
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; export {type as} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 40, 1, 47)},
				},
				// Multiple specifiers in one declaration (only redundant unaliased non-default reported).
				{
					FileName: "test.js",
					Code:     `export * from './foo.js'; export {a, b as c, default, 'd-e', ''} from './foo.js';`,
					Errors: []rule_tester.InvalidTestCaseError{
						redundantError(1, 35, 1, 36),
						redundantError(1, 55, 1, 60),
						redundantError(1, 62, 1, 64),
					},
				},
				// UTF-16 column range with surrogate pair string export name.
				{
					FileName: "test.js",
					Code:     `export * from './foo.js'; export {'🚀', bar} from './foo.js';`,
					Errors: []rule_tester.InvalidTestCaseError{
						redundantError(1, 35, 1, 39),
						redundantError(1, 41, 1, 44),
					},
				},
				// Empty `with {}` matches omitted attributes; escaped module specifier matches decoded value.
				{
					FileName: "test.js",
					Code:     `export * from './foo.js' with {}; export {foo} from './\u0066oo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 43, 1, 46)},
				},
				// Empty string module specifier.
				{
					FileName: "test.js",
					Code:     `export * from ""; export {foo} from "";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 27, 1, 30)},
				},
				// `export {} from` and `export * as` already establish module evaluation order in JS.
				{
					FileName: "test.js",
					Code:     `export {} from "first"; export {value} from "first"; import "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 33, 1, 38)},
				},
				{
					FileName: "test.js",
					Code:     `export * as ns from "first"; export {value} from "first"; import "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 38, 1, 43)},
				},
				// `import source` does not trigger evaluation order sensitivity in JS.
				{
					FileName: "test.js",
					Code:     `export {value} from "first"; import source mod from "second"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 9, 1, 14)},
				},
				// Second declaration in TS is skipped while first adjacent one is reported.
				{
					FileName: "index.ts",
					Code:     `export * from "first"; export {a} from "first"; export {b} from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 32, 1, 33)},
				},
				// Same file in JS reports both.
				{
					FileName: "test.js",
					Code:     `export * from "first"; export {a} from "first"; export {b} from "first";`,
					Errors: []rule_tester.InvalidTestCaseError{
						redundantError(1, 32, 1, 33),
						redundantError(1, 57, 1, 58),
					},
				},
				// `export * as ns` from another module is not a bare wildcard.
				{
					FileName: "test.js",
					Code:     `export * as ns from "other"; export * from "first"; export {value} from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 61, 1, 66)},
				},
			},
		)
	})

	t.Run("AmbientModules", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, targetRule,
			[]rule_tester.ValidTestCase{
				// Wildcard in one `declare module` does not affect another `declare module` or top level.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
}
declare module 'b' {
  export type {Foo} from './foo.js';
}`,
				},
				{
					FileName: "types.d.ts",
					Code: `export * from './foo.js';
declare module 'b' {
  export type {Foo} from './foo.js';
}`,
				},
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
}
export type {Foo} from './foo.js';`,
				},
				// Non-adjacent value re-export inside `declare module`.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
  export const bar: number;
  export {foo} from './foo.js';
}`,
				},
			},
			[]rule_tester.InvalidTestCase{
				// Redundant re-export inside a single `declare module`.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
  export {foo} from './foo.js';
}`,
					Errors: []rule_tester.InvalidTestCaseError{redundantError(3, 11, 3, 14)},
				},
				// Wildcard in an unrelated `declare module` does not suppress another module block.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
  export {foo} from './foo.js';
}
declare module 'b' {
  export * from './bar.js';
}`,
					Errors: []rule_tester.InvalidTestCaseError{redundantError(3, 11, 3, 14)},
				},
				// Distinct top-level wildcards do not prevent checking a nested `declare module`.
				{
					FileName: "types.d.ts",
					Code: `export * from './a.js';
export * from './b.js';
declare module 'nested' {
  export * from './c.js';
  export {c} from './c.js';
}`,
					Errors: []rule_tester.InvalidTestCaseError{redundantError(5, 11, 5, 12)},
				},
				// Diagnostics stay in source order across top-level and `declare module`.
				{
					FileName: "types.d.ts",
					Code: `export * from './a.js';
export {a} from './a.js';
declare module 'nested' {
  export * from './c.js';
  export {c} from './c.js';
}`,
					Errors: []rule_tester.InvalidTestCaseError{
						redundantError(2, 9, 2, 10),
						redundantError(5, 11, 5, 12),
					},
				},
			},
		)
	})
}

func TestNoUselessReExportRecoveredSyntax(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		code       string
		wantCount  int
	}{
		{
			name:       "recovered import type skipped in JS evaluation order",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export {value} from "first"; import type {Options} from "types"; export * from "first";`,
			wantCount:  1,
		},
		{
			name:       "legacy assert not matched against assert",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.json' assert {type: 'json'}; export {foo} from './foo.json' assert {type: 'json'};`,
			wantCount:  0,
		},
		{
			name:       "legacy assert not matched against with",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.json' assert {type: 'json'}; export {foo} from './foo.json' with {type: 'json'};`,
			wantCount:  0,
		},
		{
			name:       "non-string module specifier recovered safely",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from 123; export {foo} from 123;`,
			wantCount:  0,
		},
		{
			name:       "missing export specifier identifier ignored",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.js'; export {,} from './foo.js';`,
			wantCount:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			filePath, ok := tspath.TryRootedFilePathFromAbsolute(tc.fileName)
			if !ok {
				t.Fatalf("invalid test file path: %q", tc.fileName)
			}
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: filePath,
				PathKey:  tspath.PathKey(filePath),
			}, tc.code, tc.scriptKind)

			var got int
			ctx := rule.RuleContext{
				SourceFile: sf,
			}.WithDiagnosticConsumer(
				no_useless_re_export.NoUselessReExportRule.Name,
				rule.SeverityError,
				rule.DiagnosticConsumer{
					Report: func(_ rule.RuleDiagnostic) {
						got++
					},
				},
			)
			no_useless_re_export.NoUselessReExportRule.Run(ctx, nil)
			if got != tc.wantCount {
				t.Fatalf("got %d diagnostics, want %d", got, tc.wantCount)
			}
		})
	}
}
