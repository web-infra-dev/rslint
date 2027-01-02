package enforce_node_protocol_usage_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	target "github.com/web-infra-dev/rslint/internal/plugins/import/rules/enforce_node_protocol_usage"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestEnforceNodeProtocolUsageSchema(t *testing.T) {
	for _, options := range [][]any{nil, {}, {"sometimes"}, {true}, {map[string]any{}}, {"always", "never"}} {
		if err := ruleschema.Validate(target.EnforceNodeProtocolUsageRule.Schema, options); err == nil {
			t.Fatalf("accepted invalid options: %v", options)
		}
	}
}

func TestEnforceNodeProtocolUsageEditDemand(t *testing.T) {
	r := &target.EnforceNodeProtocolUsageRule
	for _, tc := range []struct{ mode, code, output string }{
		{"always", `import "fs";`, `import "node:fs";`},
		{"never", `import "node:fs";`, `import "fs";`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/edit-demand.ts", PathKey: "/edit-demand.ts"}, tc.code, core.ScriptKindTS)
			options := rule_tester.ResolveTestCaseOptions(t, r, []any{tc.mode})
			var all rule.RuleDiagnostic
			for _, demand := range []rule.EditDemand{rule.EditDemandAll, rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion} {
				var diagnostics []rule.RuleDiagnostic
				ctx := (rule.RuleContext{SourceFile: file}).WithDiagnosticConsumer(r.Name, rule.SeverityError, rule.DiagnosticConsumer{
					Demand: demand,
					Report: func(diagnostic rule.RuleDiagnostic) { diagnostics = append(diagnostics, diagnostic) },
				})
				r.Run(ctx, options)[ast.KindImportDeclaration](file.Statements.Nodes[0])
				if len(diagnostics) != 1 {
					t.Fatalf("demand %d: got %d diagnostics", demand, len(diagnostics))
				}
				got := diagnostics[0]
				if got.Message.Id != "" {
					t.Fatalf("unexpected message ID: %q", got.Message.Id)
				}
				if demand == rule.EditDemandAll {
					all = got
				}
				if got.Suggestions != nil {
					t.Fatal("unexpected suggestions")
				}
				if demand&rule.EditDemandAutofix != 0 {
					if got.FixesPtr == nil || !reflect.DeepEqual(got.FixesPtr, all.FixesPtr) {
						t.Fatalf("demand %d: missing or changed autofix", demand)
					}
					output, _, fixed := engine.ApplyRuleFixes(tc.code, diagnostics)
					if !fixed || output != tc.output {
						t.Fatalf("demand %d: got %q, want %q", demand, output, tc.output)
					}
				} else if got.FixesPtr != nil {
					t.Fatalf("demand %d: unexpected autofix", demand)
				}
				want := all
				got.FixesPtr, want.FixesPtr = nil, nil
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("demand %d changed the diagnostic", demand)
				}
			}
		})
	}
}

const invalidVersionMessage = "`import/node-version` setting must be a string in the format \"10.23.45\" (a semver version, with no leading zero)"

