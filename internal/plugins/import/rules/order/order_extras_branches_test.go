// TestOrderBranchCoverage covers configuration, diagnostic, and fixer behavior
// not isolated by the migrated suite, plus two real import-js user reports.
// It also exercises the minimatch options exposed through pathGroups using the
// native tsgo parser and resolver.
package order_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/order"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestOrderBranchCoverage(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&order.OrderRule,
		[]rule_tester.ValidTestCase{
			// Node resolves an empty external-module folder to the package root,
			// making a local path alias external just like `async`.
			{
				Code:     "import external from 'async';\nimport local from 'local-api';",
				TSConfig: "tsconfig.order-core-local.json",
				Options: map[string]any{
					"groups":      []any{"internal", "external"},
					"alphabetize": map[string]any{"order": "asc"},
				},
				Settings: map[string]any{"import/external-module-folders": []any{""}},
			},
			// ---- Real-user: #2683 type-group alphabetizing keeps parent before sibling ----
			{
				Code: "import type { CommandOptions } from '../lib/baseCommand';\n" +
					"import type { Options } from './openapi/validate';\n\n" +
					"import Command from '../lib/baseCommand';\n" +
					"import isHidden from '../lib/decorators/isHidden';\n\n" +
					"import OpenAPIValidateCommand from './openapi/validate';",
				Options: map[string]any{
					"alphabetize":             map[string]any{"order": "asc", "caseInsensitive": true},
					"groups":                  []any{"type", "builtin", "external", "internal", "parent", "sibling", "index", "object"},
					"newlines-between":        "always",
					"warnOnUnassignedImports": true,
				},
			},
			// Exported import-equals declarations do not participate in ordering.
			{Code: "export import sibling = require('./z');\nimport fs = require('fs');"},
			// Requires declared by an exported variable do not participate either;
			// tsgo represents `export` as a declaration modifier.
			{
				Code:    "export const sibling = require('./z');\nconst fs = require('fs');",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
			},
			// Empty named bindings have no import bindings and are ignored unless
			// warnOnUnassignedImports is enabled.
			{
				Code:    "import {} from './z';\nimport a from './a';",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
			},
			// A Node builtin remains builtin even when TypeScript paths maps the
			// exact specifier to a project file. The configured TypeScript resolver
			// checks Node builtins before attempting filesystem resolution.
			{
				Code:     "import builtin from 'buffer';\nimport external from 'async';",
				TSConfig: "tsconfig.order-core-local.json",
				Options:  map[string]any{"groups": []any{"builtin", "external", "internal"}},
			},
			// import/internal-regex retains the upstream precedence over builtins.
			{
				Code:     "import overridden from 'buffer';\nimport external from 'async';",
				TSConfig: "tsconfig.order-core-local.json",
				Options:  map[string]any{"groups": []any{"internal", "external", "builtin"}},
				Settings: map[string]any{"import/internal-regex": "^buffer$"},
			},
			// Non-exact builtin subpath specifiers remain resolution-sensitive.
			{
				Code:     "import local from 'fs/not-a-builtin';\nimport external from 'async';",
				TSConfig: "tsconfig.order-core-local.json",
				Options:  map[string]any{"groups": []any{"internal", "external", "builtin"}},
			},
			// Exact names in import/core-modules take precedence over TypeScript paths,
			// matching upstream eslint-plugin-import and import/no-nodejs-modules.
			{
				Code:     "import builtin from 'virtual';\n\nimport external from 'async';",
				TSConfig: "tsconfig.order-core-local.json",
				Options:  map[string]any{"groups": []any{"builtin", "external", "internal"}, "newlines-between": "always"},
				Settings: map[string]any{"import/core-modules": []any{"virtual"}},
			},
			// Subpath imports of configured core modules remain resolution-sensitive.
			{
				Code:     "import local from 'virtual/subpath';\n\nimport external from 'async';",
				TSConfig: "tsconfig.order-core-local.json",
				Options:  map[string]any{"groups": []any{"internal", "external", "builtin"}, "newlines-between": "always"},
				Settings: map[string]any{"import/core-modules": []any{"virtual"}},
			},
			// CommonJS export assignments are not sorted when alphabetize is ignored.
			{
				Code:    "exports.Z = 1;\nmodule.exports.A = 1;",
				Options: map[string]any{"named": map[string]any{"cjsExports": true}},
			},
			// Local `module` and `exports` bindings suppress CommonJS handling.
			{
				Code: "function f() {\n  const module = { exports: {} };\n  const exports = {};\n" +
					"  module.exports = { b, a };\n  exports.B = 1;\n  exports.A = 1;\n}",
				Options: map[string]any{
					"named":       map[string]any{"enabled": true, "cjsExports": true},
					"alphabetize": map[string]any{"order": "asc"},
				},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Removed stream internals are external; supported internals stay builtin.
			{
				Code:    "import http from '_http_agent';\nimport stream from '_stream_readable';",
				Options: map[string]any{"groups": []any{"external", "builtin"}},
				Output:  []string{"import stream from '_stream_readable';\nimport http from '_http_agent';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "order", Message: "`_stream_readable` import should occur before import of `_http_agent`", Line: 2, Column: 1,
				}},
			},
			// Duplicate display names gain aliases as diagnostics are produced;
			// later diagnostics sharing the first entry retain that disambiguation.
			{
				Code:    `import { A as E, A as D, A as C, A as B, A } from "./x";`,
				Options: map[string]any{"named": true, "alphabetize": map[string]any{"order": "asc"}},
				Output: []string{
					`import { A as D, A as E, A as C, A as B, A } from "./x";`,
					`import { A as C, A as D, A as E, A as B, A } from "./x";`,
					`import { A as B, A as C, A as D, A as E, A } from "./x";`,
					`import { A, A as B, A as C, A as D, A as E } from "./x";`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "order", Message: "`A as D` import should occur before import of `A as E`", Line: 1, Column: 18},
					{MessageId: "order", Message: "`A` import should occur before import of `A as E`", Line: 1, Column: 26},
					{MessageId: "order", Message: "`A` import should occur before import of `A as E`", Line: 1, Column: 34},
					{MessageId: "order", Message: "`A` import should occur before import of `A as E`", Line: 1, Column: 42},
				},
			},
			// uniqueItems is local to each JSON array. When a type appears once as
			// a scalar and again in a nested group, the later group rank wins.
			{
				Code: "import external from 'package-name';\n" +
					"import builtin from 'fs';",
				Options: map[string]any{
					"groups":      []any{"external", []any{"external", "builtin"}},
					"alphabetize": map[string]any{"order": "asc"},
				},
				Output: []string{"import builtin from 'fs';\n" +
					"import external from 'package-name';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// A user-configured core-module subpath is builtin only when resolution
			// fails, even when the written name otherwise looks relative.
			{
				Code: "import external from 'package-name';\n" +
					"import customBuiltin from '../definitely-missing-order-core';",
				Settings: map[string]any{"import/core-modules": []any{".."}},
				Output: []string{"import customBuiltin from '../definitely-missing-order-core';\n" +
					"import external from 'package-name';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// Named require destructuring accepts every JavaScript literal argument,
			// not just module-name strings.
			{
				Code:    "const { b, a } = require(1);",
				Options: map[string]any{"named": map[string]any{"require": true}, "alphabetize": map[string]any{"order": "asc"}},
				Output:  []string{"const { a, b } = require(1);"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 1, Column: 12}},
			},
			// An explicitly empty groups array is truthy in JavaScript and must not
			// fall back to the default groups. Omitted types still share a rank and
			// therefore participate in alphabetizing.
			{
				Code:    "import b from 'b';\nimport a from 'a';",
				Options: map[string]any{"groups": []any{}, "alphabetize": map[string]any{"order": "asc"}},
				Output:  []string{"import a from 'a';\nimport b from 'b';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// Optional require chains are not movable ordering candidates and remain
			// an autofix barrier in tsgo's direct optional-chain representation.
			{
				Code: "const sibling = require('./z');\n" +
					"const optional = require('middle').value?.();\n" +
					"const fs = require('fs');",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 3, Column: 12}},
			},
			// With warnings enabled an empty import participates in ordering, but
			// its zero specifiers still make it unsafe for the fixer to cross.
			{
				Code: "import {} from './z';\n" +
					"import a from './a';",
				Options: map[string]any{
					"warnOnUnassignedImports": true,
					"alphabetize":             map[string]any{"order": "asc"},
				},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// The same zero-specifier import is a fixer barrier between two imports
			// that do participate in ordering.
			{
				Code: "import z from './z';\n" +
					"import {} from './middle';\n" +
					"import a from './a';",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 3, Column: 1}},
			},
			// The reverse scan emits fewer diagnostics here and preserves the
			// no-final-newline replacement behavior.
			{
				Code:   "import sibling from './z';\nimport fs from 'fs';\nimport async from 'async';",
				Output: []string{"import fs from 'fs';\nimport async from 'async';import sibling from './z';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Message: "`./z` import should occur after import of `async`"}},
			},
			// Named sorting likewise chooses the shorter reverse scan and `after` fix.
			{
				Code:    `import { c, a, b } from "pkg";`,
				Options: map[string]any{"named": true, "alphabetize": map[string]any{"order": "asc"}},
				Output:  []string{`import { a, b, c } from "pkg";`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Message: "`c` import should occur after import of `b`"}},
			},
			// Aliases disambiguate otherwise equal display names.
			{
				Code:    `import { A as C, A as B } from "pkg";`,
				Options: map[string]any{"named": true, "alphabetize": map[string]any{"order": "asc"}},
				Output:  []string{`import { A as B, A as C } from "pkg";`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Message: "`A as B` import should occur before import of `A as C`"}},
			},
			// orderImportKind supports a descending secondary comparison.
			{
				Code: "import type { T } from 'pkg';\nimport { V } from 'pkg';",
				Options: map[string]any{
					"groups":      []any{[]any{"type", "external"}},
					"alphabetize": map[string]any{"order": "asc", "orderImportKind": "desc"},
				},
				Output: []string{"import { V } from 'pkg';\nimport type { T } from 'pkg';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// A pathGroup without a position uses its target group's base rank.
			{
				Code: "import react from 'react';\nimport app from '@app/main';",
				Options: map[string]any{
					"groups":                        []any{"internal", "external"},
					"pathGroups":                    []any{map[string]any{"pattern": "@app/**", "group": "internal"}},
					"pathGroupsExcludedImportTypes": []any{},
				},
				Output: []string{"import app from '@app/main';\nimport react from 'react';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// More than ten `before` path groups still receive distinct fractional ranks.
			{
				Code:    "import ten from 'p10/x';\nimport zero from 'p00/x';",
				Options: orderManyBeforePathGroups(),
				Output:  []string{"import zero from 'p00/x';\nimport ten from 'p10/x';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// patternOptions compose matchBase, nocase, and extended globs.
			{
				Code: "import react from 'react';\nimport styles from 'styles/MAIN.CSS';",
				Options: map[string]any{
					"groups": []any{"internal", "external"},
					"pathGroups": []any{map[string]any{
						"pattern": "*.+(css|svg)", "group": "internal",
						"patternOptions": map[string]any{"matchBase": true, "nocase": true},
					}},
					"pathGroupsExcludedImportTypes": []any{},
				},
				Output: []string{"import styles from 'styles/MAIN.CSS';\nimport react from 'react';\n"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// A multi-declarator require reports but is not a safe whole-statement fix.
			{
				Code:   "const sibling = require('./z'), fs = require('fs');",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// ---- Real-user: #1548 a side-effect import is an autofix barrier ----
			{
				Code:   "const sibling = require('./z');\nimport './side-effect';\nconst fs = require('fs');",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order"}},
			},
			// Upstream 2.32.0 sorts the numeric body indexes as strings. For indexes
			// 2 and 10 that produces an empty safety-check range and offers a fix
			// across side-effect imports; numeric source order must suppress it.
			{
				Code: "import a from './a';\n" +
					"import './side-0';\n" +
					"import z from './z';\n" +
					"import './side-1';\n" +
					"import './side-2';\n" +
					"import './side-3';\n" +
					"import './side-4';\n" +
					"import './side-5';\n" +
					"import './side-6';\n" +
					"import './side-7';\n" +
					"import b from './b';",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 11, Column: 1}},
			},
			// Although an exported require is ignored for ordering, it remains an
			// unrelated statement and blocks a fix between surrounding imports.
			{
				Code:    "import z from './z';\nexport const middle = require('./middle');\nimport a from './a';",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 3, Column: 1}},
			},
			// A non-string literal require is safe to cross during a fix even though
			// it is not itself registered as a module import.
			{
				Code:    "import z from \"./z\";\nconst middle = require(1);\nimport a from \"./a\";",
				Options: map[string]any{"alphabetize": map[string]any{"order": "asc"}},
				Output:  []string{"import a from \"./a\";\nimport z from \"./z\";\nconst middle = require(1);\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 3, Column: 1}},
			},
		},
	)
}

func orderManyBeforePathGroups() map[string]any {
	pathGroups := make([]any, 0, 11)
	for i := range 11 {
		pathGroups = append(pathGroups, map[string]any{
			"pattern":  "p" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + "/**",
			"group":    "external",
			"position": "before",
		})
	}
	return map[string]any{
		"pathGroups":                    pathGroups,
		"pathGroupsExcludedImportTypes": []any{},
	}
}

// TestOrderSchema locks in the exact upstream option surface and dependencies.
func TestOrderSchema(t *testing.T) {
	t.Parallel()
	valid := []any{map[string]any{
		"groups": []any{"builtin", []any{"parent", "sibling"}, "type"},
		"named":  map[string]any{"enabled": true, "types": "types-first"},
	}}
	if err := ruleschema.Validate(order.OrderRule.Schema, valid); err != nil {
		t.Fatalf("valid upstream options rejected: %v", err)
	}
	crossNestedDuplicate := []any{map[string]any{
		"groups": []any{"external", []any{"external", "builtin"}},
	}}
	if err := ruleschema.Validate(order.OrderRule.Schema, crossNestedDuplicate); err != nil {
		t.Fatalf("cross-nested duplicate rejected: %v", err)
	}
	invalid := []struct {
		name    string
		options []any
	}{
		{name: "unknown group", options: []any{map[string]any{"groups": []any{"not-a-group"}}}},
		{name: "duplicate group", options: []any{map[string]any{"groups": []any{"builtin", "builtin"}}}},
		{name: "unknown property", options: []any{map[string]any{"madeUp": true}}},
		{name: "type newline dependency", options: []any{map[string]any{"newlines-between-types": "always"}}},
	}
	for _, test := range invalid {
		if err := ruleschema.Validate(order.OrderRule.Schema, test.options); err == nil {
			t.Errorf("%s: invalid options accepted", test.name)
		}
	}
}

// TestOrderEditDemand proves every fixer is deferred: diagnostic identity is
// demand-independent, and only autofix-capable demands materialize edits.
func TestOrderEditDemand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		code    string
		fixed   string
		options []any
	}{
		{
			name:    "module-swap",
			code:    "import b from 'b';\nimport a from 'a';",
			fixed:   "import a from 'a';\nimport b from 'b';\n",
			options: alphabetizeOptionsForDemand(),
		},
		{
			name:    "named-swap",
			code:    "import { b, a } from 'pkg';",
			fixed:   "import { a, b } from 'pkg';",
			options: []any{map[string]any{"named": true, "alphabetize": map[string]any{"order": "asc"}}},
		},
		{
			name: "named-disable-directives",
			code: "/* eslint-disable import/order */\nimport { b, a } from './a';\n" +
				"/* eslint-enable import/order */\n// eslint-disable-next-line import/order\n" +
				"import { d, c } from './b';\nimport { f, e } from './c';",
			fixed: "/* eslint-disable import/order */\nimport { b, a } from './a';\n" +
				"/* eslint-enable import/order */\n// eslint-disable-next-line import/order\n" +
				"import { d, c } from './b';\nimport { e, f } from './c';",
			options: []any{map[string]any{"named": true, "alphabetize": map[string]any{"order": "asc"}}},
		},
		{
			name:    "insert-group-newline",
			code:    "import fs from 'fs';\nimport sibling from './sibling';",
			fixed:   "import fs from 'fs';\n\nimport sibling from './sibling';",
			options: []any{map[string]any{"newlines-between": "always"}},
		},
		{
			name:    "remove-group-newline",
			code:    "import fs from 'fs';\n\nimport sibling from './sibling';",
			fixed:   "import fs from 'fs';\nimport sibling from './sibling';",
			options: []any{map[string]any{"newlines-between": "never"}},
		},
		{
			name: "consolidate-multiline-island",
			code: "import a from 'a';\n" +
				"import {\n" +
				"  b,\n" +
				"} from 'b';",
			fixed: "import a from 'a';\n\n" +
				"import {\n" +
				"  b,\n" +
				"} from 'b';",
			options: []any{map[string]any{
				"newlines-between":   "always-and-inside-groups",
				"consolidateIslands": "inside-groups",
			}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			program, sourceFile := createOrderProgram(t, "order-edit-demand-"+test.name+".ts", test.code)
			diagnostics := map[rule.EditDemand]rule.RuleDiagnostic{}
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				got := lintOrderWithDemand(program, sourceFile, demand, test.options)
				if len(got) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}

			base := diagnostics[rule.EditDemandNone]
			for demand, diagnostic := range diagnostics {
				want, got := base, diagnostic
				want.FixesPtr, want.Suggestions = nil, nil
				got.FixesPtr, got.Suggestions = nil, nil
				if !reflect.DeepEqual(got, want) {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
			}
			if diagnostics[rule.EditDemandNone].FixesPtr != nil || diagnostics[rule.EditDemandSuggestion].FixesPtr != nil {
				t.Fatal("non-autofix demand materialized fixes")
			}
			autofix := diagnostics[rule.EditDemandAutofix].FixesPtr
			all := diagnostics[rule.EditDemandAll].FixesPtr
			if autofix == nil || all == nil || !reflect.DeepEqual(*autofix, *all) {
				t.Fatal("autofix artifacts differ between autofix and all demand")
			}
			if output, _, _ := engine.ApplyRuleFixes(test.code, []rule.RuleDiagnostic{diagnostics[rule.EditDemandAll]}); output != test.fixed {
				t.Fatalf("fixed output = %q, want %q", output, test.fixed)
			}
		})
	}
}

// TestOrderCommonJSControlFlowFixRoots covers the safe movable unit for nested
// assignments. An unbraced if/else pair and assignments in one switch clause
// share an export sequence, but both entries resolve to the same statement
// root, so the fix only normalizes its trailing newline. A braced block keeps
// each ExpressionStatement independently movable and can be sorted.
func TestOrderCommonJSControlFlowFixRoots(t *testing.T) {
	t.Parallel()

	options := []any{map[string]any{
		"named":       map[string]any{"cjsExports": true},
		"alphabetize": map[string]any{"order": "asc"},
	}}
	tests := []struct {
		name string
		code string
		want string
	}{
		{
			name: "if-else",
			code: "if (ready) exports.Z = 1;\n" +
				"else exports.A = 1;",
			want: "if (ready) exports.Z = 1;\n" +
				"else exports.A = 1;\n",
		},
		{
			name: "switch-clause",
			code: "switch (kind) {\n" +
				"case 1:\n" +
				"  exports.Z = 1;\n" +
				"  exports.A = 1;\n" +
				"}",
			want: "switch (kind) {\n" +
				"case 1:\n" +
				"  exports.Z = 1;\n" +
				"  exports.A = 1;\n" +
				"}\n",
		},
		{
			name: "braced-block",
			code: "if (ready) {\n" +
				"  exports.Z = 1;\n" +
				"  exports.A = 1;\n" +
				"}",
			want: "if (ready) {\n" +
				"  exports.A = 1;\n" +
				"  exports.Z = 1;\n" +
				"}",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			program, sourceFile := createOrderProgram(t, "order-cjs-root-"+test.name+".ts", test.code)
			diagnostics := lintOrderWithDemand(program, sourceFile, rule.EditDemandAutofix, options)
			if len(diagnostics) != 1 {
				t.Fatalf("got %d diagnostics, want 1", len(diagnostics))
			}
			output, _, fixed := engine.ApplyRuleFixes(test.code, diagnostics)
			if !fixed {
				t.Fatal("expected a fix")
			}
			if output != test.want {
				t.Fatalf("fixed output = %q, want %q", output, test.want)
			}
		})
	}
}

func alphabetizeOptionsForDemand() []any {
	return []any{map[string]any{"alphabetize": map[string]any{"order": "asc"}}}
}

func lintOrderWithDemand(program *compiler.Program, sourceFile *ast.SourceFile, demand rule.EditDemand, options []any) []rule.RuleDiagnostic {
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(program), File: sourceFile.FileName().AsString(), HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: order.OrderRule.Name, Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners { return order.OrderRule.Run(ctx, options) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		}},
	})
	return diagnostics
}

