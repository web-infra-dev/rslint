package no_useless_re_export_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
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

				// Named re-export from another module triggers evaluation-phase ordering in JS.
				{FileName: "test.js", Code: `export {value} from "first"; export {other} from "second"; export * from "first";`},

				// Duplicate import attribute keys are invalid and never matched (including surrogate pairs split across a line continuation).
				{FileName: "test.js", Code: `export * from './foo.js' with {mode: 'a', mode: 'b'}; export {foo} from './foo.js' with {mode: 'a', mode: 'b'};`},
				{FileName: "test.js", Code: "export * from './m' with {'🚀': 'a', '\\ud83d\\\n\\ude80': 'b'}; export {x} from './m' with {'🚀': 'a', '\\ud83d\\\n\\ude80': 'b'};"},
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
				// Non-adjacent `export { type Foo }` is reported when only `export type *` exists.
				{
					FileName: "index.ts",
					Code:     `export type * from './foo.js'; console.log('x'); export {type Foo} from './foo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 58, 1, 66)},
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
				// Empty `with {}` matches omitted attributes (in either direction); escaped module specifier matches decoded value.
				{
					FileName: "test.js",
					Code:     `export * from './foo.js' with {}; export {foo} from './\u0066oo.js';`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 43, 1, 46)},
				},
				// Surrogate-pair escapes in module specifiers and import attributes (both on one line and split across a line continuation).
				{
					FileName: "test.js",
					Code:     "export * from './🚀.js';\nexport {x} from './\\ud83d\\ude80.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 10)},
				},
				{
					FileName: "test.js",
					Code:     "export * from './🚀.js';\nexport {x} from './\\ud83d\\\n\\ude80.js';",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 10)},
				},
				{
					FileName: "test.js",
					Code:     "export * from './m' with { mode: '🚀' };\nexport {x} from './m' with { mode: '\\ud83d\\ude80' };",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 10)},
				},
				{
					FileName: "test.js",
					Code:     "export * from './m' with { mode: '🚀' };\nexport {x} from './m' with { mode: '\\ud83d\\\n\\ude80' };",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 10)},
				},
				{
					FileName: "test.js",
					Code:     "export * from './m' with { '🚀': '1' };\nexport {x} from './m' with { '\\ud83d\\\n\\ude80': '1' };",
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(2, 9, 2, 10)},
				},
				{
					FileName: "test.js",
					Code:     `export * from './foo.js'; export {foo} from './foo.js' with {};`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 35, 1, 38)},
				},
				// Second named re-export after an intervening dependency is still reported while the first stays protected.
				{
					FileName: "test.js",
					Code:     `export {a} from "first"; import "second"; export {b} from "first"; export * from "first";`,
					Errors:   []rule_tester.InvalidTestCaseError{redundantError(1, 51, 1, 52)},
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
				// Shorthand ambient module and distinct wildcards inside one `declare module`.
				{
					FileName: "types.d.ts",
					Code: `declare module 'empty';
declare module 'a' {
  export * from './foo.js';
  export * from './bar.js';
  export {foo} from './foo.js';
}`,
				},
				// Merged `declare module` blocks with the same name share wildcard disambiguation.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
  export {shared} from './foo.js';
}
declare module 'a' {
  export * from './bar.js';
}`,
				},
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './bar.js';
}
declare module "\u0061" {
  export * from './foo.js';
  export {shared} from './foo.js';
}`,
				},
				{
					FileName: "types.d.ts",
					Code:     "declare module '🚀' {\n  export * from './foo.js';\n  export {shared} from './foo.js';\n}\ndeclare module '\\ud83d\\\n\\ude80' {\n  export * from './bar.js';\n}",
				},
				// Value re-export in a second merged `declare module` block is not adjacent to the first block's wildcard.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
}
declare module 'a' {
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
				// Type-only re-export in a merged `declare module` block covered by the same module's sole wildcard.
				{
					FileName: "types.d.ts",
					Code: `declare module 'a' {
  export * from './foo.js';
}
declare module 'a' {
  export type {Foo} from './foo.js';
}`,
					Errors: []rule_tester.InvalidTestCaseError{redundantError(5, 16, 5, 19)},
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

	type wantDiagnostic struct {
		line, col, endLine, endCol int
	}

	cases := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		code       string
		want       []wantDiagnostic
	}{
		{
			name:       "recovered import type skipped in JS evaluation order",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export {value} from "first"; import type {Options} from "types"; export * from "first";`,
			want:       []wantDiagnostic{{line: 1, col: 9, endLine: 1, endCol: 14}},
		},
		{
			name:       "legacy assert not matched against assert",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.json' assert {type: 'json'}; export {foo} from './foo.json' assert {type: 'json'};`,
		},
		{
			name:       "legacy assert not matched against with",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.json' assert {type: 'json'}; export {foo} from './foo.json' with {type: 'json'};`,
		},
		{
			name:       "template literal import attribute value rejected",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       "export * from './foo.js' with {type: `json`}; export {foo} from './foo.js' with {type: 'json'};",
		},
		{
			name:       "malformed with clause does not match omitted attributes",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.js' with; export {foo} from './foo.js';`,
		},
		{
			name:       "non-string module specifier recovered safely",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from 123; export {foo} from 123;`,
		},
		{
			name:       "incomplete second wildcard suppresses reports",
			fileName:   "/index.ts",
			scriptKind: core.ScriptKindTS,
			code:       `export * from './foo.js'; export * from ; export {foo} from './foo.js';`,
		},
		{
			name:       "leading non-string wildcard suppresses reports",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from 123; export * from './foo.js'; export {foo} from './foo.js';`,
		},
		{
			name:       "missing export specifier identifier ignored",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			code:       `export * from './foo.js'; export {,} from './foo.js';`,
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

			var got []rule.RuleDiagnostic
			ctx := rule.RuleContext{
				SourceFile: sf,
			}.WithDiagnosticConsumer(
				no_useless_re_export.NoUselessReExportRule.Name,
				rule.SeverityError,
				rule.DiagnosticConsumer{
					Report: func(d rule.RuleDiagnostic) {
						got = append(got, d)
					},
				},
			)
			no_useless_re_export.NoUselessReExportRule.Run(ctx, nil)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d diagnostics, want %d", len(got), len(tc.want))
			}
			for i, want := range tc.want {
				d := got[i]
				if d.Message.Id != "no-useless-re-export" {
					t.Errorf("diagnostic %d messageId = %q, want %q", i, d.Message.Id, "no-useless-re-export")
				}
				const wantDesc = "This export is redundant because the same module is already exported with `export *`."
				if d.Message.Description != wantDesc {
					t.Errorf("diagnostic %d message = %q, want %q", i, d.Message.Description, wantDesc)
				}
				startLine, startChar := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, d.Range.Pos())
				endLine, endChar := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, d.Range.End())
				if startLine+1 != want.line || int(startChar)+1 != want.col || endLine+1 != want.endLine || int(endChar)+1 != want.endCol {
					t.Errorf("diagnostic %d range = %d:%d-%d:%d, want %d:%d-%d:%d",
						i, startLine+1, int(startChar)+1, endLine+1, int(endChar)+1,
						want.line, want.col, want.endLine, want.endCol)
				}
			}
		})
	}
}