func TestEnforceNodeProtocolUsageInvalidVersion(t *testing.T) {
	var invalid []rule_tester.InvalidTestCase
	for _, mode := range []string{"always", "never"} {
		for _, version := range []any{"bad", "16", 16, nil, "4294967296.0.0"} {
			invalid = append(invalid, rule_tester.InvalidTestCase{
				Code:     "require(variable);\nimport 'fs';\nexport { readFile } from 'fs';\nrequire('node:path');\nimport('stream');",
				Options:  []any{mode},
				Settings: map[string]any{"import/node-version": version},
				Errors: []rule_tester.InvalidTestCaseError{
					{Message: invalidVersionMessage, Line: 2, Column: 8, EndLine: 2, EndColumn: 12},
					{Message: invalidVersionMessage, Line: 3, Column: 26, EndLine: 3, EndColumn: 30},
					{Message: invalidVersionMessage, Line: 4, Column: 9, EndLine: 4, EndColumn: 20},
					{Message: invalidVersionMessage, Line: 5, Column: 8, EndLine: 5, EndColumn: 16},
				},
			})
		}
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.allow-js.json", t, &target.EnforceNodeProtocolUsageRule, nil, invalid)
}

func TestEnforceNodeProtocolUsageInvalidVersionWithDirectives(t *testing.T) {
	var valid []rule_tester.ValidTestCase
	var invalid []rule_tester.InvalidTestCase
	// RuleTester registers the rule as "test".
	for _, mode := range []string{"always", "never"} {
		for _, tc := range []struct {
			code  string
			lines []int
		}{
			{"// eslint-disable-next-line test\nimport 'fs';\nimport 'fs';\nimport 'fs';", []int{3, 4}},
			{"import 'fs'; // eslint-disable-line test\nimport 'fs';", []int{2}},
			{"/* eslint-disable test */\nimport 'fs';\n/* eslint-enable test */\nimport 'fs';", []int{4}},
			{"// rslint-disable-next-line test\nimport 'fs';\nimport 'fs';", []int{3}},
			{"// eslint-disable-next-line no-console\nimport 'fs';\nimport 'fs';", []int{2, 3}},
			{"import\n// eslint-disable-next-line test\n'fs';\nimport 'fs';", []int{4}},
			{"// eslint-disable-next-line test\nimport 'fs';", nil},
			{"/* eslint-disable */\nimport 'fs';\nimport 'fs';", nil},
		} {
			if len(tc.lines) == 0 {
				valid = append(valid, rule_tester.ValidTestCase{
					Code: tc.code, Options: []any{mode}, Settings: map[string]any{"import/node-version": "bad"},
				})
				continue
			}
			var errors []rule_tester.InvalidTestCaseError
			for _, line := range tc.lines {
				errors = append(errors, rule_tester.InvalidTestCaseError{
					Message: invalidVersionMessage, Line: line, Column: 8, EndLine: line, EndColumn: 12,
				})
			}
			invalid = append(invalid, rule_tester.InvalidTestCase{
				Code: tc.code, Options: []any{mode}, Settings: map[string]any{"import/node-version": "bad"}, Errors: errors,
			})
		}
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.allow-js.json", t, &target.EnforceNodeProtocolUsageRule, valid, invalid)
}

// Expectations checked with eslint-plugin-import v2.32.0 and is-core-module v2.17.0.
// Covers parentheses, optional/computed/private access, JSX, TypeScript, JSDoc,
// raw literal text, UTF-16 ranges and version-specific builtin availability.
func TestEnforceNodeProtocolUsageExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.allow-js.json", t, &target.EnforceNodeProtocolUsageRule,
		[]rule_tester.ValidTestCase{
			// Like upstream, version validation is deferred until a source is checked.
			{Code: "export const value = 1;", Options: []any{"always"}, Settings: map[string]any{"import/node-version": "invalid"}},
			{
				Code: "export * from 'fs';", Options: []any{"always"},
			},
			{
				Code: "export * as ns from 'fs';", Options: []any{"always"},
			},
			{
				Code: "import fs = require('fs');", Options: []any{"always"},
			},
			{
				Code: "type FS = typeof import('fs');", Options: []any{"always"},
			},
			{
				Code: "require?.('fs');", Options: []any{"always"},
			},
			{
				Code: "require!('fs');", Options: []any{"always"},
			},
			{
				Code: "require('fs' as string);", Options: []any{"always"},
			},
			{
				Code: "obj['require']('fs');", Options: []any{"always"},
			},
			{
				Code: "class C { #require() {} method() { this.#require('fs'); } }", Options: []any{"always"},
			},
			{
				Code: "export const value = 'fs'; export { value };", Options: []any{"always"},
			},
			{
				Code: "process.getBuiltinModule('fs');", Options: []any{"always"},
			},
			{
				Code: "/** @import { Stats } from 'fs' */\n/** @type {import('fs').Stats} */\nlet stats;", Options: []any{"always"},
				FileName: "case.js",
			},
			{
				Code: "export * from 'node:fs';", Options: []any{"never"},
			},
			{
				Code: "export * as ns from 'node:fs';", Options: []any{"never"},
			},
			{
				Code: "import fs = require('node:fs');", Options: []any{"never"},
			},
			{
				Code: "type FS = typeof import('node:fs');", Options: []any{"never"},
			},
			{
				Code: "require?.('node:fs');", Options: []any{"never"},
			},
			{
				Code: "require!('node:fs');", Options: []any{"never"},
			},
			{
				Code: "require('node:fs' as string);", Options: []any{"never"},
			},
			{
				Code: "obj['require']('node:fs');", Options: []any{"never"},
			},
			{
				Code: "class C { #require() {} method() { this.#require('node:fs'); } }", Options: []any{"never"},
			},
			{
				Code: "export const value = 'node:fs'; export { value };", Options: []any{"never"},
			},
			{
				Code: "process.getBuiltinModule('node:fs');", Options: []any{"never"},
			},
			{
				Code: "/** @import { Stats } from 'node:fs' */\n/** @type {import('node:fs').Stats} */\nlet stats;", Options: []any{"never"},
				FileName: "case.js",
			},
			{
				Code: "import \"\";", Options: []any{"always"},
			},
			{
				Code: "import \"Node:fs\";", Options: []any{"always"},
			},
			{
				Code: "import \"node:unknown\";", Options: []any{"never"},
			},
			{
				Code: "import \"node:fs/not-a-builtin\";", Options: []any{"never"},
			},
			{
				Code: "import \"test\";", Options: []any{"always"},
			},
			{
				Code: "import \"node:test\";", Options: []any{"never"},
			},
			{
				Code: "import \"custom-core\";", Options: []any{"always"},
				Settings: map[string]any{"import/core-modules": []any{"custom-core"}},
			},
			{
				Code: "import \"node:custom-core\";", Options: []any{"never"},
				Settings: map[string]any{"import/core-modules": []any{"custom-core"}},
			},
			{
				Code: "import 'fs';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "14.17.0"},
			},
			{
				Code: "import 'fs';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "15.9.0"},
			},
			{
				Code: "import 'fs/promises';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "10.0.0"},
			},
			{
				Code: "import 'node:fs/promises';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "10.1.0"},
			},
			{
				Code: "import 'assert/strict';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "14.18.0"},
			},
			{
				Code: "import 'stream/web';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "16.4.0"},
			},
			{
				Code: "import 'node:stream/web';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "16.4.0"},
			},
			{
				Code: "import 'node:test/reporters';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "20.2.0"},
			},
			{
				Code: "import '_stream_wrap';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "26.0.0"},
			},
			{
				Code: "import 'node:_stream_wrap';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "26.0.0"},
			},
			{
				Code: "import '_debugger';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "7.9.0"},
			},
			{
				Code: "import 'inspector/promises';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "18.0.0"},
			},
			{
				Code: "import 'wasi';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "19.0.0"},
			},
		}, []rule_tester.InvalidTestCase{
			// Upstream removes five raw characters even when the prefix is escaped.
			// Preserve the builtin target rather than leaving part of the raw prefix.
			// cspell:ignore eode
			{
				Code: `import "\x6eode:fs";`, Options: []any{"never"}, Output: []string{`import "fs";`},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 1, 20)},
			},
			{
				Code: `import "n\u006fde:fs";`, Options: []any{"never"}, Output: []string{`import "fs";`},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 1, 22)},
			},
			{
				Code: "(require)(('fs'));", Options: []any{"always"},
				Output: []string{"(require)(('node:fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 12, 1, 16)},
			},
			{
				Code: "import( /* source */ ('fs'));", Options: []any{"always"},
				Output: []string{"import( /* source */ ('node:fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 23, 1, 27)},
			},
			{
				Code: "import('fs', { with: { type: 'json' } });", Options: []any{"always"},
				Output: []string{"import('node:fs', { with: { type: 'json' } });"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 1, 12)},
			},
			{
				Code: "require<string>('fs');", Options: []any{"always"},
				Output: []string{"require<string>('node:fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 17, 1, 21)},
			},
			{
				Code: "const require = (x) => x; require('fs');", Options: []any{"always"},
				Output: []string{"const require = (x) => x; require('node:fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 35, 1, 39)},
			},
			{
				Code: "require('fs')?.readFile;", Options: []any{"always"},
				Output: []string{"require('node:fs')?.readFile;"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 9, 1, 13)},
			},
			{
				Code: "import type { Stats } from 'fs';", Options: []any{"always"},
				Output: []string{"import type { Stats } from 'node:fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 28, 1, 32)},
			},
			{
				Code: "export type { Stats } from 'fs';", Options: []any{"always"},
				Output: []string{"export type { Stats } from 'node:fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 28, 1, 32)},
			},
			{
				Code: "export {} from 'fs';", Options: []any{"always"},
				Output: []string{"export {} from 'node:fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 16, 1, 20)},
			},
			{
				Code: "const face = '😀'; require('fs');", Options: []any{"always"},
				Output: []string{"const face = '😀'; require('node:fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 28, 1, 32)},
			},
			{
				Code: "import {\n  readFile,\n} from /* source */ 'fs';", Options: []any{"always"},
				Output: []string{"import {\n  readFile,\n} from /* source */ 'node:fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 3, 21, 3, 25)},
			},
			{
				Code: "const element = <Box value={require('fs')} />;", Options: []any{"always"},
				FileName: "case.tsx",
				Output:   []string{"const element = <Box value={require('node:fs')} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 37, 1, 41)},
			},
			{
				Code: "require(/** @type {string} */ ('fs'));", Options: []any{"always"},
				FileName: "case.js",
				Output:   []string{"require(/** @type {string} */ ('node:fs'));"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 32, 1, 36)},
			},
			{
				Code: "(require)(('node:fs'));", Options: []any{"never"},
				Output: []string{"(require)(('fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 12, 1, 21)},
			},
			{
				Code: "import( /* source */ ('node:fs'));", Options: []any{"never"},
				Output: []string{"import( /* source */ ('fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 23, 1, 32)},
			},
			{
				Code: "import('node:fs', { with: { type: 'json' } });", Options: []any{"never"},
				Output: []string{"import('fs', { with: { type: 'json' } });"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 1, 17)},
			},
			{
				Code: "require<string>('node:fs');", Options: []any{"never"},
				Output: []string{"require<string>('fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 17, 1, 26)},
			},
			{
				Code: "const require = (x) => x; require('node:fs');", Options: []any{"never"},
				Output: []string{"const require = (x) => x; require('fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 35, 1, 44)},
			},
			{
				Code: "require('node:fs')?.readFile;", Options: []any{"never"},
				Output: []string{"require('fs')?.readFile;"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 9, 1, 18)},
			},
			{
				Code: "import type { Stats } from 'node:fs';", Options: []any{"never"},
				Output: []string{"import type { Stats } from 'fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 28, 1, 37)},
			},
			{
				Code: "export type { Stats } from 'node:fs';", Options: []any{"never"},
				Output: []string{"export type { Stats } from 'fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 28, 1, 37)},
			},
			{
				Code: "export {} from 'node:fs';", Options: []any{"never"},
				Output: []string{"export {} from 'fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 16, 1, 25)},
			},
			{
				Code: "const face = '😀'; require('node:fs');", Options: []any{"never"},
				Output: []string{"const face = '😀'; require('fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 28, 1, 37)},
			},
			{
				Code: "import {\n  readFile,\n} from /* source */ 'node:fs';", Options: []any{"never"},
				Output: []string{"import {\n  readFile,\n} from /* source */ 'fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 3, 21, 3, 30)},
			},
			{
				Code: "const element = <Box value={require('node:fs')} />;", Options: []any{"never"},
				FileName: "case.tsx",
				Output:   []string{"const element = <Box value={require('fs')} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 37, 1, 46)},
			},
			{
				Code: "require(/** @type {string} */ ('node:fs'));", Options: []any{"never"},
				FileName: "case.js",
				Output:   []string{"require(/** @type {string} */ ('fs'));"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 32, 1, 41)},
			},
			{
				Code: "import \"\\x66s\";", Options: []any{"always"},
				Output: []string{"import \"node:\\x66s\";"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 1, 15)},
			},
			{
				Code: "import \"node:\\x66s\";", Options: []any{"never"},
				Output: []string{"import \"\\x66s\";"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 1, 20)},
			},
			{
				Code: "import 'f\\\ns';", Options: []any{"always"},
				Output: []string{"import 'node:f\\\ns';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 2, 3)},
			},
			{
				Code: "import 'node:f\\\ns';", Options: []any{"never"},
				Output: []string{"import 'f\\\ns';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 2, 3)},
			},
			{
				Code: "import 'fs';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "14.18.0"},
				Output:   []string{"import 'node:fs';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 1, 12)},
			},
			{
				Code: "import 'fs';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "16.0.0"},
				Output:   []string{"import 'node:fs';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 1, 12)},
			},
			{
				Code: "import 'node:fs/promises';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "10.0.0"},
				Output:   []string{"import 'fs/promises';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "fs/promises", 1, 8, 1, 26)},
			},
			{
				Code: "import 'node:assert/strict';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "15.0.0"},
				Output:   []string{"import 'assert/strict';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "assert/strict", 1, 8, 1, 28)},
			},
			{
				Code: "import 'stream/web';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "16.5.0"},
				Output:   []string{"import 'node:stream/web';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "stream/web", 1, 8, 1, 20)},
			},
			{
				Code: "import 'test/reporters';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "19.9.0"},
				Output:   []string{"import 'node:test/reporters';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "test/reporters", 1, 8, 1, 24)},
			},
			{
				Code: "import 'node:test/reporters';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "19.9.0"},
				Output:   []string{"import 'test/reporters';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "test/reporters", 1, 8, 1, 29)},
			},
			{
				Code: "import '_http_agent';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "22.0.0"},
				Output:   []string{"import 'node:_http_agent';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "_http_agent", 1, 8, 1, 21)},
			},
			{
				Code: "import 'node:_debugger';", Options: []any{"never"},
				Settings: map[string]any{"import/node-version": "7.9.0"},
				Output:   []string{"import '_debugger';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("never", "_debugger", 1, 8, 1, 24)},
			},
			{
				Code: "import 'fs';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "014.018.000"},
				Output:   []string{"import 'node:fs';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 8, 1, 12)},
			},
			{
				Code: "import 'inspector/promises';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "19.0.0"},
				Output:   []string{"import 'node:inspector/promises';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "inspector/promises", 1, 8, 1, 28)},
			},
			{
				Code: "import 'wasi';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "18.17.0"},
				Output:   []string{"import 'node:wasi';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "wasi", 1, 8, 1, 14)},
			},
			{
				Code: "import 'wasi';", Options: []any{"always"},
				Settings: map[string]any{"import/node-version": "20.0.0"},
				Output:   []string{"import 'node:wasi';"},
				Errors:   []rule_tester.InvalidTestCaseError{protocolError("always", "wasi", 1, 8, 1, 14)},
			},
		})
}

// Additional AST and literal cases checked against eslint-plugin-import v2.32.0.
func TestEnforceNodeProtocolUsageASTBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.allow-js.json", t, &target.EnforceNodeProtocolUsageRule,
		[]rule_tester.ValidTestCase{
			{Code: "new require('fs');", Options: []any{"always"}},
			{Code: "import(('fs' as const));", Options: []any{"always"}},
			{Code: "import('fs'!);", Options: []any{"always"}},
			{Code: "(require as Function)('fs');", Options: []any{"always"}},
			{Code: "(require satisfies Function)('fs');", Options: []any{"always"}},
			{Code: "export type * from 'fs';", Options: []any{"always"}},
			{Code: "import.defer('fs');", Options: []any{"always"}},
			{Code: "new require('node:fs');", Options: []any{"never"}},
			{Code: "import(('node:fs' as const));", Options: []any{"never"}},
			{Code: "import('node:fs'!);", Options: []any{"never"}},
			{Code: "(require as Function)('node:fs');", Options: []any{"never"}},
			{Code: "(require satisfies Function)('node:fs');", Options: []any{"never"}},
			{Code: "export type * from 'node:fs';", Options: []any{"never"}},
			{Code: "import.defer('node:fs');", Options: []any{"never"}},
			{Code: "import \"node:node:node:fs\";", Options: []any{"never"}},
		}, []rule_tester.InvalidTestCase{
			{Code: "import defer * as fs from 'fs';", Options: []any{"always"},
				Output: []string{"import defer * as fs from 'node:fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 27, 1, 31)},
			},
			{Code: "r\\u0065quire('fs');", Options: []any{"always"},
				Output: []string{"r\\u0065quire('node:fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 14, 1, 18)},
			},
			{Code: "require /* callee */ (( /* argument */ 'fs'));", Options: []any{"always"},
				Output: []string{"require /* callee */ (( /* argument */ 'node:fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 40, 1, 44)},
			},
			{Code: "const face = '😀';\r\nrequire(\r\n  'fs'\r\n);", Options: []any{"always"},
				Output: []string{"const face = '😀';\r\nrequire(\r\n  'node:fs'\r\n);"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 3, 3, 3, 7)},
			},
			{Code: "class C { #fs = require('fs'); }", Options: []any{"always"},
				Output: []string{"class C { #fs = require('node:fs'); }"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 25, 1, 29)},
			},
			{Code: "import fs from 'fs' with { type: 'json' };", Options: []any{"always"},
				Output: []string{"import fs from 'node:fs' with { type: 'json' };"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 16, 1, 20)},
			},
			{Code: "function call(require) { return require('fs'); }", Options: []any{"always"},
				Output: []string{"function call(require) { return require('node:fs'); }"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("always", "fs", 1, 41, 1, 45)},
			},
			{Code: "import defer * as fs from 'node:fs';", Options: []any{"never"},
				Output: []string{"import defer * as fs from 'fs';"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 27, 1, 36)},
			},
			{Code: "r\\u0065quire('node:fs');", Options: []any{"never"},
				Output: []string{"r\\u0065quire('fs');"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 14, 1, 23)},
			},
			{Code: "require /* callee */ (( /* argument */ 'node:fs'));", Options: []any{"never"},
				Output: []string{"require /* callee */ (( /* argument */ 'fs'));"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 40, 1, 49)},
			},
			{Code: "const face = '😀';\r\nrequire(\r\n  'node:fs'\r\n);", Options: []any{"never"},
				Output: []string{"const face = '😀';\r\nrequire(\r\n  'fs'\r\n);"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 3, 3, 3, 12)},
			},
			{Code: "class C { #fs = require('node:fs'); }", Options: []any{"never"},
				Output: []string{"class C { #fs = require('fs'); }"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 25, 1, 34)},
			},
			{Code: "import fs from 'node:fs' with { type: 'json' };", Options: []any{"never"},
				Output: []string{"import fs from 'fs' with { type: 'json' };"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 16, 1, 25)},
			},
			{Code: "function call(require) { return require('node:fs'); }", Options: []any{"never"},
				Output: []string{"function call(require) { return require('fs'); }"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 41, 1, 50)},
			},
			{Code: "import \"node:node:fs\";", Options: []any{"never"},
				Output: []string{"import \"node:fs\";", "import \"fs\";"},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "node:fs", 1, 8, 1, 22)},
			},
			// Escapes in the prefix must preserve the intended module after fixing.
			{Code: `import 'node\u{3a}fs';`, Options: []any{"never"}, Output: []string{`import 'fs';`},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 1, 22)},
			},
			{Code: `import 'no\
de:fs';`, Options: []any{"never"}, Output: []string{`import 'fs';`},
				Errors: []rule_tester.InvalidTestCaseError{protocolError("never", "fs", 1, 8, 2, 7)},
			},
		})
}