func createOrderProgram(t testing.TB, fileName, code string) (*compiler.Program, *ast.SourceFile) {
	t.Helper()
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	tsconfig := "tsconfig.json"
	if strings.HasSuffix(fileName, ".js") {
		tsconfig = "tsconfig.allow-js.json"
	}
	program, err := hostfs.CreateProgram(true, fs, root.Dir, tsconfig, host)
	if err != nil {
		t.Fatalf("create program: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatalf("source file %q not found", fileName)
	}
	return program, sourceFile
}

func TestOrderMinimatchCompatibility(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&order.OrderRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    "import react from 'react';\nimport emoji from 'pkg/😀';",
				Options: minimatchPathGroupOptions("pkg/?", nil),
			},
			{
				Code:    "import react from 'react';\nimport scope from 'scope';",
				Options: minimatchPathGroupOptions("scope/package", map[string]any{}),
			},
			// An explicitly supplied empty patternOptions object keeps minimatch's
			// leading-comment behavior, so a leading-# pattern matches nothing.
			{
				Code:    "import react from 'react';\nimport alias from '#alias';",
				Options: minimatchPathGroupOptions("#alias", map[string]any{}),
			},
		},
		[]rule_tester.InvalidTestCase{
			// A supplementary character occupies two UTF-16 wildcard positions.
			{
				Code:    "import react from 'react';\nimport emoji from 'pkg/😀';",
				Options: minimatchPathGroupOptions("pkg/@(??)", nil),
				Output:  []string{"import emoji from 'pkg/😀';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// With patternOptions omitted, import/order disables leading comments
			// and treats a leading # as an ordinary package-import pattern.
			{
				Code:    "import react from 'react';\nimport alias from '#alias';",
				Options: minimatchPathGroupOptions("#alias", nil),
				Output:  []string{"import alias from '#alias';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// Empty module specifiers and patterns are both legal strings;
			// minimatch 3 treats them as an exact match.
			{
				Code:    "import react from 'react';\nimport empty from '';",
				Options: minimatchPathGroupOptions("", nil),
				Output:  []string{"import empty from '';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// import-js 2.32 uses minimatch 3.1.5, whose brace expansion includes
			// numeric/letter ranges in addition to comma alternatives.
			{
				Code:    "import react from 'react';\nimport ranged from 'pkg/2';",
				Options: minimatchPathGroupOptions("pkg/{1..3}", nil),
				Output:  []string{"import ranged from 'pkg/2';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// partial accepts a module specifier that is a matching prefix of the
			// configured pattern.
			{
				Code:    "import react from 'react';\nimport scope from 'scope';",
				Options: minimatchPathGroupOptions("scope/package", map[string]any{"partial": true}),
				Output:  []string{"import scope from 'scope';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// A partial globstar may consume the complete written suffix while the
			// remainder of the configured pattern is still pending.
			{
				Code:    "import react from 'react';\nimport feature from 'scope/feature';",
				Options: minimatchPathGroupOptions("scope/**/package", map[string]any{"partial": true}),
				Output:  []string{"import feature from 'scope/feature';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// minimatch 3.1.5 places sections between multiple `**` tokens using
			// partial-mode cutoffs. Once the written path is too short for the
			// first section, a dot-name beyond that cutoff remains a valid prefix.
			{
				Code:    "import react from 'react';\nimport hidden from 'scope/.hidden';",
				Options: minimatchPathGroupOptions("scope/**/package/**/tail", map[string]any{"partial": true}),
				Output:  []string{"import hidden from 'scope/.hidden';\nimport react from 'react';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
			// flipNegate makes the non-negated portion of a leading-! pattern the
			// positive match, matching minimatch's option semantics.
			{
				Code:    "import other from 'other';\nimport react from 'react';",
				Options: minimatchPathGroupOptions("!react", map[string]any{"flipNegate": true}),
				Output:  []string{"import react from 'react';\nimport other from 'other';\n"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "order", Line: 2, Column: 1}},
			},
		},
	)
}

func minimatchPathGroupOptions(pattern string, patternOptions map[string]any) map[string]any {
	pathGroup := map[string]any{
		"pattern": pattern,
		"group":   "internal",
	}
	if patternOptions != nil {
		pathGroup["patternOptions"] = patternOptions
	}
	return map[string]any{
		"groups":                        []any{"internal", "external"},
		"pathGroups":                    []any{pathGroup},
		"pathGroupsExcludedImportTypes": []any{},
	}
}

func TestOrderHostAbsolutePaths(t *testing.T) {
	cases := []rule_tester.InvalidTestCase{
		{Code: "import sibling from './sibling';\nimport drive from 'C:/absolute';",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Message: "`C:/absolute` import should occur before import of `./sibling`"}},
			Output: []string{"import drive from 'C:/absolute';\nimport sibling from './sibling';\n"}},
		{Code: `import root from '\\root';` + "\nimport sibling from './sibling';",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "order", Message: "`./sibling` import should occur before import of `\\root`"}},
			Output: []string{"import sibling from './sibling';\n" + `import root from '\\root';` + "\n"}},
	}
	var valid []rule_tester.ValidTestCase
	if runtime.GOOS == "windows" {
		for _, tc := range cases {
			valid = append(valid, rule_tester.ValidTestCase{Code: tc.Code})
		}
		cases = nil
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &order.OrderRule, valid, cases)
}

func TestOrderWorkspacePackages(t *testing.T) {
	const fixture = "testdata/workspace_packages.txtar"
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	// Cover both checkout line endings on every host, and require fixes to
	// preserve the original line endings rather than normalizing their output.
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	for _, tc := range []struct{ name, newline string }{
		{"LF", "\n"},
		{"CRLF", "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive, err := txtarfs.Parse(fixture, []byte(strings.ReplaceAll(content, "\n", tc.newline)))
			if err != nil {
				t.Fatal(err)
			}
			root := archive.Materialize(t, "")
			// Model a package manager's workspace link. The compiler resolves its real
			// path, but upstream still classifies the installed name as external.
			if err := os.Symlink(filepath.Join(root, "packages", "shared"), filepath.Join(root, "node_modules", "linked")); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			directory := tspath.NormalizePath(filepath.Join(root, "packages", "app"))
			fs := bundled.WrapFS(osvfs.FS())
			host := hostfs.CreateCompilerHost(directory, fs)
			program, err := hostfs.CreateProgram(true, fs, directory, "tsconfig.json", host)
			if err != nil {
				t.Fatal(err)
			}
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(directory, "input.ts")))
			if source == nil {
				t.Fatal("missing input.ts")
			}
			diagnostics := lintOrderWithDemand(program, source, rule.EditDemandAll, []any{map[string]any{"groups": []any{"external", "internal"}}})
			if len(diagnostics) != 1 || diagnostics[0].Message.Description != "`alias` import should occur after import of `hoisted`" {
				t.Fatalf("unexpected diagnostics: %+v", diagnostics)
			}
			fixes := diagnostics[0].Fixes()
			want := strings.ReplaceAll("import linked from 'linked';\nimport hoisted from 'hoisted';\nimport alias from 'alias';\n", "\n", tc.newline)
			if len(fixes) != 1 || fixes[0].Range.Pos() != 0 || fixes[0].Range.End() != len(source.Text()) || fixes[0].Text != want {
				t.Fatalf("unexpected fixes: %#v; want text %q", fixes, want)
			}
		})
	}
}

func TestOrderResolver(t *testing.T) {
	root := fixtures.GetRootDir()
	root.Dir = tspath.ResolvePath(root.Dir, "order-resolver")
	archive := txtarfs.MustParseFile(t, "testdata/resolver.txtar")
	names, err := archive.FileNames("")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("empty resolver fixture archive")
	}
	files := make(map[string]string, len(names))
	for _, name := range names {
		data, err := archive.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files[tspath.ResolvePath(root.Dir, name)] = string(data)
	}
	root.FS = hostfs.NewOverlayVFS(root.FS, files)

	const fileName = "src/main.ts"
	reproOptions := map[string]any{
		"groups":           []any{"builtin", "external", []any{"internal", "parent", "sibling", "index"}, "unknown"},
		"newlines-between": "always",
	}
	tsResolver := map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{}}}
	nodeResolver := map[string]any{"import/resolver": "node"}

	rule_tester.RunRuleTester(root, "tsconfig.json", t, &order.OrderRule,
		[]rule_tester.ValidTestCase{
			// Existing non-TS assets mapped via tsconfig paths classify as internal.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: tsResolver,
			},
			// Without explicit resolver settings, TypeScript resolves first (including
			// tsconfig paths asset aliases) before falling back to node_modules.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport shadowed from 'shadowed';\nimport icon from '~assets/icon.svg';\nimport pkgAlias from '~pkg-assets/icon.svg';",
				Options:  reproOptions,
			},
			// With default groups and default resolver settings, ~pkg-assets/icon.svg
			// is not classified as external (preserving local paths precedence).
			{
				FileName: fileName,
				Code:     "import local from './local';\nimport icon from '~pkg-assets/icon.svg';",
			},
			// Falsy import/resolver values preserve default TypeScript resolution.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": false},
			},
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": ""},
			},
			// Re-enabling a resolver in an array retains its original slot (node stays before typescript).
			{
				FileName: fileName,
				Code:     "import icon from '~pkg-assets/icon.svg';\n\nimport { local } from './local';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": []any{"node", "typescript", map[string]any{"node": false}, "node"}},
			},
			// Explicit node (or node-first) resolver selects the node_modules copy as external.
			{
				FileName: fileName,
				Code:     "import icon from '~pkg-assets/icon.svg';\n\nimport { local } from './local';",
				Options:  reproOptions,
				Settings: nodeResolver,
			},
			{
				FileName: fileName,
				Code:     "import icon from '~pkg-assets/icon.svg';\n\nimport { local } from './local';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": []any{"node", "typescript"}},
			},
			// Scoped aliases, query suffixes, and CJS forms resolve to internal assets
			// instead of falling back to external or unknown; missing scoped aliases
			// remain external.
			{
				FileName: fileName,
				Code: "import missingScoped from '@assets/missing.svg';\n\n" +
					"import { local } from './local';\n" +
					"import icon from '@assets/icon.svg';\n" +
					"import rawIcon from '~assets/icon.svg?raw';\n" +
					"import eqIcon = require('~assets/icon.svg');",
				Options:  reproOptions,
				Settings: tsResolver,
			},
			{
				FileName: fileName,
				Code:     "const local = require('./local');\nconst icon = require('~assets/icon.svg');",
				Options:  reproOptions,
			},
			// Node resolver options resolve custom module directories as internal.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport custom from 'custom-mod';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": map[string]any{"node": map[string]any{"moduleDirectory": []any{"node_modules", "custom-modules"}}}},
			},
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport custom from 'custom-mod';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolve": map[string]any{"paths": []any{"custom-modules"}}},
			},
			// An earlier resolver in the chain suppresses errors from later unsupported entries
			// when it resolves every queried specifier.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolver": []any{"typescript", "webpack"}},
			},
			// Exact import/core-modules (including relative-looking `..`) and order's
			// lexical builtin/relative fast paths do not invoke unsupported resolvers.
			{
				FileName: fileName,
				Code:     "import fs from 'fs';\nimport core from 'exact-core';\nimport parentCore from '..';\n\nimport { local } from './local';",
				Options:  reproOptions,
				Settings: map[string]any{"import/core-modules": []any{"exact-core", ".."}, "import/resolver": "webpack"},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Explicit node-only resolver ignores tsconfig paths, leaving ~assets/icon.svg unknown.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: nodeResolver,
				Output:   []string{"import { local } from './local';\n\nimport icon from '~assets/icon.svg';"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "groupNewline",
					Message:   "There should be at least one empty line between import groups",
					Line:      1, Column: 1,
				}},
			},
			// Legacy import/resolve (including false) selects node-only resolution when import/resolver is absent.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolve": map[string]any{}},
				Output:   []string{"import { local } from './local';\n\nimport icon from '~assets/icon.svg';"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "groupNewline",
					Message:   "There should be at least one empty line between import groups",
					Line:      1, Column: 1,
				}},
			},
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport icon from '~assets/icon.svg';",
				Options:  reproOptions,
				Settings: map[string]any{"import/resolve": false},
				Output:   []string{"import { local } from './local';\n\nimport icon from '~assets/icon.svg';"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "groupNewline",
					Message:   "There should be at least one empty line between import groups",
					Line:      1, Column: 1,
				}},
			},
			// A missing ~assets target remains unknown even with the typescript resolver.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport missing from '~assets/missing.svg';",
				Options:  reproOptions,
				Settings: tsResolver,
				Output:   []string{"import { local } from './local';\n\nimport missing from '~assets/missing.svg';"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "groupNewline",
					Message:   "There should be at least one empty line between import groups",
					Line:      1, Column: 1,
				}},
			},
			// External package assets still belong to the external group, not internal.
			{
				FileName: fileName,
				Code:     "import { local } from './local';\nimport reset from 'pkg/dist/reset.css';",
				Options:  reproOptions,
				Settings: tsResolver,
				Output: []string{
					"import reset from 'pkg/dist/reset.css';\nimport { local } from './local';\n",
					"import reset from 'pkg/dist/reset.css';\n\nimport { local } from './local';\n",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "groupNewline",
						Message:   "There should be at least one empty line between import groups",
						Line:      1, Column: 1,
					},
					{
						MessageId: "order",
						Message:   "`pkg/dist/reset.css` import should occur before import of `./local`",
						Line:      2, Column: 1,
					},
				},
			},
			// Unsupported resolver reports once at (1:1) while preserving ordering checks and fixes.
			{
				FileName: fileName,
				Code:     "import a from 'missing-a';\nimport b from 'missing-b';\nimport fs from 'fs';",
				Settings: map[string]any{"import/resolver": "webpack"},
				Output:   []string{"import fs from 'fs';\nimport a from 'missing-a';\nimport b from 'missing-b';\n"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "", Message: `Resolve error: unable to load resolver "webpack".`, Line: 1, Column: 1, EndLine: 1, EndColumn: 1},
					{MessageId: "order", Message: "`fs` import should occur before import of `missing-a`", Line: 3, Column: 1},
				},
			},
			// Invalid resolver config reports once at (1:1) across multiple imports.
			{
				FileName: fileName,
				Code:     "import a from 'missing-a';\nimport b from 'missing-b';",
				Settings: map[string]any{"import/resolver": 17},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "", Message: "Resolve error: invalid resolver config", Line: 1, Column: 1, EndLine: 1, EndColumn: 1},
				},
			},
		},
	)

	// With compilerOptions.baseUrl, tsconfig paths expand relative to baseUrl
	// rather than the tsconfig directory, matching eslint-import-resolver-typescript.
	t.Run("baseUrl", func(t *testing.T) {
		baseURLOptions := map[string]any{
			"groups":           []any{"external", []any{"sibling", "internal"}, "unknown"},
			"newlines-between": "always",
		}
		const baseURLFile = "baseurl/src/main.ts"
		rule_tester.RunRuleTester(root, "baseurl/tsconfig.json", t, &order.OrderRule,
			[]rule_tester.ValidTestCase{
				// Both ~assets/util (.ts) and ~assets/icon.svg expand to src/assets/* (missing),
				// so neither falls back to root assets/* and both stay unknown.
				{
					FileName: baseURLFile,
					Code:     "import local from './local';\n\nimport util from '~assets/util';\nimport icon from '~assets/icon.svg';",
					Options:  baseURLOptions,
					Settings: tsResolver,
				},
				{
					FileName: baseURLFile,
					Code:     "import local from './local';\n\nimport util from '~assets/util';\nimport icon from '~assets/icon.svg';",
					Options:  baseURLOptions,
				},
				// Targets resolved relative to baseUrl (./src) classify as internal, including
				// paths aliases that shadow node_modules, direct baseUrl modules after a
				// missed wildcard alias, and conditional #imports; package subpath imports stay external.
				{
					FileName: baseURLFile,
					Code:     "import sub from 'widget/sub';\n\nimport local from './local';\nimport foo from 'foo';\nimport widgets from 'widgets';\nimport condLocal from '#local';\nimport logo from '~icons/logo.svg';\nimport inSrcTS from '~assets/in-src';\nimport inSrcSVG from '~assets/in-src.svg';\nimport rootIcon from '~root-assets/icon.svg';",
					Options:  baseURLOptions,
					Settings: tsResolver,
				},
				{
					FileName: baseURLFile,
					Code:     "import sub from 'widget/sub';\n\nimport local from './local';\nimport foo from 'foo';\nimport widgets from 'widgets';\nimport condLocal from '#local';\nimport logo from '~icons/logo.svg';\nimport inSrcTS from '~assets/in-src';\nimport inSrcSVG from '~assets/in-src.svg';\nimport rootIcon from '~root-assets/icon.svg';",
					Options:  baseURLOptions,
				},
			},
			[]rule_tester.InvalidTestCase{
				{
					FileName: baseURLFile,
					Code:     "import local from './local';\nimport icon from '~assets/icon.svg';",
					Options:  baseURLOptions,
					Settings: tsResolver,
					Output:   []string{"import local from './local';\n\nimport icon from '~assets/icon.svg';"},
					Errors: []rule_tester.InvalidTestCaseError{{
						MessageId: "groupNewline",
						Message:   "There should be at least one empty line between import groups",
						Line:      1, Column: 1,
					}},
				},
			},
		)
	})

	// Leading query specifiers like `?raw` must not collapse to "" and match `*` -> src/index.ts.
	t.Run("wildcardQuery", func(t *testing.T) {
		rule_tester.RunRuleTester(root, "wildcard/tsconfig.json", t, &order.OrderRule,
			[]rule_tester.ValidTestCase{
				{
					FileName: "wildcard/src/main.ts",
					Code:     "import { local } from './local';\n\nimport q from '?raw';",
					Options:  reproOptions,
				},
			},
			[]rule_tester.InvalidTestCase{
				{
					FileName: "wildcard/src/main.ts",
					Code:     "import { local } from './local';\nimport q from '?raw';",
					Options:  reproOptions,
					Output:   []string{"import { local } from './local';\n\nimport q from '?raw';"},
					Errors: []rule_tester.InvalidTestCaseError{{
						MessageId: "groupNewline",
						Message:   "There should be at least one empty line between import groups",
						Line:      1, Column: 1,
					}},
				},
			},
		)
	})
}

func TestOrderSelfReferenceSymlink(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/self_reference.txtar")
	options := map[string]any{
		"groups":           []any{"builtin", "external", []any{"internal", "parent", "sibling", "index"}, "unknown"},
		"newlines-between": "always",
	}
	tsResolver := map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{}}}
	nodeResolver := map[string]any{"import/resolver": "node"}

	for _, tc := range []struct {
		name      string
		linkDir   string
		linkName  string
		targetRel string
	}{
		{
			name:      "package local self-link",
			linkDir:   filepath.Join("packages", "self", "node_modules", "@repro"),
			linkName:  "self",
			targetRel: filepath.Join("..", ".."),
		},
		{
			name:      "workspace root self-link",
			linkDir:   filepath.Join("node_modules", "@repro"),
			linkName:  "self",
			targetRel: filepath.Join("..", "..", "packages", "self"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := archive.Materialize(t, "")
			linkParent := filepath.Join(root, tc.linkDir)
			if err := os.MkdirAll(linkParent, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.targetRel, filepath.Join(linkParent, tc.linkName)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			directory := tspath.NormalizePath(filepath.Join(root, "packages", "self"))
			const fileName = "src/main.ts"
			const validCode = "import { dep } from 'external-dep';\n\nimport { value } from '@repro/self';\nimport { esmValue } from '@repro/self/esm';\nimport icon from '@repro/self/icon.svg';\n\nexport const result = { dep, value, esmValue, icon };\n"
			const invalidCode = "import { dep } from 'external-dep';\nimport { value } from '@repro/self';\nimport { esmValue } from '@repro/self/esm';\nimport icon from '@repro/self/icon.svg';\n\nexport const result = { dep, value, esmValue, icon };\n"
			const nodePreservedCode = "import { dep } from 'external-dep';\nimport { value } from '@repro/self';\n\nexport const result = { dep, value };\n"
			wantErr := []rule_tester.InvalidTestCaseError{{
				MessageId: "groupNewline",
				Message:   "There should be at least one empty line between import groups",
				Line:      1, Column: 1,
			}}

			rule_tester.RunRuleTester(
				rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
				"tsconfig.json",
				t,
				&order.OrderRule,
				[]rule_tester.ValidTestCase{
					{FileName: fileName, Code: validCode, Options: options},
					{FileName: fileName, Code: validCode, Options: options, Settings: tsResolver},
					// The built-in node resolver preserves symlink paths by default,
					// keeping node_modules/@repro/self/src/index.js external.
					{FileName: fileName, Code: nodePreservedCode, Options: options, Settings: nodeResolver},
				},
				[]rule_tester.InvalidTestCase{
					{FileName: fileName, Code: invalidCode, Options: options, Output: []string{validCode}, Errors: wantErr},
					{FileName: fileName, Code: invalidCode, Options: options, Settings: tsResolver, Output: []string{validCode}, Errors: wantErr},
				},
			)
		})
	}

	// Workspace-root files importing nested node_modules installations or
	// workspace symlinks whose declarations live elsewhere in the workspace
	// (shared dist/ or @types/*) must remain external.
	t.Run("workspace root external layouts", func(t *testing.T) {
		root := archive.Materialize(t, "")
		for _, dir := range []string{
			filepath.Join("node_modules", "@types"),
			filepath.Join("src", "node_modules"),
		} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, entry := range []struct{ target, link string }{
			{target: filepath.Join("..", "packages", "lib"), link: filepath.Join("node_modules", "lib")},
			{target: filepath.Join("..", "packages", "typed-lib"), link: filepath.Join("node_modules", "typed-lib")},
			{target: filepath.Join("..", "..", "packages", "types-typed-lib"), link: filepath.Join("node_modules", "@types", "typed-lib")},
			{target: filepath.Join("..", "..", "packages", "nested-pkg"), link: filepath.Join("src", "node_modules", "nested-linked")},
		} {
			if err := os.Symlink(entry.target, filepath.Join(root, entry.link)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(root)
		const code = "import { dep } from 'external-dep';\n" +
			"import { distLib } from 'lib';\n" +
			"import { typedLib } from 'typed-lib';\n" +
			"import { nestedReal } from 'nested-real';\n" +
			"import { nestedLinked } from 'nested-linked';\n\n" +
			"export const result = { dep, distLib, typedLib, nestedReal, nestedLinked };\n"
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/main.ts", Code: code, Options: options},
				{FileName: "src/main.ts", Code: code, Options: options, Settings: tsResolver},
			},
			nil,
		)
	})

	// Unused nested node_modules directories under src/ must not turn a local
	// exports self-reference or sibling tsconfig paths alias into external.
	t.Run("unused nested node_modules stays internal", func(t *testing.T) {
		root := archive.Materialize(t, "")
		directory := tspath.NormalizePath(filepath.Join(root, "packages", "app"))
		wantErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "groupNewline",
			Message:   "There should be at least one empty line between import groups",
			Line:      1, Column: 1,
		}}
		const validSelf = "import { dep } from 'external-dep';\n\nimport { appValue } from 'app';\n\nexport const result = { dep, appValue };\n"
		const invalidSelf = "import { dep } from 'external-dep';\nimport { appValue } from 'app';\n\nexport const result = { dep, appValue };\n"
		const validAlias = "import { dep } from 'external-dep';\n\nimport { shared } from 'shared';\n\nexport const result = { dep, shared };\n"
		const invalidAlias = "import { dep } from 'external-dep';\nimport { shared } from 'shared';\n\nexport const result = { dep, shared };\n"
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/main.ts", Code: validSelf, Options: options},
				{FileName: "src/main.ts", Code: validAlias, Options: options},
			},
			[]rule_tester.InvalidTestCase{
				{FileName: "src/main.ts", Code: invalidSelf, Options: options, Output: []string{validSelf}, Errors: wantErr},
				{FileName: "src/main.ts", Code: invalidAlias, Options: options, Output: []string{validAlias}, Errors: wantErr},
			},
		)
	})

	// A local self-link without an exports map must not hide an outer external
	// package that supplies a subpath (lib/extra), while the package root (lib)
	// resolved inside the importing package stays internal.
	t.Run("self-link falls through to outer subpath package", func(t *testing.T) {
		root := archive.Materialize(t, "")
		localNodeModules := filepath.Join(root, "packages", "fallback", "node_modules")
		if err := os.MkdirAll(localNodeModules, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, entry := range []struct{ target, link string }{
			{target: "..", link: filepath.Join("packages", "fallback", "node_modules", "lib")},
			{target: filepath.Join("..", "packages", "lib"), link: filepath.Join("node_modules", "lib")},
		} {
			if err := os.Symlink(entry.target, filepath.Join(root, entry.link)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(filepath.Join(root, "packages", "fallback"))
		nodeNoPreserve := map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": false}}}
		wantErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "groupNewline",
			Message:   "There should be at least one empty line between import groups",
			Line:      2, Column: 1,
		}}
		const validCode = "import { dep } from 'external-dep';\nimport { extra } from 'lib/extra';\n\nimport { localLib } from 'lib';\n\nexport const result = { dep, extra, localLib };\n"
		const invalidCode = "import { dep } from 'external-dep';\nimport { extra } from 'lib/extra';\nimport { localLib } from 'lib';\n\nexport const result = { dep, extra, localLib };\n"
		const validSubpathOnly = "import { dep } from 'external-dep';\nimport { extra } from 'lib/extra';\n\nexport const result = { dep, extra };\n"
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/main.ts", Code: validCode, Options: options},
				{FileName: "src/main.ts", Code: validSubpathOnly, Options: options, Settings: nodeNoPreserve},
			},
			[]rule_tester.InvalidTestCase{
				{FileName: "src/main.ts", Code: invalidCode, Options: options, Output: []string{validCode}, Errors: wantErr},
			},
		)
	})

	// A package-root self-link without an exports map must not hide a nearer
	// dependency installed under src/node_modules (either a separate copy or a
	// symlink to a sibling workspace).
	for _, shadowKind := range []string{"copy", "sibling symlink"} {
		t.Run("package-root self-link shadowed by src/node_modules "+shadowKind, func(t *testing.T) {
			root := archive.Materialize(t, "")
			pkgRoot := filepath.Join(root, "packages", "src-shadow")
			if err := os.MkdirAll(filepath.Join(pkgRoot, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("..", filepath.Join(pkgRoot, "node_modules", "lib")); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			srcNodeModules := filepath.Join(pkgRoot, "src", "node_modules")
			if err := os.MkdirAll(srcNodeModules, 0o755); err != nil {
				t.Fatal(err)
			}
			if shadowKind == "copy" {
				copyDir := filepath.Join(srcNodeModules, "lib")
				if err := os.MkdirAll(copyDir, 0o755); err != nil {
					t.Fatal(err)
				}
				for name, content := range map[string]string{
					"package.json": `{"name": "lib", "main": "./index.js", "types": "./index.ts"}`,
					"index.ts":     "export const copiedLib = 1;\n",
					"index.js":     "export const copiedLib = 1;\n",
				} {
					if err := os.WriteFile(filepath.Join(copyDir, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if err := os.Symlink(filepath.Join("..", "..", "..", "sibling-lib"), filepath.Join(srcNodeModules, "lib")); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlink unavailable: %v", err)
					}
					t.Fatal(err)
				}
			}
			directory := tspath.NormalizePath(pkgRoot)
			nodeNoPreserve := map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": false}}}
			const validCode = "import { dep } from 'external-dep';\nimport * as lib from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, lib, local };\n"
			const invalidExtraBlank = "import { dep } from 'external-dep';\n\nimport * as lib from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, lib, local };\n"
			wantNoBlankErr := []rule_tester.InvalidTestCaseError{{
				MessageId: "withinGroupNewline",
				Message:   "There should be no empty line within import group",
				Line:      1, Column: 1,
			}}
			rule_tester.RunRuleTester(
				rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
				"tsconfig.json",
				t,
				&order.OrderRule,
				[]rule_tester.ValidTestCase{
					{FileName: "src/input.ts", Code: validCode, Options: options},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: tsResolver},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodeResolver},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodeNoPreserve},
				},
				[]rule_tester.InvalidTestCase{
					{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Output: []string{validCode}, Errors: wantNoBlankErr},
					{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: nodeNoPreserve, Output: []string{validCode}, Errors: wantNoBlankErr},
				},
			)
		})
	}

	// A fallback subpath supplied by an outer workspace link whose target is a
	// nested workspace under the importing package must classify as external,
	// while the root import resolved in the importing package stays internal.
	t.Run("self-link falls through to nested workspace subpath", func(t *testing.T) {
		root := archive.Materialize(t, "")
		pkgRoot := filepath.Join(root, "packages", "nested-fallback")
		if err := os.MkdirAll(filepath.Join(pkgRoot, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, entry := range []struct{ target, link string }{
			{target: "..", link: filepath.Join("packages", "nested-fallback", "node_modules", "lib")},
			{target: filepath.Join("..", "packages", "nested-fallback", "packages", "compat"), link: filepath.Join("node_modules", "lib")},
		} {
			if err := os.Symlink(entry.target, filepath.Join(root, entry.link)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(pkgRoot)
		nodeNoPreserve := map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": false}}}
		const validCode = "import { dep } from 'external-dep';\nimport { compatExtra } from 'lib/extra';\n\nimport { localLib } from 'lib';\n\nexport const result = { dep, compatExtra, localLib };\n"
		const invalidMissingBlank = "import { dep } from 'external-dep';\nimport { compatExtra } from 'lib/extra';\nimport { localLib } from 'lib';\n\nexport const result = { dep, compatExtra, localLib };\n"
		const invalidExtraBlank = "import { dep } from 'external-dep';\n\nimport { compatExtra } from 'lib/extra';\n\nimport { localLib } from 'lib';\n\nexport const result = { dep, compatExtra, localLib };\n"
		wantMissingBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "groupNewline",
			Message:   "There should be at least one empty line between import groups",
			Line:      2, Column: 1,
		}}
		wantExtraBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "withinGroupNewline",
			Message:   "There should be no empty line within import group",
			Line:      1, Column: 1,
		}}
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/main.ts", Code: validCode, Options: options},
				{FileName: "src/main.ts", Code: validCode, Options: options, Settings: tsResolver},
				{FileName: "src/main.ts", Code: validCode, Options: options, Settings: nodeNoPreserve},
			},
			[]rule_tester.InvalidTestCase{
				{FileName: "src/main.ts", Code: invalidMissingBlank, Options: options, Output: []string{validCode}, Errors: wantMissingBlankErr},
				{FileName: "src/main.ts", Code: invalidExtraBlank, Options: options, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/main.ts", Code: invalidExtraBlank, Options: options, Settings: nodeNoPreserve, Output: []string{validCode}, Errors: wantExtraBlankErr},
			},
		)
	})

	// When a nearer JS copy under src/node_modules/lib is paired with
	// declarations under src/node_modules/@types/lib (either a copy or a
	// symlink to a nested workspace), TypeScript and Node must both classify
	// the dependency as external.
	for _, typesKind := range []string{"copy", "nested workspace symlink"} {
		t.Run("package-root self-link shadowed by src/node_modules with @types "+typesKind, func(t *testing.T) {
			root := archive.Materialize(t, "")
			pkgRoot := filepath.Join(root, "packages", "src-shadow")
			if err := os.MkdirAll(filepath.Join(pkgRoot, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("..", filepath.Join(pkgRoot, "node_modules", "lib")); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			srcNodeModules := filepath.Join(pkgRoot, "src", "node_modules")
			jsCopyDir := filepath.Join(srcNodeModules, "lib")
			if err := os.MkdirAll(jsCopyDir, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{
				"package.json": `{"name": "lib", "main": "./index.js"}`,
				"index.js":     "export const typedCopyLib = 1;\n",
			} {
				if err := os.WriteFile(filepath.Join(jsCopyDir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			typesParent := filepath.Join(srcNodeModules, "@types")
			if err := os.MkdirAll(typesParent, 0o755); err != nil {
				t.Fatal(err)
			}
			if typesKind == "copy" {
				typesDir := filepath.Join(typesParent, "lib")
				if err := os.MkdirAll(typesDir, 0o755); err != nil {
					t.Fatal(err)
				}
				for name, content := range map[string]string{
					"package.json": `{"name": "@types/lib", "types": "./index.d.ts"}`,
					"index.d.ts":   "export declare const typedCopyLib: number;\n",
				} {
					if err := os.WriteFile(filepath.Join(typesDir, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if err := os.Symlink(filepath.Join("..", "..", "..", "packages", "types-lib"), filepath.Join(typesParent, "lib")); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlink unavailable: %v", err)
					}
					t.Fatal(err)
				}
			}
			directory := tspath.NormalizePath(pkgRoot)
			nodeNoPreserve := map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": false}}}
			const validCode = "import { dep } from 'external-dep';\nimport { typedCopyLib } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, typedCopyLib, local };\n"
			const invalidExtraBlank = "import { dep } from 'external-dep';\n\nimport { typedCopyLib } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, typedCopyLib, local };\n"
			wantExtraBlankErr := []rule_tester.InvalidTestCaseError{{
				MessageId: "withinGroupNewline",
				Message:   "There should be no empty line within import group",
				Line:      1, Column: 1,
			}}
			rule_tester.RunRuleTester(
				rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
				"tsconfig.json",
				t,
				&order.OrderRule,
				[]rule_tester.ValidTestCase{
					{FileName: "src/input.ts", Code: validCode, Options: options},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: tsResolver},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodeResolver},
					{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodeNoPreserve},
				},
				[]rule_tester.InvalidTestCase{
					{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Output: []string{validCode}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: tsResolver, Output: []string{validCode}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: nodeNoPreserve, Output: []string{validCode}, Errors: wantExtraBlankErr},
				},
			)
		})
	}

	// When a resolver preserves a nested self-link path under src/node_modules
	// (default node resolver or TypeScript with preserveSymlinks), the import
	// stays external; when symlinks are dereferenced, it stays internal.
	t.Run("nested self-link preserves symlinked path", func(t *testing.T) {
		root := archive.Materialize(t, "")
		pkgRoot := filepath.Join(root, "packages", "nested-self")
		if err := os.MkdirAll(filepath.Join(pkgRoot, "src", "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, entry := range []struct{ target, link string }{
			{target: filepath.Join("..", "packages", "nested-self"), link: filepath.Join("node_modules", "lib")},
			{target: filepath.Join("..", ".."), link: filepath.Join("packages", "nested-self", "src", "node_modules", "lib")},
		} {
			if err := os.Symlink(entry.target, filepath.Join(root, entry.link)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(pkgRoot)
		const externalValid = "import { dep } from 'external-dep';\nimport { selfLib } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, selfLib, local };\n"
		const internalValid = "import { dep } from 'external-dep';\n\nimport { selfLib } from 'lib';\nimport { local } from './local';\n\nexport const result = { dep, selfLib, local };\n"
		const externalInvalidBlank = "import { dep } from 'external-dep';\n\nimport { selfLib } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, selfLib, local };\n"
		const internalInvalidMissingBlank = "import { dep } from 'external-dep';\nimport { selfLib } from 'lib';\nimport { local } from './local';\n\nexport const result = { dep, selfLib, local };\n"
		wantExtraBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "withinGroupNewline",
			Message:   "There should be no empty line within import group",
			Line:      1, Column: 1,
		}}
		wantMissingBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "groupNewline",
			Message:   "There should be at least one empty line between import groups",
			Line:      1, Column: 1,
		}}
		dotNodeModulesNode := map[string]any{
			"import/external-module-folders": []any{"./node_modules"},
			"import/resolver":                "node",
		}
		dotNodeModules := map[string]any{
			"import/external-module-folders": []any{"./node_modules"},
		}
		t.Run("default tsconfig", func(t *testing.T) {
			rule_tester.RunRuleTester(
				rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
				"tsconfig.json",
				t,
				&order.OrderRule,
				[]rule_tester.ValidTestCase{
					{FileName: "src/input.ts", Code: externalValid, Options: options, Settings: nodeResolver},
					{FileName: "src/input.ts", Code: externalValid, Options: options, Settings: dotNodeModulesNode},
					{FileName: "src/input.ts", Code: internalValid, Options: options},
				},
				[]rule_tester.InvalidTestCase{
					{FileName: "src/input.ts", Code: externalInvalidBlank, Options: options, Settings: nodeResolver, Output: []string{externalValid}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: externalInvalidBlank, Options: options, Settings: dotNodeModulesNode, Output: []string{externalValid}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: internalInvalidMissingBlank, Options: options, Output: []string{internalValid}, Errors: wantMissingBlankErr},
				},
			)
		})
		t.Run("preserveSymlinks tsconfig", func(t *testing.T) {
			rule_tester.RunRuleTester(
				rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
				"tsconfig.preserve-symlinks.json",
				t,
				&order.OrderRule,
				[]rule_tester.ValidTestCase{
					{FileName: "src/input.ts", Code: externalValid, Options: options},
					{FileName: "src/input.ts", Code: externalValid, Options: options, Settings: dotNodeModules},
					{FileName: "src/input.ts", Code: externalValid, Options: options, Settings: tsResolver},
				},
				[]rule_tester.InvalidTestCase{
					{FileName: "src/input.ts", Code: externalInvalidBlank, Options: options, Output: []string{externalValid}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: externalInvalidBlank, Options: options, Settings: dotNodeModules, Output: []string{externalValid}, Errors: wantExtraBlankErr},
					{FileName: "src/input.ts", Code: externalInvalidBlank, Options: options, Settings: tsResolver, Output: []string{externalValid}, Errors: wantExtraBlankErr},
				},
			)
		})
	})

	// When a package has a self-link and the Node resolver finds a missing
	// subpath through an additional search path (node paths, legacy
	// import/resolve, custom vendor folder, or symlinked search directory), the
	// import must classify as external.
	t.Run("node resolver additional search paths", func(t *testing.T) {
		root := archive.Materialize(t, "")
		pkgRoot := filepath.Join(root, "packages", "node-paths")
		for _, dir := range []string{
			filepath.Join(pkgRoot, "node_modules"),
			filepath.Join(pkgRoot, "vendor"),
			filepath.Join(pkgRoot, "tools", "linked-modules", "node_modules"),
			filepath.Join(root, "packages", "vendor", "lib"),
			filepath.Join(root, "cache", "lib"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, entry := range []struct{ target, link string }{
			{target: "..", link: filepath.Join(pkgRoot, "node_modules", "lib")},
			{target: "..", link: filepath.Join(pkgRoot, "vendor", "lib")},
			{target: filepath.Join("..", "..", "..", "packages", "compat"), link: filepath.Join(pkgRoot, "tools", "linked-modules", "node_modules", "lib")},
			{target: filepath.Join("..", "..", "node-paths", "src", "local.ts"), link: filepath.Join(root, "packages", "vendor", "lib", "extra.js")},
			{target: filepath.Join("..", "..", "packages", "node-paths", "src", "local.ts"), link: filepath.Join(root, "cache", "lib", "extra.js")},
			{target: filepath.Join("..", "cache"), link: filepath.Join(root, "packages", "node_modules")},
		} {
			if err := os.Symlink(entry.target, entry.link); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(pkgRoot)
		nodePathsSettings := map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{"paths": []any{tspath.ResolvePath(directory, "tools/node_modules")}}},
		}
		nodePathsNoPreserveSettings := map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{"paths": []any{tspath.ResolvePath(directory, "tools/node_modules")}, "preserveSymlinks": false}},
		}
		legacyResolveSettings := map[string]any{
			"import/resolve": map[string]any{"paths": []any{tspath.ResolvePath(directory, "tools/node_modules")}},
		}
		vendorSettings := map[string]any{
			"import/external-module-folders": []any{"vendor"},
			"import/resolver": map[string]any{"node": map[string]any{
				"moduleDirectory": []any{"vendor"},
				"paths":           []any{tspath.ResolvePath(directory, "tools/vendor")},
			}},
		}
		symlinkedSearchPathSettings := map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{
				"paths":            []any{tspath.ResolvePath(directory, "tools/linked-modules/node_modules")},
				"preserveSymlinks": false,
			}},
		}
		siblingVendorDir := tspath.NormalizePath(filepath.Join(root, "packages", "vendor"))
		parentVendorRelSettings := map[string]any{
			"import/external-module-folders": []any{"node_modules", "../vendor"},
			"import/resolver": map[string]any{"node": map[string]any{
				"paths":            []any{siblingVendorDir},
				"preserveSymlinks": false,
			}},
		}
		parentVendorAbsSettings := map[string]any{
			"import/external-module-folders": []any{"node_modules", siblingVendorDir},
			"import/resolver": map[string]any{"node": map[string]any{
				"paths":            []any{siblingVendorDir},
				"preserveSymlinks": false,
			}},
		}
		cacheDir := tspath.NormalizePath(filepath.Join(root, "cache"))
		hoistedSymlinkTargetSettings := map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{
				"paths":            []any{cacheDir},
				"preserveSymlinks": false,
			}},
		}
		const validCode = "import { dep } from 'external-dep';\nimport { extra } from 'lib/extra';\n\nimport { local } from './local';\n\nexport const result = { dep, extra, local };\n"
		const invalidExtraBlank = "import { dep } from 'external-dep';\n\nimport { extra } from 'lib/extra';\n\nimport { local } from './local';\n\nexport const result = { dep, extra, local };\n"
		wantExtraBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "withinGroupNewline",
			Message:   "There should be no empty line within import group",
			Line:      1, Column: 1,
		}}
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodePathsSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodePathsNoPreserveSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: legacyResolveSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: vendorSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: symlinkedSearchPathSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: parentVendorRelSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: parentVendorAbsSettings},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: hoistedSymlinkTargetSettings},
			},
			[]rule_tester.InvalidTestCase{
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: nodePathsSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: legacyResolveSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: vendorSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: symlinkedSearchPathSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: parentVendorRelSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: parentVendorAbsSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: hoistedSymlinkTargetSettings, Output: []string{validCode}, Errors: wantExtraBlankErr},
			},
		)
	})

	// When a nearer src/node_modules/lib symlink points to a separate workspace
	// whose package.json redirects TypeScript declarations to a shared dist/
	// directory inside the importing package, both TypeScript and Node must
	// classify the dependency as external.
	t.Run("workspace dependency with declarations in shared build directory", func(t *testing.T) {
		root := archive.Materialize(t, "")
		pkgRoot := filepath.Join(root, "packages", "shared-dist")
		for _, dir := range []string{
			filepath.Join(pkgRoot, "node_modules"),
			filepath.Join(pkgRoot, "src", "node_modules"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, entry := range []struct{ target, link string }{
			{target: "..", link: filepath.Join(pkgRoot, "node_modules", "lib")},
			{target: filepath.Join("..", "..", "packages", "compat"), link: filepath.Join(pkgRoot, "src", "node_modules", "lib")},
		} {
			if err := os.Symlink(entry.target, entry.link); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		directory := tspath.NormalizePath(pkgRoot)
		nodeNoPreserve := map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": false}}}
		const validCode = "import { dep } from 'external-dep';\nimport { compatDist } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, compatDist, local };\n"
		const invalidExtraBlank = "import { dep } from 'external-dep';\n\nimport { compatDist } from 'lib';\n\nimport { local } from './local';\n\nexport const result = { dep, compatDist, local };\n"
		wantExtraBlankErr := []rule_tester.InvalidTestCaseError{{
			MessageId: "withinGroupNewline",
			Message:   "There should be no empty line within import group",
			Line:      1, Column: 1,
		}}
		rule_tester.RunRuleTester(
			rule_tester.Root{Dir: directory, FS: bundled.WrapFS(osvfs.FS())},
			"tsconfig.json",
			t,
			&order.OrderRule,
			[]rule_tester.ValidTestCase{
				{FileName: "src/input.ts", Code: validCode, Options: options},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: tsResolver},
				{FileName: "src/input.ts", Code: validCode, Options: options, Settings: nodeNoPreserve},
			},
			[]rule_tester.InvalidTestCase{
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: tsResolver, Output: []string{validCode}, Errors: wantExtraBlankErr},
				{FileName: "src/input.ts", Code: invalidExtraBlank, Options: options, Settings: nodeNoPreserve, Output: []string{validCode}, Errors: wantExtraBlankErr},
			},
		)
	})

	// A referenced child project's local paths alias must remain internal when
	// linted through the parent project, even when the child has a self-link.
	t.Run("referenced project preserves child paths alias", func(t *testing.T) {
		root := archive.Materialize(t, "")
		childRoot := filepath.Join(root, "packages", "ref-child")
		if err := os.MkdirAll(filepath.Join(childRoot, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(childRoot, "node_modules", "lib")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		parentDir := tspath.NormalizePath(root)
		childFile := tspath.ResolvePath(parentDir, "packages/ref-child/src/input.ts")
		const validCode = "import { dep } from 'external-dep';\n\nimport { feature } from 'lib/feature';\n\nexport const result = { dep, feature };\n"
		const invalidCode = "import { dep } from 'external-dep';\nimport { feature } from 'lib/feature';\n\nexport const result = { dep, feature };\n"
		for _, tc := range []struct {
			name      string
			code      string
			wantCount int
		}{
			{name: "valid separated groups", code: validCode, wantCount: 0},
			{name: "missing blank line between external and internal alias", code: invalidCode, wantCount: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{childFile: tc.code})
				host := hostfs.CreateCompilerHost(parentDir, fsys)
				prog, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fsys, parentDir, "tsconfig.project-ref.json", host)
				if err != nil {
					t.Fatalf("create parent program: %v", err)
				}
				source := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(childFile))
				if source == nil {
					t.Fatalf("child source file %q not loaded by parent program", childFile)
				}
				if prog.GetRedirectForResolution(source) == nil {
					t.Fatalf("expected project reference redirect for %q", childFile)
				}
				diagnostics := lintOrderWithDemand(prog, source, rule.EditDemandAll, []any{options})
				if len(diagnostics) != tc.wantCount {
					t.Fatalf("got %d diagnostics (%+v), want %d", len(diagnostics), diagnostics, tc.wantCount)
				}
				if tc.wantCount == 1 {
					if diagnostics[0].Message.Id != "groupNewline" {
						t.Fatalf("got diagnostic id %q, want groupNewline", diagnostics[0].Message.Id)
					}
				}
			})
		}
	})

	// Two referenced TypeScript projects sharing a package.json with conditional
	// #imports must keep independent resolutions regardless of lint order.
	t.Run("shared package conditional imports isolate referenced projects", func(t *testing.T) {
		root := archive.Materialize(t, "")
		pkgDir := tspath.NormalizePath(filepath.Join(root, "packages", "cond-imports"))
		clientFile := tspath.ResolvePath(pkgDir, "client/input.ts")
		serverFile := tspath.ResolvePath(pkgDir, "server/input.ts")

		const (
			clientValid   = "import { dep } from 'external-dep';\n\nimport { impl } from '#impl';\n\nexport const clientResult = { dep, impl };\n"
			clientInvalid = "import { dep } from 'external-dep';\nimport { impl } from '#impl';\n\nexport const clientResult = { dep, impl };\n"
			serverValid   = "import { dep } from 'external-dep';\nimport { impl } from '#impl';\n\nexport const serverResult = { dep, impl };\n"
			serverInvalid = "import { dep } from 'external-dep';\n\nimport { impl } from '#impl';\n\nexport const serverResult = { dep, impl };\n"
		)

		for _, tc := range []struct {
			name         string
			clientCode   string
			serverCode   string
			firstClient  bool
			wantClientId string
			wantServerId string
		}{
			{name: "valid client then server", clientCode: clientValid, serverCode: serverValid, firstClient: true},
			{name: "valid server then client", clientCode: clientValid, serverCode: serverValid, firstClient: false},
			{name: "invalid client then server", clientCode: clientInvalid, serverCode: serverInvalid, firstClient: true, wantClientId: "groupNewline", wantServerId: "withinGroupNewline"},
			{name: "invalid server then client", clientCode: clientInvalid, serverCode: serverInvalid, firstClient: false, wantClientId: "groupNewline", wantServerId: "withinGroupNewline"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
					clientFile: tc.clientCode,
					serverFile: tc.serverCode,
				})
				host := hostfs.CreateCompilerHost(pkgDir, fsys)
				prog, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fsys, pkgDir, "tsconfig.json", host)
				if err != nil {
					t.Fatalf("create program: %v", err)
				}
				clientSource := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(clientFile))
				serverSource := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(serverFile))
				if clientSource == nil || serverSource == nil {
					t.Fatalf("expected both referenced sources loaded (client=%v, server=%v)", clientSource != nil, serverSource != nil)
				}
				if prog.GetRedirectForResolution(clientSource) == nil || prog.GetRedirectForResolution(serverSource) == nil {
					t.Fatal("expected project reference redirects for both client and server sources")
				}
				lintProg := lintprogram.NewFromCompiler(prog)
				lintFile := func(fileName string) []rule.RuleDiagnostic {
					var diags []rule.RuleDiagnostic
					engine.LintSingleFile(engine.LintSingleFileOptions{
						Program: lintProg, File: fileName, HasTypeInfo: true,
						GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: order.OrderRule.Name, Severity: rule.SeverityError,
								Run: func(ctx rule.RuleContext) rule.RuleListeners { return order.OrderRule.Run(ctx, []any{options}) },
							}}
						},
						Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandAll, Report: func(d rule.RuleDiagnostic) {
							diags = append(diags, d)
						}},
					})
					return diags
				}
				var clientDiags, serverDiags []rule.RuleDiagnostic
				if tc.firstClient {
					clientDiags = lintFile(clientFile)
					serverDiags = lintFile(serverFile)
				} else {
					serverDiags = lintFile(serverFile)
					clientDiags = lintFile(clientFile)
				}
				check := func(label string, diags []rule.RuleDiagnostic, wantId string) {
					if wantId == "" {
						if len(diags) != 0 {
							t.Fatalf("%s: got %d diagnostics (%+v), want 0", label, len(diags), diags)
						}
						return
					}
					if len(diags) != 1 || diags[0].Message.Id != wantId {
						t.Fatalf("%s: got diagnostics %+v, want single %q", label, diags, wantId)
					}
				}
				check("client", clientDiags, tc.wantClientId)
				check("server", serverDiags, tc.wantServerId)
			})
		}
	})

	// A self-import exporting an un-emitted declaration file from a referenced
	// project must classify identically before and after the declaration is
	// written to disk, both via package.json exports and via node_modules symlink.
	t.Run("referenced project un-emitted declaration self-import matches emitted disk state", func(t *testing.T) {
		root := archive.Materialize(t, "")
		if realRoot, err := filepath.EvalSymlinks(root); err == nil {
			root = realRoot
		}
		for _, tc := range []struct {
			name        string
			pkgName     string
			dtsRel      string
			dtsContent  string
			validCode   string
			invalidCode string
		}{
			{
				name:        "exports subpath declaration",
				pkgName:     "dts-self",
				dtsRel:      "dist/feature.d.ts",
				dtsContent:  "export declare const feature: number;\n",
				validCode:   "import { dep } from 'external-dep';\n\nimport { feature } from 'lib/feature';\n\nexport const result = { dep, feature };\n",
				invalidCode: "import { dep } from 'external-dep';\nimport { feature } from 'lib/feature';\n\nexport const result = { dep, feature };\n",
			},
			{
				name:        "node_modules symlink main declaration",
				pkgName:     "dts-self-main",
				dtsRel:      "dist/index.d.ts",
				dtsContent:  "export declare const rootLib: number;\n",
				validCode:   "import { dep } from 'external-dep';\n\nimport { rootLib } from 'lib';\n\nexport const result = { dep, rootLib };\n",
				invalidCode: "import { dep } from 'external-dep';\nimport { rootLib } from 'lib';\n\nexport const result = { dep, rootLib };\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pkgRoot := filepath.Join(root, "packages", tc.pkgName)
				if err := os.MkdirAll(filepath.Join(pkgRoot, "node_modules"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("..", filepath.Join(pkgRoot, "node_modules", "lib")); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlink unavailable: %v", err)
					}
					t.Fatal(err)
				}
				pkgDir := tspath.NormalizePath(pkgRoot)
				inputFile := tspath.ResolvePath(pkgDir, "src/input.ts")
				dtsFile := tspath.ResolvePath(pkgDir, tc.dtsRel)

				runCase := func(label string, overlays map[string]string, wantId string) {
					t.Helper()
					fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlays)
					host := hostfs.CreateCompilerHost(pkgDir, fsys)
					prog, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fsys, pkgDir, "tsconfig.json", host)
					if err != nil {
						t.Fatalf("%s: create program: %v", label, err)
					}
					source := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(inputFile))
					if source == nil {
						t.Fatalf("%s: missing source file %q", label, inputFile)
					}
					diags := lintOrderWithDemand(prog, source, rule.EditDemandAll, []any{options})
					if wantId == "" {
						if len(diags) != 0 {
							t.Fatalf("%s: got %d diagnostics (%+v), want 0", label, len(diags), diags)
						}
						return
					}
					if len(diags) != 1 || diags[0].Message.Id != wantId {
						t.Fatalf("%s: got diagnostics %+v, want single %q", label, diags, wantId)
					}
				}

				// Before declarations are emitted on disk.
				runCase("un-emitted valid", map[string]string{inputFile: tc.validCode}, "")
				runCase("un-emitted invalid", map[string]string{inputFile: tc.invalidCode}, "groupNewline")

				// After declarations are written to disk.
				runCase("emitted valid", map[string]string{inputFile: tc.validCode, dtsFile: tc.dtsContent}, "")
				runCase("emitted invalid", map[string]string{inputFile: tc.invalidCode, dtsFile: tc.dtsContent}, "groupNewline")
			})
		}
	})

	// Repeated self-imports across sibling files in the same directory must
	// reuse cached classification without repeating virtual filesystem lookups.
	t.Run("repeated self-imports avoid extra VFS calls", func(t *testing.T) {
		root := archive.Materialize(t, "")
		linkParent := filepath.Join(root, "packages", "self", "node_modules", "@repro")
		if err := os.MkdirAll(linkParent, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", ".."), filepath.Join(linkParent, "self")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		const code = "import { dep } from 'external-dep';\n\nimport { value } from '@repro/self';\n\nexport const result = { dep, value };\n"
		const siblingCount = 20
		pkgDir := tspath.NormalizePath(filepath.Join(root, "packages", "self"))
		overlays := map[string]string{
			tspath.ResolvePath(pkgDir, "src/main.ts"): code,
		}
		siblingFiles := make([]string, siblingCount)
		for i := range siblingCount {
			relName := fmt.Sprintf("sibling-%d.ts", i)
			fileName := tspath.ResolvePath(pkgDir, "src/"+relName)
			siblingFiles[i] = fileName
			overlays[fileName] = code
			if err := os.WriteFile(filepath.Join(root, "packages", "self", "src", relName), []byte(code), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		counter := &countingVFS{FS: hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlays)}
		host := hostfs.CreateCompilerHost(pkgDir, counter)
		prog, err := hostfs.CreateProgram(true, counter, pkgDir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("create program: %v", err)
		}
		lintProg := lintprogram.NewFromCompiler(prog)
		lintFile := func(fileName string) {
			var diags []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: lintProg, File: fileName, HasTypeInfo: true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name: order.OrderRule.Name, Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners { return order.OrderRule.Run(ctx, []any{options}) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone, Report: func(d rule.RuleDiagnostic) {
					diags = append(diags, d)
				}},
			})
			if len(diags) != 0 {
				t.Fatalf("%s: unexpected diagnostics: %+v", fileName, diags)
			}
		}
		// Warm up directory- and package-level caches on one file.
		lintFile(tspath.ResolvePath(pkgDir, "src/main.ts"))
		counter.reset()
		for _, fileName := range siblingFiles {
			lintFile(fileName)
		}
		if total := counter.total(); total != 0 {
			t.Fatalf("expected 0 VFS calls across %d cached sibling files, got %d (reads=%d)", siblingCount, total, counter.reads.Load())
		}
	})
}

type countingVFS struct {
	vfs.FS
	calls atomic.Int64
	reads atomic.Int64
}

func (c *countingVFS) reset() {
	c.calls.Store(0)
	c.reads.Store(0)
}

func (c *countingVFS) total() int64 { return c.calls.Load() }

func (c *countingVFS) FileExists(path tspath.RootedFilePath) bool {
	c.calls.Add(1)
	return c.FS.FileExists(path)
}

func (c *countingVFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	c.calls.Add(1)
	return c.FS.DirectoryExists(path)
}

func (c *countingVFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	c.calls.Add(1)
	c.reads.Add(1)
	return c.FS.ReadFile(path)
}

func (c *countingVFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	c.calls.Add(1)
	return c.FS.Stat(path)
}

func (c *countingVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	c.calls.Add(1)
	return c.FS.Realpath(path)
}

func (c *countingVFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	c.calls.Add(1)
	return c.FS.GetAccessibleEntries(path)
}

func TestOrderPathGroupsOptionCacheAndOversizedGlob(t *testing.T) {
	files := map[string]string{
		"/order-cache/package.json": `{"name":"app","dependencies":{"react":"*"}}`,
		"/order-cache/a.ts":         "import local from './local';\nimport React from 'react';\n",
		"/order-cache/b.ts":         "import local from './local';\nimport pkg from '@pkg/42';\n",
	}
	fs := hostfs.NewOverlayVFS(osvfs.FS(), files)
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            hostfs.CreateCompilerHost("/order-cache", fs),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		RootFileNames:   []string{"/order-cache/a.ts", "/order-cache/b.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(file string, optCache *rule.OptionCache, opts []any) []rule.RuleDiagnostic {
		sf := p.GetSourceFile(file)
		var diags []rule.RuleDiagnostic
		fc := rule.NewFileCacheWithEnvironment("/order-cache", &rule.RuleEnvironment{})
		fc.Options = optCache
		ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, p).
			WithReporter(order.OrderRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			}).
			WithFileCache(fc)
		listeners := order.OrderRule.Run(ctx, opts)
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(visit)
			if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
				fn(n)
			}
			return false
		}
		visit(sf.AsNode())
		return diags
	}

	optCache := &rule.OptionCache{}
	opts := []any{map[string]any{
		"groups": []any{"external", "sibling"},
		"pathGroups": []any{
			map[string]any{"pattern": "react", "group": "external", "position": "before"},
			// Oversized brace expansion (>64 expansions) exercises CompiledGlob fallback.
			map[string]any{"pattern": "@pkg/{01..80}", "group": "external", "position": "before"},
		},
		"pathGroupsExcludedImportTypes": []any{"builtin"},
	}}
	// Run twice across the same OptionCache to verify cached ranks and pathGroups stay exact.
	for range 2 {
		if diags := run("/order-cache/a.ts", optCache, opts); len(diags) != 1 {
			t.Fatalf("a.ts diagnostics = %+v, want 1", diags)
		}
		if diags := run("/order-cache/b.ts", optCache, opts); len(diags) != 1 {
			t.Fatalf("b.ts diagnostics = %+v, want 1", diags)
		}
	}
}

func TestOrderOversizedGlobCompilesOncePerFile(t *testing.T) {
	var validLines strings.Builder
	validLines.WriteString("import pkg from '@pkg/42';\n")
	validLines.WriteString("import React from 'react';\n")
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&validLines, "import m%03d from './m%03d';\n", i, i)
	}

	var invalidLines strings.Builder
	invalidLines.WriteString("import React from 'react';\n")
	invalidLines.WriteString("import pkg from '@pkg/42';\n")
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&invalidLines, "import m%03d from './m%03d';\n", i, i)
	}

	files := map[string]string{
		"/order-glob/package.json": `{"name":"app","dependencies":{"react":"*"}}`,
		"/order-glob/valid.ts":     validLines.String(),
		"/order-glob/invalid.ts":   invalidLines.String(),
		"/order-glob/single.ts":    "import pkg from '@pkg/42';\n",
	}
	fs := hostfs.NewOverlayVFS(osvfs.FS(), files)
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            hostfs.CreateCompilerHost("/order-glob", fs),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		RootFileNames:   []string{"/order-glob/valid.ts", "/order-glob/invalid.ts", "/order-glob/single.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	run := func(file string, optCache *rule.OptionCache, opts []any) []rule.RuleDiagnostic {
		sf := p.GetSourceFile(file)
		var diags []rule.RuleDiagnostic
		fc := rule.NewFileCacheWithEnvironment("/order-glob", &rule.RuleEnvironment{})
		fc.Options = optCache
		ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, p).
			WithReporter(order.OrderRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			}).
			WithFileCache(fc)
		listeners := order.OrderRule.Run(ctx, opts)
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(visit)
			if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
				fn(n)
			}
			return false
		}
		visit(sf.AsNode())
		return diags
	}

	compiles, cleanup := import_utils.WithGlobCompileCounterForTest()
	defer cleanup()

	optCache := &rule.OptionCache{}
	opts := []any{map[string]any{
		"groups": []any{"external", "sibling"},
		"pathGroups": []any{
			map[string]any{"pattern": "@pkg/{01..80}", "group": "external", "position": "before"},
		},
		"pathGroupsExcludedImportTypes": []any{"builtin"},
	}}

	// First file (cold OptionCache): 1 admission check compile + 1 per-file compile across 102 imports.
	before := compiles()
	if diags := run("/order-glob/valid.ts", optCache, opts); len(diags) != 0 {
		t.Fatalf("valid.ts unexpected diagnostics: %+v", diags)
	}
	if delta := compiles() - before; delta != 2 {
		t.Fatalf("first file with 102 imports compiled %d times, want 2 (1 option admission check + 1 per-file reuse)", delta)
	}

	// Second file (warm OptionCache): 1 per-file compile across 102 imports, and matching stays accurate.
	before = compiles()
	if diags := run("/order-glob/invalid.ts", optCache, opts); len(diags) != 1 {
		t.Fatalf("invalid.ts diagnostics = %+v, want 1", diags)
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("second file with 102 imports compiled %d times, want 1", delta)
	}

	// Single-import file does not evaluate ranks and must compile 0 times.
	before = compiles()
	if diags := run("/order-glob/single.ts", optCache, opts); len(diags) != 0 {
		t.Fatalf("single.ts unexpected diagnostics: %+v", diags)
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("single-import file compiled %d times, want 0", delta)
	}
}
